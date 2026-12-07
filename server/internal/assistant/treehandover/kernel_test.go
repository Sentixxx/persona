package treehandover_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/treehandover"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/i18n"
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
		out = append(out, *s)
	}
	return out, nil
}

var (
	errContinuesRejected = errors.New("continues edge constraint rejected")
	errAgentBusy         = errors.New("agent_busy")
)

type rejectContinuesConstraint struct{}

func (rejectContinuesConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnContinues}
}
func (rejectContinuesConstraint) ValidatePut(context.Context, nodegraph.Reader, nodegraphwire.Connection) error {
	return errContinuesRejected
}
func (rejectContinuesConstraint) ValidateRemove(context.Context, nodegraph.Reader, nodegraphwire.Connection) error {
	return nil
}

type eventRecorder struct {
	mu     sync.Mutex
	events []nodegraphwire.Event
}

func (*eventRecorder) Name() string { return "test-recorder" }
func (r *eventRecorder) OnGraphEvent(_ context.Context, ev nodegraphwire.Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}
func (r *eventRecorder) countKind(kind nodegraphwire.EventKind) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, ev := range r.events {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

type kernelStubHost struct {
	*platformtest.FakeBase
	graph           nodegraph.Port
	devices         []assistantwire.Device
	sessions        []proto.Session
	inLifecycleLock atomic.Bool
	lifecycleCalls  atomic.Int32
	closeCalls      atomic.Int32
	dispatchCalls   atomic.Int32
}

func (h *kernelStubHost) Graph() nodegraph.Port                          { return h.graph }
func (*kernelStubHost) PhysicalAliases(m string) []string                { return []string{m} }
func (h *kernelStubHost) FleetMachineIDs() []string                      { return []string{"box"} }
func (h *kernelStubHost) DecoratedSessions(string) []proto.Session       { return h.sessions }
func (h *kernelStubHost) FleetShownSessions() map[string][]proto.Session { return nil }
func (h *kernelStubHost) DeviceInfo(ctx context.Context, m string) (assistantwire.Device, bool) {
	return h.Device(ctx, m)
}
func (h *kernelStubHost) LifecycleCapable(ctx context.Context, m string) bool {
	d, ok := h.Device(ctx, m)
	return ok && d.Reachable && d.SessionTreeLifecycle
}
func (*kernelStubHost) RuntimeSessionBusy(s proto.Session) bool {
	return s.Status == proto.StatusWorking
}
func (*kernelStubHost) RefusedWith(err error, code string) bool {
	return code == "agent_busy" && errors.Is(err, errAgentBusy)
}
func (*kernelStubHost) IsNoTerminalStopError(error) bool { return false }
func (*kernelStubHost) RuntimeConfig(context.Context) proto.SessionTreeRuntimeConfig {
	return sessiontree.DefaultRuntimeConfig()
}
func (*kernelStubHost) LookupEffectivePool(context.Context, string) (proto.ExecutionPoolConfig, bool) {
	return proto.ExecutionPoolConfig{}, false
}
func (*kernelStubHost) ResolveExecutionPool(context.Context, proto.ExecutionPoolResolveRequest, i18n.Lang) (proto.ExecutionPoolResolveResult, error) {
	return proto.ExecutionPoolResolveResult{}, nil
}
func (*kernelStubHost) CompactRecoveryExtra(context.Context, string, string, int) string { return "" }
func (*kernelStubHost) PendingBrief(string, string) (string, bool)                       { return "", false }
func (h *kernelStubHost) WithLifecycle(fn func() error) error {
	h.lifecycleCalls.Add(1)
	h.inLifecycleLock.Store(true)
	defer h.inLifecycleLock.Store(false)
	return fn()
}
func (*kernelStubHost) LaunchSettled(context.Context, proto.SessionTreeNode) bool { return true }
func (*kernelStubHost) LaunchResult(context.Context, assistantwire.SessionTreeOperationID, ...bool) (proto.SessionTreeNode, bool, error) {
	return proto.SessionTreeNode{}, false, nil
}
func (*kernelStubHost) StartParams(context.Context, assistantwire.Device, proto.SessionTreeNode, proto.SessionTreeSpawnRequest, *proto.ExecutionPoolResolveResult, assistantwire.SessionTreeLaunchOperation) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (h *kernelStubHost) DispatchReservedLaunch(ctx context.Context, _ assistantwire.Device, _, planned proto.SessionTreeNode, _ proto.SessionTreeSpawnRequest, _ *proto.ExecutionPoolResolveResult, _ assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	h.dispatchCalls.Add(1)
	planned.ResumeHandle = "cont-handle"
	_, _ = h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(planned, false))
	return planned, nil
}
func (h *kernelStubHost) ContinueNode(ctx context.Context, machine, oldSession string, _ time.Time, res assistantwire.SessionTreeLaunchReservation, _ ...string) (proto.SessionTreeNode, error) {
	oldNode, _ := platformtest.GetTreeNode(ctx, h.graph, machine, oldSession)
	next := *oldNode
	next.SessionID = res.Target.String()
	next.ResumeHandle = res.Target.String()
	next.HandoverCount++
	next.HandoverPending = false
	next.PredecessorRef = oldNode.EntityRef()
	_, _ = h.graph.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(next, false))
	return next, nil
}
func (h *kernelStubHost) CloseProcess(context.Context, string, string, string, bool) error {
	if h.inLifecycleLock.Load() {
		return errors.New("CloseProcess called while holding WithLifecycle lock")
	}
	h.closeCalls.Add(1)
	return nil
}
func (*kernelStubHost) BroadcastChanged(context.Context) {}

