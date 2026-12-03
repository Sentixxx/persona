package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessiontree"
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
	request(http.MethodGet, base, roleExtension, "", 403, nil)
	request(http.MethodPost, base, roleFull, spec, 201, &record)
	if record.Name != "Work" || record.Revision != 1 || record.Status != "active" ||
		record.Signals.Folders[0].Pattern != "~/work" || record.CreatedAt.IsZero() {
		t.Fatalf("unexpected created project: %+v", record)
	}
	request(http.MethodPost, base, roleFull, spec, 409, nil)
	request(http.MethodGet, work, roleExtension, "", 403, nil)
	request(http.MethodGet, work, roleFull, "", 200, &record)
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
	request(http.MethodPut, assignment, roleFull, `{"subject_kind":"todo","subject_id":"a","project_id":"work"}`, 409, nil)
	request(http.MethodGet, assignment+"?subject_kind=todo&subject_id=a", roleFull, "", 404, nil)
	request(http.MethodPut, work, roleFull, `{"name":"Updated","status":"active","revision":2}`, 200, &record)
	put("a", "work")
	if !saved.Locked || saved.Source != "user" || saved.State != "assigned" || saved.ProjectID != "work" {
		t.Fatalf("unexpected owner filing: %+v", saved)
	}
	first := saved
	request(http.MethodGet, work+"/members", roleExtension, "", 403, nil)
	request(http.MethodGet, base+"/unsorted", roleExtension, "", 403, nil)
	request(http.MethodGet, assignment+"?subject_kind=todo&subject_id=a", roleExtension, "", 403, nil)
	request(http.MethodGet, assignment+"?subject_kind=todo&subject_id=a", roleFull, "", 200, &saved)
	put("a", "work")
	if !reflect.DeepEqual(saved, first) || len(s.projects.events) != 1 {
		t.Fatalf("identical retry changed filing: %+v, events: %+v", saved, s.projects.events)
	}
	put("b", "work")
	put("standalone", "")
	if saved.State != "held_out" || !saved.Locked || saved.ProjectID != "" {
		t.Fatalf("unexpected hold-out: %+v", saved)
	}
	first.EffectiveProject = nil // storage carries the direct filing only
	for _, row := range []assistantwire.ProjectAssignment{
		{SubjectKind: "todo", SubjectID: "a", State: "unassigned", Source: "rule"},
		{SubjectKind: "todo", SubjectID: "c", State: "suggested", ProjectID: "work", Source: "model"},
		{SubjectKind: "todo", SubjectID: "d", State: "unassigned", Source: "rule"},
	} {
		row.UpdatedAt = time.Now().UTC()
		key := testProjectSubject(t, row.SubjectKind, string(row.SubjectID))
		change, err := s.projectStore().AssignProject(t.Context(), key.Filing(row), "test", projectadapt.Apply)
		if err != nil {
			t.Fatal(err)
		}
		if row.SubjectID == "a" && (change.Changed || !reflect.DeepEqual(change.Assignment, first)) {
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
	request(http.MethodPost, work+"/archive", roleFull, `{"revision":3}`, 200, &record)
	request(http.MethodPost, work+"/archive", roleFull, "", 200, &record)
	if record.Status != "archived" || record.Revision != 4 {
		t.Fatalf("unexpected archived project: %+v", record)
	}
	request(http.MethodPut, assignment, roleFull, `{"subject_kind":"todo","subject_id":"new","project_id":"work"}`, 409, nil)
	request(http.MethodGet, work+"/members", roleFull, "", 200, &page)
	if len(page.Assignments) != 2 {
		t.Fatalf("archive changed membership: %+v", page)
	}
}

func TestProjectsHTTPValidatesLinks(t *testing.T) {
	s := New(Options{})
	request := func(method, path, body string, status int, code string) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects"+path, strings.NewReader(body))
		r.Header.Set(RoleHeader, roleFull)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), code) {
			t.Fatalf("%s %s returned %d: %s", method, path, w.Code, w.Body)
		}
	}
	request(http.MethodPost, "", `{"id":"a","name":"A","parent_id":"missing"}`, 400, "project.link_target_missing")
	request(http.MethodPost, "", `{"id":"a","name":"A","status":"merged","merged_into":"missing"}`, 400, "project.link_target_missing")
	request(http.MethodPost, "", `{"id":"a","name":"A"}`, 201, "")
	request(http.MethodPost, "", `{"id":"b","name":"B","parent_id":"a"}`, 201, "")
	request(http.MethodPost, "", `{"id":"c","name":"C","status":"merged","merged_into":"b"}`, 201, "")
	request(http.MethodPut, "/a", `{"name":"A","status":"active","revision":1,"parent_id":"b"}`, 400, "project.link_cycle")
	request(http.MethodPut, "/a", `{"name":"A","status":"merged","revision":1,"merged_into":"c"}`, 400, "project.link_cycle")
	request(http.MethodPut, "/c", `{"name":"C","status":"merged","revision":1,"merged_into":"missing"}`, 400, "project.link_target_missing")
	request(http.MethodPut, "/a", `{"name":"A","status":"active","revision":1}`, 200, "")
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
		{ID: "TeamA", Name: "Team A"},
		{ID: "TeamB", Name: "Team B"},
		{ID: "teamb", Name: "Lowercase Team B"},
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
	saved, err := st.AssignProject(ctx, testProjectSubject(t, "session", subject("existing")).Filing(existing), "rule", projectadapt.Apply)
	if err != nil {
		t.Fatal(err)
	}
	existing = saved.Assignment

	for range 2 {
		if err := s.importProjects(ctx); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.ListProjects(ctx)
	if err != nil || len(all) != 8 || all[0].Name != "Owner's project" || all[2].Status != "paused" {
		t.Fatalf("unexpected imported projects: %+v, %v", all, err)
	}
	teamA, err := st.GetProject(ctx, "teama")
	if err != nil || !slices.Equal(teamA.Aliases, []string{"TeamA"}) || teamA.Name != "Team A" {
		t.Fatalf("mixed-case project mapping: %+v, %v", teamA, err)
	}
	teamB := slices.IndexFunc(all, func(p assistantwire.ProjectRecord) bool {
		return slices.Contains(p.Aliases, "TeamB")
	})
	if teamB < 0 || !strings.HasPrefix(string(all[teamB].ID), "legacy-") || all[teamB].Name != "Team B" {
		t.Fatalf("colliding mixed-case project missing: %+v", all)
	}
	work, err := st.GetProject(ctx, "work")
	wantFolder := []assistantwire.ProjectFolder{{MachineID: "computer", Pattern: "~/work"}}
	if err != nil || work.Name != "Work" || work.Description != "Planning" ||
		work.MasterDirectionID != "lead" || work.DefaultPool != "pool" || work.Revision != 1 ||
		work.Status != "active" || !slices.Equal(work.Signals.Folders, wantFolder) {
		t.Fatalf("legacy project mapping: %+v", work)
	}
	for sid, state := range map[string]string{"filed": "assigned", "standalone": "held_out"} {
		got, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", subject(sid)))
		if err != nil || got.State != state || got.Source != "import" || !got.Locked || !got.UpdatedAt.Equal(at) ||
			(got.ProjectID == "work") != (state == "assigned") {
			t.Fatalf("legacy filing mapping: %+v, %v", got, err)
		}
	}
	for _, sid := range []string{"removed", "shared", "missing", "invalid", "collision", "nil"} {
		if _, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", subject(sid))); !errors.Is(err, db.ErrProjectNotFound) {
			t.Errorf("%s should not be imported, got %v", sid, err)
		}
	}
	if got, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", subject("existing"))); err != nil || !reflect.DeepEqual(got, existing) {
		t.Fatalf("import replaced existing filing: %+v, %v", got, err)
	}
	failures := s.projects.imports[projectImportMarker]
	if len(s.projects.events) != 3 || len(failures) != 3 || failures["general"] != "project.invalid_id" ||
		failures["collision"] != "project.id_conflict" || failures["work-collision"] != "project.id_conflict" {
		t.Fatalf("unexpected events or import failures: %+v, %v", s.projects.events, failures)
	}
	gotPuts, gotFilingRaw := settings.snapshotRaw(directionSessionsKey)
	_, gotRouteRaw := settings.snapshotRaw(sessionRoutingKey)
	if puts != gotPuts || !bytes.Equal(routeRaw, gotRouteRaw) || !bytes.Equal(filingRaw, gotFilingRaw) {
		t.Fatal("import changed legacy settings")
	}
}

