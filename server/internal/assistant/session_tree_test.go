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
	s, f := newSessionTreeTestService(t)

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
	if len(f.worktrees) != 4 || f.worktrees[2]["method"] != DeviceWorktreePrepare || f.worktrees[3]["method"] != DeviceWorktreeCreate {
		t.Fatalf("expected prepare+create worktree RPCs, got %v", f.worktrees)
	}
	if openWS, ok := f.worktrees[3]["open_workspace"].(bool); !ok || openWS {
		t.Fatalf("expected checkout-only worktree (open_workspace=false), got %v", f.worktrees[3])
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
	if len(f.worktrees) != 4 {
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
	if len(f.worktrees) != 4 {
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

func TestSessionTreeProjectsHerdrMultiLevelHierarchy(t *testing.T) {
	s, _ := newSessionTreeTestService(t)

	lead := proto.Session{
		MachineID: "devbox",
		SessionID: "lead-1",
		Title:     "Lead refactor plan",
		State:     "unread",
		Host:      "herdr-core",
		Cwd:       "/repo/app",
	}
	worker := proto.Session{
		MachineID: "devbox",
		SessionID: "worker-1",
		Title:     "Build gateway config",
		AgentName: "build-gw-config",
		State:     "working",
		Host:      "herdr-core",
		Cwd:       "/wt/gw-config",
	}
	worker.SetParentAgentID("lead-1")
	worker.SetFold("lead-1", "", "side", nil)

	reviewer := proto.Session{
		MachineID: "devbox",
		SessionID: "review-1",
		Title:     "Review gateway config",
		AgentName: "review-gwconfig",
		State:     "idle",
		Host:      "herdr-core",
		Cwd:       "/wt/gw-config",
	}
	// Mirrors live herdr-core behavior: ParentAgentID is direct parent (worker-1),
	// while FoldedUnder is flattened to root (lead-1).
	reviewer.SetParentAgentID("worker-1")
	reviewer.SetFold("lead-1", "", "side", nil)

	standalone := proto.Session{
		MachineID: "devbox",
		SessionID: "solo-1",
		Title:     "Standalone chat",
		State:     "idle",
	}

	s.fleet.shownMu.Lock()
	s.fleet.shown = map[string][]proto.Session{
		"devbox": {lead, worker, reviewer, standalone},
	}
	s.fleet.shownMu.Unlock()

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list trees status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Trees  []proto.SessionTreeView     `json:"trees"`
		Counts proto.SessionTreeListCounts `json:"counts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	// Default scope=trees returns only lead-1 (multi-node herdr tree); counts reflect full forest.
	if len(listResp.Trees) != 1 {
		t.Fatalf("expected 1 projected herdr tree, got %d: %+v", len(listResp.Trees), listResp.Trees)
	}
	if listResp.Counts.Total != 2 || listResp.Counts.Active != 2 || listResp.Counts.Trees != 1 {
		t.Fatalf("unexpected counts: %+v", listResp.Counts)
	}
	root := listResp.Trees[0]
	if root.Node.SessionID != "lead-1" || root.Rollup.Total != 3 || root.Rollup.MaxDepth != 2 {
		t.Fatalf("unexpected root tree: %+v", root)
	}
	if root.Projection == nil || root.Projection.Status != proto.SessionStatusWorking || root.Projection.OwnStatus != proto.SessionStatusUnread || !root.Projection.AutoExpand {
		t.Fatalf("unexpected root projection: %+v", root.Projection)
	}
	if len(root.Children) != 1 || root.Children[0].Node.SessionID != "worker-1" || root.Children[0].Node.Depth != 1 {
		t.Fatalf("expected worker-1 at depth 1, got %+v", root.Children)
	}
	if root.Children[0].Projection == nil || root.Children[0].Projection.WorkerName != "build-gw-config" {
		t.Fatalf("unexpected worker projection: %+v", root.Children[0].Projection)
	}
	grandkids := root.Children[0].Children
	if len(grandkids) != 1 || grandkids[0].Node.SessionID != "review-1" || grandkids[0].Node.Depth != 2 {
		t.Fatalf("expected review-1 at depth 2 under worker-1, got %+v", grandkids)
	}
	if grandkids[0].Projection == nil || grandkids[0].Projection.WorkerName != "review-gwconfig" {
		t.Fatalf("unexpected reviewer projection: %+v", grandkids[0].Projection)
	}

	// scope=live returns both live roots (lead-1 + solo-1) in urgency order with server counts.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?scope=live", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scope=live status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Trees) != 2 || listResp.Trees[0].Node.SessionID != "lead-1" || listResp.Trees[1].Node.SessionID != "solo-1" {
		t.Fatalf("unexpected scope=live order: %+v", listResp.Trees)
	}

	// Query by descendant worker_name returns only lead-1.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?scope=all&q=review-gwconfig", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("query status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Trees) != 1 || listResp.Trees[0].Node.SessionID != "lead-1" {
		t.Fatalf("unexpected query result: %+v", listResp.Trees)
	}

	// Subtree query on mid-level herdr worker returns worker-1 -> review-1.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?machine_id=devbox&session_id=worker-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("get worker subtree status=%d body=%s", rec.Code, rec.Body.String())
	}
	var sub proto.SessionTreeView
	if err := json.Unmarshal(rec.Body.Bytes(), &sub); err != nil {
		t.Fatal(err)
	}
	if sub.Node.SessionID != "worker-1" || len(sub.Children) != 1 || sub.Children[0].Node.SessionID != "review-1" {
		t.Fatalf("unexpected worker subtree: %+v", sub)
	}
	if len(sub.Ancestors) != 2 || sub.Ancestors[0].SessionID != "lead-1" || sub.Ancestors[1].SessionID != "worker-1" {
		t.Fatalf("expected ancestors [lead-1, worker-1] on single-node GET, got %+v", sub.Ancestors)
	}
}

func TestSessionTreeSpawnPoolTodoMatchesAndChangeBroadcast(t *testing.T) {
	s, hub := newSessionTreeTestService(t)

	// 1. Register root with directories and default_pool.
	rootBody, _ := json.Marshal(proto.SessionTreeRootRequest{
		MachineID:   "devbox",
		SessionID:   "root-pool",
		Kind:        proto.SessionTreeKindProject,
		Title:       "Root Pool Project",
		DefaultPool: "coding-pool",
		Directories: []proto.SessionDirectory{
			{MachineID: "devbox", Path: "/repo/app", Role: proto.SessionDirPrimary, Label: "App"},
		},
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo/app"},
	})
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/tree/roots", bytes.NewReader(rootBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("register root status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Spawn child with canonical default_pool and verify it is persisted.
	spawnCanonical := `{"parent_machine_id":"devbox","parent_session_id":"root-pool","session_id":"child-canonical","kind":"issue","title":"Canonical Pool","default_pool":"gpu-pool","todo_id":"todo_99","workspace":{"mode":"shared_ro","path":"/repo/app"}}`
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/tree/spawn", bytes.NewBufferString(spawnCanonical)))
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn canonical status=%d body=%s", rec.Code, rec.Body.String())
	}
	var spawnResp struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spawnResp); err != nil {
		t.Fatal(err)
	}
	if spawnResp.Node.DefaultPool != "gpu-pool" {
		t.Fatalf("expected default_pool=gpu-pool, got %q", spawnResp.Node.DefaultPool)
	}

	// 3. Spawn child with legacy `pool` alias and verify backward-compatible mapping onto default_pool.
	spawnLegacy := `{"parent_machine_id":"devbox","parent_session_id":"root-pool","session_id":"child-legacy","kind":"session","title":"Legacy Pool","pool":"legacy-pool","workspace":{"mode":"shared_ro"}}`
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/tree/spawn", bytes.NewBufferString(spawnLegacy)))
	if rec.Code != http.StatusOK {
		t.Fatalf("spawn legacy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spawnResp); err != nil {
		t.Fatal(err)
	}
	if spawnResp.Node.DefaultPool != "legacy-pool" {
		t.Fatalf("expected legacy pool alias to populate default_pool=legacy-pool, got %q", spawnResp.Node.DefaultPool)
	}

	// 4. GET ?todo_id=todo_99 returns both backward-compatible nodes and enriched matches with ancestors & projection.
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/tree?todo_id=todo_99", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("todo lookup status=%d body=%s", rec.Code, rec.Body.String())
	}
	var todoResp proto.SessionTreeTodoResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &todoResp); err != nil {
		t.Fatal(err)
	}
	if len(todoResp.Nodes) != 1 || len(todoResp.Matches) != 1 {
		t.Fatalf("expected 1 todo match, got %+v", todoResp)
	}
	m := todoResp.Matches[0]
	if m.Root.SessionID != "root-pool" || len(m.Ancestors) != 2 || m.Projection == nil || m.Projection.EffectiveDefaultPool != "gpu-pool" || m.Projection.WorkLocation == nil || m.Projection.WorkLocation.Kind != proto.SessionWorkLocationPrimary {
		t.Fatalf("unexpected todo match payload: %+v", m)
	}

	// 5. Verify session_tree change event was broadcast to hub clients.
	hub.mu.Lock()
	treeEvents := 0
	for _, ev := range hub.events {
		if ev == "session_tree" {
			treeEvents++
		}
	}
	hub.mu.Unlock()
	if treeEvents < 3 {
		t.Fatalf("expected at least 3 session_tree broadcasts (root + 2 spawns), got %d (events=%v)", treeEvents, hub.events)
	}
}
