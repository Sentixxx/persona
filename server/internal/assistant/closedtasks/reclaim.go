// Package closedtasks coordinates retention and recovery of owned workspace receipts.
//
//persona:layer application
package closedtasks

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

const MaxWorktreeTTLHours = taskworkspace.MaxRetentionHours

type ReclaimHost interface {
	platform.Base
	ManagerIdentity() string
	PhysicalAliases(string) []string
	WorkspaceBusy(taskworkspace.Record) bool
	ReleaseStoppedUses(context.Context, *taskworkspace.Record) error
}

type Component struct{ host ReclaimHost }

func New(host ReclaimHost) Component { return Component{host: host} }

func (c Component) call(ctx context.Context, method string, req taskworkspace.Request) (taskworkspace.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, taskworkspace.RPCTimeout)
	defer cancel()
	var result taskworkspace.Record
	if err := c.host.Call(ctx, req.Plan.Source.MachineID, taskworkspace.MethodPrefix+method, req, &result); err != nil {
		return result, taskworkspace.Failure("operation_unknown", method, req.OperationID, "", req.Plan.RootPath)
	}
	if result.Error != nil && result.WorkspaceID == "" {
		return result, result.Error
	}
	return result, nil
}

type reclaimStore interface {
	TaskWorkspace(context.Context, string, string) (*taskworkspace.Record, error)
	CheckWorkspaceClaim(context.Context, taskworkspace.ReclaimCandidate, []taskworkspace.MergeProof, taskworkspace.ReclaimWindow) error
	ReclaimCandidates(context.Context, string, taskworkspace.ReclaimWindow) ([]taskworkspace.ReclaimCandidate, error)
	ReconcileWorkspaceLease(context.Context, taskworkspace.ReclaimCandidate, time.Time) error
	ClaimWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.ReclaimWindow) (*taskworkspace.Record, []taskworkspace.MergeProof, error)
	SaveWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.Record) error
	TakeWorkspaceMergeProbes(context.Context, taskworkspace.ReclaimCandidate) ([]string, error)
}

// ReclaimWake coalesces task, PR and policy changes while a pass is running.
type ReclaimWake struct {
	once sync.Once
	wake chan struct{}
}

func (w *ReclaimWake) channel() chan struct{} {
	w.once.Do(func() { w.wake = make(chan struct{}, 1) })
	return w.wake
}

func (w *ReclaimWake) Notify() {
	select {
	case w.channel() <- struct{}{}:
	default:
	}
}

func (c Component) RunReclaim(ctx context.Context, wake *ReclaimWake, first time.Duration) {
	if _, ok := c.host.Store().(reclaimStore); ok {
		if _, err := c.retentionSetting(ctx, time.Now()); err != nil {
			c.host.Logf("workspace cleanup retention: %v", err)
		}
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake.channel():
		case <-timer.C:
		}
		c.ReclaimClosed(ctx, time.Now())
		timer.Reset(time.Hour)
	}
}

func (c Component) retentionSetting(ctx context.Context, now time.Time) (taskworkspace.RetentionSetting, error) {
	var saved taskworkspace.RetentionSetting
	st := c.host.Store()
	if st == nil {
		return saved, errors.New("workspace cleanup needs the Manager store")
	}
	if ok, err := st.Setting(ctx, taskworkspace.RetentionSettingKey, &saved); ok || err != nil || now.IsZero() {
		return saved, err
	}
	updater, ok := st.(interface {
		UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
	})
	if !ok {
		return saved, errors.New("workspace cleanup cannot save its activation time")
	}
	raw, err := updater.UpdateSetting(ctx, taskworkspace.RetentionSettingKey, func(previous json.RawMessage) (json.RawMessage, error) {
		if previous != nil {
			return nil, nil
		}
		return json.Marshal(taskworkspace.RetentionSetting{Since: now.UTC()})
	})
	if err != nil {
		return saved, err
	}
	err = json.Unmarshal(raw, &saved)
	return saved, err
}

