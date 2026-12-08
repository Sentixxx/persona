package nodegraph

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
)

type testConstraint struct {
	err error
}

func (c testConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnParent}
}

func (c testConstraint) ValidatePut(_ context.Context, g Reader, next nodegraphwire.Connection) error {
	// Ensure Constraint can read through g without deadlocking.
	if _, err := g.ListConnections(context.Background(), nodegraphwire.ConnFilter{Src: &next.Src}); err != nil {
		return err
	}
	return c.err
}

func (c testConstraint) ValidateRemove(_ context.Context, _ Reader, _ nodegraphwire.Connection) error {
	return nil
}

type testSubscriber struct {
	mu   sync.Mutex
	name string
	g    Port
	evs  []nodegraphwire.Event
}

func (s *testSubscriber) Name() string { return s.name }

func (s *testSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	// Verify MemGraph does not hold its lock across Subscriber callbacks.
	_, _ = s.g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	s.mu.Lock()
	s.evs = append(s.evs, ev)
	s.mu.Unlock()
}

type testDecorator struct{}

func (testDecorator) Key() string { return "badge" }

func (testDecorator) DecorateNodes(_ context.Context, ids []nodegraphwire.NodeID) (map[nodegraphwire.NodeID]json.RawMessage, error) {
	out := make(map[nodegraphwire.NodeID]json.RawMessage, len(ids))
	for _, id := range ids {
		out[id] = json.RawMessage(`{"ok":true}`)
	}
	return out, nil
}

type testPolicy struct{}

func (testPolicy) Actions() []nodegraphwire.Action {
	return []nodegraphwire.Action{nodegraphwire.ActionMessage}
}

func (testPolicy) Evaluate(_ context.Context, _ Reader, src, dst nodegraphwire.NodeID, _ nodegraphwire.Action) (nodegraphwire.Decision, bool, error) {
	if src == dst {
		return nodegraphwire.Decision{Allowed: true}, true, nil
	}
	return nodegraphwire.Decision{Allowed: false, Reason: "blocked"}, true, nil
}

func TestMemGraphCRUDHooksAndConcurrency(t *testing.T) {
	ctx := t.Context()
	g := NewMemGraph()
	sub := &testSubscriber{name: "sub", g: g}
	g.RegisterSubscriber(sub)
	g.RegisterDecorator(testDecorator{})
	g.RegisterPolicyHook(testPolicy{})

	rootID := nodegraphwire.SessionNodeID("box", "root")
	p1ID := nodegraphwire.SessionNodeID("box", "p1")
	cID := nodegraphwire.SessionNodeID("box", "c1")

	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{ID: rootID, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{ID: p1ID, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.UpsertNode(ctx, nodegraphwire.Node{ID: cID, State: nodegraphwire.StateActive}); err != nil {
		t.Fatal(err)
	}

	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: cID, Dst: rootID, Kind: nodegraphwire.ConnParent, Source: nodegraphwire.SourceRuntime}); err != nil {
		t.Fatal(err)
	}
	// Replacing single-parent ConnParent replaces rootID with p1ID atomically.
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: cID, Dst: p1ID, Kind: nodegraphwire.ConnParent, Source: nodegraphwire.SourceUser}); err != nil {
		t.Fatal(err)
	}
	conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &cID, Kind: nodegraphwire.ConnParent})
	if err != nil || len(conns) != 1 || conns[0].Dst != p1ID {
		t.Fatalf("ConnParent replace failed: %+v, %v", conns, err)
	}

	dec, err := g.Decorate(ctx, []nodegraphwire.NodeID{cID})
	if err != nil || len(dec[cID]) != 1 || dec[cID][0].Key != "badge" {
		t.Fatalf("Decorate = %+v, %v", dec, err)
	}
	d, err := g.Can(ctx, cID, p1ID, nodegraphwire.ActionMessage)
	if err != nil || d.Allowed || d.Reason != "blocked" {
		t.Fatalf("Can = %+v, %v", d, err)
	}

	wantErr := errors.New("owner_lock")
	g.RegisterConstraint(testConstraint{err: wantErr})
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{Src: cID, Dst: rootID, Kind: nodegraphwire.ConnParent}); !errors.Is(err, wantErr) {
		t.Fatalf("Constraint err = %v, want %v", err, wantErr)
	}
	if len(sub.evs) == 0 {
		t.Fatal("expected subscriber events")
	}

	// Concurrent reads/writes must stay race-free.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			id := nodegraphwire.SessionNodeID("box", string(rune('a'+i)))
			_, _ = g.UpsertNode(ctx, nodegraphwire.Node{ID: id, State: nodegraphwire.StateActive})
			_, _ = g.ListNodes(ctx, nodegraphwire.NodeFilter{})
		})
	}
	wg.Wait()
}

