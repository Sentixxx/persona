package linksstore

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// DecodeTodoNodeExecution reads only execution identity and lifecycle. Optional
// display annotations can never remove an execution guard or change ownership.
func (Policy) DecodeTodoNodeExecution(link db.TaskLinkRow) db.TodoNodeExecution {
	e := db.TodoNodeExecution{TaskID: link.TaskID, NodeRef: link.ExternalRef, LinkedAt: link.CreatedAt}
	machine, session, ok := strings.Cut(link.ExternalRef, "/")
	invalid := func() db.TodoNodeExecution {
		e.Quarantined = link.Role == db.TaskLinkDelivery() && link.State == "confirmed"
		return e
	}
	if !ok || machine == "" || session == "" {
		return invalid()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(link.MetaJSON, &fields) != nil || fields == nil {
		return invalid()
	}
	for name, dest := range map[string]*string{"agent_machine_id": &machine, "agent_session_id": &session} {
		if raw, exists := fields[name]; exists {
			var value string
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
				return invalid()
			}
			if value != "" {
				*dest = value
			}
		}
	}
	var lifecycle struct {
		LinkedAt    *time.Time `json:"linked_at"`
		ReleasedAt  *time.Time `json:"released_at"`
		DismissedAt *time.Time `json:"dismissed_at"`
	}
	// This shape intentionally contains no display/history/provenance fields.
	if json.Unmarshal(link.MetaJSON, &lifecycle) != nil {
		return invalid()
	}
	e.MachineID, e.SessionID = machine, session
	if lifecycle.LinkedAt != nil {
		e.LinkedAt = *lifecycle.LinkedAt
	}
	e.ReleasedAt, e.DismissedAt = lifecycle.ReleasedAt, lifecycle.DismissedAt
	if link.State != "confirmed" || link.Role != db.TaskLinkDelivery() {
		if e.ReleasedAt == nil {
			at := link.UpdatedAt
			e.ReleasedAt = &at
		}
	}
	if link.State == "rejected" && e.DismissedAt == nil {
		at := link.UpdatedAt
		if link.RejectedAt != nil {
			at = *link.RejectedAt
		}
		e.DismissedAt = &at
	}
	e.Valid = true
	e.Active = link.State == "confirmed" && link.Role == db.TaskLinkDelivery() && e.ReleasedAt == nil && e.DismissedAt == nil
	return e
}

// Optional fields degrade independently; a bad history entry does not discard a
// valid snapshot, the current execution membership, or other historical entries.
func readAgentDisplay(raw json.RawMessage) (agentBindingMetadata, bool) {
	var out agentBindingMetadata
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return out, true
	}
	bad := false
	for name, dest := range map[string]any{"source": &out.Source, "via": &out.Via, "start_error": &out.StartError} {
		if value, ok := fields[name]; ok && json.Unmarshal(value, dest) != nil {
			bad = true
		}
	}
	if value, ok := fields["agent_snapshot"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		var snapshot db.TodoAgentSnapshot
		if json.Unmarshal(value, &snapshot) != nil || (!snapshot.ProjectionRemoved && (snapshot.MachineID == "" || snapshot.SessionID == "")) {
			bad = true
		} else {
			out.Snapshot = &snapshot
		}
	}
	if value, ok := fields["agent_history"]; ok {
		var history []json.RawMessage
		if json.Unmarshal(value, &history) != nil {
			bad = true
		} else {
			for _, item := range history {
				var snapshot db.TodoAgentSnapshot
				if json.Unmarshal(item, &snapshot) != nil || snapshot.MachineID == "" || snapshot.SessionID == "" {
					bad = true
					continue
				}
				out.History = append(out.History, snapshot)
			}
		}
	}
	return out, bad
}
