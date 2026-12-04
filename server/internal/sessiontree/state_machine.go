package sessiontree

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrInvalidTransition indicates that a requested state transition violates the SessionTree state machine.
// It wraps ErrInvalidState so callers checking errors.Is(err, ErrInvalidState) handle it uniformly.
var ErrInvalidTransition = fmt.Errorf("%w: invalid state transition", ErrInvalidState)

// IsPermanentNode reports whether the node is a durable coordinator (a pn_ project manager or main root)
// that must never enter a terminal state.
func IsPermanentNode(node proto.SessionTreeNode, isMainRoot bool) bool {
	return isMainRoot || IsProjectSessionID(node.SessionID)
}

// TransitionState validates and computes the next durable SessionTreeState for node under event.
//
// Authoritative transition matrix:
//   - active -> waiting | in_review | needs_you | retrying | completed | failed | error | canceled
//   - waiting | needs_you | in_review -> active | waiting | in_review | needs_you | completed | failed | canceled
//   - retrying -> active | error | failed | canceled; report(done) -> completed; turn_settled -> in_review
//   - terminal (completed | failed | error | canceled) -> ONLY waiting via explicit proto.EventReopen
//
// Permanent coordinators (pn_ project managers and the main root) may never enter terminal states;
// on proto.EventTurnErrored with a terminal error target they fall back to needs_you.
func TransitionState(node proto.SessionTreeNode, event proto.SessionTreeStateEvent, target proto.SessionTreeState) (proto.SessionTreeState, error) {
	return TransitionStateWithOptions(node, event, target, false)
}

// TransitionStateWithOptions validates and computes the next durable SessionTreeState using additional
// topology context (such as whether the node is the durable main root).
func TransitionStateWithOptions(node proto.SessionTreeNode, event proto.SessionTreeStateEvent, target proto.SessionTreeState, isMainRoot bool) (proto.SessionTreeState, error) {
	if !event.Valid() {
		return "", fmt.Errorf("%w: unknown state event %q", ErrInvalidTransition, event)
	}
	if !target.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidState, target)
	}
	from := node.State
	if !from.Valid() {
		return "", fmt.Errorf("%w: current state %q", ErrInvalidState, from)
	}

	permanent := IsPermanentNode(node, isMainRoot)

	// Permanent coordinator invariant: pn_ project managers and the main root never enter terminal states.
	if permanent && target.Terminal() {
		if !from.Terminal() && event == proto.EventTurnErrored && (target == proto.SessionTreeStateError || target == proto.SessionTreeStateFailed) {
			return proto.SessionTreeStateNeedsYou, nil
		}
		return "", fmt.Errorf("%w: permanent node %s cannot transition to terminal state %q on %s",
			ErrInvalidTransition, node.EntityRef(), target, event)
	}

	// Explicit reopen guard: only terminal -> waiting is allowed.
	if event == proto.EventReopen {
		if !from.Terminal() {
			return "", fmt.Errorf("%w: cannot reopen non-terminal state %q", ErrInvalidTransition, from)
		}
		if target != proto.SessionTreeStateWaiting {
			return "", fmt.Errorf("%w: reopen from %q must target waiting, got %q", ErrInvalidTransition, from, target)
		}
		return proto.SessionTreeStateWaiting, nil
	}

	// Explicit cancel guard: proto.EventCancel must target canceled.
	if event == proto.EventCancel && target != proto.SessionTreeStateCanceled {
		return "", fmt.Errorf("%w: cancel event must target canceled, got %q", ErrInvalidTransition, target)
	}

	// Idempotent self-transition is allowed for all non-reopen events (e.g. updating metadata/retry timer).
	if from == target {
		return target, nil
	}

	// Terminal states may only leave via proto.EventReopen (handled above).
	if from.Terminal() {
		return "", fmt.Errorf("%w: terminal state %q cannot transition to %q on %s (explicit reopen required)",
			ErrInvalidTransition, from, target, event)
	}

	// Permanent coordinators retrying an errored turn may land in needs_you or waiting when erroring out.
	if permanent && from == proto.SessionTreeStateRetrying && event == proto.EventTurnErrored &&
		(target == proto.SessionTreeStateNeedsYou || target == proto.SessionTreeStateWaiting) {
		return target, nil
	}

	// A worker may report completion while a retry is queued, or settle a retried
	// turn with changes ready for review. Both fence further automatic retries.
	if from == proto.SessionTreeStateRetrying &&
		((event == proto.EventReport && target == proto.SessionTreeStateCompleted) ||
			(event == proto.EventTurnSettled && target == proto.SessionTreeStateInReview)) {
		return target, nil
	}

	if !isAllowedNonTerminalTransition(from, target) {
		return "", fmt.Errorf("%w: cannot transition %q -> %q on %s", ErrInvalidTransition, from, target, event)
	}
	return target, nil
}

func isAllowedNonTerminalTransition(from, target proto.SessionTreeState) bool {
	switch from {
	case proto.SessionTreeStateActive:
		switch target {
		case proto.SessionTreeStateWaiting,
			proto.SessionTreeStateInReview,
			proto.SessionTreeStateNeedsYou,
			proto.SessionTreeStateRetrying,
			proto.SessionTreeStateCompleted,
			proto.SessionTreeStateFailed,
			proto.SessionTreeStateError,
			proto.SessionTreeStateCanceled:
			return true
		}
	case proto.SessionTreeStateWaiting, proto.SessionTreeStateNeedsYou, proto.SessionTreeStateInReview:
		switch target {
		case proto.SessionTreeStateActive,
			proto.SessionTreeStateWaiting,
			proto.SessionTreeStateInReview,
			proto.SessionTreeStateNeedsYou,
			proto.SessionTreeStateCompleted,
			proto.SessionTreeStateFailed,
			proto.SessionTreeStateCanceled:
			return true
		}
	case proto.SessionTreeStateRetrying:
		switch target {
		case proto.SessionTreeStateActive,
			proto.SessionTreeStateError,
			proto.SessionTreeStateFailed,
			proto.SessionTreeStateCanceled:
			return true
		}
	}
	return false
}

// ResumeState computes the durable state when a hibernated process resumes.
// Resuming a process preserves waiting / needs_you / in_review semantics instead of
// unconditionally overwriting to active; it only transitions to active when starting
// a new turn or recovering from retrying.
func ResumeState(node proto.SessionTreeNode, startingTurn bool) (proto.SessionTreeState, error) {
	if node.State.Terminal() {
		return "", fmt.Errorf("%w: cannot resume terminal state %q", ErrInvalidTransition, node.State)
	}
	target := node.State
	if startingTurn || node.State == proto.SessionTreeStateRetrying {
		target = proto.SessionTreeStateActive
	}
	return TransitionState(node, proto.EventResume, target)
}

func inferRuntimePatchEvent(patch proto.SessionTreeRuntimePatch, target proto.SessionTreeState) proto.SessionTreeStateEvent {
	switch {
	case target == proto.SessionTreeStateCompleted:
		return proto.EventReport
	case target == proto.SessionTreeStateCanceled:
		return proto.EventCancel
	case target == proto.SessionTreeStateRetrying || target == proto.SessionTreeStateError || target == proto.SessionTreeStateFailed:
		return proto.EventTurnErrored
	case patch.LastError != nil && *patch.LastError != "":
		return proto.EventTurnErrored
	case patch.Hibernated != nil && *patch.Hibernated:
		return proto.EventHibernate
	case patch.Hibernated != nil && !*patch.Hibernated:
		return proto.EventResume
	default:
		return proto.EventLiveStatusChanged
	}
}
