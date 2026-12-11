package db

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// RegisterObservedSession writes topology only. If a parent was discovered late,
// only a session still at its automatic Main placement can follow it.
func (s ProjectStore) RegisterObservedSession(ctx context.Context, row proto.Session, parentKey sessiontree.NodeKey) (bool, error) {
	key := sessiontree.NodeKey{MachineID: row.MachineID, SessionID: row.SessionID}
	if !ValidFilingNodeKey(key) {
		return false, ErrProjectSubject
	}
	var changed bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		root, err := projectParentTx(ctx, tx, "")
		if err != nil || key == root {
			return err
		}
		node, err := sessionTreeNodeTx(ctx, tx, key)
		if err == nil {
			if !node.Observed || parentKey == root || node.ParentMachineID != root.MachineID || node.ParentSessionID != root.SessionID {
				return nil
			}
			var filing bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_attachments
				WHERE subject_kind='session' AND ((node_machine, node_session)=($1,$2) OR subject_id=$3)
				  AND (locked OR state='assigned'))`, key.MachineID, key.SessionID, ProjectSessionKey(key.MachineID, key.SessionID)).Scan(&filing); err != nil || filing {
				return err
			}
			_, err = reparentSessionTreeTx(ctx, tx, key, parentKey)
			changed = err == nil
			return err
		}
		if !errors.Is(err, sessiontree.ErrNodeNotFound) {
			return err
		}
		parent, err := lockSessionTreeNode(ctx, tx, parentKey.MachineID, parentKey.SessionID)
		if err != nil {
			return err
		}
		node, err = sessiontree.PlanObservedSession(parent, row, time.Now())
		if err != nil {
			return err
		}
		changed, err = insertObservedSession(ctx, tx, node)
		return err
	})
	return changed, err
}

func insertObservedSession(ctx context.Context, tx pgx.Tx, n proto.SessionTreeNode) (bool, error) {
	result, err := tx.Exec(ctx, `INSERT INTO session_tree_nodes
		(machine_id, session_id, parent_machine, parent_session, root_machine, root_session, depth,
		title, repo, workspace_base_cwd, max_depth, max_active_children, max_tree_active, observed, created_at, updated_at, observed_activity_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,true,$14,$15,$16) ON CONFLICT DO NOTHING`,
		n.MachineID, n.SessionID, n.ParentMachineID, n.ParentSessionID, n.RootMachineID, n.RootSessionID,
		n.Depth, n.Title, n.Repo, n.Workspace.BaseCWD, n.Policy.MaxDepth, n.Policy.MaxActiveChildren,
		n.Policy.MaxTreeActive, n.CreatedAt, n.UpdatedAt, nullableTime(n.ObservedActivityAt))
	if err != nil {
		return false, err
	}
	if result.RowsAffected() == 0 {
		return false, nil
	}
	return true, syncSessionTreeGraphNodeTx(ctx, tx, n)
}

// SessionTreeInsertObserved persists an observed (externally discovered) session tree node
// without treating it as a tree-spawned managed child. It preserves observed=true,
// observed_activity_at, state, hibernated, and an empty resume_handle.
func (d *DB) SessionTreeInsertObserved(ctx context.Context, n proto.SessionTreeNode) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(n.MachineID)
	sid := strings.TrimSpace(n.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidRef
	}
	n.MachineID, n.SessionID = mid, sid
	n.ParentMachineID = strings.TrimSpace(n.ParentMachineID)
	n.ParentSessionID = strings.TrimSpace(n.ParentSessionID)
	n.RootMachineID = cmp.Or(strings.TrimSpace(n.RootMachineID), mid)
	n.RootSessionID = cmp.Or(strings.TrimSpace(n.RootSessionID), sid)
	if n.Kind == "" {
		n.Kind = proto.SessionTreeKindSession
	}
	if n.State == "" {
		n.State = proto.SessionTreeStateActive
	}
	if n.Workspace.Mode == "" {
		n.Workspace.Mode = proto.WorkspaceModeSharedRO
	}
	now := time.Now().UTC()
	if n.CreatedAt.IsZero() {
		n.CreatedAt = now
	}
	if n.UpdatedAt.IsZero() {
		n.UpdatedAt = n.CreatedAt
	}
	n.Observed = true
	n.ResumeHandle = ""

	var saved proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		inserted, ok, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, repo, workspace_mode, workspace_base_cwd,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound,
				state, hibernated, observed, created_at, updated_at, observed_activity_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,true,$20,$21,$22)
			ON CONFLICT (machine_id, session_id) DO NOTHING
			RETURNING `+sessionTreeCols,
			n.MachineID, n.SessionID, n.ParentMachineID, n.ParentSessionID, n.RootMachineID, n.RootSessionID,
			n.Depth, string(n.Kind), n.Title, n.Repo, string(n.Workspace.Mode), n.Workspace.BaseCWD,
			n.Policy.MaxDepth, n.Policy.MaxActiveChildren, n.Policy.MaxTreeActive,
			n.Policy.AllowWrite, n.Policy.AllowOutbound,
			string(n.State), n.Hibernated, n.CreatedAt, n.UpdatedAt, nullableTime(n.ObservedActivityAt)))
		if err != nil {
			return err
		}
		if !ok {
			existing, err := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: mid, SessionID: sid})
			if err != nil {
				return err
			}
			saved = existing
			return nil
		}
		if err := syncSessionTreeGraphNodeTx(ctx, tx, inserted); err != nil {
			return err
		}
		saved = inserted
		return nil
	})
	return saved, err
}

