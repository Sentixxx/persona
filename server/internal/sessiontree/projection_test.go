package sessiontree_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestProjectForestClassificationOrderingHerdrDepthAndRollups(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC)

	// 1. Offline historical session (excluded from scope=live, included in scope=all).
	offline := proto.Session{
		MachineID: "devbox",
		SessionID: "offline-1",
		Title:     "Old investigation",
		State:     "offline",
		Status:    "offline",
		Cwd:       "/repo/old",
		Agent:     "codex",
		Model:     "codex/gpt-6.2-astra",
		UpdatedAt: t0.Add(-48 * time.Hour),
	}

	// 2. 3-level herdr dispatch tree: Lead (idle) -> Worker (working) -> Reviewer (unread).
	lead := proto.Session{
		MachineID:     "devbox",
		SessionID:     "lead-1",
		Title:         "aiden-kit refactor",
		State:         "idle",
		Status:        "idle",
		Host:          "herdr-core",
		SpaceName:     "aiden-kit",
		Branch:        "main",
		Agent:         "claude",
		Model:         "group/auto-claude-opus-5-5",
		ContextTokens: 160000,
		ContextWindow: 200000,
		UpdatedAt:     t0,
	}
	worker := proto.Session{
		MachineID: "devbox",
		SessionID: "worker-1",
		Title:     "Build gateway config",
		AgentName: "build-gw-config",
		State:     "working",
		Status:    "working",
		Activity:  "Running tests",
		Host:      "herdr-core",
		Agent:     "claude",
		UpdatedAt: t0.Add(15 * time.Minute),
	}
	worker.SetParentAgentID("lead-1")
	worker.SetFold("lead-1", "", "side", nil)

	reviewer := proto.Session{
		MachineID: "devbox",
		SessionID: "review-1",
		Title:     "Review gateway config",
		AgentName: "review-gwconfig",
		State:     "unread",
		Status:    "unread",
		LastText:  "**LGTM** with 1 nit",
		Host:      "herdr-core",
		Agent:     "codex",
		UpdatedAt: t0.Add(20 * time.Minute),
	}
	// Mirrors live herdr-core: ParentAgentID is direct L1 worker, while FoldedUnder is flattened to L0 lead.
	reviewer.SetParentAgentID("worker-1")
	reviewer.SetFold("lead-1", "", "side", nil)

	// 3. Cross-machine subagent tree (local parent -> devbox child via ParentMachineID + ParentSessionID).
	crossRoot := proto.Session{
		MachineID: "local",
		SessionID: "cross-root",
		Title:     "Cross machine coordinator",
		State:     "idle",
		Status:    "idle",
		UpdatedAt: t0.Add(5 * time.Minute),
	}
	crossChild := proto.Session{
		MachineID:       "devbox",
		SessionID:       "cross-child",
		ParentSessionID: "cross-root",
		Title:           "Remote worker",
		State:           "needs_you",
		Status:          "needs_you",
		Asks:            "Approve migration?",
		UpdatedAt:       t0.Add(25 * time.Minute),
	}
	crossChild.SetParentMachineID("local")

	// 4. Standalone unread session on local.
	unreadSolo := proto.Session{
		MachineID: "local",
		SessionID: "unread-solo",
		Title:     "Needs review reply",
		State:     "unread",
		Status:    "unread",
		LastText:  "Ready for confirmation",
		UpdatedAt: t0.Add(10 * time.Minute),
	}

	// 5. Live error session.
	errSolo := proto.Session{
		MachineID: "local",
		SessionID: "err-solo",
		Title:     "Failed deploy",
		State:     "idle",
		Status:    "idle",
		TurnError: "API 503 upstream",
		UpdatedAt: t0.Add(12 * time.Minute),
	}

	live := []proto.Session{offline, lead, worker, reviewer, crossRoot, crossChild, unreadSolo, errSolo}

	// Scope=all returns every root sorted strictly by (SortRank asc, SortAt desc).
	all := sessiontree.ProjectForest(nil, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeAll})
	gotOrder := make([]string, len(all.Trees))
	for i, tr := range all.Trees {
		gotOrder[i] = tr.Node.SessionID
	}
	// Expected urgency order:
	// 0: cross-root (bubbled needs_you from cross-child, rank 0)
	// 1: err-solo (error, rank 1)
	// 2: lead-1 (bubbled working from worker-1, rank 2; review-1 is unread rank 3)
	// 3: unread-solo (unread, rank 3)
	// 4: offline-1 (offline, rank 5)
	wantOrder := []string{"cross-root", "err-solo", "lead-1", "unread-solo", "offline-1"}
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("got %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("order mismatch at %d: got %v, want %v", i, gotOrder, wantOrder)
		}
	}

	// Verify 3-level herdr tree depth, bubbling, rollups, and display telemetry on lead-1.
	leadTree := all.Trees[2]
	if leadTree.Node.Depth != 0 || leadTree.Rollup.Total != 3 || leadTree.Rollup.MaxDepth != 2 {
		t.Fatalf("unexpected lead tree structure: node=%+v rollup=%+v", leadTree.Node, leadTree.Rollup)
	}
	if leadTree.Rollup.Working != 1 || leadTree.Rollup.Unread != 1 || leadTree.Rollup.Idle != 1 || leadTree.Rollup.Attention != 0 {
		t.Fatalf("unexpected lead rollup counts: %+v", leadTree.Rollup)
	}
	lp := leadTree.Projection
	if lp == nil || lp.OwnStatus != proto.SessionStatusIdle || lp.Status != proto.SessionStatusWorking || lp.Bucket != proto.SessionBucketRunning || !lp.AutoExpand || !lp.Live {
		t.Fatalf("unexpected lead projection: %+v", lp)
	}
	if lp.Model != "claude-opus-5-5" || lp.ContextPct == nil || *lp.ContextPct != 80 {
		t.Fatalf("unexpected lead telemetry: %+v", lp)
	}
	if len(leadTree.Children) != 1 || leadTree.Children[0].Node.SessionID != "worker-1" || leadTree.Children[0].Node.Depth != 1 {
		t.Fatalf("expected worker-1 at depth 1, got %+v", leadTree.Children)
	}
	w := leadTree.Children[0]
	if w.Projection.WorkerName != "build-gw-config" || w.Projection.Activity != "Running tests" || w.Projection.AutoExpand {
		t.Fatalf("unexpected worker projection: %+v", w.Projection)
	}
	if len(w.Children) != 1 || w.Children[0].Node.SessionID != "review-1" || w.Children[0].Node.Depth != 2 {
		t.Fatalf("expected review-1 at depth 2 under worker-1, got %+v", w.Children)
	}
	rev := w.Children[0]
	if rev.Projection.OwnStatus != proto.SessionStatusUnread || rev.Projection.WorkerName != "review-gwconfig" || rev.Projection.Preview != "LGTM with 1 nit" {
		t.Fatalf("unexpected reviewer projection: %+v", rev.Projection)
	}

	// Verify forest-wide counts (unread-solo is in idle bucket, not attention).
	if all.Counts.Total != 5 || all.Counts.Active != 4 || all.Counts.Running != 1 || all.Counts.Attention != 2 || all.Counts.Unread != 1 || all.Counts.Trees != 2 || all.Counts.History != 1 {
		t.Fatalf("unexpected forest counts: %+v", all.Counts)
	}

	// Scope=live excludes offline-1.
	liveOnly := sessiontree.ProjectForest(nil, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(liveOnly.Trees) != 4 {
		t.Fatalf("expected 4 live roots, got %d", len(liveOnly.Trees))
	}

	// Scope=trees returns only multi-node/persisted trees (cross-root, lead-1).
	treesOnly := sessiontree.ProjectForest(nil, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeTrees})
	if len(treesOnly.Trees) != 2 {
		t.Fatalf("expected 2 tree roots, got %d", len(treesOnly.Trees))
	}

	// Query matches descendant worker_name ("review-gwconfig") and returns its root tree.
	searched := sessiontree.ProjectForest(nil, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeAll, Query: "review-gwconfig"})
	if len(searched.Trees) != 1 || searched.Trees[0].Node.SessionID != "lead-1" {
		t.Fatalf("expected query to match lead-1 via descendant, got %+v", searched.Trees)
	}
}

