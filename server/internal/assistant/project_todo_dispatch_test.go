package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func setupProjectManagerDispatchTest(t *testing.T) (*Service, *fakeHub, assistantwire.ProjectRecord, string) {
	t.Helper()
	ctx := t.Context()
	s, f := newSessionTreeTestService(t)
	f.hello.Assistant.MachineID = "box"
	if err := s.initializeProjectTree(ctx); err != nil {
		t.Fatalf("initializeProjectTree: %v", err)
	}
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "box"
		v.Main = "main-chat"
		v.Leaders = []string{"mgr-alpha"}
	})
	proj, err := s.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:                "alpha",
			Name:              "Alpha Project",
			Status:            "active",
			MasterDirectionID: wireids.ConversationID("mgr-alpha"),
			DefaultPool:       "coding-fast",
			ManagerSettings: &assistantwire.LeaderSettings{
				MachineID: wireids.MachineID("box"),
				Cwd:       "/repo/alpha",
			},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	key := projectNodeKey(proj.NodeKey)
	node, err := s.sessionTreeStore().SessionTreeGet(ctx, key.MachineID, key.SessionID)
	if err != nil || node == nil {
		t.Fatalf("project node missing: %+v (%v)", node, err)
	}
	handle := "mgr-alpha"
	no := false
	if _, err := s.sessionTreeStore().SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine:      key.MachineID,
		Session:      key.SessionID,
		Hibernated:   &no,
		ResumeHandle: &handle,
	}, node.UpdatedAt); err != nil {
		t.Fatalf("patch project node handle: %v", err)
	}
	f.sessions["box"] = append(f.sessions["box"], proto.Session{
		MachineID: "box",
		SessionID: handle,
		Title:     "Alpha Project",
		Assistant: true,
		Status:    proto.StatusIdle,
		Cwd:       "/repo/alpha",
	})
	s.fleet.shownMu.Lock()
	if s.fleet.shown == nil {
		s.fleet.shown = make(map[string][]proto.Session)
	}
	s.fleet.shown["box"] = append([]proto.Session(nil), f.sessions["box"]...)
	s.fleet.shownMu.Unlock()
	return s, f, proj, handle
}

func TestProjectManagerToolsetIncludesSessionTreeAndTodoLinkTools(t *testing.T) {
	ctx := t.Context()
	s, _, _, mgr := setupProjectManagerDispatchTest(t)

	tools, err := s.sessionMCPToolsChecked(ctx, "box", mgr, true, false)
	if err != nil {
		t.Fatalf("sessionMCPToolsChecked: %v", err)
	}
	loaded := s.withToolLoading(ctx, mgr, tools, true)
	byName := make(map[string]proto.Tool, len(loaded))
	for _, tool := range loaded {
		byName[tool.Name] = tool
	}
	for _, want := range []string{"tree_spawn", "tree_report", "tree_allow_siblings", "todo_link_session", "todo_unlink_session"} {
		tool, ok := byName[want]
		if !ok {
			t.Fatalf("leader assistant toolset missing %q", want)
		}
		if tool.DeferLoading {
			t.Fatalf("expected leader core tool %q to be eagerly loaded", want)
		}
	}
}

