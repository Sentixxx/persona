package treeretry_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/treeretry"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type fakeKernel struct {
	*nodegraph.MemGraph
	mu      sync.Mutex
	clk     *clocktest.Fake
	signals map[nodegraphwire.SignalID]*nodegraphwire.Signal
	sigSeq  int64
	byKey   map[nodegraphwire.IdempotencyKey]nodegraphwire.SignalID
	commits int
}

var _ nodegraph.Kernel = (*fakeKernel)(nil)

func newFakeKernel(start time.Time) *fakeKernel {
	return &fakeKernel{
		MemGraph: nodegraph.NewMemGraph(),
		clk:      clocktest.NewFake(start),
		signals:  make(map[nodegraphwire.SignalID]*nodegraphwire.Signal),
		byKey:    make(map[nodegraphwire.IdempotencyKey]nodegraphwire.SignalID),
	}
}

func (k *fakeKernel) Clock() clock.Clock { return k.clk }

func (k *fakeKernel) now() time.Time {
	at := k.clk.Now().Stamp()
	var lo int64 = math.MinInt64
	var hi int64 = math.MaxInt64
	for lo < hi {
		mid := lo + int64((uint64(hi)-uint64(lo))/2)
		if at.Before(instant.At(time.Unix(0, mid+1))) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return time.Unix(0, lo).UTC()
}

func (k *fakeKernel) Verify(_ context.Context, _ nodegraphwire.Authority) (nodegraphwire.Decision, error) {
	return nodegraphwire.Decision{Allowed: true}, nil
}

func (k *fakeKernel) Commit(ctx context.Context, req nodegraphwire.CommitRequest) (nodegraphwire.CommitReceipt, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	for _, nc := range req.CheckNodes {
		gn, err := k.GetNode(ctx, nc.ID)
		if err != nil {
			return nodegraphwire.CommitReceipt{}, err
		}
		if nc.MustExist && gn == nil {
			return nodegraphwire.CommitReceipt{}, nodegraph.ErrNotFound
		}
		if nc.ExpectedRevision != nil && (gn == nil || gn.Revision != *nc.ExpectedRevision) {
			return nodegraphwire.CommitReceipt{}, nodegraph.ErrConflict
		}
	}
	for _, ec := range req.CheckEdges {
		conn, err := k.findConnLocked(ctx, ec)
		if err != nil {
			return nodegraphwire.CommitReceipt{}, err
		}
		if ec.MustExist && conn == nil {
			return nodegraphwire.CommitReceipt{}, nodegraph.ErrNotFound
		}
		if ec.ExpectedEpoch != nil && (conn == nil || conn.Epoch != int64(*ec.ExpectedEpoch)) {
			return nodegraphwire.CommitReceipt{}, nodegraph.ErrFenced
		}
		if ec.ExpectedRevision != nil && (conn == nil || conn.Revision != *ec.ExpectedRevision) {
			return nodegraphwire.CommitReceipt{}, nodegraph.ErrConflict
		}
	}
	if req.Ack != nil {
		sig, ok := k.signals[req.Ack.SignalID]
		if !ok || sig.State != nodegraphwire.SignalLeased || sig.Generation != req.Ack.Generation {
			return nodegraphwire.CommitReceipt{}, nodegraph.ErrInvalidClaim
		}
	}

	receipt := nodegraphwire.CommitReceipt{ID: req.ID, CommittedAt: now}
	for _, n := range req.PutNodes {
		prev, _ := k.GetNode(ctx, n.ID)
		if prev != nil {
			n.Revision = prev.Revision + 1
		} else if n.Revision <= 0 {
			n.Revision = 1
		}
		saved, err := k.UpsertNode(ctx, n)
		if err != nil {
			return nodegraphwire.CommitReceipt{}, err
		}
		rev := saved.Revision
		receipt.Nodes = append(receipt.Nodes, nodegraphwire.NodeCheck{
			ID:               saved.ID,
			MustExist:        true,
			ExpectedRevision: &rev,
		})
	}
	for _, c := range req.PutEdges {
		saved, err := k.PutConnection(ctx, c)
		if err != nil {
			return nodegraphwire.CommitReceipt{}, err
		}
		rev := saved.Revision
		ep := nodegraphwire.Epoch(saved.Epoch)
		receipt.Edges = append(receipt.Edges, nodegraphwire.EdgeCheck{
			ID:               saved.ID,
			MustExist:        true,
			ExpectedRevision: &rev,
			ExpectedEpoch:    &ep,
		})
	}
	for _, id := range req.BumpEpoch {
		conns, err := k.ListConnections(ctx, nodegraphwire.ConnFilter{})
		if err != nil {
			return nodegraphwire.CommitReceipt{}, err
		}
		for _, c := range conns {
			if c.ID == id {
				c.Epoch++
				saved, err := k.PutConnection(ctx, c)
				if err != nil {
					return nodegraphwire.CommitReceipt{}, err
				}
				ep := nodegraphwire.Epoch(saved.Epoch)
				receipt.Edges = append(receipt.Edges, nodegraphwire.EdgeCheck{
					ID:            saved.ID,
					MustExist:     true,
					ExpectedEpoch: &ep,
				})
				break
			}
		}
	}
	for _, id := range req.RemoveEdges {
		if err := k.RemoveConnection(ctx, id); err != nil {
			return nodegraphwire.CommitReceipt{}, err
		}
	}
	if req.Ack != nil {
		sig := k.signals[req.Ack.SignalID]
		sig.State = nodegraphwire.SignalDelivered
		sig.DeliveredAt = now
		sig.UpdatedAt = now
	}
	for _, s := range req.Signals {
		if s.IdempotencyKey != "" {
			if existingID, dup := k.byKey[s.IdempotencyKey]; dup {
				receipt.Signals = append(receipt.Signals, existingID)
				continue
			}
		}
		k.sigSeq++
		if s.ID == "" {
			s.ID = nodegraphwire.SignalID(fmt.Sprintf("sig-%d", k.sigSeq))
		}
		if s.State == "" {
			s.State = nodegraphwire.SignalPending
		}
		s.CreatedAt = now
		s.UpdatedAt = now
		cp := s
		k.signals[cp.ID] = &cp
		if cp.IdempotencyKey != "" {
			k.byKey[cp.IdempotencyKey] = cp.ID
		}
		receipt.Signals = append(receipt.Signals, cp.ID)
	}
	for _, ev := range req.Events {
		k.Emit(ctx, ev)
	}
	k.commits++
	return receipt, nil
}

func (k *fakeKernel) findConnLocked(ctx context.Context, ec nodegraphwire.EdgeCheck) (*nodegraphwire.Connection, error) {
	conns, err := k.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: ec.Kind})
	if err != nil {
		return nil, err
	}
	for i := range conns {
		c := conns[i]
		if ec.ID != "" && c.ID == ec.ID {
			return &c, nil
		}
		if ec.ID == "" && !ec.Src.IsZero() && c.Src == ec.Src && (ec.Dst.IsZero() || c.Dst == ec.Dst) {
			return &c, nil
		}
	}
	return nil, nil
}