func TestProjectKanbanDirectoryContextWorkLocationAncestorsAndTodoMatches(t *testing.T) {
	dirs := []proto.SessionDirectory{
		{MachineID: "macbook", Path: "/repo/main", Role: proto.SessionDirPrimary, Label: "Main"},
		{MachineID: "macbook", Path: "/repo/docs", Role: proto.SessionDirSecondary, Label: "Docs"},
	}
	persisted := []proto.SessionTreeNode{
		{
			MachineID:     "macbook",
			SessionID:     "root-1",
			RootMachineID: "macbook",
			RootSessionID: "root-1",
			Depth:         0,
			Kind:          proto.SessionTreeKindProject,
			Title:         "Root Project",
			Directories:   dirs,
			DefaultPool:   "coding-pool",
			State:         proto.SessionTreeStateActive,
			Workspace:     proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo/main"},
		},
		{
			MachineID:       "macbook",
			SessionID:       "issue-1",
			ParentMachineID: "macbook",
			ParentSessionID: "root-1",
			RootMachineID:   "macbook",
			RootSessionID:   "root-1",
			Depth:           1,
			Kind:            proto.SessionTreeKindIssue,
			Title:           "Docs Issue",
			TodoID:          "todo_42",
			State:           proto.SessionTreeStateNeedsYou,
			Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo/docs/guide"},
		},
		{
			MachineID:       "macbook",
			SessionID:       "worker-1",
			ParentMachineID: "macbook",
			ParentSessionID: "issue-1",
			RootMachineID:   "macbook",
			RootSessionID:   "root-1",
			Depth:           2,
			Kind:            proto.SessionTreeKindSession,
			Title:           "Scratch Worker",
			State:           proto.SessionTreeStateCompleted,
			Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/tmp/wt-1", BaseCWD: "/repo/main"},
		},
		{
			MachineID:       "macbook",
			SessionID:       "worker-none",
			ParentMachineID: "macbook",
			ParentSessionID: "root-1",
			RootMachineID:   "macbook",
			RootSessionID:   "root-1",
			Depth:           1,
			Kind:            proto.SessionTreeKindSession,
			Title:           "No Dir Worker",
			State:           proto.SessionTreeStateWaiting,
			Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
		},
		{
			MachineID:       "macbook",
			SessionID:       "worker-custom",
			ParentMachineID: "macbook",
			ParentSessionID: "root-1",
			RootMachineID:   "macbook",
			RootSessionID:   "root-1",
			Depth:           1,
			Kind:            proto.SessionTreeKindSession,
			Title:           "Custom Worker",
			State:           proto.SessionTreeStateCanceled,
			Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/other/scratch"},
		},
	}

	sub, err := sessiontree.ProjectSubtree(persisted, nil, sessiontree.NodeKey{MachineID: "macbook", SessionID: "worker-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.Ancestors) != 3 || sub.Ancestors[0].SessionID != "root-1" || sub.Ancestors[1].SessionID != "issue-1" || sub.Ancestors[2].SessionID != "worker-1" {
		t.Fatalf("unexpected ancestors: %+v", sub.Ancestors)
	}
	if sub.Projection == nil {
		t.Fatal("missing projection")
	}
	if sub.Projection.KanbanColumn != proto.SessionKanbanDone {
		t.Fatalf("expected worker-1 kanban_column=done, got %q", sub.Projection.KanbanColumn)
	}
	if sub.Projection.EffectiveDefaultPool != "coding-pool" || len(sub.Projection.EffectiveDirectories) != 2 || sub.Projection.DirectoryOwner != proto.SessionEntityRef("macbook", "root-1") {
		t.Fatalf("unexpected inherited dir context: %+v", sub.Projection)
	}
	if sub.Projection.WorkLocation == nil || sub.Projection.WorkLocation.Kind != proto.SessionWorkLocationPrimary || sub.Projection.WorkLocation.Label != "Main" {
		t.Fatalf("expected primary work location via base_cwd, got %+v", sub.Projection.WorkLocation)
	}

	// Verify secondary / none / custom work locations and Kanban columns.
	forest := sessiontree.ProjectForest(persisted, nil, proto.SessionTreeQuery{Scope: sessiontree.ScopeAll})
	byID := map[string]proto.SessionTreeView{}
	var walk func(proto.SessionTreeView)
	walk = func(v proto.SessionTreeView) {
		byID[v.Node.SessionID] = v
		for _, c := range v.Children {
			walk(c)
		}
	}
	for _, tr := range forest.Trees {
		walk(tr)
	}
	if byID["issue-1"].Projection.KanbanColumn != proto.SessionKanbanInReview {
		t.Fatalf("needs_you must map to in_review, got %q", byID["issue-1"].Projection.KanbanColumn)
	}
	if byID["issue-1"].Projection.WorkLocation.Kind != proto.SessionWorkLocationSecondary || byID["issue-1"].Projection.WorkLocation.Label != "Docs" {
		t.Fatalf("unexpected issue-1 work location: %+v", byID["issue-1"].Projection.WorkLocation)
	}
	if byID["worker-none"].Projection.KanbanColumn != proto.SessionKanbanWaiting || byID["worker-none"].Projection.WorkLocation.Kind != proto.SessionWorkLocationNone {
		t.Fatalf("unexpected worker-none projection: %+v", byID["worker-none"].Projection)
	}
	if byID["worker-custom"].Projection.KanbanColumn != proto.SessionKanbanDone || byID["worker-custom"].Projection.WorkLocation.Kind != proto.SessionWorkLocationCustom {
		t.Fatalf("unexpected worker-custom projection: %+v", byID["worker-custom"].Projection)
	}

	// Verify ProjectTodoMatches returns root + full ancestors + projection without loading the whole forest.
	todoResp := sessiontree.ProjectTodoMatches(persisted, nil, "todo_42")
	if len(todoResp.Nodes) != 1 || len(todoResp.Matches) != 1 {
		t.Fatalf("unexpected todo matches: %+v", todoResp)
	}
	m := todoResp.Matches[0]
	if m.Node.SessionID != "issue-1" || m.Root.SessionID != "root-1" || len(m.Ancestors) != 2 || m.Projection == nil || m.Projection.KanbanColumn != proto.SessionKanbanInReview {
		t.Fatalf("unexpected todo match detail: %+v", m)
	}
}

func TestProjectForestExcludesArchivedSessionsFromLiveScope(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	persisted := []proto.SessionTreeNode{
		{
			MachineID: "devbox", SessionID: "persisted-archived",
			RootMachineID: "devbox", RootSessionID: "persisted-archived",
			Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
			Title: "Archived persisted tree", UpdatedAt: now,
		},
	}
	live := []proto.Session{
		{MachineID: "devbox", SessionID: "active-1", Status: "working", State: "working", Title: "Active 1", UpdatedAt: now},
		{MachineID: "devbox", SessionID: "archived-1", Status: "idle", State: "idle", Archived: true, Title: "Archived 1", UpdatedAt: now},
		{MachineID: "devbox", SessionID: "persisted-archived", Status: "idle", State: "idle", Archived: true, Title: "Archived persisted tree", UpdatedAt: now},
	}

	liveResp := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(liveResp.Trees) != 1 || liveResp.Trees[0].Node.SessionID != "active-1" {
		t.Fatalf("expected only active-1 in ScopeLive, got %+v", liveResp.Trees)
	}

	allResp := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeAll})
	ids := map[string]bool{}
	for _, tr := range allResp.Trees {
		ids[tr.Node.SessionID] = true
	}
	if !ids["active-1"] || !ids["persisted-archived"] || ids["archived-1"] {
		t.Fatalf("unexpected ScopeAll tree ids: %+v", ids)
	}
}

