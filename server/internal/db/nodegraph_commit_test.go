package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/nodegraph"
	wire "github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func testGraphSignal(id wire.SignalID) wire.Signal {
	return wire.Signal{ID: id, Kind: wire.SignalRetryDue, IdempotencyKey: wire.IdempotencyKey(id)}
}

func commitGraph(t *testing.T, k nodegraph.Kernel, req wire.CommitRequest) wire.CommitReceipt {
	t.Helper()
	receipt, err := k.Commit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func graphTestTime() time.Time { return time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC) }

func graphKernelForTest(t *testing.T, d *DB) (*nodegraph.StoreAdapter, *clocktest.Fake) {
	t.Helper()
	c := clocktest.NewFake(graphTestTime())
	return nodegraph.NewStoreAdapterWithClock(nodegraph.NewDBBackingWithIndex(nil, nil, nil,
		func() nodegraph.GraphIndexBacking { return d.NodeGraph() }), c), c
}

func TestNodeGraphSignalsMigration(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		name := "empty"
		if upgrade {
			name = "populated index"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			d, err := Attach(ctx, freshDatabase(t), ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if upgrade {
				const signalsVersion = 20261206041919
				if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < signalsVersion }, nil)); err != nil {
					t.Fatal(err)
				}
				_, err := d.pool.Exec(ctx, `INSERT INTO nodes (node_id,kind,entity_id) VALUES
					('todo::first','todo','first'), ('todo::second','todo','second');
					INSERT INTO connections (id,src_node_id,dst_node_id,kind,source,revision)
					VALUES ('old','todo::first','todo::second','parent','runtime',7)`)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := d.migrate(ctx); err != nil {
				t.Fatal(err)
			}
			k, _ := graphKernelForTest(t, d)
			if upgrade {
				n, err := k.GetNode(ctx, wire.TodoNodeID("first"))
				if err != nil || n == nil || n.Revision != 1 {
					t.Fatalf("upgraded node = %+v, %v", n, err)
				}
				rows, err := k.ListConnections(ctx, wire.ConnFilter{})
				if err != nil || len(rows) != 1 || rows[0].Epoch != 0 || rows[0].ExpiresAt != nil || rows[0].Revision != 7 {
					t.Fatalf("upgraded edge = %+v, %v", rows, err)
				}
			}
			lease := wire.Connection{Src: wire.TodoNodeID("first"), Dst: wire.TodoNodeID("second"), Kind: wire.ConnLease}
			r := commitGraph(t, k, wire.CommitRequest{PutEdges: []wire.Connection{lease}, Signals: []wire.Signal{testGraphSignal("first")}})
			if len(r.Edges) != 1 || len(r.Signals) != 1 {
				t.Fatalf("receipt = %+v", r)
			}
			if _, err := d.pool.Exec(ctx, `UPDATE nodegraph_signals SET state = 'invalid'`); err == nil {
				t.Fatal("invalid signal state was accepted")
			}
		})
	}
}

