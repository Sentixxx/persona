package nodegraph

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/clock/clocktest"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type failingReader struct {
	Reader
	getNodeErr  error
	listConnErr error
}

func (f failingReader) GetNode(ctx context.Context, id nodegraphwire.NodeID) (*nodegraphwire.Node, error) {
	if f.getNodeErr != nil {
		return nil, f.getNodeErr
	}
	return f.Reader.GetNode(ctx, id)
}

func (f failingReader) ListConnections(ctx context.Context, filter nodegraphwire.ConnFilter) ([]nodegraphwire.Connection, error) {
	if f.listConnErr != nil {
		return nil, f.listConnErr
	}
	return f.Reader.ListConnections(ctx, filter)
}

func putSessionNode(t *testing.T, ctx context.Context, g Port, n proto.SessionTreeNode) {
	t.Helper()
	if _, err := g.UpsertNode(ctx, GraphNodeFromSessionTreeNode(n, false)); err != nil {
		t.Fatal(err)
	}
	if n.ParentSessionID != "" {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(n.MachineID, n.SessionID),
			Dst:    nodegraphwire.SessionNodeID(n.ParentMachineID, n.ParentSessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if wt, wsConn, ok := WorktreeNodeFromSession(n); ok {
		if _, err := g.UpsertNode(ctx, wt); err != nil {
			t.Fatal(err)
		}
		if _, err := g.PutConnection(ctx, wsConn); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCanOutboundWrite(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	g := NewMemGraphWithClock(clocktest.Fixed(now))

	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "root", RootMachineID: "box", RootSessionID: "root", Depth: 0,
		Policy: proto.SessionTreePolicy{AllowOutbound: true, AllowWrite: true, MaxDepth: 4}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "mid", ParentMachineID: "box", ParentSessionID: "root", RootMachineID: "box", RootSessionID: "root", Depth: 1,
		Policy: proto.SessionTreePolicy{AllowOutbound: false, AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})
	// Forged AllowOutbound=true on leaf must still be blocked by mid.
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "leaf", ParentMachineID: "box", ParentSessionID: "mid", RootMachineID: "box", RootSessionID: "root", Depth: 2,
		ResumeHandle: "leaf-handle",
		Policy:       proto.SessionTreePolicy{AllowOutbound: true, AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})

	// Ungoverned session passes.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "standalone"), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite); err != nil || !dec.Allowed {
		t.Fatalf("ungoverned Can = (%+v, %v)", dec, err)
	}
	// Root passes.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "root"), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite); err != nil || !dec.Allowed {
		t.Fatalf("root Can = (%+v, %v)", dec, err)
	}
	// Leaf and its resume handle are blocked by mid.
	for _, sid := range []string{"leaf", "leaf-handle"} {
		dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", sid), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite)
		if err != nil || dec.Allowed || dec.Blocker == nil || *dec.Blocker != nodegraphwire.SessionNodeID("box", "mid") {
			t.Fatalf("%s Can = (%+v, %v), want blocker box/mid", sid, dec, err)
		}
	}

	// Project fallback ("assistant" machine) resolves parent project node.
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "assistant", SessionID: "pn_alpha", RootMachineID: "box", RootSessionID: "root", Depth: 0,
		Kind: proto.SessionTreeKindProject, Policy: proto.SessionTreePolicy{AllowOutbound: false}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "worker", ParentMachineID: "box", ParentSessionID: "pn_alpha", RootMachineID: "box", RootSessionID: "root", Depth: 1,
		Policy: proto.SessionTreePolicy{AllowOutbound: true}, CreatedAt: now, UpdatedAt: now,
	})
	dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "worker"), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite)
	if err != nil || dec.Allowed || dec.Blocker == nil || *dec.Blocker != nodegraphwire.SessionNodeID("box", "pn_alpha") {
		t.Fatalf("project fallback Can = (%+v, %v), want blocker box/pn_alpha", dec, err)
	}

	// Missing parent fails closed as unverified.
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "orphan", ParentMachineID: "box", ParentSessionID: "missing", RootMachineID: "box", RootSessionID: "root", Depth: 1,
		Policy: proto.SessionTreePolicy{AllowOutbound: true}, CreatedAt: now, UpdatedAt: now,
	})
	dec, err = g.Can(ctx, nodegraphwire.SessionNodeID("box", "orphan"), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite)
	if err != nil || dec.Allowed || dec.Reason != "unverified" {
		t.Fatalf("orphan Can = (%+v, %v), want unverified", dec, err)
	}

	// Cycle fails closed as unverified.
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "cyc-a", ParentMachineID: "box", ParentSessionID: "cyc-b", Depth: 1,
		Policy: proto.SessionTreePolicy{AllowOutbound: true}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "cyc-b", ParentMachineID: "box", ParentSessionID: "cyc-a", Depth: 1,
		Policy: proto.SessionTreePolicy{AllowOutbound: true}, CreatedAt: now, UpdatedAt: now,
	})
	dec, err = g.Can(ctx, nodegraphwire.SessionNodeID("box", "cyc-a"), nodegraphwire.ExternalNodeID(), nodegraphwire.ActionOutboundWrite)
	if err != nil || dec.Allowed || dec.Reason != "unverified" {
		t.Fatalf("cycle Can = (%+v, %v), want unverified", dec, err)
	}

	// Store error fails closed as unverified.
	dec, err = evaluateOutboundWrite(ctx, failingReader{Reader: g, getNodeErr: errors.New("boom")}, nodegraphwire.SessionNodeID("box", "root"), nodegraphwire.ExternalNodeID())
	if err != nil || dec.Allowed || dec.Reason != "unverified" {
		t.Fatalf("store error = (%+v, %v), want unverified", dec, err)
	}
}