func TestProjectForestObservedSessionPrefersLiveTitleOverStalePersistedTitle(t *testing.T) {
	now := time.Date(2026, 12, 4, 14, 30, 0, 0, time.UTC)
	root := proto.SessionTreeNode{
		MachineID: "local", SessionID: "pn_proj1",
		RootMachineID: "local", RootSessionID: "pn_proj1",
		Kind: proto.SessionTreeKindProject, State: proto.SessionTreeStateActive,
		Title: "Core Project", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now,
	}

	// PlanObservedSession must not persist a raw shell prompt title.
	planned, err := sessiontree.PlanObservedSession(root, proto.Session{
		MachineID: "local", SessionID: "agy-herdr-core-t1",
		Title: "alice@devbox: /work/app", Cwd: "/work/app", UpdatedAt: now,
	}, now)
	if err != nil {
		t.Fatalf("PlanObservedSession: %v", err)
	}
	if planned.Title != "" {
		t.Fatalf("PlanObservedSession kept shell prompt title %q, want empty", planned.Title)
	}

	persisted := []proto.SessionTreeNode{
		root,
		{
			MachineID: "local", SessionID: "agy-herdr-core-t2",
			ParentMachineID: "local", ParentSessionID: "pn_proj1",
			RootMachineID: "local", RootSessionID: "pn_proj1",
			Depth: 1, Observed: true, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
			Title: "alice@devbox: /work/app", UpdatedAt: now,
		},
		{
			MachineID: "local", SessionID: "agy-herdr-core-t3",
			ParentMachineID: "local", ParentSessionID: "pn_proj1",
			RootMachineID: "local", RootSessionID: "pn_proj1",
			Depth: 1, Observed: true, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
			Title: "worktree-a", UpdatedAt: now,
		},
		{
			MachineID: "local", SessionID: "agy-herdr-core-t4",
			ParentMachineID: "local", ParentSessionID: "pn_proj1",
			RootMachineID: "local", RootSessionID: "pn_proj1",
			Depth: 1, Observed: true, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
			Title: "alice@devbox: /work/app", UpdatedAt: now,
		},
	}
	live := []proto.Session{
		{MachineID: "local", SessionID: "pn_proj1", Status: "idle", State: "idle", Title: "Runtime title", UpdatedAt: now},
		{MachineID: "local", SessionID: "agy-herdr-core-t2", Status: "working", State: "working", Agent: "agy", Title: "Fix agy title projection", UpdatedAt: now},
		{MachineID: "local", SessionID: "agy-herdr-core-t3", Status: "working", State: "working", Agent: "agy", Title: "Port assistant base", UpdatedAt: now},
		{
			MachineID: "local", SessionID: "agy-herdr-core-t4", Status: "working", State: "working", Agent: "agy",
			Title: "alice@devbox: /work/app", SpaceKind: "herdr-core", TabID: "tab-4", SlotName: "5", UpdatedAt: now,
		},
	}

	resp := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(resp.Trees) != 1 {
		t.Fatalf("expected 1 root tree, got %d", len(resp.Trees))
	}
	projTree := resp.Trees[0]
	if projTree.Projection.Title != "Core Project" {
		t.Fatalf("project node title = %q, want %q", projTree.Projection.Title, "Core Project")
	}
	got := map[string]string{}
	for _, ch := range projTree.Children {
		got[ch.Node.SessionID] = ch.Projection.Title
	}
	want := map[string]string{
		"agy-herdr-core-t2": "Fix agy title projection",
		"agy-herdr-core-t3": "Port assistant base",
		"agy-herdr-core-t4": "5",
	}
	for id, wantTitle := range want {
		if got[id] != wantTitle {
			t.Errorf("%s title = %q, want %q", id, got[id], wantTitle)
		}
	}
}

