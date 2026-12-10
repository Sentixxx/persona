package treehibernate_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/treehibernate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/clock"
	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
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

type kernelStubHost struct {
	*platformtest.FakeBase
	graph           nodegraph.Port
	devices         []assistantwire.Device
	inLifecycleLock atomic.Bool
	lifecycleCalls  atomic.Int32
	onSendStart     func(ctx context.Context, machine string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error)
}

func (h *kernelStubHost) Graph() nodegraph.Port                            { return h.graph }
func (h *kernelStubHost) HasRuntime() bool                                 { return len(h.devices) > 0 }
func (*kernelStubHost) PhysicalAliases(m string) []string                  { return []string{m} }
func (*kernelStubHost) ResolvePhysicalMachine(m string) (string, []string) { return m, []string{m} }
func (h *kernelStubHost) FleetMachineIDs() []string {
	var out []string
	for _, d := range h.devices {
		out = append(out, d.ID)
	}
	return out
}
func (h *kernelStubHost) DecoratedSessions(m string) []proto.Session {
	list, _ := h.Sessions(context.Background(), m)
	return list
}
func (h *kernelStubHost) DecoratedSession(m, sid string) (proto.Session, bool) {
	return h.Session(context.Background(), m, sid)
}
func (*kernelStubHost) FleetShownSessions() map[string][]proto.Session { return nil }
func (h *kernelStubHost) LiveSession(ctx context.Context, m, sid string) (proto.Session, bool) {
	return h.Session(ctx, m, sid)
}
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
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == code
}
func (*kernelStubHost) IsNoTerminalStopError(error) bool { return false }
func (*kernelStubHost) RuntimeConfig(context.Context) proto.SessionTreeRuntimeConfig {
	return sessiontree.DefaultRuntimeConfig()
}
func (*kernelStubHost) ApplyModel(context.Context, string, map[string]any) error { return nil }
func (*kernelStubHost) ResumeLauncher(context.Context, string, string) (string, error) {
	return "claude", nil
}
func (*kernelStubHost) VerifiedWorktree(context.Context, proto.SessionTreeNode) (string, error) {
	return "", nil
}
func (h *kernelStubHost) WithLifecycle(fn func() error) error {
	h.lifecycleCalls.Add(1)
	h.inLifecycleLock.Store(true)
	defer h.inLifecycleLock.Store(false)
	return fn()
}
func (*kernelStubHost) PendingLaunchOps(context.Context) ([]assistantwire.SessionTreeLaunchOperation, error) {
	return nil, nil
}
func (*kernelStubHost) ClaimResume(_ context.Context, n proto.SessionTreeNode, _ int, _ ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	return n, nil
}
func (h *kernelStubHost) SendStart(ctx context.Context, m string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
	if h.inLifecycleLock.Load() {
		return proto.SessionTreeNode{}, fmt.Errorf("SendStart called inside WithLifecycle lock")
	}
	if h.onSendStart != nil {
		return h.onSendStart(ctx, m, op)
	}
	return proto.SessionTreeNode{}, nil
}
func (*kernelStubHost) AttachHandle(_ context.Context, n proto.SessionTreeNode, handle string) (proto.SessionTreeNode, error) {
	n.ResumeHandle = handle
	return n, nil
}
func (*kernelStubHost) FinishHandover(_ context.Context, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	return n, nil
}
func (*kernelStubHost) SyncFoldLink(proto.SessionTreeNode)                                          {}
func (*kernelStubHost) DeliverEvent(context.Context, proto.SessionTreeNode, proto.SessionTreeEvent) {}
func (*kernelStubHost) BroadcastChanged(context.Context)                                            {}

