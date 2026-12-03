package db

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const sessionTreeCols = `machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
	depth, kind, title, description, repo, directories, default_pool, zone, instructions, ` + sessionTreeTodoCol + `, state, profile_artifact,
	workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
	max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
	artifact_summary, hibernated, hibernating, hibernated_at, resume_handle, runtime_machine,
	retry_count, retry_after, retry_anchor, last_error, last_error_kind, final_failure_notified,
	handover_artifact, handover_pending, handover_count, predecessor_ref, successor_ref,
	created_at, updated_at, observed, observed_activity_at`

// sessionTreeTodoLinkKind is the task_links kind of a SessionTree node bound to a To-do: the To-do is the task, the node
// (machine_id/session_id) its external_ref, delivering the work. task_links is the one store of the binding; a node's
// TodoID is read from it (sessionTreeTodoCol) and written through syncSessionTreeTodoLink.
const sessionTreeTodoLinkKind = "session_tree_node"

// sessionTreeTodoCol reads a node's bound To-do from task_links in place of the former session_tree_nodes.todo_id.
const sessionTreeTodoCol = `COALESCE((SELECT l.task_id FROM task_links l WHERE l.kind = '` + sessionTreeTodoLinkKind + `'
		AND l.external_ref = session_tree_nodes.machine_id || '/' || session_tree_nodes.session_id
		ORDER BY l.created_at, l.id LIMIT 1), '')`

// SessionTreeTodoLinkRef is the task_links external_ref of the SessionTree node machine/session.
func SessionTreeTodoLinkRef(machine, session string) string { return machine + "/" + session }

