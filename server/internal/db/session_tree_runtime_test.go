package db

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestSessionTreePolicyAndResidencyPersistAndUpdateGraph(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	req := proto.SessionTreeRootRequest{MachineID: "box", SessionID: "resident"}
	node, err := d.SessionTreeCreateRoot(ctx, req, true)
	if err != nil || !node.Resident {
		t.Fatalf("registered resident session = %+v, %v", node, err)
	}

	node, err = d.SessionTreeUpsertRoot(ctx, req)
	if err != nil || !node.Resident {
		t.Fatalf("updating the root cleared residency: %+v, %v", node, err)
	}
	key := sessiontree.KeyOf(node)
	for _, resident := range []bool{true, false} {
		policy := proto.SessionTreePolicy{AllowOutbound: resident, MaxDepth: 3, MaxActiveChildren: 2, MaxTreeActive: 4}
		node, err = d.SessionTreeUpdatePolicy(ctx, key, &policy, resident, node.UpdatedAt)
		if err != nil || node.Resident != resident || node.Policy != policy {
			t.Fatalf("updated policy and residency to %v: %+v, %v", resident, node, err)
		}
		got, err := d.SessionTreeGet(ctx, req.MachineID, req.SessionID)
		if err != nil || got == nil || got.Resident != resident || got.Policy != policy {
			t.Fatalf("persisted residency for %v = %+v, %v", resident, got, err)
		}
		graph, err := d.NodeGraph().GetGraphNode(ctx, nodegraphwire.SessionNodeID(req.MachineID, req.SessionID))
		if err != nil || graph == nil || (graph.Labels["resident"] == "true") != resident {
			t.Fatalf("graph residency for %v = %+v, %v", resident, graph, err)
		}
	}
}

func TestSessionTreeRuntimeReceiptsPersistAndReserveBudget(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
		MachineID: "box", SessionID: "parent", Policy: &proto.SessionTreePolicy{MaxActiveChildren: 1, MaxTreeActive: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []string{"first", "second"} {
		wg.Go(func() {
			<-start
			_, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
				ParentMachineID: root.MachineID, ParentSessionID: root.SessionID, MachineID: "box", SessionID: id,
			}, assistantwire.SessionTreeLaunchReservation{
				OperationID: assistantwire.SessionTreeOperationID(id), Target: wireids.SessionID(id + "-handle"), MachineCap: 2, Brief: "startup brief",
			})
			results <- err
		})
	}
	close(start)
	wg.Wait()
	if a, b := <-results, <-results; !(a == nil && errors.Is(b, sessiontree.ErrConcurrencyExceeded) || b == nil && errors.Is(a, sessiontree.ErrConcurrencyExceeded)) {
		t.Fatalf("last tree slot returned %v and %v", a, b)
	}
	ops, err := d.SessionTreeLaunches(ctx, "")
	if err != nil || len(ops) != 1 {
		t.Fatalf("pending operations = %v, %v", ops, err)
	}
	op := ops[0]
	n, err := d.SessionTreeGet(ctx, "box", op.SessionID.String())
	if err != nil || n == nil {
		t.Fatalf("get reserved node = %+v, %v", n, err)
	}
	if err := d.SessionTreeDispatchLaunch(ctx, op, n.UpdatedAt, n.Workspace); err != nil {
		t.Fatal(err)
	}
	op.Phase = assistantwire.SessionTreeLaunchDispatched
	launched, err := d.SessionTreeFinishLaunch(ctx, op, op.Target.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	event := proto.SessionTreeEvent{
		EventKey: "report", Kind: proto.SessionTreeEventReport, ParentRef: root.EntityRef(), NodeRef: launched.EntityRef(),
		Text: "done", Evidence: []string{"verified"},
	}
	next := proto.SessionTreeStateCompleted
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: launched.SessionID, State: &next,
	}, launched.UpdatedAt, event); err != nil {
		t.Fatal(err)
	}
	for i := range 257 {
		if err := d.SessionTreeAddEvent(ctx, proto.SessionTreeEvent{EventKey: fmt.Sprintf("newer-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()
	reopened := connectTestDB(t)
	briefs, err := reopened.SessionTreeBriefs(ctx, "box")
	if err != nil || len(briefs) != 1 || briefs[0].Text != "startup brief" {
		t.Fatalf("reopened queued briefs = %v, %v", briefs, err)
	}
	events, _, hasMore, err := reopened.SessionTreeReadEvents(ctx, root.EntityRef(), launched.EntityRef())
	if err != nil || hasMore || len(events) != 1 || len(events[0].Evidence) != 1 || events[0].Evidence[0] != "verified" {
		t.Fatalf("reopened reports = %v, hasMore=%v, %v", events, hasMore, err)
	}
	page1, cursor1, more1, err := reopened.SessionTreeReadEvents(ctx, "", "")
	if err != nil || !more1 || len(page1) != assistantwire.DefaultSessionTreeEventLimit || cursor1 <= 0 {
		t.Fatalf("default page = len %d cursor=%d more=%v err=%v", len(page1), cursor1, more1, err)
	}
	page2, cursor2, more2, err := reopened.SessionTreeReadEvents(ctx, "", "", assistantwire.SessionTreeEventPage{AfterID: cursor1, Limit: 100})
	if err != nil || more2 || len(page2) != 58 || cursor2 <= cursor1 {
		t.Fatalf("second page = len %d cursor=%d more=%v err=%v", len(page2), cursor2, more2, err)
	}
}

func TestSessionTreeRuntimePatchRejectsCanceledVersion(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	n, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "parent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SessionTreeCancelSubtree(ctx, proto.SessionTreeCancelRequest{MachineID: n.MachineID, SessionID: n.SessionID}); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: n.MachineID, Session: n.SessionID, Hibernated: &yes,
	}, n.UpdatedAt); !errors.Is(err, sessiontree.ErrInvalidState) {
		t.Fatalf("stale hibernation patch returned %v", err)
	}
	current, err := d.SessionTreeGet(ctx, n.MachineID, n.SessionID)
	if err != nil || current == nil || current.State != proto.SessionTreeStateCanceled || current.Hibernated {
		t.Fatalf("get canceled node = %+v, %v", current, err)
	}
}

func TestSessionTreeResumeRequestSurvivesStoreReopen(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: root.SessionID, MachineID: "box", SessionID: "child",
	})
	if err != nil {
		t.Fatal(err)
	}
	sleeping, handle := true, "worker"
	n, err = d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: "child", Hibernated: &sleeping, ResumeHandle: &handle,
	}, n.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	res := assistantwire.SessionTreeLaunchReservation{
		OperationID: "tree-resume", Target: "worker", Resume: true,
		StartParams: []byte(`{"resume_session_id":"worker","op_id":"tree-resume"}`),
	}
	if _, err := d.SessionTreeClaimResume(ctx, n, 1, res); err != nil {
		t.Fatal(err)
	}
	d.Close()
	reopened := connectTestDB(t)
	ops, err := reopened.SessionTreeLaunches(ctx, res.OperationID)
	if err != nil || len(ops) != 1 || !ops[0].Resume || ops[0].Phase != assistantwire.SessionTreeLaunchDispatched || len(ops[0].StartParams) == 0 {
		t.Fatalf("resume did not survive store reopen: %+v, %v", ops, err)
	}
	got, err := reopened.SessionTreeFinishLaunch(ctx, ops[0], "", "Launcher unavailable")
	if err != nil || !got.Hibernated || got.Hibernating || got.ResumeHandle != handle || got.State.Terminal() {
		t.Fatalf("resume refusal left %+v, %v", got, err)
	}
}

