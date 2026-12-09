package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
)

// SupervisorShadowTask is the legacy assignment measured without changing it.
type SupervisorShadowTask struct {
	ID, Supervisor, Source string
	DoneAt                 *time.Time
}

// SupervisorShadowSnapshot is one consistent, read-only measurement. Settings
// contains only assistant identity settings and relevant node runtime markers.
type SupervisorShadowSnapshot struct {
	Tasks    []SupervisorShadowTask
	Nodes    []proto.SessionTreeNode
	Links    []TaskLinkRow
	Settings map[string]json.RawMessage
}

// SupervisorShadowSnapshot reads selected tasks against the complete topology
// and binding alias universe, identical for scoped and full-audit resolution.
// Empty id audits every open to-do, including unbound and unsupervised ones.
// Neither this method nor its caller needs to migrate, register or wake a node.
func (d *DB) SupervisorShadowSnapshot(ctx context.Context, id string) (SupervisorShadowSnapshot, error) {
	var out SupervisorShadowSnapshot
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT t.id,COALESCE(s.supervisor,''),COALESCE(s.supervisor_source,''),t.done_at
 FROM todos t LEFT JOIN todo_supervision s ON s.todo_id=t.id
 WHERE ($1='' AND (t.done_at IS NULL OR t.start_error<>'')) OR t.id=$1 ORDER BY t.id`, id)
		if err != nil {
			return err
		}
		out.Tasks, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (SupervisorShadowTask, error) {
			var t SupervisorShadowTask
			err := row.Scan(&t.ID, &t.Supervisor, &t.Source, &t.DoneAt)
			return t, err
		})
		if err != nil {
			return err
		}
		// Alias resolution is global, including imported parent references and
		// historical binding aliases. Pruning to sampled ancestors can hide either
		// the durable parent or a competing alias outside that ancestry. Both scoped
		// and full audit reads therefore use exactly the same complete alias universe.
		rows, err = tx.Query(ctx, `SELECT machine_id,session_id,parent_machine,parent_session,root_machine,kind,state,hibernated,resume_handle,runtime_machine
 FROM session_tree_nodes ORDER BY machine_id,session_id`)
		if err != nil {
			return err
		}
		out.Nodes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (proto.SessionTreeNode, error) {
			var n proto.SessionTreeNode
			err := row.Scan(&n.MachineID, &n.SessionID, &n.ParentMachineID, &n.ParentSessionID, &n.RootMachineID, &n.Kind, &n.State, &n.Hibernated, &n.ResumeHandle, &n.RuntimeMachine)
			return n, err
		})
		if err != nil {
			return err
		}
		settings := []string{"assistant", "assistant.directions", "assistant.supervision_roles"}
		for _, n := range out.Nodes {
			settings = append(settings, "node_model."+n.MachineID+"."+n.SessionID)
			if n.ResumeHandle != "" {
				machine := string(n.RuntimeMachine)
				if machine == "" {
					machine = n.MachineID
				}
				settings = append(settings, "node_model."+machine+"."+n.ResumeHandle)
			}
		}
		rows, err = tx.Query(ctx, `SELECT `+taskLinkColumns+` FROM task_links WHERE kind='session_tree_node' ORDER BY task_id,id`)
		if err != nil {
			return err
		}
		out.Links, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskLinkRow, error) { return scanTaskLink(row) })
		if err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT key,value FROM settings WHERE key=ANY($1::text[])`, settings)
		if err != nil {
			return err
		}
		defer rows.Close()
		out.Settings = map[string]json.RawMessage{}
		for rows.Next() {
			var key string
			var value json.RawMessage
			if err := rows.Scan(&key, &value); err != nil {
				return err
			}
			out.Settings[key] = value
		}
		return rows.Err()
	})
	return out, err
}