type commitObserver struct {
	observe func(context.Context, Event)
}

func (commitObserver) Name() string                                 { return "commit-observer" }
func (s commitObserver) OnGraphEvent(ctx context.Context, ev Event) { s.observe(ctx, ev) }

func TestMemCommitPublishesAfterInstallingAllWrites(t *testing.T) {
	start := time.Unix(1700000000, 42).UTC()
	g := NewMemGraphWithClock(clocktest.Fixed(start))
	n := Node{ID: nodegraphwire.TodoNodeID("item")}
	s := Signal{Kind: nodegraphwire.SignalNodeWake, Dst: n.ID, IdempotencyKey: "wake"}
	var events []Event
	g.RegisterSubscriber(commitObserver{func(ctx context.Context, ev Event) {
		if got, err := g.GetNode(ctx, n.ID); err != nil || got == nil {
			t.Fatalf("node during event = %+v, %v", got, err)
		}
		if ss, err := g.ListSignals(ctx, SignalFilter{}); err != nil || len(ss) != 1 {
			t.Fatalf("outbox during event = %+v, %v", ss, err)
		}
		events = append(events, ev)
	}})
	req := CommitRequest{PutNodes: []Node{n}, Signals: []Signal{s}, BumpEpoch: []ConnectionID{"missing"},
		Events: []Event{{Kind: nodegraphwire.TreeChanged}, {Kind: nodegraphwire.TurnSettled}}}
	if _, err := g.Commit(t.Context(), req); !errors.Is(err, ErrNotFound) || len(events) != 0 {
		t.Fatalf("failed commit = %v, events = %+v", err, events)
	}
	req.BumpEpoch = nil
	r := mustKernelCommit(t, g, req)
	if !r.CommittedAt.Equal(start) || len(events) != 2 || !events[0].Timestamp.Equal(start) ||
		events[0].Kind != req.Events[0].Kind || events[1].Kind != req.Events[1].Kind ||
		events[0].ID == events[1].ID || events[0].Seq >= events[1].Seq {
		t.Fatalf("committed at %v, events = %+v", r.CommittedAt, events)
	}
}