func TestKernelResumeBumpsLeaseEpochAndFencesStaleHibernateDue(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)

	var stopCalls int
	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		devices:  []assistantwire.Device{dev},
	}
	host.onSendStart = func(ctx context.Context, _ string, op assistantwire.SessionTreeLaunchOperation) (proto.SessionTreeNode, error) {
		n, err := platformtest.GetTreeNode(ctx, k, op.MachineID.String(), op.SessionID.String())
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		n.Hibernated = false
		n.Hibernating = false
		n.HibernatedAt = time.Time{}
		n.State = proto.SessionTreeStateActive
		n.UpdatedAt = k.now()
		if err := platformtest.PutTreeNode(ctx, k, *n, false); err != nil {
			return proto.SessionTreeNode{}, err
		}
		return *n, nil
	}
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if host.inLifecycleLock.Load() {
			t.Errorf("RPC %s executed while holding WithLifecycle lock", method)
		}
		if method == assistantwire.DeviceSessionTreeStop {
			stopCalls++
			tval := true
			return map[string]any{"stopped": &tval}, nil
		}
		return map[string]any{"text": "idle", "status": "idle", "to_seq": 1}, nil
	})

	comp := treehibernate.New(host)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0.Add(-3*time.Hour))
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-1", Title: "Child",
	}, t0.Add(-3*time.Hour))
	child.ResumeHandle = "child-1"
	child.Hibernated = true
	child.HibernatedAt = t0.Add(-10 * time.Minute)
	_ = platformtest.PutTreeNode(ctx, k, root, false)
	_ = platformtest.PutTreeNode(ctx, k, child, false)

	// Schedule a hibernate_due signal at epoch 1 before Resume.
	if err := comp.ScheduleHibernateDue(ctx, child, t0.Add(10*time.Minute), proto.HibernateReasonIdleTimeout, 2*time.Hour); err != nil {
		t.Fatalf("ScheduleHibernateDue: %v", err)
	}
	connsBefore, _ := k.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnLease})
	if len(connsBefore) != 1 || connsBefore[0].Epoch != 1 {
		t.Fatalf("lease before resume = %+v, want epoch 1", connsBefore)
	}

	// ResumeNode must run outside WithLifecycle and bump ConnLease epoch 1 -> 2.
	resumed, err := comp.ResumeNode(ctx, sessiontree.KeyOf(child))
	if err != nil {
		t.Fatalf("ResumeNode: %v", err)
	}
	if resumed.Hibernated {
		t.Fatalf("resumed node still hibernated: %+v", resumed)
	}
	connsAfter, _ := k.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnLease})
	if len(connsAfter) != 1 || connsAfter[0].Epoch != 2 {
		t.Fatalf("lease after resume = %+v, want epoch 2", connsAfter)
	}

	// Advance fake clock past old epoch-1 hibernate_due signal's DeliverAt.
	k.clk.Advance(11 * time.Minute)
	base.SetSessions("box", proto.Session{
		MachineID: "box", SessionID: "child-1", Status: proto.StatusIdle,
		LastText: "resumed", Rev: 2, UpdatedAt: k.now(),
	})
	decisions := comp.RunPass(ctx, time.Time{})
	if len(decisions) != 0 || stopCalls != 0 {
		t.Fatalf("stale hibernate_due was not fenced: decisions=%+v stopCalls=%d", decisions, stopCalls)
	}
	if host.lifecycleCalls.Load() != 0 {
		t.Fatalf("WithLifecycle called %d times in Kernel mode, want 0", host.lifecycleCalls.Load())
	}
	got, _ := platformtest.GetTreeNode(ctx, k, "box", "child-1")
	if got.Hibernated || got.Hibernating {
		t.Fatalf("resumed node was unexpectedly hibernated: %+v", got)
	}
	fenced, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalHibernateDue, State: nodegraphwire.SignalFenced})
	if len(fenced) != 1 {
		t.Fatalf("fenced hibernate_due signals = %+v, want 1", fenced)
	}
}

