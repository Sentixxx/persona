package closedtasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func TestReclaimCandidatePreservesReopenEpochAndAliases(t *testing.T) {
	closed := time.Now().UTC()
	record := taskworkspace.Record{Revision: 5}
	record.Plan.Source.MachineID = "box"
	candidate := taskworkspace.NewReclaimCandidate(record, closed, 2).WithAliases([]string{"old-box"})
	record.Revision++
	candidate = candidate.WithRecord(record)
	if !candidate.MatchesClosure(closed, 2) || candidate.MatchesClosure(closed, 3) || candidate.MatchesClosure(closed.Add(time.Second), 2) {
		t.Fatal("a claim must remain bound to the original completion and reopen epoch")
	}
	if machines := candidate.OccupancyMachines(); len(machines) != 2 || machines[0] != "box" || machines[1] != "old-box" {
		t.Fatalf("occupancy lost the receipt machine or its alias: %v", machines)
	}
}

func TestReclaimClaimLeaseDoesNotRenewOnRetry(t *testing.T) {
	now := time.Now().UTC()
	for _, attempt := range []int64{5, -5} {
		claim := taskworkspace.ReclaimClaim{Attempt: attempt}
		claim.StartLease(now)
		claim.StartLease(now.Add(23 * time.Hour))
		if !claim.StartedAt.Equal(now) || !claim.ExpiresAt.Equal(now.Add(24*time.Hour)) {
			t.Fatalf("retry changed claim lifetime: %+v", claim)
		}
		legacy := taskworkspace.ReclaimClaim{Attempt: attempt, StartedAt: now.Add(-time.Hour)}
		legacy.StartLease(now)
		if !legacy.ExpiresAt.Equal(now.Add(23 * time.Hour)) {
			t.Fatalf("legacy start was lost: %+v", legacy)
		}
	}
}

func TestReclaimOptInProtectsEarlierClosures(t *testing.T) {
	ctx := t.Context()
	component, store := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		if method != "task.workspace.prepare" {
			t.Fatalf("cleanup touched an ineligible workspace: %s", method)
		}
		return readyReceipt(params.(taskworkspace.Request)), nil
	})
	prepareReclaimFixture(t, component)
	now := time.Now().UTC().Truncate(time.Microsecond)
	component.ReclaimClosed(ctx, now)
	setReclaimClosed(t, store, true, now.Add(time.Minute))
	component.ReclaimClosed(ctx, now.Add(48*time.Hour))
	if got := component.Retention(ctx); got != taskworkspace.RetentionOff {
		t.Fatalf("unconfigured retention = %s", got)
	}
	enabled := now.Add(72 * time.Hour)
	if err := component.SaveRetention(ctx, "24h", enabled, "profile", nil); err != nil {
		t.Fatal(err)
	}
	saved, err := component.retentionSetting(ctx, time.Time{})
	if err != nil || !saved.Since.Equal(enabled) || component.Retention(ctx) != "24h" {
		t.Fatalf("activation boundary: %+v, %v", saved, err)
	}
	component.ReclaimClosed(ctx, enabled.Add(48*time.Hour))
}