// KnownProjectSessions pages saved runtime rows, transcript identities, and
// historical to-do workers. Node metadata includes persisted launch provenance.
func (s ProjectStore) KnownProjectSessions(ctx context.Context, after [2]string, limit int) ([]proto.Session, error) {
	var out []proto.Session
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		for {
			remaining := limit - len(out)
			keys, err := knownProjectSessionKeysTx(ctx, tx, after, remaining)
			if err != nil || len(keys) == 0 {
				return err
			}
			page, err := knownProjectSessionRowsTx(ctx, tx, keys)
			if err != nil {
				return err
			}
			out = append(out, page...)
			if len(out) == limit || len(keys) < remaining {
				return nil
			}
			// Candidates whose only binding is hidden or malformed do not
			// consume a result slot. Continue from the last examined key.
			after = keys[len(keys)-1]
		}
	})
	return out, err
}

func knownProjectSessionKeysTx(ctx context.Context, tx pgx.Tx, after [2]string, limit int) ([][2]string, error) {
	rows, err := tx.Query(ctx, `SELECT machine_id,session_id FROM (
		SELECT machine_id, session_id FROM node_sessions WHERE (machine_id, session_id) > ($1,$2)
		UNION SELECT machine_id, session_id FROM conversation_histories WHERE (machine_id, session_id) > ($1,$2)
		UNION SELECT `+todoAgentMachineSQL+`,`+todoAgentSessionSQL+` FROM task_links l
		  WHERE kind='session_tree_node'
		    AND (`+todoAgentMachineSQL+`,`+todoAgentSessionSQL+`) > ($1,$2)
		UNION SELECT a->>'machine_id',a->>'session_id' FROM task_links l CROSS JOIN LATERAL `+todoAgentHistorySQL+` a
		  WHERE kind='session_tree_node'
		    AND (a->>'machine_id',a->>'session_id') > ($1,$2)
	) identities ORDER BY machine_id,session_id LIMIT $3`, after[0], after[1], limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (key [2]string, err error) {
		err = row.Scan(&key[0], &key[1])
		return key, err
	})
}

