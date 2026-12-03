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
	same, err := store.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{second, first}, nil
	})
	if err != nil || same.Revision != set.Revision {
		t.Fatalf("identical rules changed revision: %+v, %v", same, err)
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
	id := ProjectSessionKey("computer", "agent")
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

func TestProjectSessionKeyMatchesTreeScan(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	machine, session := "box<&>", "thread<&>\n\u2028\u2029\"\\"
	key := ProjectSessionKey(machine, session)
	_, err := d.pool.Exec(ctx, `INSERT INTO session_tree_nodes
		(machine_id, session_id, root_machine, root_session, depth, max_depth, max_active_children, max_tree_active)
		VALUES ($1, $2, $1, $2, 0, 1, 1, 1)`, machine, session)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := d.Projects().ProjectTreeSubjects(ctx, [2]string{}, 1)
	if err != nil || !slices.Equal(ids, [][2]string{{machine, session}}) {
		t.Fatalf("tree-only session keys = %v, %v; want (%q, %q)", ids, err, machine, session)
	}
	if _, err := ResolveProjectSubject("session", ProjectSessionKey(ids[0][0], ids[0][1]), nil); err != nil {
		t.Fatalf("tree key rejected by Go: %v", err)
	}
	quotedKey := `["box\u003c\u0026\u003e","thread\u003c\u0026\u003e\n\u2028\u2029\"\\"]`
	if key != quotedKey {
		t.Fatalf("session key = %q, want %q", key, quotedKey)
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
		_, err := tx.Exec(ctx, `INSERT INTO project_ruleset (revision, rules) VALUES (1,
			'[{"id":"existing","priority":30,"enabled":false,"project_id":"first","subject_kinds":["session"],"conditions":{"keywords":["unused"]}}]');
			INSERT INTO projects (id, definition, revision, created_at, updated_at) VALUES
			('second', '{"status":"active","signals":{"priority":0,"repos":["/work/app"]}}', 1, now(), now()),
			('first', '{"status":"active","signals":{"priority":5,"folders":[{"machine_id":"*","pattern":"~/app"}],"keywords":["release"],"external_refs":["subscription:news"]}}', 1, now(), now());
			INSERT INTO assistant_external_bindings (id, external_ref, target_kind, target_id) VALUES
			('chat-binding','{"provider":"lark","channel":"account-a","container":{"kind":"chat","id":"chat-42"}}','project','second'),
			('pull-binding','{"provider":"github","container":{"kind":"repository","id":"owner/repo"},"item":{"kind":"pull_request","id":"42"}}','project','second');
			INSERT INTO project_assignments (subject_kind, subject_id, project_id, state, source, locked, confidence, updated_at) VALUES
			('session','["computer","child"]','first','assigned','parent_inherit',false,1,now()),
			('inbox_item','notice','first','assigned','todo_link',false,1,now()),
			('inbox_item','bound','second','assigned','explicit_binding',false,1,now()),
			('todo','owner','second','assigned','user',true,1,now());`)
		if err != nil {
			return err
		}
		for range 2 {
			if _, err := tx.Exec(ctx, "-- Legacy signal lists"+migration); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	set, err := d.Projects().ProjectRules(ctx)
	if err != nil || set.Revision != 2 || len(set.Rules) != 7 || set.Rules[0].ID != "existing" ||
		set.Rules[1].Priority != 31 || set.Rules[1].Note != "migrated from external bindings" ||
		set.Rules[2].Note != "migrated from external bindings" || set.Rules[3].Note != "migrated from project signals" ||
		!slices.Equal(set.Rules[3].SubjectKinds, []string{"session"}) || !slices.Equal(set.Rules[4].SubjectKinds, []string{"todo", "inbox_item"}) ||
		!slices.Equal(set.Rules[5].Conditions.Channels, []string{"subscription:news"}) ||
		!slices.Equal(set.Rules[6].SubjectKinds, []string{"session", "todo"}) || set.Rules[6].ProjectID != "second" {
		t.Fatalf("migrated rules = %+v, %v", set, err)
	}
	chat := assistantwire.ExternalRef{Provider: "lark", Channel: "account-a",
		Container: assistantwire.ExternalRefNode{Kind: "chat", ID: "chat-42"}}
	pr := assistantwire.ExternalRef{Provider: "github",
		Container: assistantwire.ExternalRefNode{Kind: "repository", ID: "owner/repo"},
		Item:      assistantwire.ExternalRefNode{Kind: "pull_request", ID: "42"}}
	if !slices.Equal(set.Rules[1].Conditions.ChannelRefs, []assistantwire.ExternalRef{chat}) ||
		!slices.Equal(set.Rules[2].Conditions.ChannelRefs, []assistantwire.ExternalRef{pr}) {
		t.Fatalf("binding scopes changed: %+v %+v", set.Rules[1], set.Rules[2])
	}
	var remaining, events, bindings, bound int
	if err := d.QueryRow(ctx, `SELECT (SELECT count(*) FROM project_assignments),
		(SELECT count(*) FROM project_assignment_events WHERE actor = 'migration' AND superseded_assignment IS NOT NULL),
		(SELECT count(*) FROM assistant_external_bindings WHERE target_kind = 'project'),
		(SELECT count(*) FROM project_assignments WHERE subject_id = 'bound' AND project_id = 'second')`).
		Scan(&remaining, &events, &bindings, &bound); err != nil || remaining != 2 || events != 2 || bindings != 2 || bound != 1 {
		t.Fatalf("remaining %d, migration events %d, old bindings %d, bound filings %d, err %v", remaining, events, bindings, bound, err)
	}
}
