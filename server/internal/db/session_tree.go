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
	"github.com/nwverse/persona/server/internal/nodegraphwire"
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
	created_at, updated_at, observed, observed_activity_at, resident`

// sessionTreeTodoLinkKind is the task_links kind of a SessionTree node bound to a To-do: the To-do is the task, the node
// (machine_id/session_id) its external_ref, delivering the work. task_links is the one store of the binding; a node's
// TodoID is read from it (sessionTreeTodoCol) and written through syncSessionTreeTodoLink.
const sessionTreeTodoLinkKind = "session_tree_node"

// sessionTreeTodoCol reads a node's bound To-do from task_links in place of the former session_tree_nodes.todo_id.
const sessionTreeTodoCol = `COALESCE((SELECT l.task_id FROM task_links l WHERE l.kind = '` + sessionTreeTodoLinkKind + `'
		AND l.state = 'confirmed' AND l.role = 'delivery' AND NULLIF(l.meta_json->>'released_at', '') IS NULL AND l.external_ref = session_tree_nodes.machine_id || '/' || session_tree_nodes.session_id
		ORDER BY l.created_at, l.id LIMIT 1), '')`

// SessionTreeTodoLinkRef is the task_links external_ref of the SessionTree node machine/session.
func SessionTreeTodoLinkRef(machine, session string) string { return machine + "/" + session }

// syncSessionTreeTodoLink delegates to the assistant's binding writer inside the
// node transaction. History is released, never deleted; automatic registration
// cannot revive a rejected pair or disturb another binding when it is blocked.
func syncSessionTreeTodoLink(ctx context.Context, tx pgx.Tx, machine, session, todoID, label string, explicit ...bool) error {
	todoID = strings.TrimSpace(todoID)
	automatic := len(explicit) == 0 || !explicit[0]
	ref := SessionTreeTodoLinkRef(machine, session)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
  jsonb_build_array('todo-agent', $1::text, $2::text)::text, 0))`, machine, session); err != nil {
		return err
	}
	if todoID != "" {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todos WHERE id=$1)`, todoID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			todoID = ""
		}
	}
	if _, err := lockTodoAgentMembership(ctx, tx, todoID, machine, session); err != nil {
		return err
	}
	if todoID != "" && automatic {

		current, err := TaskLinksTx(tx).Lookup(ctx, todoID, sessionTreeTodoLinkKind, ref)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && (current.State == "rejected" || bindingReleased(current.MetaJSON)) {
			return nil
		}
	}
	at := time.Now().UTC()
	key := sessiontree.NodeKey{MachineID: machine, SessionID: session}
	if err := releaseNodeDeliveriesTx(ctx, tx, key, todoID, at, !automatic); err != nil {
		return err
	}
	if todoID == "" {
		return syncSessionTreeTodoLinkGraphTx(ctx, tx, machine, session, "", label)
	}
	// The projection and existing node share this transaction. Existing provenance
	// survives automatic registration refreshes.
	_, err := tx.Exec(ctx, `INSERT INTO todo_agents
  (todo_id,machine_id,session_id,linked_at,title,source)
  VALUES ($1,$2,$3,$4,$5,'binding')
  ON CONFLICT (todo_id,machine_id,session_id) DO UPDATE SET
   released_at=NULL,dismissed_at=NULL,linked_at=CASE WHEN $6 THEN todo_agents.linked_at ELSE $4 END,title=CASE WHEN $5<>'' THEN $5 ELSE todo_agents.title END`, todoID, machine, session, at, label, automatic)
	if err != nil {
		return err
	}
	sources, err := todoAgentBindingsTx(ctx, tx, `todo_id=$1 AND machine_id=$2 AND session_id=$3`, todoID, machine, session)
	if err != nil {
		return err
	}
	for _, a := range sources {
		if err := syncTodoNodeBindingTx(ctx, tx, a, automatic, key); err != nil {
			return err
		}
	}
	return syncSessionTreeTodoLinkGraphTx(ctx, tx, machine, session, todoID, label)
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
		&n.CreatedAt, &n.UpdatedAt, &n.Observed, &observedActivityAt, &n.Resident,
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
	return d.sessionTreeUpsertRoot(ctx, req, len(createOnly) != 0 && createOnly[0], false)
}

// SessionTreeCreateRoot registers a root with explicit residency and leaves an existing node intact.
func (d *DB) SessionTreeCreateRoot(ctx context.Context, req proto.SessionTreeRootRequest, resident bool) (proto.SessionTreeNode, error) {
	return d.sessionTreeUpsertRoot(ctx, req, true, resident)
}

func (d *DB) sessionTreeUpsertRoot(ctx context.Context, req proto.SessionTreeRootRequest, createOnly, resident bool) (proto.SessionTreeNode, error) {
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
			if createOnly {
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
			if err := syncSessionTreeGraphNodeTx(ctx, tx, updated); err != nil {
				return err
			}
			out = updated
			return nil
		}
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, resident, created_at, updated_at
			) VALUES ($1,$2,'','',$3,$4,0,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,false,$21,$22,$23,$24,$25,$26,'',$27,now(),now())
			RETURNING `+sessionTreeCols,
			node.MachineID, node.SessionID, node.RootMachineID, node.RootSessionID,
			string(node.Kind), node.Title, node.Description, node.Repo, dirsJSON, node.DefaultPool, node.Zone, node.Instructions,
			string(node.State), node.ProfileArtifact,
			string(node.Workspace.Mode), node.Workspace.Path, node.Workspace.BaseCWD, node.Workspace.Branch,
			node.Workspace.EngineKind, node.Workspace.Dirty,
			node.Policy.MaxDepth, node.Policy.MaxActiveChildren, node.Policy.MaxTreeActive,
			node.Policy.AllowWrite, node.Policy.AllowOutbound, node.Policy.PolicyArtifact, resident))
		if err != nil {
			return err
		}
		if err := syncSessionTreeTodoLink(ctx, tx, node.MachineID, node.SessionID, node.TodoID, node.Title); err != nil {
			return err
		}
		inserted, err = sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: inserted.MachineID, SessionID: inserted.SessionID})
		if err != nil {
			return err
		}
		if err := syncSessionTreeGraphNodeTx(ctx, tx, inserted); err != nil {
			return err
		}
		out = inserted
		return nil
	})
	return out, err
}