func TestProjectsImportCanonicalSessions(t *testing.T) {
	ctx := t.Context()
	settings := &memStore{}
	devs := &aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"old-computer": "computer"}}
	s := New(Options{Store: func() Store { return settings }, Devices: devs})
	if err := settings.PutSetting(ctx, sessionRoutingKey, SessionRoutingConfig{Projects: []RoutingProject{
		{ID: "first", Name: "First", MasterID: "direction-one", Enabled: true},
		{ID: "second", Name: "Second", MasterID: "direction-two"},
	}}); err != nil {
		t.Fatal(err)
	}
	older := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	newer := older.Add(time.Minute)
	removed := newer.Add(time.Minute)
	canonical := runtimeListID("computer", "filed")
	alias := runtimeListID("old-computer", "filed")
	if err := settings.PutSetting(ctx, directionSessionsKey, map[string]*directionFiling{
		canonical:                                {Direction: "direction-one", At: older},
		alias:                                    {Direction: "direction-two", At: newer},
		runtimeListID("computer", "removed"):     {Direction: "direction-one", At: newer},
		runtimeListID("old-computer", "removed"): {Direction: "direction-one", At: older, RemovedAt: &removed},
		runtimeListID("computer", "tie"):         {Direction: "direction-one", At: newer},
		runtimeListID("old-computer", "tie"):     {Direction: "direction-two", At: newer},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.importProjects(ctx); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, wantStatus int) (a assistantwire.ProjectAssignment) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects/assignments"+path, strings.NewReader(body))
		r.Header.Set(RoleHeader, roleFull)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != wantStatus {
			t.Fatalf("%s %s returned %d: %s", method, path, w.Code, w.Body)
		}
		if wantStatus == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
		}
		return a
	}
	lookup := func(id string, status int) assistantwire.ProjectAssignment {
		return request(http.MethodGet, "?subject_kind=session&subject_id="+url.QueryEscape(id), "", status)
	}
	if got := lookup(canonical, 200); got.ProjectID != "second" || !got.Locked || !got.UpdatedAt.Equal(newer) {
		t.Fatalf("import did not keep the newest alias filing: %+v", got)
	}
	if got := lookup(alias, 200); string(got.SubjectID) != canonical {
		t.Fatalf("alias lookup returned the wrong subject: %+v", got)
	}
	if got := lookup(runtimeListID("computer", "tie"), 200); got.ProjectID != "first" {
		t.Fatalf("canonical key did not break the tie: %+v", got)
	}
	lookup(runtimeListID("old-computer", "removed"), 404)
	for _, id := range []string{canonical, alias} {
		body := fmt.Sprintf(`{"subject_kind":"session","subject_id":%q,"project_id":"first"}`, id)
		got := request(http.MethodPut, "", body, 200)
		if got.ProjectID != "first" || got.Source != "user" || string(got.SubjectID) != canonical {
			t.Fatalf("owner filing did not update the imported row: %+v", got)
		}
	}
	if len(s.projects.assignments) != 2 || len(s.projects.events) != 3 || s.projects.events[2].from != "second" {
		t.Fatalf("alias created duplicate assignments or events: %v, %v", s.projects.assignments, s.projects.events)
	}
}

func TestProjectsHTTPLateSessionAliases(t *testing.T) {
	devices := &logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{}}}
	s := New(Options{Devices: devices})
	request := func(method, path, body string, status int) assistantwire.ProjectAssignment {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/projects"+path, strings.NewReader(body))
		r.Header.Set(RoleHeader, roleFull)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, status, w.Body)
		}
		var a assistantwire.ProjectAssignment
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
		}
		return a
	}
	file := func(machine, session, project, reason string) assistantwire.ProjectAssignment {
		t.Helper()
		body := fmt.Sprintf(`{"subject_kind":"session","subject_id":%q,"project_id":%q,"reason":%q}`,
			runtimeListID(machine, session), project, reason)
		return request(http.MethodPut, "/assignments", body, 200)
	}
	get := func(machine, session string) assistantwire.ProjectAssignment {
		t.Helper()
		return request(http.MethodGet, "/assignments?subject_kind=session&subject_id="+url.QueryEscape(runtimeListID(machine, session)), "", 200)
	}
	request(http.MethodPost, "", `{"id":"first","name":"First"}`, 201)
	request(http.MethodPost, "", `{"id":"second","name":"Second"}`, 201)
	original := file("old-mac", "single", "first", "Original filing")
	loser := file("mac", "conflict", "first", "Earlier filing")
	winner := file("old-mac", "conflict", "second", "Later filing")
	file("older-mac", "put", "first", "Filed before the alias was known")
	locked := file("older-mac", "locked", "", "Keep outside Projects")
	auto := assistantwire.ProjectAssignment{ProjectID: "first", State: "suggested", Source: "rule", UpdatedAt: locked.UpdatedAt.Add(time.Hour)}
	autoKey := testProjectSubject(t, "session", runtimeListID("mac", "locked"))
	if _, err := s.projectStore().AssignProject(t.Context(), autoKey.Filing(auto), "rule", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	// The fake fleet's map is edited by the test. Let the queued reads finish first.
	deadline := time.Now().Add(time.Second)
	for {
		s.projectSorting.mu.Lock()
		running := s.projectSorting.running
		s.projectSorting.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("project sorter did not become idle")
		}
		time.Sleep(time.Millisecond)
	}
	devices.alias["old-mac"] = "mac"
	devices.alias["older-mac"] = "mac"

	original.SubjectID = assistantwire.ProjectSubjectID(runtimeListID("mac", "single"))
	if got := get("mac", "single"); !reflect.DeepEqual(got, original) {
		t.Fatalf("canonical lookup lost the original filing: %+v", got)
	}
	if got := file("mac", "single", "second", "Updated filing"); got.ProjectID != "second" || got.SubjectID != original.SubjectID {
		t.Fatalf("canonical update: %+v", got)
	}
	winner.SubjectID = assistantwire.ProjectSubjectID(runtimeListID("mac", "conflict"))
	for _, machine := range []string{"mac", "old-mac", "older-mac"} {
		if got := get(machine, "conflict"); !reflect.DeepEqual(got, winner) {
			t.Fatalf("lookup under %s: %+v, want %+v", machine, got, winner)
		}
	}
	event := s.projects.events[len(s.projects.events)-1]
	winner.EffectiveProject, loser.EffectiveProject = nil, nil
	if event.actor != db.ProjectAliasReconciliationActor || event.from != loser.ProjectID ||
		!reflect.DeepEqual(event.assignment, winner) || event.superseded == nil || !reflect.DeepEqual(*event.superseded, loser) {
		t.Fatalf("conflict history: %+v", event)
	}
	if got := get("mac", "locked"); got.State != "held_out" || got.Reason != locked.Reason || !got.Locked {
		t.Fatalf("newer suggestion displaced the locked filing: %+v", got)
	}
	if got := file("mac", "put", "second", "Updated without a prior lookup"); got.ProjectID != "second" {
		t.Fatalf("update before lookup: %+v", got)
	}
	last := s.projects.events[len(s.projects.events)-1]
	if last.from != "first" || len(s.projects.assignments) != 4 || len(s.projects.events) != 10 {
		t.Fatalf("wrong prior filing, duplicate assignments or events: %+v, %v, %v", last, s.projects.assignments, s.projects.events)
	}
}

func TestProjectBookSessionWritesRequireResolvedSubject(t *testing.T) {
	var b projectBook
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	proposed := assistantwire.ProjectAssignment{SubjectKind: "session", SubjectID: `["old-mac","session"]`,
		State: "held_out", Source: "user", Locked: true, UpdatedAt: at}
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) { return nil, nil }
	importFiling := func(marker string, filing db.ProjectFiling) error {
		return b.ImportProjects(ctx, marker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
			return []db.ProjectFiling{filing}
		})
	}
	if _, err := b.AssignProject(ctx, (db.ProjectSubject{}).Filing(proposed), "owner", projectadapt.Apply); !errors.Is(err, db.ErrProjectSubject) {
		t.Fatalf("assignment accepted an unresolved subject: %v", err)
	}
	if err := importFiling("unresolved", (db.ProjectSubject{}).Filing(proposed)); err == nil {
		t.Fatal("import accepted an unresolved subject")
	}
	resolver := func(string) (string, []string) { return "mac", []string{"old-mac"} }
	key, err := db.ResolveProjectSubject("session", string(proposed.SubjectID), resolver)
	if err != nil {
		t.Fatal(err)
	}
	change, err := b.AssignProject(ctx, key.Filing(proposed), "owner", func(_ *assistantwire.ProjectAssignment, a assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error) {
		// Even a decision that tries to retarget the write has to use the resolved key.
		a.SubjectID = proposed.SubjectID
		return assistantwire.ProjectAssignmentChange{Assignment: a, Changed: true}, nil
	})
	if err != nil || change.Assignment.SubjectID != `["mac","session"]` {
		t.Fatalf("assignment bypassed the resolved key: %+v, %v", change, err)
	}
	importKey, err := db.ResolveProjectSubject("session", `["old-mac","imported"]`, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if err := importFiling("resolved", importKey.Filing(proposed)); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.assignments[[2]string{"session", `["mac","imported"]`}]; !ok || len(b.assignments) != 2 {
		t.Fatalf("import bypassed the resolved key: %v", b.assignments)
	}
}