func TestKernelHibernateDueSignalTwoPhaseLockFreeDelivery(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	base.SetSessions("box", proto.Session{
		MachineID: "box", SessionID: "child-2", Status: proto.StatusIdle,
		LastText: "done", Rev: 1, UpdatedAt: t0.Add(-150 * time.Minute),
	})

	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		devices:  []assistantwire.Device{dev},
	}
	var stopped bool
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if host.inLifecycleLock.Load() {
			t.Errorf("RPC %s executed while holding WithLifecycle lock", method)
		}
		switch method {
		case assistantwire.DeviceSessionTreeStop:
			stopped = true
			tval := true
			return map[string]any{"stopped": &tval}, nil
		case "session.screen":
			return map[string]any{"text": "idle", "status": "idle"}, nil
		case assistantwire.DeviceSessionItems:
			return map[string]any{"to_seq": 1}, nil
		}
		return nil, nil
	})

	comp := treehibernate.New(host)
	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0.Add(-3*time.Hour))
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-2", Title: "Idle",
	}, t0.Add(-3*time.Hour))
	child.ResumeHandle = "child-2"
	_ = platformtest.PutTreeNode(ctx, k, root, false)
	_ = platformtest.PutTreeNode(ctx, k, child, false)

	if err := comp.ScheduleHibernateDue(ctx, child, t0.Add(5*time.Minute), proto.HibernateReasonIdleTimeout, 2*time.Hour); err != nil {
		t.Fatalf("ScheduleHibernateDue: %v", err)
	}

	k.clk.Advance(6 * time.Minute)
	decisions := comp.RunPass(ctx, time.Time{})
	if len(decisions) != 1 || !stopped {
		t.Fatalf("RunPass = %+v (stopped=%v), want 1 hibernation", decisions, stopped)
	}
	if host.lifecycleCalls.Load() != 0 {
		t.Fatalf("WithLifecycle called %d times in Kernel mode, want 0", host.lifecycleCalls.Load())
	}
	got, _ := platformtest.GetTreeNode(ctx, k, "box", "child-2")
	if !got.Hibernated || got.Hibernating {
		t.Fatalf("after hibernation node = %+v, want hibernated=true hibernating=false", got)
	}
	if !got.UpdatedAt.Equal(t0.Add(6 * time.Minute)) {
		t.Fatalf("UpdatedAt = %v, want fake clock %v", got.UpdatedAt, t0.Add(6*time.Minute))
	}
	delivered, _ := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalHibernateDue, State: nodegraphwire.SignalDelivered})
	if len(delivered) != 1 {
		t.Fatalf("delivered signals = %+v, want 1", delivered)
	}
}

func TestKernelReconcileProcessDoesNotOverwriteConcurrentUpdate(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)

	root, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0)
	child, _ := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "child-race", Title: "Before",
	}, t0)
	child.Hibernated = true
	child.Hibernating = true
	child.ResumeHandle = "child-race"
	_ = platformtest.PutTreeNode(ctx, k, root, false)
	_ = platformtest.PutTreeNode(ctx, k, child, false)

	base.HandleCalls(func(ctx context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionTreeProcess {
			// Simulate a concurrent edit/cancellation arriving while the probe RPC is in flight.
			k.clk.Advance(time.Second)
			cur, _ := platformtest.GetTreeNode(ctx, k, "box", "child-race")
			cur.Title = "ConcurrentlyEdited"
			cur.State = proto.SessionTreeStateCompleted
			cur.Hibernating = false
			cur.UpdatedAt = k.now()
			_ = platformtest.PutTreeNode(ctx, k, *cur, false)
			live := true
			return map[string]any{"live": &live}, nil
		}
		return nil, nil
	})

	host := &kernelStubHost{
		FakeBase: base,
		graph:    k,
		devices:  []assistantwire.Device{dev},
	}
	comp := treehibernate.New(host)
	if comp.ReconcileProcess(ctx, child) {
		t.Fatal("ReconcileProcess unexpectedly overwrote a concurrently modified node")
	}
	got, _ := platformtest.GetTreeNode(ctx, k, "box", "child-race")
	if got.Title != "ConcurrentlyEdited" || got.State != proto.SessionTreeStateCompleted {
		t.Fatalf("concurrent update was clobbered: %+v", got)
	}
}