func knownProjectSessionRowsTx(ctx context.Context, tx pgx.Tx, keys [][2]string) ([]proto.Session, error) {
	machines, sessions := make([]string, 0, len(keys)), make([]string, 0, len(keys))
	for _, key := range keys {
		machines, sessions = append(machines, key[0]), append(sessions, key[1])
	}
	agents, err := projectedTodoAgentsForSessionsTx(ctx, tx, machines, sessions)
	if err != nil {
		return nil, err
	}
	data, err := todoAgentRecordset(agents)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `WITH latest AS (
		SELECT DISTINCT ON (machine_id,session_id) machine_id,session_id,cwd,title,linked_at
		FROM jsonb_to_recordset($3::jsonb) AS a(todo_id text,machine_id text,session_id text,cwd text,title text,linked_at timestamptz)
		ORDER BY machine_id,session_id,linked_at DESC,todo_id
	)
	SELECT i.machine_id, i.session_id, COALESCE(NULLIF(n.cwd,''), a.cwd, ''), COALESCE(a.title,''),
		COALESCE(m.value->>'parent_machine_id',''), COALESCE(m.value->>'parent_session_id',''),
		COALESCE(m.value->>'subagent_origin',''), COALESCE(n.started_at,a.linked_at,h.updated_at),
		GREATEST(n.updated_at,h.updated_at,a.linked_at)
	FROM unnest($1::text[],$2::text[]) AS i(machine_id,session_id)
	LEFT JOIN node_sessions n USING (machine_id, session_id)
	LEFT JOIN conversation_histories h USING (machine_id, session_id)
	LEFT JOIN settings m ON m.key='node_model.' || i.machine_id || '.' || i.session_id
	LEFT JOIN latest a USING (machine_id, session_id)
	WHERE n.session_id IS NOT NULL OR h.session_id IS NOT NULL OR a.session_id IS NOT NULL
	ORDER BY i.machine_id, i.session_id`, machines, sessions, data)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (s proto.Session, err error) {
		var machine, origin string
		var started, activity *time.Time
		err = row.Scan(&s.MachineID, &s.SessionID, &s.Cwd, &s.Title, &machine, &s.ParentSessionID, &origin, &started, &activity)
		s.SetSubagentProvenance(machine, "", origin)
		if started != nil {
			s.SetStartedAt(*started)
		}
		if activity != nil {
			s.UpdatedAt = *activity
		}
		return s, err
	})
}

// ProjectWorkerSupervisors returns the latest recorded supervisor for each
// supplied worker, including released workers in historical to-dos.
func (s ProjectStore) ProjectWorkerSupervisors(ctx context.Context, keys []sessiontree.NodeKey) (map[sessiontree.NodeKey]string, error) {
	machines, sessions := make([]string, 0, len(keys)), make([]string, 0, len(keys))
	for _, key := range keys {
		machines, sessions = append(machines, key.MachineID), append(sessions, key.SessionID)
	}
	out := make(map[sessiontree.NodeKey]string)
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		agents, err := projectedTodoAgentsForSessionsTx(ctx, tx, machines, sessions)
		if err != nil {
			return err
		}
		data, err := todoAgentRecordset(agents)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT ON (a.machine_id,a.session_id) a.machine_id,a.session_id,t.supervisor
		FROM unnest($1::text[], $2::text[]) AS k(machine_id, session_id)
		JOIN jsonb_to_recordset($3::jsonb) AS a(todo_id text,machine_id text,session_id text,linked_at timestamptz,released_at timestamptz)
		  USING (machine_id, session_id)
		JOIN todo_supervision t USING (todo_id)
		WHERE t.supervisor <> ''
		ORDER BY a.machine_id,a.session_id,(a.released_at IS NULL) DESC,a.linked_at DESC,a.todo_id`, machines, sessions, data)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key sessiontree.NodeKey
			var supervisor string
			if err := rows.Scan(&key.MachineID, &key.SessionID, &supervisor); err != nil {
				return err
			}
			out[key] = supervisor
		}
		return rows.Err()
	})
	return out, err
}

// ProjectInventoryNodes pages all topology, including offline and detached roots.
func (s ProjectStore) ProjectInventoryNodes(ctx context.Context, after [2]string, limit int) ([]proto.SessionTreeNode, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE (machine_id, session_id) > ($1,$2) ORDER BY machine_id, session_id LIMIT $3`, after[0], after[1], limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (proto.SessionTreeNode, error) {
		node, _, err := scanSessionTreeNode(row)
		return node, err
	})
}
