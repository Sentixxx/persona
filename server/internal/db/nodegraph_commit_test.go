package db

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/nodegraph"
	wire "github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func testGraphSignal(id wire.SignalID) wire.Signal {
	return wire.Signal{ID: id, Kind: wire.SignalRetryDue, Dst: wire.TodoNodeID(string(id)), IdempotencyKey: wire.IdempotencyKey(id)}
}

func commitGraph(t *testing.T, k nodegraph.Kernel, req wire.CommitRequest) wire.CommitReceipt {
	t.Helper()
	receipt, err := k.Commit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func graphNames[T ~string](names []T) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = string(name)
	}
	return out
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
				if err != nil || len(rows) != 1 || rows[0].Epoch != 0 || !rows[0].ExpiresAt.IsZero() || rows[0].Revision != 7 {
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
			// The lists of known kinds are gone from a new database and from an upgraded one alike.
			if _, err := k.UpsertNode(ctx, wire.Node{ID: wire.NewNodeID("ext.page", "", "x"), State: "ext.draft"}); err != nil {
				t.Fatalf("node of an unlisted kind: %v", err)
			}
		})
	}
}

// A database that holds every name the closed lists allowed, in nodes, connections and signals, upgrades as it is:
// each of those names is well formed, so the grammar that replaces the lists refuses no row and changes none.
func TestNodeGraphOpenVocabulariesUpgrade(t *testing.T) {
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const openVersion = 20261206075231
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < openVersion }, nil)); err != nil {
		t.Fatal(err)
	}
	nodeKinds := []wire.NodeKind{wire.KindSession, wire.KindProject, wire.KindWorktree, wire.KindRepo, wire.KindMachine,
		wire.KindPool, wire.KindTodo, wire.KindInboxItem, wire.KindKBDoc, wire.KindChannel}
	states := []wire.NodeState{wire.StateDormant, wire.StateStarting, wire.StateLive, wire.StateHibernated, wire.StateTerminal, wire.StateActive}
	connKinds := []wire.ConnectionKind{wire.ConnParent, wire.ConnSiblingShare, wire.ConnQuoteGrant, wire.ConnManages, wire.ConnBelongsTo,
		wire.ConnWorkspace, wire.ConnRunsOn, wire.ConnLease, wire.ConnContinues, wire.ConnWorksOn, wire.ConnAttachedTo}
	sources := []wire.EdgeSource{wire.SourceUser, wire.SourceOwnerLock, wire.SourceExplicitBinding, wire.SourceRule, wire.SourceModel,
		wire.SourceRuntime, wire.SourceImport}
	signalKinds := []wire.SignalKind{wire.SignalRetryDue, wire.SignalHibernateDue, wire.SignalHandoverPrompt, wire.SignalHandoverFinish,
		wire.SignalReportDeliver, wire.SignalOutboundDispatch, wire.SignalNodeWake}
	// The lists are still in force here: they refuse a name of our own, and each insert below shows they allowed its names.
	if _, err := d.pool.Exec(ctx, `INSERT INTO nodes (node_id, kind, entity_id) VALUES ('ext.page::x', 'ext.page', 'x')`); err == nil {
		t.Fatal("an unlisted node kind was accepted before the upgrade")
	}
	for _, insert := range []struct {
		sql  string
		args []any
	}{
		// A node of every kind in every state.
		{`INSERT INTO nodes (node_id, kind, entity_id, state)
			SELECT k || '::' || s, k, s, s FROM unnest($1::text[]) k, unnest($2::text[]) s`,
			[]any{graphNames(nodeKinds), graphNames(states)}},
		// A connection of every kind, then one from every source.
		{`INSERT INTO connections (id, src_node_id, dst_node_id, kind, source)
			SELECT 'kind-' || k, 'todo::live', 'todo::active', k, 'runtime' FROM unnest($1::text[]) k`,
			[]any{graphNames(connKinds)}},
		{`INSERT INTO connections (id, src_node_id, dst_node_id, kind, source)
			SELECT 'source-' || s, 'todo::terminal', 'todo::' || st, 'works_on', s FROM unnest($1::text[], $2::text[]) AS pair(s, st)`,
			[]any{graphNames(sources[:len(states)]), graphNames(states)}},
		{`INSERT INTO connections (id, src_node_id, dst_node_id, kind, source)
			SELECT 'source-' || s, 'todo::dormant', 'todo::active', 'works_on', s FROM unnest($1::text[]) s`,
			[]any{graphNames(sources[len(states):])}},
		// A signal of every kind.
		{`INSERT INTO nodegraph_signals (id, kind, dst_node_id, deliver_at, idempotency_key, created_at, updated_at)
			SELECT k, k, 'todo::active', now(), k, now(), now() FROM unnest($1::text[]) k`,
			[]any{graphNames(signalKinds)}},
	} {
		if _, err := d.pool.Exec(ctx, insert.sql, insert.args...); err != nil {
			t.Fatalf("%s: %v", insert.sql, err)
		}
	}

	if err := d.migrate(ctx); err != nil {
		t.Fatalf("upgrade over the listed names: %v", err)
	}
	k, _ := graphKernelForTest(t, d)
	nodes, err := k.ListNodes(ctx, wire.NodeFilter{})
	if err != nil || len(nodes) != len(nodeKinds)*len(states) {
		t.Fatalf("%d nodes after the upgrade, want %d: %v", len(nodes), len(nodeKinds)*len(states), err)
	}
	edges, err := k.ListConnections(ctx, wire.ConnFilter{IncludeExpired: true})
	if err != nil || len(edges) != len(connKinds)+len(sources) {
		t.Fatalf("%d edges after the upgrade, want %d: %v", len(edges), len(connKinds)+len(sources), err)
	}
	signals, err := k.ListSignals(ctx, wire.SignalFilter{})
	if err != nil || len(signals) != len(signalKinds) {
		t.Fatalf("%d signals after the upgrade, want %d: %v", len(signals), len(signalKinds), err)
	}
	// The upgraded database then takes a name no list had, in each of the three tables.
	page := wire.NewNodeID("ext.wiki-page", "", "home")
	commitGraph(t, k, wire.CommitRequest{
		PutNodes: []wire.Node{{ID: page, State: "ext.stale"}},
		PutEdges: []wire.Connection{{Src: page, Dst: wire.TodoNodeID("active"), Kind: "ext.mentions", Source: "ext.sync"}},
		Signals:  []wire.Signal{{Kind: "ext.reindex_due", Dst: page, IdempotencyKey: "reindex-home"}},
	})
}

