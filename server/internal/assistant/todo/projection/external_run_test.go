package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestExternalRunProjection(t *testing.T) {
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		status  assistantwire.TodoExternalRunStatus
		todosV2 bool
		phase   assistantwire.TodoPhase
		section assistantwire.TodoListSection
	}{
		{"running", assistantwire.TodoExternalRunStatusRunning, true, assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking},
		{"waiting", assistantwire.TodoExternalRunStatusWaiting, true, assistantwire.TodoPhaseWorking, assistantwire.TodoListSectionWorking},
		{"done", assistantwire.TodoExternalRunStatusDone, true, assistantwire.TodoPhaseReady, assistantwire.TodoListSectionJustFinished},
		{"failed", assistantwire.TodoExternalRunStatusFailed, true, assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo},
		{"feature off", assistantwire.TodoExternalRunStatusRunning, false, assistantwire.TodoPhaseTodo, assistantwire.TodoListSectionTodo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Facts{
				ID: "todo_external", Title: "Release", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
				TodosV2: tc.todosV2,
				ExternalRun: &assistantwire.TodoExternalRun{
					Source: "workflow", RunID: "run-1", Status: tc.status, Summary: "Checks", UpdatedAt: now.Add(-time.Minute),
				},
			}
			got := View(f, now)
			if got.Phase != tc.phase || got.Section != tc.section {
				t.Fatalf("view = %+v, want phase=%s section=%s", got, tc.phase, tc.section)
			}
		})
	}
}
