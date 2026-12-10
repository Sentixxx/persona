package db

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func putGraphListTestSession(t *testing.T, d *DB) nodegraphwire.NodeID {
	t.Helper()
	if _, err := d.SessionTreeUpsertRoot(t.Context(), proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "root",
		Title:     "Original title",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
	}); err != nil {
		t.Fatal(err)
	}
	return nodegraphwire.SessionNodeID("box", "root")
}

func TestGraphListCacheHitAndCopies(t *testing.T) {
	d := open(t)
	id := putGraphListTestSession(t, d)
	traced, log := tracedDB(t, os.Getenv("PERSONA_TEST_DATABASE_URL"))
	ctx := t.Context()
	filter := nodegraphwire.NodeFilter{Kind: nodegraphwire.KindSession}
	first, err := traced.NodeGraph().ListGraphNodes(ctx, filter)
	if err != nil || len(first) != 1 || first[0].ID != id || len(first[0].Meta) == 0 {
		t.Fatalf("first list = %v, err = %v", first, err)
	}
	log.take()
	want := first[0]
	want.Labels = maps.Clone(first[0].Labels)
	want.Meta = slices.Clone(first[0].Meta)
	first[0].Labels["tree_kind"] = "changed"
	first[0].Meta[0] = '!'
	first[0].ID = nodegraphwire.NodeID{}

	second, err := traced.NodeGraph().ListGraphNodes(ctx, filter)
	if err != nil || len(second) != 1 {
		t.Fatalf("second list = %v, err = %v", second, err)
	}
	if got := log.take(); !slices.Equal(got, []string{"SELECT"}) {
		t.Fatalf("cache hit executed %v, want a single validation SELECT", got)
	}
	if n := second[0]; !reflect.DeepEqual(n, want) {
		t.Fatalf("caller mutations reached cached node: %+v", n)
	}
}

func TestGraphListCacheInvalidatesOnRawWrites(t *testing.T) {
	d := open(t)
	id := putGraphListTestSession(t, d)
	writer := connectTestDB(t)
	ctx := t.Context()
	list := func() []nodegraphwire.Node {
		t.Helper()
		nodes, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return nodes
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if tag, err := writer.pool.Exec(ctx, sql, args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("raw write: %v, err = %v", tag, err)
		}
	}
	find := func(nodes []nodegraphwire.Node, id nodegraphwire.NodeID) (nodegraphwire.Node, bool) {
		for _, n := range nodes {
			if n.ID == id {
				return n, true
			}
		}
		return nodegraphwire.Node{}, false
	}
	if _, ok := find(list(), id); !ok {
		t.Fatal("cache did not load the seeded session")
	}

	exec(`UPDATE nodes SET labels = '{"cache_test":"updated"}' WHERE node_id = $1`, id.String())
	if n, ok := find(list(), id); !ok || n.Labels["cache_test"] != "updated" {
		t.Fatalf("node update did not invalidate cache: %+v", n)
	}

	exec(`UPDATE session_tree_nodes SET title = 'Updated title' WHERE machine_id = 'box' AND session_id = 'root'`)
	n, _ := find(list(), id)
	var session proto.SessionTreeNode
	if err := json.Unmarshal(n.Meta, &session); err != nil || session.Title != "Updated title" {
		t.Fatalf("session tree update did not invalidate cache: title = %q, err = %v", session.Title, err)
	}

	todo := nodegraphwire.TodoNodeID("new")
	exec(`INSERT INTO nodes (node_id, kind, entity_id) VALUES ($1, 'todo', 'new')`, todo.String())
	if _, ok := find(list(), todo); !ok {
		t.Fatal("insert did not invalidate cache")
	}
	exec(`DELETE FROM nodes WHERE node_id = $1`, todo.String())
	if _, ok := find(list(), todo); ok {
		t.Fatal("delete did not invalidate cache")
	}
}