func testProjectSubject(t *testing.T, kind, id string) db.ProjectSubject {
	t.Helper()
	subject, err := db.ResolveProjectSubject(kind, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func TestProjectBookImportRollsBackInvalidFilings(t *testing.T) {
	ctx := t.Context()
	at := time.Now().UTC()
	p := assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"}, CreatedAt: at}
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) {
		return []assistantwire.ProjectRecord{p}, map[string]string{"collision": "project.id_conflict"}
	}
	valid := assistantwire.ProjectAssignment{SubjectKind: "todo", SubjectID: "valid", State: "assigned", ProjectID: p.ID,
		Source: "import", Locked: true, UpdatedAt: at}
	for name, mutate := range map[string]func(*assistantwire.ProjectAssignment){
		"empty subject":    func(a *assistantwire.ProjectAssignment) { a.SubjectID = "" },
		"unknown kind":     func(a *assistantwire.ProjectAssignment) { a.SubjectKind = "invalid" },
		"owner unlocked":   func(a *assistantwire.ProjectAssignment) { a.Source, a.Locked = "user", false },
		"missing project":  func(a *assistantwire.ProjectAssignment) { a.ProjectID = "missing" },
		"invalid reason":   func(a *assistantwire.ProjectAssignment) { a.Reason = "\x00" },
		"unlocked holdout": func(a *assistantwire.ProjectAssignment) { a.State, a.ProjectID, a.Locked = "held_out", "", false },
	} {
		t.Run(name, func(t *testing.T) {
			var b projectBook
			bad := valid
			bad.SubjectID = "bad"
			mutate(&bad)
			key := testProjectSubject(t, valid.SubjectKind, string(valid.SubjectID))
			badKey, _ := db.ResolveProjectSubject(bad.SubjectKind, string(bad.SubjectID), nil)
			if err := b.ImportProjects(ctx, projectImportMarker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
				return []db.ProjectFiling{key.Filing(valid), badKey.Filing(bad)}
			}); err == nil {
				t.Fatal("expected an invalid import to fail")
			}
			if len(b.projects)+len(b.assignments)+len(b.events)+len(b.imports) != 0 {
				t.Fatal("failed import left partial data")
			}
			if err := b.ImportProjects(ctx, projectImportMarker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
				return []db.ProjectFiling{key.Filing(valid)}
			}); err != nil {
				t.Fatal(err)
			}
			if len(b.events) != 1 || b.imports[projectImportMarker]["collision"] != "project.id_conflict" {
				t.Fatal("retry did not commit the assignment, event and failure reason")
			}
		})
	}
}

type projectImportSettings struct {
	*memStore
	filingsRead     chan struct{}
	importCommitted func() bool
}

func (st *projectImportSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	found, err := st.memStore.Setting(ctx, key, out)
	if key == directionSessionsKey {
		select {
		case <-st.filingsRead:
		default:
			close(st.filingsRead)
		}
	}
	return found, err
}

func (st *projectImportSettings) PutSetting(ctx context.Context, key string, value any) error {
	if (key == directionSessionsKey || key == sessionRoutingKey) && st.importCommitted != nil && !st.importCommitted() {
		return fmt.Errorf("legacy setting %s reached storage before the import committed", key)
	}
	return st.memStore.PutSetting(ctx, key, value)
}

func TestProjectsImportSerializesLegacyWrites(t *testing.T) {
	ctx := t.Context()
	settings := &projectImportSettings{memStore: &memStore{}, filingsRead: make(chan struct{})}
	s := New(Options{Store: func() Store { return settings }})
	routing := SessionRoutingConfig{Projects: []RoutingProject{
		{ID: "first", Name: "First", MasterID: "direction-one"},
		{ID: "second", Name: "Second", MasterID: "direction-two"},
	}}
	if err := settings.PutSetting(ctx, sessionRoutingKey, routing); err != nil {
		t.Fatal(err)
	}
	ref := [2]string{"computer", "session"}
	id := runtimeListID(ref[0], ref[1])
	if err := settings.PutSetting(ctx, directionSessionsKey, map[string]*directionFiling{
		id: {Direction: "direction-one", At: time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}
	var checkCommit sync.Mutex
	settings.importCommitted = func() bool {
		checkCommit.Lock()
		defer checkCommit.Unlock()
		s.projects.mu.Lock()
		defer s.projects.mu.Unlock()
		_, done := s.projects.imports[projectImportMarker]
		return done
	}

	// Pause the import after the snapshot and before the project store can commit it.
	s.projects.mu.Lock()
	imported := make(chan error, 1)
	go func() { imported <- s.importProjects(ctx) }()
	select {
	case <-settings.filingsRead:
	case err := <-imported:
		s.projects.mu.Unlock()
		t.Fatalf("import returned before reading legacy filings: %v", err)
	}
	if s.sessionRouting.writeMu.TryLock() {
		s.sessionRouting.writeMu.Unlock()
		t.Error("routing writes were not locked through the import commit")
	}
	if s.directionFilings.mu.TryLock() {
		s.directionFilings.mu.Unlock()
		t.Error("direction writes were not locked through the import commit")
	}
	started := make(chan struct{})
	written := make(chan error, 2)
	go func() {
		started <- struct{}{}
		target := "direction-two"
		change, refusal, err := s.fileDirectionSession(ctx, directionAsk{
			key: ref, target: &target, row: proto.Session{SessionID: ref[1]}, listed: true, spaceOK: true,
		})
		if err == nil && (refusal != nil || !change.Changed) {
			err = fmt.Errorf("legacy filing was not changed: %+v, %+v", change, refusal)
		}
		written <- err
	}()
	go func() {
		started <- struct{}{}
		_, err := s.SetSessionRoutingConfig(ctx, SessionRoutingConfig{Projects: []RoutingProject{
			{ID: "first", Name: "Edited", MasterID: "direction-one"},
		}})
		written <- err
	}()
	<-started
	<-started
	s.projects.mu.Unlock()
	if err := <-imported; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-written; err != nil {
			t.Fatal(err)
		}
	}

	a, err := s.projectStore().GetProjectAssignment(ctx, testProjectSubject(t, "session", id))
	if err != nil || a.ProjectID != "first" || !a.Locked {
		t.Fatalf("import did not take the pre-edit snapshot: %+v, %v", a, err)
	}
	p, err := s.projectStore().GetProject(ctx, "first")
	if err != nil || p.Name != "Edited" {
		t.Fatalf("routing edit did not run after the import: %+v, %v", p, err)
	}
	var legacy map[string]*directionFiling
	if found, err := settings.Setting(ctx, directionSessionsKey, &legacy); err != nil || !found || legacy[id] == nil || legacy[id].Direction != "direction-two" {
		t.Fatalf("legacy move did not persist after the import: %v, %v", legacy, err)
	}
	var oldRouting SessionRoutingConfig
	if found, err := settings.Setting(ctx, sessionRoutingKey, &oldRouting); err != nil || !found ||
		len(oldRouting.Projects) != 2 || oldRouting.Projects[0].Name != "First" {
		t.Fatalf("legacy routing settings were overwritten: %+v, %v", oldRouting, err)
	}
}

type projectAliasGuardDevices struct{ *logicalAbsorbedDevices }

func (*projectAliasGuardDevices) ResolvePhysicalMachine(string) (string, []string) {
	return "computer", []string{"computer", "former-entry"}
}

func TestProjectAndLogicalUseSamePhysicalMachineResolver(t *testing.T) {
	d := &projectAliasGuardDevices{&logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs()}}}
	s := New(Options{Devices: d})
	key, err := s.projectSubject("session", runtimeListID("former-entry", "session"))
	if err != nil {
		t.Fatal(err)
	}
	_, canonical := key.Canonical()
	var expected []string
	for _, alias := range s.physicalAliases("former-entry") {
		expected = append(expected, runtimeListID(alias, "session"))
	}
	if !s.physicalSameMachine("former-entry", "computer") ||
		canonical != assistantwire.ProjectSubjectID(runtimeListID("computer", "session")) ||
		!slices.Equal(key.StorageIDs(), expected) {
		t.Fatalf("project: %s %v; logical: %v", canonical, key.StorageIDs(), expected)
	}
}

