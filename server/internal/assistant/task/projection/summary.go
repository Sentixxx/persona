// Package projection adapts the canonical to-do view to the flat Core Task read model.
//
//persona:layer library
package projection

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Summary maps the shared execution and supervision projection to the Core wire vocabulary.
func Summary(manager assistantwire.TaskManagerID, id assistantwire.TaskID, title assistantwire.TaskTitle, updated time.Time,
	view assistantwire.TodoSummary, section string, wait *assistantwire.TodoWait, gate bool, coreGateWait *assistantwire.CoreTaskWait,
) assistantwire.TaskSummary {
	phase := phaseOf(view, section)
	if coreGateWait != nil {
		phase = assistantwire.CoreTaskPhaseWaiting
	} else {
		coreGateWait = waitOf(wait, gate)
	}
	return assistantwire.TaskSummary{
		ID: id, Manager: manager, Title: title, UpdatedAt: updated.UTC(),
		Phase: phase, Wait: coreGateWait,
	}
}

func phaseOf(view assistantwire.TodoSummary, section string) assistantwire.CoreTaskPhase {
	if view.Phase == assistantwire.TodoPhaseWorking && view.Line.HasKey(assistantwire.TodoLineKeyFailedStart) {
		return assistantwire.CoreTaskPhaseIdle
	}
	if section == string(assistantwire.TodoBoardSectionKeyPendingReview) {
		return assistantwire.CoreTaskPhasePendingReview
	}
	switch view.Phase {
	case assistantwire.TodoPhaseNeedsYou:
		return assistantwire.CoreTaskPhaseNeedsYou
	case assistantwire.TodoPhaseWorking:
		return assistantwire.CoreTaskPhaseWorking
	case assistantwire.TodoPhaseWaiting:
		return assistantwire.CoreTaskPhaseWaiting
	case assistantwire.TodoPhaseReady:
		return assistantwire.CoreTaskPhasePendingReview
	case assistantwire.TodoPhaseDone:
		if view.Reason == assistantwire.TodoReasonCanceled {
			return assistantwire.CoreTaskPhaseCancelled
		}
		return assistantwire.CoreTaskPhaseDone
	default:
		return assistantwire.CoreTaskPhaseIdle
	}
}

func waitOf(wait *assistantwire.TodoWait, gate bool) *assistantwire.CoreTaskWait {
	if wait == nil {
		return nil
	}
	kind := assistantwire.TaskWaitKind(wait.Kind)
	switch {
	case gate || wait.Kind == assistantwire.TodoWaitKindTodoHandoff:
		kind = assistantwire.TaskWaitKindDependency
	case wait.Kind == assistantwire.TodoWaitKindPersonReply:
		kind = assistantwire.TaskWaitKindUser
	case wait.Kind == assistantwire.TodoWaitKindExternalEvent || wait.Kind == assistantwire.TodoWaitKindMergeReview ||
		wait.Kind == assistantwire.TodoWaitKindPrMerge:
		kind = assistantwire.TaskWaitKindExternal
	}
	return &assistantwire.CoreTaskWait{
		Kind: kind, Reason: assistantwire.TaskWaitReason(wait.Reason), WakeAt: wait.WakeAt, Until: wait.Until,
	}
}

// Count adds one visible, flat row. Only terminal phases are closed. Quiet work
// and decisions that can wait use the same attention rule as the existing view.
func Count(c *assistantwire.TaskListCounts, phase assistantwire.CoreTaskPhase, view assistantwire.TodoSummary, quiet bool) {
	if phase == assistantwire.CoreTaskPhaseDone || phase == assistantwire.CoreTaskPhaseCancelled {
		c.Closed++
		return
	}
	c.Open++
	if view.Section == assistantwire.TodoListSectionNeedsYou && !quiet {
		c.NeedsYou++
	}
}

// ExternalRun adapts a stored generic binding to the Core Task contract.
func ExternalRun(run *assistantwire.TodoExternalRun) *assistantwire.TaskExternalRun {
	if run == nil {
		return nil
	}
	return &assistantwire.TaskExternalRun{
		Source: assistantwire.TaskExternalRunSource(run.Source), RunID: assistantwire.TaskExternalRunID(run.RunID),
		Status: assistantwire.TaskExternalRunStatus(run.Status), UpdatedAt: run.UpdatedAt,
		Summary: assistantwire.TaskExternalRunSummary(run.Summary), URL: assistantwire.TaskExternalRunURL(run.URL),
	}
}