// syncSessionTreeTodoLink makes todoID the node's only bound To-do (none when empty), in tx before the node's own write
// so the write's RETURNING reads it. A To-do that does not exist binds nothing (task_links.task_id references todos).
func syncSessionTreeTodoLink(ctx context.Context, tx pgx.Tx, machine, session, todoID, label string) error {
	ref := SessionTreeTodoLinkRef(machine, session)
	todoID = strings.TrimSpace(todoID)
	if _, err := tx.Exec(ctx, `DELETE FROM task_links WHERE kind = $1 AND external_ref = $2 AND task_id <> $3`,
		sessionTreeTodoLinkKind, ref, todoID); err != nil {
		return err
	}
	if todoID == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO task_links (id, task_id, kind, external_ref, role, label, created_at, updated_at)
		SELECT $1, $2, $3, $4, 'delivery', $5, now(), now() WHERE EXISTS (SELECT 1 FROM todos WHERE id = $2)
		ON CONFLICT (task_id, kind, external_ref) DO UPDATE SET label = EXCLUDED.label, updated_at = now()`,
		"link_"+randomHex16(), todoID, sessionTreeTodoLinkKind, ref, label)
	return err
}

func marshalSessionDirs(dirs []proto.SessionDirectory) ([]byte, error) {
	if len(dirs) == 0 {
		return []byte("[]"), nil
	}
	return json.Marshal(dirs)
}

func scanSessionTreeNode(row pgx.Row) (proto.SessionTreeNode, bool, error) {
	var n proto.SessionTreeNode
	var kind, state, wsMode string
	var dirsJSON []byte
	var hibernatedAt, retryAfter, observedActivityAt *time.Time
	var predRef, succRef string
	err := row.Scan(
		&n.MachineID, &n.SessionID, &n.ParentMachineID, &n.ParentSessionID, &n.RootMachineID, &n.RootSessionID,
		&n.Depth, &kind, &n.Title, &n.Description, &n.Repo, &dirsJSON, &n.DefaultPool, &n.Zone, &n.Instructions, &n.TodoID,
		&state, &n.ProfileArtifact,
		&wsMode, &n.Workspace.Path, &n.Workspace.BaseCWD, &n.Workspace.Branch, &n.Workspace.EngineKind, &n.Workspace.Dirty, &n.Workspace.AutoCommit,
		&n.Policy.MaxDepth, &n.Policy.MaxActiveChildren, &n.Policy.MaxTreeActive, &n.Policy.AllowWrite, &n.Policy.AllowOutbound, &n.Policy.PolicyArtifact,
		&n.ArtifactSummary, &n.Hibernated, &n.Hibernating, &hibernatedAt, &n.ResumeHandle, &n.RuntimeMachine,
		&n.RetryCount, &retryAfter, &n.RetryAnchor, &n.LastError, &n.LastErrorKind, &n.FinalFailureNotified,
		&n.HandoverArtifact, &n.HandoverPending, &n.HandoverCount, &predRef, &succRef,
		&n.CreatedAt, &n.UpdatedAt, &n.Observed, &observedActivityAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return proto.SessionTreeNode{}, false, nil
	}
	if err != nil {
		return proto.SessionTreeNode{}, false, err
	}
	if len(dirsJSON) > 0 {
		if err := json.Unmarshal(dirsJSON, &n.Directories); err != nil {
			return proto.SessionTreeNode{}, false, fmt.Errorf("decode session directories: %w", err)
		}
	}
	if observedActivityAt != nil {
		n.ObservedActivityAt = observedActivityAt.UTC()
	}
	if hibernatedAt != nil {
		n.HibernatedAt = hibernatedAt.UTC()
	}
	if retryAfter != nil {
		n.RetryAfter = retryAfter.UTC()
	}
	n.PredecessorRef = proto.EntityRef(predRef)
	n.SuccessorRef = proto.EntityRef(succRef)
	n.Kind = proto.SessionTreeNodeKind(kind)
	n.State = proto.SessionTreeState(state)
	n.Workspace.Mode = proto.WorkspaceMode(wsMode)
	return n, true, nil
}

func lockSessionTreeRoot(ctx context.Context, tx pgx.Tx, rootMachine, rootSession string) error {
	key := fmt.Sprintf("session_tree_root:%d:%s:%s", len(rootMachine), rootMachine, rootSession)
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}

// Resolve only the lock key before locking. A reparent or continuation can move the
// row while we wait, so verify that the snapshot still belongs to the root we locked.
func lockSessionTreeNode(ctx context.Context, tx pgx.Tx, machine, session string) (proto.SessionTreeNode, error) {
	var rootMachine, rootSession string
	err := tx.QueryRow(ctx, `SELECT root_machine, root_session FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, machine, session).Scan(&rootMachine, &rootSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := lockSessionTreeRoot(ctx, tx, rootMachine, rootSession); err != nil {
		return proto.SessionTreeNode{}, err
	}
	node, err := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: session})
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if node.RootMachineID != rootMachine || node.RootSessionID != rootSession {
		return proto.SessionTreeNode{}, sessiontree.ErrInvalidState
	}
	return node, nil
}

