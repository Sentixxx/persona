package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE session_tree_nodes SET hibernated=false, resume_handle=session_id, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=ANY($2) AND hibernated AND NOT observed AND NOT hibernating AND resume_handle=''
			  AND state NOT IN ('completed','failed','canceled','error')
			RETURNING `+sessionTreeCols, machine, live)
		if err != nil {
			return err
		}
		var updated []proto.SessionTreeNode
		for rows.Next() {
			n, ok, err := scanSessionTreeNode(rows)
			if err != nil {
				rows.Close()
				return err
			}
			if ok {
				updated = append(updated, n)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, n := range updated {
			if err := syncSessionTreeGraphNodeTx(ctx, tx, n); err != nil {
				return err
			}
		}
		return nil
	})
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
			if res.Resume {
				if _, err := tx.Exec(ctx, `INSERT INTO session_tree_launches
					(operation_id, machine_id, session_id, target_session, phase, brief, start_params, resume)
					VALUES ($1,$2,$3,$4,'dispatched','',$5,true)`, res.OperationID, cur.MachineID, cur.SessionID, res.Target, res.StartParams); err != nil {
					return err
				}
			} else {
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
		}
		result, _, err = scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET hibernated=false, hibernating=$3, resume_handle=$4,
 runtime_machine=CASE WHEN kind='project' AND resume_handle='' THEN $5 ELSE runtime_machine END, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols, cur.MachineID, cur.SessionID, hibernating, handle, machine))
		if err != nil {
			return err
		}
		return syncSessionTreeGraphNodeTx(ctx, tx, result)
	})
	return result, err
}

func (d *DB) SessionTreeLaunches(ctx context.Context, operationID assistantwire.SessionTreeOperationID) ([]assistantwire.SessionTreeLaunchOperation, error) {
	rows, err := d.pool.Query(ctx, `SELECT operation_id, machine_id, session_id, target_session, phase, created_at, start_params, resume
		FROM session_tree_launches WHERE ($1 <> '' AND operation_id=$1)
		OR ($1 = '' AND phase IN ('reserved', 'dispatched')) ORDER BY created_at`, operationID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.SessionTreeLaunchOperation, error) {
		var op assistantwire.SessionTreeLaunchOperation
		err := row.Scan(&op.OperationID, &op.MachineID, &op.SessionID, &op.Target, &op.Phase, &op.CreatedAt, &op.StartParams, &op.Resume)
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
		raw := op.StartParams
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
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes SET workspace_path=$3, workspace_branch=$4, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols, n.MachineID, n.SessionID, ws.Path, ws.Branch))
		if err != nil {
			return err
		}
		return syncSessionTreeGraphNodeTx(ctx, tx, updated)
	})
}

// SessionTreeFinishLaunch stores the receipt and startup brief before spawn can be acknowledged.
func (d *DB) SessionTreeFinishLaunch(ctx context.Context, op assistantwire.SessionTreeLaunchOperation, handle, failure string) (proto.SessionTreeNode, error) {
	var result proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		machine, session := op.MachineID.String(), op.SessionID.String()
		n, err := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: session})
		if err != nil {
			return err
		}
		root := treeRootKey(n)
		roots := []sessiontree.NodeKey{root}
		var oldID string
		var oldRoot sessiontree.NodeKey
		if n.PredecessorRef != "" && !op.Resume {
			oldID, _ = strings.CutPrefix(string(n.PredecessorRef), string(proto.SessionEntityRef(machine, "")))
			old, err := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: oldID})
			if err != nil {
				return err
			}
			oldRoot = treeRootKey(old)
			roots = append(roots, oldRoot)
			if old.Depth == 0 {
				roots = append(roots, sessiontree.KeyOf(n))
			}
		}
		if err := lockSessionTreeRoots(ctx, tx, roots); err != nil {
			return err
		}
		n, err = sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: session})
		if err != nil {
			return err
		}
		if treeRootKey(n) != root {
			return sessiontree.ErrInvalidState
		}
		var phase, brief string
		var resume bool
		err = tx.QueryRow(ctx, `SELECT phase, brief, resume FROM session_tree_launches WHERE operation_id=$1`, op.OperationID).Scan(&phase, &brief, &resume)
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
		if resume {
			phase = assistantwire.SessionTreeLaunchStarted
			if handle == "" {
				phase = assistantwire.SessionTreeLaunchFailed
			}
			if _, err := tx.Exec(ctx, `UPDATE session_tree_launches SET phase=$2, start_params=NULL WHERE operation_id=$1`, op.OperationID, phase); err != nil {
				return err
			}
			if err := moveSessionTreeBrief(ctx, tx, n, handle); err != nil {
				return err
			}
			state := n.State
			if handle != "" && !state.Terminal() {
				state = proto.SessionTreeStateActive
			}
			result, _, err = scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes SET
				state=$3, hibernated=($4=''), hibernating=false,
				resume_handle=COALESCE(NULLIF($4,''),resume_handle),
				hibernated_at=CASE WHEN $4='' THEN hibernated_at ELSE NULL END, updated_at=clock_timestamp()
				WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols, n.MachineID, n.SessionID, state, handle))
			if err != nil {
				return err
			}
			return syncSessionTreeGraphNodeTx(ctx, tx, result)
		}
		if n.PredecessorRef != "" {
			old, err := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: oldID})
			if err != nil {
				return err
			}
			if treeRootKey(old) != oldRoot {
				return sessiontree.ErrInvalidState
			}
			if err := finishSessionTreeContinuation(ctx, tx, old, &n, handle != ""); err != nil {
				return err
			}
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
			SET state=$3, resume_handle=$4, last_error=$5, hibernated=$6, predecessor_ref=$7, root_session=$8, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols, n.MachineID, n.SessionID, state, handle, failure, hibernated, n.PredecessorRef, n.RootSessionID))
		if err != nil {
			return err
		}
		if err := syncSessionTreeGraphNodeTx(ctx, tx, result); err != nil {
			return err
		}
		if n.PredecessorRef != "" {
			oldNode, oerr := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: oldID})
			if oerr != nil {
				return oerr
			}
			if err := syncSessionTreeGraphNodeTx(ctx, tx, oldNode); err != nil {
				return err
			}
			children, cerr := listTreeNodesTx(ctx, tx, result.RootMachineID, result.RootSessionID)
			if cerr != nil {
				return cerr
			}
			if err := syncSubtreeGraphNodesTx(ctx, tx, children); err != nil {
				return err
			}
		}
		return nil
	})
	return result, err
}

func finishSessionTreeContinuation(ctx context.Context, tx pgx.Tx, old proto.SessionTreeNode, next *proto.SessionTreeNode, started bool) error {
	if old.SuccessorRef == next.EntityRef() && !old.HandoverPending && old.State == proto.SessionTreeStateCompleted {
		// Pre-upgrade origin/core already completed old and moved its children in
		// SessionTreeContinueNode; keep that topology and let the launch receipt commit.
		return nil
	}
	if old.SuccessorRef != next.EntityRef() || !old.HandoverPending {
		return sessiontree.ErrInvalidState
	}
	samePosition := treeRootKey(old) == treeRootKey(*next) && old.Depth == next.Depth &&
		old.ParentMachineID == next.ParentMachineID && old.ParentSessionID == next.ParentSessionID
	if old.Depth == 0 && samePosition {
		next.RootSessionID = next.SessionID
	}
	if !started || !samePosition || old.State.Terminal() || next.State.Terminal() {
		next.PredecessorRef = ""
		if started && (!samePosition || old.State.Terminal()) && !next.State.Terminal() {
			next.State = proto.SessionTreeStateCanceled
		}
		_, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET successor_ref='', handover_pending=false, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2`, old.MachineID, old.SessionID)
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET state='completed', handover_pending=false, updated_at=clock_timestamp()
		WHERE machine_id=$1 AND session_id=$2`, old.MachineID, old.SessionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET parent_session=$3, updated_at=clock_timestamp()
		WHERE parent_machine=$1 AND parent_session=$2`, old.MachineID, old.SessionID, next.SessionID); err != nil {
		return err
	}
	// Sibling allowlist entries naming the predecessor now name the continuation.
	if old.ParentSessionID != "" {
		rows, err := tx.Query(ctx, `UPDATE session_tree_nodes AS node
			SET reference_allowlist=COALESCE((
				SELECT jsonb_agg(CASE WHEN entry = jsonb_build_object('MachineID', $1::text, 'SessionID', $2::text)
					THEN jsonb_build_object('MachineID', $1::text, 'SessionID', $3::text) ELSE entry END)
				FROM jsonb_array_elements(node.reference_allowlist) AS allowed(entry)
			), '[]'::jsonb)
			WHERE parent_machine=$4 AND parent_session=$5
			  AND reference_allowlist @> jsonb_build_array(jsonb_build_object('MachineID', $1::text, 'SessionID', $2::text))
			RETURNING machine_id, session_id, reference_allowlist`,
			old.MachineID, old.SessionID, next.SessionID, old.ParentMachineID, old.ParentSessionID)
		if err != nil {
			return err
		}
		type sibAllowlist struct {
			key sessiontree.NodeKey
			raw []byte
		}
		var updatedSibs []sibAllowlist
		for rows.Next() {
			var m, s string
			var raw []byte
			if err := rows.Scan(&m, &s, &raw); err != nil {
				rows.Close()
				return err
			}
			updatedSibs = append(updatedSibs, sibAllowlist{
				key: sessiontree.NodeKey{MachineID: m, SessionID: s},
				raw: raw,
			})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, sib := range updatedSibs {
			var targets []sessiontree.NodeKey
			if len(sib.raw) > 0 {
				if err := json.Unmarshal(sib.raw, &targets); err != nil {
					return err
				}
			}
			if err := syncSessionTreeAllowlistGraphTx(ctx, tx, sib.key, targets); err != nil {
				return err
			}
		}
	}
	if old.Depth == 0 {
		_, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET root_session=$3, updated_at=clock_timestamp()
			WHERE root_machine=$1 AND root_session=$2 AND NOT (machine_id=$1 AND session_id=$2)`, old.MachineID, old.SessionID, next.SessionID)
		return err
	}
	return nil
}

func moveSessionTreeBrief(ctx context.Context, tx pgx.Tx, node proto.SessionTreeNode, handle string) error {
	if handle == "" || handle == node.ResumeHandle {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE session_tree_briefs SET target_session=$4
		WHERE machine_id=$1 AND node_session=$2 AND target_session=$3`,
		sessiontree.RuntimeMachine(node), node.SessionID, node.ResumeHandle, handle)
	return err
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

func (d *DB) SessionTreeReadEvents(ctx context.Context, parent, node proto.EntityRef, pages ...assistantwire.SessionTreeEventPage) ([]proto.SessionTreeEvent, int64, bool, error) {
	var page assistantwire.SessionTreeEventPage
	if len(pages) > 0 {
		page = pages[0]
	}
	page = page.Normalize()
	rows, err := d.pool.Query(ctx, `SELECT id, event FROM session_tree_events
		WHERE ($1='' OR parent_ref=$1) AND ($2='' OR node_ref=$2) AND id > $3 ORDER BY id LIMIT $4`,
		parent, node, page.AfterID, page.Limit+1)
	if err != nil {
		return nil, 0, false, err
	}
	type rowItem struct {
		id    int64
		event proto.SessionTreeEvent
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rowItem, error) {
		var item rowItem
		err := row.Scan(&item.id, &item.event)
		return item, err
	})
	if err != nil {
		return nil, 0, false, err
	}
	hasMore := len(items) > page.Limit
	if hasMore {
		items = items[:page.Limit]
	}
	out := make([]proto.SessionTreeEvent, len(items))
	var lastID int64
	for i, item := range items {
		out[i] = item.event
		lastID = item.id
	}
	return out, lastID, hasMore, nil
}
