package assistant

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCoreProjectsCRUDAndSessionLinkage(t *testing.T) {
	svc := &Service{}
	mux := http.NewServeMux()
	svc.mux = mux
	svc.sessionTreeRoutes()
	svc.coreProjectRoutes()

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

	// 1. Reject duplicate primary directories on the same machine.
	rec := doJSON(http.MethodPut, "/api/v1/projects/persona-core", proto.CoreProjectSaveRequest{
		Name: "Persona Core",
		Directories: []proto.ProjectDirectory{
			{MachineID: "local", Path: "/src/persona-a", Role: proto.ProjectDirPrimary},
			{MachineID: "local", Path: "/src/persona-b", Role: proto.ProjectDirPrimary},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate primary: got %d, want 400: %s", rec.Code, rec.Body.String())
	}

	// 2. Save multi-machine project: 1 primary + 2 secondary on local, 1 primary on devbox.
	rec = doJSON(http.MethodPut, "/api/v1/projects/persona-core", proto.CoreProjectSaveRequest{
		Name:        "Persona Core",
		Description: "Cross-machine workspace group",
		Repo:        "Sentixxx/persona",
		DefaultPool: "claude-local",
		Directories: []proto.ProjectDirectory{
			{MachineID: "local", Path: "/src/persona-core", Role: proto.ProjectDirPrimary, Label: "main"},
			{MachineID: "local", Path: "/src/shared-sdk", Role: proto.ProjectDirSecondary, Label: "sdk"},
			{MachineID: "local", Path: "/src/docs", Role: proto.ProjectDirSecondary, Label: "docs", ReadOnly: true},
			{MachineID: "devbox", Path: "/home/dev/persona", Role: proto.ProjectDirPrimary},
		},
		Instructions: "Keep Core thin and clean.",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save project: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var saved struct {
		OK      bool              `json:"ok"`
		Project proto.CoreProject `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("decode save response: %v", err)
	}
	if saved.Project.Revision != 1 || len(saved.Project.Directories) != 4 {
		t.Fatalf("unexpected saved project: %+v", saved.Project)
	}
	md := saved.Project.MachineDirs()
	if md["local"] != "/src/persona-core" || md["devbox"] != "/home/dev/persona" {
		t.Fatalf("MachineDirs() = %+v", md)
	}

	// 3. Stale revision is rejected with 409.
	stale := int64(99)
	rec = doJSON(http.MethodPut, "/api/v1/projects/persona-core", proto.CoreProjectSaveRequest{
		Name:             "Stale Update",
		ExpectedRevision: &stale,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale revision: got %d, want 409: %s", rec.Code, rec.Body.String())
	}

	// 4. Register a project-level root Session that does NOT work inside any project directory (e.g. pure planning / scratch path).
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/roots", proto.SessionTreeRootRequest{
		MachineID: "local",
		SessionID: "plan-root",
		Kind:      proto.SessionTreeKindProject,
		Title:     "Architecture Planning",
		ProjectID: "persona-core",
		Workspace: proto.SessionWorkspaceBinding{
			Mode: proto.WorkspaceModeSharedRO,
			Path: "/tmp/scratch-notes", // intentionally outside project directories
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register project session outside project dir: got %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// 5. Spawn child Session without specifying project_id -> automatically inherits parent's project_id.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "local",
		ParentSessionID: "plan-root",
		SessionID:       "worker-1",
		Title:           "Implement feature",
		Workspace: proto.SessionWorkspaceBinding{
			Mode:    proto.WorkspaceModeIsolatedWorktree,
			Path:    "/tmp/worktrees/worker-1",
			BaseCWD: "/src/persona-core",
			Branch:  "feat/worker-1",
		},
		Policy: &proto.SessionTreePolicy{AllowWrite: true},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn child: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var spawned struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spawned); err != nil {
		t.Fatalf("decode child: %v", err)
	}
	if spawned.Node.ProjectID != "persona-core" {
		t.Fatalf("expected child to inherit project_id=persona-core, got %q", spawned.Node.ProjectID)
	}

	// 6. Register an unbound standalone Session and verify ?project_id= filtering.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/roots", proto.SessionTreeRootRequest{
		MachineID: "local",
		SessionID: "standalone-chat",
		Title:     "Random Question",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register standalone: got %d, want 200", rec.Code)
	}

	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?project_id=persona-core", nil)
	var byProj struct {
		Trees []proto.SessionTreeView `json:"trees"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &byProj); err != nil {
		t.Fatalf("decode filtered trees: %v", err)
	}
	if len(byProj.Trees) != 1 || byProj.Trees[0].Node.SessionID != "plan-root" {
		t.Fatalf("expected 1 tree for persona-core, got %+v", byProj.Trees)
	}

	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?project_id=_none", nil)
	var unbound struct {
		Trees []proto.SessionTreeView `json:"trees"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &unbound); err != nil {
		t.Fatalf("decode unbound trees: %v", err)
	}
	if len(unbound.Trees) != 1 || unbound.Trees[0].Node.SessionID != "standalone-chat" {
		t.Fatalf("expected 1 unbound tree, got %+v", unbound.Trees)
	}

	// 7. Delete project -> unlinks sessions without deleting them.
	rec = doJSON(http.MethodDelete, "/api/v1/projects/persona-core", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete project: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?machine_id=local&session_id=plan-root", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("session should survive project deletion: got %d", rec.Code)
	}
	var afterDel proto.SessionTreeView
	if err := json.Unmarshal(rec.Body.Bytes(), &afterDel); err != nil {
		t.Fatalf("decode after delete: %v", err)
	}
	if afterDel.Node.ProjectID != "" {
		t.Fatalf("expected project_id cleared after project deletion, got %q", afterDel.Node.ProjectID)
	}
}