func listTreeNodesTx(ctx context.Context, tx pgx.Tx, rootMachine, rootSession string) ([]proto.SessionTreeNode, error) {
	rows, err := tx.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE root_machine=$1 AND root_session=$2 ORDER BY depth ASC, created_at ASC`, rootMachine, rootSession)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.SessionTreeNode
	for rows.Next() {
		n, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// SessionTreeUpsertRoot registers or updates a depth-0 root Session node atomically.
func (d *DB) SessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest, createOnly ...bool) (proto.SessionTreeNode, error) {
	node, err := sessiontree.ValidateRoot(req, time.Now().UTC())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	dirsJSON, err := marshalSessionDirs(node.Directories)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	var out proto.SessionTreeNode
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockSessionTreeRoot(ctx, tx, node.RootMachineID, node.RootSessionID); err != nil {
			return err
		}
		existing, ok, err := scanSessionTreeNode(tx.QueryRow(ctx,
			`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`,
			node.MachineID, node.SessionID))
		if err != nil {
			return err
		}
		if ok {
			if len(createOnly) != 0 && createOnly[0] {
				out = existing
				return nil
			}
			if existing.Depth != 0 {
				return fmt.Errorf("%w: %s/%s already exists at depth %d", sessiontree.ErrDuplicateNode, node.MachineID, node.SessionID, existing.Depth)
			}
			if err := syncSessionTreeTodoLink(ctx, tx, node.MachineID, node.SessionID, node.TodoID, node.Title); err != nil {
				return err
			}
			updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
				SET kind=$3, title=$4, description=$5, repo=$6, directories=$7, default_pool=$8, zone=$9, instructions=$10,
				    profile_artifact=$11, workspace_mode=$12, workspace_path=$13,
				    workspace_base_cwd=$14, workspace_branch=$15, workspace_engine=$16, workspace_dirty=$17,
				    max_depth=$18, max_active_children=$19, max_tree_active=$20, allow_write=$21,
				    allow_outbound=$22, policy_artifact=$23, updated_at=now()
				WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
				node.MachineID, node.SessionID, string(node.Kind), node.Title,
				node.Description, node.Repo, dirsJSON, node.DefaultPool, node.Zone, node.Instructions,
				node.ProfileArtifact,
				string(node.Workspace.Mode), node.Workspace.Path, node.Workspace.BaseCWD, node.Workspace.Branch,
				node.Workspace.EngineKind, node.Workspace.Dirty,
				node.Policy.MaxDepth, node.Policy.MaxActiveChildren, node.Policy.MaxTreeActive,
				node.Policy.AllowWrite, node.Policy.AllowOutbound, node.Policy.PolicyArtifact))
			if err != nil {
				return err
			}
			out = updated
			return nil
		}
		if err := syncSessionTreeTodoLink(ctx, tx, node.MachineID, node.SessionID, node.TodoID, node.Title); err != nil {
			return err
		}
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, created_at, updated_at
			) VALUES ($1,$2,'','',$3,$4,0,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,false,$21,$22,$23,$24,$25,$26,'',now(),now())
			RETURNING `+sessionTreeCols,
			node.MachineID, node.SessionID, node.RootMachineID, node.RootSessionID,
			string(node.Kind), node.Title, node.Description, node.Repo, dirsJSON, node.DefaultPool, node.Zone, node.Instructions,
			string(node.State), node.ProfileArtifact,
			string(node.Workspace.Mode), node.Workspace.Path, node.Workspace.BaseCWD, node.Workspace.Branch,
			node.Workspace.EngineKind, node.Workspace.Dirty,
			node.Policy.MaxDepth, node.Policy.MaxActiveChildren, node.Policy.MaxTreeActive,
			node.Policy.AllowWrite, node.Policy.AllowOutbound, node.Policy.PolicyArtifact))
		if err != nil {
			return err
		}
		out = inserted
		return nil
	})
	return out, err
}