// SessionTreeUpdatePolicy commits policy and residency together under the tree's mutation lock.
func (d *DB) SessionTreeUpdatePolicy(ctx context.Context, key sessiontree.NodeKey, policy *proto.SessionTreePolicy, resident bool, expected time.Time) (proto.SessionTreeNode, error) {
	var out proto.SessionTreeNode
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		cur, err := lockSessionTreeNode(ctx, tx, key.MachineID, key.SessionID)
		if err != nil {
			return err
		}
		if err := sessiontree.CheckRuntimeVersion(cur, expected); err != nil {
			return err
		}
		next, err := sessiontree.ApplyPolicyUpdate(cur, policy, resident)
		if err != nil {
			return err
		}
		if next.Policy == cur.Policy && next.Resident == cur.Resident {
			out = cur
			return nil
		}
		var updated bool
		out, updated, err = scanSessionTreeNode(tx.QueryRow(ctx, `UPDATE session_tree_nodes
			SET max_depth=$3, max_active_children=$4, max_tree_active=$5, allow_write=$6,
			    allow_outbound=$7, resident=$8, updated_at=clock_timestamp()
			WHERE machine_id=$1 AND session_id=$2 AND updated_at=$9 RETURNING `+sessionTreeCols,
			key.MachineID, key.SessionID, next.Policy.MaxDepth, next.Policy.MaxActiveChildren,
			next.Policy.MaxTreeActive, next.Policy.AllowWrite, next.Policy.AllowOutbound, next.Resident, expected))
		if err != nil {
			return err
		}
		if !updated {
			return fmt.Errorf("%w: session tree node changed", sessiontree.ErrInvalidState)
		}
		return syncSessionTreeGraphNodeTx(ctx, tx, out)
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
		if err := syncSessionTreeTodoLink(ctx, tx, child.MachineID, child.SessionID, child.TodoID, child.Title, true); err != nil {
			return err
		}
		inserted, err = sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: inserted.MachineID, SessionID: inserted.SessionID})
		if err != nil {
			return err
		}
		if err := syncSessionTreeGraphNodeTx(ctx, tx, inserted); err != nil {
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
// SessionTreeListByRoots is SessionTreeListByRoot for many roots in one query: each root's nodes, in the same order
// SessionTreeListByRoot gives them (depth, then creation), keyed by the trimmed root key. A root without nodes is absent.
func (d *DB) SessionTreeListByRoots(ctx context.Context, roots []sessiontree.NodeKey) (map[sessiontree.NodeKey][]proto.SessionTreeNode, error) {
	out := make(map[sessiontree.NodeKey][]proto.SessionTreeNode, len(roots))
	if len(roots) == 0 {
		return out, nil
	}
	machines, sessions := make([]string, 0, len(roots)), make([]string, 0, len(roots))
	seen := make(map[sessiontree.NodeKey]bool, len(roots))
	for _, r := range roots {
		k := sessiontree.NodeKey{MachineID: strings.TrimSpace(r.MachineID), SessionID: strings.TrimSpace(r.SessionID)}
		if !seen[k] {
			seen[k] = true
			machines, sessions = append(machines, k.MachineID), append(sessions, k.SessionID)
		}
	}
	rows, err := d.pool.Query(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE (root_machine, root_session) IN (SELECT * FROM unnest($1::text[], $2::text[]))
		ORDER BY root_machine, root_session, depth ASC, created_at ASC`, machines, sessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		n, ok, err := scanSessionTreeNode(rows)
		if err != nil {
			return nil, err
		}
		if ok {
			k := sessiontree.NodeKey{MachineID: n.RootMachineID, SessionID: n.RootSessionID}
			out[k] = append(out[k], n)
		}
	}
	return out, rows.Err()
}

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
			AND l.state = 'confirmed' AND l.role = 'delivery' AND NULLIF(l.meta_json->>'released_at', '') IS NULL AND l.external_ref = session_tree_nodes.machine_id || '/' || session_tree_nodes.session_id)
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
		if err := syncSessionTreeGraphNodeTx(ctx, tx, updated); err != nil {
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
			if err := syncSessionTreeTodoLink(ctx, tx, mid, sid, cur.TodoID, cur.Title, true); err != nil {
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
		if err := syncSessionTreeGraphNodeTx(ctx, tx, updated); err != nil {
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
	if err := clearReparentedSessionReferences(ctx, tx, key.MachineID, key.SessionID, cur.ParentMachineID, cur.ParentSessionID); err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, n := range updated {
		if err := checkSessionTreeHandoverEndpoint(ctx, tx, n); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	for _, n := range updated {
		clearAllowlist := n.MachineID == key.MachineID && n.SessionID == key.SessionID
		if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes
			SET parent_machine=$3, parent_session=$4, root_machine=$5, root_session=$6, depth=$7, updated_at=clock_timestamp(),
				max_depth=$8, max_active_children=$9, max_tree_active=$10, allow_write=$11, allow_outbound=$12,
				reference_allowlist=CASE WHEN $13 THEN '[]'::jsonb ELSE reference_allowlist END
			WHERE machine_id=$1 AND session_id=$2`, n.MachineID, n.SessionID, n.ParentMachineID, n.ParentSessionID,
			n.RootMachineID, n.RootSessionID, n.Depth, n.Policy.MaxDepth, n.Policy.MaxActiveChildren, n.Policy.MaxTreeActive,
			n.Policy.AllowWrite, n.Policy.AllowOutbound, clearAllowlist); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	movedID := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
	if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &movedID, Kind: nodegraphwire.ConnSiblingShare}); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Dst: &movedID, Kind: nodegraphwire.ConnSiblingShare}); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := syncSubtreeGraphNodesTx(ctx, tx, updated); err != nil {
		return proto.SessionTreeNode{}, err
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
			n.State = proto.SessionTreeStateCanceled
			if err := syncSessionTreeGraphNodeTx(ctx, tx, n); err != nil {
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
		// Reparenting can commit while the root lock is being acquired. Hold the current row
		// through the patch so its parent and runtime fields come from the same mutation.
		cur, ok, err := scanSessionTreeNode(tx.QueryRow(ctx,
			`SELECT `+sessionTreeCols+` FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`, mid, sid))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s/%s", sessiontree.ErrNodeNotFound, mid, sid)
		}
		if patch.ExpectedParent != "" && cur.ParentEntityRef() != patch.ExpectedParent {
			return sessiontree.ErrParentChanged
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
		if err := syncSessionTreeGraphNodeTx(ctx, tx, updated); err != nil {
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
func (d *DB) SessionTreeContinueNode(ctx context.Context, machine, oldSession string, expected time.Time, reservation assistantwire.SessionTreeLaunchReservation, machineAliases ...string) (proto.SessionTreeNode, error) {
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
		// Insert continuation node first so children can point to it, carrying forward sibling allowlist.
		inserted, _, err := scanSessionTreeNode(tx.QueryRow(ctx, `INSERT INTO session_tree_nodes (
				machine_id, session_id, parent_machine, parent_session, root_machine, root_session,
				depth, kind, title, description, repo, directories, default_pool, zone, instructions, state, profile_artifact,
				workspace_mode, workspace_path, workspace_base_cwd, workspace_branch, workspace_engine, workspace_dirty, auto_commit,
				max_depth, max_active_children, max_tree_active, allow_write, allow_outbound, policy_artifact,
				artifact_summary, resume_handle, handover_artifact, handover_pending, handover_count, predecessor_ref, successor_ref,
				reference_allowlist, resident, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,'active',$16,$17,$18,$19,$20,$21,$22,false,$23,$24,$25,$26,$27,$28,$29,$30,$31,false,$32,$33,'',
				COALESCE((SELECT reference_allowlist FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$34), '[]'::jsonb), $35, now(), now())
			RETURNING `+sessionTreeCols,
			mid, newSID, cur.ParentMachineID, cur.ParentSessionID, cur.RootMachineID, cur.RootSessionID,
			cur.Depth, string(cur.Kind), cur.Title, cur.Description, cur.Repo, dirsJSON, cur.DefaultPool, cur.Zone, cur.Instructions,
			cur.ProfileArtifact,
			string(cur.Workspace.Mode), cur.Workspace.Path, cur.Workspace.BaseCWD, cur.Workspace.Branch,
			cur.Workspace.EngineKind, cur.Workspace.Dirty,
			cur.Policy.MaxDepth, cur.Policy.MaxActiveChildren, cur.Policy.MaxTreeActive,
			cur.Policy.AllowWrite, cur.Policy.AllowOutbound, cur.Policy.PolicyArtifact,
			cur.ArtifactSummary, newSID, artifact, cur.HandoverCount+1, string(oldRef), oldSID, cur.Resident))
		if err != nil {
			return err
		}
		if err := syncSessionTreeTodoLink(ctx, tx, mid, newSID, cur.TodoID, cur.Title); err != nil {
			return err
		}
		inserted, err = sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: inserted.MachineID, SessionID: inserted.SessionID})
		if err != nil {
			return err
		}
		// The continuation keeps the predecessor's durable user @ read grants.
		grantMachines := append([]string{mid, sessiontree.RuntimeMachine(cur)}, machineAliases...)
		slices.Sort(grantMachines)
		grantMachines = slices.DeleteFunc(slices.Compact(grantMachines), func(m string) bool { return m == "" })
		grantSessions := []string{oldSID, cur.ResumeHandle}
		slices.Sort(grantSessions)
		grantSessions = slices.DeleteFunc(slices.Compact(grantSessions), func(sid string) bool { return sid == "" })
		if _, err := tx.Exec(ctx, `INSERT INTO session_tree_user_references
			(granted_to_machine, granted_to_session, target_machine, target_session, message_id, granted_by, granted_at)
			SELECT $1, $2, target_machine, target_session, message_id, granted_by, granted_at
			FROM session_tree_user_references
			WHERE granted_to_machine=ANY($3) AND granted_to_session=ANY($4)
			ON CONFLICT DO NOTHING`, mid, newSID, grantMachines, grantSessions); err != nil {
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
		cur.SuccessorRef = newRef
		if err := syncSessionTreeGraphNodeTx(ctx, tx, cur); err != nil {
			return err
		}
		if err := syncSessionTreeGraphNodeTx(ctx, tx, inserted); err != nil {
			return err
		}
		if _, err := putGraphConnectionTx(ctx, tx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(mid, oldSID),
			Dst:    nodegraphwire.SessionNodeID(mid, newSID),
			Kind:   nodegraphwire.ConnContinues,
			Source: nodegraphwire.SourceRuntime,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
			SELECT $1 || '|' || kind || '|' || dst_node_id, $1, dst_node_id, kind, perms, source, locked, meta, 1, now(), now()
			FROM connections
			WHERE src_node_id = $2 AND kind = 'sibling_share'
			ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING`,
			nodegraphwire.SessionNodeID(mid, newSID).String(),
			nodegraphwire.SessionNodeID(mid, oldSID).String()); err != nil {
			return err
		}
		grantSrcs := make([]string, 0, len(grantMachines)*len(grantSessions))
		for _, gm := range grantMachines {
			for _, gs := range grantSessions {
				grantSrcs = append(grantSrcs, nodegraphwire.SessionNodeID(gm, gs).String())
			}
		}
		if len(grantSrcs) > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
				SELECT DISTINCT ON (dst_node_id)
					$1 || '|quote_grant|' || dst_node_id, $1, dst_node_id, 'quote_grant', perms, source, locked, meta, 1, now(), now()
				FROM connections
				WHERE src_node_id = ANY($2) AND kind = 'quote_grant'
				ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING`,
				nodegraphwire.SessionNodeID(mid, newSID).String(), grantSrcs); err != nil {
				return err
			}
		}
		out = inserted
		return nil
	})
	return out, err
}

