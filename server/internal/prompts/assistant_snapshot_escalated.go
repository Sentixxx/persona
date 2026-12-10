package prompts

import "time"

// SnapshotEscalatedOutcome is a recent terminal outcome of an ask_escalate card (answered, withdrawn, or expired)
// surfaced passively in the next live snapshot without proactively waking the assistant.
type SnapshotEscalatedOutcome struct {
	InteractionID string
	SessionTitle  string
	TodoID        string
	State         string
	Answer        string
	At            time.Time
}

// SnapshotExecutionPool is one node pool in the snapshot index.
type SnapshotExecutionPool struct {
	ID, Name string
}