func TestProjectAliasImportRemovalAndOwnerChoice(t *testing.T) {
	var b projectBook
	ctx := t.Context()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) { return nil, nil }
	filing := func(machine, session, source string, signedAt time.Time) db.ProjectFiling {
		return testProjectSubject(t, "session", runtimeListID(machine, session)).Filing(assistantwire.ProjectAssignment{
			State: "held_out", Source: source, Locked: true, Reason: source, UpdatedAt: signedAt,
		})
	}
	owner := filing("computer", "owner-choice", "user", at)
	if _, err := b.AssignProject(ctx, owner, "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	if err := b.ImportProjects(ctx, projectImportMarker, plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
		return []db.ProjectFiling{
			filing("old", "removed", "import", at),
			filing("old", "owner-choice", "import", at.Add(time.Hour)),
		}
	}, []db.ProjectRemoval{{SessionKey: runtimeListID("computer", "removed"), At: at.Add(time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	resolved := func(session string) db.ProjectSubject {
		subject, err := db.ResolveProjectSubject("session", runtimeListID("computer", session), func(string) (string, []string) {
			return "computer", []string{"old"}
		})
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
	got, err := b.GetProjectAssignment(ctx, resolved("owner-choice"))
	if err != nil || got.Source != "user" {
		t.Fatalf("newer import displaced owner choice: %+v, %v", got, err)
	}
	if _, err := b.GetProjectAssignment(ctx, resolved("removed")); !errors.Is(err, db.ErrProjectNotFound) {
		t.Fatalf("late discovery revived a removed import: %v", err)
	}
	if _, err := b.GetProjectAssignment(ctx, filing("old", "removed", "import", at).Subject()); !errors.Is(err, db.ErrProjectNotFound) {
		t.Fatalf("suppressed import survived reconciliation: %v", err)
	}
}

func TestProjectSessionProjectionAndRouting(t *testing.T) {
	settings := &memStore{}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return settings }})
	ctx := t.Context()
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Leaders = []string{"release-lead", "fallback-lead"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.PutSetting(ctx, sessionRoutingKey, SessionRoutingConfig{
		GeneralMasterID: "fallback-lead",
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	_, err = s.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "release", Name: "Release", Status: "active", MasterDirectionID: "release-lead", DefaultPool: "release-pool",
	}, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	subject := testProjectSubject(t, "session", runtimeListID("computer", "session"))
	filing := subject.Filing(assistantwire.ProjectAssignment{ProjectID: "release", State: "assigned", Source: "user", UpdatedAt: at})
	if _, err := s.projectStore().AssignProject(ctx, filing, "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	session := proto.Session{MachineID: "computer", SessionID: "session", Cwd: "/work/checkout"}
	if route := s.ResolveSessionRoute(ctx, session.MachineID, session); route.Source != RouteSourceProjectAssignment ||
		route.ProjectID != "release" || route.ProjectName != "Release" || route.DirectionID != "release-lead" ||
		route.DefaultPool != "release-pool" {
		t.Fatalf("project route: %+v", route)
	}
	snap := s.newSessionRoutingSnapshot(ctx)
	s.loadSessionProjectRoutes(ctx, snap, []proto.Session{session}, true)
	snap.filings = map[[2]string]directionEntry{{"computer", "session"}: {directionFiling: directionFiling{At: at}}}
	if route := s.resolveSessionRouteWith(ctx, snap, "computer", "", "", session); route.Source != RouteSourceOwnerStandalone {
		t.Fatalf("owner filing lost precedence: %+v", route)
	}
	if _, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Leaders = []string{"fallback-lead"}
		return nil
	}); err == nil {
		t.Fatal("the bound project manager was removed independently")
	}
	if route := s.ResolveSessionRoute(ctx, session.MachineID, session); route.Source != RouteSourceProjectAssignment ||
		route.DirectionID != "release-lead" || route.ProjectNodeKey == "" {
		t.Fatalf("the refused change altered project routing: %+v", route)
	}
	live := []proto.Session{session}
	memberships := s.sessionTreeProjects(ctx, nil, live)
	view, err := sessiontree.ProjectSubtree(nil, live, sessiontree.NodeKey{MachineID: "computer", SessionID: "session"}, memberships)
	if err != nil || view.Projection.ProjectID != "release" || view.Projection.ProjectName != "Release" ||
		view.Projection.PlaceLabel != "checkout" {
		t.Fatalf("projection: %+v, %v", view.Projection, err)
	}
	restricted := context.WithValue(ctx, hideSessionTreeProjects{}, true)
	if got := s.sessionTreeProjects(restricted, nil, live); len(got) != 0 {
		t.Fatalf("restricted projection disclosed projects: %v", got)
	}
}

func TestProjectHeldOutStopsEffectiveInheritance(t *testing.T) {
	ctx := t.Context()
	settings := &memStore{}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return settings }})
	if _, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Leaders = []string{"project-lead", "fallback"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := settings.PutSetting(ctx, sessionRoutingKey, SessionRoutingConfig{GeneralMasterID: "fallback"}); err != nil {
		t.Fatal(err)
	}
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Status: "active", MasterDirectionID: "project-lead",
	}}); err != nil {
		t.Fatal(err)
	}
	parentKey := sessiontree.NodeKey{MachineID: "parent-computer", SessionID: "parent"}
	if _, err := s.sessionTreeStore().SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: parentKey.MachineID, SessionID: parentKey.SessionID,
	}); err != nil {
		t.Fatal(err)
	}
	parent := testProjectSubject(t, "session", runtimeListID(parentKey.MachineID, parentKey.SessionID))
	assigned := assistantwire.ProjectAssignment{ProjectID: "work", State: "assigned", Source: "user", Locked: true, UpdatedAt: time.Now()}
	if _, err := st.AssignProject(ctx, parent.Filing(assigned), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	child := proto.Session{MachineID: "computer", SessionID: "child", ParentSessionID: parentKey.SessionID}
	child.SetParentMachineID(parentKey.MachineID)
	grandchild := proto.Session{MachineID: "computer", SessionID: "grandchild", ParentSessionID: child.SessionID}
	live := []proto.Session{child, grandchild}
	s.fleet.shown = map[string][]proto.Session{"computer": live}
	childKey := sessiontree.NodeKey{MachineID: child.MachineID, SessionID: child.SessionID}
	childID := runtimeListID(child.MachineID, child.SessionID)
	childSubject := testProjectSubject(t, "session", childID)
	grandchildKey := sessiontree.NodeKey{MachineID: grandchild.MachineID, SessionID: grandchild.SessionID}
	if before := s.sessionTreeProjects(ctx, nil, live); before[childKey].ID != "work" || before[grandchildKey].ID != "work" {
		t.Fatalf("live children missed the persisted-only parent: %+v", before)
	}
	if route := s.ResolveSessionRoute(ctx, child.MachineID, child); route.DirectionID != "project-lead" {
		t.Fatalf("inherited route = %+v", route)
	}
	if route := s.ResolveSessionRoute(ctx, grandchild.MachineID, grandchild); route.DirectionID != "project-lead" {
		t.Fatalf("single route missed a live ancestor on the same computer: %+v", route)
	}
	held := assistantwire.ProjectAssignment{State: "held_out", Source: "user", Locked: true, UpdatedAt: time.Now()}
	if _, err := st.AssignProject(ctx, childSubject.Filing(held), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	batch := s.sessionTreeProjects(ctx, nil, live)
	if batch[childKey].ID != "" || batch[childKey].Path != "held_out" || batch[grandchildKey].ID != "" {
		t.Fatalf("batch effective projects after hold-out = %+v", batch)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/projects/assignments?subject_kind=session&subject_id="+url.QueryEscape(childID), nil)
	request.Header.Set(RoleHeader, roleFull)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	var single assistantwire.ProjectAssignment
	err := json.Unmarshal(response.Body.Bytes(), &single)
	if response.Code != http.StatusOK || err != nil || single.State != "held_out" || single.EffectiveProject == nil ||
		string(single.EffectiveProject.ProjectID) != string(batch[childKey].ID) || single.EffectiveProject.Path != batch[childKey].Path {
		t.Fatalf("single effective project = %d %s (%v)", response.Code, response.Body, err)
	}
	if route := s.ResolveSessionRoute(ctx, child.MachineID, child); route.DirectionID != "fallback" {
		t.Fatalf("a held-out child still routes to the Project Master: %+v", route)
	}
	if route := s.ResolveSessionRoute(ctx, grandchild.MachineID, grandchild); route.DirectionID != "fallback" {
		t.Fatalf("a descendant routed through a held-out ancestor: %+v", route)
	}
}

func TestProjectSortRequiresSavedSubjectAttributes(t *testing.T) {
	ctx := t.Context()
	s := New(Options{})
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	installTestProjectRule(t, s, "work", "session", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/work"}},
	})
	session := proto.Session{MachineID: "computer", SessionID: "offline"}
	id := runtimeListID(session.MachineID, session.SessionID)
	subject := testProjectSubject(t, "session", id)
	legacy := assistantwire.ProjectAssignment{State: "assigned", ProjectID: "work", Source: "rule", Reason: "matched a project signal",
		Confidence: 1, UpdatedAt: time.Now().UTC().Add(-time.Hour)}
	if _, err := st.AssignProject(ctx, subject.Filing(legacy), "sorter", projectadapt.ApplySort); err != nil {
		t.Fatal(err)
	}
	pass, err := s.projectRulePass(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := pass.sort(ctx, projectAttributeRecord{subject: subject}); !errors.Is(err, db.ErrProjectSubject) {
		t.Fatalf("a subject key alone entered the sorter: %v", err)
	}
	if err := s.sortProjectBatch(ctx, nil, false, true); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, subject); err != nil || a.State != "assigned" ||
		a.Reason != legacy.Reason || !a.UpdatedAt.Equal(legacy.UpdatedAt) {
		t.Fatalf("startup scan rewrote an offline filing: %+v, %v", a, err)
	}
	session.Cwd = "/other"
	if err := s.sortProjectBatch(ctx, map[projectSortKey]proto.Session{{"session", id}: session}, false, false); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, subject); err != nil || a.State != "unassigned" {
		t.Fatalf("first publication did not reevaluate the filing: %+v, %v", a, err)
	}
}

type projectSummaryMemStore struct {
	memStore
	histories map[[2]string]*db.ConversationHistory
}

func (st *projectSummaryMemStore) ConversationHistory(_ context.Context, machine, session string) (*db.ConversationHistory, error) {
	return st.histories[[2]string{machine, session}], nil
}

