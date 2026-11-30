package assistant

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionTreeHTTPThreeTierAndGates(t *testing.T) {
	s, f := newTaskService(t)

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, &buf)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}

	// 1. Register Depth-0 Project root.
	rec := doJSON(http.MethodPost, "/api/v1/sessions/tree/roots", proto.SessionTreeRootRequest{
		MachineID: "box",
		SessionID: "proj-core",
		Kind:      proto.SessionTreeKindProject,
		Title:     "Persona Core Bootstrap",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/code/app"},
		Policy: &proto.SessionTreePolicy{
			MaxDepth:          3,
			MaxActiveChildren: 2,
			MaxTreeActive:     6,
			AllowWrite:        true,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("register root status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Spawn Depth-1 Issue session (can delegate write workers).
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "proj-core",
		SessionID:       "issue-tree",
		Kind:            proto.SessionTreeKindIssue,
		Title:           "Hierarchical sessions",
		Workspace: proto.SessionWorkspaceBinding{
			Mode:    proto.WorkspaceModeIsolatedWorktree,
			Path:    "/wt/app/issue-tree",
			BaseCWD: "/code/app",
			Branch:  "feat/issue-tree",
		},
		Policy: &proto.SessionTreePolicy{MaxDepth: 3, MaxActiveChildren: 2, AllowWrite: true},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn issue status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Spawn Depth-2 code-writing Worker with CreateWorktree=true (engine-managed worktree, auto_commit=false).
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "issue-tree",
		SessionID:       "worker-code",
		Title:           "Implement sessiontree store",
		CreateWorktree:  true,
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Branch: "feat/worker-code"},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn worker status=%d body=%s", rec.Code, rec.Body.String())
	}
	var spawned struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spawned); err != nil {
		t.Fatal(err)
	}
	if spawned.Node.Depth != 2 || spawned.Node.Workspace.Path == "" || spawned.Node.Workspace.AutoCommit {
		t.Fatalf("unexpected spawned worker: %+v", spawned.Node)
	}
	if len(f.worktrees) != 2 || f.worktrees[0]["method"] != DeviceWorktreePrepare || f.worktrees[1]["method"] != DeviceWorktreeCreate {
		t.Fatalf("expected prepare+create worktree RPCs, got %v", f.worktrees)
	}
	if openWS, ok := f.worktrees[1]["open_workspace"].(bool); !ok || openWS {
		t.Fatalf("expected checkout-only worktree (open_workspace=false), got %v", f.worktrees[1])
	}

	// 4. Spawn Depth-2 read-only Reviewer (shares worktree path without allocating a new worktree).
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "issue-tree",
		SessionID:       "reviewer-ro",
		Title:           "Review worker-code",
		CreateWorktree:  true, // ignored for read-only; stays shared_ro
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: spawned.Node.Workspace.Path},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn reviewer status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(f.worktrees) != 2 {
		t.Fatalf("read-only reviewer must not allocate a worktree, calls=%v", f.worktrees)
	}

	// 5. Third active sibling under issue-tree is rejected by MaxActiveChildren=2 (409 Conflict).
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "issue-tree",
		SessionID:       "worker-overflow",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for concurrency cap, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Auto-commit attempt is rejected (403 Forbidden) before touching worktree RPC.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/spawn", proto.SessionTreeSpawnRequest{
		ParentMachineID: "box",
		ParentSessionID: "proj-core",
		SessionID:       "worker-autocommit",
		CreateWorktree:  true,
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, AutoCommit: true},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true},
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for auto_commit=true, got %d body=%s", rec.Code, rec.Body.String())
	}
	if len(f.worktrees) != 2 {
		t.Fatalf("rejected spawn must not allocate a worktree, calls=%v", f.worktrees)
	}

	// 7. Transition worker-code to in_review with dirty=true and artifact summary.
	dirty := true
	summary := "3 files changed (+140/-12), uncommitted for review"
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/state", proto.SessionTreeStateRequest{
		MachineID:       "box",
		SessionID:       "worker-code",
		State:           proto.SessionTreeStateInReview,
		Dirty:           &dirty,
		ArtifactSummary: &summary,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update state status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 8. Query full tree from root and verify recursive rollup.
	rec = doJSON(http.MethodGet, "/api/v1/sessions/tree?machine_id=box&session_id=proj-core", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get tree status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view proto.SessionTreeView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Rollup.Total != 4 || view.Rollup.InReview != 1 || view.Rollup.DirtyWorktrees != 1 || view.Rollup.MaxDepth != 2 {
		t.Fatalf("unexpected tree rollup: %+v", view.Rollup)
	}

	// 9. Cancel issue-tree subtree: cancels issue-tree + worker-code + reviewer-ro, preserves isolated worktrees.
	rec = doJSON(http.MethodPost, "/api/v1/sessions/tree/cancel", proto.SessionTreeCancelRequest{
		MachineID: "box",
		SessionID: "issue-tree",
		Reason:    "re-scoping",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel subtree status=%d body=%s", rec.Code, rec.Body.String())
	}
	var canceled proto.SessionTreeCancelResult
	if err := json.Unmarshal(rec.Body.Bytes(), &canceled); err != nil {
		t.Fatal(err)
	}
	if len(canceled.Canceled) != 3 {
		t.Fatalf("expected 3 canceled nodes, got %+v", canceled)
	}
	if len(canceled.PreservedWorktrees) != 2 {
		t.Fatalf("expected 2 preserved isolated worktrees, got %+v", canceled.PreservedWorktrees)
	}
}
