package proto

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// These legacy shapes deliberately keep the pre-C16 field order, names and tags. They are the byte-for-byte oracle for
// the named string types and the value timestamps below.
type legacyWorkflow struct {
	TaskID        string                `json:"task_id"`
	RunID         string                `json:"run_id,omitempty"`
	Name          string                `json:"name,omitempty"`
	Summary       string                `json:"summary,omitempty"`
	Status        string                `json:"status"`
	Running       bool                  `json:"running"`
	Phases        []string              `json:"phases,omitempty"`
	Phase         string                `json:"phase,omitempty"`
	PhaseIndex    int                   `json:"phase_index,omitempty"`
	PhaseCount    int                   `json:"phase_count,omitempty"`
	ToolUseID     string                `json:"tool_use_id,omitempty"`
	PhaseStats    []WorkflowPhaseStats  `json:"phase_stats,omitempty"`
	AgentsStarted int                   `json:"agents_started"`
	AgentsDone    int                   `json:"agents_done"`
	AgentsFailed  int                   `json:"agents_failed,omitempty"`
	AgentsRunning int                   `json:"agents_running"`
	Tokens        int                   `json:"tokens,omitempty"`
	Calls         int                   `json:"calls,omitempty"`
	StartedAt     time.Time             `json:"started_at"`
	EndedAt       *time.Time            `json:"ended_at,omitempty"`
	UpdatedAt     time.Time             `json:"updated_at,omitempty"`
	Error         string                `json:"error,omitempty"`
	Agents        []legacyWorkflowAgent `json:"agents,omitempty"`
}

type legacyWorkflowAgent struct {
	ID         string        `json:"id"`
	SessionID  string        `json:"session_id"`
	Label      string        `json:"label,omitempty"`
	Phase      string        `json:"phase,omitempty"`
	Running    bool          `json:"running"`
	Status     string        `json:"status"`
	StartedAt  time.Time     `json:"started_at,omitempty"`
	EndedAt    *time.Time    `json:"ended_at,omitempty"`
	UpdatedAt  time.Time     `json:"updated_at,omitempty"`
	LastText   string        `json:"last_text,omitempty"`
	Model      string        `json:"model,omitempty"`
	LatestTool *WorkflowTool `json:"latest_tool,omitempty"`
	Tokens     int           `json:"tokens,omitempty"`
	Calls      int           `json:"calls,omitempty"`
}

func legacyTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func legacyWorkflowOf(w Workflow) legacyWorkflow {
	agents := make([]legacyWorkflowAgent, len(w.Agents))
	for i, a := range w.Agents {
		agents[i] = legacyWorkflowAgent{
			ID: string(a.ID), SessionID: string(a.SessionID), Label: a.Label, Phase: string(a.Phase), Running: a.Running,
			Status: string(a.Status), StartedAt: a.StartedAt, EndedAt: legacyTime(a.EndedAt), UpdatedAt: a.UpdatedAt,
			LastText: a.LastText, Model: a.Model, LatestTool: a.LatestTool, Tokens: a.Tokens, Calls: a.Calls,
		}
	}
	return legacyWorkflow{
		TaskID: string(w.TaskID), RunID: string(w.RunID), Name: w.Name, Summary: w.Summary, Status: string(w.Status),
		Running: w.Running, Phases: w.Phases, Phase: string(w.Phase), PhaseIndex: w.PhaseIndex, PhaseCount: w.PhaseCount,
		ToolUseID: string(w.ToolUseID), PhaseStats: w.PhaseStats, AgentsStarted: w.AgentsStarted, AgentsDone: w.AgentsDone,
		AgentsFailed: w.AgentsFailed, AgentsRunning: w.AgentsRunning, Tokens: w.Tokens, Calls: w.Calls,
		StartedAt: w.StartedAt, EndedAt: legacyTime(w.EndedAt), UpdatedAt: w.UpdatedAt, Error: w.Error, Agents: agents,
	}
}

func TestWorkflowFieldTypes(t *testing.T) {
	var w Workflow
	var a WorkflowAgent
	var (
		_ *BackgroundTaskID    = &w.TaskID
		_ *WorkflowRunID       = &w.RunID
		_ *WorkflowStatus      = &w.Status
		_ *WorkflowPhase       = &w.Phase
		_ *WorkflowToolUseID   = &w.ToolUseID
		_ *time.Time           = &w.EndedAt
		_ *string              = &w.Error
		_ *WorkflowAgentID     = &a.ID
		_ *wireids.SessionID   = &a.SessionID
		_ *WorkflowPhase       = &a.Phase
		_ *WorkflowAgentStatus = &a.Status
		_ *time.Time           = &a.EndedAt
	)
	if w.TaskID.String() != "" || w.RunID.String() != "" || w.ToolUseID.String() != "" ||
		w.Phase.String() != "" || a.ID.String() != "" || a.SessionID.String() != "" {
		t.Fatal("zero IDs and phases must retain their empty wire strings")
	}
}

