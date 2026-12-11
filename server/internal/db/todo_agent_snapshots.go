package db

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// TodoAgentSnapshot retains binding display and history.
// ProjectionRemoved records a workspace removal that hides the membership from
// the task list. Ordinary release and dismissal keep the history visible.
type TodoAgentSnapshot struct {
	TodoAgentRow
	ProjectionRemoved bool `json:"projection_removed,omitempty"`
}

// retainTodoAgentSnapshot stores display/history snapshots beside the binding.
// The governed fields in the outer metadata always decide current membership.
func retainTodoAgentSnapshot(link TaskLinkRow, agent TodoAgentRow, current, removed bool) (TaskLinkRow, error) {
	fields := make(map[string]json.RawMessage)
	if err := json.Unmarshal(link.MetaJSON, &fields); err != nil {
		return link, err
	}
	if fields == nil {
		fields = make(map[string]json.RawMessage)
	}
	snapshot := TodoAgentSnapshot{TodoAgentRow: agent, ProjectionRemoved: removed}
	if current {
		fields["agent_snapshot"], _ = json.Marshal(snapshot)
	} else {
		var history []TodoAgentSnapshot
		if raw := fields["agent_history"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &history); err != nil {
				return link, err
			}
		}
		found := false
		for i, a := range history {
			if a.MachineID == agent.MachineID && a.SessionID == agent.SessionID {
				history[i] = snapshot
				found = true
				break
			}
		}
		if !found {
			history = append(history, snapshot)
		}
		sort.Slice(history, func(i, j int) bool {
			a, b := history[i], history[j]
			if a.MachineID != b.MachineID {
				return a.MachineID < b.MachineID
			}
			return a.SessionID < b.SessionID
		})
		fields["agent_history"], _ = json.Marshal(history)
	}
	var err error
	link.MetaJSON, err = json.Marshal(fields)
	return link, err
}

// prepareTodoAgentSnapshots retains the prior runtime generation on alias
// changes and keeps generic link actions on the same snapshot contract.
func prepareTodoAgentSnapshots(link TaskLinkRow, previous *TaskLinkRow) (TaskLinkRow, error) {
	if link.Kind != sessionTreeTodoLinkKind {
		return link, nil
	}
	identity, err := todoNodeProjectionIdentity(link)
	if err != nil {
		return link, err
	}
	if previous != nil {
		old, err := todoNodeProjectionIdentity(*previous)
		if err != nil {
			return link, err
		}
		if old != identity {
			a, exists, err := bindingAgentRow(*previous, old.MachineID, old.SessionID)
			if err != nil {
				return link, err
			}
			if exists {
				if a.ReleasedAt == nil {
					a.ReleasedAt = &link.UpdatedAt
				}
				link, err = retainTodoAgentSnapshot(link, a, false, false)
				if err != nil {
					return link, err
				}
			}
		}
	}
	var meta struct {
		Snapshot *TodoAgentSnapshot `json:"agent_snapshot"`
		LinkedAt *time.Time         `json:"linked_at"`
	}
	// Optional display corruption should not prevent a generic lifecycle action.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(link.MetaJSON, &fields); err != nil {
		return link, err
	}
	_ = json.Unmarshal(fields["agent_snapshot"], &meta.Snapshot)
	if err := json.Unmarshal(fields["linked_at"], &meta.LinkedAt); err != nil {
		return link, err
	}
	snapshot := TodoAgentSnapshot{}
	if meta.Snapshot != nil {
		snapshot = *meta.Snapshot
	}
	snapshot.TodoID, snapshot.MachineID, snapshot.SessionID = link.TaskID, identity.MachineID, identity.SessionID
	snapshot.LinkedAt = link.CreatedAt
	if meta.LinkedAt != nil {
		snapshot.LinkedAt = *meta.LinkedAt
	}
	if link.Label != "" {
		snapshot.Title = link.Label
	}
	if link.State == "confirmed" && link.Role == TaskLinkDelivery() && !bindingReleased(link.MetaJSON) {
		snapshot.ProjectionRemoved = false
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil || bytes.Equal(fields["agent_snapshot"], encoded) {
		return link, err
	}
	fields["agent_snapshot"] = encoded
	link.MetaJSON, err = json.Marshal(fields)
	return link, err
}

// removeTodoAgentSnapshotTx hides exactly the identity removed by workspace
// maintenance. The binding and history remain as governed records.
func removeTodoAgentSnapshotTx(ctx context.Context, tx pgx.Tx, link TaskLinkRow, agent TodoAgentRow) error {
	current, err := TaskLinksTx(tx).Lookup(ctx, link.TaskID, link.Kind, link.ExternalRef)
	if err != nil {
		return err
	}
	identity, err := todoNodeProjectionIdentity(current)
	if err != nil {
		return err
	}
	current, err = retainTodoAgentSnapshot(current, agent, identity.MachineID == agent.MachineID && identity.SessionID == agent.SessionID, true)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE task_links SET meta_json=$2 WHERE id=$1`, current.ID, current.MetaJSON)
	return err
}
