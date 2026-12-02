package assistant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func TestProjectsHTTP(t *testing.T) {
	s := New(Options{})
	request := func(method, path, role, body string, status int, into any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		if into != nil {
			if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
				t.Fatal(err)
			}
		}
	}
	const base = "/api/v1/projects"
	const work = base + "/work"
	const assignment = base + "/assignments"
	const spec = `{"id":"work","name":" Work ","signals":{"folders":[{"machine_id":"*","pattern":"~/work/"}]}}`
	var record assistantwire.ProjectRecord
	request(http.MethodPost, base, roleExtension, spec, 403, nil)
	request(http.MethodGet, base, roleAnswer, "", 403, nil)
	request(http.MethodPost, base, roleFull, spec, 201, &record)
	if record.Name != "Work" || record.Revision != 1 || record.Status != "active" ||
		record.Signals.Folders[0].Pattern != "~/work" || record.CreatedAt.IsZero() {
		t.Fatalf("unexpected created project: %+v", record)
	}
	request(http.MethodPost, base, roleFull, spec, 409, nil)
	request(http.MethodGet, work, roleExtension, "", 200, &record)
	request(http.MethodPut, work, roleExtension, `{}`, 403, nil)
	update := `{"name":"Updated","status":"paused","revision":1}`
	request(http.MethodPut, work, roleFull, update, 200, &record)
	if record.Revision != 2 || record.Status != "paused" || record.Name != "Updated" {
		t.Fatalf("unexpected updated project: %+v", record)
	}
	request(http.MethodPut, work, roleFull, update, 409, nil)
	request(http.MethodPost, work+"/archive", roleExtension, "", 403, nil)

	var saved assistantwire.ProjectAssignment
	put := func(subject, projectID string) {
		request(http.MethodPut, assignment, roleFull, fmt.Sprintf(`{"subject_kind":"todo","subject_id":%q,"project_id":%q}`, subject, projectID), 200, &saved)
	}
	request(http.MethodPut, assignment, roleExtension, `{}`, 403, nil)
	request(http.MethodPut, assignment, roleFull, `{"subject_kind":"todo","subject_id":"a"}`, 400, nil)
	request(http.MethodPut, assignment, roleFull, `{"subject_kind":"routine","subject_id":"a","project_id":""}`, 400, nil)
	request(http.MethodPut, assignment, roleFull, `{"subject_kind":"session","subject_id":"uncanonical","project_id":""}`, 400, nil)
	request(http.MethodPut, assignment, roleFull, `{"subject_kind":"todo","subject_id":"a","project_id":"missing"}`, 404, nil)
	put("a", "work")
	if !saved.Locked || saved.Source != "user" || saved.State != "assigned" || saved.ProjectID != "work" {
		t.Fatalf("unexpected owner filing: %+v", saved)
	}
	first := saved
	request(http.MethodGet, assignment+"?subject_kind=todo&subject_id=a", roleFull, "", 200, &saved)
	put("a", "work")
	if saved != first || len(s.projects.events) != 1 {
		t.Fatalf("identical retry changed filing: %+v, events: %+v", saved, s.projects.events)
	}
	put("b", "work")
	put("standalone", "")
	if saved.State != "held_out" || !saved.Locked || saved.ProjectID != "" {
		t.Fatalf("unexpected hold-out: %+v", saved)
	}
	for _, row := range []assistantwire.ProjectAssignment{
		{SubjectKind: "todo", SubjectID: "a", State: "unassigned", Source: "rule"},
		{SubjectKind: "todo", SubjectID: "c", State: "suggested", ProjectID: "work", Source: "model"},
		{SubjectKind: "todo", SubjectID: "d", State: "unassigned", Source: "rule"},
	} {
		row.UpdatedAt = time.Now().UTC()
		change, err := s.projectStore().AssignProject(t.Context(), row, "test", projectadapt.Apply)
		if err != nil {
			t.Fatal(err)
		}
		if row.SubjectID == "a" && (change.Changed || change.Assignment != first) {
			t.Fatalf("non-user proposal overwrote locked assignment: %+v", change)
		}
	}
	var page assistantwire.ProjectAssignmentPage
	request(http.MethodGet, work+"/members?kind=todo&limit=1", roleFull, "", 200, &page)
	if len(page.Assignments) != 1 || page.Assignments[0].SubjectID != "a" || page.NextCursor == "" {
		t.Fatalf("unexpected first members page: %+v", page)
	}
	cursor := page.NextCursor
	page = assistantwire.ProjectAssignmentPage{}
	request(http.MethodGet, work+"/members?kind=todo&limit=1&cursor="+url.QueryEscape(cursor), roleFull, "", 200, &page)
	if len(page.Assignments) != 1 || page.Assignments[0].SubjectID != "b" || page.NextCursor != "" {
		t.Fatalf("unexpected second members page: %+v", page)
	}
	request(http.MethodGet, work+"/members?kind=inbox_item&cursor="+url.QueryEscape(cursor), roleFull, "", 400, nil)
	request(http.MethodGet, base+"/unsorted?cursor=bad", roleFull, "", 400, nil)
	request(http.MethodGet, base+"/unsorted", roleFull, "", 200, &page)
	if len(page.Assignments) != 2 || page.Assignments[0].SubjectID != "c" || page.Assignments[1].SubjectID != "d" {
		t.Fatalf("unexpected unsorted page: %+v", page)
	}
	request(http.MethodPost, work+"/archive", roleFull, `{"revision":1}`, 409, nil)
	request(http.MethodPost, work+"/archive", roleFull, `{"revision":2}`, 200, &record)
	request(http.MethodPost, work+"/archive", roleFull, "", 200, &record)
	if record.Status != "archived" || record.Revision != 3 {
		t.Fatalf("unexpected archived project: %+v", record)
	}
	request(http.MethodGet, work+"/members", roleFull, "", 200, &page)
	if len(page.Assignments) != 2 {
		t.Fatalf("archive changed membership: %+v", page)
	}
}