func (k *fakeKernel) ClaimDue(_ context.Context, kinds []nodegraphwire.SignalKind, owner nodegraphwire.LeaseOwner, limit int, leaseTTL time.Duration) ([]nodegraphwire.Delivery, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.now()
	var ids []nodegraphwire.SignalID
	for id := range k.signals {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []nodegraphwire.Delivery
	for _, id := range ids {
		if limit > 0 && len(out) >= limit {
			break
		}
		s := k.signals[id]
		if len(kinds) > 0 && !slices.Contains(kinds, s.Kind) {
			continue
		}
		due := s.State == nodegraphwire.SignalPending && !s.DeliverAt.After(now)
		expiredLease := s.State == nodegraphwire.SignalLeased && !s.LeaseUntil.IsZero() && !s.LeaseUntil.After(now)
		if !due && !expiredLease {
			continue
		}
		s.State = nodegraphwire.SignalLeased
		s.Generation++
		s.LeaseOwner = owner
		until := now.Add(leaseTTL)
		s.LeaseUntil = until
		s.UpdatedAt = now
		out = append(out, nodegraphwire.Delivery{
			Signal:     *s,
			Claim:      nodegraphwire.Claim{SignalID: s.ID, Generation: s.Generation},
			LeaseUntil: until,
		})
	}
	return out, nil
}

func (k *fakeKernel) RetryAfter(_ context.Context, claim nodegraphwire.Claim, delay time.Duration, reason string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.signals[claim.SignalID]
	if !ok || s.Generation != claim.Generation {
		return nodegraph.ErrInvalidClaim
	}
	now := k.now()
	s.State = nodegraphwire.SignalPending
	s.DeliverAt = now.Add(delay)
	s.LeaseUntil = time.Time{}
	s.Attempts++
	s.LastError = nodegraphwire.SignalFailure{Code: nodegraphwire.SignalFailureRetry, Message: reason}
	s.UpdatedAt = now
	return nil
}

func (k *fakeKernel) Discard(_ context.Context, claim nodegraphwire.Claim, state nodegraphwire.SignalState, reason string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.signals[claim.SignalID]
	if !ok || s.Generation != claim.Generation {
		return nodegraph.ErrInvalidClaim
	}
	s.State = state
	s.LeaseUntil = time.Time{}
	s.LastError = nodegraphwire.SignalFailure{Code: nodegraphwire.SignalFailureDiscard, Message: reason}
	s.UpdatedAt = k.now()
	return nil
}

func (k *fakeKernel) ListSignals(_ context.Context, filter nodegraphwire.SignalFilter) ([]nodegraphwire.Signal, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []nodegraphwire.Signal
	for _, s := range k.signals {
		if filter.Dst != nil && s.Dst != *filter.Dst {
			continue
		}
		if filter.Kind != "" && s.Kind != filter.Kind {
			continue
		}
		if filter.State != "" && s.State != filter.State {
			continue
		}
		if filter.IdempotencyKey != "" && s.IdempotencyKey != filter.IdempotencyKey {
			continue
		}
		if !filter.DueBefore.IsZero() && s.DeliverAt.After(filter.DueBefore) {
			continue
		}
		out = append(out, *s)
	}
	return out, nil
}

var errAgentBusy = errors.New("agent_busy")

type kernelStubHost struct {
	*platformtest.FakeBase
	graph           nodegraph.Port
	live            proto.Session
	turnErr         string
	turnKind        string
	turnCode        string
	capable         bool
	published       []proto.SessionTreeEvent
	inLifecycleLock atomic.Bool
	lifecycleCalls  atomic.Int32
}

func (h *kernelStubHost) Graph() nodegraph.Port                                { return h.graph }
func (*kernelStubHost) PhysicalAliases(m string) []string                      { return []string{m} }
func (*kernelStubHost) IsMainRootSession(context.Context, string, string) bool { return false }
func (h *kernelStubHost) LiveSession(context.Context, string, string) (proto.Session, bool) {
	return h.live, h.live.SessionID != ""
}
func (h *kernelStubHost) LatestTurnError(proto.Session) (string, string, string) {
	return h.turnErr, h.turnKind, h.turnCode
}
func (*kernelStubHost) RuntimeConfig(context.Context) proto.SessionTreeRuntimeConfig {
	return sessiontree.DefaultRuntimeConfig()
}
func (h *kernelStubHost) LifecycleCapable(context.Context, string) bool { return h.capable }
func (*kernelStubHost) RefusedWith(err error, code string) bool {
	return code == "agent_busy" && errors.Is(err, errAgentBusy)
}
func (h *kernelStubHost) WithLifecycle(fn func() error) error {
	h.lifecycleCalls.Add(1)
	h.inLifecycleLock.Store(true)
	defer h.inLifecycleLock.Store(false)
	return fn()
}
func (h *kernelStubHost) PublishReport(_ context.Context, _ proto.SessionTreeNode, ev proto.SessionTreeEvent) {
	h.published = append(h.published, ev)
}
func (*kernelStubHost) BroadcastChanged(context.Context) {}

func TestKernelAgentBusyEnqueuesRetryDueAndDeliversAfterClockAdvance(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)

	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		live:     proto.Session{MachineID: "box", SessionID: "child-1", Status: proto.StatusIdle, Rev: 1, UpdatedAt: t0},
		turnErr:  "rate limit 429",
		turnKind: "rate_limit",
		capable:  true,
	}

	var calls int
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if host.inLifecycleLock.Load() {
			t.Errorf("RPC %s executed while holding WithLifecycle lock", method)
		}
		if method == assistantwire.DeviceSessionTreeIdleSend {
			calls++
			if calls == 1 {
				return nil, errAgentBusy
			}
			return map[string]any{}, nil
		}
		return nil, nil
	})

	comp := treeretry.New(host)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0)
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Retry",
	}, t0)
	_ = platformtest.PutTreeNode(ctx, k, root, false)
	_ = platformtest.PutTreeNode(ctx, k, child, false)
	lease, err := k.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "child-1"),
		Dst:    nodegraphwire.MachineNodeID("box"),
		Kind:   nodegraphwire.ConnLease,
		Source: nodegraphwire.SourceRuntime,
		Epoch:  1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// TurnSettled records retry transition + atomic SignalRetryDue bound to lease epoch 1.
	comp.ObserveTurnSettled(ctx, "box", "child-1")

	afterErr, _ := platformtest.GetTreeNode(ctx, k, "box", "child-1")
	if afterErr.State != proto.SessionTreeStateRetrying || afterErr.RetryCount != 1 {
		t.Fatalf("after TurnSettled = state:%s retry:%d", afterErr.State, afterErr.RetryCount)
	}
	if !afterErr.UpdatedAt.Equal(t0) {
		t.Fatalf("UpdatedAt = %v, want fake clock %v", afterErr.UpdatedAt, t0)
	}
	sigs, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalRetryDue, State: nodegraphwire.SignalPending})
	if len(sigs) != 1 || sigs[0].Epoch != 1 || sigs[0].LeaseEdge != lease.ID {
		t.Fatalf("initial retry_due signals = %+v, want 1 signal bound to lease epoch 1", sigs)
	}

	// Before RetryAfter, RunPass dispatches nothing.
	if n := comp.RunPass(ctx, time.Time{}); n != 0 || calls != 0 {
		t.Fatalf("early RunPass = %d (calls=%d), want 0/0", n, calls)
	}

	// Advance clock to first RetryAfter; RPC returns agent_busy -> atomically enqueues new retry_due.
	k.clk.Advance(afterErr.RetryAfter.Sub(t0) + time.Second)
	if n := comp.RunPass(ctx, time.Time{}); n != 0 || calls != 1 {
		t.Fatalf("agent_busy RunPass = %d (calls=%d), want 0/1", n, calls)
	}
	if host.lifecycleCalls.Load() != 0 {
		t.Fatalf("WithLifecycle called %d times in Kernel mode, want 0", host.lifecycleCalls.Load())
	}

	afterBusy, _ := platformtest.GetTreeNode(ctx, k, "box", "child-1")
	if afterBusy.State != proto.SessionTreeStateRetrying || afterBusy.RetryAfter.IsZero() {
		t.Fatalf("after agent_busy = %+v, want retrying with RetryAfter", afterBusy)
	}
	pendingAfterBusy, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalRetryDue, State: nodegraphwire.SignalPending})
	if len(pendingAfterBusy) != 1 || pendingAfterBusy[0].LastError.Message != "agent_busy" {
		t.Fatalf("pending retry_due after agent_busy = %+v, want 1 agent_busy signal", pendingAfterBusy)
	}
	if !pendingAfterBusy[0].DeliverAt.After(k.now()) {
		t.Fatalf("deferred signal DeliverAt=%v should be after now=%v", pendingAfterBusy[0].DeliverAt, k.now())
	}

	// Calling RunPass before deferred backoff expires does not send RPC.
	if n := comp.RunPass(ctx, time.Time{}); n != 0 || calls != 1 {
		t.Fatalf("RunPass before backoff = %d (calls=%d), want 0/1", n, calls)
	}

	// Advance fake clock past deferred DeliverAt -> signal is claimed and delivered cleanly.
	k.clk.Advance(pendingAfterBusy[0].DeliverAt.Sub(k.now()) + time.Second)
	if n := comp.RunPass(ctx, time.Time{}); n != 1 || calls != 2 {
		t.Fatalf("RunPass after backoff = %d (calls=%d), want 1/2", n, calls)
	}
	afterDone, _ := platformtest.GetTreeNode(ctx, k, "box", "child-1")
	if afterDone.State != proto.SessionTreeStateActive || !afterDone.RetryAfter.IsZero() {
		t.Fatalf("after delivery node = %+v, want active with cleared RetryAfter", afterDone)
	}
	delivered, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalRetryDue, State: nodegraphwire.SignalDelivered})
	if len(delivered) != 2 {
		t.Fatalf("delivered signals = %d, want 2", len(delivered))
	}
}

