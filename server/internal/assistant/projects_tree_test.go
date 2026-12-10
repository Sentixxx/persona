package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentevent"
	projectscomp "github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func projectTreeRequest(t *testing.T, s *Service, method, path, body string, status int, into any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if isProjectsRoute(method + " " + req.URL.Path) {
		requireProjects(t)
	}
	req.Header.Set(RoleHeader, roleFull)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProjectTreeFilesSessionsAndAttenuatesPolicy(t *testing.T) {
	requireProjects(t)
	ctx := t.Context()
	s := New(Options{})
	store := s.projectStore()
	if err := store.InitializeProjectTree(ctx, "box", "main-chat"); err != nil {
		t.Fatal(err)
	}
	create := func(id, parent string) assistantwire.ProjectRecord {
		t.Helper()
		p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{
			ProjectSpec: assistantwire.ProjectSpec{ID: assistantwire.ProjectID(id), ParentID: assistantwire.ProjectID(parent),
				Name: id, Status: "active"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	top := create("top", "")
	nested := create("nested", "top")
	create("third", "nested")
	if _, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "deep", ParentID: "third", Status: "active",
	}}); !errors.Is(err, sessiontree.ErrMaxDepthExceeded) {
		t.Fatalf("fourth level: %v", err)
	}
	tree := s.sessionTreeStore()
	projectKey := projectscomp.ProjectNodeKey(nested.NodeKey)
	project, err := tree.SessionTreeGet(ctx, projectKey.MachineID, projectKey.SessionID)
	if err != nil || project == nil || project.Kind != proto.SessionTreeKindProject || project.Depth != 2 ||
		project.ParentEntityRef() != proto.EntityRef(top.NodeKey) || project.RootSessionID != "main-chat" ||
		!project.Hibernated || project.ResumeHandle != "" {
		t.Fatalf("dormant sub-project: %+v, %v", project, err)
	}
	pol := sessiontree.DefaultRootPolicy()
	pol.AllowOutbound, pol.MaxDepth = true, 8
	if _, err := tree.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "worker", Policy: &pol,
	}); err != nil {
		t.Fatal(err)
	}
	subject := testProjectSubject(t, "session", runtimeListID("box", "worker"))
	file := func(state string, id assistantwire.ProjectID) assistantwire.ProjectAssignment {
		t.Helper()
		result, err := store.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: id, State: state, Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply)
		if err != nil || !result.Changed || !result.Assignment.Locked {
			t.Fatalf("file %s: %+v, %v", state, result, err)
		}
		return result.Assignment
	}
	file("assigned", nested.ID)
	view, err := s.SessionTreeGet(ctx, "box", "worker")
	if err != nil || view.Node.ParentEntityRef() != proto.EntityRef(nested.NodeKey) || view.Node.Depth != 3 ||
		view.Node.Policy.AllowWrite || view.Node.Policy.AllowOutbound || view.Node.Policy.MaxDepth != 3 ||
		view.Projection.ProjectID != "nested" || view.Projection.ProjectNodeKey != nested.NodeKey {
		t.Fatalf("filed worker: %+v, %v", view, err)
	}
	if _, err := s.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{MachineID: "box", SessionID: "worker"}); !errors.Is(err, sessiontree.ErrInvalidState) {
		t.Fatalf("generic reparent bypassed owner filing: %v", err)
	}
	out := file("held_out", "")
	view, err = s.SessionTreeGet(ctx, "box", "worker")
	if err != nil || view.Node.ParentSessionID != "main-chat" || view.Node.Depth != 1 || view.Node.Policy.AllowWrite ||
		view.Projection.ProjectPath != "held_out" || view.Projection.ProjectID != "" || out.NodeKey != string(view.Node.EntityRef()) {
		t.Fatalf("Unsorted worker: %+v, %+v, %v", view, out, err)
	}
}