func TestEffectiveTreeStateAndArchivedKanbanColumn(t *testing.T) {
	// Observed session: reflects live state; offline -> completed; archived stays archived unless actively working.
	obs := proto.SessionTreeNode{MachineID: "local", SessionID: "obs-1", Depth: 1, Observed: true, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive}
	if got := sessiontree.EffectiveTreeState(obs, nil); got != proto.SessionTreeStateCompleted {
		t.Fatalf("offline observed node = %q, want completed", got)
	}
	if got := sessiontree.EffectiveTreeState(obs, &proto.Session{Status: proto.StatusIdle}); got != proto.SessionTreeStateWaiting {
		t.Fatalf("idle observed node = %q, want waiting", got)
	}
	if got := sessiontree.EffectiveTreeState(obs, &proto.Session{Status: proto.StatusWorking}); got != proto.SessionTreeStateActive {
		t.Fatalf("working observed node = %q, want active", got)
	}

	// Managed child session: clean idle -> waiting; dirty idle -> in_review; stuck clean shared_ro in_review or needs_you heals to waiting; archived -> archived column.
	child := proto.SessionTreeNode{
		MachineID: "local", SessionID: "child-1", Depth: 1, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	}
	if got := sessiontree.EffectiveTreeState(child, &proto.Session{Status: proto.StatusIdle}); got != proto.SessionTreeStateWaiting {
		t.Fatalf("clean idle managed child = %q, want waiting", got)
	}
	dirtyChild := child
	dirtyChild.Workspace = proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Dirty: true}
	if got := sessiontree.EffectiveTreeState(dirtyChild, &proto.Session{Status: proto.StatusIdle}); got != proto.SessionTreeStateInReview {
		t.Fatalf("dirty idle managed child = %q, want in_review", got)
	}
	stuckCleanReview := child
	stuckCleanReview.State = proto.SessionTreeStateInReview
	if got := sessiontree.EffectiveTreeState(stuckCleanReview, &proto.Session{Status: proto.StatusIdle}); got != proto.SessionTreeStateWaiting {
		t.Fatalf("clean shared_ro in_review child on idle session = %q, want waiting", got)
	}
	stuckNeedsYou := child
	stuckNeedsYou.State = proto.SessionTreeStateNeedsYou
	if got := sessiontree.EffectiveTreeState(stuckNeedsYou, &proto.Session{Status: proto.StatusIdle}); got != proto.SessionTreeStateWaiting {
		t.Fatalf("stale needs_you child on idle session = %q, want waiting", got)
	}
	child.Hibernated = true
	if got := sessiontree.EffectiveTreeState(child, nil); got != proto.SessionTreeStateWaiting {
		t.Fatalf("hibernated managed child = %q, want waiting", got)
	}
	child.State = proto.SessionTreeStateArchived
	if col := sessiontree.KanbanColumnForState(child.State); col != proto.SessionKanbanArchived {
		t.Fatalf("archived kanban column = %q, want archived", col)
	}

	// Unread child must not pull an idle parent into attention or auto-expand it.
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	idleParent := proto.Session{MachineID: "local", SessionID: "p-1", Status: proto.StatusIdle, State: "idle", UpdatedAt: now}
	unreadChild := proto.Session{MachineID: "local", SessionID: "c-1", ParentSessionID: "p-1", Status: "unread", State: "unread", LastText: "No BLOCKING findings.", UpdatedAt: now}
	f := sessiontree.ProjectForest(nil, []proto.Session{idleParent, unreadChild}, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(f.Trees) != 1 {
		t.Fatalf("expected 1 root, got %d", len(f.Trees))
	}
	if f.Trees[0].Projection.Bucket != proto.SessionBucketIdle || f.Trees[0].Projection.AutoExpand {
		t.Fatalf("unread child must keep idle parent in idle bucket without auto_expand: %+v", f.Trees[0].Projection)
	}
	if f.Counts.Attention != 0 || f.Counts.Unread != 1 {
		t.Fatalf("unexpected counts for idle parent + unread child: %+v", f.Counts)
	}

	// Blocked subagent whose parent moved to asking_parent_session_id stays attached under its parent.
	blockedChild := proto.Session{MachineID: "local", SessionID: "c-blocked", Status: proto.StatusBlocked, State: "needs_you", UpdatedAt: now}
	blockedChild.SetAskingParentSessionID("p-1")
	fb := sessiontree.ProjectForest(nil, []proto.Session{idleParent, blockedChild}, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(fb.Trees) != 1 || len(fb.Trees[0].Children) != 1 || fb.Trees[0].Children[0].Node.SessionID != "c-blocked" {
		t.Fatalf("blocked subagent with asking_parent_session_id should attach under parent: %+v", fb.Trees)
	}
}

func TestProjectForestLivePrunesDormantChildrenAndCountsActiveOnly(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	t.Cleanup(sessiontree.SetProjectionClockForTest(now))
	persisted := []proto.SessionTreeNode{
		{
			MachineID: "devbox", SessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
			Title: "Lead", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now,
		},
		{
			MachineID: "devbox", SessionID: "child-active",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateActive,
			Title: "Active worker", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now,
		},
		{
			MachineID: "devbox", SessionID: "child-done",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateCompleted,
			Title: "Completed worker", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now.Add(-25 * time.Hour),
		},
		{
			MachineID: "devbox", SessionID: "child-hibernated",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateWaiting,
			Hibernated: true, Title: "Hibernated worker", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now.Add(-48 * time.Hour),
		},
		{
			MachineID: "devbox", SessionID: "child-archived",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindSession, State: proto.SessionTreeStateArchived,
			Title: "Archived worker", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now.Add(-3 * time.Hour),
		},
	}
	live := []proto.Session{
		{MachineID: "devbox", SessionID: "root-1", Status: "working", State: "working", Title: "Lead", UpdatedAt: now},
		{MachineID: "devbox", SessionID: "child-active", Status: "working", State: "working", Title: "Active worker", UpdatedAt: now},
	}

	// Default ScopeLive prunes dormant children and keeps Rollup.Total active-only.
	liveResp := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{Scope: sessiontree.ScopeLive})
	if len(liveResp.Trees) != 1 {
		t.Fatalf("expected 1 live root, got %d", len(liveResp.Trees))
	}
	root := liveResp.Trees[0]
	if len(root.Children) != 1 || root.Children[0].Node.SessionID != "child-active" {
		t.Fatalf("expected only child-active under live root, got %+v", root.Children)
	}
	if root.Rollup.Total != 2 {
		t.Fatalf("expected active-only rollup.Total=2 (root + active child), got %d", root.Rollup.Total)
	}
	if root.Projection == nil || root.Projection.DormantChildren != 3 {
		t.Fatalf("expected dormant_children=3, got %+v", root.Projection)
	}

	// Explicit include_dormant=true restores all dormant children.
	incTrue := true
	fullResp := sessiontree.ProjectForest(persisted, live, proto.SessionTreeQuery{
		Scope:          sessiontree.ScopeLive,
		IncludeDormant: &incTrue,
	})
	if len(fullResp.Trees) != 1 || len(fullResp.Trees[0].Children) != 4 {
		t.Fatalf("expected all 4 children when include_dormant=true, got %+v", fullResp.Trees)
	}
}