// SessionTreeSpawnChild enforces all capability, depth, concurrency, and workspace gates under
// a root-scoped advisory lock and inserts the new child Session node atomically.
func (d *DB) SessionTreeSpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest, reservations ...assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	pm := strings.TrimSpace(req.ParentMachineID)
	ps := strings.TrimSpace(req.ParentSessionID)
	if pm == "" || ps == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: parent_machine_id and parent_session_id are required", sessiontree.ErrInvalidRef)
	}
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var reservation assistantwire.SessionTreeLaunchReservation
		if len(reservations) != 0 {
			reservation = reservations[0]
			if err := lockSessionTreeMachine(ctx, tx, req.MachineID); err != nil {
				return err
			}
			count, err := countSessionTreeLiveChildren(ctx, tx, req.MachineID)
			if err != nil {
				return err
			}
			if count >= reservation.MachineCap {
				return sessiontree.ErrMachineLiveCapExceeded
			}
		}
		parent, err := lockSessionTreeNode(ctx, tx, pm, ps)
		if errors.Is(err, sessiontree.ErrNodeNotFound) {
			return sessiontree.ErrParentNotFound
		}
		if err != nil {
			return err
		}
		treeNodes, err := listTreeNodesTx(ctx, tx, parent.RootMachineID, parent.RootSessionID)
		if err != nil {
			return err
		}
		child, err := sessiontree.ValidateSpawn(treeNodes, req, time.Now().UTC())
		if err != nil {
			return err
		}
		dirsJSON, err := marshalSessionDirs(child.Directories)
		if err != nil {
			return err
		}
		// Ensure child does not already exist in another tree.
		var existsElsewhere bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2)`,
			child.MachineID, child.SessionID).Scan(&existsElsewhere); err != nil {
			return err
		}
		if existsElsewhere {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrDuplicateNode, child.MachineID, child.SessionID)
		}
		if err := syncSessionTreeTodoLink(ctx, tx, child.MachineID, child.SessionID, child.TodoID, child.Title); err != nil {
			return err
		}
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, resume_handle, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,false,$24,$25,$26,$27,$28,$29,'',$30,now(),now())
			RETURNING `+sessionTreeCols,
			child.MachineID, child.SessionID, child.ParentMachineID, child.ParentSessionID,
			child.RootMachineID, child.RootSessionID, child.Depth, string(child.Kind), child.Title,
			child.Description, child.Repo, dirsJSON, child.DefaultPool, child.Zone, child.Instructions,
			string(child.State), child.ProfileArtifact,
			string(child.Workspace.Mode), child.Workspace.Path, child.Workspace.BaseCWD, child.Workspace.Branch,
			child.Workspace.EngineKind, child.Workspace.Dirty,
			child.Policy.MaxDepth, child.Policy.MaxActiveChildren, child.Policy.MaxTreeActive,
			child.Policy.AllowWrite, child.Policy.AllowOutbound, child.Policy.PolicyArtifact, reservation.Target))
		if err != nil {
			return err
		}
		if reservation.OperationID != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO session_tree_launches
				(operation_id, machine_id, session_id, target_session, phase, brief) VALUES ($1,$2,$3,$4,'reserved',$5)`,
				reservation.OperationID, child.MachineID, child.SessionID, reservation.Target, reservation.Brief); err != nil {
				return err
			}
		}
		out = inserted
		return nil
	})
	return out, err
}

// SessionTreeGet returns a single SessionTreeNode, or nil when absent.
func (d *DB) SessionTreeGet(ctx context.Context, machine, session string) (*proto.SessionTreeNode, error) {
	n, ok, err := scanSessionTreeNode(d.pool.QueryRow(ctx,
		`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`,
		strings.TrimSpace(machine), strings.TrimSpace(session)))
	if err != nil || !ok {
		return nil, err
	}
	return &n, nil
}

// SessionTreeListByRoot lists all nodes sharing (rootMachine, rootSession).
func (d *DB) SessionTreeListByRoot(ctx context.Context, rootMachine, rootSession string) ([]proto.SessionTreeNode, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE root_machine=$1 AND root_session=$2 ORDER BY depth ASC, created_at ASC`,
		strings.TrimSpace(rootMachine), strings.TrimSpace(rootSession))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.SessionTreeNode
	for rows.Next() {
		n, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// SessionTreeListRoots lists the most recently updated root nodes (depth = 0).
func (d *DB) SessionTreeListRoots(ctx context.Context, limit int) ([]proto.SessionTreeNode, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.pool.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE depth = 0 AND NOT EXISTS (
			SELECT 1 FROM session_tree_project_root r
			WHERE (r.node_machine, r.node_session) = (session_tree_nodes.machine_id, session_tree_nodes.session_id)
		) ORDER BY updated_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.SessionTreeNode
	for rows.Next() {
		n, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// SessionTreeListByTodo lists all SessionTree nodes bound to the given Todo ID.
func (d *DB) SessionTreeListByTodo(ctx context.Context, todoID string) ([]proto.SessionTreeNode, error) {
	tid := strings.TrimSpace(todoID)
	if tid == "" {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE EXISTS (SELECT 1 FROM task_links l WHERE l.task_id = $1 AND l.kind = $2
			AND l.external_ref = session_tree_nodes.machine_id || '/' || session_tree_nodes.session_id)
		ORDER BY updated_at DESC`, tid, sessionTreeTodoLinkKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.SessionTreeNode
	for rows.Next() {
		n, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// SessionTreeUpdateState updates a node's state, workspace dirty flag, and optional artifact summary.
func (d *DB) SessionTreeUpdateState(ctx context.Context, req proto.SessionTreeStateRequest) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	if !req.State.Valid() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", sessiontree.ErrInvalidState, req.State)
	}
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, ok, err := scanSessionTreeNode(tx.QueryRow(ctx,
			`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, mid, sid))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
		}
		if err := lockSessionTreeRoot(ctx, tx, cur.RootMachineID, cur.RootSessionID); err != nil {
			return err
		}
		if req.State.Terminal() {
			var main bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_project_root WHERE node_machine=$1 AND node_session=$2)`, mid, sid).Scan(&main); err != nil {
				return err
			}
			if main || sessiontree.IsProjectSessionID(sid) {
				return sessiontree.ErrInvalidState
			}
		}
		dirty := cur.Workspace.Dirty
		if req.Dirty != nil {
			dirty = *req.Dirty
		}
		summary := cur.ArtifactSummary
		if req.ArtifactSummary != nil {
			summary = strings.TrimSpace(*req.ArtifactSummary)
		}
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET state=$3, workspace_dirty=$4, artifact_summary=$5, updated_at=now()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
			mid, sid, string(req.State), dirty, summary))
		if err != nil {
			return err
		}
		out = updated
		return nil
	})
	return out, err
}

// SessionTreeUpdateConfig updates a Session node's title, kind, directory group, default_pool, zone, repo, and instructions.
func (d *DB) SessionTreeUpdateConfig(ctx context.Context, req proto.SessionTreeConfigRequest) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, ok, err := scanSessionTreeNode(tx.QueryRow(ctx,
			`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, mid, sid))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
		}
		if err := lockSessionTreeRoot(ctx, tx, cur.RootMachineID, cur.RootSessionID); err != nil {
			return err
		}
		if req.Title != nil {
			cur.Title = strings.TrimSpace(*req.Title)
		}
		if req.Kind != nil {
			k := *req.Kind
			if k == "" {
				k = proto.SessionTreeKindSession
			}
			if !k.Valid() {
				return fmt.Errorf("%w: %q", sessiontree.ErrInvalidKind, k)
			}
			cur.Kind = k
		}
		if req.Description != nil {
			cur.Description = strings.TrimSpace(*req.Description)
		}
		if req.Repo != nil {
			cur.Repo = strings.TrimSpace(*req.Repo)
		}
		if req.Directories != nil {
			norm, err := sessiontree.NormalizeDirectories(*req.Directories)
			if err != nil {
				return err
			}
			cur.Directories = norm
		}
		if req.DefaultPool != nil {
			cur.DefaultPool = strings.TrimSpace(*req.DefaultPool)
		}
		if req.Zone != nil {
			cur.Zone = strings.TrimSpace(*req.Zone)
		}
		if req.Instructions != nil {
			cur.Instructions = strings.TrimSpace(*req.Instructions)
		}
		if req.TodoID != nil {
			cur.TodoID = strings.TrimSpace(*req.TodoID)
		}
		dirsJSON, err := marshalSessionDirs(cur.Directories)
		if err != nil {
			return err
		}
		if req.TodoID != nil {
			if err := syncSessionTreeTodoLink(ctx, tx, mid, sid, cur.TodoID, cur.Title); err != nil {
				return err
			}
		}
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET title=$3, kind=$4, description=$5, repo=$6, directories=$7, default_pool=$8, zone=$9, instructions=$10, updated_at=now()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
			mid, sid, cur.Title, string(cur.Kind), cur.Description, cur.Repo, dirsJSON, cur.DefaultPool, cur.Zone, cur.Instructions))
		if err != nil {
			return err
		}
		out = updated
		return nil
	})
	return out, err
}