func (c Component) effectiveRetention(ctx context.Context, saved taskworkspace.RetentionSetting) taskworkspace.Retention {
	if saved.Override != "" {
		return saved.Override
	}
	return taskworkspace.RetentionFromLegacy(c.host.Hello(ctx).Assistant.ClosedWorktreeTTLHours)
}

func (c Component) Retention(ctx context.Context) taskworkspace.Retention {
	if c.host.Store() == nil {
		return c.effectiveRetention(ctx, taskworkspace.RetentionSetting{})
	}
	saved, err := c.retentionSetting(ctx, time.Time{})
	if err != nil {
		return ""
	}
	return c.effectiveRetention(ctx, saved)
}

func (c Component) SaveRetention(ctx context.Context, value taskworkspace.Retention, now time.Time, profileKey string, profile any) error {
	if _, valid := value.Grace(); !valid && value != taskworkspace.RetentionOff {
		return errors.New("invalid workspace cleanup retention")
	}
	saved, err := c.retentionSetting(ctx, time.Time{})
	if err != nil {
		return err
	}
	if _, enabled := c.effectiveRetention(ctx, saved).Grace(); saved.Since.IsZero() || !enabled {
		saved.Since = now.UTC()
	}
	saved.Override = value
	values := map[string]any{profileKey: profile, taskworkspace.RetentionSettingKey: saved}
	if st, ok := c.host.Store().(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		return st.PutSettings(ctx, values)
	}
	return errors.New("workspace cleanup needs atomic settings writes")
}

// ReclaimClosed is the only automatic sweep. Path-only worktrees have no
// Manager operation to claim. Older Managers can still use worktree.reclaim.
func (c Component) ReclaimClosed(ctx context.Context, now time.Time) {
	st, ok := c.host.Store().(reclaimStore)
	if !ok {
		return
	}
	saved, err := c.retentionSetting(ctx, now)
	if err != nil {
		c.host.Logf("workspace cleanup retention: %v", err)
		return
	}
	window := taskworkspace.ReclaimWindow{Setting: saved}
	if grace, enabled := c.effectiveRetention(ctx, saved).Grace(); enabled {
		window.Cutoff = now.Add(-grace)
	}
	candidates, err := st.ReclaimCandidates(ctx, c.host.ManagerIdentity(), window)
	if err != nil {
		c.host.Logf("closed workspace lookup: %v", err)
		return
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return
		}
		if err := c.reclaimClosed(ctx, st, candidate, window, now); err != nil {
			r, _ := candidate.Snapshot()
			c.host.Logf("closed workspace %s retained: %v", r.OperationID, err)
		}
	}
}

func hasWorkspaceReceipt(record *taskworkspace.Record) bool {
	return record != nil && record.WorkspaceID != "" && record.OperationID != "" && record.NodeOperationID == record.OperationID &&
		record.Plan.Source.MachineID != "" && record.Plan.Source.TodoID != "" && record.Plan.Digest != "" &&
		record.InputDigest == taskworkspace.InputKey(record.Plan)
}

