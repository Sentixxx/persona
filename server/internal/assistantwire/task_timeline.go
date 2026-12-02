package assistantwire

import "time"

// TaskEventKind identifies a recorded lifecycle fact for one task.
type TaskEventKind string

const (
	TaskEventCreated   TaskEventKind = "created"
	TaskEventStarted   TaskEventKind = "started"
	TaskEventDelivered TaskEventKind = "delivered"
	TaskEventClosed    TaskEventKind = "closed"
	TaskEventCancelled TaskEventKind = "cancelled"
	TaskEventReopened  TaskEventKind = "reopened"
)

type TaskCauseKind string
type TaskCauseID string

const (
	TaskCauseTask        TaskCauseKind = "task"
	TaskCauseDecision    TaskCauseKind = "decision"
	TaskCauseGate        TaskCauseKind = "gate"
	TaskCauseExternalRun TaskCauseKind = "external_run"
)

type TaskCauseRef struct {
	Kind TaskCauseKind `json:"kind"`
	ID   TaskCauseID   `json:"id"`
}

type TaskLifecycleEvent struct {
	Kind     TaskEventKind `json:"kind"`
	At       time.Time     `json:"at"`
	CauseRef *TaskCauseRef `json:"cause_ref,omitempty"`
}

type TaskTimeline struct {
	ID      TaskID               `json:"id"`
	Manager TaskManagerID        `json:"manager"`
	Events  []TaskLifecycleEvent `json:"events"`
}