func TestProjectSortSummaryOnlyKeepsExistingFilingAtStartup(t *testing.T) {
	ctx := t.Context()
	history := &projectSummaryMemStore{histories: map[[2]string]*db.ConversationHistory{
		{"computer", "offline"}:      {SummaryKnown: true, Summary: "deploy notes"},
		{"computer", "summary-only"}: {SummaryKnown: true, Summary: "deploy notes"},
	}}
	s := New(Options{Store: func() Store { return history }})
	st := s.projectStore()
	for _, id := range []assistantwire.ProjectID{"work", "ops"} {
		if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Status: "active"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{
			{ID: "folder-work", Priority: 1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
				Enabled: true, ProjectID: "work", SubjectKinds: []string{"session"},
				Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/work"}}},
			}},
			{ID: "keyword-ops", Priority: 2, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
				Enabled: true, ProjectID: "ops", SubjectKinds: []string{"session"},
				Conditions: assistantwire.ProjectRuleConditions{Keywords: []string{"deploy"}},
			}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	offlineID := runtimeListID("computer", "offline")
	offlineSubject := testProjectSubject(t, "session", offlineID)
	legacy := assistantwire.ProjectAssignment{
		State: "assigned", ProjectID: "work", Source: "rule", Reason: "matched a project signal",
		Confidence: 1, UpdatedAt: time.Now().UTC().Add(-time.Hour),
	}
	if _, err := st.AssignProject(ctx, offlineSubject.Filing(legacy), "sorter", projectadapt.ApplySort); err != nil {
		t.Fatal(err)
	}

	// Guard: empty or partial records cannot overwrite an existing filing.
	pass, err := s.projectRulePass(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := pass.sort(ctx, projectAttributeRecord{subject: offlineSubject, attrs: assistantwire.ProjectRuleAttributes{Kind: "session"}}); !errors.Is(err, db.ErrProjectSubject) {
		t.Fatalf("attribute record without evidence entered the sorter: %v", err)
	}
	if err := pass.sort(ctx, projectAttributeRecord{
		subject: offlineSubject,
		attrs:   assistantwire.ProjectRuleAttributes{Kind: "session", Summary: "deploy notes"},
	}); err != nil {
		t.Fatalf("partial sort returned error: %v", err)
	}
	if a, err := st.GetProjectAssignment(ctx, offlineSubject); err != nil || a.State != "assigned" || a.ProjectID != "work" ||
		a.Reason != legacy.Reason || !a.UpdatedAt.Equal(legacy.UpdatedAt) {
		t.Fatalf("partial attribute record replaced an existing filing: %+v, %v", a, err)
	}

	// Startup rescan must keep the legacy folder filing even though ConversationHistory has a summary.
	if err := s.sortProjectBatch(ctx, nil, false, true); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, offlineSubject); err != nil || a.State != "assigned" || a.ProjectID != "work" ||
		a.Reason != legacy.Reason || !a.UpdatedAt.Equal(legacy.UpdatedAt) {
		t.Fatalf("startup scan replaced an offline filing that has only a summary: %+v, %v", a, err)
	}

	// Rule preview agrees with the sorter and keeps the existing filing while folder evidence is missing.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/project-rules/test",
		strings.NewReader(fmt.Sprintf(`{"subject_kind":"session","subject_id":%q}`, offlineID)))
	req.Header.Set(RoleHeader, roleFull)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	var preview assistantwire.ProjectRuleTestResult
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &preview) != nil ||
		preview.EffectiveProject == nil || preview.EffectiveProject.ProjectID != "work" || preview.EffectiveProject.Path != "own" {
		t.Fatalf("preview did not preserve existing filing without folder evidence: %d %s", rec.Code, rec.Body)
	}

	// An unfiled session with only a saved summary uses the summary as keyword evidence.
	summaryOnlyID := runtimeListID("computer", "summary-only")
	if err := s.sortProjectBatch(ctx, map[projectSortKey]proto.Session{{"session", summaryOnlyID}: {}}, false, false); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", summaryOnlyID)); err != nil || a.State != "assigned" || a.ProjectID != "ops" {
		t.Fatalf("unfiled summary-only session did not match keyword rule: %+v, %v", a, err)
	}

	// Once folder evidence arrives, the offline session is reevaluated normally.
	if err := s.sortProjectBatch(ctx, map[projectSortKey]proto.Session{
		{"session", offlineID}: {MachineID: "computer", SessionID: "offline", Cwd: "/other"},
	}, false, false); err != nil {
		t.Fatal(err)
	}
	if a, err := st.GetProjectAssignment(ctx, offlineSubject); err != nil || a.State != "assigned" || a.ProjectID != "ops" {
		t.Fatalf("session with arrived folder evidence was not reevaluated: %+v, %v", a, err)
	}
}

func TestProjectSortMatchesRealNodeGitIdentity(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("remote", "add", "origin", "https://github.com/example/project.git")

	realNode, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	peer := rpc.New("test-hub", h2nW)
	serveCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(func() {
		cancel()
		_ = h2nW.Close()
		_ = n2hW.Close()
		_ = h2nR.Close()
		_ = n2hR.Close()
	})
	go func() { _ = peer.Serve(serveCtx, n2hR) }()
	go func() { _ = realNode.Serve(serveCtx, h2nR, n2hW) }()

	hub := newFakeHub().withMachine()
	var seenOrigin string
	hub.answerNode("git.status", func(_ string, raw json.RawMessage) (any, error) {
		var out proto.RepositoryIdentity
		if err := peer.Call(ctx, "git.status", raw, &out); err != nil {
			return nil, err
		}
		seenOrigin = out.Origin
		return out, nil
	})

	s := New(Options{Hub: hub})
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}

	ruleForms := []string{
		"https://github.com/example/project",
		"https://github.com/example/project.git",
		"git@" + "github.com:example/project.git",
		"ssh://git@" + "github.com/example/project.git",
		"github.com/example/project",
		"github.com/example/project.git",
	}
	for i, ruleRepo := range ruleForms {
		t.Run(ruleRepo, func(t *testing.T) {
			if i == len(ruleForms)/2 {
				runGit("remote", "set-url", "origin", "git@"+"github.com:example/project.git")
			}
			_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
				return []assistantwire.ProjectRule{{
					ID: "remote-only", Priority: 1,
					ProjectRuleSpec: assistantwire.ProjectRuleSpec{
						Enabled: true, ProjectID: "work", SubjectKinds: []string{"session"},
						Conditions: assistantwire.ProjectRuleConditions{Repos: []string{ruleRepo}},
					},
				}}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			session := proto.Session{
				MachineID: "server",
				SessionID: fmt.Sprintf("worker-%d", i),
				RepoRoot:  repoDir,
			}
			id := runtimeListID(session.MachineID, session.SessionID)
			if err := s.sortProjectBatch(ctx, map[projectSortKey]proto.Session{{"session", id}: session}, false, false); err != nil {
				t.Fatal(err)
			}
			if seenOrigin != "github.com/example/project" {
				t.Fatalf("real node origin = %q, want %q", seenOrigin, "github.com/example/project")
			}
			cached, err := st.ProjectCheckoutRemote(ctx, session.MachineID, repoDir)
			if err != nil || cached == nil || *cached != "github.com/example/project" {
				t.Fatalf("checkout remote cache = %v, %v; want %q", cached, err, "github.com/example/project")
			}
			a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", id))
			if err != nil || a.State != "assigned" || a.ProjectID != "work" {
				t.Fatalf("rule %q missed real node response %q: %+v, %v", ruleRepo, seenOrigin, a, err)
			}
		})
	}

	// Single-label SSH host aliases (e.g. ~/.ssh/config Host buildbox) must also round-trip from node to sorter.
	t.Run("ssh host alias", func(t *testing.T) {
		aliasDir := t.TempDir()
		runAliasGit := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", aliasDir}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		runAliasGit("init")
		runAliasGit("remote", "add", "origin", "git@"+"buildbox:team/app.git")
		_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
			return []assistantwire.ProjectRule{{
				ID: "remote-alias", Priority: 1,
				ProjectRuleSpec: assistantwire.ProjectRuleSpec{
					Enabled: true, ProjectID: "work", SubjectKinds: []string{"session"},
					Conditions: assistantwire.ProjectRuleConditions{Repos: []string{"git@" + "buildbox:team/app.git"}},
				},
			}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		session := proto.Session{MachineID: "server", SessionID: "worker-alias", RepoRoot: aliasDir}
		id := runtimeListID(session.MachineID, session.SessionID)
		if err := s.sortProjectBatch(ctx, map[projectSortKey]proto.Session{{"session", id}: session}, false, false); err != nil {
			t.Fatal(err)
		}
		if seenOrigin != "buildbox/team/app" {
			t.Fatalf("real node origin = %q, want %q", seenOrigin, "buildbox/team/app")
		}
		cached, err := st.ProjectCheckoutRemote(ctx, session.MachineID, aliasDir)
		if err != nil || cached == nil || *cached != "buildbox/team/app" {
			t.Fatalf("checkout remote cache = %v, %v; want %q", cached, err, "buildbox/team/app")
		}
		a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", id))
		if err != nil || a.State != "assigned" || a.ProjectID != "work" {
			t.Fatalf("ssh alias rule missed real node response %q: %+v, %v", seenOrigin, a, err)
		}
	})
}

