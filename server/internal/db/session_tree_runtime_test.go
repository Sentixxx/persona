package db

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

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
	events, err := reopened.SessionTreeReadEvents(ctx, root.EntityRef(), launched.EntityRef())
	if err != nil || len(events) != 1 || len(events[0].Evidence) != 1 || events[0].Evidence[0] != "verified" {
		t.Fatalf("reopened reports = %v, %v", events, err)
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