func TestKernelRetryDueFencedWhenLeaseEpochBumps(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)

	var calls int
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionTreeIdleSend {
			calls++
		}
		return map[string]any{}, nil
	})
	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		live:     proto.Session{MachineID: "box", SessionID: "child-1", Status: proto.StatusIdle, Rev: 1, UpdatedAt: t0},
		turnErr:  "transient network error",
		turnKind: "network",
		capable:  true,
	}
	comp := treeretry.New(host)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0)
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Retry",
	}, t0)
	_ = platformtest.PutTreeNode(ctx, k, root, false)
	_ = platformtest.PutTreeNode(ctx, k, child, false)
	lease, _ := k.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "child-1"),
		Dst:    nodegraphwire.MachineNodeID("box"),
		Kind:   nodegraphwire.ConnLease,
		Source: nodegraphwire.SourceRuntime,
		Epoch:  1,
	})

	comp.ObserveTurnSettled(ctx, "box", "child-1")
	afterErr, _ := platformtest.GetTreeNode(ctx, k, "box", "child-1")

	// Bump lease epoch (simulating resume/restart) before retry signal becomes due.
	if _, err := k.Commit(ctx, nodegraphwire.CommitRequest{
		BumpEpoch: []nodegraphwire.ConnectionID{lease.ID},
	}); err != nil {
		t.Fatal(err)
	}

	k.clk.Advance(afterErr.RetryAfter.Sub(t0) + time.Second)
	if n := comp.RunPass(ctx, time.Time{}); n != 0 || calls != 0 {
		t.Fatalf("fenced RunPass = %d (calls=%d), want 0/0", n, calls)
	}
	fenced, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalRetryDue, State: nodegraphwire.SignalFenced})
	if len(fenced) != 1 {
		t.Fatalf("fenced signals = %+v, want 1", fenced)
	}
}