func TestProjectSortRetainsCheckoutRemoteUntilConfirmedAbsent(t *testing.T) {
	ctx := t.Context()
	hub := newFakeHub().withMachine()
	s := New(Options{Hub: hub})
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	const remote = "https://github.com/example/project"
	installTestProjectRule(t, s, "work", "session", assistantwire.ProjectRuleConditions{Repos: []string{remote}})
	session := proto.Session{MachineID: "server", SessionID: "worker", RepoRoot: "/work/a"}
	id := runtimeListID(session.MachineID, session.SessionID)
	subject := testProjectSubject(t, "session", id)
	check := func(origin proto.RepositoryIdentity, lookupErr error, want string) {
		t.Helper()
		hub.answerNode("git.status", func(string, json.RawMessage) (any, error) { return origin, lookupErr })
		if err := s.sortProjectBatch(ctx, map[projectSortKey]proto.Session{{"session", id}: session}, false, false); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetProjectAssignment(ctx, subject)
		if err != nil || got.State != want {
			t.Fatalf("lookup %+v, %v: filing = %+v, %v; want %s", origin, lookupErr, got, err, want)
		}
	}
	check(proto.RepositoryIdentity{Origin: remote}, nil, "assigned")
	check(proto.RepositoryIdentity{}, context.DeadlineExceeded, "assigned")
	check(proto.RepositoryIdentity{IsRepo: true}, nil, "assigned") // Older nodes cannot confirm absence.
	session.RepoRoot = "/work/b"
	check(proto.RepositoryIdentity{}, errors.New("git unavailable"), "unassigned")
	session.RepoRoot = "/work/a"
	check(proto.RepositoryIdentity{}, errors.New("git unavailable"), "assigned")
	check(proto.RepositoryIdentity{IsRepo: true, OriginAbsent: true}, nil, "unassigned")
	check(proto.RepositoryIdentity{}, context.DeadlineExceeded, "unassigned")
}

func TestProjectSortKeepsMigratedExternalBindingEffective(t *testing.T) {
	ctx := t.Context()
	s := New(Options{})
	st := s.projectStore()
	for _, id := range []assistantwire.ProjectID{"bound", "keyword"} {
		if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: id, Status: "active"}}); err != nil {
			t.Fatal(err)
		}
	}
	ref := assistantwire.ExternalRef{Provider: "github", Channel: "https://git.example.com",
		Container: assistantwire.ExternalRefNode{Kind: "repository", ID: "team/project"},
		Item:      assistantwire.ExternalRefNode{Kind: "pull_request", ID: "17"}}
	_, err := st.ChangeProjectRules(ctx, func(assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return []assistantwire.ProjectRule{
			{ID: "legacy-binding-a", Priority: 1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{Enabled: true, ProjectID: "bound",
				SubjectKinds: []string{"session", "todo", "inbox_item"}, Conditions: assistantwire.ProjectRuleConditions{ChannelRefs: []assistantwire.ExternalRef{ref}}}},
			{ID: "legacy-keyword", Priority: 2, ProjectRuleSpec: assistantwire.ProjectRuleSpec{Enabled: true, ProjectID: "keyword",
				SubjectKinds: []string{"todo", "inbox_item"}, Conditions: assistantwire.ProjectRuleConditions{Keywords: []string{"release"}}}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	other := ref
	other.Item.Kind = "issue"
	otherHost := ref
	otherHost.Channel = ""
	s.inbox.items = map[string]*InboxItem{
		"bound":  {ID: "bound", Title: "Release", ExternalPath: []assistantwire.ExternalRef{ref}},
		"issue":  {ID: "issue", Title: "Release", ExternalPath: []assistantwire.ExternalRef{other}},
		"public": {ID: "public", Title: "Release", ExternalPath: []assistantwire.ExternalRef{otherHost}},
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.todos["todo"] = &Todo{ID: "todo", Title: "Release", InboxItem: "bound"}
	s.origins.loaded = true
	s.origins.m = map[string]*convOrigin{"session": {MachineID: "computer", Origin: OriginInbox, Ref: "bound"}}
	sessionID := runtimeListID("computer", "session")
	unrelatedID := runtimeListID("computer", "unrelated")
	for _, tc := range []struct{ kind, id string }{{"inbox_item", "bound"}, {"todo", "todo"}, {"session", sessionID}} {
		subject := testProjectSubject(t, tc.kind, tc.id)
		a := assistantwire.ProjectAssignment{ProjectID: "bound", State: "assigned", Source: "explicit_binding", UpdatedAt: time.Now(), Confidence: 1}
		if _, err := st.AssignProject(ctx, subject.Filing(a), "sorter", projectadapt.ApplySort); err != nil {
			t.Fatal(err)
		}
	}
	pending := map[projectSortKey]proto.Session{
		{"session", sessionID}:   {MachineID: "computer", SessionID: "session"},
		{"session", unrelatedID}: {MachineID: "computer", SessionID: "unrelated", Title: "Release"},
	}
	if err := s.sortProjectBatch(ctx, pending, false, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, id, project string }{
		{"inbox_item", "bound", "bound"}, {"inbox_item", "issue", "keyword"}, {"inbox_item", "public", "keyword"},
		{"todo", "todo", "bound"}, {"session", sessionID, "bound"}, {"session", unrelatedID, ""},
	} {
		a, err := projectAssignmentOrEmpty(ctx, st, testProjectSubject(t, tc.kind, tc.id))
		if err != nil || string(a.ProjectID) != tc.project {
			t.Fatalf("filing of %s %s = %+v, %v; want %q", tc.kind, tc.id, a, err, tc.project)
		}
	}
}

func TestProjectSorterStoresOnlyDirectFilings(t *testing.T) {
	s := New(Options{})
	ctx := t.Context()
	at := time.Now().UTC()
	st := s.projectStore()
	_, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "release", Name: "Release", Status: "active", MasterDirectionID: "lead",
		Signals: assistantwire.ProjectSignals{Repos: []string{"/work/repo"}},
	}, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	installTestProjectRule(t, s, "release", "session", assistantwire.ProjectRuleConditions{Repos: []string{"/work/repo"}})
	if _, err := s.loadTodoInventory(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.mu.Lock()
	s.todos.todos["todo"] = &Todo{ID: "todo", Title: "Prepare release", InboxItem: "item", DirectionID: "lead"}
	s.todos.mu.Unlock()
	s.inbox.mu.Lock()
	s.inbox.items = map[string]*InboxItem{"item": {ID: "item", Title: "Release checklist", Last: "latest", TriagedAt: "latest"}}
	s.inbox.mu.Unlock()
	root := proto.Session{MachineID: "computer", SessionID: "z-root", RepoRoot: "/work/repo"}
	child := proto.Session{MachineID: "computer", SessionID: "a-child", ParentSessionID: root.SessionID}
	s.fleet.shown = map[string][]proto.Session{"computer": {root, child}}
	pending := map[projectSortKey]proto.Session{
		{"session", runtimeListID(root.MachineID, root.SessionID)}:   root,
		{"session", runtimeListID(child.MachineID, child.SessionID)}: child,
		{"todo", "todo"}:       {},
		{"inbox_item", "item"}: {},
	}
	if err := s.sortProjectBatch(ctx, pending, false, false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, id, path string }{
		{"session", runtimeListID(root.MachineID, root.SessionID), "own"},
		{"session", runtimeListID(child.MachineID, child.SessionID), "ancestor"},
		{"todo", "todo", ""},
		{"inbox_item", "item", ""},
	} {
		subject := testProjectSubject(t, tc.kind, tc.id)
		a, err := projectAssignmentOrEmpty(ctx, st, subject)
		if err != nil || (a.Source == "rule") != (tc.path == "own") || a.Locked {
			t.Fatalf("direct filing for %s: %+v, %v", tc.id, a, err)
		}
		p, err := s.effectiveProject(ctx, st, subject, a)
		if err != nil || tc.path == "" && p != nil || tc.path != "" && (p == nil || p.Path != tc.path || p.ProjectID != "release") {
			t.Fatalf("effective filing for %s: %+v, %v", tc.id, p, err)
		}
	}
	s.projects.mu.Lock()
	before := len(s.projects.events)
	s.projects.mu.Unlock()
	if err := s.sortProjectBatch(ctx, pending, false, false); err != nil {
		t.Fatal(err)
	}
	s.projects.mu.Lock()
	defer s.projects.mu.Unlock()
	if len(s.projects.events) != before {
		t.Fatalf("unchanged inputs added %d events", len(s.projects.events)-before)
	}
}

func TestProjectsImportBackfillKeepsPostCutoffLegacyRemoval(t *testing.T) {
	ctx := t.Context()
	settings := &memStore{}
	s := New(Options{Store: func() Store { return settings }})
	at := time.Now().UTC().Add(-time.Hour)
	earlyKey, lateKey := runtimeListID("computer", "early"), runtimeListID("computer", "late")
	aliasKey := runtimeListID("old-computer", "early")
	plan := func([]assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string) {
		return []assistantwire.ProjectRecord{{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}, CreatedAt: at}}, nil
	}
	filings := func([]assistantwire.ProjectRecord) []db.ProjectFiling {
		a := assistantwire.ProjectAssignment{ProjectID: "work", State: "assigned", Source: "import", Locked: true, UpdatedAt: at}
		return []db.ProjectFiling{
			testProjectSubject(t, "session", earlyKey).Filing(a),
			testProjectSubject(t, "session", lateKey).Filing(a),
		}
	}
	st := s.projectStore()
	if err := st.ImportProjects(ctx, projectImportMarker, plan, filings); err != nil {
		t.Fatal(err)
	}
	cutoff := s.projects.importedAt[projectImportMarker]
	before, after := cutoff.Add(-time.Minute), cutoff.Add(time.Minute)
	legacy := map[string]*directionFiling{
		aliasKey: {Direction: "lead", At: at, RemovedAt: &before},
		lateKey:  {Direction: "lead", At: at, RemovedAt: &after},
	}
	if err := settings.PutSetting(ctx, directionSessionsKey, legacy); err != nil {
		t.Fatal(err)
	}
	if err := s.importProjects(ctx); err != nil {
		t.Fatal(err)
	}

	early, err := db.ResolveProjectSubject("session", earlyKey, func(string) (string, []string) {
		return "computer", []string{"old-computer"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetProjectAssignment(ctx, early); !errors.Is(err, db.ErrProjectNotFound) {
		t.Fatalf("the removal retained at the cutoff did not suppress the older alias filing: %v", err)
	}
	a, err := st.GetProjectAssignment(ctx, testProjectSubject(t, "session", lateKey))
	if err != nil || !a.Locked || a.Source != "import" || a.ProjectID != "work" {
		t.Fatalf("a later legacy edit changed the imported filing: %+v, %v", a, err)
	}
	var stored map[string]*directionFiling
	if _, err := settings.Setting(ctx, directionSessionsKey, &stored); err != nil || !reflect.DeepEqual(stored, legacy) {
		t.Fatalf("legacy settings changed: %+v, %v", stored, err)
	}
}

func TestProjectSorterChecksProjectAgainBeforeFiling(t *testing.T) {
	for _, status := range []string{"paused", "archived", "merged", "active"} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			s := New(Options{})
			st := s.projectStore()
			target, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
				ID: "work", Status: "active", Signals: assistantwire.ProjectSignals{Keywords: []string{"release"}},
			}, CreatedAt: time.Now().UTC()})
			if err != nil {
				t.Fatal(err)
			}
			other, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "other", Status: "active"}})
			if err != nil {
				t.Fatal(err)
			}
			inboxID := "release-notice"
			s.inbox.items = map[string]*InboxItem{inboxID: {ID: inboxID, Title: "Release checklist"}}
			installTestProjectRule(t, s, "work", "inbox_item", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
			pass, err := s.projectRulePass(ctx, st)
			if err != nil {
				t.Fatal(err)
			}
			target.Status, target.Name = status, "Updated"
			if status == "merged" {
				target.MergedInto = other.ID
			}
			if _, err := st.UpdateProject(ctx, target); err != nil {
				t.Fatal(err)
			}
			key := projectSortKey{"inbox_item", inboxID}
			record, err := s.projectAttributes(ctx, st, testProjectSubject(t, key.kind, key.id))
			if err != nil || record == nil {
				t.Fatalf("missing inbox attributes: %v", err)
			}
			if err := pass.sort(ctx, *record); !errors.Is(err, db.ErrProjectConflict) {
				t.Fatalf("stale sort result: %v", err)
			}
			if _, err := st.GetProjectAssignment(ctx, testProjectSubject(t, key.kind, key.id)); !errors.Is(err, db.ErrProjectNotFound) || len(s.projects.events) != 0 {
				t.Fatalf("stale sort wrote a membership or event: %v, %+v", err, s.projects.events)
			}
		})
	}
}