func TestCanWorkspaceWrite(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	g := NewMemGraphWithClock(clocktest.Fixed(now))

	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 0,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true, MaxDepth: 3}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-rw", ParentMachineID: "box", ParentSessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 1,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/c1", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-ro-ws", ParentMachineID: "box", ParentSessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 1,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "root-ro", RootMachineID: "box", RootSessionID: "root-ro", Depth: 0,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: false, MaxDepth: 3}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-escalated", ParentMachineID: "box", ParentSessionID: "root-ro", RootMachineID: "box", RootSessionID: "root-ro", Depth: 1,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/c2", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-autocommit", ParentMachineID: "box", ParentSessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 1,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/c3", BaseCWD: "/repo", AutoCommit: true},
		Policy:    proto.SessionTreePolicy{AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})

	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "root-rw"), nodegraphwire.WorktreeNodeID("box", "/repo"), nodegraphwire.ActionWorkspaceWrite); err != nil || !dec.Allowed {
		t.Fatalf("root-rw Can = (%+v, %v), want Allowed=true", dec, err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-rw"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/c1"), nodegraphwire.ActionWorkspaceWrite); err != nil || !dec.Allowed {
		t.Fatalf("child-rw Can = (%+v, %v), want Allowed=true", dec, err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-ro-ws"), nodegraphwire.WorktreeNodeID("box", "/repo"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "workspace_violation" {
		t.Fatalf("child-ro-ws Can = (%+v, %v), want workspace_violation", dec, err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-escalated"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/c2"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "write_not_allowed" {
		t.Fatalf("child-escalated Can = (%+v, %v), want write_not_allowed", dec, err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-autocommit"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/c3"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "auto_commit_forbidden" {
		t.Fatalf("child-autocommit Can = (%+v, %v), want auto_commit_forbidden", dec, err)
	}
}

func TestWorkspaceWriteCrossTargetAndReadOnlyConn(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	g := NewMemGraphWithClock(clocktest.Fixed(now))

	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 0,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO, Path: "/repo", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true, MaxDepth: 3}, CreatedAt: now, UpdatedAt: now,
	})
	// Child with isolated_worktree + AllowWrite=true, but its ConnWorkspace only grants PermRead.
	if _, err := g.UpsertNode(ctx, GraphNodeFromSessionTreeNode(proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-ro-conn", ParentMachineID: "box", ParentSessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 1,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/c1", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	}, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "child-ro-conn"),
		Dst:    nodegraphwire.SessionNodeID("box", "root-rw"),
		Kind:   nodegraphwire.ConnParent,
		Source: nodegraphwire.SourceRuntime,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "child-ro-conn"),
		Dst:    nodegraphwire.WorktreeNodeID("box", "/repo/.wt/c1"),
		Kind:   nodegraphwire.ConnWorkspace,
		Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead},
		Source: nodegraphwire.SourceRuntime,
		Meta:   MarshalWorkspaceMeta(proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/c1", BaseCWD: "/repo"}),
	}); err != nil {
		t.Fatal(err)
	}

	// Unbound / cross-target dst must NOT bypass ConnWorkspace authorization.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-ro-conn"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/unrelated"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "workspace_violation" {
		t.Fatalf("cross-target Can = (%+v, %v), want workspace_violation", dec, err)
	}
	// Read-only ConnWorkspace target must be denied.
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-ro-conn"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/c1"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "workspace_violation" {
		t.Fatalf("ro-conn Can = (%+v, %v), want workspace_violation", dec, err)
	}

	// Even when child has PermWrite for /repo/.wt/c2, unrelated target must be rejected.
	putSessionNode(t, ctx, g, proto.SessionTreeNode{
		MachineID: "box", SessionID: "child-rw", ParentMachineID: "box", ParentSessionID: "root-rw", RootMachineID: "box", RootSessionID: "root-rw", Depth: 1,
		Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeIsolatedWorktree, Path: "/repo/.wt/c2", BaseCWD: "/repo"},
		Policy:    proto.SessionTreePolicy{AllowWrite: true}, CreatedAt: now, UpdatedAt: now,
	})
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-rw"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/unrelated"), nodegraphwire.ActionWorkspaceWrite); err != nil || dec.Allowed || dec.Code != "workspace_violation" {
		t.Fatalf("child-rw cross-target Can = (%+v, %v), want workspace_violation", dec, err)
	}
	if dec, err := g.Can(ctx, nodegraphwire.SessionNodeID("box", "child-rw"), nodegraphwire.WorktreeNodeID("box", "/repo/.wt/c2"), nodegraphwire.ActionWorkspaceWrite); err != nil || !dec.Allowed {
		t.Fatalf("child-rw own worktree Can = (%+v, %v), want Allowed=true", dec, err)
	}
}