func TestNodeGraphCommitCAS(t *testing.T) {
	ctx := t.Context()
	k, _ := graphKernelForTest(t, open(t))
	node := wire.Node{ID: wire.TodoNodeID("task")}
	edge := wire.Connection{ID: "lease", Src: node.ID, Dst: wire.MachineNodeID("runner"), Kind: wire.ConnLease}
	r := commitGraph(t, k, wire.CommitRequest{PutNodes: []wire.Node{node}, PutEdges: []wire.Connection{edge}})
	if len(r.Nodes) != 1 || *r.Nodes[0].ExpectedRevision != 1 || len(r.Edges) != 1 || *r.Edges[0].ExpectedEpoch != 0 {
		t.Fatalf("initial receipt = %+v", r)
	}
	check := r.Edges[0]
	check.ID = "" // Address the same edge by its natural key.
	commitGraph(t, k, wire.CommitRequest{CheckNodes: r.Nodes, CheckEdges: []wire.EdgeCheck{check},
		PutNodes: []wire.Node{node}, BumpEpoch: []wire.ConnectionID{edge.ID}})
	for _, req := range []wire.CommitRequest{
		{CheckNodes: r.Nodes},
		{CheckEdges: []wire.EdgeCheck{check}},
	} {
		req.Signals = []wire.Signal{testGraphSignal("rejected")}
		if _, err := k.Commit(ctx, req); !errors.Is(err, nodegraph.ErrConflict) {
			t.Fatalf("stale commit = %v", err)
		}
	}
	check.ExpectedRevision = nil
	if _, err := k.Commit(ctx, wire.CommitRequest{CheckEdges: []wire.EdgeCheck{check}}); !errors.Is(err, nodegraph.ErrFenced) {
		t.Fatalf("stale epoch = %v", err)
	}
	// A failure after a node upsert must also roll back that earlier write.
	if _, err := k.Commit(ctx, wire.CommitRequest{PutNodes: []wire.Node{node},
		BumpEpoch: []wire.ConnectionID{"missing"}, Signals: []wire.Signal{testGraphSignal("rejected")}}); !errors.Is(err, nodegraph.ErrNotFound) {
		t.Fatalf("missing bump target = %v", err)
	}
	n, err := k.GetNode(ctx, node.ID)
	if err != nil || n == nil || n.Revision != 2 {
		t.Fatalf("rolled-back revision = %+v, %v", n, err)
	}
	signals, err := k.ListSignals(ctx, wire.SignalFilter{})
	if err != nil || len(signals) != 0 {
		t.Fatalf("rolled-back signals = %+v, %v", signals, err)
	}

	// Concurrent writers with the same precondition cannot both advance the revision.
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := k.Commit(ctx, wire.CommitRequest{
				CheckNodes: []wire.NodeCheck{{ID: n.ID, ExpectedRevision: &n.Revision}},
				PutNodes:   []wire.Node{node},
			})
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if !(first == nil && errors.Is(second, nodegraph.ErrConflict) || second == nil && errors.Is(first, nodegraph.ErrConflict)) {
		t.Fatalf("concurrent CAS results = %v, %v", first, second)
	}
}