func (c Component) reclaimClosed(ctx context.Context, st reclaimStore, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, now time.Time) error {
	r, closedAt := candidate.Snapshot()
	if r.ReclaimClaim != nil && !now.Before(r.ReclaimClaim.ExpiresAt) {
		return st.ReconcileWorkspaceLease(ctx, candidate, now)
	}
	if r.ReclaimClaim != nil && r.ReclaimClaim.Attempt < 0 {
		if now.Sub(r.ReclaimClaim.StartedAt) < 2*time.Minute || !c.storageNodeReachable(ctx, r.Plan.Source.MachineID) {
			return nil
		}
		_, err := c.finishSelectedStorage(ctx, st, candidate, nil, window, nil)
		return err
	}
	abort := !window.Includes(closedAt) || !hasWorkspaceReceipt(&r)
	if abort && r.ReclaimClaim == nil {
		return nil
	}
	source := r.Plan.Source
	problem := func(code string) *taskworkspace.Problem {
		return taskworkspace.Failure(code, taskworkspace.ReclaimMethod, r.OperationID, "", r.Plan.RootPath)
	}
	skip := func(p *taskworkspace.Problem) error {
		return st.SaveWorkspaceReclaim(ctx, candidate, taskworkspace.Record{Error: p})
	}
	if device, ok := c.host.Device(ctx, source.MachineID); !ok || !device.Reachable {
		return skip(problem("node_unavailable"))
	}
	var capability taskworkspace.Capabilities
	callCtx, done := context.WithTimeout(ctx, 15*time.Second)
	err := c.host.Call(callCtx, source.MachineID, taskworkspace.MethodPrefix+"capabilities", nil, &capability)
	done()
	if err != nil || !capability.SafeReclaim || capability.Capability != taskworkspace.Capability {
		if err != nil {
			return skip(problem("node_unavailable"))
		}
		return skip(problem("unsupported"))
	}
	if r.ReclaimClaim == nil {
		if c.host.WorkspaceBusy(r) {
			return skip(problem("worktree_in_use"))
		}
		if r.ConflictingDeliveryMerges() {
			return skip(problem("identity_mismatch"))
		}
		if len(r.Uses) != 0 {
			if err := c.host.ReleaseStoppedUses(ctx, &r); err != nil {
				return skip(problem("worktree_in_use").WithReason(err))
			}
			current, err := st.TaskWorkspace(ctx, source.TodoID, r.OperationID)
			if err != nil || current == nil {
				return err
			}
			r = *current
			candidate = candidate.WithRecord(r)
		}
		if len(r.Uses) != 0 {
			return skip(problem("worktree_in_use"))
		}
		// Establish that the operation has a physical receipt before fencing
		// reopening. The actual safety checks happen during the removal RPC.
		seen, err := c.call(ctx, "inspect", r.Request())
		if err != nil {
			return skip(err.(*taskworkspace.Problem))
		}
		if !r.MatchesReclaimReceipt(seen) {
			return skip(problem("identity_mismatch"))
		}
		if reader, ok := c.host.(interface {
			ObserveWorkspaceMerge(context.Context, string, string)
		}); ok {
			urls, err := st.TakeWorkspaceMergeProbes(ctx, candidate)
			if err != nil {
				return err
			}
			for _, url := range urls {
				reader.ObserveWorkspaceMerge(ctx, source.TodoID, url)
			}
		}
	}
	var merges []taskworkspace.MergeProof
	if r.ReclaimClaim != nil && (c.host.WorkspaceBusy(r) || r.ConflictingDeliveryMerges()) {
		abort = true
	}
	if !abort {
		candidate = candidate.WithAliases(c.host.PhysicalAliases(source.MachineID))
		claimed, evidence, err := st.ClaimWorkspaceReclaim(ctx, candidate, window)
		if err != nil {
			if r.ReclaimClaim == nil {
				return err
			}
			abort = true
		} else {
			r, merges = *claimed, evidence
			candidate = candidate.WithRecord(r).WithAliases(c.host.PhysicalAliases(source.MachineID))
		}
	}
	if r.ReclaimClaim == nil {
		return nil
	}
	if !abort && (st.CheckWorkspaceClaim(ctx, candidate, merges, window) != nil || c.host.WorkspaceBusy(r)) {
		abort = true
	}
	req := r.Request()
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: r.ReclaimClaim.Attempt, Abort: abort, Merges: merges, ExpiresAt: r.ReclaimClaim.ExpiresAt}
	result, err := c.call(ctx, taskworkspace.ReclaimMethod, req)
	if err != nil {
		result.Error = err.(*taskworkspace.Problem)
	} else if result.ReclaimAttempt != req.Reclaim.Attempt && result.Error == nil {
		result.Error = problem("operation_unknown")
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return st.SaveWorkspaceReclaim(saveCtx, candidate, result)
}
