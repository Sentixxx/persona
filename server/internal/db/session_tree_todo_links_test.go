package db

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A SessionTree node's To-do lives in task_links (kind session_tree_node, delivery role): written with the node,
// read back as its TodoID, listed by To-do, moved, cleared and carried to a continuation.
func TestSessionTreeTodoBindingUsesTaskLinks(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	createLinkTestTodos(t, d, "todo-a", "todo-b")

	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "root", Title: "Root", TodoID: "todo-a",
	})
	if err != nil || root.TodoID != "todo-a" {
		t.Fatalf("root = %+v, %v", root, err)
	}
	links, err := d.TaskLinks().ListForExternalRef(ctx, sessionTreeTodoLinkKind, SessionTreeTodoLinkRef("box", "root"), nil)
	if err != nil || len(links) != 1 || links[0].TaskID != "todo-a" || links[0].Role != TaskLinkDelivery() || links[0].Label != "Root" {
		t.Fatalf("links = %+v, %v", links, err)
	}
	if got, err := d.SessionTreeGet(ctx, "box", "root"); err != nil || got == nil || got.TodoID != "todo-a" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	listed := func(todo string) []string {
		t.Helper()
		nodes, err := d.SessionTreeListByTodo(ctx, todo)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, n := range nodes {
			ids = append(ids, n.SessionID)
		}
		slices.Sort(ids)
		return ids
	}
	if got := listed("todo-a"); !slices.Equal(got, []string{"root"}) {
		t.Fatalf("by todo-a = %v", got)
	}

	moved := "todo-b"
	n, err := d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "box", SessionID: "root", TodoID: &moved})
	if err != nil || n.TodoID != "todo-b" {
		t.Fatalf("rebind = %+v, %v", n, err)
	}
	if a, b := listed("todo-a"), listed("todo-b"); len(a) != 0 || !slices.Equal(b, []string{"root"}) {
		t.Fatalf("after rebind: a=%v b=%v", a, b)
	}

	// A config change that names no To-do keeps the binding.
	title := "Renamed"
	if n, err = d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "box", SessionID: "root", Title: &title}); err != nil || n.TodoID != "todo-b" {
		t.Fatalf("untouched binding = %+v, %v", n, err)
	}

	cur, err := d.SessionTreeGet(ctx, "box", "root")
	if err != nil || cur == nil {
		t.Fatalf("root before continuation = %+v, %v", cur, err)
	}
	// Continuation requires a stopped predecessor reserved for handover.
	yes := true
	predecessor, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: "root", Hibernated: &yes, HandoverPending: &yes,
	}, cur.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	next, err := d.SessionTreeContinueNode(ctx, "box", "root", predecessor.UpdatedAt, assistantwire.SessionTreeLaunchReservation{
		OperationID: "op-handover", Target: "root-2", Brief: "handover", MachineCap: 8,
	})
	if err != nil || next.TodoID != "todo-b" {
		t.Fatalf("continuation = %+v, %v", next, err)
	}
	if got := listed("todo-b"); !slices.Equal(got, []string{"root", "root-2"}) {
		t.Fatalf("after continuation = %v", got)
	}

	cleared := ""
	if n, err = d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "box", SessionID: "root-2", TodoID: &cleared}); err != nil || n.TodoID != "" {
		t.Fatalf("clear = %+v, %v", n, err)
	}
	if got := listed("todo-b"); !slices.Equal(got, []string{"root"}) {
		t.Fatalf("after clear = %v", got)
	}

	// A To-do that does not exist binds nothing.
	missing := "no-such-todo"
	if n, err = d.SessionTreeUpdateConfig(ctx, proto.SessionTreeConfigRequest{MachineID: "box", SessionID: "root-2", TodoID: &missing}); err != nil || n.TodoID != "" {
		t.Fatalf("missing todo = %+v, %v", n, err)
	}
}

// Upgrading copies each node's former todo_id into task_links (when its To-do exists) and drops the column.
func TestMigrateSessionTreeTodoBindings(t *testing.T) {
	const version = 20261203000000
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('bound', 'Bound')`); err != nil {
		t.Fatal(err)
	}
	for _, n := range []struct{ sid, todo string }{{"with", "bound"}, {"gone", "deleted-todo"}, {"none", ""}} {
		if _, err := d.pool.Exec(ctx, `INSERT INTO session_tree_nodes (machine_id, session_id, root_machine, root_session, depth,
			max_depth, max_active_children, max_tree_active, title, todo_id, created_at, updated_at)
			VALUES ('box', $1, 'box', $1, 0, 2, 2, 4, $1, $2, now(), now())`, n.sid, n.todo); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v <= version }, nil)); err != nil {
		t.Fatal(err)
	}
	var refs []string
	if err := d.pool.QueryRow(ctx, `SELECT coalesce(array_agg(task_id || '@' || external_ref || ':' || role ORDER BY external_ref), '{}')
		FROM task_links WHERE kind = 'session_tree_node'`).Scan(&refs); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(refs, []string{"bound@box/with:delivery"}) {
		t.Fatalf("copied links = %v", refs)
	}
	var hasColumn bool
	if err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'session_tree_nodes' AND column_name = 'todo_id')`).Scan(&hasColumn); err != nil || hasColumn {
		t.Fatalf("todo_id column still present = %v, %v", hasColumn, err)
	}
	// The live reader expects the current schema. Check the migration's own
	// results above before upgrading the rest of the manager tables.
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := d.SessionTreeGet(ctx, "box", "with"); err != nil || got == nil || got.TodoID != "bound" {
		t.Fatalf("migrated node = %+v, %v", got, err)
	}
}