func TestProjectEffectiveFollowsTodoWithoutStorage(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	ctx := t.Context()
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	installTestProjectRule(t, s, "work", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
	if _, err := s.loadTodoInventory(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.todos["todo"] = &Todo{ID: "todo", Title: "Release"}
	s.todos.activeBySession[[2]string{"computer", "agent"}] = "todo"
	s.queueProjectTodo("todo")
	waitProjectSorter(t, s)
	subject := testProjectSubject(t, "session", runtimeListID("computer", "agent"))
	project, err := s.effectiveProject(ctx, st, subject, assistantwire.ProjectAssignment{})
	if err != nil || project == nil || project.Path != "todo" || project.ProjectID != "work" {
		t.Fatalf("effective = %+v, %v", project, err)
	}
	if _, err := st.GetProjectAssignment(ctx, subject); !errors.Is(err, db.ErrProjectNotFound) {
		t.Fatalf("derived filing was stored: %v", err)
	}
	s.todos.mu.Lock()
	delete(s.todos.activeBySession, [2]string{"computer", "agent"})
	s.todos.mu.Unlock()
	if project, err := s.effectiveProject(ctx, st, subject, assistantwire.ProjectAssignment{}); project != nil || err != nil {
		t.Fatalf("effective after unlink = %+v, %v", project, err)
	}
}

func installTestProjectRule(t *testing.T, s *Service, id assistantwire.ProjectID, kind string, conditions assistantwire.ProjectRuleConditions) {
	t.Helper()
	_, err := s.projectStore().ChangeProjectRules(t.Context(), func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
		return append(set.Rules, assistantwire.ProjectRule{ID: "test-rule", Priority: 1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
			Enabled: true, ProjectID: id, SubjectKinds: []string{kind}, Conditions: conditions,
		}}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func waitProjectSorter(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.projectSorting.mu.Lock()
		running := s.projectSorting.running
		s.projectSorting.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("project sorter did not become idle")
		}
		time.Sleep(time.Millisecond)
	}
}

type countingProjectMemberships struct {
	projectStore
	batches     []int
	todoBatches []int
}

func (st *countingProjectMemberships) SessionProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error) {
	st.batches = append(st.batches, len(ids))
	return st.projectStore.SessionProjectAssignments(ctx, ids)
}

func (st *countingProjectMemberships) TodoProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, error) {
	st.todoBatches = append(st.todoBatches, len(ids))
	return st.projectStore.TodoProjectAssignments(ctx, ids)
}

func TestProjectFleetRoutingBatchesLinkedTodoFilings(t *testing.T) {
	s := New(Options{})
	ctx := t.Context()
	st := &countingProjectMemberships{projectStore: s.projectStore()}
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadTodoInventory(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		s.todos.todos[id] = &Todo{ID: id}
		subject := testProjectSubject(t, "todo", id)
		a := assistantwire.ProjectAssignment{State: "assigned", ProjectID: "work", Source: "user", Locked: true, UpdatedAt: time.Now()}
		if _, err := st.AssignProject(ctx, subject.Filing(a), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	keys := []sessiontree.NodeKey{{MachineID: "first-computer", SessionID: "agent"}, {MachineID: "second-computer", SessionID: "agent"},
		{MachineID: "second-computer", SessionID: "another-agent"}}
	for i, id := range []string{"first", "second", "first"} {
		s.todos.activeBySession[[2]string{keys[i].MachineID, keys[i].SessionID}] = id
	}
	got, err := s.effectiveSessionProjects(ctx, st, keys, nil, nil, nil)
	if err != nil || len(got) != len(keys) || !slices.Equal(st.todoBatches, []int{2}) {
		t.Fatalf("fleet to-do filings: %+v, %v, batches %v", got, err, st.todoBatches)
	}
	for _, key := range keys {
		if a := got[key]; a.ProjectID != "work" || a.Path != "todo" {
			t.Fatalf("effective project for %+v: %+v", key, a)
		}
	}
}

func TestProjectFleetRoutingReadsMembershipsInBatches(t *testing.T) {
	ctx := t.Context()
	s := New(Options{Devices: &projectAliasGuardDevices{&logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs()}}}})
	st := &countingProjectMemberships{projectStore: s.projectStore()}
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	filing := testProjectSubject(t, "session", runtimeListID("former-entry", "session-0")).Filing(
		assistantwire.ProjectAssignment{State: "assigned", Source: "user", ProjectID: "work", UpdatedAt: time.Now()})
	if _, err := st.AssignProject(ctx, filing, "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	keys := make([]sessiontree.NodeKey, 300)
	for i := range keys {
		keys[i] = sessiontree.NodeKey{MachineID: "computer", SessionID: fmt.Sprintf("session-%d", i)}
	}
	got, err := s.effectiveSessionProjects(ctx, st, keys, nil, nil, nil)
	if err != nil || len(got) != 1 || got[keys[0]].ProjectID != "work" || !slices.Equal(st.batches, []int{512, 88}) {
		t.Fatalf("fleet project memberships: %v, %v, batch sizes %v", got, err, st.batches)
	}
}

func TestProjectSorterQueuesInboxRowsBeyondNotificationCap(t *testing.T) {
	ctx := t.Context()
	hub := newFakeHub().withMachine()
	hub.inbox = &fakeInbox{}
	st := newInboxMemStore()
	s := New(Options{Hub: hub, Store: func() Store { return st }})
	if err := s.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Status: "active", Signals: assistantwire.ProjectSignals{Keywords: []string{"release"}},
	}}); err != nil {
		t.Fatal(err)
	}
	installTestProjectRule(t, s, "work", "inbox_item", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
	items := inboxSaveItems(51)
	for _, item := range items {
		item.Title, item.Last, item.TriagedAt = "Release checklist", "latest", "latest"
	}
	registerInboxSaveItems(s, items)
	if failed := s.saveInbox(ctx, items); len(failed) != 0 {
		t.Fatalf("failed to save items: %v", failed)
	}
	waitProjectSorter(t, s)
	changes := hub.inbox.changes()
	if len(changes) != 1 || len(changes[0].Items) != 50 {
		t.Fatalf("unexpected Inbox notifications: %+v", changes)
	}
	for _, item := range items {
		if !st.saved(item.ID) {
			t.Fatalf("%s was not persisted", item.ID)
		}
		a, err := s.projectStore().GetProjectAssignment(ctx, testProjectSubject(t, "inbox_item", item.ID))
		if err != nil || a.ProjectID != "work" {
			t.Fatalf("persisted item %s was skipped: %+v, %v", item.ID, a, err)
		}
	}
}

