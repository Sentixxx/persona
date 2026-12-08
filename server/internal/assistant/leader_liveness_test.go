package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func setLeaderTiming(t *testing.T, grace, confirm time.Duration) {
	t.Helper()
	oldGrace, oldConfirm := leaderStartGrace, leaderStartConfirm
	leaderStartGrace, leaderStartConfirm = grace, confirm
	t.Cleanup(func() { leaderStartGrace, leaderStartConfirm = oldGrace, oldConfirm })
}

// claudeMissingOn makes machine's node say, in its self-check, that Claude Code is not installed there.
func claudeMissingOn(f *fakeHub) {
	f.answerNode(deviceNodeDoctor, func(string, json.RawMessage) (any, error) {
		return map[string]any{"checks": []map[string]any{{"name": "claude-version", "status": "fail", "detail": "claude not found"}}}, nil
	})
}

// A leader with no pool of its own runs as the main chat does. When the main chat's pool picks a Messages API
// provider whose agent CLI (Claude Code) the computer lacks, the leader conversation runs on the main chat's model
// record instead, and stays pinned to it; when that cannot run there either, the start is refused, never sent.
func TestLeaderInheritedAPILauncherUnusableOnMachineFallsBackToMainRecord(t *testing.T) {
	s, _ := poolRoutingFleet(t)
	ctx := context.Background()
	// m1's node said, in its self-check, that it has no Claude Code.
	s.ready.mu.Lock()
	s.ready.claude = map[string]claudeSeen{"m1": {known: true, at: time.Now()}}
	s.ready.mu.Unlock()
	savePoolForTest(t, s, "chat", `{"launcher":"gw-claude","spec":{"model":"m1"}}`)
	setModel(t, s, purposeMain, ModelBinding{Provider: "launcher.codex"})
	rev := purposeOf(t, s, purposeMain).Revision
	if r := modelRequest(s, "PATCH", purposeMain, fmt.Sprintf(`{"revision":%d,"pool":"chat"}`, rev)); r.Code != 200 {
		t.Fatalf("set pool = %d %s", r.Code, r.Body)
	}
	// The background supervisor's settings no longer reach leaders.
	setModel(t, s, purposeSupervise, ModelBinding{Provider: "launcher.claude"})

	p, pin, err := s.leaderStartParams(ctx, assistantwire.LeaderSettings{}, "m1", "", nil)
	if err != nil || p.Purpose != purposeMain || p.Launcher != "gw-claude" || pin == nil || pin.Pool != "chat" {
		t.Fatalf("inherited pool: %+v pin %+v err %v", p, pin, err)
	}
	if why := s.leaderLauncherProblem(ctx, "m1", "gw-claude"); why == "" {
		t.Fatal("an API launcher whose Claude Code is missing on the computer was taken as runnable")
	}
	p, pin, err = s.leaderRunnable(ctx, "m1", p, pin, false)
	if err != nil || p.Launcher != "codex" || p.RequireLauncher || pin == nil || pin.Launcher != "codex" || pin.Pool != "chat" {
		t.Fatalf("leader did not fall back to the main chat's record: %+v pin %+v err %v", p, pin, err)
	}
	// Its messages keep the fallback (the pin), not the pool's option.
	again, _, err := s.leaderStartParams(ctx, assistantwire.LeaderSettings{}, "m1", "", pin)
	if err != nil || again.Launcher != "codex" {
		t.Fatalf("a message went back to the pool's option: %+v %v", again, err)
	}

	// The leader's own pool is refused as it is.
	own, ownPin, err := s.leaderStartParams(ctx, assistantwire.LeaderSettings{PoolID: "chat"}, "m1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.leaderRunnable(ctx, "m1", own, ownPin, true); !errors.Is(err, errLeaderUnavailable) {
		t.Fatalf("the leader's own unusable pool option = %v, want unavailable", err)
	}

	// Nothing that runs there: refused.
	setModel(t, s, purposeMain, ModelBinding{Provider: "launcher.claude"})
	p, pin, err = s.leaderStartParams(ctx, assistantwire.LeaderSettings{}, "m1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.leaderRunnable(ctx, "m1", p, pin, false); !errors.Is(err, errLeaderUnavailable) {
		t.Fatalf("a leader with nothing runnable = %v, want unavailable", err)
	}
}