func TestProjectTreeManagerStartsOnDemandAndStaysResident(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.treeLifecycle = true
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Main: "main-chat", MainMachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &p)
	if f.sent() != 0 || len(f.started()) != 0 || p.NodeKey == "" || p.ManagerSessionID != "" ||
		p.MasterDirectionID.String() == projectscomp.ProjectNodeKey(p.NodeKey).SessionID ||
		p.Manager.State != assistantwire.ProjectManagerNotStarted {
		t.Fatalf("creation launched a manager or lost the node key: %+v, %v", p, f.started())
	}
	var routing struct {
		Leaders []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"leaders"`
	}
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/assistant/routing", "", 200, &routing)
	if len(routing.Leaders) != 1 || routing.Leaders[0].ID != p.MasterDirectionID.String() || routing.Leaders[0].Name != "Work" {
		t.Fatalf("expected one dormant leader: %+v", routing.Leaders)
	}
	if ids, err := s.leaderList(ctx, s.settings(ctx), []string{p.MasterDirectionID.String()}); err != nil || !slices.Equal(ids, []string{p.MasterDirectionID.String()}) {
		t.Fatalf("dormant leader could not be kept in the leader settings: %v, %v", ids, err)
	}
	for i := range sessiontree.DefaultMaxTreeActive {
		subject := testProjectSubject(t, "session", runtimeListID("server", fmt.Sprintf("offline-%d", i)))
		if _, err := s.projectStore().AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: p.ID, State: "assigned", Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	key := projectscomp.ProjectNodeKey(p.NodeKey)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/messages", `{"text":"Check the work","client_msg_id":"message-001"}`, 200, nil)
	n, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.Hibernated || n.ResumeHandle == "" || f.sent() != 1 {
		t.Fatalf("manager did not start on message: %+v, %v, %v", n, err, f.started())
	}
	if sends := f.sentOnce; len(sends) == 0 || sends[len(sends)-1]["session_id"] != n.ResumeHandle {
		t.Fatalf("message was not sent to the runtime: %v", sends)
	}
	idle := proto.Session{Assistant: true, MachineID: key.MachineID, SessionID: n.ResumeHandle, Status: proto.StatusIdle, State: proto.StateIdle,
		LastText: "Ready", UpdatedAt: time.Now().Add(-3 * time.Hour)}
	f.setSessions(key.MachineID, idle)
	s.fleet.shownMu.Lock()
	s.fleet.shown = map[string][]proto.Session{key.MachineID: {idle}}
	s.fleet.shownMu.Unlock()
	f.answerNode(assistantwire.DeviceSessionTreeStop, func(string, json.RawMessage) (any, error) {
		return map[string]bool{"stopped": true}, nil
	})
	// Project managers stay resident since f6922b2f54: an idle one is never hibernated, however long it has been idle.
	if decisions := s.RunSessionTreeHibernatePass(ctx, time.Now()); len(decisions) != 0 {
		t.Fatalf("a resident manager was hibernated: %+v", decisions)
	}
	n, err = s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.Hibernated || n.Hibernating || n.ResumeHandle == "" {
		t.Fatalf("the resident manager lost its running node: %+v, %v", n, err)
	}
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.NodeKey != string(n.EntityRef()) || p.Manager.State == assistantwire.ProjectManagerHibernated || f.sent() != 1 {
		t.Fatalf("a detail read changed the manager: %+v, %v", p, f.started())
	}
	var opened assistantwire.ProjectManager
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, &opened)
	if opened.SessionID.String() != n.ResumeHandle || opened.DirectionID != p.MasterDirectionID || f.sent() != 1 {
		t.Fatalf("opening did not reuse the running manager: %+v, %v", opened, f.started())
	}
}

func TestProjectTreeRuleTargetByNodeKey(t *testing.T) {
	s := New(Options{})
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &p)
	var rules assistantwire.ProjectRuleset
	body, _ := json.Marshal(assistantwire.ProjectRuleInput{ProjectRuleSpec: assistantwire.ProjectRuleSpec{
		NodeKey: p.NodeKey, SubjectKinds: []string{"todo"}, Conditions: assistantwire.ProjectRuleConditions{Keywords: []string{"launch"}},
	}})
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/project-rules", string(body), 201, &rules)
	if len(rules.Rules) != 1 || rules.Rules[0].NodeKey != p.NodeKey || rules.Rules[0].ProjectID != "work" {
		t.Fatalf("rule target did not retain its compatibility ID: %+v", rules)
	}
	var result assistantwire.ProjectRuleTestResult
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/project-rules/test",
		`{"attributes":{"kind":"todo","title":"Launch checklist"}}`, 200, &result)
	if result.MatchedRule == nil || result.EffectiveProject == nil || result.EffectiveProject.NodeKey != p.NodeKey {
		t.Fatalf("rule did not resolve the target node: %+v", result)
	}
}

func TestProjectTreeReportWakesManagerAndSiblingsStayHidden(t *testing.T) {
	requireProjects(t)
	ctx := t.Context()
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	store := s.projectStore()
	if err := store.InitializeProjectTree(ctx, "server", "main-chat"); err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"worker", "sibling"} {
		// A session filed before it is seen gets a dormant placeholder node (3d94814233); these two are running.
		if err := s.registerSessionTreeRows(ctx, []proto.Session{{MachineID: "server", SessionID: id}}); err != nil {
			t.Fatal(err)
		}
		subject := testProjectSubject(t, "session", runtimeListID("server", id))
		if _, err := store.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: p.ID, State: "assigned", Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	caller := withToolCaller(ctx, "server", "worker")
	if err := s.projectSendRefusal(caller, "server", "sibling"); err == nil {
		t.Fatal("a worker could address a sibling")
	}
	key := projectscomp.ProjectNodeKey(p.NodeKey)
	if err := s.projectSendRefusal(caller, key.MachineID, key.SessionID); err == nil {
		t.Fatal("a worker could bypass reporting to its manager")
	}
	if res := s.agentTool(ctx, "server", "worker", "tree_report", json.RawMessage(`{"kind":"progress","text":"Ready for review."}`)); res.IsError {
		t.Fatalf("tree_report error: %+v", res)
	}
	n, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.Hibernated || n.ResumeHandle == "" || f.sent() != 1 || len(f.started()) != 0 {
		t.Fatalf("report failed to wake project manager: %+v, %v", n, err)
	}
	events := s.SessionTreeEvents(proto.EntityRef(p.NodeKey), proto.SessionEntityRef("server", "worker"))
	if len(events) != 1 || events[0].Kind != proto.SessionTreeEventReport || len(f.sentOnce) != 1 || f.sentOnce[0]["session_id"] != n.ResumeHandle {
		t.Fatalf("report did not use its parent and runtime: events %+v, sends %v", events, f.sentOnce)
	}
}

func TestProjectTreeResumeAndConfigResolveBeforeAccess(t *testing.T) {
	s, f := newSessionTreeTestService(t)
	ctx := t.Context()
	store := s.projectStore()
	if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "private", Name: "Private", Status: "paused",
	}})
	if err != nil {
		t.Fatal(err)
	}
	key := projectscomp.ProjectNodeKey(p.NodeKey)
	node, _ := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	handle := "live-manager"
	if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: key.MachineID, Session: key.SessionID, ResumeHandle: &handle,
	}, node.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{key.SessionID, handle} {
		body := fmt.Sprintf(`{"machine_id":" box ","session_id":" %s "}`, id)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/tree/resume", strings.NewReader(body))
		r.Header.Set(RoleHeader, roleExtension)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("extension resume via %s = %d, %s", id, w.Code, w.Body)
		}
		projectTreeRequest(t, s, http.MethodPut, "/api/v1/sessions/tree/config",
			fmt.Sprintf(`{"machine_id":" box ","session_id":" %s ","title":"changed"}`, id), http.StatusConflict, nil)
		if _, err := s.SessionTreeResume(ctx, proto.SessionTreeResumeRequest{Machine: " box ", Session: " " + id + " "}); !errors.Is(err, sessiontree.ErrInvalidState) {
			t.Fatalf("paused project resumed via %s: %v", id, err)
		}
	}
	if len(f.started()) != 0 {
		t.Fatalf("forbidden resumes started %v", f.started())
	}
}

func TestProjectFilingResolvesLiveAndDurableIDsBeforeSorting(t *testing.T) {
	s := New(Options{})
	ctx := t.Context()
	store := s.projectStore()
	create := func(id string) assistantwire.ProjectRecord {
		t.Helper()
		p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: assistantwire.ProjectID(id), Name: id, Status: "active"}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := create("alpha"), create("beta")
	tree := s.sessionTreeStore()
	root, err := tree.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	handle := "live-worker"
	if _, err := tree.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "box", Session: "worker", ResumeHandle: &handle}, root.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	durable := testProjectSubject(t, "session", runtimeListID("box", "worker"))
	live := testProjectSubject(t, "session", runtimeListID("box", handle))
	for _, tc := range []struct {
		subject db.ProjectSubject
		project assistantwire.ProjectID
		source  string
	}{{durable, a.ID, "user"}, {live, b.ID, "rule"}} {
		out, err := store.AssignProject(ctx, tc.subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: tc.project, State: "assigned", Source: tc.source, UpdatedAt: time.Now().UTC(),
		}), tc.source, projectadapt.Apply)
		if err != nil || out.Assignment.ProjectID != a.ID || !out.Assignment.Locked {
			t.Fatalf("filing via %s: %+v, %v", tc.source, out, err)
		}
	}
	for _, id := range []string{"worker", handle} {
		got, err := store.GetProjectAssignment(ctx, testProjectSubject(t, "session", runtimeListID("box", id)))
		if err != nil || !got.Locked || got.ProjectID != a.ID {
			t.Fatalf("filing via %s = %+v, %v", id, got, err)
		}
	}
	listA, err := store.ListProjectAssignments(ctx, a.ID, "session", "", "", 10)
	if err != nil || len(listA) != 1 {
		t.Fatalf("expected 1 assignment in alpha: %+v, %v", listA, err)
	}
	listB, err := store.ListProjectAssignments(ctx, b.ID, "session", "", "", 10)
	if err != nil || len(listB) != 0 {
		t.Fatalf("expected 0 assignments in beta: %+v, %v", listB, err)
	}
}

func TestProjectGenericReparentUpdatesCompatibilityMembers(t *testing.T) {
	s := New(Options{})
	ctx := t.Context()
	var a, b assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"alpha","name":"Alpha"}`, 201, &a)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"beta","name":"Beta"}`, 201, &b)
	store := s.projectStore()
	subject := testProjectSubject(t, "session", runtimeListID("box", "worker"))
	if _, err := store.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		ProjectID: a.ID, State: "assigned", Source: "rule", UpdatedAt: time.Now().UTC(),
	}), "sorter", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	dest := projectscomp.ProjectNodeKey(b.NodeKey)
	n, err := s.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
		MachineID: "box", SessionID: "worker", NewParentMachineID: dest.MachineID, NewParentSessionID: dest.SessionID,
	})
	if err != nil || n.ParentEntityRef() != proto.EntityRef(b.NodeKey) {
		t.Fatalf("reparent: %+v, %v", n, err)
	}
	old, err := store.ListProjectAssignments(ctx, a.ID, "session", "", "", 10)
	if err != nil || len(old) != 0 {
		t.Fatalf("old members: %+v, %v", old, err)
	}
	current, err := store.ListProjectAssignments(ctx, b.ID, "session", "", "", 10)
	if err != nil || len(current) != 1 || current[0].NodeKey != string(n.EntityRef()) {
		t.Fatalf("new members: %+v, %v", current, err)
	}
}

func TestProjectDispatchedStartRetiresGenericOperation(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	store := s.projectStore()
	if err := store.InitializeProjectTree(ctx, "server", "main"); err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	key := projectscomp.ProjectNodeKey(p.NodeKey)
	tree := s.sessionTreeStore()
	node, _ := tree.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: "project-test-op", MachineID: wireids.MachineID(key.MachineID), SessionID: wireids.SessionID(key.SessionID), Target: "old-runtime",
	}
	claimed, err := tree.SessionTreeClaimResume(ctx, *node, 10, assistantwire.SessionTreeLaunchReservation{OperationID: op.OperationID, Target: op.Target})
	if err != nil {
		t.Fatal(err)
	}
	if err := tree.SessionTreeDispatchLaunch(ctx, op, claimed.UpdatedAt, claimed.Workspace); err != nil {
		t.Fatal(err)
	}
	started, err := s.projects().ActivateProject(ctx, p)
	if err != nil || started.ResumeHandle == "" || started.ResumeHandle == op.Target.String() || len(f.started()) != 0 || f.sent() != 1 {
		t.Fatalf("obsolete project start was reused: %+v, %v", started, err)
	}
	ops, err := tree.SessionTreeLaunches(ctx, "")
	if err != nil || len(ops) != 0 {
		t.Fatalf("obsolete launch is still pending: %v, %v", ops, err)
	}
	events := s.SessionTreeEvents("", started.EntityRef())
	if len(events) != 1 || !slices.Contains(events[0].Evidence, "session:server/old-runtime") {
		t.Fatalf("obsolete handle history was lost: %+v", events)
	}
}

func TestProjectBoundManagerLifecycle(t *testing.T) {
	s := New(Options{})
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work","master_direction_id":"existing-lead"}`, 201, &p)
	if p.Manager == nil || p.Manager.DirectionID != "existing-lead" || p.Manager.Name != "Work" ||
		p.Manager.State != assistantwire.ProjectManagerNeedsDevice || p.MasterDirectionID != p.Manager.DirectionID {
		t.Fatalf("bound manager: %+v", p)
	}
	if _, err := s.endDirection(t.Context(), "existing-lead"); err == nil {
		t.Fatal("an independent unpin removed the bound manager")
	}
	if err := s.deleteConversation(t.Context(), "assistant", "existing-lead"); err == nil {
		t.Fatal("an independent delete removed the bound manager")
	}
	projectTreeRequest(t, s, http.MethodPut, "/api/v1/projects/work",
		`{"name":"Work","status":"active","revision":1,"master_direction_id":"other-lead"}`, 409, nil)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"other","name":"Other","master_direction_id":"existing-lead"}`, 409, nil)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 409, nil)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/archive", `{"revision":1}`, 200, &p)
	if p.Status != "archived" || p.Manager.DirectionID != "existing-lead" {
		t.Fatalf("archive lost the bound manager: %+v", p)
	}
}

func TestProjectSupervisorReportPersistsTaskBeforeProjectDelivery(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Main: "main-chat", MainMachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &p)
	todo, err := s.createTodo(ctx, "Verify delivery", "", "main-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, "main-chat", []string{"Verify"}, 0)
	if err := s.linkTodoAgent(ctx, todo.ID, "server", "worker", "Worker", "", "claude"); err != nil {
		t.Fatal(err)
	}
	if err := s.registerSessionTreeRows(ctx, []proto.Session{{MachineID: "server", SessionID: "worker"}}); err != nil { // a seen session; a filing alone leaves a dormant placeholder (3d94814233)
		t.Fatal(err)
	}
	subject := testProjectSubject(t, "session", runtimeListID("server", "worker"))
	if _, err := s.projectStore().AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
		ProjectID: p.ID, State: "assigned", Source: "user", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply); err != nil {
		t.Fatal(err)
	}
	report := json.RawMessage(`{"kind":"progress","phase":"reviewing","text":"Review is ready"}`)
	if out, err := s.reportToSupervisor(ctx, "server", "worker", report, time.Now().UTC()); err != nil {
		t.Fatalf("report: %s, %v", out, err)
	}
	updated, _ := s.todoNow(todo.ID)
	if updated.Phase != assistantwire.TaskPhaseReviewing {
		t.Fatalf("task phase was not persisted: %+v", updated)
	}
	key := projectscomp.ProjectNodeKey(p.NodeKey)
	manager, _ := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if manager == nil || manager.ResumeHandle == "" || len(f.sentOnce) != 1 || f.sentOnce[0]["session_id"] != manager.ResumeHandle {
		t.Fatalf("report went elsewhere: %+v, sends %v", manager, f.sentOnce)
	}
}

func TestProjectTreeShowEventAcceptsManagerLiveHandle(t *testing.T) {
	ctx := t.Context()
	st := &eventStore{memStore: &memStore{}}
	f := newFakeHub()
	f.setLocale("en")
	s := New(Options{Hub: f, Store: func() Store { return st }})
	store := s.projectStore()
	if err := store.InitializeProjectTree(ctx, "box", "main"); err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{ID: "work", Name: "Work", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	key := projectscomp.ProjectNodeKey(p.NodeKey)
	node, _ := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	handle := "manager-runtime"
	if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{Machine: "box", Session: key.SessionID, ResumeHandle: &handle}, node.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("A detailed update. ", 80)
	text := s.spillAgentText(ctx, "box", key.SessionID, agentevent.SourceChildReport, "", body, "", 300)
	m := pointerID.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no event pointer in %q", text)
	}
	args, _ := json.Marshal(map[string]string{"id": m[1]})
	if got, err := s.toolShowEvent(ctx, "box", handle, args); err != nil || got != body {
		t.Fatalf("manager could not read its report: %v", err)
	}
	if _, err := s.toolShowEvent(ctx, "box", "another-runtime", args); err == nil {
		t.Fatal("another runtime read a project manager's event")
	}
}

func TestProjectTreeRegistersExistingChildAsMain(t *testing.T) {
	s := New(Options{})
	tree := s.sessionTreeStore()
	ctx := t.Context()
	if _, err := tree.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "old-root"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tree.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		MachineID: "box", SessionID: "main", ParentMachineID: "box", ParentSessionID: "old-root",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.projectStore().InitializeProjectTree(ctx, "box", "main"); err != nil {
		t.Fatal(err)
	}
	n, err := tree.SessionTreeGet(ctx, "box", "main")
	if err != nil || n == nil || n.Depth != 0 || n.ParentSessionID != "" {
		t.Fatalf("existing Main stayed a child: %+v, %v", n, err)
	}
}

func TestProjectBoundManagerUsesLiveLegacyConversation(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{
		MachineID: "server", SessionID: "existing-lead", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle,
	})
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Main: "main-chat", MainMachineID: "server", Leaders: []string{"existing-lead"}}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects",
		`{"id":"work","name":"Work","master_direction_id":"existing-lead"}`, 201, &p)
	if p.Manager == nil || p.Manager.State != assistantwire.ProjectManagerRunning || p.Manager.SessionID != "existing-lead" {
		t.Fatalf("the existing live lead should be visible: %+v", p)
	}
	var manager assistantwire.ProjectManager
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, &manager)
	if manager.SessionID != "existing-lead" || len(f.started()) != 0 {
		t.Fatalf("opening the bound lead created a second process: %+v, %v", manager, f.started())
	}
	f.answerNode(DeviceSessionSendOnce, func(mid string, raw json.RawMessage) (any, error) {
		var sent struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(raw, &sent); err != nil {
			return nil, err
		}
		if mid != "server" || sent.SessionID != "existing-lead" {
			t.Fatalf("message was sent to %s/%s", mid, sent.SessionID)
		}
		return map[string]any{}, nil
	})
	var sent struct {
		ManagerSessionID string `json:"manager_session_id"`
	}
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/messages",
		`{"text":"Check the project status","client_msg_id":"test-message"}`, 200, &sent)
	if sent.ManagerSessionID != "existing-lead" {
		t.Fatalf("message receipt named %q", sent.ManagerSessionID)
	}

}

func TestProjectsHTTPWritesRoutingFields(t *testing.T) {
	s := New(Options{})
	var project assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects",
		`{"id":"work","name":"Work","default_pool":"standard","escalation_targets":["main-chat"]}`, 201, &project)
	if project.DefaultPool != "standard" || len(project.EscalationTargets) != 1 || project.EscalationTargets[0] != "main-chat" {
		t.Fatalf("create did not save routing fields: %+v", project)
	}
	projectTreeRequest(t, s, http.MethodPut, "/api/v1/projects/work",
		`{"name":"Work","status":"active","revision":1,"default_pool":"specialized","escalation_targets":["review-chat"]}`, 200, nil)
	project = assistantwire.ProjectRecord{}
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &project)
	if project.DefaultPool != "specialized" || len(project.EscalationTargets) != 1 || project.EscalationTargets[0] != "review-chat" {
		t.Fatalf("edit did not persist routing fields: %+v", project)
	}
	project = assistantwire.ProjectRecord{}
	projectTreeRequest(t, s, http.MethodPut, "/api/v1/projects/work",
		`{"name":"Work","status":"active","revision":2,"default_pool":"specialized"}`, 200, &project)
	if len(project.EscalationTargets) != 1 || project.EscalationTargets[0] != "review-chat" {
		t.Fatalf("an older client lost the saved escalation targets: %+v", project)
	}
	project = assistantwire.ProjectRecord{}
	projectTreeRequest(t, s, http.MethodPut, "/api/v1/projects/work",
		`{"name":"Work","status":"active","revision":3,"escalation_targets":[]}`, 200, &project)
	if project.DefaultPool != "" || len(project.EscalationTargets) != 0 {
		t.Fatalf("routing fields could not be cleared: %+v", project)
	}
}

func TestProjectTreeMainIsHiddenFromSessionViews(t *testing.T) {
	s := New(Options{})
	ctx := t.Context()
	store := s.projectStore()
	if err := store.InitializeProjectTree(ctx, "box", "main-chat"); err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Name: "Work", Status: "active",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "unfiled", Title: "Unfiled",
	}); err != nil {
		t.Fatal(err)
	}
	forest, err := s.SessionTreeProject(ctx, proto.SessionTreeQuery{Scope: sessiontree.ScopeAll, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(forest.Trees) != 2 || forest.Counts.Total != 2 {
		t.Fatalf("unexpected root count: %+v", forest)
	}
	seen := make(map[proto.EntityRef]bool)
	for _, tree := range forest.Trees {
		seen[tree.Node.EntityRef()] = true
		if tree.Node.EntityRef() == proto.EntityRef(project.NodeKey) &&
			(tree.Node.Depth != 1 || tree.Node.ParentSessionID != "main-chat") {
			t.Fatalf("project's stored parent and depth changed: %+v", tree.Node)
		}
	}
	if !seen[proto.EntityRef(project.NodeKey)] || !seen[proto.SessionEntityRef("box", "unfiled")] {
		t.Fatalf("Main's child and the ordinary root must both be visible: %+v", forest)
	}
	key := projectscomp.ProjectNodeKey(project.NodeKey)
	view, err := s.SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || len(view.Ancestors) != 1 || sessiontree.KeyOf(view.Ancestors[0]) != key {
		t.Fatalf("project breadcrumb: %+v, %v", view.Ancestors, err)
	}
	if _, err := s.SessionTreeGet(ctx, "box", "main-chat"); !errors.Is(err, sessiontree.ErrNodeNotFound) {
		t.Fatalf("Main was accessible as a session tree row: %v", err)
	}
}

func TestProjectArchiveHandsBackOpenSupervision(t *testing.T) {
	for _, name := range []string{"parent", "general", "main"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeHub().withMachine()
			f.setSessions("server", proto.Session{SessionID: "lead1", Assistant: true, Status: proto.StatusIdle})
			st := &memStore{}
			s := New(Options{Hub: f, Store: func() Store { return st }})
			setSettings(t, s, func(v *Settings) { v.Main, v.MachineID, v.Leaders = "conv1", "server", []string{"lead1"} })
			task, err := s.createTodo(ctx, "Review work", "", "lead1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.superviseTodo(ctx, task.ID, "lead1", nil, 30); err != nil {
				t.Fatal(err)
			}
			if err := s.linkTodoAgent(ctx, task.ID, "mac", "worker", "Worker", "/work", "claude"); err != nil {
				t.Fatal(err)
			}
			parent := ""
			target := "conv1"
			switch name {
			case "parent":
				var p assistantwire.ProjectRecord
				projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"parent","name":"Parent"}`, 201, &p)
				parent, target = string(p.ID), p.MasterDirectionID.String()
			case "general":
				target = "general"
				setSettings(t, s, func(v *Settings) { v.Leaders = append(v.Leaders, "general") })
				if _, err := s.SetSessionRoutingConfig(ctx, projectscomp.SessionRoutingConfig{Enabled: true, GeneralMasterID: target}); err != nil {
					t.Fatal(err)
				}
			}
			projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects",
				fmt.Sprintf(`{"id":"archived","name":"Archived","parent_id":%q,"master_direction_id":"lead1"}`, parent), 201, nil)
			before, _ := s.nonOwnerCardTarget(ctx, "mac", "worker")
			if before != "lead1" {
				t.Fatalf("fixture supervisor: %s", before)
			}
			projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/archived/archive", "", 200, nil)
			got := todoNow(s, task.ID)
			if got.Supervision == nil || got.Supervision.Supervisor != target || got.Supervision.SupervisorSource != "explicit_transfer" {
				t.Fatalf("supervision was not handed back to %s: %+v", target, got.Supervision)
			}
			if slices.Contains(s.settings(ctx).Leaders, "lead1") {
				t.Fatal("archived lead still owns a live direction")
			}
			if to, _ := s.nonOwnerCardTarget(ctx, "mac", "worker"); to != target {
				t.Fatalf("new card target=%q, want %q", to, target)
			}
			// A previous archive can have committed before its supervision transfer completed.
			if err := s.superviseTodo(ctx, task.ID, "lead1", nil, 30); err != nil {
				t.Fatal(err)
			}
			if to, _ := s.nonOwnerCardTarget(ctx, "mac", "worker"); to != target {
				t.Fatalf("stale supervision routed a card to %q, want %q", to, target)
			}
			s.projects().ReconcileRetiredProjectManagers(ctx)
			if got := todoNow(s, task.ID); got.Supervision.Supervisor != target {
				t.Fatalf("startup handback missed %q", got.Supervision.Supervisor)
			}
		})
	}
}

