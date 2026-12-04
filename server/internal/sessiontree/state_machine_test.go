package sessiontree_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestTerminalStateRequiresExplicitReopen(t *testing.T) {
	states := []proto.SessionTreeState{proto.SessionTreeStateActive, proto.SessionTreeStateWaiting, proto.SessionTreeStateInReview, proto.SessionTreeStateNeedsYou, proto.SessionTreeStateRetrying, proto.SessionTreeStateCompleted, proto.SessionTreeStateFailed, proto.SessionTreeStateError, proto.SessionTreeStateCanceled}
	for _, from := range states[5:] {
		for _, to := range states {
			n := proto.SessionTreeNode{State: from}
			_, err := sessiontree.TransitionState(n, proto.EventUserTransition, to)
			if (err == nil) != (from == to) {
				t.Errorf("%s -> %s: %v", from, to, err)
			}
			got, err := sessiontree.TransitionState(n, proto.EventReopen, to)
			if to == proto.SessionTreeStateWaiting {
				if err != nil || got != to {
					t.Errorf("reopen %s: %s, %v", from, got, err)
				}
			} else if !errors.Is(err, sessiontree.ErrInvalidState) {
				t.Errorf("reopen %s -> %s: %v", from, to, err)
			}
		}
	}
}

func TestControlledNonTerminalTransitions(t *testing.T) {
	for _, tc := range []struct {
		from, to proto.SessionTreeState
		allowed  bool
	}{
		{proto.SessionTreeStateActive, proto.SessionTreeStateRetrying, true},
		{proto.SessionTreeStateWaiting, proto.SessionTreeStateRetrying, false},
		{proto.SessionTreeStateRetrying, proto.SessionTreeStateInReview, false},
		{proto.SessionTreeStateRetrying, proto.SessionTreeStateActive, true},
		{proto.SessionTreeStateInReview, proto.SessionTreeStateCompleted, true},
	} {
		_, err := sessiontree.TransitionState(proto.SessionTreeNode{State: tc.from}, proto.EventUserTransition, tc.to)
		if (err == nil) != tc.allowed {
			t.Errorf("%s -> %s: %v", tc.from, tc.to, err)
		}
	}
	n := proto.SessionTreeNode{State: proto.SessionTreeStateActive}
	for _, event := range []proto.SessionTreeStateEvent{proto.EventReopen, proto.EventCancel, "unknown"} {
		if _, err := sessiontree.TransitionState(n, event, proto.SessionTreeStateWaiting); !errors.Is(err, sessiontree.ErrInvalidState) {
			t.Errorf("event %s: %v", event, err)
		}
	}
}

func TestPermanentCoordinatorRuntimeGuard(t *testing.T) {
	for _, tc := range []struct {
		session string
		main    bool
	}{{"pn_project", false}, {"root", true}} {
		n := proto.SessionTreeNode{SessionID: tc.session, State: proto.SessionTreeStateActive}
		opts := tc.main
		target := proto.SessionTreeStateCompleted
		if _, err := sessiontree.ApplyRuntimePatchWithOptions(n, proto.SessionTreeRuntimePatch{State: &target}, time.Now(), opts); !errors.Is(err, sessiontree.ErrInvalidState) {
			t.Fatalf("completed permanent coordinator: %v", err)
		}
		target = proto.SessionTreeStateError
		got, err := sessiontree.ApplyRuntimePatchWithOptions(n, proto.SessionTreeRuntimePatch{State: &target}, time.Now(), opts)
		if err != nil || got.State != proto.SessionTreeStateNeedsYou {
			t.Fatalf("failed coordinator = %s, %v", got.State, err)
		}
	}
}

func TestResumePreservesDurableIntent(t *testing.T) {
	for _, state := range []proto.SessionTreeState{proto.SessionTreeStateWaiting, proto.SessionTreeStateNeedsYou, proto.SessionTreeStateInReview} {
		n := proto.SessionTreeNode{State: state, Hibernated: true}
		got, err := sessiontree.ResumeState(n, false)
		if err != nil || got != state {
			t.Errorf("resume %s = %s, %v", state, got, err)
		}
		got, err = sessiontree.ResumeState(n, true)
		if err != nil || got != proto.SessionTreeStateActive {
			t.Errorf("new turn %s = %s, %v", state, got, err)
		}
	}
}

func TestRetryCanFinishOnlyThroughLifecycleEvents(t *testing.T) {
	n := proto.SessionTreeNode{State: proto.SessionTreeStateRetrying}
	for _, tc := range []struct {
		event  proto.SessionTreeStateEvent
		target proto.SessionTreeState
	}{
		{proto.EventReport, proto.SessionTreeStateCompleted},
		{proto.EventTurnSettled, proto.SessionTreeStateInReview},
	} {
		got, err := sessiontree.TransitionState(n, tc.event, tc.target)
		if err != nil || got != tc.target {
			t.Fatalf("%s -> %s: %v", tc.event, got, err)
		}
		if _, err := sessiontree.TransitionState(n, proto.EventUserTransition, tc.target); !errors.Is(err, sessiontree.ErrInvalidState) {
			t.Fatalf("user transition bypassed lifecycle: %v", err)
		}
	}
}