func TestNodeGraphClaimDueSkipsLocked(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	k, _ := graphKernelForTest(t, d)
	commitGraph(t, k, wire.CommitRequest{Signals: []wire.Signal{testGraphSignal("a"), testGraphSignal("b"), testGraphSignal("c")}})
	tx, err := connectTestDB(t).pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT id FROM nodegraph_signals WHERE id = 'a' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		rows []wire.Delivery
		err  error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, owner := range []wire.LeaseOwner{"one", "two"} {
		go func() {
			<-start
			rows, err := k.ClaimDue(queryCtx, []wire.SignalKind{wire.SignalRetryDue}, owner, 1, time.Minute)
			results <- result{rows, err}
		}()
	}
	close(start)
	seen := map[wire.SignalID]bool{}
	for range 2 {
		r := <-results
		if r.err != nil || len(r.rows) != 1 {
			t.Fatalf("claim with first row locked = %+v, %v", r.rows, r.err)
		}
		seen[r.rows[0].Signal.ID] = true
	}
	if !seen["b"] || !seen["c"] {
		t.Fatalf("claimed IDs = %v", seen)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := k.ClaimDue(ctx, nil, "three", 3, time.Minute)
	if err != nil || len(rows) != 1 || rows[0].Signal.ID != "a" {
		t.Fatalf("claim after unlock = %+v, %v", rows, err)
	}
}

func TestNodeGraphSignalRedeliveryAndAck(t *testing.T) {
	ctx := t.Context()
	k, c := graphKernelForTest(t, open(t))
	s := testGraphSignal("work")
	s.Dst = wire.TodoNodeID("task")
	s.CorrelationID = "turn"
	s.Payload = []byte(`{"attempt": 1}`)
	s.Authority = wire.Authority{Target: s.Dst, Action: wire.ActionRead}
	r := commitGraph(t, k, wire.CommitRequest{Signals: []wire.Signal{s}})
	collision := s
	collision.IdempotencyKey = "different"
	if _, err := k.Commit(ctx, wire.CommitRequest{Signals: []wire.Signal{collision}}); !errors.Is(err, nodegraph.ErrDuplicateSignal) {
		t.Fatalf("reused signal ID with different key = %v", err)
	}
	s.ID = "replay"
	replay := commitGraph(t, k, wire.CommitRequest{Signals: []wire.Signal{s}})
	if len(replay.Signals) != 1 || replay.Signals[0] != r.Signals[0] {
		t.Fatalf("idempotent replay = %+v", replay)
	}
	claim := func(owner wire.LeaseOwner, want int) wire.Claim {
		t.Helper()
		rows, err := k.ClaimDue(ctx, nil, owner, 10, time.Minute)
		if err != nil || len(rows) != 1 || rows[0].Signal.Attempts != want || rows[0].Signal.LeaseOwner != owner ||
			rows[0].Signal.CorrelationID != s.CorrelationID || rows[0].Signal.Authority.Target != s.Dst {
			t.Fatalf("delivery %d = %+v, %v", want, rows, err)
		}
		return rows[0].Claim
	}
	first := claim("one", 1)
	c.Advance(time.Minute)
	if err := k.RetryAfter(ctx, first, 0, "late"); !errors.Is(err, nodegraph.ErrInvalidClaim) {
		t.Fatalf("retry at deadline = %v", err)
	}
	second := claim("two", 2)
	if second.Generation <= first.Generation {
		t.Fatalf("generations %d then %d", first.Generation, second.Generation)
	}
	req := wire.CommitRequest{Ack: &first, Signals: []wire.Signal{testGraphSignal("next")}}
	if _, err := k.Commit(ctx, req); !errors.Is(err, nodegraph.ErrInvalidClaim) {
		t.Fatalf("stale acknowledgment = %v", err)
	}
	if err := k.Discard(ctx, first, wire.SignalCancelled, "late"); !errors.Is(err, nodegraph.ErrInvalidClaim) {
		t.Fatalf("stale discard = %v", err)
	}
	if err := k.RetryAfter(ctx, second, time.Minute, "busy"); err != nil {
		t.Fatal(err)
	}
	if rows, err := k.ClaimDue(ctx, nil, "three", 1, time.Minute); err != nil || len(rows) != 0 {
		t.Fatalf("early delivery = %+v, %v", rows, err)
	}
	c.Advance(time.Minute)
	third := claim("three", 3)
	req.Ack = &third
	commitGraph(t, k, req)
	rows, err := k.ListSignals(ctx, wire.SignalFilter{Dst: &s.Dst, State: wire.SignalDelivered, IdempotencyKey: s.IdempotencyKey})
	if err != nil || len(rows) != 1 || rows[0].DeliveredAt == nil || rows[0].LeaseUntil != nil || rows[0].LeaseOwner != "" {
		t.Fatalf("delivered signal = %+v, %v", rows, err)
	}
}

func TestNodeGraphSignalEpochFencing(t *testing.T) {
	ctx := t.Context()
	k, c := graphKernelForTest(t, open(t))
	lease := wire.Connection{ID: "lease", Src: wire.TodoNodeID("task"), Dst: wire.MachineNodeID("worker"), Kind: wire.ConnLease, Epoch: 4}
	a, b := testGraphSignal("a"), testGraphSignal("b")
	a.LeaseEdge, b.LeaseEdge = lease.ID, lease.ID
	a.Epoch, b.Epoch = 4, 4
	commitGraph(t, k, wire.CommitRequest{PutEdges: []wire.Connection{lease}, Signals: []wire.Signal{a, b}})
	held, err := k.ClaimDue(ctx, nil, "first", 1, time.Minute)
	if err != nil || len(held) != 1 {
		t.Fatalf("first claim = %+v, %v", held, err)
	}
	commitGraph(t, k, wire.CommitRequest{BumpEpoch: []wire.ConnectionID{lease.ID}})
	effect := wire.Node{ID: wire.TodoNodeID("effect")}
	if _, err := k.Commit(ctx, wire.CommitRequest{Ack: &held[0].Claim, PutNodes: []wire.Node{effect}}); !errors.Is(err, nodegraph.ErrFenced) {
		t.Fatalf("ack after revocation = %v", err)
	}
	if n, err := k.GetNode(ctx, effect.ID); err != nil || n != nil {
		t.Fatalf("revoked effect persisted: %+v, %v", n, err)
	}
	c.Advance(time.Minute)
	commitGraph(t, k, wire.CommitRequest{Signals: []wire.Signal{testGraphSignal("z")}})
	live, err := k.ClaimDue(ctx, nil, "second", 1, time.Minute)
	if err != nil || len(live) != 1 || live[0].Signal.ID != "z" {
		t.Fatalf("claim through fenced backlog = %+v, %v", live, err)
	}
	fenced, err := k.ListSignals(ctx, wire.SignalFilter{State: wire.SignalFenced})
	if err != nil || len(fenced) != 2 {
		t.Fatalf("fenced = %+v, %v", fenced, err)
	}
	if err := k.Discard(ctx, live[0].Claim, wire.SignalCancelled, "stopped"); err != nil {
		t.Fatal(err)
	}
}

func TestNodeGraphCommitPersistsNodePayloads(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	k, _ := graphKernelForTest(t, d)
	record := wire.Node{ID: wire.TodoNodeID("payload"), Meta: []byte(`{"subject":"meeting"}`)}
	commitGraph(t, k, wire.CommitRequest{PutNodes: []wire.Node{record}})
	got, err := k.GetNode(ctx, record.ID)
	if err != nil || got == nil || !json.Valid(got.Meta) {
		t.Fatalf("node payload = %+v, %v", got, err)
	}
	var payload map[string]string
	if err := json.Unmarshal(got.Meta, &payload); err != nil || payload["subject"] != "meeting" {
		t.Fatalf("node payload = %s, %v", got.Meta, err)
	}

	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "session"})
	if err != nil {
		t.Fatal(err)
	}
	root.RetryCount = 2
	root.RetryAnchor = "turn"
	next := nodegraph.GraphNodeFromSessionTreeNode(root, false)
	req := wire.CommitRequest{PutNodes: []wire.Node{next}, Signals: []wire.Signal{testGraphSignal("retry")}}
	commitGraph(t, k, req)
	root.RetryCount = 3
	// The invalid outbox entry fails after the session and graph writes.
	req.PutNodes[0] = nodegraph.GraphNodeFromSessionTreeNode(root, false)
	req.Signals[0].Kind = ""
	if _, err := k.Commit(ctx, req); err == nil {
		t.Fatal("invalid signal accepted")
	}
	saved, err := d.SessionTreeGet(ctx, root.MachineID, root.SessionID)
	if err != nil || saved == nil || saved.RetryCount != 2 || saved.RetryAnchor != "turn" {
		t.Fatalf("session retry = %+v, %v", saved, err)
	}
	got, err = k.GetNode(ctx, next.ID)
	if err != nil || got == nil {
		t.Fatalf("session graph node = %+v, %v", got, err)
	}
	snapshot, ok := nodegraph.SessionTreeNodeFromGraphNode(*got)
	if !ok || snapshot.RetryCount != saved.RetryCount {
		t.Fatalf("hydrated node = %+v", snapshot)
	}
}

