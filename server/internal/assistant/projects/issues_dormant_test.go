package projects

import (
	"testing"
	"time"
)

func TestFilterIssueWorkspaceDormant(t *testing.T) {
	now := time.Now().UTC()
	released := now.Add(-time.Hour)
	ws := issueWorkspace{
		Projects: []projectFolder{
			{routedProjectView: routedProjectView{RoutingProject: RoutingProject{ID: "p1", Name: "P1", Enabled: true}}, SessionCount: 3},
		},
		Issues: map[string][]projectIssue{
			"p1": {
				{
					ID: "todo_1", ProjectID: "p1", Title: "Issue 1",
					Runs: []issueRun{
						{MachineID: "m1", SessionID: "s-active", Active: true, State: "working"},
						{MachineID: "m1", SessionID: "s-released", Active: false, ReleasedAt: &released, State: "offline"},
						{MachineID: "m1", SessionID: "s-offline", Active: true, State: "offline"},
					},
				},
			},
		},
		Sessions: map[string][]issueSession{
			"p1": {
				{routedSessionRow: routedSessionRow{MachineID: "m1", SessionID: "s-active", State: "working"}},
				{routedSessionRow: routedSessionRow{MachineID: "m1", SessionID: "s-done", State: "done"}},
				{routedSessionRow: routedSessionRow{MachineID: "m1", SessionID: "s-offline", State: "offline"}},
			},
		},
	}

	activeOnly := filterIssueWorkspaceDormant(ws, false)
	if len(activeOnly.Issues["p1"][0].Runs) != 1 || activeOnly.Issues["p1"][0].Runs[0].SessionID != "s-active" {
		t.Fatalf("expected only active run when includeDormant=false, got %+v", activeOnly.Issues["p1"][0].Runs)
	}
	if activeOnly.Issues["p1"][0].DormantRunCount != 2 {
		t.Fatalf("expected dormant_run_count=2, got %d", activeOnly.Issues["p1"][0].DormantRunCount)
	}
	// "done" just finished its turn and stays listed; only the offline session is dormant.
	if len(activeOnly.Sessions["p1"]) != 2 || activeOnly.Projects[0].SessionCount != 2 || activeOnly.Projects[0].DormantSessionCount != 1 {
		t.Fatalf("expected 2 listed sessions (working, done) and 1 dormant, got sessions=%+v folder=%+v", activeOnly.Sessions["p1"], activeOnly.Projects[0])
	}

	withDormant := filterIssueWorkspaceDormant(ws, true)
	if len(withDormant.Issues["p1"][0].Runs) != 3 || withDormant.Issues["p1"][0].DormantRunCount != 2 {
		t.Fatalf("expected all 3 runs with dormant_run_count=2, got %+v", withDormant.Issues["p1"][0])
	}
	if len(withDormant.Sessions["p1"]) != 3 || withDormant.Projects[0].DormantSessionCount != 1 {
		t.Fatalf("expected all 3 sessions with dormant_session_count=1, got sessions=%+v folder=%+v", withDormant.Sessions["p1"], withDormant.Projects[0])
	}
}

func TestIsDormantSessionStateKeepsDone(t *testing.T) {
	for state, want := range map[string]bool{
		"working": false, "needs_you": false, "unread": false, "idle": false, "error": false,
		"done": false, " Done ": false,
		"offline": true, "completed": true, "canceled": true, "archived": true, "OFFLINE": true,
	} {
		if got := isDormantSessionState(state); got != want {
			t.Errorf("isDormantSessionState(%q) = %v, want %v", state, got, want)
		}
	}
}

func TestFilterIssueWorkspaceDormantKeepsJustFinishedRun(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ws := issueWorkspace{
		Projects: []projectFolder{{routedProjectView: routedProjectView{RoutingProject: RoutingProject{ID: "p1", Name: "P1", Enabled: true}}}},
		Issues: map[string][]projectIssue{
			"p1": {{
				ID: "todo_1", ProjectID: "p1", Title: "Issue 1",
				Runs: []issueRun{
					{MachineID: "m1", SessionID: "s-done", Active: true, State: "done", LinkedAt: now},
					{MachineID: "m1", SessionID: "s-completed", Active: true, State: "completed", LinkedAt: now.Add(-48 * time.Hour)},
				},
			}},
		},
		Sessions: map[string][]issueSession{"p1": {}},
	}
	got := filterIssueWorkspaceDormant(ws, false).Issues["p1"][0]
	if len(got.Runs) != 1 || got.Runs[0].SessionID != "s-done" || got.DormantRunCount != 1 {
		t.Fatalf("a run that just finished its turn stays listed and the ended run folds away, got %+v", got)
	}
}
