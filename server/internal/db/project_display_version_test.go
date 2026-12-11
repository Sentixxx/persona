package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The display fingerprint is stable without writes and changes with a write to any table it covers.
func TestProjectDisplayVersionTracksItsTables(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	st := d.Projects()
	version := func() string {
		t.Helper()
		v, err := st.DisplayVersion(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := version()
	if again := version(); again != v {
		t.Fatalf("fingerprint moved without writes: %s -> %s", v, again)
	}
	check := func(name string, write func()) {
		t.Helper()
		write()
		if next := version(); next == v {
			t.Fatalf("%s did not change the fingerprint", name)
		} else {
			v = next
		}
	}
	check("tree row", func() {
		if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root"}); err != nil {
			t.Fatal(err)
		}
	})
	now := time.Now().Truncate(time.Millisecond)
	check("to-do", func() {
		if err := d.CreateTodo(ctx, TodoRow{ID: "display-todo", Title: "Todo", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	})
	check("to-do link", func() {
		if _, err := d.LinkTodoAgent(ctx, "display-todo", "box", "root", "Agent", "/repo", "claude", "", now); err != nil {
			t.Fatal(err)
		}
	})
	check("filing", func() {
		if _, err := d.pool.Exec(ctx, `INSERT INTO session_tree_attachments
			(subject_kind, subject_id, node_machine, node_session, state, source, locked, confidence, reason, candidates, updated_at, pending_move)
			VALUES ('session', '["box","root"]', 'box', 'root', 'held_out', 'user', true, 1, '', ARRAY[]::text[], now(), false)`); err != nil {
			t.Fatal(err)
		}
	})
	check("import removal", func() {
		if _, err := d.pool.Exec(ctx, `INSERT INTO project_import_removals (session_key, removed_at) VALUES ('["box","root"]', now())`); err != nil {
			t.Fatal(err)
		}
	})
}