func TestGraphListCacheFiltersMatchSQL(t *testing.T) {
	d := open(t)
	putGraphListTestSession(t, d)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO nodes (node_id, kind, scope, entity_id, labels) VALUES
			('worktree:other:z', 'worktree', 'box', 'z', '{"role":"worker","name":""}'),
			('worktree:box:a', 'worktree', 'box', 'a', '{"role":"worker","name":null}'),
			('worktree:other:b', 'worktree', 'other', 'b', '{"role":"worker"}'),
			('todo::work', 'todo', '', 'work', '{"role":"worker","name":"named"}')`); err != nil {
		t.Fatal(err)
	}
	uncached := &NodeGraphStore{pool: d.pool}
	for _, tc := range []struct {
		name   string
		filter nodegraphwire.NodeFilter
	}{
		{"all", nodegraphwire.NodeFilter{}},
		{"kind", nodegraphwire.NodeFilter{Kind: nodegraphwire.KindWorktree}},
		{"scope", nodegraphwire.NodeFilter{Scope: "box"}},
		{"labels", nodegraphwire.NodeFilter{Labels: map[string]string{"role": "worker"}}},
		{"all filters", nodegraphwire.NodeFilter{Kind: nodegraphwire.KindWorktree, Scope: "box", Labels: map[string]string{"role": "worker", "name": ""}}},
		{"missing and null labels", nodegraphwire.NodeFilter{Labels: map[string]string{"name": ""}}},
		{"no matches", nodegraphwire.NodeFilter{Labels: map[string]string{"missing": ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := uncached.ListGraphNodes(ctx, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.NodeGraph().ListGraphNodes(ctx, tc.filter)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("cached list = %+v, err = %v, want SQL list %+v", got, err, want)
			}
		})
	}
}

// A To-do binding lives in task_links, not in the graph tables; releasing it must still refresh the cached TodoID.
func TestGraphListCacheSeesTodoBindingRelease(t *testing.T) {
	d := open(t)
	id := putGraphListTestSession(t, d)
	ctx := t.Context()
	now := time.Now().Truncate(time.Millisecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "cache-todo", Title: "Todo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	todoOf := func() string {
		t.Helper()
		nodes, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{Kind: nodegraphwire.KindSession})
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			if n.ID == id {
				var tn proto.SessionTreeNode
				if err := json.Unmarshal(n.Meta, &tn); err != nil {
					t.Fatal(err)
				}
				return tn.TodoID
			}
		}
		t.Fatal("session missing from listing")
		return ""
	}
	if got := todoOf(); got != "" {
		t.Fatalf("unbound TodoID = %q", got)
	}
	if _, err := d.LinkTodoAgent(ctx, "cache-todo", "box", "root", "Agent", "/repo", "claude", "", now); err != nil {
		t.Fatal(err)
	}
	if got := todoOf(); got != "cache-todo" {
		t.Fatalf("bound TodoID = %q, want cache-todo", got)
	}
	if err := d.ReleaseTodoAgent(ctx, "cache-todo", "box", "root", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := todoOf(); got != "" {
		t.Fatalf("released TodoID = %q, want none (stale cache)", got)
	}
}

// A row whose labels only a filtered query can skip must not break filtered listings, as it did not before caching.
func TestGraphListCacheFallsBackOnUndecodableRow(t *testing.T) {
	d := open(t)
	id := putGraphListTestSession(t, d)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO nodes (node_id, kind, entity_id, labels)
		VALUES ('todo::odd', 'todo', 'odd', '{"count":1}')`); err != nil {
		t.Fatal(err)
	}
	// Any column a filtered query never scanned, not only labels: pgx cannot scan infinity into time.Time.
	if _, err := d.pool.Exec(ctx, `INSERT INTO nodes (node_id, kind, entity_id, created_at)
		VALUES ('todo::forever', 'todo', 'forever', 'infinity'::timestamptz)`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second call takes the remembered-uncacheable path
		nodes, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{Kind: nodegraphwire.KindSession})
		if err != nil || len(nodes) != 1 || nodes[0].ID != id {
			t.Fatalf("session listing = %v, err = %v", nodes, err)
		}
		if _, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{}); err == nil {
			t.Fatal("unfiltered listing decoded a non-string label")
		}
	}
	if _, err := d.pool.Exec(ctx, `DELETE FROM nodes WHERE node_id IN ('todo::odd', 'todo::forever')`); err != nil {
		t.Fatal(err)
	}
	if nodes, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{}); err != nil || len(nodes) == 0 {
		t.Fatalf("listing after removing the row = %v, err = %v", nodes, err)
	}
}

func TestGraphListCacheLockHonoursContext(t *testing.T) {
	c := &graphListCache{}
	if err := c.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := c.lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting on a held cache lock = %v, want deadline exceeded", err)
	}
	c.unlock()
	if err := c.lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.unlock()
}

// One session whose stored payload does not decode must not break listings of other scopes, which the old
// per-filter hydration never read it for.
func TestGraphListCacheFallsBackOnUndecodableSession(t *testing.T) {
	d := open(t)
	id := putGraphListTestSession(t, d)
	ctx := t.Context()
	if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "other", SessionID: "bad", Title: "Bad",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE session_tree_nodes SET directories = '{}'::jsonb
		WHERE machine_id = 'other' AND session_id = 'bad'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		nodes, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{Scope: "box"})
		if err != nil || !slices.ContainsFunc(nodes, func(n nodegraphwire.Node) bool { return n.ID == id }) {
			t.Fatalf("box listing = %v, err = %v", nodes, err)
		}
		if _, err := d.NodeGraph().ListGraphNodes(ctx, nodegraphwire.NodeFilter{}); err == nil {
			t.Fatal("unfiltered listing decoded the bad session payload")
		}
	}
}