// SessionTreeReferenceRules reads the caller's topology and permissions in a single snapshot.
func (d *DB) SessionTreeReferenceRules(ctx context.Context, caller sessiontree.NodeKey, aliases ...string) (nodes []proto.SessionTreeNode, allowlist, grants []sessiontree.NodeKey, err error) {
	if len(aliases) == 0 {
		aliases = []string{caller.MachineID}
	}
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if len(aliases) > 1 {
			var exact int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM session_tree_nodes WHERE machine_id=ANY($1) AND session_id=$2`, aliases, caller.SessionID).Scan(&exact); err != nil {
				return err
			}
			if exact > 1 {
				return sessiontree.ErrInvalidRef
			}
		}
		node, ok, err := scanSessionTreeNode(tx.QueryRow(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
			WHERE (machine_id=ANY($1) AND session_id=$2)
			   OR (resume_handle=$2 AND (machine_id=ANY($1) OR runtime_machine=ANY($1) OR (runtime_machine='' AND session_id LIKE 'pn_%' AND root_machine=ANY($1))))
			ORDER BY (machine_id=ANY($1) AND session_id=$2) DESC, (successor_ref='') DESC, updated_at DESC, machine_id, session_id LIMIT 1`,
			aliases, caller.SessionID))
		if err != nil || !ok {
			return err
		}
		nodes, err = listTreeNodesTx(ctx, tx, node.RootMachineID, node.RootSessionID)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT reference_allowlist FROM session_tree_nodes WHERE machine_id=$1 AND session_id=$2`,
			node.MachineID, node.SessionID).Scan(&allowlist); err != nil {
			return err
		}
		grantMachines := append(slices.Clone(aliases), node.MachineID, sessiontree.RuntimeMachine(node))
		slices.Sort(grantMachines)
		grantMachines = slices.DeleteFunc(slices.Compact(grantMachines), func(m string) bool { return m == "" })
		rows, err := tx.Query(ctx, `SELECT DISTINCT target_machine, target_session FROM session_tree_user_references
			WHERE granted_to_machine=ANY($1) AND granted_to_session IN ($2, $3, $4)`,
			grantMachines, node.SessionID, caller.SessionID, node.ResumeHandle)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key sessiontree.NodeKey
			if err := rows.Scan(&key.MachineID, &key.SessionID); err != nil {
				return err
			}
			grants = append(grants, key)
		}
		return rows.Err()
	})
	return nodes, allowlist, grants, err
}

// SessionTreeSetReferenceAllowlist replaces one node's sibling permissions under the tree's mutation lock.
func (d *DB) SessionTreeSetReferenceAllowlist(ctx context.Context, actor, child sessiontree.NodeKey, targets []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error) {
	decision := sessiontree.ReferenceAllowlistParent
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		node, ok, err := scanSessionTreeNode(tx.QueryRow(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
			WHERE machine_id=$1 AND session_id=$2`, child.MachineID, child.SessionID))
		if err != nil || !ok {
			return err
		}
		if err := lockSessionTreeRoot(ctx, tx, node.RootMachineID, node.RootSessionID); err != nil {
			return err
		}
		nodes, err := listTreeNodesTx(ctx, tx, node.RootMachineID, node.RootSessionID)
		if err != nil {
			return err
		}
		decision = sessiontree.ValidateReferenceAllowlist(sessiontree.NewReferenceTree(nodes), actor, child, targets)
		if decision != sessiontree.ReferenceAllowed {
			return nil
		}
		if targets == nil {
			targets = []sessiontree.NodeKey{}
		}
		if _, err = tx.Exec(ctx, `UPDATE session_tree_nodes SET reference_allowlist=$3 WHERE machine_id=$1 AND session_id=$2`,
			child.MachineID, child.SessionID, targets); err != nil {
			return err
		}
		return syncSessionTreeAllowlistGraphTx(ctx, tx, child, targets)
	})
	return decision, err
}

// SessionTreeRecordUserReferences stores the verified mention batch atomically and deduplicates app retries.
func (d *DB) SessionTreeRecordUserReferences(ctx context.Context, to sessiontree.NodeKey, messageID string, targets []sessiontree.NodeKey) error {
	machines := make([]string, 0, len(targets))
	sessions := make([]string, 0, len(targets))
	for _, target := range targets {
		machines = append(machines, target.MachineID)
		sessions = append(sessions, target.SessionID)
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO session_tree_user_references
			(granted_to_machine, granted_to_session, target_machine, target_session, message_id)
			SELECT $1, $2, target.machine, target.session, $3
			FROM unnest($4::text[], $5::text[]) AS target(machine, session)
			ON CONFLICT DO NOTHING`, to.MachineID, to.SessionID, messageID, machines, sessions); err != nil {
			return err
		}
		return syncSessionTreeUserGrantsGraphTx(ctx, tx, to, messageID, targets)
	})
}
