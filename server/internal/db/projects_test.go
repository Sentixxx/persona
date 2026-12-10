package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestProjectStoreTransactions(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p := assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"},
		CreatedAt:   at, UpdatedAt: at,
	}
	p, err := store.CreateProject(ctx, p)
	if err != nil || p.Revision != 1 {
		t.Fatalf("create: %+v, %v", p, err)
	}
	p.Name = "Updated"
	saved, err := store.UpdateProject(ctx, p)
	if err != nil || saved.Revision != 2 {
		t.Fatalf("update: %+v, %v", saved, err)
	}
	if _, err := store.UpdateProject(ctx, p); !errors.Is(err, ErrProjectConflict) {
		t.Fatalf("stale revision: %v", err)
	}

	proposed := assistantwire.ProjectAssignment{
		SubjectKind: "todo", SubjectID: "first", ProjectID: "work", State: "assigned", Source: "user", UpdatedAt: at,
	}
	change, err := store.AssignProject(ctx, projectTestFiling(proposed), "owner", acceptProjectTestDecision)
	if err != nil || !change.Changed || !change.Assignment.Locked {
		t.Fatalf("owner filing: %+v, %v", change, err)
	}
	proposed.ProjectID, proposed.State, proposed.Source = "", "unassigned", "rule"
	change, err = store.AssignProject(ctx, projectTestFiling(proposed), "rule", acceptProjectTestDecision)
	if err != nil || change.Changed || change.Assignment.ProjectID != "work" {
		t.Fatalf("locked filing: %+v, %v", change, err)
	}

	proposed.SubjectID = "rollback"
	if _, err := store.AssignProject(ctx, projectTestFiling(proposed), "\x00", acceptProjectTestDecision); err == nil {
		t.Fatal("expected the event insert to reject a NUL actor")
	}
	if _, err := store.GetProjectAssignment(ctx, projectTestFiling(proposed).Subject()); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("assignment survived failed event insert: %v", err)
	}
	var events int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM project_assignment_events`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events: %d, %v", events, err)
	}
	members, err := store.ListProjectAssignments(ctx, "work", "todo", "", "", 2)
	if err != nil || len(members) != 1 || members[0].SubjectID != "first" {
		t.Fatalf("members: %+v, %v", members, err)
	}
}

func TestProjectStoreReconcilesSessionAliases(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, id := range []assistantwire.ProjectID{"first", "second"} {
		if _, err := store.CreateProject(ctx, assistantwire.ProjectRecord{
			ProjectSpec: assistantwire.ProjectSpec{ID: id, Status: "active"}, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	type outcome struct {
		name        string
		aliasSource string
		aliasAt     time.Time
		want        assistantwire.ProjectID
	}
	for _, tc := range []outcome{
		{name: "newer locked alias", aliasSource: "user", aliasAt: at.Add(time.Hour), want: "second"},
		{name: "newer unlocked alias", aliasSource: "rule", aliasAt: at.Add(time.Hour), want: "first"},
		{name: "newer imported lock", aliasSource: "import", aliasAt: at.Add(time.Hour), want: "first"},
		{name: "timestamp tie", aliasSource: "user", aliasAt: at, want: "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canonicalID := ProjectSessionKey("mac", tc.name)
			aliasID := ProjectSessionKey("old-mac", tc.name)
			assign := func(id string, project assistantwire.ProjectID, source string, updated time.Time) assistantwire.ProjectAssignment {
				t.Helper()
				a := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(id), ProjectID: project,
					State: "assigned", Source: source, UpdatedAt: updated, Reason: "Sample filing", Confidence: 0.75}
				change, err := store.AssignProject(ctx, projectTestFiling(a), "owner", acceptProjectTestDecision)
				if err != nil {
					t.Fatal(err)
				}
				return change.Assignment
			}
			loser := assign(canonicalID, "first", "user", at)
			alias := assign(aliasID, "second", tc.aliasSource, tc.aliasAt)
			if tc.want == "first" {
				loser = alias
			}
			key, err := ResolveProjectSubject("session", canonicalID, func(string) (string, []string) {
				return "mac", []string{"old-mac"}
			})
			if err != nil {
				t.Fatal(err)
			}
			// A failed PUT rolls back the conflict resolution and its history as well.
			next := key.Filing(assistantwire.ProjectAssignment{ProjectID: "first", State: "assigned", Source: "user", UpdatedAt: at})
			if _, err := store.AssignProject(ctx, next, "\x00", acceptProjectTestDecision); err == nil {
				t.Fatal("expected the invalid actor to roll back the assignment")
			}
			aliasKey := projectTestFiling(alias).Subject()
			if got, err := store.GetProjectAssignment(ctx, aliasKey); err != nil || !reflect.DeepEqual(got, alias) {
				t.Fatalf("failed assignment changed the alias row: %+v, %v", got, err)
			}
			for read := range 2 {
				got, graphChanged, err := store.GetProjectAssignmentWithGraphChange(ctx, key)
				if err != nil || got.ProjectID != tc.want || string(got.SubjectID) != canonicalID || !got.Locked {
					t.Fatalf("reconciled assignment: %+v, %v", got, err)
				}
				if graphChanged != (read == 0) {
					t.Fatalf("read %d reported graph change %v", read+1, graphChanged)
				}
			}
			// Reads resolve durable node identities too, so the old node may still
			// reach the winner. Check removal of the stored alias key directly.
			var aliasRemains bool
			if err := d.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_attachments
				WHERE subject_kind = 'session' AND subject_id = $1)`, aliasID).Scan(&aliasRemains); err != nil || aliasRemains {
				t.Fatalf("alias row remained after reconciliation: %t, %v", aliasRemains, err)
			}
			var raw []byte
			var count int
			err = d.QueryRow(ctx, `SELECT superseded_assignment, count(*) OVER () FROM project_assignment_events
				WHERE subject_kind = 'session' AND subject_id = $1 AND actor = $2`, canonicalID, ProjectAliasReconciliationActor).
				Scan(&raw, &count)
			var historical assistantwire.ProjectAssignment
			if err != nil || count != 1 || json.Unmarshal(raw, &historical) != nil ||
				!historical.UpdatedAt.Equal(loser.UpdatedAt) {
				t.Fatalf("superseded history: %s, count %d, error %v", raw, count, err)
			}
			// History uses the wire encoding, which omits empty candidates.
			expectedJSON, err := json.Marshal(loser)
			if err != nil {
				t.Fatal(err)
			}
			var expected assistantwire.ProjectAssignment
			if err := json.Unmarshal(expectedJSON, &expected); err != nil {
				t.Fatal(err)
			}
			historical.UpdatedAt = expected.UpdatedAt
			if !reflect.DeepEqual(historical, expected) {
				t.Fatalf("superseded row: %+v, want %+v", historical, expected)
			}
		})
	}
}

