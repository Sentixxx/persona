package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type sessionTreeExecutor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func lockSessionTreeMachine(ctx context.Context, tx pgx.Tx, machine string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "session-tree-machine:"+machine)
	return err
}

func countSessionTreeLiveChildren(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, machine string) (int, error) {
	var count int
	err := q.QueryRow(ctx, `SELECT count(*) FROM session_tree_nodes
		WHERE COALESCE(NULLIF(runtime_machine,''), machine_id)=$1 AND depth>0 AND resume_handle<>'' AND (NOT hibernated OR hibernating)`, machine).Scan(&count)
	return count, err
}

func (d *DB) SessionTreeGetByHandle(ctx context.Context, machine, handle string) (*proto.SessionTreeNode, error) {
	n, found, err := scanSessionTreeNode(d.pool.QueryRow(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE (machine_id=$1 OR runtime_machine=$1 OR machine_id='assistant' AND kind='project' AND root_machine=$1) AND resume_handle=$2 AND resume_handle<>'' ORDER BY updated_at DESC, session_id LIMIT 1`, machine, handle))
	if err != nil || !found {
		return nil, err
	}
	return &n, nil
}

// SessionTreeObserveRegisteredSessions marks pre-existing processes that published
// after their offline filing established a parent edge.
func (d *DB) SessionTreeObserveRegisteredSessions(ctx context.Context, machine string, live []string) error {
	if len(live) == 0 {
		return nil
	}
	_, err := d.pool.Exec(ctx, `UPDATE session_tree_nodes SET hibernated=false, resume_handle=session_id, updated_at=clock_timestamp()
		WHERE machine_id=$1 AND session_id=ANY($2) AND hibernated AND NOT observed AND NOT hibernating AND resume_handle=''
		  AND state NOT IN ('completed','failed','canceled','error')`, machine, live)
	return err
}

func (d *DB) SessionTreeClaimResume(ctx context.Context, node proto.SessionTreeNode, cap int, launch ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	var result proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if sessiontree.IsProjectSessionID(node.SessionID) {
			if _, err := tx.Exec(ctx, `LOCK TABLE session_tree_projects IN SHARE MODE`); err != nil {
				return err
			}
			var status string
			err := tx.QueryRow(ctx, `SELECT definition->>'status' FROM session_tree_projects
				WHERE (node_machine,node_session)=($1,$2)`, node.MachineID, node.SessionID).Scan(&status)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if status != "active" {
				return sessiontree.ErrInvalidState
			}
		}
		machine := sessiontree.RuntimeMachine(node)
		if err := lockSessionTreeMachine(ctx, tx, machine); err != nil {
			return err
		}
		cur, err := lockSessionTreeNode(ctx, tx, node.MachineID, node.SessionID)
		if err != nil {
			return err
		}
		if err := sessiontree.CheckResume(cur, node.UpdatedAt); err != nil {
			return err
		}
		if cur.Depth > 0 {
			count, err := countSessionTreeLiveChildren(ctx, tx, machine)
			if err != nil {
				return err
			}
			if count >= cap {
				return sessiontree.ErrMachineLiveCapExceeded
			}
		}
		nodes, err := listTreeNodesTx(ctx, tx, cur.RootMachineID, cur.RootSessionID)
		if err != nil {
			return err
		}
		if err := sessiontree.CheckResumeBudget(nodes, cur); err != nil {
			return err
		}
		hibernating, handle := true, cur.ResumeHandle
		if len(launch) != 0 {
			res := launch[0]
			if cur.Kind != proto.SessionTreeKindProject || cur.ResumeHandle != "" {
				return sessiontree.ErrInvalidState
			}
			if _, err := tx.Exec(ctx, `INSERT INTO session_tree_launches
				(operation_id, machine_id, session_id, target_session, phase, brief) VALUES ($1,$2,$3,$4,'reserved',$5)`,
				res.OperationID, cur.MachineID, cur.SessionID, res.Target, res.Brief); err != nil {
				return err
			}
			hibernating, handle = false, res.Target.String()
		}
		result, _, err = scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET hibernated=false, hibernating=$3, resume_handle=$4,
 runtime_machine=CASE WHEN kind='project' AND resume_handle='' THEN $5 ELSE runtime_machine END, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols, cur.MachineID, cur.SessionID, hibernating, handle, machine))
		return err
	})
	return result, err
}

func (d *DB) SessionTreeLaunches(ctx context.Context, operationID assistantwire.SessionTreeOperationID) ([]assistantwire.SessionTreeLaunchOperation, error) {
	rows, err := d.pool.Query(ctx, `SELECT operation_id, machine_id, session_id, target_session, phase, created_at, start_params
		FROM session_tree_launches WHERE ($1 <> '' AND operation_id=$1)
		OR ($1 = '' AND phase IN ('reserved', 'dispatched')) ORDER BY created_at`, operationID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.SessionTreeLaunchOperation, error) {
		var op assistantwire.SessionTreeLaunchOperation
		err := row.Scan(&op.OperationID, &op.MachineID, &op.SessionID, &op.Target, &op.Phase, &op.CreatedAt, &op.StartParams)
		return op, err
	})
}

func (d *DB) SessionTreeDispatchLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, expected time.Time, ws proto.SessionWorkspaceBinding, params ...json.RawMessage) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		n, err := lockSessionTreeNode(ctx, tx, op.MachineID.String(), op.SessionID.String())
		if err != nil {
			return err
		}
		if err := sessiontree.CheckRuntimeVersion(n, expected); err != nil || n.State.Terminal() {
			return sessiontree.ErrInvalidState
		}
		var raw json.RawMessage
		if len(params) != 0 {
			raw = params[0]
		}
		mark, err := tx.Exec(ctx, `UPDATE session_tree_launches SET phase='dispatched', start_params=$2 WHERE operation_id=$1 AND phase='reserved'`, op.OperationID, raw)
		if err != nil {
			return err
		}
		if mark.RowsAffected() != 1 {
			return sessiontree.ErrInvalidState
		}
		_, err = tx.Exec(ctx, `UPDATE session_tree_nodes SET workspace_path=$3, workspace_branch=$4, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2`, n.MachineID, n.SessionID, ws.Path, ws.Branch)
		return err
	})
}

// SessionTreeFinishLaunch stores the receipt and startup brief before spawn can be acknowledged.
func (d *DB) SessionTreeFinishLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle, failure string) (proto.SessionTreeNode, error) {
	var result proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		n, err := lockSessionTreeNode(ctx, tx, op.MachineID.String(), op.SessionID.String())
		if err != nil {
			return err
		}
		var phase, brief string
		err = tx.QueryRow(ctx, `SELECT phase, brief FROM session_tree_launches WHERE operation_id=$1`, op.OperationID).Scan(&phase, &brief)
		if err != nil {
			return err
		}
		if phase == assistantwire.SessionTreeLaunchStarted || phase == assistantwire.SessionTreeLaunchFailed {
			result = n
			return nil
		}
		if phase != op.Phase || (handle != "" && phase != assistantwire.SessionTreeLaunchDispatched) {
			return sessiontree.ErrInvalidState
		}
		state, hibernated := n.State, n.Hibernated
		phase = assistantwire.SessionTreeLaunchStarted
		if handle == "" {
			phase = assistantwire.SessionTreeLaunchFailed
			if !state.Terminal() {
				if sessiontree.IsProjectSessionID(n.SessionID) {
					hibernated = true
				} else {
					state = proto.SessionTreeStateFailed
				}
			}
		} else if !state.Terminal() {
			if err := insertSessionTreeBrief(ctx, tx, sessiontree.RuntimeMachine(n), handle, n.SessionID, brief); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE session_tree_launches SET phase=$2, brief='', start_params=NULL WHERE operation_id=$1`, op.OperationID, phase); err != nil {
			return err
		}
		result, _, err = scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET state=$3, resume_handle=$4, last_error=$5, hibernated=$6, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols, n.MachineID, n.SessionID, state, handle, failure, hibernated))
		return err
	})
	return result, err
}

