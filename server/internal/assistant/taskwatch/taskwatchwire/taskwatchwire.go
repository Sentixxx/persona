// Package taskwatchwire holds the plain data of task watches (docs/assistant/task-watches.md): what a caller binds,
// what is stored and routed, the merge request snapshot, and the command provider protocol's request and response.
//
//persona:layer contract
package taskwatchwire

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// WatchID names one task watch.
type WatchID string

// Spec is what a caller asks to watch: a kind, its target and the condition that makes a change an event.
type Spec struct {
	Kind      string          `json:"kind"`
	Target    json.RawMessage `json:"target"`
	Condition Condition       `json:"condition,omitzero"`
}

// Condition narrows which changes become events. On names the change kinds a provider documents ("reply" for a thread;
// "any", "ci_failed", "approved", "terminal" and the like for a merge request); empty means the provider's default.
// ExcludeSenders drops replies from these sender IDs (a thread watch).
type Condition struct {
	On             []string `json:"on,omitempty"`
	ExcludeSenders []string `json:"exclude_senders,omitempty"`
}

// Change is one field of a structured change summary.
type Change struct {
	Field string `json:"field"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
}

// Event is one observed change of a watched object. Key names it: the same key is never routed twice.
type Event struct {
	Key       string    `json:"key"`
	Summary   string    `json:"summary"`
	Changes   []Change  `json:"changes,omitempty"`
	At        time.Time `json:"at"`
	Delivered bool      `json:"delivered,omitempty"`
}

// Watch is one bound watch.
type Watch struct {
	ID        WatchID         `json:"id"`
	TodoID    wireids.TodoID  `json:"todo_id"`
	Kind      string          `json:"kind"`
	TargetKey string          `json:"target_key"`
	Target    json.RawMessage `json:"target"`
	Condition Condition       `json:"condition,omitzero"`
	Cursor    json.RawMessage `json:"cursor,omitempty"`
	Pending   *Event          `json:"pending,omitempty"`
	Status    string          `json:"status"`
	Ended     string          `json:"ended_reason,omitempty"`
	Version   int64           `json:"-"`
	CreatedBy string          `json:"created_by,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	CheckedAt time.Time       `json:"checked_at,omitzero"`
	LastError string          `json:"last_error,omitempty"`
	FiredAt   time.Time       `json:"fired_at,omitzero"`
	Fires     int             `json:"fires,omitempty"`
}

// Observation is what one provider read found: the cursor to keep and the event, nil when nothing matched.
type Observation struct {
	Cursor json.RawMessage
	Event  *Event
}

// MRSnapshot is one merge/pull request's observable state in the provider-neutral vocabulary. An empty field is
// unknown (the host cannot tell) and never counts as a change.
//
//	State      open, merged, closed
//	CI         none, pending, running, success, failed, canceled, skipped, manual
//	Review     none, pending, approved, changes_requested
//	Approvals  the number of approvals, -1 unknown
type MRSnapshot struct {
	State     string `json:"state,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	CI        string `json:"ci,omitempty"`
	Review    string `json:"review,omitempty"`
	Approvals int    `json:"approvals"`
}

// CommandProtocolVersion is the version CommandRequest carries.
const CommandProtocolVersion = 1

// CommandConfig is one configured provider program (manager.json watch_providers).
type CommandConfig struct {
	Name           string   `json:"name"`
	Kinds          []string `json:"kinds"`
	Hosts          []string `json:"hosts,omitempty"`
	Command        []string `json:"command"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// CommandRequest is what the program reads on stdin.
type CommandRequest struct {
	Version   int             `json:"version"`
	Op        string          `json:"op"`
	Kind      string          `json:"kind"`
	Target    json.RawMessage `json:"target"`
	Condition Condition       `json:"condition,omitzero"`
	Cursor    json.RawMessage `json:"cursor,omitempty"`
}

// CommandEvent is a change the program reports for an extension_watch.
type CommandEvent struct {
	Key     string   `json:"key"`
	Summary string   `json:"summary"`
	Changes []Change `json:"changes,omitempty"`
}

// CommandResponse is what the program writes on stdout.
type CommandResponse struct {
	Snapshot *MRSnapshot     `json:"snapshot,omitempty"`
	Cursor   json.RawMessage `json:"cursor,omitempty"`
	Event    *CommandEvent   `json:"event,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// ToolArgs are the tool's arguments.
type ToolArgs struct {
	Action    string          `json:"action"`
	TodoID    wireids.TodoID  `json:"todo_id"`
	WatchID   WatchID         `json:"watch_id,omitempty"`
	Kind      string          `json:"kind,omitempty"`
	Target    json.RawMessage `json:"target,omitempty"`
	Condition Condition       `json:"condition,omitzero"`
}
