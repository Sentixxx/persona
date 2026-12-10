package db

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/sessiontree"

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

func TestProjectTreeLegacyParentRepairAndPendingFilings(t *testing.T) {
	for _, repair := range []bool{false, true} {
		t.Run(fmt.Sprint(repair), func(t *testing.T) {
			d := open(t)
			ctx := t.Context()
			store := d.Projects()
			root := sessiontree.NodeKey{MachineID: "box", SessionID: "main"}
			if _, err := d.pool.Exec(ctx, `INSERT INTO projects (id, definition, revision, created_at, updated_at) VALUES
				('z-top','{"name":"Top","status":"active","master_direction_id":"lead-old"}',1,now(),now()),
				('a-child','{"name":"Child","status":"active","parent_id":"z-top"}',1,now(),now()),
				('b-grandchild','{"name":"Grandchild","status":"active","parent_id":"a-child"}',1,now(),now()),
				('c-over','{"name":"Over","status":"active","parent_id":"b-grandchild"}',1,now(),now())`); err != nil {
				t.Fatal(err)
			}
			if repair {
				if err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
					if _, err := registerProjectTreeSession(ctx, tx, root, false); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `INSERT INTO session_tree_project_root (node_machine,node_session) VALUES ('box','main')`); err != nil {
						return err
					}
					for _, id := range []assistantwire.ProjectID{"z-top", "a-child", "b-grandchild", "c-over"} {
						p := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Name: string(id), Status: "active"},
							Revision: 1, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
						if id == "z-top" {
							p.MasterDirectionID = "lead-old"
						}
						if _, err := insertProjectNodeTx(ctx, tx, root, p); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "worker"}); err != nil {
				t.Fatal(err)
			}
			if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
				MachineID: "box", SessionID: "child", ParentMachineID: "box", ParentSessionID: "worker",
			}); err != nil {
				t.Fatal(err)
			}
			longID := ProjectSessionKey("box", strings.Repeat("x", 257))
			if _, err := d.pool.Exec(ctx, `INSERT INTO project_assignments
				(subject_kind,subject_id,project_id,state,source,locked,confidence,updated_at) VALUES
				('session',$1,'b-grandchild','assigned','user',true,1,now()),
				('session',$2,'z-top','assigned','user',true,1,now()),
				('session',$3,'z-top','assigned','user',true,1,now())`,
				ProjectSessionKey("box", "worker"), longID, ProjectSessionKey("box", "valid")); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
					t.Fatal(err)
				}
			}
			for id, parent := range map[assistantwire.ProjectID]assistantwire.ProjectID{"a-child": "z-top", "b-grandchild": "a-child", "c-over": ""} {
				p, err := store.GetProject(ctx, id)
				if err != nil || p.ParentID != parent || p.MasterDirectionID == "" || id == "c-over" && p.PendingParentID != "b-grandchild" {
					t.Fatalf("project hierarchy at %s: %+v, %v", id, p, err)
				}
			}
			top, err := store.GetProject(ctx, "z-top")
			if err != nil || top.MasterDirectionID != "lead-old" {
				t.Fatalf("legacy master wasn't reused: %+v, %v", top, err)
			}
			for id, pending := range map[string]bool{ProjectSessionKey("box", "worker"): true, longID: true, ProjectSessionKey("box", "valid"): false} {
				subject, err := ResolveProjectSubject("session", id, nil)
				if err != nil {
					t.Fatal(err)
				}
				got, err := store.GetProjectAssignment(ctx, subject)
				if err != nil || !got.Locked || got.PendingMove != pending || id == longID && got.NodeKey != "" {
					t.Fatalf("filing %s: %+v, %v", id, got, err)
				}
				if pending {
					proposed := subject.Filing(assistantwire.ProjectAssignment{State: "assigned", Source: "rule", ProjectID: "z-top", UpdatedAt: time.Now()})
					out, err := store.AssignProject(ctx, proposed, "sorter", acceptProjectTestDecision)
					if err != nil || out.Changed || !out.Assignment.Locked {
						t.Fatalf("sorter overrode pending lock: %+v, %v", out, err)
					}
				}
			}
			worker, err := d.SessionTreeGet(ctx, "box", "worker")
			if err != nil || worker == nil || worker.Depth != 0 {
				t.Fatalf("over-depth subtree was moved: %+v, %v", worker, err)
			}
		})
	}
}