func TestKernelResidentLabelFencesHibernateSignalAndPass(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	base.SetSessions("box", proto.Session{
		MachineID: "box", SessionID: "resident-child", Status: proto.StatusIdle,
		LastText: "finished", Rev: 1, UpdatedAt: t0.Add(-3 * time.Hour),
	})

	var stopCalls int
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionTreeStop {
			stopCalls++
			stopped := true
			return map[string]any{"stopped": &stopped}, nil
		}
		return map[string]any{"text": "idle", "status": "idle", "to_seq": 1}, nil
	})
	host := &kernelStubHost{FakeBase: base, graph: k, devices: []assistantwire.Device{dev}}
	comp := treehibernate.New(host)

	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0.Add(-3*time.Hour))
	if err != nil {
		t.Fatalf("ValidateRoot: %v", err)
	}
	child, err := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "resident-child", Title: "Resident",
	}, t0.Add(-3*time.Hour))
	if err != nil {
		t.Fatalf("ValidateSpawn: %v", err)
	}
	child.ResumeHandle = "resident-child"
	if err := platformtest.PutTreeNode(ctx, k, root, false); err != nil {
		t.Fatalf("PutTreeNode(root): %v", err)
	}
	if err := platformtest.PutTreeNode(ctx, k, child, false); err != nil {
		t.Fatalf("PutTreeNode(child): %v", err)
	}

	// Queue while the metadata is non-resident, then mark the graph label to cover a delayed signal
	// racing with a resident designation from an older metadata payload.
	if err := comp.ScheduleHibernateDue(ctx, child, t0.Add(-time.Second), proto.HibernateReasonIdleTimeout, 3*time.Hour); err != nil {
		t.Fatalf("ScheduleHibernateDue: %v", err)
	}
	residentNode := child
	residentNode.Resident = true
	if err := comp.ScheduleHibernateDue(ctx, residentNode, t0, proto.HibernateReasonIdleTimeout, 3*time.Hour); err != nil {
		t.Fatalf("ScheduleHibernateDue(resident): %v", err)
	}
	graphNode, err := k.GetNode(ctx, nodegraphwire.SessionNodeID("box", "resident-child"))
	if err != nil || graphNode == nil {
		t.Fatalf("GetNode: node=%+v err=%v", graphNode, err)
	}
	graphNode.Labels["resident"] = "true"
	if _, err := k.UpsertNode(ctx, *graphNode); err != nil {
		t.Fatalf("mark graph node resident: %v", err)
	}

	decisions := comp.RunPass(ctx, t0)
	if len(decisions) != 0 || stopCalls != 0 {
		t.Fatalf("RunPass = %+v (stopCalls=%d), want no resident hibernation", decisions, stopCalls)
	}
	got, err := platformtest.GetTreeNode(ctx, k, "box", "resident-child")
	if err != nil || got == nil || !got.Resident || got.Hibernated || got.Hibernating {
		t.Fatalf("resident node after pass = %+v, err=%v", got, err)
	}
	cancelled, err := k.ListSignals(ctx, nodegraphwire.SignalFilter{Kind: nodegraphwire.SignalHibernateDue, State: nodegraphwire.SignalCancelled})
	if err != nil || len(cancelled) != 1 {
		t.Fatalf("cancelled resident hibernate signals = %+v, err=%v; want one cancelled", cancelled, err)
	}
}