func TestProjectBookCapacityAndCopies(t *testing.T) {
	var b projectBook
	ctx := t.Context()
	at := time.Now().UTC()
	for i := range assistantwire.ProjectLimit {
		p := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
			ID: assistantwire.ProjectID(fmt.Sprintf("work-%03d", i)), Name: "Work", Aliases: []string{"alias"},
			Signals: assistantwire.ProjectSignals{Repos: []string{"repo"}},
		}, CreatedAt: at}
		saved, err := b.CreateProject(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		p.Aliases[0], saved.Signals.Repos[0] = "mutated", "mutated"
	}
	extra := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "extra"}}
	if _, err := b.CreateProject(ctx, extra); !errors.Is(err, db.ErrProjectLimit) {
		t.Fatalf("capacity error: %v", err)
	}
	extra.ID = "work-000"
	if _, err := b.CreateProject(ctx, extra); !errors.Is(err, db.ErrProjectConflict) {
		t.Fatalf("duplicate error: %v", err)
	}
	all, err := b.ListProjects(ctx)
	if err != nil || len(all) != assistantwire.ProjectLimit || all[0].ID != "work-000" ||
		all[0].Aliases[0] != "alias" || all[0].Signals.Repos[0] != "repo" {
		t.Fatalf("unexpected stored projects: %d, error %v", len(all), err)
	}
}