func TestProjectFilingStoreRejectsUnresolvedWrites(t *testing.T) {
	ctx := t.Context()
	subject, err := ResolveProjectSubject("session", ProjectSessionKey("box", "worker"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockProjectSubjects(ctx, nil, subject); !errors.Is(err, ErrProjectSubject) {
		t.Fatalf("unresolved filing acquired locks: %v", err)
	}
	if _, err := reconcileProjectSubject(ctx, nil, subject); !errors.Is(err, ErrProjectSubject) {
		t.Fatalf("unresolved filing looked up attachments: %v", err)
	}
	if _, err := persistProjectAssignment(ctx, nil, subject, assistantwire.ProjectAssignment{}, sessiontree.NodeKey{}, "", "", false); !errors.Is(err, ErrProjectSubject) {
		t.Fatalf("unresolved filing wrote an attachment: %v", err)
	}
}

func TestProjectTreeSessionAttachmentConstraint(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	store := d.Projects()
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"},
		CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	a := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(ProjectSessionKey("box", "worker")),
		ProjectID: p.ID, State: "assigned", Source: "rule", UpdatedAt: time.Now().UTC()}
	if _, err := store.AssignProject(ctx, projectTestFiling(a), "sorter", acceptProjectTestDecision); err != nil {
		t.Fatal(err)
	}
	_, err = d.pool.Exec(ctx, `INSERT INTO session_tree_attachments
		(subject_kind,subject_id,node_machine,node_session,project_id,state,source,locked,confidence,updated_at)
		SELECT subject_kind,$1,node_machine,node_session,project_id,state,source,locked,confidence,updated_at
		FROM session_tree_attachments WHERE subject_kind='session' AND subject_id=$2`, ProjectSessionKey("box", "live"), a.SubjectID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "session_tree_one_filing_per_session" {
		t.Fatalf("duplicate attachment was not rejected by the unique index: %v", err)
	}
	next, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "next", Name: "Next", Status: "active"},
		CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	parent := projectNodeKey(next.NodeKey)
	moved, err := d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: "box", SessionID: "live", NewParentMachineID: parent.MachineID, NewParentSessionID: parent.SessionID,
	})
	if !errors.Is(err, sessiontree.ErrNodeNotFound) {
		t.Fatalf("unregistered live ID resolved unexpectedly: %+v, %v", moved, err)
	}
	worker, err := d.SessionTreeGet(ctx, "box", "worker")
	if err != nil || worker == nil {
		t.Fatalf("worker: %+v, %v", worker, err)
	}
	handle := "live"
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: worker.MachineID, Session: worker.SessionID, ResumeHandle: &handle}, worker.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	moved, err = d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: "box", SessionID: handle, NewParentMachineID: parent.MachineID, NewParentSessionID: parent.SessionID,
	})
	if err != nil || moved.ParentEntityRef() != proto.EntityRef(next.NodeKey) {
		t.Fatalf("generic reparent: %+v, %v", moved, err)
	}
	before, err := store.ListProjectAssignments(ctx, p.ID, "session", "", "", 5)
	if err != nil || len(before) != 0 {
		t.Fatalf("old project membership: %+v, %v", before, err)
	}
	after, err := store.ListProjectAssignments(ctx, next.ID, "session", "", "", 5)
	if err != nil || len(after) != 1 || after[0].NodeKey != string(moved.EntityRef()) {
		t.Fatalf("new project membership: %+v, %v", after, err)
	}

}

