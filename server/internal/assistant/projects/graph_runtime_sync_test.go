package projects

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// dbClockRewritingGraph wraps MemGraph to simulate PostgreSQL's `updated_at = now()`
// and microsecond truncation on UpsertNode.
type dbClockRewritingGraph struct {
	*nodegraph.MemGraph
	step int64
}

func (g *dbClockRewritingGraph) UpsertNode(ctx context.Context, node nodegraphwire.Node) (nodegraphwire.Node, error) {
	g.step++
	dbTime := time.Date(2026, 12, 15, 12, 0, int(g.step), 0, time.UTC)
	if tn, ok := nodegraph.SessionTreeNodeFromGraphNode(node); ok {
		tn.UpdatedAt = dbTime
		isRoot := node.Labels["role"] == "project_root"
		node = nodegraph.GraphNodeFromSessionTreeNode(tn, isRoot)
	} else {
		node.UpdatedAt = dbTime
	}
	return g.MemGraph.UpsertNode(ctx, node)
}

func TestClaimGraphResumeThenPatchGraphRuntimeMatchesPersistedTimestamp(t *testing.T) {
	ctx := context.Background()
	g := &dbClockRewritingGraph{MemGraph: nodegraph.NewMemGraph()}

	rootKey := sessiontree.NodeKey{MachineID: "local", SessionID: "root-1"}
	root, err := registerGraphFilingNode(ctx, g, rootKey, false, true)
	if err != nil {
		t.Fatalf("register root: %v", err)
	}

	projNode := proto.SessionTreeNode{
		MachineID:       "local",
		SessionID:       "pn_test123",
		ParentMachineID: root.MachineID,
		ParentSessionID: root.SessionID,
		RootMachineID:   root.MachineID,
		RootSessionID:   root.SessionID,
		Depth:           1,
		Kind:            proto.SessionTreeKindProject,
		State:           proto.SessionTreeStateActive,
		Hibernated:      true,
		RuntimeMachine:  "remote-box",
		CreatedAt:       root.CreatedAt,
		UpdatedAt:       root.UpdatedAt,
	}
	savedProj, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(projNode, false))
	if err != nil {
		t.Fatalf("upsert project node: %v", err)
	}
	cur, ok := nodegraph.SessionTreeNodeFromGraphNode(savedProj)
	if !ok {
		t.Fatal("failed to decode saved project node")
	}

	claimed, err := claimGraphResume(ctx, g, cur, 16)
	if err != nil {
		t.Fatalf("claimGraphResume: %v", err)
	}
	if claimed.Hibernated || !claimed.Hibernating {
		t.Fatalf("unexpected claimed state: hibernated=%v hibernating=%v", claimed.Hibernated, claimed.Hibernating)
	}

	no := false
	handle := "agy-session-123"
	rm := wireids.MachineID("remote-box")
	zero := time.Time{}
	patched, err := patchGraphRuntime(ctx, g, proto.SessionTreeRuntimePatch{
		Machine:        claimed.MachineID,
		Session:        claimed.SessionID,
		Hibernating:    &no,
		ResumeHandle:   &handle,
		RuntimeMachine: &rm,
		HibernatedAt:   &zero,
	}, claimed.UpdatedAt)
	if err != nil {
		t.Fatalf("patchGraphRuntime after claimGraphResume failed: %v", err)
	}
	if patched.ResumeHandle != handle || patched.Hibernating || patched.RuntimeMachine != rm {
		t.Fatalf("unexpected patched node: %+v", patched)
	}
}

func TestRegisterGraphFilingNodeRevivesTerminalProjectRoot(t *testing.T) {
	ctx := context.Background()
	g := nodegraph.NewMemGraph()

	rootKey := sessiontree.NodeKey{MachineID: "local", SessionID: "root-archived"}
	pol := sessiontree.DefaultRootPolicy()
	rootNode, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: rootKey.MachineID,
		SessionID: rootKey.SessionID,
		Policy:    &pol,
	}, time.Now())
	rootNode.State = proto.SessionTreeStateArchived
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(rootNode, true)); err != nil {
		t.Fatalf("seed archived root: %v", err)
	}

	revived, err := registerGraphFilingNode(ctx, g, rootKey, false, true)
	if err != nil {
		t.Fatalf("registerGraphFilingNode: %v", err)
	}
	if revived.State != proto.SessionTreeStateActive {
		t.Fatalf("expected active root state, got %q", revived.State)
	}
	stored, err := getGraphTreeNode(ctx, g, rootKey.MachineID, rootKey.SessionID)
	if err != nil || stored == nil {
		t.Fatalf("getGraphTreeNode: stored=%v err=%v", stored, err)
	}
	if stored.State != proto.SessionTreeStateActive {
		t.Fatalf("expected stored root state active, got %q", stored.State)
	}
}
