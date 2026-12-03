package db

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectRulesStore(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	now := time.Now().UTC()
	_, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Status: "active",
	}, CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := store.ProjectRules(ctx)
	if err != nil || initial.Revision != 1 || len(initial.Rules) != 0 {
		t.Fatalf("initial = %+v, %v", initial, err)
	}
	first := assistantwire.ProjectRule{ID: "first", Priority: -1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
		Enabled: true, ProjectID: "work", SubjectKinds: []string{"session"}, Conditions: assistantwire.ProjectRuleConditions{Keywords: []string{"release"}},
	}, CreatedAt: now, UpdatedAt: now}
	second := first
	second.ID, second.Priority = "second", 4
	set, err := store.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{second, first}, nil
	})
	if err != nil || set.Revision != 2 || len(set.Rules) != 2 || set.Rules[0].ID != "first" {
		t.Fatalf("saved = %+v, %v", set, err)
	}
	_, err = store.ChangeProjectRules(ctx, func(current assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		current.Rules[1].Priority = current.Rules[0].Priority
		return current.Rules, nil
	})
	if !errors.Is(err, ErrProjectConflict) {
		t.Fatalf("duplicate priority = %v", err)
	}
	got, err := store.ProjectRules(ctx)
	if err != nil || got.Revision != 2 || got.Rules[1].Priority != 4 {
		t.Fatalf("read after conflict = %+v, %v", got, err)
	}
	id := sessionProjectID("computer", "agent")
	attrs := assistantwire.ProjectRuleAttributes{Kind: "session", Title: "Release"}
	if err := store.RecordProjectSessions(ctx, map[string]assistantwire.ProjectRuleAttributes{id: attrs}); err != nil {
		t.Fatal(err)
	}
	if stored, err := store.ProjectSessionAttributes(ctx, []string{id}); err != nil || stored.Title != attrs.Title {
		t.Fatalf("persisted attributes = %+v, %v", stored, err)
	}
	if ids, err := store.ProjectSubjectIDs(ctx, "session", "", 64); err != nil || !slices.Equal(ids, []string{id}) {
		t.Fatalf("session ids = %v, %v", ids, err)
	}
	filing := projectTestFiling(assistantwire.ProjectAssignment{
		SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(id), State: "assigned", ProjectID: "work",
		Source: "rule", Confidence: 1, UpdatedAt: now,
	}).AtRulesetRevision(initial.Revision)
	if _, err := store.AssignProject(ctx, filing, "sorter", acceptProjectTestDecision); !errors.Is(err, ErrProjectConflict) {
		t.Fatalf("stale sorter filing = %v", err)
	}
}

func TestProjectRulesMigration(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	raw, err := migrations.ReadFile("migrations/manager/20261203100000_project_ruleset.sql")
	if err != nil {
		t.Fatal(err)
	}
	// The fixture has already run the DDL. Replay the data portion with an existing rule.
	_, migration, found := strings.Cut(string(raw), "-- Legacy signal lists")
	migration, _, foundEnd := strings.Cut(migration, "-- Keep old writers")
	if !found || !foundEnd {
		t.Fatal("migration data statements were not found")
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO project_ruleset (revision, rules) VALUES (1, '[{"id":"existing","priority":30}]');
			INSERT INTO projects (id, definition, revision, created_at, updated_at) VALUES
			('second', '{"status":"active","signals":{"priority":0,"repos":["/work/app"]}}', 1, now(), now()),
			('first', '{"status":"paused","signals":{"priority":5,"folders":[{"machine_id":"*","pattern":"~/app"}],"keywords":["release"],"external_refs":["subscription:news"]}}', 1, now(), now());
			INSERT INTO project_assignments (subject_kind, subject_id, project_id, state, source, locked, confidence, updated_at) VALUES
			('session','["computer","child"]','first','assigned','parent_inherit',false,1,now()),
			('inbox_item','notice','first','assigned','todo_link',false,1,now()),
			('todo','owner','second','assigned','user',true,1,now());`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "-- Legacy signal lists"+migration)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	set, err := d.Projects().ProjectRules(ctx)
	if err != nil || set.Revision != 2 || len(set.Rules) != 5 || set.Rules[0].ID != "existing" ||
		set.Rules[1].Priority != 31 || set.Rules[1].Note != "migrated from project signals" ||
		set.Rules[3].Conditions.Channels[0] != "subscription:news" || set.Rules[4].ProjectID != "second" {
		t.Fatalf("migrated rules = %+v, %v", set, err)
	}
	var remaining, events int
	if err := d.QueryRow(ctx, `SELECT (SELECT count(*) FROM project_assignments),
		(SELECT count(*) FROM project_assignment_events WHERE actor = 'migration' AND superseded_assignment IS NOT NULL)`).Scan(&remaining, &events); err != nil ||
		remaining != 1 || events != 2 {
		t.Fatalf("remaining %d, migration events %d, err %v", remaining, events, err)
	}
}
