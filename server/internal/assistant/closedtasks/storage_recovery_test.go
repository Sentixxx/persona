package closedtasks

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type selectedClaimStore struct {
	reclaimStore
	saved taskworkspace.Record
}

type expiredClaimStore struct {
	reclaimStore
	checked int64
}

func (store *expiredClaimStore) ReconcileWorkspaceLease(_ context.Context, candidate taskworkspace.ReclaimCandidate, _ time.Time) error {
	record, _ := candidate.Snapshot()
	store.checked = record.ReclaimClaim.Attempt
	return nil
}

func TestReclaimOfflineLeaseExpiresWithoutNodeCall(t *testing.T) {
	base := platformtest.NewBase(t)
	base.HandleCalls(func(context.Context, string, string, any) (any, error) {
		t.Fatal("expired claim contacted the node")
		return nil, nil
	})
	component := New(workspaceTestHost{base})
	now := time.Now().UTC()
	for _, attempt := range []int64{5, -5} {
		record := taskworkspace.Record{ReclaimClaim: &taskworkspace.ReclaimClaim{Attempt: attempt}}
		record.ReclaimClaim.StartLease(now.Add(-24 * time.Hour))
		candidate := taskworkspace.NewReclaimCandidate(record, now.Add(-48*time.Hour), 0)
		store := new(expiredClaimStore)
		if err := component.reclaimClosed(t.Context(), store, candidate, taskworkspace.ReclaimWindow{}, now); err != nil || store.checked != attempt {
			t.Fatalf("attempt %d was not reconciled while offline: %v", attempt, err)
		}
	}
}

func (*selectedClaimStore) CheckWorkspaceClaim(context.Context, taskworkspace.ReclaimCandidate, []taskworkspace.MergeProof, taskworkspace.ReclaimWindow) error {
	return nil
}

func (store *selectedClaimStore) SaveWorkspaceReclaim(_ context.Context, _ taskworkspace.ReclaimCandidate, reply taskworkspace.Record) error {
	store.saved = reply
	return nil
}

func TestStorageReclaimRechecksConfirmationAndAttempt(t *testing.T) {
	base := platformtest.NewBase(t)
	component := New(workspaceTestHost{base})
	target := repositorywire.StorageTarget{Kind: repositorywire.StorageManagedWorktree, ResourceID: repositorywire.StorageResourceID(taskworkspace.Hash("one"))}
	record := taskworkspace.Record{WorkspaceID: "ws", OperationID: "op", NodeOperationID: "op"}
	record.Plan.Source.MachineID = "box"
	record.ReclaimClaim = &taskworkspace.ReclaimClaim{Attempt: -5, Selected: []repositorywire.StorageTarget{target}}
	candidate := taskworkspace.NewReclaimCandidate(record, time.Now(), 0)
	var aborted bool
	base.HandleCalls(func(_ context.Context, machine, method string, payload any) (any, error) {
		req := payload.(taskworkspace.Request)
		if machine != "box" || method != taskworkspace.MethodPrefix+taskworkspace.ReclaimSelectedMethod || !slices.Equal(req.Reclaim.Targets, record.ReclaimClaim.Selected) {
			t.Fatalf("unexpected dispatch: %s %s %+v", machine, method, req)
		}
		aborted = req.Reclaim.Abort
		stale := record
		stale.ReclaimAttempt = req.Reclaim.Attempt - 1
		stale.StorageRemovals = []repositorywire.StorageRemoval{{ResourceID: target.ResourceID, Kind: target.Kind, Removed: true}}
		return stale, nil
	})
	store := new(selectedClaimStore)
	reply, err := component.finishSelectedStorage(t.Context(), store, candidate, nil, taskworkspace.ReclaimWindow{}, func() bool { return false })
	if err != nil || !aborted || reply.Error == nil || reply.Error.Code != "operation_unknown" || len(reply.StorageRemovals) != 0 || len(store.saved.StorageRemovals) != 0 {
		t.Fatalf("invalid confirmation or stale receipt accepted: aborted=%v reply=%+v err=%v", aborted, reply, err)
	}
}

func TestStorageReclaimRecoveryKeepsTheConfirmedSelection(t *testing.T) {
	ctx := t.Context()
	var receipt taskworkspace.Record
	var selected []repositorywire.StorageTarget
	var confirmed, recovered int
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, payload any) (any, error) {
		req := payload.(taskworkspace.Request)
		switch method {
		case taskworkspace.MethodPrefix + "prepare":
			receipt = readyReceipt(req)
		case taskworkspace.MethodPrefix + taskworkspace.ReclaimSelectedMethod:
			if !slices.Equal(req.Reclaim.Targets, selected) || len(req.Reclaim.Targets) != 1 {
				t.Fatalf("reclaim widened the selection: %+v", req.Reclaim)
			}
			if !req.Reclaim.Abort {
				confirmed++
				return nil, context.DeadlineExceeded
			}
			recovered++
			receipt.ReclaimAttempt = req.Reclaim.Attempt
			receipt.Error = taskworkspace.Failure("reclaim_cancelled", taskworkspace.ReclaimSelectedMethod, req.OperationID, "", "")
		default:
			t.Fatalf("a selected claim called %s", method)
		}
		return receipt, nil
	})
	ready := prepareReclaimFixture(t, c)
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := c.SaveRetention(ctx, taskworkspace.RetentionImmediate, now.Add(-time.Minute), "profile", nil); err != nil {
		t.Fatal(err)
	}
	setReclaimClosed(t, st, true, now)
	task, err := st.WorkspaceStorageTask(ctx, testTodoID, ready.OperationID)
	record, _, closedAt, reopenEpoch, _ := task.Snapshot()
	if err != nil || record == nil {
		t.Fatalf("receipt task: %+v %v", task, err)
	}
	selected = []repositorywire.StorageTarget{{ResourceID: repositorywire.StorageResourceID(taskworkspace.Hash("one")),
		Kind: repositorywire.StorageManagedWorktree, RepoID: "api", PhysicalIdentity: "dir-id", ExpectedVersion: "v1"}}
	window, err := c.storageReclaimWindow(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	candidate := taskworkspace.NewReclaimCandidate(*record, closedAt, reopenEpoch)
	claimed, _, err := st.ClaimSelectedWorkspaceReclaim(ctx, candidate, window, selected, now)
	if err != nil || claimed.ReclaimClaim == nil || claimed.ReclaimClaim.Attempt >= 0 {
		t.Fatalf("selected claim had an automatic attempt: %+v %v", claimed, err)
	}
	if reply, err := c.finishSelectedStorage(ctx, st, candidate.WithRecord(*claimed), nil, window, func() bool { return true }); err != nil ||
		reply.Error == nil || reply.Error.Code != "operation_unknown" {
		t.Fatalf("lost acknowledgement: %+v %v", reply, err)
	}
	c.ReclaimClosed(ctx, now.Add(time.Minute))
	if confirmed != 1 || recovered != 0 {
		t.Fatalf("the still-active claim was reconciled early: %d %d", confirmed, recovered)
	}
	c.ReclaimClosed(ctx, now.Add(3*time.Minute))
	final, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || final.ReclaimClaim != nil || final.State != "ready" || recovered != 1 {
		t.Fatalf("selected claim was not settled: %+v %v", final, err)
	}
}