func TestProjectStoreSessionWritesRequireResolvedSubject(t *testing.T) {
	var store ProjectStore
	a := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: `["old-mac","session"]`}
	if _, err := store.AssignProject(t.Context(), (ProjectSubject{}).Filing(a), "owner", acceptProjectTestDecision); !errors.Is(err, ErrProjectSubject) {
		t.Fatalf("assignment accepted an unresolved subject: %v", err)
	}
	if _, err := ResolveProjectSubject("session", `[ "old-mac","session"]`, nil); !errors.Is(err, ErrProjectSubject) {
		t.Fatalf("accepted a noncanonical session key: %v", err)
	}
}

func TestProjectStoreImportsOnce(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	const marker = "assistant.projects_import.v1"
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"},
		CreatedAt: at, UpdatedAt: at}
	filing := assistantwire.ProjectAssignment{SubjectKind: "todo", SubjectID: "first", ProjectID: p.ID,
		State: "assigned", Source: "import", Locked: true, Confidence: 1, UpdatedAt: at}
	bad := filing
	bad.SubjectID = ""
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) {
		return []assistantwire.ProjectRecord{p}, map[string]string{"collision": "project.id_conflict"}
	}
	if err := store.ImportProjects(ctx, marker, plan, projectTestFilings(filing, bad)); err == nil {
		t.Fatal("expected the invalid filing to roll back the import")
	}
	if _, err := store.GetProject(ctx, p.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("project survived failed import: %v", err)
	}
	var failures map[string]string
	if found, err := d.Setting(ctx, marker+".failures", &failures); err != nil || found {
		t.Fatalf("failure reasons survived rollback: found %t, error %v", found, err)
	}
	if err := store.ImportProjects(ctx, marker, plan, projectTestFilings(filing)); err != nil {
		t.Fatal(err)
	}
	var done bool
	if found, err := d.Setting(ctx, marker, &done); err != nil || !found || !done {
		t.Fatalf("import marker: found %t, done %t, error %v", found, done, err)
	}
	if found, err := d.Setting(ctx, marker+".failures", &failures); err != nil || !found || failures["collision"] != "project.id_conflict" {
		t.Fatalf("failure reasons: found %t, reasons %v, error %v", found, failures, err)
	}
	filing.SubjectID = "second"
	p.ID = "other"
	if err := store.ImportProjects(ctx, marker, plan, projectTestFilings(filing)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetProject(ctx, p.ID); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("marker did not prevent new projects: %v", err)
	}
	var events int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM project_assignment_events`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events: %d, %v", events, err)
	}
}

func TestProjectStoreValidatesLinks(t *testing.T) {
	store := open(t).Projects()
	ctx := t.Context()
	at := time.Now().UTC()
	a := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "a", Name: "A", Status: "active", ParentID: "b"}, CreatedAt: at}
	b := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "b", Name: "B", Status: "active"}, CreatedAt: at}
	if _, err := store.CreateProject(ctx, a); !errors.Is(err, ErrProjectLinkTarget) {
		t.Fatalf("missing target: %v", err)
	}
	var err error
	a.ParentID = ""
	if a, err = store.CreateProject(ctx, a); err != nil {
		t.Fatal(err)
	}
	if b, err = store.CreateProject(ctx, b); err != nil {
		t.Fatal(err)
	}
	a.ParentID, b.MergedInto, b.Status = "b", "a", "merged"
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, p := range []assistantwire.ProjectRecord{a, b} {
		go func() {
			<-start
			_, err := store.UpdateProject(ctx, p)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first == nil {
		first, second = second, first
	}
	if !errors.Is(first, ErrProjectLinkCycle) || second != nil {
		t.Fatalf("opposing concurrent updates: %v, %v", first, second)
	}
}

// The store tests supply a write decision. The manager tests exercise the domain policy itself.
func acceptProjectTestDecision(_ *assistantwire.ProjectAssignment, proposed assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
	proposed.Locked = proposed.Source == "user" || proposed.Source == "import"
	return assistantwire.ProjectAssignmentChange{Assignment: proposed, Changed: true}, nil
}

func projectTestFiling(a assistantwire.ProjectAssignment) ProjectFiling {
	subject, _ := ResolveProjectSubject(a.SubjectKind, string(a.SubjectID), nil)
	return subject.Filing(a)
}

func projectTestFilings(assignments ...assistantwire.ProjectAssignment) func([]assistantwire.ProjectRecord) []ProjectFiling {
	filings := make([]ProjectFiling, 0, len(assignments))
	for _, a := range assignments {
		filings = append(filings, projectTestFiling(a))
	}
	return func([]assistantwire.ProjectRecord) []ProjectFiling { return filings }
}

func TestProjectStoreLateAliasRemoval(t *testing.T) {
	d := open(t)
	st := d.Projects()
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	old, current := ProjectSessionKey("old", "work"), ProjectSessionKey("computer", "work")
	imported := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(old),
		Source: "import", State: "held_out", Locked: true, UpdatedAt: at}
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) { return nil, nil }
	if err := st.ImportProjects(ctx, "project.test.removal", plan, projectTestFilings(imported),
		[]ProjectRemoval{{SessionKey: current, At: at.Add(time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	subject, err := ResolveProjectSubject("session", current, func(string) (string, []string) {
		return "computer", []string{"old"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetProjectAssignment(ctx, subject); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("late alias revived an import: %v", err)
	}
	if _, err := st.GetProjectAssignment(ctx, projectTestFiling(imported).Subject()); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("suppression was not committed: %v", err)
	}
}

func TestProjectStoreRejectsConcurrentProjectChanges(t *testing.T) {
	d := open(t)
	store := d.Projects()
	at := time.Now().UTC()
	other, err := store.CreateProject(t.Context(), assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "other", Status: "active"}, CreatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"paused", "archived", "merged", "active"} {
		t.Run(status, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{
				ProjectSpec: assistantwire.ProjectSpec{ID: assistantwire.ProjectID("work-" + status), Status: "active"}, CreatedAt: at,
			})
			if err != nil {
				t.Fatal(err)
			}
			proposed := assistantwire.ProjectAssignment{
				SubjectKind: "todo", SubjectID: assistantwire.ProjectSubjectID(status), State: "assigned", ProjectID: p.ID,
				Source: "rule", UpdatedAt: at,
			}
			filing := projectTestFiling(proposed).AtProjectRevision(p.Revision)
			// Catalog writes serialize before the pure filing decision. Commit an
			// edit while the stale filing waits for that lock, then check its fence.
			tx, err := d.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if err := lockProjectsForWrite(ctx, tx); err != nil {
				t.Fatal(err)
			}
			p.Status, p.Name = status, "Updated"
			if status == "merged" {
				p.MergedInto = other.ID
			}
			if _, err := updateProjectTx(ctx, tx, p); err != nil {
				t.Fatal(err)
			}
			var editorPID int
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&editorPID); err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				_, err := store.AssignProject(ctx, filing, "sorter", acceptProjectTestDecision)
				result <- err
			}()
			for {
				var waiting bool
				if err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE datname = current_database() AND $1::int = ANY(pg_blocking_pids(pid)))`, editorPID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case err := <-result:
					t.Fatalf("filing did not wait for the catalog edit: %v", err)
				case <-ctx.Done():
					t.Fatal("filing did not reach the catalog lock")
				case <-time.After(10 * time.Millisecond):
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, ErrProjectConflict) {
				t.Fatalf("stale filing result: %v", err)
			}
			if _, err := store.GetProjectAssignment(ctx, filing.Subject()); !errors.Is(err, ErrProjectNotFound) {
				t.Fatalf("stale sort wrote a membership: %v", err)
			}
		})
	}
	var events int
	if err := d.QueryRow(t.Context(), `SELECT count(*) FROM project_assignment_events`).Scan(&events); err != nil || events != 0 {
		t.Fatalf("stale sorts wrote history: %d events, %v", events, err)
	}
}