func TestProjectTreeDeployedUpgradeRepairsDuplicateFilingsAndBindsManagers(t *testing.T) {
	const version = 20261203120000
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < version }, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO session_tree_nodes
		(machine_id,session_id,parent_machine,parent_session,root_machine,root_session,depth,kind,
		 max_depth,max_active_children,max_tree_active,resume_handle,hibernated) VALUES
		('box','main','','','box','main',0,'session',3,4,12,'',false),
		('box','pn_alpha','box','main','box','main',1,'project',3,4,12,'separate-project-session',false),
		('box','pn_beta','box','main','box','main',1,'project',3,4,12,'',true),
		('box','worker','box','pn_beta','box','main',2,'session',3,4,12,'live-worker',false),
  ('box','separate-project-session','','','box','separate-project-session',0,'session',3,4,12,'',false);
  INSERT INTO settings (key,value) VALUES ('assistant.directions','{"existing-lead":{"machine_id":"lead-box"}}');
		INSERT INTO session_tree_project_root (node_machine,node_session) VALUES ('box','main');
		INSERT INTO session_tree_projects (id,node_machine,node_session,definition,revision,created_at,updated_at) VALUES
		('alpha','box','pn_alpha','{"id":"alpha","name":"Alpha","status":"active","master_direction_id":"existing-lead"}',1,now(),now()),
		('beta','box','pn_beta','{"id":"beta","name":"Beta","status":"active"}',1,now(),now());
		INSERT INTO session_tree_attachments
		(subject_kind,subject_id,node_machine,node_session,project_id,state,source,locked,confidence,updated_at) VALUES
		('session','["box","worker"]','box','worker','alpha','assigned','user',true,1,now()-interval '1 day'),
		('session','["box","live-worker"]','box','worker','beta','assigned','rule',false,1,now());`); err != nil {
		t.Fatal(err)
	}
	store := d.Projects()
	for range 2 {
		if err := d.migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
			t.Fatal(err)
		}
	}
	var attachments, historical int
	if err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM session_tree_attachments),
		(SELECT count(*) FROM project_assignment_events WHERE actor='project_tree_repair')`).Scan(&attachments, &historical); err != nil ||
		attachments != 1 || historical != 1 {
		t.Fatalf("repair should keep one decision and one audit entry, got %d and %d: %v", attachments, historical, err)
	}
	n, err := d.SessionTreeGet(ctx, "box", "worker")
	if err != nil || n == nil || n.ParentSessionID != "pn_alpha" {
		t.Fatalf("the edge still reflects the losing alias row: %+v, %v", n, err)
	}
	for _, id := range []string{"worker", "live-worker"} {
		subject, _ := ResolveProjectSubject("session", ProjectSessionKey("box", id), nil)
		got, err := store.GetProjectAssignment(ctx, subject)
		if err != nil || got.ProjectID != "alpha" || !got.Locked || got.PendingMove {
			t.Fatalf("lookup %s lost the owner's decision: %+v, %v", id, got, err)
		}
	}
	for id, manager := range map[assistantwire.ProjectID]string{"alpha": "existing-lead", "beta": "pn_beta"} {
		p, err := store.GetProject(ctx, id)
		if err != nil || p.MasterDirectionID.String() != manager {
			t.Fatalf("manager backfill for %s: %+v, %v", id, p, err)
		}
	}
	alpha, err := d.SessionTreeGet(ctx, "box", "pn_alpha")
	if err != nil || alpha == nil || alpha.ResumeHandle != "existing-lead" || alpha.RuntimeMachine != "lead-box" || !alpha.Hibernated {
		t.Fatalf("project delivery did not switch to the bound lead: %+v, %v", alpha, err)
	}
	previous, err := d.SessionTreeGet(ctx, "box", "separate-project-session")
	if err != nil || previous == nil {
		t.Fatalf("old runtime lost: %+v, %v", previous, err)
	}
	events, _, _, err := d.SessionTreeReadEvents(ctx, "", alpha.EntityRef())
	if err != nil || len(events) != 1 || events[0].Kind != proto.SessionTreeEventManagerRebound ||
		len(events[0].Evidence) != 1 || events[0].Evidence[0] != string(previous.EntityRef()) {
		t.Fatalf("expected one event retaining the old runtime address: %+v, %v", events, err)
	}

}