// The index holds the grammar of the open vocabularies and no list of names: an unlisted kind, state, source or
// permission goes in and comes back, and a malformed one is refused by the store and, behind it, by the tables.
func TestNodeGraphOpenVocabularies(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	k, _ := graphKernelForTest(t, d)
	page := wire.NewNodeID("ext.wiki-page", "space", "home")
	bot := wire.NewNodeID("ext.bot", "", "indexer")
	link := wire.Connection{Src: bot, Dst: page, Kind: "ext.indexes", Source: "ext.sync", Perms: []wire.Perm{"ext.crawl"}}
	due := wire.Signal{Kind: "ext.reindex_due", Src: bot, Dst: page, IdempotencyKey: "reindex-home"}
	commitGraph(t, k, wire.CommitRequest{
		PutNodes: []wire.Node{{ID: page, State: "ext.stale"}, {ID: bot}},
		PutEdges: []wire.Connection{link}, Signals: []wire.Signal{due},
	})
	nodes, err := k.ListNodes(ctx, wire.NodeFilter{Kind: "ext.wiki-page"})
	if err != nil || len(nodes) != 1 || nodes[0].ID != page || nodes[0].Kind != page.Kind || nodes[0].State != "ext.stale" {
		t.Fatalf("nodes of an unlisted kind = %+v, %v", nodes, err)
	}
	edges, err := k.ListConnections(ctx, wire.ConnFilter{Src: &bot, Kind: "ext.indexes"})
	if err != nil || len(edges) != 1 || edges[0].Dst != page || edges[0].Source != "ext.sync" ||
		len(edges[0].Perms) != 1 || edges[0].Perms[0] != "ext.crawl" {
		t.Fatalf("edges of an unlisted kind = %+v, %v", edges, err)
	}
	ds, err := k.ClaimDue(ctx, []wire.SignalKind{"ext.reindex_due"}, "worker", 1, time.Minute)
	if err != nil || len(ds) != 1 || ds[0].Signal.Kind != due.Kind || ds[0].Signal.Src != bot || ds[0].Signal.Dst != page {
		t.Fatalf("claim of an unlisted kind = %+v, %v", ds, err)
	}

	canary := wire.TodoNodeID("canary")
	colon := wire.NewNodeID("ext:page", "", "x")
	for _, bad := range []struct {
		name string
		req  wire.CommitRequest
	}{
		{"node id kind", wire.CommitRequest{PutNodes: []wire.Node{{ID: wire.NewNodeID("Page", "", "x")}}}},
		{"node kind", wire.CommitRequest{PutNodes: []wire.Node{{ID: page, Kind: "wiki page"}}}},
		{"node state", wire.CommitRequest{PutNodes: []wire.Node{{ID: page, State: "stale|fresh"}}}},
		{"edge kind", wire.CommitRequest{PutEdges: []wire.Connection{{Src: bot, Dst: page, Kind: "ext|indexes"}}}},
		{"edge endpoint kind", wire.CommitRequest{PutEdges: []wire.Connection{{Src: bot, Dst: colon, Kind: "ext.indexes"}}}},
		{"edge source", wire.CommitRequest{PutEdges: []wire.Connection{{Src: bot, Dst: page, Kind: "ext.indexes", Source: "Sync"}}}},
		{"edge permission", wire.CommitRequest{PutEdges: []wire.Connection{{Src: bot, Dst: page, Kind: "ext.indexes", Perms: []wire.Perm{"read", ""}}}}},
		{"signal kind", wire.CommitRequest{Signals: []wire.Signal{{Kind: "reindex due", Dst: page, IdempotencyKey: "bad-kind"}}}},
		{"signal dst kind", wire.CommitRequest{Signals: []wire.Signal{{Kind: "ext.reindex_due", Dst: colon, IdempotencyKey: "bad-dst"}}}},
	} {
		bad.req.PutNodes = append([]wire.Node{{ID: canary}}, bad.req.PutNodes...)
		if _, err := k.Commit(ctx, bad.req); !errors.Is(err, nodegraph.ErrInvalid) {
			t.Fatalf("%s: commit = %v, want ErrInvalid", bad.name, err)
		}
		if n, err := k.GetNode(ctx, canary); err != nil || n != nil {
			t.Fatalf("%s: refused commit installed %+v, %v", bad.name, n, err)
		}
	}

	// The tables hold the grammar the code checks: the two agree name by name.
	refused := func(err error) bool {
		var pgErr *pgconn.PgError
		return errors.As(err, &pgErr) && pgErr.Code == "23514"
	}
	for i, name := range []string{
		"a", "ext.wiki-page", "x-1_y.z", "v2", strings.Repeat("a", 64),
		"", "Session", "1st", "_x", ".x", "-x", "a:b", "a|b", "a b", "a/b", "a\n", " a", strings.Repeat("a", 65),
	} {
		_, err := d.pool.Exec(ctx, `INSERT INTO nodes (node_id, kind, entity_id) VALUES ($1, $2, 'probe')`, "probe::"+strconv.Itoa(i), name)
		if wire.ValidName(name) && err != nil || !wire.ValidName(name) && !refused(err) {
			t.Errorf("nodes.kind %q: ValidName = %v, insert = %v", name, wire.ValidName(name), err)
		}
	}
	for _, q := range []string{
		`UPDATE nodes SET state = 'Not Valid'`,
		`UPDATE connections SET kind = 'Not Valid'`,
		`UPDATE connections SET source = 'Not Valid'`,
		`UPDATE nodegraph_signals SET kind = 'Not Valid'`,
		`UPDATE nodegraph_signals SET authority = '[]'`,
		// A signal's delivery state is the queue's own and stays a closed list.
		`UPDATE nodegraph_signals SET state = 'ext.custom'`,
	} {
		if _, err := d.pool.Exec(ctx, q); !refused(err) {
			t.Errorf("%s = %v, want a check violation", q, err)
		}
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
	if err != nil || len(rows) != 1 || rows[0].DeliveredAt.IsZero() || !rows[0].LeaseUntil.IsZero() || rows[0].LeaseOwner != "" {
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
	rows, err := k.ListSignals(ctx, wire.SignalFilter{Dst: &first.Dst, Kind: first.Kind, DueBefore: now, Limit: 1})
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
	if err != nil || len(rows) != 1 || rows[0].LastError.Message != "delivery failed" || !rows[0].LeaseUntil.IsZero() {
		t.Fatalf("attempt limit = %+v, %v", rows, err)
	}
	got, err = k.ClaimDue(ctx, nil, "worker", 10, time.Minute)
	if err != nil || len(got) != 1 || got[0].Signal.ID != later.ID {
		t.Fatalf("later delivery = %+v, %v", got, err)
	}
}