func TestReclaimUnavailableNodeCannotBlockReopenForever(t *testing.T) {
	for _, mode := range []string{"automatic", "selected", "reopen-before-sweep"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			component, store := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
				if method != "task.workspace.prepare" {
					t.Fatalf("lease expiry contacted the node: %s", method)
				}
				return readyReceipt(params.(taskworkspace.Request)), nil
			})
			ready := prepareReclaimFixture(t, component)
			now := time.Now().UTC().Truncate(time.Microsecond)
			if mode == "reopen-before-sweep" {
				now = now.Add(-25 * time.Hour)
			}
			if err := component.SaveRetention(ctx, "immediate", now.Add(-time.Hour), "profile", nil); err != nil {
				t.Fatal(err)
			}
			setReclaimClosed(t, store, true, now)
			window, err := component.storageReclaimWindow(ctx, now)
			if err != nil {
				t.Fatal(err)
			}
			candidates, err := store.ReclaimCandidates(ctx, "assistant", window)
			if err != nil || len(candidates) != 1 {
				t.Fatalf("expected one closed workspace, got %d: %v", len(candidates), err)
			}
			var claimed *taskworkspace.Record
			if mode == "automatic" {
				claimed, _, err = store.ClaimWorkspaceReclaim(ctx, candidates[0], window)
			} else {
				targets := []repositorywire.StorageTarget{{Kind: repositorywire.StorageManagedWorktree, RepoID: "api"}}
				claimed, _, err = store.ClaimSelectedWorkspaceReclaim(ctx, candidates[0], window, targets, now)
			}
			if err != nil || claimed == nil || claimed.ReclaimClaim == nil || claimed.ReclaimClaim.ExpiresAt.IsZero() {
				t.Fatalf("missing bounded claim: %v", err)
			}
			attempt := candidates[0].WithRecord(*claimed)
			component.host.(workspaceTestHost).SetDevices(assistantwire.Device{ID: "box", Reachable: false})
			if mode != "reopen-before-sweep" {
				if _, err := store.UpdateTodo(ctx, testTodoID, nil, nil, new(false), now); !errors.Is(err, db.ErrTodoWorkspaceReclaiming) {
					t.Fatalf("live claim did not fence reopening: %v", err)
				}
				component.ReclaimClosed(ctx, claimed.ReclaimClaim.ExpiresAt)
			}
			setReclaimClosed(t, store, false, now.Add(26*time.Hour))
			current, err := store.TaskWorkspace(ctx, testTodoID, ready.OperationID)
			if err != nil || current == nil || current.ReclaimClaim != nil || current.State != "ready" || current.Revision <= claimed.Revision {
				t.Fatalf("expired claim still active: %+v, %v", current, err)
			}
			ready.ReclaimAttempt = taskworkspace.ClaimAttempt(*claimed)
			if err := store.SaveWorkspaceReclaim(ctx, attempt, *ready); err == nil {
				t.Fatal("late acknowledgement replaced the reopened workspace")
			}
		})
	}
}

func TestReclaimRetentionStartsAtActivation(t *testing.T) {
	ctx := t.Context()
	var receipt taskworkspace.Record
	var removed int
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case "task.workspace.prepare":
			receipt = readyReceipt(req)
		case "task.workspace.inspect":
		case "task.workspace.reclaim":
			removed++
			receipt.ReclaimAttempt = req.Reclaim.Attempt
			receipt.State = "removed"
			for index := range receipt.Repositories {
				receipt.Repositories[index].Removed = true
			}
			receipt.Cleanup = &taskworkspace.CleanupResult{Removed: true}
		default:
			t.Fatalf("unexpected Node call %s", method)
		}
		return receipt, nil
	})
	prepareReclaimFixture(t, c)
	now := time.Now().UTC().Truncate(time.Microsecond)
	setReclaimClosed(t, st, true, now.Add(-8*24*time.Hour))
	host := c.host.(workspaceTestHost)
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(24)}})
	if got := c.Retention(ctx); got != "24h" {
		t.Fatalf("configured retention = %s", got)
	}
	c.ReclaimClosed(ctx, now)
	c.ReclaimClosed(ctx, now.Add(48*time.Hour))
	if removed != 0 {
		t.Fatal("the 24-hour policy backfilled a pre-upgrade closure")
	}
	setReclaimClosed(t, st, false, now.Add(time.Minute))
	closed := now.Add(2 * time.Minute)
	setReclaimClosed(t, st, true, closed)
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(0)}})
	c.ReclaimClosed(ctx, closed.Add(8*24*time.Hour))
	if got := c.Retention(ctx); got != "off" || removed != 0 {
		t.Fatalf("legacy zero: retention %s, removals %d", got, removed)
	}
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(37)}})
	c.ReclaimClosed(ctx, closed.Add(36*time.Hour))
	if got := c.Retention(ctx); got != "37h" || removed != 0 {
		t.Fatalf("legacy hours: retention %s, removals %d", got, removed)
	}
	host.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{ClosedWorktreeTTLHours: new(24)}})
	c.ReclaimClosed(ctx, closed.Add(24*time.Hour-time.Microsecond))
	if removed != 0 {
		t.Fatal("the grace period ended early")
	}
	c.ReclaimClosed(ctx, closed.Add(24*time.Hour))
	if removed != 1 {
		t.Fatalf("removals after 24 hours = %d", removed)
	}
}