func TestProjectRuleWarningsNormalizeLinkedHomes(t *testing.T) {
	projects := []assistantwire.ProjectRecord{
		{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "target", Status: "active"}},
	}
	projectRule := func(id assistantwire.ProjectRuleID, priority int64, target assistantwire.ProjectID,
		conditions assistantwire.ProjectRuleConditions, kind string,
	) assistantwire.ProjectRule {
		return assistantwire.ProjectRule{ID: id, Priority: priority, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
			Enabled: true, ProjectID: target, SubjectKinds: []string{kind}, Conditions: conditions,
		}}
	}
	earlier := projectRule("earlier", 1, "work", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "/mnt/home"}},
	}, "session")
	later := projectRule("later", 2, "target", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "host", Pattern: "/mnt/home/user/code"}},
	}, "session")
	homes := map[string][2]string{"host": {"/home/user", "/mnt/home/user"}}
	rules := []assistantwire.ProjectRule{earlier, later}
	warnings, err := projectadapt.ProjectRuleWarnings(normalizeProjectWarningFolders(rules, homes), projects)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("linked-home rule was reported shadowed: %+v, %v", warnings, err)
	}
	got, err := projectadapt.EvaluateProjectRules(rules, projects, assistantwire.ProjectRuleAttributes{
		Kind: "session", Machine: "host", Folder: "/mnt/home/user/code/subdir",
	}, homes["host"][0], homes["host"][1], false)
	if err != nil || got.MatchedRule == nil || got.MatchedRule.ID != later.ID {
		t.Fatalf("linked-home match = %+v, %v", got, err)
	}
	rules[0].Conditions.Folders[0].Pattern = "~/code"
	warnings, err = projectadapt.ProjectRuleWarnings(normalizeProjectWarningFolders(rules, homes), projects)
	if err != nil || len(warnings) != 1 || warnings[0].ShadowedBy != earlier.ID {
		t.Fatalf("equivalent home names weren't recognized: %+v, %v", warnings, err)
	}
}

func TestProjectRulesHTTP(t *testing.T) {
	s := New(Options{})
	ctx := t.Context()
	st := s.projectStore()
	for _, p := range []assistantwire.ProjectRecord{
		{ProjectSpec: assistantwire.ProjectSpec{ID: "first", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "next", Status: "active"}},
		{ProjectSpec: assistantwire.ProjectSpec{ID: "paused", Status: "paused"}},
	} {
		if _, err := st.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	s.inbox.items = map[string]*InboxItem{"notice": {ID: "notice", Title: "Release notes"}}
	const base = "/api/v1/project-rules"
	request := func(method, suffix, role, body string, status int, target any) {
		t.Helper()
		r := httptest.NewRequest(method, base+suffix, strings.NewReader(body))
		r.Header.Set(RoleHeader, role)
		r.Header.Set("Accept-Language", "en")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, suffix, w.Code, status, w.Body)
		}
		if target != nil {
			if err := json.Unmarshal(w.Body.Bytes(), target); err != nil {
				t.Fatal(err)
			}
		}
	}
	var set assistantwire.ProjectRuleset
	create := httptest.NewRequest(http.MethodPost, "/api/v1/projects", strings.NewReader(`{"id":"rules","name":"Rules"}`))
	create.Header.Set(RoleHeader, roleFull)
	created := httptest.NewRecorder()
	s.ServeHTTP(created, create)
	if created.Code != http.StatusCreated {
		t.Fatalf("create project named rules: %d %s", created.Code, created.Body)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/rules", nil)
	r.Header.Set(RoleHeader, roleFull)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var detail assistantwire.ProjectRecord
	if err := json.Unmarshal(w.Body.Bytes(), &detail); w.Code != http.StatusOK || err != nil || detail.ID != "rules" {
		t.Fatalf("project named rules: %d %s (%v)", w.Code, w.Body, err)
	}
	request("GET", "", roleExtension, "", 403, nil)
	request("POST", "/test", roleAnswer, "{}", 403, nil)
	request("GET", "", roleFull, "", 200, &set)
	if set.Revision != 1 || set.Rules == nil || len(set.Rules) != 0 {
		t.Fatalf("empty ruleset = %+v", set)
	}
	request("POST", "", roleFull, `{"project_id":"first","subject_kinds":["inbox_item"]}`, 400, nil)
	request("POST", "", roleFull, `{"project_id":"missing","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 400, nil)
	request("POST", "", roleFull, `{"project_id":"first","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 201, &set)
	first := set.Rules[0]
	request("POST", "", roleFull, `{"priority":1,"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 409, nil)
	request("POST", "", roleFull, `{"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 201, &set)
	next := set.Rules[1]
	request("POST", "", roleFull, `{"priority":0,"project_id":"paused","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 201, &set)
	paused := set.Rules[0]
	var conflicts struct {
		Warnings []assistantwire.ProjectRuleWarning
	}
	request("GET", "/conflicts", roleFull, "", 200, &conflicts)
	if len(conflicts.Warnings) != 2 || conflicts.Warnings[0].RuleID != paused.ID ||
		conflicts.Warnings[0].Reason != "inactive_target" || conflicts.Warnings[1].ShadowedBy != first.ID {
		t.Fatalf("warnings = %+v", conflicts.Warnings)
	}
	var preview assistantwire.ProjectRuleTestResult
	request("POST", "/test", roleFull, `{"attributes":{"kind":"inbox_item","summary":"RELEASE"}}`, 200, &preview)
	if preview.MatchedRule == nil || preview.MatchedRule.ID != first.ID || len(preview.Evaluated) != 2 ||
		preview.Evaluated[0].Message != "The target Project is inactive." ||
		preview.EffectiveProject == nil || preview.EffectiveProject.Path != "own" {
		t.Fatalf("preview = %+v", preview)
	}
	order := func(status int, revision int64, ids ...assistantwire.ProjectRuleID) {
		t.Helper()
		body, err := json.Marshal(assistantwire.ProjectRuleOrder{Revision: revision, IDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		var into any
		if status == 200 {
			into = &set
		}
		request("PUT", "/order", roleFull, string(body), status, into)
	}
	order(400, set.Revision, next.ID, next.ID, first.ID)
	order(409, set.Revision-1, next.ID, paused.ID, first.ID)
	order(200, set.Revision, next.ID, paused.ID, first.ID)
	if set.Rules[0].ID != next.ID || set.Rules[0].Priority != 1 {
		t.Fatalf("reordered rules = %+v", set)
	}
	waitProjectSorter(t, s)
	subject := testProjectSubject(t, "inbox_item", "notice")
	if a, err := st.GetProjectAssignment(ctx, subject); err != nil || a.ProjectID != "next" {
		t.Fatalf("rerouted filing = %+v, %v", a, err)
	}
	unchanged := set.Revision
	// Keep the worker idle but marked as running so any erroneous scan remains queued.
	s.projectSorting.mu.Lock()
	s.projectSorting.running = true
	s.projectSorting.mu.Unlock()
	request("PUT", "/"+string(next.ID), roleFull, `{"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 200, &set)
	s.projectSorting.mu.Lock()
	queued := s.projectSorting.rescan
	s.projectSorting.running = false
	s.projectSorting.mu.Unlock()
	if queued || set.Revision != unchanged {
		t.Fatalf("identical rule update queued a scan or changed revision: scan=%v revision=%d", queued, set.Revision)
	}
	request("PUT", "/"+string(next.ID), roleFull, `{"enabled":false,"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 200, &set)
	request("POST", "/test", roleFull, `{"subject_kind":"inbox_item","subject_id":"notice"}`, 200, &preview)
	if preview.MatchedRule == nil || preview.MatchedRule.ID != first.ID || preview.Evaluated[0].Reason != "disabled" {
		t.Fatalf("preview after edit = %+v", preview)
	}
	request("DELETE", "/"+string(next.ID), roleFull, "", 200, &set)
	request("DELETE", "/"+string(next.ID), roleFull, "", 404, nil)
	waitProjectSorter(t, s)
	if a, err := st.GetProjectAssignment(ctx, subject); err != nil || a.ProjectID != "first" {
		t.Fatalf("filing after delete = %+v, %v", a, err)
	}
}