func TestProjectBoundManagerOpenChecksReachabilityAfterStart(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "lead", Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle})
	st := &memStore{}
	if err := st.PutSetting(t.Context(), settingsKey, Settings{Main: "main", MainMachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }})
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work","master_direction_id":"lead"}`, 201, nil)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, nil)
	f.mu.Lock()
	f.down = map[string]bool{"server": true}
	f.mu.Unlock()
	var failure struct {
		State assistantwire.ProjectManagerState `json:"state"`
	}
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 503, &failure)
	if failure.State != assistantwire.ProjectManagerOffline || len(f.started()) != 0 {
		t.Fatalf("disconnected open: %+v, starts=%v", failure, f.started())
	}
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.Manager == nil || p.Manager.State != assistantwire.ProjectManagerOffline {
		t.Fatalf("disconnected manager: %+v", p.Manager)
	}
}

func TestProjectLeaderStartUsesMainChatSettingsAndFolder(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("workstation")
	f.devices = []Device{
		{ID: "server", Home: "/users/owner", Online: true, Reachable: true},
		{ID: "workstation", Home: "/users/worker", Online: true, Reachable: true},
	}
	st := &memStore{}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	setModel(t, s, purposeMain, ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-5-5", Effort: "medium"})
	// The background supervisor's own model is not the leaders': a leader with none of its own runs as Main chat does.
	setModel(t, s, purposeSupervise, ModelBinding{Provider: "launcher.codex", Model: "gpt-x", Effort: "low"})

	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &p)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/project-rules",
		`{"project_id":"work","subject_kinds":["session"],"conditions":{"folders":[{"machine_id":"server","pattern":"~/source"}]}}`, 201, nil)
	var manager assistantwire.ProjectManager
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, &manager)
	if start := f.lastSend(t); start["cwd"] != "/users/owner/source" || start["launcher"] != "claude" ||
		start["model"] != "claude-sonnet-5-5" || start["effort"] != "medium" || start["follows_setting"] != true {
		t.Fatalf("inherited leader execution: %v", start)
	}
	if manager.DirectionID != p.MasterDirectionID || manager.SessionID == "" || !s.isLeader(t.Context(), manager.SessionID.String()) {
		t.Fatalf("live conversation is not the bound leader: %+v", manager)
	}
	if !slices.ContainsFunc(s.snapshot(t.Context()).Sessions, func(v SessionView) bool {
		return v.SessionID == manager.SessionID.String() && v.Direction != nil && v.Title == "Work"
	}) {
		t.Fatal("manager conversation missing from the session projection")
	}

	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"custom","name":"Custom"}`, 201, &p)
	projectTreeRequest(t, s, http.MethodPut, "/api/v1/projects/custom",
		`{"id":"custom","name":"Custom","status":"active","revision":1,"manager_settings":{"machine_id":"workstation","cwd":"~/custom","launcher":"codex","model":"gpt-x"}}`, 200, &p)
	if p.ManagerSettings == nil || p.ManagerSettings.Cwd != "~/custom" || p.ManagerSettings.Launcher != "" || p.ManagerSettings.Model != "" {
		t.Fatalf("manager settings were not persisted, or a save wrote launch fields: %+v", p.ManagerSettings)
	}
	// Settings saved before pools: still honored.
	stored, err := s.projectStore().GetProject(t.Context(), "custom")
	if err != nil {
		t.Fatal(err)
	}
	stored.ManagerSettings.Launcher, stored.ManagerSettings.Model, stored.ManagerSettings.Effort = "claude", "claude-opus-5-5", "high"
	if _, err := s.projectStore().UpdateProject(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/custom/manager/open", "", 200, &manager)
	if start := f.lastSend(t); start["cwd"] != "/users/worker/custom" || start["launcher"] != "claude" ||
		start["model"] != "claude-opus-5-5" || start["effort"] != "high" || manager.MachineID != "workstation" {
		t.Fatalf("custom leader execution: %v, %+v", start, manager)
	}
}

func TestProjectLeaderRepairPreservesLegacyAndArchives(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	st := &memStore{}
	legacy := &direction{MachineID: "server", Name: "Existing lead"}
	if err := st.PutSettings(ctx, map[string]any{
		settingsKey:   Settings{Main: "main", MainMachineID: "server", Leaders: []string{"legacy"}},
		directionsKey: map[string]*direction{"legacy": legacy},
	}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }})
	store := s.projectStore()
	create := func(id, status, lead string) assistantwire.ProjectRecord {
		t.Helper()
		p, err := store.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
			ID: assistantwire.ProjectID(id), Name: id, Status: status, MasterDirectionID: wireids.ConversationID(lead),
		}})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	active := create("active", "active", "")
	existing := create("existing", "active", "legacy")
	archived := create("archived", "archived", "")
	if _, err := s.updateSettings(ctx, func(cfg *Settings) error {
		cfg.Leaders = append(slices.Clone(cfg.Leaders), active.MasterDirectionID.String())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.reconcileProjectManagers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := store.GetProject(ctx, active.ID)
	old, _ := store.GetProject(ctx, existing.ID)
	retired, _ := store.GetProject(ctx, archived.ID)
	if after.Revision != active.Revision+1 || after.MasterDirectionID == active.MasterDirectionID ||
		!slices.Equal(s.settings(ctx).Leaders, []string{"legacy", after.MasterDirectionID.String()}) {
		t.Fatalf("repair did not result in one replacement: %+v", after)
	}
	if d := s.directionOf("legacy"); old.MasterDirectionID != existing.MasterDirectionID ||
		old.Revision != existing.Revision || d == nil || d.Name != legacy.Name {
		t.Fatalf("legacy binding was changed: %+v, %+v", old, d)
	}
	if retired.MasterDirectionID != archived.MasterDirectionID || retired.Revision != archived.Revision || f.sent() != 0 || len(f.started()) != 0 {
		t.Fatalf("repair launched a runtime or changed the archive: %+v", retired)
	}
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/archived/manager/open", "", 409, nil)
}
