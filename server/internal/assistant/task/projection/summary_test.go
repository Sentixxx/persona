package projection

import (
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSummaryShowsFailedSupervisedStartAsIdle(t *testing.T) {
	failedAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		state *assistantwire.TodoDisplayState
	}{
		{"legacy", nil},
		{"canonical", &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: "start_failed", Section: "working"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := todoview.Facts{
				CreatedAt: failedAt.Add(-time.Hour), UpdatedAt: failedAt, DoneAt: &failedAt, StartError: "Agent did not start",
				Canonical: tc.state, Supervision: &todoview.Supervision{Supervisor: "owner"},
			}
			for _, elapsed := range []time.Duration{time.Minute, 49 * time.Hour} {
				view := todoview.View(facts, failedAt.Add(elapsed))
				summary := Summary("assistant", "task", "Task", failedAt, view, "", nil, false, nil)
				if summary.Phase != assistantwire.CoreTaskPhaseIdle {
					t.Errorf("after %v: phase = %q, want idle", elapsed, summary.Phase)
				}
				facts.Supervision.State = "pending_review"
			}
		})
	}
}

func TestSummaryUsesCurrentExecutionAfterAFailedStart(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	failedAt := now.Add(-time.Hour)
	for _, tc := range []struct {
		execution assistantwire.TodoExecutionCode
		section   assistantwire.TodoDisplaySection
		phase     assistantwire.CoreTaskPhase
	}{
		{"queued", "todo", assistantwire.CoreTaskPhaseIdle},
		{"running", "working", assistantwire.CoreTaskPhaseWorking},
		{"start_failed", "needs_you", assistantwire.CoreTaskPhaseNeedsYou},
	} {
		facts := todoview.Facts{StartError: "Previous Agent did not start", DoneAt: &failedAt, UpdatedAt: now,
			Canonical: &assistantwire.TodoDisplayState{Lifecycle: "open", ExecutionState: tc.execution, Section: tc.section}}
		summary := Summary("assistant", "task", "Task", now, todoview.View(facts, now), string(tc.section), nil, false, nil)
		if summary.Phase != tc.phase {
			t.Errorf("%s: phase = %q, want %q", tc.execution, summary.Phase, tc.phase)
		}
	}
}