func TestSessionTreeHandoverRejectsReparentAndValidatesLegacyPosition(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "root"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{MachineID: "box", SessionID: "other"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "box", ParentSessionID: root.SessionID, SessionID: "child",
	})
	if err != nil {
		t.Fatal(err)
	}
	yes, artifact := true, "Handover notes"
	root, err = d.SessionTreePatchRuntime(ctx, proto.SessionTreeRuntimePatch{
		Machine: "box", Session: root.SessionID, Hibernated: &yes, HandoverPending: &yes, HandoverArtifact: &artifact,
	}, root.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	res := assistantwire.SessionTreeLaunchReservation{OperationID: "handover", Target: "continuation", MachineCap: 3}
	next, err := d.SessionTreeContinueNode(ctx, "box", root.SessionID, root.UpdatedAt, res)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []proto.SessionTreeNode{root, next} {
		if _, err := d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
			MachineID: n.MachineID, SessionID: n.SessionID, NewParentMachineID: other.MachineID, NewParentSessionID: other.SessionID,
		}); !errors.Is(err, sessiontree.ErrInvalidState) {
			t.Fatalf("reparent of pending endpoint %q: %v", n.SessionID, err)
		}
	}
	op := assistantwire.SessionTreeLaunchOperation{
		OperationID: res.OperationID, MachineID: "box", SessionID: wireids.SessionID(next.SessionID), Target: res.Target,
	}
	if err := d.SessionTreeDispatchLaunch(ctx, op, next.UpdatedAt, next.Workspace); err != nil {
		t.Fatal(err)
	}
	// A manager from before the reparent fence could have already moved this provisional successor.
	if _, err := d.pool.Exec(ctx, `UPDATE session_tree_nodes SET root_session=$1, parent_machine='box', parent_session=$1, depth=1
		WHERE machine_id='box' AND session_id=$2`, other.SessionID, next.SessionID); err != nil {
		t.Fatal(err)
	}
	op.Phase = assistantwire.SessionTreeLaunchDispatched
	final, err := d.SessionTreeFinishLaunch(ctx, op, "thread", "")
	if err != nil || final.State != proto.SessionTreeStateCanceled || final.RootSessionID != other.SessionID {
		t.Fatalf("relocated successor = %+v, %v", final, err)
	}
	got, err := d.SessionTreeGet(ctx, "box", child.SessionID)
	if err != nil || got == nil || got.ParentSessionID != root.SessionID || got.RootSessionID != root.SessionID {
		t.Fatalf("handover corrupted predecessor child: %+v, %v", got, err)
	}
}