func TestProjectSubtreeAndTodoMatchesIncludeDormant(t *testing.T) {
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	t.Cleanup(sessiontree.SetProjectionClockForTest(now))
	persisted := []proto.SessionTreeNode{
		{
			MachineID: "devbox", SessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Kind: proto.SessionTreeKindProject, State: proto.SessionTreeStateActive,
			Title: "Project", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now,
		},
		{
			MachineID: "devbox", SessionID: "issue-active",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindIssue, State: proto.SessionTreeStateActive,
			TodoID: "todo_100", Title: "Active issue", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now,
		},
		{
			MachineID: "devbox", SessionID: "issue-done",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindIssue, State: proto.SessionTreeStateCompleted,
			TodoID: "todo_100", Title: "Done issue", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now.Add(-30 * time.Hour),
		},
		{
			MachineID: "devbox", SessionID: "issue-canceled",
			ParentMachineID: "devbox", ParentSessionID: "root-1",
			RootMachineID: "devbox", RootSessionID: "root-1",
			Depth: 1, Kind: proto.SessionTreeKindIssue, State: proto.SessionTreeStateCanceled,
			TodoID: "todo_100", Title: "Canceled issue", Policy: sessiontree.DefaultRootPolicy(), UpdatedAt: now.Add(-72 * time.Hour),
		},
	}
	live := []proto.Session{
		{MachineID: "devbox", SessionID: "issue-active", Status: "working", State: "working", Title: "Active issue", UpdatedAt: now},
	}

	// Subtree with includeDormant=false prunes dormant children and records dormant_children.
	subActive, err := sessiontree.ProjectSubtreeWithOptions(persisted, live, sessiontree.NodeKey{MachineID: "devbox", SessionID: "root-1"}, false)
	if err != nil {
		t.Fatalf("ProjectSubtreeWithOptions(false): %v", err)
	}
	if len(subActive.Children) != 1 || subActive.Children[0].Node.SessionID != "issue-active" {
		t.Fatalf("expected 1 active child, got %+v", subActive.Children)
	}
	if subActive.Projection == nil || subActive.Projection.DormantChildren != 2 {
		t.Fatalf("expected dormant_children=2, got %+v", subActive.Projection)
	}

	// TodoMatches with includeDormant=false returns only active match but reports both counts.
	todoActive := sessiontree.ProjectTodoMatchesWithOptions(persisted, live, "todo_100", false)
	if len(todoActive.Matches) != 1 || todoActive.Matches[0].Node.SessionID != "issue-active" {
		t.Fatalf("expected 1 active todo match, got %+v", todoActive.Matches)
	}
	if todoActive.ActiveCount != 1 || todoActive.DormantCount != 2 {
		t.Fatalf("expected active=1 dormant=2, got active=%d dormant=%d", todoActive.ActiveCount, todoActive.DormantCount)
	}

	// TodoMatches with includeDormant=true returns all 3 matches with the same counts.
	todoAll := sessiontree.ProjectTodoMatchesWithOptions(persisted, live, "todo_100", true)
	if len(todoAll.Matches) != 3 || todoAll.ActiveCount != 1 || todoAll.DormantCount != 2 {
		t.Fatalf("expected 3 total matches (active=1 dormant=2), got %+v", todoAll)
	}
}
