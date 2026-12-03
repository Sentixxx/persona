package db

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestProjectObservedSessionHistoryAndLock(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	store := d.Projects()
	root := sessiontree.NodeKey{MachineID: "box", SessionID: "main"}
	if err := store.InitializeProjectTree(ctx, root.MachineID, root.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO node_sessions (machine_id, session_id, cwd)
		VALUES ('box','worker','/work'),('box','lead','/work')`); err != nil {
		t.Fatal(err)
	}
	rows, err := store.KnownProjectSessions(ctx, [2]string{}, 10)
	if err != nil || len(rows) != 2 || rows[0].SessionID != "lead" || rows[1].SessionID != "worker" || rows[1].Cwd != "/work" {
		t.Fatalf("saved sessions: %+v, %v", rows, err)
	}
	for _, row := range rows {
		if changed, err := store.RegisterObservedSession(ctx, row, root); err != nil || !changed {
			t.Fatalf("observe %s: %t, %v", row.SessionID, changed, err)
		}
		if changed, err := store.RegisterObservedSession(ctx, row, root); err != nil || changed {
			t.Fatalf("reobserve %s: %t, %v", row.SessionID, changed, err)
		}
	}
	subject, err := ResolveProjectSubject("session", ProjectSessionKey("box", "worker"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{State: "held_out", Source: "user"}),
		"owner", acceptProjectTestDecision); err != nil {
		t.Fatal(err)
	}
	if changed, err := store.RegisterObservedSession(ctx, proto.Session{MachineID: "box", SessionID: "worker"},
		sessiontree.NodeKey{MachineID: "box", SessionID: "lead"}); err != nil || changed {
		t.Fatalf("late link changed hold-out: %t, %v", changed, err)
	}
	node, err := d.SessionTreeGet(ctx, "box", "worker")
	if err != nil || node == nil || !node.Observed || node.ParentSessionID != "main" || node.ResumeHandle != "" {
		t.Fatalf("held-out worker: %+v, %v", node, err)
	}
}
