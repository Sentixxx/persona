package db

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// TodoAgentSnapshot retains binding history independently of legacy list visibility.
// ProjectionRemoved records a workspace operation that physically removed its
// compatibility row. Ordinary release and dismissal do not set it.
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

// captureTodoAgentSnapshotsTx reads only the identities this command changed.
// No parent or agent locks are added after the writer's ordered lock set.
func captureTodoAgentSnapshotsTx(ctx context.Context, exec dbExec, link TaskLinkRow, previous *TaskLinkRow) (TaskLinkRow, error) {
	if link.Kind != sessionTreeTodoLinkKind {
		return link, nil
	}
	tx, ok := exec.(pgx.Tx)
	if !ok {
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
			rows, err := todoAgentBindingsTx(ctx, tx, `todo_id=$1 AND machine_id=$2 AND session_id=$3`, link.TaskID, old.MachineID, old.SessionID)
			if err != nil {
				return link, err
			}
			for _, a := range rows {
				link, err = retainTodoAgentSnapshot(link, a, false, false)
				if err != nil {
					return link, err
				}
			}
		}
	}
	rows, err := todoAgentBindingsTx(ctx, tx, `todo_id=$1 AND machine_id=$2 AND session_id=$3`, link.TaskID, identity.MachineID, identity.SessionID)
	if err != nil {
		return link, err
	}
	for _, a := range rows {
		link, err = retainTodoAgentSnapshot(link, a, true, false)
		if err != nil {
			return link, err
		}
	}
	_, err = exec.Exec(ctx, `UPDATE task_links SET meta_json=$2 WHERE id=$1`, link.ID, link.MetaJSON)
	return link, err
}

// removeTodoAgentSnapshotTx hides exactly the compatibility identity removed by
// workspace maintenance, retaining its snapshot and the binding's lifecycle.
// Its parent/link locks were already acquired by the binding writer.
func removeTodoAgentSnapshotTx(ctx context.Context, tx pgx.Tx, agent TodoAgentRow) error {
	key, err := findTodoNodeKeyTx(ctx, tx, sessiontree.NodeKey{MachineID: agent.MachineID, SessionID: agent.SessionID})
	if err != nil {
		return err
	}
	link, err := TaskLinksTx(tx).Lookup(ctx, agent.TodoID, sessionTreeTodoLinkKind, SessionTreeTodoLinkRef(key.MachineID, key.SessionID))
	if err != nil {
		return err
	}
	identity, err := todoNodeProjectionIdentity(link)
	if err != nil {
		return err
	}
	current := identity.MachineID == agent.MachineID && identity.SessionID == agent.SessionID
	link, err = retainTodoAgentSnapshot(link, agent, current, true)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE task_links SET meta_json=$2 WHERE id=$1`, link.ID, link.MetaJSON)
	return err
}