func TestNodeGraphSignalAttemptLimitAndFilters(t *testing.T) {
	ctx := t.Context()
	k, c := graphKernelForTest(t, open(t))
	first, later := testGraphSignal("first"), testGraphSignal("later")
	now := graphTestTime()
	first.Dst = wire.TodoNodeID("target")
	first.MaxAttempts = 1
	later.Kind = wire.SignalNodeWake
	later.DeliverAt = now.Add(time.Hour)
	commitGraph(t, k, wire.CommitRequest{Signals: []wire.Signal{first, later}})
	rows, err := k.ListSignals(ctx, wire.SignalFilter{Dst: &first.Dst, Kind: first.Kind, DueBefore: &now, Limit: 1})
	if err != nil || len(rows) != 1 || rows[0].ID != first.ID {
		t.Fatalf("filtered signals = %+v, %v", rows, err)
	}
	if got, err := k.ClaimDue(ctx, []wire.SignalKind{later.Kind}, "worker", 1, time.Minute); err != nil || len(got) != 0 {
		t.Fatalf("future kind = %+v, %v", got, err)
	}
	got, err := k.ClaimDue(ctx, []wire.SignalKind{first.Kind}, "worker", 1, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("first attempt = %+v, %v", got, err)
	}
	if err := k.RetryAfter(ctx, got[0].Claim, time.Second, "delivery failed"); err != nil {
		t.Fatal(err)
	}
	c.Advance(time.Hour)
	rows, err = k.ListSignals(ctx, wire.SignalFilter{State: wire.SignalDead})
	if err != nil || len(rows) != 1 || rows[0].LastError != "delivery failed" || rows[0].LeaseUntil != nil {
		t.Fatalf("attempt limit = %+v, %v", rows, err)
	}
	got, err = k.ClaimDue(ctx, nil, "worker", 10, time.Minute)
	if err != nil || len(got) != 1 || got[0].Signal.ID != later.ID {
		t.Fatalf("later delivery = %+v, %v", got, err)
	}
}
