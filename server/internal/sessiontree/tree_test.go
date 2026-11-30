package sessiontree_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestThreeTierArbitraryTreeAndRollup(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	// Depth 0: Project-level root session
	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: "devbox",
		SessionID: "proj-1",
		Kind:      proto.SessionTreeKindProject,
		Title:     "Persona Core Bootstrap",
		Workspace: proto.SessionWorkspaceBinding{
			Mode: proto.WorkspaceModeSharedRO,
			Path: "/repo/persona-core",
		},
	}, now)
	if err != nil {
		t.Fatalf("ValidateRoot: %v", err)
	}
	if root.Depth != 0 || root.Policy.MaxDepth != sessiontree.DefaultMaxDepth {
		t.Fatalf("unexpected root: %+v", root)
	}

	nodes := []proto.SessionTreeNode{root}

	// Depth 1: Issue session (can delegate write workers)
	issue, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "devbox",
		ParentSessionID: "proj-1",
		SessionID:       "issue-1",
		Kind:            proto.SessionTreeKindIssue,
		Title:           "Hierarchical Session Tree",
		Workspace: proto.SessionWorkspaceBinding{
			Mode:   proto.WorkspaceModeIsolatedWorktree,
			Path:   "/wt/issue-1",
			Branch: "feat/issue-1",
		},
		Policy: &proto.SessionTreePolicy{
			MaxDepth:          3,
			MaxActiveChildren: 3,
			AllowWrite:        true,
		},
	}, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("spawn issue: %v", err)
	}
	nodes = append(nodes, issue)

	// Depth 2: Coding worker with isolated worktree (uncommitted, in_review)
	worker, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "devbox",
		ParentSessionID: "issue-1",
		SessionID:       "worker-1",
		Title:           "Implement tree store",
		Workspace: proto.SessionWorkspaceBinding{
			Mode:   proto.WorkspaceModeIsolatedWorktree,
			Path:   "/wt/worker-1",
			Branch: "feat/worker-1",
			Dirty:  true,
		},
		Policy: &proto.SessionTreePolicy{
			AllowWrite: true,
		},
	}, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("spawn worker: %v", err)
	}
	if worker.Depth != 2 || worker.Workspace.AutoCommit {
		t.Fatalf("unexpected worker: %+v", worker)
	}
	worker.State = proto.SessionTreeStateInReview
	nodes = append(nodes, worker)

	// Depth 2: Read-only reviewer shares workspace without worktree
	reviewer, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "devbox",
		ParentSessionID: "issue-1",
		SessionID:       "reviewer-1",
		Title:           "Review worker-1 diff",
		Workspace: proto.SessionWorkspaceBinding{
			Mode: proto.WorkspaceModeSharedRO,
			Path: "/wt/worker-1",
		},
	}, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("spawn reviewer: %v", err)
	}
	if reviewer.Policy.AllowWrite || reviewer.Workspace.Mode != proto.WorkspaceModeSharedRO {
		t.Fatalf("reviewer should be shared_ro read-only: %+v", reviewer)
	}
	nodes = append(nodes, reviewer)

	view, err := sessiontree.BuildSubtree(nodes, sessiontree.NodeKey{MachineID: "devbox", SessionID: "proj-1"})
	if err != nil {
		t.Fatalf("BuildSubtree: %v", err)
	}
	if view.Rollup.Total != 4 || view.Rollup.Projects != 1 || view.Rollup.Issues != 1 {
		t.Fatalf("unexpected rollup totals: %+v", view.Rollup)
	}
	if view.Rollup.InReview != 1 || view.Rollup.Active != 3 || view.Rollup.MaxDepth != 2 {
		t.Fatalf("unexpected rollup states: %+v", view.Rollup)
	}
	if view.Rollup.IsolatedWorktrees != 2 || view.Rollup.DirtyWorktrees != 1 {
		t.Fatalf("unexpected worktree rollup: %+v", view.Rollup)
	}
	if len(view.Children) != 1 || len(view.Children[0].Children) != 2 {
		t.Fatalf("unexpected tree shape: %+v", view)
	}
}

func TestCapabilityGatesEnforced(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	root, err := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: "m1",
		SessionID: "r1",
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo"},
		Policy: &proto.SessionTreePolicy{
			MaxDepth:          1,
			MaxActiveChildren: 1,
			MaxTreeActive:     3,
			AllowWrite:        true,
			AllowOutbound:     false,
		},
	}, now)
	if err != nil {
		t.Fatalf("ValidateRoot: %v", err)
	}
	nodes := []proto.SessionTreeNode{root}

	// AutoCommit is strictly forbidden.
	_, err = sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "r1",
		SessionID:       "bad-autocommit",
		Workspace: proto.SessionWorkspaceBinding{
			Mode:       proto.WorkspaceModeIsolatedWorktree,
			AutoCommit: true,
		},
		Policy: &proto.SessionTreePolicy{AllowWrite: true},
	}, now)
	if !errors.Is(err, sessiontree.ErrAutoCommitForbidden) {
		t.Fatalf("want ErrAutoCommitForbidden, got %v", err)
	}

	// Write-enabled child must use isolated_worktree, never shared_ro.
	_, err = sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "r1",
		SessionID:       "bad-shared-write",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo"},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true},
	}, now)
	if !errors.Is(err, sessiontree.ErrWorkspaceViolation) {
		t.Fatalf("want ErrWorkspaceViolation, got %v", err)
	}

	// Cannot escalate AllowOutbound when parent has AllowOutbound=false.
	_, err = sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "r1",
		SessionID:       "bad-outbound",
		Policy:          &proto.SessionTreePolicy{AllowOutbound: true},
	}, now)
	if !errors.Is(err, sessiontree.ErrPolicyEscalation) {
		t.Fatalf("want ErrPolicyEscalation, got %v", err)
	}

	// Valid read-only child succeeds and occupies the 1 direct active slot.
	c1, err := sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "r1",
		SessionID:       "c1",
	}, now)
	if err != nil {
		t.Fatalf("spawn c1: %v", err)
	}
	nodes = append(nodes, c1)

	// Concurrency cap blocks second active sibling.
	_, err = sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "r1",
		SessionID:       "c2",
	}, now)
	if !errors.Is(err, sessiontree.ErrConcurrencyExceeded) {
		t.Fatalf("want ErrConcurrencyExceeded, got %v", err)
	}

	// Depth cap blocks grandchild beyond max_depth=1.
	_, err = sessiontree.ValidateSpawn(nodes, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "c1",
		SessionID:       "gc1",
	}, now)
	if !errors.Is(err, sessiontree.ErrMaxDepthExceeded) {
		t.Fatalf("want ErrMaxDepthExceeded, got %v", err)
	}

	// Read-only parent c1 cannot grant write even if depth allowed it.
	c1AllowDepth := c1
	c1AllowDepth.Policy.MaxDepth = 3
	_, err = sessiontree.ValidateSpawn([]proto.SessionTreeNode{root, c1AllowDepth}, proto.SessionTreeSpawnRequest{
		ParentMachineID: "m1",
		ParentSessionID: "c1",
		SessionID:       "gc-write",
		Workspace:       proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree},
		Policy:          &proto.SessionTreePolicy{AllowWrite: true},
	}, now)
	if !errors.Is(err, sessiontree.ErrPolicyEscalation) {
		t.Fatalf("want ErrPolicyEscalation for read-only parent, got %v", err)
	}
}
