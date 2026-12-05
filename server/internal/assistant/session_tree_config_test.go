package assistant

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessiontreecomp"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionTreeWorkspaceGroupAndReparent(t *testing.T) {
	svc := &Service{}
	mux := http.NewServeMux()
	svc.mux = mux
	reg := svc.newRegistry()
	reg.Register(sessiontreecomp.NewModule(svc.sessionTree()))
	reg.Seal()

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Register a Project-like Session with multi-machine primary + secondary directories.
	rec := doJSON(http.MethodPost, "/api/v1/sessions/tree/roots", proto.SessionTreeRootRequest{
		MachineID:   "local",
		SessionID:   "persona-core",
		Kind:        proto.SessionTreeKindProject,
		Title:       "Persona Core",
		Repo:        "Sentixxx/persona",
		DefaultPool: "claude-local",
		Directories: []proto.SessionDirectory{
			{MachineID: "local", Path: "/src/persona-core", Role: proto.SessionDirPrimary, Label: "main"},
			{MachineID: "local", Path: "/src/docs", Role: proto.SessionDirSecondary, Label: "docs", ReadOnly: true},
			{MachineID: "devbox", Path: "/home/dev/persona", Role: proto.SessionDirPrimary},
		},
		Instructions: "Keep Core thin.",
		// Coordinator session itself can run with NO directory at all!
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register project session: got %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// 2. Reject duplicate primary directory on the same machine via PUT /api/v1/sessions/tree/config.
	dupDirs := []proto.SessionDirectory{
		{MachineID: "local", Path: "/src/a", Role: proto.SessionDirPrimary},
		{MachineID: "local", Path: "/src/b", Role: proto.SessionDirPrimary},
	}
	rec = doJSON(http.MethodPut, "/api/v1/sessions/tree/config", proto.SessionTreeConfigRequest{
		MachineID:   "local",
		SessionID:   "persona-core",
		Directories: &dupDirs,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate primary: got %d, want 400: %s", rec.Code, rec.Body.String())
	}

	// 3. Register a standalone plain session with NO directories, then reparent it under persona-core.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/roots", proto.SessionTreeRootRequest{
		MachineID: "local",
		SessionID: "scratch-plan",
		Title:     "Scratch Architecture Plan",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/tmp/scratch"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register standalone: got %d, want 200", rec.Code)
	}

	// Filter ?has_directories=1 returns only persona-core.
	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?has_directories=1", nil)
	var withDirs struct {
		Trees []proto.SessionTreeView `json:"trees"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &withDirs); err != nil {
		t.Fatalf("decode filtered: %v", err)
	}
	if len(withDirs.Trees) != 1 || withDirs.Trees[0].Node.SessionID != "persona-core" {
		t.Fatalf("expected only persona-core, got %+v", withDirs.Trees)
	}

	// Spawn a child under scratch-plan before reparenting so we verify whole-subtree depth & root updates.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "local",
		ParentSessionID: "scratch-plan",
		SessionID:       "sub-note",
		Title:           "Sub Note",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn sub-note: got %d: %s", rec.Code, rec.Body.String())
	}

	// Reparent scratch-plan under persona-core -> depth becomes 1, sub-note depth becomes 2, both root=persona-core.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/reparent", proto.SessionTreeReparentRequest{
		MachineID:          "local",
		SessionID:          "scratch-plan",
		NewParentMachineID: "local",
		NewParentSessionID: "persona-core",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("reparent: got %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// Cycle check: reparenting persona-core under its descendant sub-note must fail with 409.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/reparent", proto.SessionTreeReparentRequest{
		MachineID:          "local",
		SessionID:          "persona-core",
		NewParentMachineID: "local",
		NewParentSessionID: "sub-note",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("cycle reparent: got %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// Verify tree structure after reparent.
	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?machine_id=local&session_id=persona-core", nil)
	var tree proto.SessionTreeView
	if err := json.Unmarshal(rec.Body.Bytes(), &tree); err != nil {
		t.Fatalf("decode tree: %v", err)
	}
	if len(tree.Children) != 1 || tree.Children[0].Node.SessionID != "scratch-plan" || tree.Children[0].Node.Depth != 1 {
		t.Fatalf("unexpected children after reparent: %+v", tree.Children)
	}
	if len(tree.Children[0].Children) != 1 || tree.Children[0].Children[0].Node.Depth != 2 {
		t.Fatalf("expected descendant depth 2, got %+v", tree.Children[0].Children)
	}

	// Detach scratch-plan back to root (depth=0).
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/reparent", proto.SessionTreeReparentRequest{
		MachineID: "local",
		SessionID: "scratch-plan",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("detach: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var detached struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detached); err != nil {
		t.Fatalf("decode detach: %v", err)
	}
	if detached.Node.Depth != 0 || detached.Node.ParentSessionID != "" || detached.Node.RootSessionID != "scratch-plan" {
		t.Fatalf("unexpected detached node: %+v", detached.Node)
	}
}

func TestSessionTreeTodoBidirectionalBinding(t *testing.T) {
	svc, f := newSessionTreeTestService(t)
	f.withMachine()

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}

	// 1. Register a Project Session root.
	rec := doJSON(http.MethodPost, "/api/v1/sessions/tree/roots", proto.SessionTreeRootRequest{
		MachineID: "local",
		SessionID: "proj-core",
		Kind:      proto.SessionTreeKindProject,
		Title:     "Persona Core",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/src/core"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register root: got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Spawn an Issue child with create_todo=true -> auto-creates a Todo and links the session onto Todo.agents.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "local",
		ParentSessionID: "proj-core",
		SessionID:       "issue-auth",
		Kind:            proto.SessionTreeKindIssue,
		Title:           "Fix OAuth token refresh",
		Description:     "Handle 401 refresh cleanly.",
		CreateTodo:      true,
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn issue with todo: got %d: %s", rec.Code, rec.Body.String())
	}
	var spawned struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spawned); err != nil {
		t.Fatalf("decode spawned: %v", err)
	}
	todoID := spawned.Node.TodoID
	if todoID == "" {
		t.Fatalf("expected auto-created todo_id on spawned issue, got empty")
	}

	// Verify Todo exists and has the Issue session linked in Todo.Agents.
	td, ok := svc.todoNow(todoID)
	if !ok {
		t.Fatalf("bound todo %q not found in todoBook", todoID)
	}
	if td.Title != "Fix OAuth token refresh" || len(td.Agents) != 1 || td.Agents[0].SessionID != "issue-auth" {
		t.Fatalf("unexpected bound todo state: title=%q agents=%+v", td.Title, td.Agents)
	}

	// 3. Query GET /api/v1/sessions/tree?todo_id=<id>.
	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?todo_id="+todoID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("query by todo_id: got %d: %s", rec.Code, rec.Body.String())
	}
	var byTodo struct {
		Nodes []proto.SessionTreeNode `json:"nodes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &byTodo); err != nil {
		t.Fatalf("decode byTodo: %v", err)
	}
	if len(byTodo.Nodes) != 1 || byTodo.Nodes[0].SessionID != "issue-auth" {
		t.Fatalf("unexpected nodes for todo_id: %+v", byTodo.Nodes)
	}

	// 4. Completing the SessionTree Issue marks the bound Todo done.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/state", proto.SessionTreeStateRequest{
		MachineID: "local",
		SessionID: "issue-auth",
		State:     proto.SessionTreeStateCompleted,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete issue: got %d: %s", rec.Code, rec.Body.String())
	}
	if td, _ := svc.todoNow(todoID); td.DoneAt == nil {
		t.Fatalf("expected bound todo to be marked done when issue completed")
	}

	// 5. Reopening the Todo via PATCH /api/v1/todos/{id} reopens the bound Issue back to active.
	rec = doJSON(http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("reopen todo: got %d: %s", rec.Code, rec.Body.String())
	}
	view, err := svc.SessionTreeGet(t.Context(), "local", "issue-auth")
	if err != nil {
		t.Fatalf("get issue after todo reopen: %v", err)
	}
	if view.Node.State != proto.SessionTreeStateActive {
		t.Fatalf("expected issue to reopen to active, got %q", view.Node.State)
	}

	// 6. Completing the Todo via PATCH /api/v1/todos/{id} completes the bound Issue.
	rec = doJSON(http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete todo: got %d: %s", rec.Code, rec.Body.String())
	}
	view, err = svc.SessionTreeGet(t.Context(), "local", "issue-auth")
	if err != nil {
		t.Fatalf("get issue after todo complete: %v", err)
	}
	if view.Node.State != proto.SessionTreeStateCompleted {
		t.Fatalf("expected issue to complete with todo, got %q", view.Node.State)
	}

	// 7. Unbinding todo_id via PUT /api/v1/sessions/tree/config clears node.TodoID.
	empty := ""
	rec = doJSON(http.MethodPut, "/api/v1/sessions/tree/config", proto.SessionTreeConfigRequest{
		MachineID: "local",
		SessionID: "issue-auth",
		TodoID:    &empty,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("unbind todo: got %d: %s", rec.Code, rec.Body.String())
	}
	view, err = svc.SessionTreeGet(t.Context(), "local", "issue-auth")
	if err != nil || view.Node.TodoID != "" {
		t.Fatalf("expected empty todo_id after unbind, got %q (err=%v)", view.Node.TodoID, err)
	}
}