func TestProjectStoreBackfillsOnlyRemovalsAtImportCutoff(t *testing.T) {
	d := open(t)
	store := d.Projects()
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Microsecond)
	earlyKey := ProjectSessionKey("computer", "early")
	aliasKey := ProjectSessionKey("old", "early")
	lateKey := ProjectSessionKey("computer", "late")
	marker := "assistant.projects_import.v1"
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) { return nil, nil }
	early := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(earlyKey),
		State: "held_out", Source: "import", Locked: true, UpdatedAt: cutoff.Add(-time.Hour)}
	late := early
	late.SubjectID = assistantwire.ProjectSubjectID(lateKey)
	if err := store.ImportProjects(ctx, marker, plan, projectTestFilings(early, late)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE settings SET updated_at = $2 WHERE key = $1`, marker, cutoff); err != nil {
		t.Fatal(err)
	}
	if err := store.ImportProjects(ctx, marker, plan, projectTestFilings(), []ProjectRemoval{
		{SessionKey: aliasKey, At: cutoff},
		{SessionKey: lateKey, At: cutoff.Add(time.Microsecond)},
	}); err != nil {
		t.Fatal(err)
	}
	withAlias, err := ResolveProjectSubject("session", earlyKey, func(string) (string, []string) {
		return "computer", []string{"old"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetProjectAssignment(ctx, withAlias); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("the removal at the cutoff did not suppress the older alias: %v", err)
	}
	got, err := store.GetProjectAssignment(ctx, projectTestFiling(late).Subject())
	if err != nil || !got.Locked || got.Source != "import" {
		t.Fatalf("a removal after the cutoff changed a locked filing: %+v, %v", got, err)
	}
}

func TestProjectStoreReadsRetainedInboxItem(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC()
	raw := []byte(`{"id":"notice","title":"Release","source":"github"}`)
	if err := d.PutInboxItem(ctx, "notice", raw, at, &at); err != nil {
		t.Fatal(err)
	}
	if got, err := d.InboxProjectItem(ctx, "notice"); err != nil || string(got) != string(raw) {
		t.Fatalf("retained Inbox row: %s, %v", got, err)
	}
}
