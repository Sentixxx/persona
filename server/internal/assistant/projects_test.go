package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	projectscomp "github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/projectshost"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func requireProjects(t *testing.T) {
	t.Helper()
	if !projectshost.InBuild() {
		t.Skip("Projects is absent from this build")
	}
}

func TestProjectsHTTP(t *testing.T) {
	requireProjects(t)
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
	if !reflect.DeepEqual(saved, first) {
		t.Fatalf("identical retry changed filing: %+v", saved)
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
	requireProjects(t)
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

func testProjectSubject(t *testing.T, kind, id string) db.ProjectSubject {
	t.Helper()
	subject, err := db.ResolveProjectSubject(kind, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

type projectAliasGuardDevices struct{ *logicalAbsorbedDevices }

func (*projectAliasGuardDevices) ResolvePhysicalMachine(string) (string, []string) {
	return "computer", []string{"computer", "former-entry"}
}

func TestProjectAndLogicalUseSamePhysicalMachineResolver(t *testing.T) {
	d := &projectAliasGuardDevices{&logicalAbsorbedDevices{&aliasDevs{fleetDevs: newFleetDevs()}}}
	s := New(Options{Devices: d})
	key, err := s.projects().ProjectSubject("session", runtimeListID("former-entry", "session"))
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
	var b projectscomp.ProjectBook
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
	if err := b.ImportProjects(ctx, "projects.legacy_import_v1", plan, func([]assistantwire.ProjectRecord) []db.ProjectFiling {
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
	if err := settings.PutSetting(ctx, "assistant.session_routing", projectscomp.SessionRoutingConfig{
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
	if route := s.ResolveSessionRoute(ctx, session.MachineID, session); route.Source != projectscomp.RouteSourceProjectAssignment ||
		route.ProjectID != "release" || route.ProjectName != "Release" || route.DirectionID != "release-lead" ||
		route.DefaultPool != "release-pool" {
		t.Fatalf("project route: %+v", route)
	}
	if _, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Leaders = []string{"fallback-lead"}
		return nil
	}); err == nil {
		t.Fatal("the bound project manager was removed independently")
	}
	if route := s.ResolveSessionRoute(ctx, session.MachineID, session); route.Source != projectscomp.RouteSourceProjectAssignment ||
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
	restricted := context.WithValue(ctx, projectscomp.HideSessionTreeProjects{}, true)
	if got := s.sessionTreeProjects(restricted, nil, live); len(got) != 0 {
		t.Fatalf("restricted projection disclosed projects: %v", got)
	}
}

func TestProjectHeldOutStopsEffectiveInheritance(t *testing.T) {
	requireProjects(t)
	ctx := t.Context()
	settings := &memStore{}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return settings }})
	if _, err := s.updateSettings(ctx, func(v *Settings) error {
		v.Leaders = []string{"project-lead", "fallback"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := settings.PutSetting(ctx, "assistant.session_routing", projectscomp.SessionRoutingConfig{GeneralMasterID: "fallback"}); err != nil {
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

func TestProjectEffectiveFollowsTodoWithoutStorage(t *testing.T) {
	s := New(Options{Hub: newFakeHub()})
	ctx := t.Context()
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Status: "active"}}); err != nil {
		t.Fatal(err)
	}
	installRule := func(id assistantwire.ProjectID, kind string, conditions assistantwire.ProjectRuleConditions) {
		_, err := st.ChangeProjectRules(ctx, func(set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRule, error) {
			return append(set.Rules, assistantwire.ProjectRule{ID: "test-rule", Priority: 1, ProjectRuleSpec: assistantwire.ProjectRuleSpec{
				Enabled: true, ProjectID: id, SubjectKinds: []string{kind}, Conditions: conditions,
			}}), nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	installRule("work", "todo", assistantwire.ProjectRuleConditions{Keywords: []string{"release"}})
	if _, err := s.loadTodoInventory(ctx); err != nil {
		t.Fatal(err)
	}
	s.todos.todos["todo"] = &Todo{ID: "todo", Title: "Release"}
	s.todos.activeBySession[[2]string{"computer", "agent"}] = "todo"
	s.queueProjectTodo("todo")
	waitProjectAssignment(t, s, testProjectSubject(t, "todo", "todo"), "work")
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

func waitProjectAssignment(t *testing.T, s *Service, subject db.ProjectSubject, want assistantwire.ProjectID) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		a, err := s.projectStore().GetProjectAssignment(t.Context(), subject)
		if err == nil && a.ProjectID == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("project sorter did not file %+v to %q (last: %+v, %v)", subject, want, a, err)
		}
		time.Sleep(time.Millisecond)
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
	waitProjectAssignment(t, s, testProjectSubject(t, "inbox_item", items[len(items)-1].ID), "work")
	changes := hub.inbox.changes()
	if len(changes) != 1 || len(changes[0].Items) != 50 {
		t.Fatalf("unexpected Inbox notifications: %+v", changes)
	}
	for _, item := range items {
		if !st.saved(item.ID) {
			t.Fatalf("%s was not persisted", item.ID)
		}
		waitProjectAssignment(t, s, testProjectSubject(t, "inbox_item", item.ID), "work")
	}
}

func TestProjectRulesHTTP(t *testing.T) {
	requireProjects(t)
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
	waitProjectAssignment(t, s, testProjectSubject(t, "inbox_item", "notice"), "next")
	unchanged := set.Revision
	request("PUT", "/"+string(next.ID), roleFull, `{"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 200, &set)
	if set.Revision != unchanged {
		t.Fatalf("identical rule update changed revision: %d -> %d", unchanged, set.Revision)
	}
	request("PUT", "/"+string(next.ID), roleFull, `{"enabled":false,"project_id":"next","subject_kinds":["inbox_item"],"conditions":{"keywords":["release"]}}`, 200, &set)
	request("POST", "/test", roleFull, `{"subject_kind":"inbox_item","subject_id":"notice"}`, 200, &preview)
	if preview.MatchedRule == nil || preview.MatchedRule.ID != first.ID || preview.Evaluated[0].Reason != "disabled" {
		t.Fatalf("preview after edit = %+v", preview)
	}
	request("DELETE", "/"+string(next.ID), roleFull, "", 200, &set)
	request("DELETE", "/"+string(next.ID), roleFull, "", 404, nil)
	waitProjectAssignment(t, s, testProjectSubject(t, "inbox_item", "notice"), "first")
}