func deadManagerFixture(t *testing.T) (*Service, *fakeHub, string) {
	t.Helper()
	f := newFakeHub().withMachine()
	st := &memStore{}
	if err := st.PutSetting(t.Context(), settingsKey, Settings{Main: "main", MainMachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, nil)
	var opened assistantwire.ProjectManager
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, &opened)
	if opened.State != assistantwire.ProjectManagerRunning || opened.SessionID == "" {
		t.Fatalf("first open: %+v", opened)
	}
	// The computer's list is known and does not have the conversation: it exited right after it started.
	s.fleetKeepPrevious("server", []proto.Session{{MachineID: "server", SessionID: "main", Assistant: true}})
	return s, f, opened.SessionID.String()
}

// A project manager whose handle names no conversation on its computer is not reported running.
func TestProjectManagerProjectionDeadHandleIsNotRunning(t *testing.T) {
	setLeaderTiming(t, time.Hour, 0)
	s, _, dead := deadManagerFixture(t)
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.Manager.State != assistantwire.ProjectManagerRunning {
		t.Fatalf("a conversation still starting was not reported running: %+v", p.Manager)
	}
	leaderStartGrace = 0
	p = assistantwire.ProjectRecord{} // omitted fields must not carry over from the read before
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.Manager.State == assistantwire.ProjectManagerRunning || p.Manager.SessionID != "" || p.ManagerSessionID != "" {
		t.Fatalf("dead handle %s reported as %+v (manager_session_id %q)", dead, p.Manager, p.ManagerSessionID)
	}
	var list struct {
		Projects []assistantwire.ProjectRecord `json:"projects"`
	}
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects", "", 200, &list)
	for _, item := range list.Projects {
		if item.ID == "work" && item.Manager.State == assistantwire.ProjectManagerRunning {
			t.Fatalf("project list reported the dead manager running: %+v", item.Manager)
		}
	}
	// A live conversation behind the handle is running again.
	s.fleetKeepPrevious("server", []proto.Session{{MachineID: "server", SessionID: dead, Assistant: true}})
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.Manager.State != assistantwire.ProjectManagerRunning || p.Manager.SessionID.String() != dead {
		t.Fatalf("a listed manager conversation: %+v", p.Manager)
	}
}

// Opening a manager whose conversation is gone starts a new one on the current settings and answers with it; the old
// handle goes to the project's history.
func TestProjectManagerOpenRestartsDeadHandle(t *testing.T) {
	setLeaderTiming(t, 0, time.Second)
	s, f, dead := deadManagerFixture(t)
	f.onAssistantSend = func(f *fakeHub, a map[string]any) { // a healthy start: its node lists it
		if id, _ := a["new_session_id"].(string); id != "" {
			f.sessions["server"] = append(f.sessions["server"], proto.Session{MachineID: "server", SessionID: id, Assistant: true, Status: proto.StatusIdle})
		}
	}
	before := f.sent()
	var opened assistantwire.ProjectManager
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, &opened)
	start := f.lastSend(t)
	if f.sent() != before+1 || opened.State != assistantwire.ProjectManagerRunning || opened.SessionID == "" ||
		opened.SessionID.String() == dead || start["session_id"] != nil || start["new_session_id"] != opened.SessionID.String() {
		t.Fatalf("open of a dead manager: %+v, start %v", opened, start)
	}
	if !s.sessionTreeEventsHave(t, proto.SessionTreeEventManagerRebound, dead) {
		t.Fatal("the dead handle was not recorded in the project's history")
	}
	// The live replacement is opened as it is.
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", 200, &opened)
	if f.sent() != before+1 {
		t.Fatalf("a live manager was started again: %d sends", f.sent()-before)
	}
}

