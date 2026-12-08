package db

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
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

func TestSessionTreeInsertObservedPreservesFieldsAndGraphLabel(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "local", SessionID: "root", Title: "Root",
	}); err != nil {
		t.Fatal(err)
	}
	act := time.Date(2026, 12, 8, 12, 30, 0, 0, time.UTC)
	saved, err := d.SessionTreeInsertObserved(ctx, proto.SessionTreeNode{
		MachineID:          "devbox",
		SessionID:          "agy-herdr-core-t1q8",
		ParentMachineID:    "local",
		ParentSessionID:    "root",
		RootMachineID:      "local",
		RootSessionID:      "root",
		Depth:              1,
		State:              proto.SessionTreeStateArchived,
		Hibernated:         true,
		Observed:           true,
		ObservedActivityAt: act,
		ResumeHandle:       "should-be-cleared",
		Policy:             sessiontree.DefaultRootPolicy(),
	})
	if err != nil {
		t.Fatalf("SessionTreeInsertObserved: %v", err)
	}
	if !saved.Observed || saved.ResumeHandle != "" || saved.State != proto.SessionTreeStateArchived || !saved.Hibernated || !saved.ObservedActivityAt.Equal(act) {
		t.Fatalf("saved = %+v", saved)
	}
	got, err := d.SessionTreeGet(ctx, "devbox", "agy-herdr-core-t1q8")
	if err != nil || got == nil || !got.Observed || got.ResumeHandle != "" {
		t.Fatalf("SessionTreeGet = %+v, %v", got, err)
	}
	gn, err := d.NodeGraph().GetGraphNode(ctx, nodegraphwire.SessionNodeID("devbox", "agy-herdr-core-t1q8"))
	if err != nil || gn == nil || gn.Labels["observed"] != "true" {
		t.Fatalf("graph node = %+v, %v", gn, err)
	}
}