// SessionTreeReparent moves a node (and its entire subtree) under a new parent, or detaches it back to depth 0.
func (d *DB) SessionTreeReparent(ctx context.Context, req proto.SessionTreeReparentRequest) (proto.SessionTreeNode, error) {
	key, parent, err := sessiontree.ReparentKeys(req)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	var out proto.SessionTreeNode
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var err error
		out, err = reparentProjectFilingTx(ctx, tx, key, parent)
		return err
	})
	return out, err
}

func sessionTreeNodeTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	node, found, err := scanSessionTreeNode(tx.QueryRow(ctx,
		`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, key.MachineID, key.SessionID))
	if err == nil && !found {
		err = sessiontree.ErrNodeNotFound
	}
	return node, err
}

func treeRootKey(n proto.SessionTreeNode) sessiontree.NodeKey {
	return sessiontree.NodeKey{MachineID: n.RootMachineID, SessionID: n.RootSessionID}
}

func lockSessionTreeRoots(ctx context.Context, tx pgx.Tx, roots []sessiontree.NodeKey) error {
	slices.SortFunc(roots, func(a, b sessiontree.NodeKey) int {
		return cmp.Or(cmp.Compare(a.MachineID, b.MachineID), cmp.Compare(a.SessionID, b.SessionID))
	})
	for _, r := range slices.Compact(roots) {
		if err := lockSessionTreeRoot(ctx, tx, r.MachineID, r.SessionID); err != nil {
			return err
		}
	}
	return nil
}

func reparentSessionTreeTx(ctx context.Context, tx pgx.Tx, key, parentKey sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	cur, err := sessionTreeNodeTx(ctx, tx, key)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	root := treeRootKey(cur)
	roots := []sessiontree.NodeKey{root}
	var parentRoot sessiontree.NodeKey
	if parentKey.SessionID != "" {
		p, err := sessionTreeNodeTx(ctx, tx, parentKey)
		if errors.Is(err, sessiontree.ErrNodeNotFound) {
			return proto.SessionTreeNode{}, sessiontree.ErrParentNotFound
		}
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		parentRoot = treeRootKey(p)
		if parentRoot != root {
			roots = append(roots, parentRoot)
		}
	} else {
		roots = append(roots, key)
	}
	if err := lockSessionTreeRoots(ctx, tx, roots); err != nil {
		return proto.SessionTreeNode{}, err
	}
	cur, err = sessionTreeNodeTx(ctx, tx, key)
	if err != nil || treeRootKey(cur) != root {
		return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrInvalidState)
	}
	var parent *proto.SessionTreeNode
	if parentKey.SessionID != "" {
		p, err := sessionTreeNodeTx(ctx, tx, parentKey)
		if err != nil || treeRootKey(p) != parentRoot {
			return proto.SessionTreeNode{}, cmp.Or(err, sessiontree.ErrInvalidState)
		}
		if err := checkSessionTreeHandoverEndpoint(ctx, tx, p); err != nil {
			return proto.SessionTreeNode{}, err
		}
		parent = &p
	}
	if cur.ParentMachineID == parentKey.MachineID && cur.ParentSessionID == parentKey.SessionID {
		return cur, nil
	}
	nodes, err := listTreeNodesTx(ctx, tx, root.MachineID, root.SessionID)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	updated, err := sessiontree.ReparentSubtree(nodes, key, parent, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, n := range updated {
		if err := checkSessionTreeHandoverEndpoint(ctx, tx, n); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	for _, n := range updated {
		if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes
			SET parent_machine=$3, parent_session=$4, root_machine=$5, root_session=$6, depth=$7, updated_at=clock_timestamp(),
				max_depth=$8, max_active_children=$9, max_tree_active=$10, allow_write=$11, allow_outbound=$12
			WHERE machine_id=$1 AND session_id=$2`, n.MachineID, n.SessionID, n.ParentMachineID, n.ParentSessionID,
			n.RootMachineID, n.RootSessionID, n.Depth, n.Policy.MaxDepth, n.Policy.MaxActiveChildren, n.Policy.MaxTreeActive,
			n.Policy.AllowWrite, n.Policy.AllowOutbound); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	return sessionTreeNodeTx(ctx, tx, key)
}