// A start whose conversation does not show up on its computer is reported as failed, not running.
func TestProjectManagerOpenSurfacesStartFailure(t *testing.T) {
	setLeaderTiming(t, 0, 300*time.Millisecond)
	s, _, _ := deadManagerFixture(t)
	var failure struct {
		State assistantwire.ProjectManagerState `json:"state"`
	}
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", http.StatusServiceUnavailable, &failure)
	if failure.State != assistantwire.ProjectManagerNotStarted {
		t.Fatalf("failed start answered %+v", failure)
	}
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	if p.Manager.State == assistantwire.ProjectManagerRunning {
		t.Fatalf("a failed start is reported running: %+v", p.Manager)
	}
}

// Nothing that can host the leader on its computer: the open says so as the manager's state.
func TestProjectManagerOpenUnavailableLauncher(t *testing.T) {
	setLeaderTiming(t, 0, 0)
	f := newFakeHub().withMachine()
	st := &memStore{}
	if err := st.PutSetting(t.Context(), settingsKey, Settings{Main: "main", MainMachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)})
	claudeMissingOn(f)
	setModel(t, s, purposeMain, ModelBinding{Provider: "launcher.claude"})
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, nil)
	var failure struct {
		State assistantwire.ProjectManagerState `json:"state"`
	}
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects/work/manager/open", "", http.StatusConflict, &failure)
	if failure.State != assistantwire.ProjectManagerNeedsDevice || f.sent() != 0 {
		t.Fatalf("unrunnable leader: %+v, %d sends", failure, f.sent())
	}
}

func (s *Service) sessionTreeEventsHave(t *testing.T, kind proto.SessionTreeEventKind, evidence string) bool {
	t.Helper()
	for _, ev := range s.SessionTreeEvents("", "") {
		if ev.Kind == kind && len(ev.Evidence) > 0 && ev.Evidence[0] == string(proto.SessionEntityRef("server", evidence)) {
			return true
		}
	}
	return false
}

// A replacement manager whose start is refused (for example the tree's concurrency budget is full) leaves the project
// node bound to its previous handle and running, so the manager is still recognized by its node and the next open
// judges that handle again; a cleared, hibernated node with no handle would turn the manager into a worker.
func TestProjectManagerRestartRefusalKeepsPreviousHandle(t *testing.T) {
	setLeaderTiming(t, 0, time.Second)
	s, f, dead := deadManagerFixture(t)
	var p assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodGet, "/api/v1/projects/work", "", 200, &p)
	node := s.projectNodeForTest(t, p.NodeKey)
	if node.ResumeHandle != dead || node.Hibernated {
		t.Fatalf("fixture project node: %+v", node)
	}
	f.mu.Lock()
	f.failAssistant = &rpc.Error{Code: "budget_exceeded", Message: "session tree concurrency budget exceeded"}
	f.mu.Unlock()
	if _, err := s.resumeProjectManager(t.Context(), node); err == nil {
		t.Fatal("a refused replacement start reported success")
	}
	after := s.projectNodeForTest(t, p.NodeKey)
	if after.ResumeHandle != dead || after.Hibernated || after.Hibernating {
		t.Fatalf("a refused replacement start left the project node %+v, want handle %s and running", after, dead)
	}
}

func (s *Service) projectNodeForTest(t *testing.T, nodeKey string) proto.SessionTreeNode {
	t.Helper()
	key := projects.ProjectNodeKey(nodeKey)
	node, err := s.sessionTreeStore().SessionTreeGet(t.Context(), key.MachineID, key.SessionID)
	if err != nil || node == nil {
		t.Fatalf("project node %s: %v", nodeKey, err)
	}
	return *node
}