func TestReclaimClosureIsFencedAcrossNodeCall(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var receipt taskworkspace.Record
	var st *repositorystore.Store
	var calls int
	var reopenDuringInspection bool
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		req := params.(taskworkspace.Request)
		switch method {
		case "task.workspace.prepare":
			receipt = readyReceipt(req)
		case "task.workspace.inspect":
			if reopenDuringInspection {
				setReclaimClosed(t, st, false, now.Add(time.Microsecond))
				setReclaimClosed(t, st, true, now.Add(2*time.Microsecond))
				reopenDuringInspection = false
			}
		case "task.workspace.reclaim":
			calls++
			if _, err := st.UpdateTodo(ctx, testTodoID, nil, nil, new(false), now.Add(time.Minute)); !errors.Is(err, db.ErrTodoStateConflict) {
				t.Fatalf("reopen during claim: %v", err)
			}
			if calls == 1 {
				return nil, context.DeadlineExceeded
			}
			if !req.Reclaim.Abort || req.Reclaim.Attempt != receipt.ReclaimAttempt {
				t.Fatalf("unexpected retry after switching off: %+v", req.Reclaim)
			}
			receipt.Error = taskworkspace.Failure("reclaim_cancelled", "reclaim", req.OperationID, "", "")
		default:
			t.Fatalf("unexpected Node call %s", method)
		}
		return receipt, nil
	})
	ready := prepareReclaimFixture(t, c)
	if err := c.SaveRetention(ctx, "immediate", now.Add(-time.Minute), "profile", nil); err != nil {
		t.Fatal(err)
	}
	setReclaimClosed(t, st, true, now)
	reopenDuringInspection = true
	c.ReclaimClosed(ctx, now.Add(time.Second))
	if calls != 0 {
		t.Fatal("a new completion during inspection let the stale pass claim the workspace")
	}
	c.ReclaimClosed(ctx, now.Add(time.Second))
	pending, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || pending.State != "cleaning" || pending.ReclaimClaim == nil || pending.ReclaimError == nil || pending.ReclaimError.Code != "operation_unknown" {
		t.Fatalf("timed out reclaim: %+v %v", pending, err)
	}
	receipt.ReclaimAttempt = pending.ReclaimClaim.Attempt
	if err := c.SaveRetention(ctx, "off", now.Add(time.Second), "profile", nil); err != nil {
		t.Fatal(err)
	}
	c.ReclaimClosed(ctx, now.Add(time.Second))
	kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || kept.State != "ready" || kept.ReclaimClaim != nil || kept.ReclaimError == nil || kept.ReclaimError.Code != "reclaim_cancelled" {
		t.Fatalf("aborted reclaim: %+v %v", kept, err)
	}
	setReclaimClosed(t, st, false, now.Add(time.Minute))
}

func TestReclaimRequiresNodeCapability(t *testing.T) {
	ctx := t.Context()
	c, st := workspaceFixture(t, func(_ context.Context, _, method string, params any) (any, error) {
		if method != "task.workspace.prepare" {
			t.Fatalf("unexpected preparation call %s", method)
		}
		return readyReceipt(params.(taskworkspace.Request)), nil
	})
	ready := prepareReclaimFixture(t, c)
	host := c.host.(workspaceTestHost)
	host.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != "task.workspace.capabilities" {
			t.Fatalf("old Node was asked to handle %s", method)
		}
		return taskworkspace.Capabilities{Capability: taskworkspace.Capability}, nil
	})
	now := time.Now().UTC()
	if err := c.SaveRetention(ctx, "immediate", now.Add(-time.Minute), "profile", nil); err != nil {
		t.Fatal(err)
	}
	setReclaimClosed(t, st, true, now)
	c.ReclaimClosed(ctx, now.Add(time.Second))
	kept, err := st.TaskWorkspace(ctx, testTodoID, ready.OperationID)
	if err != nil || kept.State != "ready" || kept.ReclaimClaim != nil || kept.ReclaimError == nil || kept.ReclaimError.Code != "unsupported" {
		t.Fatalf("old Node retention: %+v %v", kept, err)
	}
}