func TestSessionTreeOppositeCrossRootReparentsUseSameLockOrder(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	for _, name := range []string{"left", "right"} {
		root, err := d.SessionTreeUpsertRoot(ctx, proto.SessionTreeRootRequest{
			MachineID: "box", SessionID: name,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
			ParentMachineID: "box", ParentSessionID: root.SessionID, SessionID: name + "-child",
		}); err != nil {
			t.Fatal(err)
		}
	}
	begin := make(chan struct{})
	results := make(chan error, 2)
	for _, move := range [][2]string{{"left", "right"}, {"right", "left"}} {
		go func() {
			<-begin
			_, err := d.SessionTreeReparent(ctx, proto.SessionTreeReparentRequest{
				MachineID: "box", SessionID: move[0] + "-child", NewParentMachineID: "box", NewParentSessionID: move[1],
			})
			results <- err
		}()
	}
	close(begin)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestSessionTreeLegacyCommittedHandoverCommitsReceiptAndBrief(t *testing.T) {
	const replayMigration = 20261203140000
	const artifact = "Legacy handover snapshot"
	for _, phase := range []string{assistantwire.SessionTreeLaunchReserved, assistantwire.SessionTreeLaunchDispatched} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			d, err := Attach(ctx, freshDatabase(t), ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if err := d.migrateFrom(ctx, buildOf(t, func(v int64) bool { return v < replayMigration }, nil)); err != nil {
				t.Fatal(err)
			}
			// The previous release completed the predecessor and moved its child when it reserved the launch.
			if _, err := d.pool.Exec(ctx, `INSERT INTO session_tree_nodes
				(machine_id, session_id, parent_machine, parent_session, root_machine, root_session, depth,
				 max_depth, max_active_children, max_tree_active, state, hibernated, resume_handle, predecessor_ref, successor_ref)
				VALUES ('box','root','','','box','root',0,3,4,12,'completed',true,'root-live','',$1),
				       ('box','cont','','','box','cont',0,3,4,12,'active',false,'cont',$2,''),
				       ('box','child','box','cont','box','cont',1,3,4,12,'active',false,'','','')`,
				proto.SessionEntityRef("box", "cont"), proto.SessionEntityRef("box", "root")); err != nil {
				t.Fatal(err)
			}
			var params any
			if phase == assistantwire.SessionTreeLaunchDispatched {
				params = `{"op_id":"legacy-handover","session_id":"cont"}`
			}
			if _, err := d.pool.Exec(ctx, `INSERT INTO session_tree_launches
				(operation_id, machine_id, session_id, target_session, phase, brief, start_params)
				VALUES ('legacy-handover','box','cont','cont',$1,$2,$3)`, phase, artifact, params); err != nil {
				t.Fatal(err)
			}
			if err := d.migrateFrom(ctx, withMigrations(t, nil)); err != nil {
				t.Fatal(err)
			}
			ops, err := d.SessionTreeLaunches(ctx, "")
			if err != nil || len(ops) != 1 || ops[0].Phase != phase || ops[0].Resume ||
				(len(ops[0].StartParams) > 0) != (phase == assistantwire.SessionTreeLaunchDispatched) {
				t.Fatalf("pending launch after migration = %+v, %v", ops, err)
			}
			op := ops[0]
			if phase == assistantwire.SessionTreeLaunchReserved {
				next, err := d.SessionTreeGet(ctx, "box", "cont")
				if err != nil || next == nil {
					t.Fatalf("loading continuation for dispatch: %+v, %v", next, err)
				}
				if err := d.SessionTreeDispatchLaunch(ctx, op, next.UpdatedAt, next.Workspace); err != nil {
					t.Fatal(err)
				}
				op.Phase = assistantwire.SessionTreeLaunchDispatched
			}
			for range 2 {
				finished, err := d.SessionTreeFinishLaunch(ctx, op, "cont-thread", "")
				if err != nil || finished.State != proto.SessionTreeStateActive || finished.ResumeHandle != "cont-thread" ||
					finished.PredecessorRef != proto.SessionEntityRef("box", "root") || finished.RootSessionID != "cont" {
					t.Fatalf("legacy handover receipt failed: %+v, %v", finished, err)
				}
			}
			ops, err = d.SessionTreeLaunches(ctx, op.OperationID)
			if err != nil || len(ops) != 1 || ops[0].Phase != assistantwire.SessionTreeLaunchStarted {
				t.Fatalf("launch receipt did not settle the operation: %+v, %v", ops, err)
			}
			child, err := d.SessionTreeGet(ctx, "box", "child")
			if err != nil || child == nil || child.ParentSessionID != "cont" || child.RootSessionID != "cont" {
				t.Fatalf("child moved during receipt: %+v, %v", child, err)
			}
			briefs, err := d.SessionTreeBriefs(ctx, "box")
			if err != nil || len(briefs) != 1 || briefs[0].Target != "cont-thread" || briefs[0].Node != "cont" || briefs[0].Text != artifact {
				t.Fatalf("legacy handover brief not enqueued: %+v, %v", briefs, err)
			}
		})
	}
}
