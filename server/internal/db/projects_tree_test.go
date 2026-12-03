package db

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectTreeMigratesExistingRowsOnce(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	if _, err := d.pool.Exec(ctx, `INSERT INTO projects (id,definition,revision,created_at,updated_at)
		VALUES ('legacy','{"id":"legacy","name":"Legacy","status":"active","kb_slug":"notes"}',4,now(),now());
		INSERT INTO project_assignments (subject_kind,subject_id,project_id,state,source,locked,confidence,updated_at)
		VALUES ('session','["box","worker"]','legacy','assigned','user',true,1,now()),
		       ('session','["box","outside"]',NULL,'held_out','user',true,1,now()),
		       ('todo','task','legacy','assigned','rule',false,1,now()),
		       ('inbox_item','inbox','legacy','assigned','rule',false,1,now());
		INSERT INTO project_ruleset (revision,rules)
		VALUES (1,'[{"id":"existing","project_id":"legacy","enabled":true,"priority":1}]')
		ON CONFLICT (singleton) DO UPDATE SET rules=EXCLUDED.rules`); err != nil {
		t.Fatal(err)
	}
	store := d.Projects()
	for range 2 {
		if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
			t.Fatal(err)
		}
	}
	p, err := store.GetProject(ctx, "legacy")
	if err != nil || p.NodeKey == "" || p.KBSlug != "notes" || p.Revision != 4 {
		t.Fatalf("legacy project: %+v, %v", p, err)
	}
	key := projectNodeKey(p.NodeKey)
	n, err := d.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.ParentSessionID != "main" || !n.Hibernated || n.ResumeHandle != "" {
		t.Fatalf("dormant migrated project: %+v, %v", n, err)
	}
	worker, err := d.SessionTreeGet(ctx, "box", "worker")
	if err != nil || worker == nil || worker.ParentEntityRef() != proto.EntityRef(p.NodeKey) {
		t.Fatalf("migrated tree edge: %+v, %v", worker, err)
	}
	outside, err := d.SessionTreeGet(ctx, "box", "outside")
	if err != nil || outside == nil || outside.ParentSessionID != "main" {
		t.Fatalf("migrated hold-out placement: %+v, %v", outside, err)
	}
	for kind, id := range map[string]string{"todo": "task", "inbox_item": "inbox"} {
		subject, err := ResolveProjectSubject(kind, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		a, err := store.GetProjectAssignment(ctx, subject)
		if err != nil || a.NodeKey != p.NodeKey || a.ProjectID != "legacy" {
			t.Fatalf("migrated %s attachment: %+v, %v", kind, a, err)
		}
	}
	set, err := store.ProjectRules(ctx)
	if err != nil || len(set.Rules) != 1 || set.Rules[0].NodeKey != p.NodeKey {
		t.Fatalf("migrated rule: %+v, %v", set, err)
	}
	var legacy, events int
	err = d.QueryRow(ctx, `SELECT (SELECT count(*) FROM project_assignments),
		(SELECT count(*) FROM project_assignment_events WHERE actor='project_tree_migration' AND node_key<>'')`).Scan(&legacy, &events)
	if err != nil || legacy != 4 || events != 4 {
		t.Fatalf("expected four retained rows and four migration events, got %d and %d: %v", legacy, events, err)
	}
}
