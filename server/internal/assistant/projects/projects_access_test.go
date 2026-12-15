package projects

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestProjectLeaderAccessWithDriftedHandleAndSessionNode(t *testing.T) {
	ctx := context.Background()
	h := newMemProjectHost(t)
	c, _ := newTestProjectsComponent(t, h)
	h.settings.machineID = "box"
	h.settings.leaders = []string{"lead-active"}
	h.directions["lead-active"] = DirectionView{name: "Alpha", machineID: "box", sessionID: "lead-active"}

	if err := c.Store().InitializeProjectTree(ctx, "box", "main-chat"); err != nil {
		t.Fatal(err)
	}
	alpha, err := c.Store().CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:                "alpha",
			Name:              "Alpha",
			Status:            "active",
			MasterDirectionID: "lead-active",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	pn := projectNodeKey(alpha.NodeKey)
	projNode, err := getGraphTreeNode(ctx, c.Graph(), pn.MachineID, pn.SessionID)
	if err != nil || projNode == nil {
		t.Fatalf("project node missing: %+v, %v", projNode, err)
	}
	// Simulate resume_handle drift to a stale leader session and a stale ConnManages edge.
	stale := "lead-stale"
	no := false
	rm := wireids.MachineID("box")
	if _, err := patchGraphRuntime(ctx, c.Graph(), proto.SessionTreeRuntimePatch{
		Machine:        projNode.MachineID,
		Session:        projNode.SessionID,
		Hibernated:     &no,
		ResumeHandle:   &stale,
		RuntimeMachine: &rm,
	}, projNode.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	c.syncProjectManagesEdge(ctx, alpha, "box", stale)

	// Simulate the active leader ALSO existing as a depth-2 kind=session node under pn_...
	now := time.Now().UTC()
	for _, sid := range []string{"lead-active", "worker-1"} {
		child := proto.SessionTreeNode{
			MachineID:       "box",
			SessionID:       sid,
			ParentMachineID: pn.MachineID,
			ParentSessionID: pn.SessionID,
			RootMachineID:   "box",
			RootSessionID:   "main-chat",
			Depth:           2,
			Kind:            proto.SessionTreeKindSession,
			State:           proto.SessionTreeStateActive,
			Observed:        true,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if _, err := c.Graph().UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(child, false)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Graph().PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID("box", sid),
			Dst:    nodegraphwire.SessionNodeID(pn.MachineID, pn.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			t.Fatal(err)
		}
	}

	if !c.IsActiveProjectLeader(ctx, "box", "lead-active") {
		t.Fatal("IsActiveProjectLeader returned false for active project leader with drifted resume_handle")
	}
	for _, tool := range []string{"task_plan", "agent_start", "task_spawn", "conversation_new", "message_send"} {
		if err := c.ProjectToolRefusal(ctx, "box", "lead-active", tool); err != nil {
			t.Fatalf("active project leader refused %s: %v", tool, err)
		}
	}

	// Regular project child worker remains isolated.
	if c.IsActiveProjectLeader(ctx, "box", "worker-1") {
		t.Fatal("IsActiveProjectLeader returned true for regular project worker")
	}
	for _, tool := range []string{"task_plan", "agent_start", "task_spawn", "conversation_new", "message_send"} {
		if err := c.ProjectToolRefusal(ctx, "box", "worker-1", tool); err == nil {
			t.Fatalf("regular project worker was allowed %s", tool)
		}
	}

	// Reconciling project managers repairs the drifted resume_handle and ConnManages edge.
	if err := c.ReconcileProjectManagers(ctx); err != nil {
		t.Fatalf("ReconcileProjectManagers: %v", err)
	}
	repaired, err := getGraphTreeNode(ctx, c.Graph(), pn.MachineID, pn.SessionID)
	if err != nil || repaired == nil {
		t.Fatalf("repaired project node missing: %+v, %v", repaired, err)
	}
	if repaired.ResumeHandle != "lead-active" {
		t.Fatalf("repaired ResumeHandle = %q, want %q", repaired.ResumeHandle, "lead-active")
	}
	dst := nodegraphwire.SessionNodeID(pn.MachineID, pn.SessionID)
	conns, err := c.Graph().ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &dst, Kind: nodegraphwire.ConnManages})
	if err != nil || len(conns) != 1 || string(conns[0].Src.Entity) != "lead-active" {
		t.Fatalf("ConnManages after reconcile = %+v, err=%v; want src=lead-active", conns, err)
	}
}

func TestProjectLeaderAccessRetiredProjectDenied(t *testing.T) {
	ctx := context.Background()
	h := newMemProjectHost(t)
	c, _ := newTestProjectsComponent(t, h)
	h.settings.machineID = "box"
	h.settings.leaders = []string{"lead-archived"}
	h.directions["lead-archived"] = DirectionView{name: "Old", machineID: "box", sessionID: "lead-archived"}

	if err := c.Store().InitializeProjectTree(ctx, "box", "main-chat"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Store().CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:                "old",
			Name:              "Old",
			Status:            "archived",
			MasterDirectionID: "lead-archived",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if c.IsActiveProjectLeader(ctx, "box", "lead-archived") {
		t.Fatal("retired project leader should not be treated as active project leader")
	}
}

func TestRegisterManagerKeepRuntimeUpdatesResumeHandle(t *testing.T) {
	ctx := context.Background()
	h := newMemProjectHost(t)
	c, _ := newTestProjectsComponent(t, h)
	h.settings.machineID = "box"

	if err := c.Store().InitializeProjectTree(ctx, "box", "main-chat"); err != nil {
		t.Fatal(err)
	}
	p, err := c.Store().CreateProject(ctx, assistantwire.ProjectRecord{
		ProjectSpec: assistantwire.ProjectSpec{
			ID:                "work",
			Name:              "Work",
			Status:            "active",
			MasterDirectionID: "lead-old",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := c.projects.registerManager(ctx, p, "lead-new", "box", true, nil, nil)
	if err != nil {
		t.Fatalf("registerManager(keepRuntime=true): %v", err)
	}
	if saved.MasterDirectionID != "lead-new" {
		t.Fatalf("MasterDirectionID = %q, want lead-new", saved.MasterDirectionID)
	}
	pn := projectNodeKey(saved.NodeKey)
	node, err := getGraphTreeNode(ctx, c.Graph(), pn.MachineID, pn.SessionID)
	if err != nil || node == nil {
		t.Fatalf("project node missing: %+v, %v", node, err)
	}
	if node.ResumeHandle != "lead-new" {
		t.Fatalf("ResumeHandle after registerManager(keepRuntime=true) = %q, want lead-new", node.ResumeHandle)
	}
	// Caller recorded via runtime session alias should also be recognized by IsActiveProjectLeader.
	h.settings.leaders = []string{"lead-new"}
	h.directions["lead-new"] = DirectionView{name: "Work", machineID: "box", sessionID: "runtime-alias"}
	if !c.isActiveProjectLeader(ctx, sessiontree.NodeKey{MachineID: "box", SessionID: "runtime-alias"}) {
		t.Fatal("active project leader runtime alias not recognized")
	}
}