type countConstraint struct {
	calls *int
}

func (countConstraint) Kinds() []nodegraphwire.ConnectionKind {
	return []nodegraphwire.ConnectionKind{nodegraphwire.ConnParent}
}

func (c countConstraint) ValidatePut(context.Context, Reader, nodegraphwire.Connection) error {
	*c.calls++
	return nil
}

func (countConstraint) ValidateRemove(context.Context, Reader, nodegraphwire.Connection) error {
	return nil
}

func TestMemGraphRegisterConstraintDeduplication(t *testing.T) {
	ctx := t.Context()
	g := NewMemGraph()
	calls := 0
	g.RegisterConstraint(countConstraint{calls: &calls})
	g.RegisterConstraint(countConstraint{calls: &calls})
	g.RegisterConstraint(countConstraint{calls: &calls})

	if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
		Src:    nodegraphwire.SessionNodeID("box", "a"),
		Dst:    nodegraphwire.SessionNodeID("box", "b"),
		Kind:   nodegraphwire.ConnParent,
		Source: nodegraphwire.SourceRuntime,
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("constraint invoked %d times after duplicate registration, want 1", calls)
	}
}

func TestMemExpiredWorkspaceGrantAndMinEpoch(t *testing.T) {
	ctx := t.Context()
	start := time.Unix(1700000000, 0).UTC()
	clk := clocktest.NewFake(start)
	g := NewMemGraphWithClock(clk)
	src := nodegraphwire.SessionNodeID("box", "session")
	dst := nodegraphwire.WorktreeNodeID("box", "/work")
	expires := start.Add(time.Minute)
	wantExpiry := expires
	r := mustKernelCommit(t, g, CommitRequest{
		PutNodes: []Node{{ID: src, Labels: map[string]string{"allow_write": "true"}}},
		PutEdges: []Connection{{Src: src, Dst: dst, Kind: nodegraphwire.ConnWorkspace, Epoch: 2,
			ExpiresAt: expires, Perms: []Perm{nodegraphwire.PermWrite}}},
	})
	expires = start
	rows, err := g.ListConnections(ctx, ConnFilter{MinEpoch: 2})
	if err != nil || len(rows) != 1 || !rows[0].ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("live edges = %+v, %v", rows, err)
	}
	rows[0].ExpiresAt = start
	d, err := g.Can(ctx, src, dst, nodegraphwire.ActionWorkspaceWrite)
	if err != nil || !d.Allowed {
		t.Fatalf("live workspace grant = %+v, %v", d, err)
	}
	clk.Advance(time.Minute)
	d, err = g.Can(ctx, src, dst, nodegraphwire.ActionWorkspaceWrite)
	if err != nil || d.Allowed {
		t.Fatalf("expired workspace grant = %+v, %v", d, err)
	}
	for _, tc := range []struct {
		filter ConnFilter
		want   int
	}{
		{ConnFilter{}, 0},
		{ConnFilter{IncludeExpired: true, MinEpoch: 2}, 1},
		{ConnFilter{IncludeExpired: true, MinEpoch: 3}, 0},
	} {
		rows, err := g.ListConnections(ctx, tc.filter)
		if err != nil || len(rows) != tc.want {
			t.Fatalf("ListConnections(%+v) = %+v, %v", tc.filter, rows, err)
		}
	}
	// Older writers omit the epoch, even when updating a versioned edge.
	saved, err := g.PutConnection(ctx, Connection{ID: r.Edges[0].ID, Src: src, Dst: dst, Kind: nodegraphwire.ConnWorkspace})
	if err != nil || saved.Epoch != 2 || !saved.ExpiresAt.IsZero() {
		t.Fatalf("legacy edge update = %+v, %v", saved, err)
	}
}