func TestKernelHandoverEdgeConstraintFailureDoesNotEmitHandoverCompleted(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	k.RegisterConstraint(rejectContinuesConstraint{})
	rec := &eventRecorder{}
	k.RegisterSubscriber(rec)

	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		devices:  []assistantwire.Device{dev},
	}
	comp := treehandover.New(host)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0)
	root.ResumeHandle = "root-1"
	_ = platformtest.PutTreeNode(ctx, k, root, false)

	_, err := comp.CompleteHandover(ctx, proto.SessionTreeHandoverRequest{
		Machine:  "box",
		Session:  "root-1",
		Snapshot: proto.SessionTreeHandoverSnapshot{State: "snapshot"},
	}, time.Time{})
	if !errors.Is(err, errContinuesRejected) {
		t.Fatalf("CompleteHandover error = %v, want %v", err, errContinuesRejected)
	}
	if got := rec.countKind(nodegraphwire.HandoverCompleted); got != 0 {
		t.Fatalf("HandoverCompleted events emitted = %d, want 0 when ConnContinues fails", got)
	}
	if host.dispatchCalls.Load() != 0 {
		t.Fatalf("DispatchReservedLaunch called %d times, want 0", host.dispatchCalls.Load())
	}
	if host.lifecycleCalls.Load() != 0 {
		t.Fatalf("WithLifecycle called %d times in Kernel mode, want 0", host.lifecycleCalls.Load())
	}
	conns, _ := k.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnContinues})
	if len(conns) != 0 {
		t.Fatalf("ConnContinues edges = %+v, want 0", conns)
	}
}

func TestPortOnlyHandoverEdgeConstraintFailureDoesNotEmitHandoverCompleted(t *testing.T) {
	ctx := context.Background()
	g := nodegraph.NewMemGraph()
	g.RegisterConstraint(rejectContinuesConstraint{})
	rec := &eventRecorder{}
	g.RegisterSubscriber(rec)

	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	host := &stubHost{
		FakeBase: base,
		graph:    g,
		devices:  []assistantwire.Device{dev},
	}
	comp := treehandover.New(host)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, time.Now())
	root.ResumeHandle = "root-1"
	_ = platformtest.PutTreeNode(ctx, g, root, false)

	_, err := comp.CompleteHandover(ctx, proto.SessionTreeHandoverRequest{
		Machine:  "box",
		Session:  "root-1",
		Snapshot: proto.SessionTreeHandoverSnapshot{State: "snapshot"},
	}, time.Time{})
	if !errors.Is(err, errContinuesRejected) {
		t.Fatalf("Port-only CompleteHandover error = %v, want %v", err, errContinuesRejected)
	}
	if got := rec.countKind(nodegraphwire.HandoverCompleted); got != 0 {
		t.Fatalf("Port-only HandoverCompleted events = %d, want 0", got)
	}
}

