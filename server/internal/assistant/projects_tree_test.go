package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func projectTreeRequest(t *testing.T, s *Service, method, path, body string, status int, into any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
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
	projectKey := projectNodeKey(nested.NodeKey)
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

func TestProjectTreeManagerStartsOnDemandAndHibernates(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Main: "main-chat", MainMachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &p)
	if len(f.started()) != 0 || p.NodeKey == "" || p.ManagerSessionID != "" {
		t.Fatalf("creation launched a manager or lost the node key: %+v, %v", p, f.started())
	}
	for i := range sessiontree.DefaultMaxTreeActive {
		subject := testProjectSubject(t, "session", runtimeListID("server", fmt.Sprintf("offline-%d", i)))
		if _, err := s.projectStore().AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: p.ID, State: "assigned", Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	key := projectNodeKey(p.NodeKey)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/messages", `{"text":"Check the work","client_msg_id":"message-001"}`, 200, nil)
	n, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.Hibernated || n.ResumeHandle == "" || len(f.started()) != 1 {
		t.Fatalf("manager did not start on message: %+v, %v, %v", n, err, f.started())
	}
	if sends := f.sentOnce; len(sends) == 0 || sends[len(sends)-1]["session_id"] != n.ResumeHandle {
		t.Fatalf("message was not sent to the runtime: %v", sends)
	}
	idle := proto.Session{MachineID: key.MachineID, SessionID: n.ResumeHandle, Status: proto.StatusIdle, State: proto.StateIdle,
		LastText: "Ready", UpdatedAt: time.Now().Add(-3 * time.Hour)}
	f.setSessions(key.MachineID, idle)
	s.fleet.shownMu.Lock()
	s.fleet.shown = map[string][]proto.Session{key.MachineID: {idle}}
	s.fleet.shownMu.Unlock()
	f.answerNode(nodeproto.StopIfIdle, func(string, json.RawMessage) (any, error) {
		return map[string]bool{"stopped": true}, nil
	})
	if decisions := s.RunSessionTreeHibernatePass(ctx, time.Now()); len(decisions) != 1 {
		t.Fatalf("idle manager was not hibernated: %+v", decisions)
	}
	n, err = s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || !n.Hibernated || n.Hibernating || n.ResumeHandle == "" {
		t.Fatalf("hibernation lost the stable node: %+v, %v", n, err)
	}
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.NodeKey != string(n.EntityRef()) || p.ManagerSessionID == "" || len(f.started()) != 2 {
		t.Fatalf("opening did not resume the existing node: %+v, %v", p, f.started())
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
	key := projectNodeKey(p.NodeKey)
	if err := s.projectSendRefusal(caller, key.MachineID, key.SessionID); err == nil {
		t.Fatal("a worker could bypass reporting to its manager")
	}
	if _, err := s.toolTreeReport(ctx, "server", "worker", json.RawMessage(`{"kind":"progress","text":"Ready for review."}`), time.Now()); err != nil {
		t.Fatal(err)
	}
	n, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || n == nil || n.Hibernated || n.ResumeHandle == "" || len(f.started()) != 1 {
		t.Fatalf("report failed to wake project manager: %+v, %v", n, err)
	}
	events := s.SessionTreeEvents(proto.EntityRef(p.NodeKey), proto.SessionEntityRef("server", "worker"))
	if len(events) != 1 || events[0].Kind != proto.SessionTreeEventReport || len(f.sentOnce) != 1 || f.sentOnce[0]["session_id"] != n.ResumeHandle {
		t.Fatalf("report did not use its parent and runtime: events %+v, sends %v", events, f.sentOnce)
	}
}
