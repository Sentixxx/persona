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
	if leadTree.Rollup.Working != 1 || leadTree.Rollup.Unread != 1 || leadTree.Rollup.Idle != 1 || leadTree.Rollup.Attention != 1 {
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
	if w.Projection.WorkerName != "build-gw-config" || w.Projection.Activity != "Running tests" || !w.Projection.AutoExpand {
		t.Fatalf("unexpected worker projection: %+v", w.Projection)
	}
	if len(w.Children) != 1 || w.Children[0].Node.SessionID != "review-1" || w.Children[0].Node.Depth != 2 {
		t.Fatalf("expected review-1 at depth 2 under worker-1, got %+v", w.Children)
	}
	rev := w.Children[0]
	if rev.Projection.OwnStatus != proto.SessionStatusUnread || rev.Projection.WorkerName != "review-gwconfig" || rev.Projection.Preview != "LGTM with 1 nit" {
		t.Fatalf("unexpected reviewer projection: %+v", rev.Projection)
	}

	// Verify forest-wide counts.
	if all.Counts.Total != 5 || all.Counts.Active != 4 || all.Counts.Running != 1 || all.Counts.Attention != 3 || all.Counts.Trees != 2 || all.Counts.History != 1 {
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