// A node that refuses to stop a session (here a finished one the manager does not run) is left alone for a while:
// each attempt claims and reverts the node, two graph writes that wake every reader, every 30s pass.
func TestKernelPassBacksOffAfterStopRefusal(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	var stopCalls int
	refuse := true
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionTreeStop {
			stopCalls++
			if refuse {
				return nil, &rpc.Error{Code: "not_retirable", Message: "cannot confirm the terminal is safe to stop"}
			}
			stopped := true
			return map[string]any{"stopped": &stopped}, nil
		}
		return map[string]any{}, nil
	})
	host := &kernelStubHost{FakeBase: base, graph: k, devices: []assistantwire.Device{dev}}
	comp := treehibernate.New(host)

	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0.Add(-3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	child, err := sessiontree.ValidateSpawn([]proto.SessionTreeNode{root}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: "done-child", Title: "Done",
	}, t0.Add(-3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	child.ResumeHandle = "done-child"
	child.State = proto.SessionTreeStateCompleted
	for _, n := range []proto.SessionTreeNode{root, child} {
		if err := platformtest.PutTreeNode(ctx, k, n, false); err != nil {
			t.Fatal(err)
		}
	}
	revision := func() int64 {
		t.Helper()
		gn, err := k.GetNode(ctx, nodegraphwire.SessionNodeID("box", "done-child"))
		if err != nil || gn == nil {
			t.Fatalf("GetNode: %+v, %v", gn, err)
		}
		return gn.Revision
	}

	comp.RunPass(ctx, t0)
	if stopCalls != 1 {
		t.Fatalf("first pass stop calls = %d, want 1", stopCalls)
	}
	got, err := platformtest.GetTreeNode(ctx, k, "box", "done-child")
	if err != nil || got == nil || got.Hibernated || got.Hibernating {
		t.Fatalf("refused node = %+v, err = %v; want reverted", got, err)
	}
	rev := revision()

	comp.RunPass(ctx, t0.Add(30*time.Second))
	comp.RunPass(ctx, t0.Add(9*time.Minute))
	if stopCalls != 1 || revision() != rev {
		t.Fatalf("within the retry window: stop calls = %d, revision %d -> %d; want no new attempt or write", stopCalls, rev, revision())
	}

	refuse = false
	comp.RunPass(ctx, t0.Add(11*time.Minute))
	if stopCalls != 2 {
		t.Fatalf("after the retry window stop calls = %d, want 2", stopCalls)
	}
	got, err = platformtest.GetTreeNode(ctx, k, "box", "done-child")
	if err != nil || got == nil || !got.Hibernated {
		t.Fatalf("node after accepted stop = %+v, err = %v; want hibernated", got, err)
	}
}

// Live idle children whose stop keeps being refused must not hold the per-pass reclaim slots (two by default) that
// another idle child needs; a refused child that now runs another process is asked again at once.
func TestKernelRefusedChildrenDoNotStarveReclaim(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	k := newFakeKernel(t0)
	base := platformtest.NewBase(t)
	dev := assistantwire.Device{ID: "box", Reachable: true, SessionTreeLifecycle: true}
	base.SetDevices(dev)
	live := func(id string, idle time.Duration) proto.Session {
		return proto.Session{MachineID: "box", SessionID: id, Status: proto.StatusIdle, LastText: "done", Rev: 1, UpdatedAt: t0.Add(-idle)}
	}
	base.SetSessions("box", live("refuse-1", 5*time.Hour), live("refuse-2", 4*time.Hour), live("accept", 3*time.Hour),
		live("refuse-1b", 5*time.Hour))
	stops := map[string]int{}
	base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionTreeStop {
			id, _ := params.(map[string]any)["session_id"].(string)
			stops[id]++
			if strings.HasPrefix(id, "refuse") {
				return nil, &rpc.Error{Code: "not_retirable", Message: "cannot confirm the terminal is safe to stop"}
			}
			stopped := true
			return map[string]any{"stopped": &stopped}, nil
		}
		return map[string]any{"text": "idle", "status": "idle", "to_seq": 1}, nil
	})
	host := &kernelStubHost{FakeBase: base, graph: k, devices: []assistantwire.Device{dev}}
	comp := treehibernate.New(host)

	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root-1"}, t0.Add(-6*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	nodes := []proto.SessionTreeNode{root}
	for _, id := range []string{"refuse-1", "refuse-2", "accept"} {
		child, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
			ParentMachineID: "box", ParentSessionID: "root-1", MachineID: "box", SessionID: id, Title: id,
		}, t0.Add(-6*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		child.ResumeHandle = id
		nodes = append(nodes, child)
	}
	for _, n := range nodes {
		if err := platformtest.PutTreeNode(ctx, k, n, false); err != nil {
			t.Fatal(err)
		}
	}

	comp.RunPass(ctx, t0)
	if stops["refuse-1"] != 1 || stops["refuse-2"] != 1 || stops["accept"] != 0 {
		t.Fatalf("first pass stops = %v, want the two longest idle tried", stops)
	}
	comp.RunPass(ctx, t0.Add(30*time.Second))
	if stops["refuse-1"] != 1 || stops["refuse-2"] != 1 || stops["accept"] != 1 {
		t.Fatalf("second pass stops = %v, want only the child that was starved", stops)
	}
	if got, err := platformtest.GetTreeNode(ctx, k, "box", "accept"); err != nil || got == nil || !got.Hibernated {
		t.Fatalf("accepting child = %+v, err = %v; want hibernated", got, err)
	}

	moved, err := platformtest.GetTreeNode(ctx, k, "box", "refuse-1")
	if err != nil || moved == nil {
		t.Fatal(err)
	}
	moved.ResumeHandle = "refuse-1b"
	if err := platformtest.PutTreeNode(ctx, k, *moved, false); err != nil {
		t.Fatal(err)
	}
	comp.RunPass(ctx, t0.Add(time.Minute))
	if stops["refuse-1b"] != 1 || stops["refuse-2"] != 1 {
		t.Fatalf("after a new runtime handle stops = %v, want the new process asked once and the other still backed off", stops)
	}
}