func insertSessionTreeBrief(ctx context.Context, exec sessionTreeExecutor, machine, target, node, text string) error {
	if text == "" {
		return nil
	}
	_, err := exec.Exec(ctx, `INSERT INTO session_tree_briefs (machine_id,target_session,node_session,text) VALUES ($1,$2,$3,$4)
		ON CONFLICT (machine_id,target_session) DO NOTHING`, machine, target, node, text)
	return err
}

func (d *DB) SessionTreeBriefs(ctx context.Context, machine string) ([]assistantwire.SessionTreeBrief, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id,target_session,node_session,text FROM session_tree_briefs WHERE machine_id=$1`, machine)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.SessionTreeBrief, error) {
		var b assistantwire.SessionTreeBrief
		err := row.Scan(&b.Machine, &b.Target, &b.Node, &b.Text)
		return b, err
	})
}

func (d *DB) SessionTreeDeleteBrief(ctx context.Context, machine, target string) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM session_tree_briefs WHERE machine_id=$1 AND target_session=$2`, machine, target)
	return err
}

func insertSessionTreeEvent(ctx context.Context, exec sessionTreeExecutor, event proto.SessionTreeEvent) error {
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = exec.Exec(ctx, `INSERT INTO session_tree_events (parent_ref,node_ref,event) VALUES ($1,$2,$3)`, event.ParentRef, event.NodeRef, body)
	return err
}

func (d *DB) SessionTreeAddEvent(ctx context.Context, event proto.SessionTreeEvent) error {
	return insertSessionTreeEvent(ctx, d.pool, event)
}

func (d *DB) SessionTreeReadEvents(ctx context.Context, parent, node proto.EntityRef) ([]proto.SessionTreeEvent, error) {
	rows, err := d.pool.Query(ctx, `SELECT event FROM session_tree_events
		WHERE ($1='' OR parent_ref=$1) AND ($2='' OR node_ref=$2) ORDER BY id`, parent, node)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (proto.SessionTreeEvent, error) {
		var event proto.SessionTreeEvent
		err := row.Scan(&event)
		return event, err
	})
}