func checkSessionTreeHandoverEndpoint(ctx context.Context, tx pgx.Tx, node proto.SessionTreeNode) error {
	if node.HandoverPending {
		return sessiontree.ErrInvalidState
	}
	if node.PredecessorRef == "" {
		return nil
	}
	var pending bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_launches
		WHERE machine_id=$1 AND session_id=$2 AND phase IN ('reserved','dispatched'))`,
		node.MachineID, node.SessionID).Scan(&pending)
	if err == nil && pending {
		return sessiontree.ErrInvalidState
	}
	return err
}

// SessionTreeCancelSubtree cancels target and all non-terminal descendants while preserving
// any isolated worktree metadata so uncommitted changes are never silently lost.
func (d *DB) SessionTreeCancelSubtree(ctx context.Context, req proto.SessionTreeCancelRequest) (proto.SessionTreeCancelResult, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeCancelResult{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	var res proto.SessionTreeCancelResult
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		target, ok, err := scanSessionTreeNode(tx.QueryRow(ctx,
			`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, mid, sid))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
		}
		if err := lockSessionTreeRoot(ctx, tx, target.RootMachineID, target.RootSessionID); err != nil {
			return err
		}
		var main bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_project_root WHERE node_machine=$1 AND node_session=$2)`, mid, sid).Scan(&main); err != nil {
			return err
		}
		if main || sessiontree.IsProjectSessionID(sid) {
			return sessiontree.ErrInvalidState
		}
		treeNodes, err := listTreeNodesTx(ctx, tx, target.RootMachineID, target.RootSessionID)
		if err != nil {
			return err
		}
		keys, err := sessiontree.CollectSubtreeKeys(treeNodes, sessiontree.NodeKey{MachineID: mid, SessionID: sid})
		if err != nil {
			return err
		}
		byKey := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(treeNodes))
		for _, n := range treeNodes {
			byKey[sessiontree.KeyOf(n)] = n
		}
		for _, k := range keys {
			n := byKey[k]
			if n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree && n.Workspace.Path != "" {
				res.PreservedWorktrees = append(res.PreservedWorktrees, n.Workspace)
			}
			if n.Observed || n.State.Terminal() {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes
				SET state='canceled', updated_at=now() WHERE machine_id=$1 AND session_id=$2`,
				k.MachineID, k.SessionID); err != nil {
				return err
			}
			res.Canceled = append(res.Canceled, n.EntityRef())
		}
		return nil
	})
	return res, err
}

func nullableTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// SessionTreeListAll returns all persisted SessionTree nodes (bounded by limit, default 500)
// for background hibernation, retry, and handover passes.
func (d *DB) SessionTreeListAll(ctx context.Context, limit int) ([]proto.SessionTreeNode, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := d.pool.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		ORDER BY updated_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []proto.SessionTreeNode
	for rows.Next() {
		n, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// SessionTreePatchRuntime atomically updates runtime lifecycle fields (hibernation, retries,
// handover artifact/flags, resume handle, diff summary) on one tree node.
func (d *DB) SessionTreePatchRuntime(ctx context.Context, patch proto.SessionTreeRuntimePatch, expected time.Time, events ...proto.SessionTreeEvent) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(patch.Machine)
	sid := strings.TrimSpace(patch.Session)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, err := lockSessionTreeNode(ctx, tx, mid, sid)
		if err != nil {
			return err
		}
		if err := sessiontree.CheckRuntimeVersion(cur, expected); err != nil {
			return err
		}
		next, err := sessiontree.ApplyRuntimePatch(cur, patch, time.Now().UTC())
		if err != nil {
			return err
		}
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET state=$3, workspace_dirty=$4, artifact_summary=$5,
			    hibernated=$6, hibernating=$7, hibernated_at=$8, resume_handle=$9,
			    retry_count=$10, retry_after=$11, retry_anchor=$12,
			    last_error=$13, last_error_kind=$14, final_failure_notified=$15,
			    handover_artifact=$16, handover_pending=$17, handover_count=$18,
			    predecessor_ref=$19, successor_ref=$20, runtime_machine=$21, updated_at=now()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
			mid, sid, string(next.State), next.Workspace.Dirty, next.ArtifactSummary,
			next.Hibernated, next.Hibernating, nullableTime(next.HibernatedAt), next.ResumeHandle,
			next.RetryCount, nullableTime(next.RetryAfter), next.RetryAnchor,
			next.LastError, next.LastErrorKind, next.FinalFailureNotified,
			next.HandoverArtifact, next.HandoverPending, next.HandoverCount,
			string(next.PredecessorRef), string(next.SuccessorRef), next.RuntimeMachine))
		if err != nil {
			return err
		}
		if err := moveSessionTreeBrief(ctx, tx, cur, next.ResumeHandle); err != nil {
			return err
		}
		for _, event := range events {
			if err := insertSessionTreeEvent(ctx, tx, event); err != nil {
				return err
			}
		}
		out = updated
		return nil
	})
	return out, err
}