func TestProjectTreeReviewRepairReconcilesSavedLocks(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	store := d.Projects()
	if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
		t.Fatal(err)
	}
	parent, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "parent", Name: "Parent", Status: "active",
	}, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "child", Name: "Child", ParentID: parent.ID, Status: "active",
	}, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"worker", "other"} {
		if _, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		MachineID: "box", SessionID: "grandchild", ParentMachineID: "box", ParentSessionID: "worker",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO projects(id,definition,revision,created_at,updated_at)
  VALUES ('child','{"name":"Child","status":"active"}',1,now(),now());
  INSERT INTO project_assignments(subject_kind,subject_id,project_id,state,source,locked,confidence,updated_at) VALUES
  ('session','["box","worker"]','child','assigned','user',true,1,now()-interval '1 hour'),
  ('session','["box","other"]','child','assigned','user',true,1,now()-interval '1 hour');
  INSERT INTO session_tree_attachments(subject_kind,subject_id,node_machine,node_session,state,source,locked,confidence,updated_at) VALUES
  ('session','["box","worker"]','box','worker','unassigned','rule',false,1,now()),
  ('session','["box","other"]','box','other','held_out','user',true,1,now());`); err != nil {
		t.Fatal(err)
	}
	// Project creation initializes the tree. Request the repair only after the
	// legacy rows and conflicting live attachments are in place.
	if _, err := d.pool.Exec(ctx, `DELETE FROM settings WHERE key=$1`, projectTreeReconciliationMarker); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
			t.Fatal(err)
		}
	}
	worker, _ := ResolveProjectSubject("session", ProjectSessionKey("box", "worker"), nil)
	decision, err := store.GetProjectAssignment(ctx, worker)
	if err != nil || decision.ProjectID != "child" || !decision.Locked || !decision.PendingMove || decision.Source != "user" {
		t.Fatalf("older owner lock was lost to sorter: %+v, %v", decision, err)
	}
	n, err := d.SessionTreeGet(ctx, "box", "worker")
	if err != nil || n == nil || n.Depth != 0 {
		t.Fatalf("subtree moved despite depth limit: %+v, %v", n, err)
	}
	other, _ := ResolveProjectSubject("session", ProjectSessionKey("box", "other"), nil)
	decision, err = store.GetProjectAssignment(ctx, other)
	if err != nil || decision.State != "held_out" || !decision.Locked || decision.PendingMove {
		t.Fatalf("later owner lock was overwritten: %+v, %v", decision, err)
	}
	var events int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM project_assignment_events WHERE actor='project_tree_migration'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("expected one saved winning decision after retry, got %d: %v", events, err)
	}
}

func TestProjectLeaderRegistrationPersistsBindingAndHistory(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	store := d.Projects()
	if err := d.PutSetting(ctx, "assistant", map[string]string{"machine_id": "box", "main": "main"}); err != nil {
		t.Fatal(err)
	}
	created, err := store.RegisterProjectManager(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "new", Name: "New", Status: "active",
	}, CreatedAt: time.Now().UTC()}, "first-lead", false, map[string]any{"assistant": map[string]any{
		"machine_id": "box", "main": "main", "leaders": []string{"first-lead"},
	}})
	if err != nil || created.MasterDirectionID != "first-lead" || created.Revision != 1 {
		t.Fatalf("registered project: %+v, %v", created, err)
	}
	var cfg struct{ Leaders []string }
	if found, err := d.Setting(ctx, "assistant", &cfg); err != nil || !found || !slices.Equal(cfg.Leaders, []string{"first-lead"}) {
		t.Fatalf("registered leaders: %+v, %v", cfg.Leaders, err)
	}
	createdKey := projectNodeKey(created.NodeKey)
	if n, err := d.SessionTreeGet(ctx, createdKey.MachineID, createdKey.SessionID); err != nil || n == nil || !n.Hibernated || n.ResumeHandle != "" {
		t.Fatalf("new project runtime: %+v, %v", n, err)
	}
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "current", Name: "Current", Status: "active",
		ManagerSettings: &assistantwire.LeaderSettings{Cwd: "~/source"},
	}, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	key := projectNodeKey(p.NodeKey)
	oldHandle := "obsolete-session"
	current, err := d.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || current == nil {
		t.Fatalf("project runtime before patch: %+v, %v", current, err)
	}
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: key.MachineID, Session: key.SessionID, ResumeHandle: &oldHandle,
	}, current.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	values := map[string]any{"assistant": map[string][]string{"leaders": {"new-lead"}}}
	saved, err := store.RegisterProjectManager(ctx, p, "new-lead", false, values)
	if err != nil || saved.MasterDirectionID != "new-lead" || saved.ManagerSettings == nil || saved.ManagerSettings.Cwd != "~/source" {
		t.Fatalf("binding and settings: %+v, %v", saved, err)
	}
	if _, err := store.RegisterProjectManager(ctx, p, "second-lead", false, nil); !errors.Is(err, ErrProjectConflict) {
		t.Fatalf("stale repair: %v", err)
	}
	n, err := d.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.ResumeHandle != "" || !n.Hibernated {
		t.Fatalf("expected dormant runtime: %+v, %v", n, err)
	}
	events, _, _, err := d.SessionTreeReadEvents(ctx, "", n.EntityRef())
	if err != nil || len(events) != 1 || len(events[0].Evidence) != 1 || events[0].Evidence[0] != "session:box/obsolete-session" {
		t.Fatalf("expected one preserved runtime address: %+v, %v", events, err)
	}
}

func TestProjectFilingCreatesObservedArchivedStub(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	store := d.Projects()
	if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "alpha", Name: "Alpha", Status: "active"},
		CreatedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	a := assistantwire.ProjectAssignment{
		SubjectKind: "session",
		SubjectID:   assistantwire.ProjectSubjectID(ProjectSessionKey("box", "agy-herdr-core-t99")),
		ProjectID:   p.ID,
		State:       "assigned",
		Source:      "rule",
		Confidence:  1,
		Reason:      "rule: folders",
		UpdatedAt:   time.Now().UTC(),
	}
	if _, err := store.AssignProject(ctx, projectTestFiling(a), "sorter", acceptProjectTestDecision); err != nil {
		t.Fatal(err)
	}
	n, err := d.SessionTreeGet(ctx, "box", "agy-herdr-core-t99")
	if err != nil || n == nil {
		t.Fatalf("filed session node: %+v, %v", n, err)
	}
	if !n.Observed || n.State != proto.SessionTreeStateArchived || !n.Hibernated || n.ResumeHandle != "" {
		t.Fatalf("expected observed archived dormant stub, got observed=%v state=%s hibernated=%v resume_handle=%q",
			n.Observed, n.State, n.Hibernated, n.ResumeHandle)
	}
	if err := d.SessionTreeObserveRegisteredSessions(ctx, "box", []string{"agy-herdr-core-t99"}); err != nil {
		t.Fatal(err)
	}
	after, err := d.SessionTreeGet(ctx, "box", "agy-herdr-core-t99")
	if err != nil || after == nil {
		t.Fatalf("filed session node after observe: %+v, %v", after, err)
	}
	if !after.Observed || after.ResumeHandle != "" || !after.Hibernated {
		t.Fatalf("expected observed stub to remain unmanaged after live observation, got observed=%v resume_handle=%q hibernated=%v",
			after.Observed, after.ResumeHandle, after.Hibernated)
	}
}