func prepareReclaimFixture(t *testing.T, c Component) *taskworkspace.Record {
	t.Helper()
	ctx := t.Context()
	store := c.host.Store().(*repositorystore.Store)
	set, err := store.TodoRepositories(ctx, testTodoID)
	if err != nil {
		t.Fatal(err)
	}
	input, err := repositorywire.Snapshot("assistant", testTodoID, set.Revision, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := workspacenaming.Source{Manager: "assistant", TodoID: testTodoID, Title: "Example task", MachineID: "box", PlannedAt: time.Now().UTC(), Timezone: "UTC", Rules: workspacenaming.Defaults(), Layout: repositorywire.LayoutContainer, Repositories: input}
	plan := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: "/home/example"})
	if plan.Plan == nil {
		t.Fatal(plan)
	}
	if _, err := store.SaveWorkspaceNamingPlan(ctx, testTodoID, "op_reclaim", 0, *plan.Plan); err != nil {
		t.Fatal(err)
	}
	record, err := store.BeginTaskWorkspace(ctx, testTodoID, "op_reclaim", "assistant")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := c.call(ctx, "prepare", record.Request())
	if err != nil {
		t.Fatal(err)
	}
	ready, err := store.SaveTaskWorkspaceResult(ctx, testTodoID, "op_reclaim", record.Revision, receipt)
	if err != nil || ready.State != "ready" {
		t.Fatalf("prepare: %+v %v", ready, err)
	}
	return ready
}

func setReclaimClosed(t *testing.T, st *repositorystore.Store, done bool, at time.Time) {
	t.Helper()
	if _, err := st.UpdateTodo(t.Context(), testTodoID, nil, nil, &done, at); err != nil {
		t.Fatal(err)
	}
}

type retentionSweepStore struct {
	platformtest.MemStore
	reclaimStore
	window     taskworkspace.ReclaimWindow
	candidates []taskworkspace.ReclaimCandidate
}

func (store *retentionSweepStore) ReclaimCandidates(_ context.Context, _ string, window taskworkspace.ReclaimWindow) ([]taskworkspace.ReclaimCandidate, error) {
	store.window = window
	return store.candidates, nil
}

func TestReclaimUnconfiguredKeepsClosedWorkspace(t *testing.T) {
	base := platformtest.NewBase(t)
	store := new(retentionSweepStore)
	base.SetStore(store)
	base.SetDevices(assistantwire.Device{ID: "box", Reachable: true})
	base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		t.Fatalf("unconfigured cleanup called %s", method)
		return nil, nil
	})
	component := New(workspaceTestHost{base})
	started := time.Now().UTC()
	component.ReclaimClosed(t.Context(), started)
	closed := started.Add(time.Minute)
	request := taskworkspace.Request{WorkspaceID: "workspace", OperationID: "operation"}
	request.Plan.Source.MachineID, request.Plan.Source.TodoID = "box", testTodoID
	request.Plan.Digest = "plan"
	receipt := readyReceipt(request)
	if !hasWorkspaceReceipt(&receipt) {
		t.Fatal("expected a complete workspace receipt")
	}
	store.candidates = []taskworkspace.ReclaimCandidate{taskworkspace.NewReclaimCandidate(receipt, closed, 0)}
	store.window = taskworkspace.ReclaimWindow{}
	component.ReclaimClosed(t.Context(), closed.Add(30*24*time.Hour))
	if !store.window.Setting.Since.Equal(started) || !store.window.Cutoff.IsZero() || store.window.Includes(closed) {
		t.Fatalf("unconfigured cleanup opened a reclaim window: %+v", store.window)
	}
}