func TestKernelHandoverPromptBackoffAndFinishEpochFencing(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	rec := &eventRecorder{}
	k.RegisterSubscriber(rec)

	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)

	var promptCalls int
	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		devices:  []assistantwire.Device{dev},
	}
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if host.inLifecycleLock.Load() {
			t.Errorf("RPC %s executed while holding WithLifecycle lock", method)
		}
		if method == assistantwire.DeviceSessionTreeIdleSend {
			promptCalls++
			if promptCalls == 1 {
				return nil, errAgentBusy
			}
			return map[string]any{}, nil
		}
		return nil, nil
	})
	comp := treehandover.New(host)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0)
	root.ResumeHandle = "root-1"
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Worker",
	}, t0)
	_ = platformtest.PutTreeNode(ctx, k, root, false)
	_ = platformtest.PutTreeNode(ctx, k, child, false)
	lease, err := k.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "root-1"),
		Dst:    nodegraphwire.MachineNodeID("box"),
		Kind:   nodegraphwire.ConnLease,
		Source: nodegraphwire.SourceRuntime,
		Epoch:  1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// First prompt hits agent_busy -> enqueues SignalHandoverPrompt bound to epoch 1.
	if comp.DispatchHandoverPrompt(ctx, root, "root-1", []string{"child-1"}) {
		t.Fatal("expected false on agent_busy")
	}
	sigs, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalHandoverPrompt, State: nodegraphwire.SignalPending})
	if len(sigs) != 1 || sigs[0].Epoch != 1 {
		t.Fatalf("pending handover_prompt signals = %+v, want 1 at epoch 1", sigs)
	}

	// Advance fake clock -> RunPass claims SignalHandoverPrompt and sets HandoverPending=true.
	k.clk.Advance(16 * time.Second)
	if n := comp.RunPass(ctx); n != 1 || promptCalls != 2 {
		t.Fatalf("RunPass after prompt backoff = %d (calls=%d), want 1/2", n, promptCalls)
	}
	afterPrompt, _ := platformtest.GetTreeNode(ctx, k, "box", "root-1")
	if !afterPrompt.HandoverPending || !afterPrompt.UpdatedAt.Equal(t0.Add(16*time.Second)) {
		t.Fatalf("after prompt node = %+v", afterPrompt)
	}

	// Enqueue a SignalHandoverFinish bound to epoch 1, then bump lease epoch 1 -> 2.
	if _, err := k.Commit(ctx, nodegraphwire.CommitRequest{
		Signals: []nodegraphwire.Signal{{
			Kind:           nodegraphwire.SignalHandoverFinish,
			Src:            nodegraphwire.SessionNodeID("box", "root-1"),
			Dst:            nodegraphwire.SessionNodeID("box", "root-1"),
			DeliverAt:      k.now(),
			IdempotencyKey: "handover-finish-stale",
			Epoch:          1,
			LeaseEdge:      lease.ID,
			State:          nodegraphwire.SignalPending,
		}},
		BumpEpoch: []nodegraphwire.ConnectionID{lease.ID},
	}); err != nil {
		t.Fatal(err)
	}

	// Stale SignalHandoverFinish must be fenced with zero CloseProcess calls and zero HandoverCompleted events.
	comp.RunPass(ctx)
	if host.closeCalls.Load() != 0 {
		t.Fatalf("CloseProcess called %d times on stale epoch signal, want 0", host.closeCalls.Load())
	}
	if rec.countKind(nodegraphwire.HandoverCompleted) != 0 {
		t.Fatalf("HandoverCompleted emitted on stale epoch signal")
	}
	fenced, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalHandoverFinish, State: nodegraphwire.SignalFenced})
	if len(fenced) != 1 {
		t.Fatalf("fenced handover_finish signals = %+v, want 1", fenced)
	}

	// Now enqueue a SignalHandoverFinish at current epoch 2 -> completes atomically and emits HandoverCompleted!
	if _, err := k.Commit(ctx, nodegraphwire.CommitRequest{
		Signals: []nodegraphwire.Signal{{
			Kind:           nodegraphwire.SignalHandoverFinish,
			Src:            nodegraphwire.SessionNodeID("box", "root-1"),
			Dst:            nodegraphwire.SessionNodeID("box", "root-1"),
			DeliverAt:      k.now(),
			IdempotencyKey: "handover-finish-live",
			Epoch:          2,
			LeaseEdge:      lease.ID,
			State:          nodegraphwire.SignalPending,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	comp.RunPass(ctx)
	if host.closeCalls.Load() != 1 || rec.countKind(nodegraphwire.HandoverCompleted) != 1 {
		t.Fatalf("after epoch-2 finish: closeCalls=%d events=%d, want 1/1", host.closeCalls.Load(), rec.countKind(nodegraphwire.HandoverCompleted))
	}
	delivered, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalHandoverFinish, State: nodegraphwire.SignalDelivered})
	if len(delivered) != 1 {
		t.Fatalf("delivered handover_finish signals = %+v, want 1", delivered)
	}
}
