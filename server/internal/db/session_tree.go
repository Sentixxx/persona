package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const sessionTreeCols = `machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
	depth, kind, title, description, repo, directories, default_pool, zone, instructions, todo_id, state, profile_artifact,
	workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
	max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
	artifact_summary, created_at, updated_at`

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
	err := row.Scan(
		&n.MachineID, &n.SessionID, &n.ParentMachineID, &n.ParentSessionID, &n.RootMachineID, &n.RootSessionID,
		&n.Depth, &kind, &n.Title, &n.Description, &n.Repo, &dirsJSON, &n.DefaultPool, &n.Zone, &n.Instructions, &n.TodoID,
		&state, &n.ProfileArtifact,
		&wsMode, &n.Workspace.Path, &n.Workspace.BaseCWD, &n.Workspace.Branch, &n.Workspace.EngineKind, &n.Workspace.Dirty, &n.Workspace.AutoCommit,
		&n.Policy.MaxDepth, &n.Policy.MaxActiveChildren, &n.Policy.MaxTreeActive, &n.Policy.AllowWrite, &n.Policy.AllowOutbound, &n.Policy.PolicyArtifact,
		&n.ArtifactSummary, &n.CreatedAt, &n.UpdatedAt,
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
func (d *DB) SessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest) (proto.SessionTreeNode, error) {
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
			if existing.Depth != 0 {
				return fmt.Errorf("%w: %s/%s already exists at depth %d", sessiontree.ErrDuplicateNode, node.MachineID, node.SessionID, existing.Depth)
			}
			updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
				SET kind=$3, title=$4, description=$5, repo=$6, directories=$7, default_pool=$8, zone=$9, instructions=$10, todo_id=$11,
				    profile_artifact=$12, workspace_mode=$13, workspace_path=$14,
				    workspace_base_cwd=$15, workspace_branch=$16, workspace_engine=$17, workspace_dirty=$18,
				    max_depth=$19, max_active_children=$20, max_tree_active=$21, allow_write=$22,
				    allow_outbound=$23, policy_artifact=$24, updated_at=now()
				WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
				node.MachineID, node.SessionID, string(node.Kind), node.Title,
				node.Description, node.Repo, dirsJSON, node.DefaultPool, node.Zone, node.Instructions, node.TodoID,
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
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, todo_id, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, created_at, updated_at
			) VALUES ($1,$2,'','',$3,$4,0,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,false,$22,$23,$24,$25,$26,$27,'',now(),now())
			RETURNING `+sessionTreeCols,
			node.MachineID, node.SessionID, node.RootMachineID, node.RootSessionID,
			string(node.Kind), node.Title, node.Description, node.Repo, dirsJSON, node.DefaultPool, node.Zone, node.Instructions, node.TodoID,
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
func (d *DB) SessionTreeSpawnChild(ctx context.Context, req proto.SessionTreeSpawnRequest) (proto.SessionTreeNode, error) {
	pm := strings.TrimSpace(req.ParentMachineID)
	ps := strings.TrimSpace(req.ParentSessionID)
	if pm == "" || ps == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: parent_machine_id and parent_session_id are required", sessiontree.ErrInvalidRef)
	}
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		parent, ok, err := scanSessionTreeNode(tx.QueryRow(ctx,
			`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, pm, ps))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrParentNotFound, pm, ps)
		}
		if err := lockSessionTreeRoot(ctx, tx, parent.RootMachineID, parent.RootSessionID); err != nil {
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
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, todo_id, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,false,$25,$26,$27,$28,$29,$30,'',now(),now())
			RETURNING `+sessionTreeCols,
			child.MachineID, child.SessionID, child.ParentMachineID, child.ParentSessionID,
			child.RootMachineID, child.RootSessionID, child.Depth, string(child.Kind), child.Title,
			child.Description, child.Repo, dirsJSON, child.DefaultPool, child.Zone, child.Instructions, child.TodoID,
			string(child.State), child.ProfileArtifact,
			string(child.Workspace.Mode), child.Workspace.Path, child.Workspace.BaseCWD, child.Workspace.Branch,
			child.Workspace.EngineKind, child.Workspace.Dirty,
			child.Policy.MaxDepth, child.Policy.MaxActiveChildren, child.Policy.MaxTreeActive,
			child.Policy.AllowWrite, child.Policy.AllowOutbound, child.Policy.PolicyArtifact))
		if err != nil {
			return err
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
		WHERE depth = 0 ORDER BY updated_at DESC LIMIT $1`, limit)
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
		WHERE todo_id = $1 ORDER BY updated_at DESC`, tid)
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
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET title=$3, kind=$4, description=$5, repo=$6, directories=$7, default_pool=$8, zone=$9, instructions=$10, todo_id=$11, updated_at=now()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
			mid, sid, cur.Title, string(cur.Kind), cur.Description, cur.Repo, dirsJSON, cur.DefaultPool, cur.Zone, cur.Instructions, cur.TodoID))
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
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	npm := strings.TrimSpace(req.NewParentMachineID)
	nps := strings.TrimSpace(req.NewParentSessionID)
	if mid == "" || sid == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", sessiontree.ErrInvalidRef)
	}
	if (npm == "") != (nps == "") {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: both new_parent_machine_id and new_parent_session_id are required to attach", sessiontree.ErrInvalidRef)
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
		srcNodes, err := listTreeNodesTx(ctx, tx, cur.RootMachineID, cur.RootSessionID)
		if err != nil {
			return err
		}
		subtreeKeys, err := sessiontree.CollectSubtreeKeys(srcNodes, sessiontree.NodeKey{MachineID: mid, SessionID: sid})
		if err != nil {
			return err
		}
		byKey := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(srcNodes))
		for _, n := range srcNodes {
			byKey[sessiontree.KeyOf(n)] = n
		}
		maxRelDepth := 0
		for _, k := range subtreeKeys {
			if rel := byKey[k].Depth - cur.Depth; rel > maxRelDepth {
				maxRelDepth = rel
			}
		}

		var newRootM, newRootS string
		var newDepth int
		if npm == "" {
			// Detach into its own top-level root tree.
			newRootM, newRootS, newDepth = mid, sid, 0
		} else {
			if npm == mid && nps == sid {
				return fmt.Errorf("%w: cannot parent a session to itself", sessiontree.ErrCycleDetected)
			}
			for _, k := range subtreeKeys {
				if k.MachineID == npm && k.SessionID == nps {
					return fmt.Errorf("%w: target parent %s/%s is a descendant", sessiontree.ErrCycleDetected, npm, nps)
				}
			}
			parent, pok, err := scanSessionTreeNode(tx.QueryRow(ctx,
				`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`, npm, nps))
			if err != nil {
				return err
			}
			if !pok {
				return fmt.Errorf("%w: %s/%s", sessiontree.ErrParentNotFound, npm, nps)
			}
			if parent.RootMachineID != cur.RootMachineID || parent.RootSessionID != cur.RootSessionID {
				if err := lockSessionTreeRoot(ctx, tx, parent.RootMachineID, parent.RootSessionID); err != nil {
					return err
				}
			}
			newDepth = parent.Depth + 1
			if newDepth+maxRelDepth > sessiontree.HardMaxDepth {
				return fmt.Errorf("%w: reparent depth %d > %d", sessiontree.ErrMaxDepthExceeded, newDepth+maxRelDepth, sessiontree.HardMaxDepth)
			}
			newRootM, newRootS = parent.RootMachineID, parent.RootSessionID
		}

		delta := newDepth - cur.Depth
		// Update target node first (parent + root + depth), then descendants (root + depth).
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET parent_machine=$3, parent_session=$4, root_machine=$5, root_session=$6, depth=$7, updated_at=now()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
			mid, sid, npm, nps, newRootM, newRootS, newDepth))
		if err != nil {
			return err
		}
		for _, k := range subtreeKeys {
			if k.MachineID == mid && k.SessionID == sid {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes
				SET root_machine=$3, root_session=$4, depth=$5, updated_at=now()
				WHERE machine_id=$1 AND session_id=$2`,
				k.MachineID, k.SessionID, newRootM, newRootS, byKey[k].Depth+delta); err != nil {
				return err
			}
		}
		out = updated
		return nil
	})
	return out, err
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
			if n.State.Terminal() {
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
