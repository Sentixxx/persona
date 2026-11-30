package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const sessionTreeCols = `machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
	depth, kind, title, project_id, state, profile_artifact,
	workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
	max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
	artifact_summary, created_at, updated_at`

func scanSessionTreeNode(row pgx.Row) (proto.SessionTreeNode, bool, error) {
	var n proto.SessionTreeNode
	var kind, state, wsMode string
	err := row.Scan(
		&n.MachineID, &n.SessionID, &n.ParentMachineID, &n.ParentSessionID, &n.RootMachineID, &n.RootSessionID,
		&n.Depth, &kind, &n.Title, &n.ProjectID, &state, &n.ProfileArtifact,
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
				SET kind=$3, title=$4, project_id=$5, profile_artifact=$6, workspace_mode=$7, workspace_path=$8,
				    workspace_base_cwd=$9, workspace_branch=$10, workspace_engine=$11, workspace_dirty=$12,
				    max_depth=$13, max_active_children=$14, max_tree_active=$15, allow_write=$16,
				    allow_outbound=$17, policy_artifact=$18, updated_at=now()
				WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
				node.MachineID, node.SessionID, string(node.Kind), node.Title, node.ProjectID, node.ProfileArtifact,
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
				depth, kind, title, project_id, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, created_at, updated_at
			) VALUES ($1,$2,'','',$3,$4,0,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,false,$16,$17,$18,$19,$20,$21,'',now(),now())
			RETURNING `+sessionTreeCols,
			node.MachineID, node.SessionID, node.RootMachineID, node.RootSessionID,
			string(node.Kind), node.Title, node.ProjectID, string(node.State), node.ProfileArtifact,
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
				depth, kind, title, project_id, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,false,$19,$20,$21,$22,$23,$24,'',now(),now())
			RETURNING `+sessionTreeCols,
			child.MachineID, child.SessionID, child.ParentMachineID, child.ParentSessionID,
			child.RootMachineID, child.RootSessionID, child.Depth, string(child.Kind), child.Title,
			child.ProjectID, string(child.State), child.ProfileArtifact,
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
		projectID := cur.ProjectID
		if req.ProjectID != nil {
			projectID = strings.TrimSpace(*req.ProjectID)
		}
		updated, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET state=$3, workspace_dirty=$4, artifact_summary=$5, project_id=$6, updated_at=now()
			WHERE machine_id=$1 AND session_id=$2 RETURNING `+sessionTreeCols,
			mid, sid, string(req.State), dirty, summary, projectID))
		if err != nil {
			return err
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