func TestWorkflowKnownAndUnknownStatuses(t *testing.T) {
	for _, status := range WorkflowStatuses {
		if !status.Valid() {
			t.Errorf("WorkflowStatuses contains invalid %q", status)
		}
	}
	for _, status := range WorkflowAgentStatuses {
		if !status.Valid() {
			t.Errorf("WorkflowAgentStatuses contains invalid %q", status)
		}
	}
	if WorkflowStatus("future-run-state").Valid() || WorkflowAgentStatus("future-agent-state").Valid() {
		t.Fatal("unknown statuses must not be valid")
	}
}

func TestWorkflowWireJSONMatchesLegacyBytes(t *testing.T) {
	started := time.Date(2026, 2, 3, 4, 5, 6, 123456789, time.UTC)
	ended := started.Add(93 * time.Second)
	w := Workflow{
		TaskID: "task-42", RunID: "wf-run-42", Name: "example-audit", Summary: "check the example",
		Status: WorkflowFailed, Running: false, Phases: []string{"Review", "Verify"}, Phase: "Verify", PhaseIndex: 2,
		PhaseCount: 2, ToolUseID: "call-42",
		PhaseStats:    []WorkflowPhaseStats{{Title: "Review", Started: 1, Done: 1, Running: 0}},
		AgentsStarted: 1, AgentsDone: 1, AgentsFailed: 1, AgentsRunning: 0, Tokens: 321, Calls: 7,
		StartedAt: started, EndedAt: ended, UpdatedAt: ended.Add(time.Second), Error: "example failure",
		Agents: []WorkflowAgent{{
			ID: "agent-42", SessionID: "session-agent-42", Label: "reviewer", Phase: "Review", Running: false,
			Status: WorkflowAgentDone, StartedAt: started, EndedAt: ended, UpdatedAt: ended, LastText: "done",
			Model: "example-model", LatestTool: &WorkflowTool{ID: "tool-42", Name: "Read", Summary: "read a file"},
			Tokens: 321, Calls: 7,
		}},
	}
	got, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal typed: %v", err)
	}
	want, err := json.Marshal(legacyWorkflowOf(w))
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("wire bytes changed:\n got: %s\nwant: %s", got, want)
	}
	if !strings.Contains(string(got), `"error":"example failure"`) {
		t.Fatalf("Error must remain a JSON string: %s", got)
	}
	if !strings.Contains(string(got), `"ended_at":"2026-02-03T04:06:39.123456789Z"`) {
		t.Fatalf("nonzero timestamps must retain RFC3339Nano bytes: %s", got)
	}
	var decoded Workflow
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("unmarshal typed: %v", err)
	}
	if decoded.TaskID != w.TaskID || decoded.RunID != w.RunID || decoded.Status != w.Status ||
		decoded.ToolUseID != w.ToolUseID || decoded.EndedAt.Format(time.RFC3339Nano) != w.EndedAt.Format(time.RFC3339Nano) ||
		len(decoded.Agents) != 1 || decoded.Agents[0].ID != w.Agents[0].ID ||
		decoded.Agents[0].SessionID != w.Agents[0].SessionID || decoded.Agents[0].Status != w.Agents[0].Status {
		t.Fatalf("typed round-trip mismatch: got %+v, want %+v", decoded, w)
	}
	again, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("marshal decoded: %v", err)
	}
	if !bytes.Equal(again, got) {
		t.Fatalf("typed JSON round-trip changed bytes:\n got: %s\nwant: %s", again, got)
	}
}

func TestWorkflowZeroEndedAtIsOmittedAndMatchesLegacyNil(t *testing.T) {
	w := Workflow{
		TaskID: "task-running", Status: WorkflowRunning, Running: true,
		Agents: []WorkflowAgent{{ID: "agent-running", SessionID: "session-running", Status: WorkflowAgentRunning, Running: true}},
	}
	got, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal typed: %v", err)
	}
	want, err := json.Marshal(legacyWorkflowOf(w))
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("zero/nil wire bytes changed:\n got: %s\nwant: %s", got, want)
	}
	if bytes.Contains(got, []byte(`"ended_at"`)) {
		t.Fatalf("zero EndedAt must be omitted at both levels: %s", got)
	}
}

func TestWorkflowUnknownStringsRoundTripExactly(t *testing.T) {
	raw := []byte(`{"task_id":"task-future","run_id":"wf-future","status":"future-run-state","running":false,` +
		`"phase":"future phase","tool_use_id":"call-future","agents_started":0,"agents_done":0,"agents_running":0,` +
		`"started_at":"0001-01-01T00:00:00Z","updated_at":"0001-01-01T00:00:00Z",` +
		`"agents":[{"id":"agent-future","session_id":"session-future",` +
		`"phase":"future agent phase","running":false,"status":"future-agent-state",` +
		`"started_at":"0001-01-01T00:00:00Z","updated_at":"0001-01-01T00:00:00Z"}]}`)
	var w Workflow
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if w.Status != WorkflowStatus("future-run-state") || w.Phase != WorkflowPhase("future phase") ||
		len(w.Agents) != 1 || w.Agents[0].Phase != WorkflowPhase("future agent phase") ||
		w.Agents[0].Status != WorkflowAgentStatus("future-agent-state") {
		t.Fatalf("unknown strings were not retained: %+v", w)
	}
	got, err := json.Marshal(w)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("unknown strings did not round-trip exactly:\n got: %s\nwant: %s", got, raw)
	}
}