func TestProjectsImport(t *testing.T) {
	ctx := t.Context()
	settings := &memStore{}
	s := New(Options{Store: func() Store { return settings }})
	routing := SessionRoutingConfig{Projects: []RoutingProject{
		{ID: "work", Name: "Work", Description: "Planning", MasterID: "lead", DefaultPoolID: "pool", MachineID: "computer", Folders: []string{"~/work"}, Enabled: true},
		{ID: "shared-one", Name: "Shared one", MasterID: "shared"},
		{ID: "shared-two", Name: "Shared two", MasterID: "shared"},
		{ID: "collision", Name: "Legacy", MasterID: "collision-lead"},
		{ID: "work-collision", Name: "Also routes to work", MasterID: "lead"},
		{ID: "general", Name: "Invalid", MasterID: "invalid-lead"},
	}}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	subject := func(id string) string { return runtimeListID("computer", id) }
	filings := map[string]*directionFiling{
		subject("filed"):      {Direction: "lead", At: at},
		subject("standalone"): {At: at},
		subject("shared"):     {Direction: "shared", At: at},
		subject("missing"):    {Direction: "unknown", At: at},
		subject("invalid"):    {Direction: "invalid-lead", At: at},
		subject("collision"):  {Direction: "collision-lead", At: at},
		subject("removed"):    {Direction: "lead", RemovedAt: &at},
		subject("existing"):   {Direction: "lead", At: at},
		subject("nil"):        nil,
		"bad key":             {},
	}
	if err := settings.PutSetting(ctx, sessionRoutingKey, routing); err != nil {
		t.Fatal(err)
	}
	if err := settings.PutSetting(ctx, directionSessionsKey, filings); err != nil {
		t.Fatal(err)
	}
	_, routeRaw := settings.snapshotRaw(sessionRoutingKey)
	puts, filingRaw := settings.snapshotRaw(directionSessionsKey)
	st := s.projectStore()
	for _, id := range []assistantwire.ProjectID{"collision", "work-collision"} {
		if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{
			ProjectSpec: assistantwire.ProjectSpec{ID: id, Name: "Owner's project"}, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	existing := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: assistantwire.ProjectSubjectID(subject("existing")),
		State: "unassigned", Source: "rule", UpdatedAt: at}
	if _, err := st.AssignProject(ctx, existing, "rule", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := s.importProjects(ctx); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.ListProjects(ctx)
	if err != nil || len(all) != 5 || all[0].Name != "Owner's project" || all[1].Status != "paused" {
		t.Fatalf("unexpected imported projects: %+v, %v", all, err)
	}
	work := all[3]
	wantFolder := []assistantwire.ProjectFolder{{MachineID: "computer", Pattern: "~/work"}}
	if work.ID != "work" || work.Name != "Work" || work.Description != "Planning" ||
		work.MasterDirectionID != "lead" || work.DefaultPool != "pool" || work.Revision != 1 ||
		work.Status != "active" || !slices.Equal(work.Signals.Folders, wantFolder) {
		t.Fatalf("legacy project mapping: %+v", work)
	}
	for sid, state := range map[string]string{"filed": "assigned", "standalone": "held_out"} {
		got, err := st.GetProjectAssignment(ctx, "session", assistantwire.ProjectSubjectID(subject(sid)))
		if err != nil || got.State != state || got.Source != "import" || !got.Locked || !got.UpdatedAt.Equal(at) ||
			(got.ProjectID == "work") != (state == "assigned") {
			t.Fatalf("legacy filing mapping: %+v, %v", got, err)
		}
	}
	for _, sid := range []string{"removed", "shared", "missing", "invalid", "collision", "nil"} {
		if _, err := st.GetProjectAssignment(ctx, "session", assistantwire.ProjectSubjectID(subject(sid))); !errors.Is(err, db.ErrProjectNotFound) {
			t.Errorf("%s should not be imported, got %v", sid, err)
		}
	}
	if got, err := st.GetProjectAssignment(ctx, "session", assistantwire.ProjectSubjectID(subject("existing"))); err != nil || got != existing {
		t.Fatalf("import replaced existing filing: %+v, %v", got, err)
	}
	if len(s.projects.events) != 3 || !s.projects.imports[projectImportMarker] {
		t.Fatalf("unexpected events or import marker: %+v", s.projects.events)
	}
	gotPuts, gotFilingRaw := settings.snapshotRaw(directionSessionsKey)
	_, gotRouteRaw := settings.snapshotRaw(sessionRoutingKey)
	if puts != gotPuts || !bytes.Equal(routeRaw, gotRouteRaw) || !bytes.Equal(filingRaw, gotFilingRaw) {
		t.Fatal("import changed legacy settings")
	}
}