// SessionTreeContinueNode transitions an existing node to a new continuation session ID on the
// same logical tree position, re-linking direct children (and root references if depth == 0)
// and recording old -> new lineage via PredecessorRef and SuccessorRef.
func (d *DB) SessionTreeContinueNode(ctx context.Context, machine, oldSession string, expected time.Time, reservation assistantwire.SessionTreeLaunchReservation) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(machine)
	oldSID := strings.TrimSpace(oldSession)
	newSID := reservation.Target.String()
	if mid == "" || oldSID == "" || newSID == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id, old session_id, and new session_id are required", sessiontree.ErrInvalidRef)
	}
	if oldSID == newSID {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: continuation session_id must differ from predecessor", sessiontree.ErrDuplicateNode)
	}
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockSessionTreeMachine(ctx, tx, mid); err != nil {
			return err
		}
		cur, err := lockSessionTreeNode(ctx, tx, mid, oldSID)
		if err != nil {
			return err
		}
		if err := sessiontree.CheckContinuation(cur, expected); err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_launches
			WHERE machine_id=$1 AND session_id=$2 AND phase IN ('reserved','dispatched'))`, mid, oldSID).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return sessiontree.ErrInvalidState
		}
		if cur.Depth > 0 {
			count, err := countSessionTreeLiveChildren(ctx, tx, mid)
			if err != nil {
				return err
			}
			if count >= reservation.MachineCap {
				return sessiontree.ErrMachineLiveCapExceeded
			}
			nodes, err := listTreeNodesTx(ctx, tx, cur.RootMachineID, cur.RootSessionID)
			if err != nil {
				return err
			}
			if err := sessiontree.CheckResumeBudget(nodes, cur); err != nil {
				return err
			}
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2)`,
			mid, newSID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrDuplicateNode, mid, newSID)
		}
		dirsJSON, err := marshalSessionDirs(cur.Directories)
		if err != nil {
			return err
		}
		oldRef := proto.SessionEntityRef(mid, oldSID)
		newRef := proto.SessionEntityRef(mid, newSID)
		artifact := cur.HandoverArtifact
		if err := syncSessionTreeTodoLink(ctx, tx, mid, newSID, cur.TodoID, cur.Title); err != nil {
			return err
		}
		// Insert continuation node first so children can point to it.
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, resume_handle, handover_artifact, handover_pending, handover_count, predecessor_ref, successor_ref,
				created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,'active',$16,$17,$18,$19,$20,$21,$22,false,$23,$24,$25,$26,$27,$28,$29,$30,$31,false,$32,$33,'',now(),now())
			RETURNING `+sessionTreeCols,
			mid, newSID, cur.ParentMachineID, cur.ParentSessionID, cur.RootMachineID, cur.RootSessionID,
			cur.Depth, string(cur.Kind), cur.Title, cur.Description, cur.Repo, dirsJSON, cur.DefaultPool, cur.Zone, cur.Instructions,
			cur.ProfileArtifact,
			string(cur.Workspace.Mode), cur.Workspace.Path, cur.Workspace.BaseCWD, cur.Workspace.Branch,
			cur.Workspace.EngineKind, cur.Workspace.Dirty,
			cur.Policy.MaxDepth, cur.Policy.MaxActiveChildren, cur.Policy.MaxTreeActive,
			cur.Policy.AllowWrite, cur.Policy.AllowOutbound, cur.Policy.PolicyArtifact,
			cur.ArtifactSummary, newSID, artifact, cur.HandoverCount+1, string(oldRef)))
		if err != nil {
			return err
		}
		// Record the reservation without moving children or completing the predecessor.
		if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET successor_ref=$3, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2`, mid, oldSID, string(newRef)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO session_tree_launches
			(operation_id, machine_id, session_id, target_session, phase, brief) VALUES ($1,$2,$3,$3,'reserved',$4)`,
			reservation.OperationID, mid, newSID, reservation.Brief); err != nil {
			return err
		}
		out = inserted
		return nil
	})
	return out, err
}