func TestMemSignalRetryDiscardAndFilters(t *testing.T) {
	ctx := t.Context()
	start := time.Unix(1700000000, 0).UTC()
	clk := clocktest.NewFake(start)
	g := NewMemGraphWithClock(clk)
	a, b := nodegraphwire.TodoNodeID("a"), nodegraphwire.TodoNodeID("b")
	first := Signal{ID: "a", Dst: a, Kind: nodegraphwire.SignalNodeWake, IdempotencyKey: "wake", MaxAttempts: 2}
	second := Signal{ID: "b", Dst: b, Kind: nodegraphwire.SignalRetryDue, IdempotencyKey: "retry"}
	mustKernelCommit(t, g, CommitRequest{Signals: []Signal{second, first}})
	d := mustKernelClaim(t, g)
	if d.Signal.ID != first.ID {
		t.Fatalf("first due = %v", d.Signal.ID)
	}
	if err := g.RetryAfter(ctx, d.Claim, time.Minute, "busy"); err != nil {
		t.Fatal(err)
	}
	kinds := []SignalKind{first.Kind}
	if ds, err := g.ClaimDue(ctx, kinds, "w", 1, time.Minute); err != nil || len(ds) != 0 {
		t.Fatalf("early retry = %+v, %v", ds, err)
	}
	f := SignalFilter{Dst: &b, Kind: second.Kind, State: nodegraphwire.SignalPending,
		IdempotencyKey: second.IdempotencyKey, DueBefore: start, Limit: 1}
	if ss, err := g.ListSignals(ctx, f); err != nil || len(ss) != 1 || ss[0].ID != second.ID {
		t.Fatalf("filtered outbox = %+v, %v", ss, err)
	}
	d = mustKernelClaim(t, g)
	if err := g.Discard(ctx, d.Claim, nodegraphwire.SignalPending, "invalid state"); err == nil {
		t.Fatal("discard accepted a pending state")
	}
	if err := g.Discard(ctx, d.Claim, nodegraphwire.SignalCancelled, "cancel"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	d = mustKernelClaim(t, g)
	if d.Signal.LastError.Message != "busy" || d.Signal.Attempts != 2 || d.Signal.Generation != 2 {
		t.Fatalf("second attempt = %+v", d.Signal)
	}
	if err := g.RetryAfter(ctx, d.Claim, time.Second, "limit"); err != nil {
		t.Fatal(err)
	}
	rows, err := g.ListSignals(ctx, SignalFilter{})
	if err != nil || len(rows) != 2 || rows[0].State != nodegraphwire.SignalCancelled ||
		rows[1].State != nodegraphwire.SignalDead || rows[1].LastError.Message != "limit" || !rows[1].LeaseUntil.IsZero() {
		t.Fatalf("final outbox = %+v, %v", rows, err)
	}
}

func TestMemSignalSnapshotsOwnMutableFields(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC()
	g := NewMemGraphWithClock(clocktest.Fixed(start))
	expiry := start.Add(time.Hour)
	req := Signal{Kind: nodegraphwire.SignalNodeWake, Dst: nodegraphwire.TodoNodeID("wake"), IdempotencyKey: "wake", Payload: nodegraphwire.OpaqueJSON(`"ok"`),
		Authority: Authority{ExpiresAt: expiry, Chain: []GrantHop{{Edge: "grant"}}, Perms: []Perm{nodegraphwire.PermRead}}}
	mustKernelCommit(t, g, CommitRequest{Signals: []Signal{req}})
	req.Authority.Chain[0].Edge = ""
	req.Payload[1] = 'x'
	d := mustKernelClaim(t, g)
	d.Signal.LeaseUntil = start
	d.Signal.Authority.ExpiresAt = start
	d.Signal.Authority.Perms[0] = nodegraphwire.PermManage
	rows, err := g.ListSignals(t.Context(), SignalFilter{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("signals = %+v, %v", rows, err)
	}
	got := rows[0]
	if !got.LeaseUntil.Equal(start.Add(time.Minute)) || !got.Authority.ExpiresAt.Equal(start.Add(time.Hour)) ||
		got.Authority.Chain[0].Edge != "grant" || got.Authority.Perms[0] != nodegraphwire.PermRead || string(got.Payload) != `"ok"` {
		t.Fatalf("aliased signal = %+v", got)
	}
}

func TestMemClockRange(t *testing.T) {
	for _, ns := range []int64{math.MinInt64, -1, 1, math.MaxInt64} {
		want := time.Unix(0, ns).UTC()
		g := NewMemGraphWithClock(clocktest.Fixed(want))
		if got := mustKernelCommit(t, g, CommitRequest{}).CommittedAt; !got.Equal(want) {
			t.Fatalf("committed at %v, want %v", got, want)
		}
	}
}

func TestMemReplacingEdgeIDRevokesOldGrant(t *testing.T) {
	g := NewMemGraph()
	edge := Connection{ID: "old", Kind: nodegraphwire.ConnQuoteGrant,
		Src: nodegraphwire.TodoNodeID("owner"), Dst: nodegraphwire.TodoNodeID("reader"), Perms: []Perm{nodegraphwire.PermRead}}
	mustKernelCommit(t, g, CommitRequest{PutEdges: []Connection{edge}})
	old := Authority{Principal: edge.Src, Target: edge.Dst, Action: nodegraphwire.ActionRead,
		Perms: edge.Perms, Chain: []GrantHop{{Edge: edge.ID}}}
	edge.ID = "new"
	mustKernelCommit(t, g, CommitRequest{PutEdges: []Connection{edge}})
	if d, err := g.Verify(t.Context(), old); d.Allowed || !errors.Is(err, ErrNotFound) {
		t.Fatalf("retired grant = %+v, %v", d, err)
	}
	if rows, err := g.ListConnections(t.Context(), ConnFilter{IncludeExpired: true}); err != nil || len(rows) != 1 || rows[0].ID != edge.ID {
		t.Fatalf("after replacing edge ID = %+v, %v", rows, err)
	}
}