func TestProjectManagerTreeSpawnDispatchesTodoWithProjectDefaults(t *testing.T) {
	ctx := t.Context()
	s, _, proj, mgr := setupProjectManagerDispatchTest(t)

	// 1. Project manager creates a to-do without specifying project -> auto-assigned to Alpha.
	createRes := s.mcpCallWithOrigin(ctx, "box", mgr, "todo_create", json.RawMessage(`{"title":"Implement dispatch bridge"}`), true, "")
	if createRes.IsError {
		t.Fatalf("todo_create failed: %s", resultText(createRes))
	}
	if !strings.Contains(resultText(createRes), "tree_spawn with todo_id") {
		t.Fatalf("expected project manager todo_create hint to recommend tree_spawn, got: %s", resultText(createRes))
	}

	// Find created todo ID via todo_list(project="current").
	listRes := s.mcpCallWithOrigin(ctx, "box", mgr, "todo_list", json.RawMessage(`{"project":"current"}`), true, "")
	if listRes.IsError {
		t.Fatalf("todo_list(project=current) failed: %s", resultText(listRes))
	}
	listText := resultText(listRes)
	if !strings.Contains(listText, "Implement dispatch bridge") || !strings.Contains(listText, "Alpha Project (alpha)") {
		t.Fatalf("expected todo_list(project=current) to include Alpha to-do, got:\n%s", listText)
	}

	var todoID string
	s.todos.mu.RLock()
	for id, td := range s.todos.todos {
		if td.Title == "Implement dispatch bridge" {
			todoID = id
		}
	}
	s.todos.mu.RUnlock()
	if todoID == "" {
		t.Fatal("created todo not found in service store")
	}

	// 2. Project manager calling task_plan without owner_step is cleanly directed to tree_spawn.
	planRefused := s.mcpCallWithOrigin(ctx, "box", mgr, "task_plan", json.RawMessage(`{"tasks":[{"title":"Run work","prompt":"Do it","machine":"box","cwd":"/repo/alpha"}]}`), true, "")
	if !planRefused.IsError || !strings.Contains(resultText(planRefused), "tree_spawn") {
		t.Fatalf("expected non-owner_step task_plan to direct manager to tree_spawn, got isErr=%v text=%s", planRefused.IsError, resultText(planRefused))
	}

	// 3. Project manager calls tree_spawn(todo_id=...) as an assistant conversation (assistant=true)
	// omitting pool, base_cwd, and machine_id -> inherits project defaults and binds todo + project + session_tree.
	spawnArgs, _ := json.Marshal(map[string]any{
		"title":   "Dispatch worker",
		"prompt":  "Implement the bridge",
		"todo_id": todoID,
	})
	spawnRes := s.mcpCallWithOrigin(ctx, "box", mgr, "tree_spawn", spawnArgs, true, "")
	if spawnRes.IsError {
		t.Fatalf("project manager tree_spawn failed: %s", resultText(spawnRes))
	}
	var spawned struct {
		NodeRef       string `json:"node_ref"`
		MachineID     string `json:"machine_id"`
		SessionID     string `json:"session_id"`
		DefaultPool   string `json:"default_pool"`
		WorkspacePath string `json:"workspace_path"`
		TodoID        string `json:"todo_id"`
		ProjectID     string `json:"project_id"`
	}
	if err := json.Unmarshal([]byte(resultText(spawnRes)), &spawned); err != nil {
		t.Fatalf("decode tree_spawn output: %v (%s)", err, resultText(spawnRes))
	}
	if spawned.MachineID != "box" {
		t.Fatalf("expected inherited machine box, got %q", spawned.MachineID)
	}
	if spawned.DefaultPool != proj.DefaultPool {
		t.Fatalf("expected inherited default_pool %q, got %q", proj.DefaultPool, spawned.DefaultPool)
	}
	if spawned.WorkspacePath != "/repo/alpha" {
		t.Fatalf("expected inherited workspace_path /repo/alpha, got %q", spawned.WorkspacePath)
	}
	if spawned.TodoID != todoID || spawned.ProjectID != string(proj.ID) {
		t.Fatalf("expected todo_id=%q project_id=%q, got %+v", todoID, proj.ID, spawned)
	}

	// Verify session tree node is bound to todoID and under project node.
	boundNodes, err := s.sessionTreeStore().SessionTreeListByTodo(ctx, todoID)
	if err != nil || len(boundNodes) != 1 || boundNodes[0].SessionID != spawned.SessionID {
		t.Fatalf("expected 1 bound session tree node for %s, got %+v (err=%v)", todoID, boundNodes, err)
	}
	if boundNodes[0].ParentSessionID != projectNodeKey(proj.NodeKey).SessionID {
		t.Fatalf("expected spawned child under project node %q, got parent %q", projectNodeKey(proj.NodeKey).SessionID, boundNodes[0].ParentSessionID)
	}

	// Verify todo_get surfaces both project_assignment and session_tree_nodes.
	getRes := s.mcpCallWithOrigin(ctx, "box", mgr, "todo_get", json.RawMessage(`{"id":"`+todoID+`"}`), true, "")
	if getRes.IsError {
		t.Fatalf("todo_get failed: %s", resultText(getRes))
	}
	getText := resultText(getRes)
	if !strings.Contains(getText, "project_assignment: Alpha Project (alpha)") {
		t.Fatalf("todo_get missing project_assignment:\n%s", getText)
	}
	if !strings.Contains(getText, spawned.MachineID+"/"+spawned.SessionID) {
		t.Fatalf("todo_get missing bound session_tree_node:\n%s", getText)
	}

	// Verify GET /api/v1/projects/alpha/members?kind=todo returns enriched todo title & bound session.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/alpha/members?kind=todo", nil)
	req.Header.Set(RoleHeader, roleFull)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/projects/alpha/members?kind=todo status %d: %s", rec.Code, rec.Body.String())
	}
	var page assistantwire.ProjectAssignmentPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode members page: %v", err)
	}
	if len(page.Assignments) != 1 || string(page.Assignments[0].SubjectID) != todoID {
		t.Fatalf("expected 1 todo assignment for %s, got %+v", todoID, page.Assignments)
	}
	if page.Assignments[0].Title != "Implement dispatch bridge" || len(page.Assignments[0].Sessions) != 1 {
		t.Fatalf("expected enriched todo title and 1 session, got %+v", page.Assignments[0])
	}

	// Verify GET /api/v1/todos includes project_id and project_name.
	tReq := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	tReq.Header.Set(RoleHeader, roleFull)
	tRec := httptest.NewRecorder()
	s.ServeHTTP(tRec, tReq)
	if tRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos status %d: %s", tRec.Code, tRec.Body.String())
	}
	var todosResp struct {
		Todos []struct {
			ID          string `json:"id"`
			ProjectID   string `json:"project_id"`
			ProjectName string `json:"project_name"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(tRec.Body.Bytes(), &todosResp); err != nil {
		t.Fatalf("decode GET /api/v1/todos: %v", err)
	}
	foundTodo := false
	for _, item := range todosResp.Todos {
		if item.ID == todoID {
			foundTodo = true
			if item.ProjectID != "alpha" || item.ProjectName != "Alpha Project" {
				t.Fatalf("expected project_id=alpha project_name=Alpha Project, got %+v", item)
			}
		}
	}
	if !foundTodo {
		t.Fatalf("todo %s not found in GET /api/v1/todos", todoID)
	}

	// 4. Test explicit todo_unlink_session and todo_link_session MCP tools.
	unlinkArgs, _ := json.Marshal(map[string]any{
		"todo_id":    todoID,
		"machine_id": spawned.MachineID,
		"session_id": spawned.SessionID,
	})
	unlinkRes := s.mcpCallWithOrigin(ctx, "box", mgr, "todo_unlink_session", unlinkArgs, true, "")
	if unlinkRes.IsError {
		t.Fatalf("todo_unlink_session failed: %s", resultText(unlinkRes))
	}
	if nodes, err := s.sessionTreeStore().SessionTreeListByTodo(ctx, todoID); err != nil || len(nodes) != 0 {
		t.Fatalf("expected 0 bound nodes after unlink, got %+v (err=%v)", nodes, err)
	}

	linkRes := s.mcpCallWithOrigin(ctx, "box", mgr, "todo_link_session", unlinkArgs, true, "")
	if linkRes.IsError {
		t.Fatalf("todo_link_session failed: %s", resultText(linkRes))
	}
	if nodes, err := s.sessionTreeStore().SessionTreeListByTodo(ctx, todoID); err != nil || len(nodes) != 1 {
		t.Fatalf("expected 1 bound node after re-link, got %+v (err=%v)", nodes, err)
	}
}

func TestTodoUpdateRecognizesNewProject(t *testing.T) {
	ctx := t.Context()
	s, _, proj, _ := setupProjectManagerDispatchTest(t)

	// Create a plain to-do from main chat with no project.
	createRes := s.mcpCallWithOrigin(ctx, "box", "main-chat", "todo_create", json.RawMessage(`{"title":"Assign me to Alpha"}`), true, "")
	if createRes.IsError {
		t.Fatalf("todo_create failed: %s", resultText(createRes))
	}
	var todoID string
	s.todos.mu.RLock()
	for id, td := range s.todos.todos {
		if td.Title == "Assign me to Alpha" {
			todoID = id
		}
	}
	s.todos.mu.RUnlock()
	if todoID == "" {
		t.Fatal("todo not created")
	}

	// Update its project by new Project name -> persisted in project_assignments.
	updArgs, _ := json.Marshal(map[string]any{"id": todoID, "project": "Alpha Project"})
	updRes := s.mcpCallWithOrigin(ctx, "box", "main-chat", "todo_update", updArgs, true, "")
	if updRes.IsError {
		t.Fatalf("todo_update(project=Alpha Project) failed: %s", resultText(updRes))
	}
	assigned := s.todoAssignedProjects(ctx, []string{todoID})
	if assigned[todoID].ID != proj.ID {
		t.Fatalf("expected todo %s assigned to %q, got %+v", todoID, proj.ID, assigned[todoID])
	}

	// Verify projectManagerOwnerStepPlan allows owner_step plans for project managers.
	if !s.projectManagerOwnerStepPlan(context.Background(), "box", "mgr-alpha", json.RawMessage(`{"tasks":[{"title":"Deploy","owner_step":"irreversible"}]}`)) {
		t.Fatal("expected projectManagerOwnerStepPlan=true for owner_step plan")
	}
	if s.projectManagerOwnerStepPlan(context.Background(), "box", "mgr-alpha", json.RawMessage(`{"tasks":[{"title":"Code"}]}`)) {
		t.Fatal("expected projectManagerOwnerStepPlan=false when owner_step is absent")
	}
}
