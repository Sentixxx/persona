package db

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const projectTreeRootQuery = `SELECT node_machine, node_session FROM session_tree_project_root WHERE singleton`

func projectNodeKey(ref string) sessiontree.NodeKey {
	raw, _ := strings.CutPrefix(ref, "session:")
	machine, session, _ := strings.Cut(raw, "/")
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}
}

// InitializeProjectTree registers Main and imports the previous storage once.
// The root row doubles as the completion marker for the transaction.
func (s ProjectStore) InitializeProjectTree(ctx context.Context, machine, main string) error {
	var current sessiontree.NodeKey
	err := s.pool.QueryRow(ctx, projectTreeRootQuery).Scan(&current.MachineID, &current.SessionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	requested := sessiontree.NodeKey{MachineID: machine, SessionID: main}
	if machine != "" && main == "" && current.MachineID == "assistant" && current.SessionID == "main" {
		requested.SessionID = "main"
	}
	if current.SessionID != "" && (requested.MachineID == "" || requested.SessionID == "" || current == requested) {
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rules, err := lockProjectRules(ctx, tx)
		if err != nil {
			return err
		}
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		var root sessiontree.NodeKey
		err = tx.QueryRow(ctx, projectTreeRootQuery+` FOR UPDATE`).Scan(&root.MachineID, &root.SessionID)
		if err == nil {
			if requested.MachineID == "" || requested.SessionID == "" || requested == root {
				return nil
			}
			return moveProjectTreeRoot(ctx, tx, root, requested)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var configuredMachine, configuredMain string
		err = tx.QueryRow(ctx, `SELECT COALESCE(value->>'main_machine_id', value->>'machine_id', ''),
			COALESCE(value->>'main', '') FROM settings WHERE key='assistant'`).Scan(&configuredMachine, &configuredMain)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		root = sessiontree.NodeKey{MachineID: cmp.Or(machine, configuredMachine, "assistant"), SessionID: cmp.Or(main, configuredMain, "main")}
		n, err := registerProjectTreeSession(ctx, tx, root, false)
		if err != nil {
			return err
		}
		if n.Depth != 0 {
			if n, err = reparentSessionTreeTx(ctx, tx, root, sessiontree.NodeKey{}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO session_tree_project_root (node_machine, node_session) VALUES ($1,$2)`, root.MachineID, root.SessionID); err != nil {
			return err
		}
		return migrateProjectRows(ctx, tx, n, rules)
	})
}

func moveProjectTreeRoot(ctx context.Context, tx pgx.Tx, old, next sessiontree.NodeKey) error {
	node, err := registerProjectTreeSession(ctx, tx, next, false)
	if err != nil {
		return err
	}
	if node.Depth != 0 {
		if _, err := reparentSessionTreeTx(ctx, tx, next, sessiontree.NodeKey{}); err != nil {
			return err
		}
	}
	nodes, err := listTreeNodesTx(ctx, tx, old.MachineID, old.SessionID)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		if n.ParentMachineID == old.MachineID && n.ParentSessionID == old.SessionID && sessiontree.KeyOf(n) != next {
			if _, err := reparentSessionTreeTx(ctx, tx, sessiontree.KeyOf(n), next); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE session_tree_attachments SET node_machine=$3, node_session=$4
		WHERE node_machine=$1 AND node_session=$2`, old.MachineID, old.SessionID, next.MachineID, next.SessionID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE session_tree_project_root SET node_machine=$1, node_session=$2 WHERE singleton`, next.MachineID, next.SessionID)
	return err
}

func registerProjectTreeSession(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey, dormant bool) (proto.SessionTreeNode, error) {
	p := sessiontree.DefaultRootPolicy()
	if _, err := tx.Exec(ctx, `INSERT INTO session_tree_nodes
		(machine_id, session_id, root_machine, root_session, depth, max_depth, max_active_children, max_tree_active, hibernated)
		VALUES ($1,$2,$1,$2,0,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, key.MachineID, key.SessionID,
		p.MaxDepth, p.MaxActiveChildren, p.MaxTreeActive, dormant); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return sessionTreeNodeTx(ctx, tx, key)
}

func projectParentTx(ctx context.Context, tx pgx.Tx, project assistantwire.ProjectID) (sessiontree.NodeKey, error) {
	var key sessiontree.NodeKey
	q := projectTreeRootQuery + ` FOR SHARE`
	var args []any
	if project != "" {
		q = `SELECT node_machine, node_session FROM session_tree_projects WHERE id=$1`
		args = append(args, project)
	}
	err := tx.QueryRow(ctx, q, args...).Scan(&key.MachineID, &key.SessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrProjectNotFound
	}
	return key, err
}

func insertProjectNodeTx(ctx context.Context, tx pgx.Tx, parentKey sessiontree.NodeKey, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	parent, err := lockSessionTreeNode(ctx, tx, parentKey.MachineID, parentKey.SessionID)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	n, err := sessiontree.PlanDormantProject(parent, proto.SessionTreeSpawnRequest{
		ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
		MachineID: parent.RootMachineID, SessionID: "pn_" + randomHex16(),
		Title: p.Name, Description: p.Description, DefaultPool: p.DefaultPool, Instructions: p.Scope,
	}, p.CreatedAt)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO session_tree_nodes
		(machine_id, session_id, parent_machine, parent_session, root_machine, root_session, depth, kind,
		title, description, default_pool, workspace_path, max_depth, max_active_children, max_tree_active, instructions, hibernated)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'project',$8,$9,$10,$11,$12,$13,$14,$15,true)`,
		n.MachineID, n.SessionID, n.ParentMachineID, n.ParentSessionID, n.RootMachineID, n.RootSessionID, n.Depth,
		n.Title, n.Description, n.DefaultPool, n.Workspace.Path, n.Policy.MaxDepth, n.Policy.MaxActiveChildren, n.Policy.MaxTreeActive, n.Instructions); err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	definition, err := json.Marshal(p.ProjectSpec)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	return scanProject(tx.QueryRow(ctx, `INSERT INTO session_tree_projects
		(id, definition, revision, created_at, updated_at, node_machine, node_session) VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING `+projectColumns, p.ID, definition, max(1, p.Revision), p.CreatedAt, cmp.Or(p.UpdatedAt, p.CreatedAt), n.MachineID, n.SessionID))
}

func projectFilingNodeTx(ctx context.Context, tx pgx.Tx, subject ProjectSubject, a assistantwire.ProjectAssignment, before assistantwire.ProjectID) (sessiontree.NodeKey, error) {
	var target assistantwire.ProjectID
	if a.State == "assigned" {
		target = a.ProjectID
	}
	parent, err := projectParentTx(ctx, tx, target)
	if err != nil || subject.kind != "session" {
		return parent, err
	}
	var ref [2]string
	if err := json.Unmarshal([]byte(subject.id), &ref); err != nil {
		return sessiontree.NodeKey{}, err
	}
	key := sessiontree.NodeKey{MachineID: ref[0], SessionID: ref[1]}
	hint := projectNodeKey(a.NodeKey)
	if hint.SessionID == key.SessionID && slices.Contains(subject.ids, ProjectSessionKey(hint.MachineID, hint.SessionID)) {
		key = hint
	}
	node, err := projectSessionTx(ctx, tx, key)
	// Prefer the existing registered node across verified machine aliases.
	if errors.Is(err, sessiontree.ErrNodeNotFound) {
		for _, alias := range subject.ids {
			var other [2]string
			if alias == string(subject.id) || json.Unmarshal([]byte(alias), &other) != nil {
				continue
			}
			aliasKey := sessiontree.NodeKey{MachineID: other[0], SessionID: other[1]}
			node, err = projectSessionTx(ctx, tx, aliasKey)
			if !errors.Is(err, sessiontree.ErrNodeNotFound) {
				key = aliasKey
				break
			}
		}
	}
	if errors.Is(err, sessiontree.ErrNodeNotFound) {
		node, err = registerProjectTreeSession(ctx, tx, key, true)
	}
	if err != nil {
		return sessiontree.NodeKey{}, err
	}
	key = sessiontree.KeyOf(node)
	if sessiontree.IsProjectSessionID(key.SessionID) {
		return sessiontree.NodeKey{}, ErrProjectSubject
	}
	// An unlocked no-match removes a previous direct filing. A previously
	// unfiled descendant keeps its topology and can inherit.
	if a.State != "assigned" && a.State != "held_out" && before == "" {
		return key, nil
	}
	root, err := projectParentTx(ctx, tx, "")
	if err != nil {
		return sessiontree.NodeKey{}, err
	}
	var projectNode bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_projects WHERE node_machine=$1 AND node_session=$2)`,
		key.MachineID, key.SessionID).Scan(&projectNode); err != nil {
		return sessiontree.NodeKey{}, err
	}
	if key == root || projectNode || node.Kind == proto.SessionTreeKindProject && node.Depth != 0 {
		return sessiontree.NodeKey{}, ErrProjectSubject
	}
	_, err = reparentSessionTreeTx(ctx, tx, key, parent)
	return key, err
}

func projectSessionTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	n, err := sessionTreeNodeTx(ctx, tx, key)
	if !errors.Is(err, sessiontree.ErrNodeNotFound) {
		return n, err
	}
	n, found, err := scanSessionTreeNode(tx.QueryRow(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE machine_id=$1 AND resume_handle=$2 ORDER BY updated_at DESC LIMIT 1`, key.MachineID, key.SessionID))
	if err == nil && !found {
		err = sessiontree.ErrNodeNotFound
	}
	return n, err
}

func unfileProjectAliasTx(ctx context.Context, tx pgx.Tx, a assistantwire.ProjectAssignment, keep string) error {
	if a.State != "assigned" || a.NodeKey == "" || a.NodeKey == keep {
		return nil
	}
	root, err := projectParentTx(ctx, tx, "")
	if err != nil {
		return err
	}
	_, err = reparentSessionTreeTx(ctx, tx, projectNodeKey(a.NodeKey), root)
	return err
}

func migrateProjectRows(ctx context.Context, tx pgx.Tx, root proto.SessionTreeNode, rules assistantwire.ProjectRuleset) error {
	rows, err := tx.Query(ctx, `SELECT id, definition, revision, created_at, updated_at, '', '' FROM projects ORDER BY id`)
	if err != nil {
		return err
	}
	legacy, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectRecord, error) {
		return scanProject(row)
	})
	if err != nil {
		return err
	}
	nodeKeys := make(map[assistantwire.ProjectID]string, len(legacy))
	for _, p := range legacy {
		// Legacy definitions were independent of topology. Start each under Main.
		p.ParentID = ""
		saved, err := insertProjectNodeTx(ctx, tx, sessiontree.KeyOf(root), p)
		if err != nil {
			return err
		}
		nodeKeys[saved.ID] = saved.NodeKey
	}
	rows, err = tx.Query(ctx, `SELECT subject_kind, subject_id, COALESCE(project_id, ''), state, source, locked,
		confidence, reason, updated_at, candidates, '', '' FROM project_assignments
		WHERE source NOT IN ('parent_inherit', 'todo_link') ORDER BY subject_kind, subject_id`)
	if err != nil {
		return err
	}
	assignments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectAssignment, error) {
		return scanProjectAssignment(row)
	})
	if err != nil {
		return err
	}
	for _, a := range assignments {
		subject, err := ResolveProjectSubject(a.SubjectKind, string(a.SubjectID), nil)
		if err != nil {
			return err
		}
		if a.SubjectKind == "session" && a.Source == "import" {
			var removal time.Time
			err := tx.QueryRow(ctx, `SELECT removed_at FROM project_import_removals WHERE session_key=$1`, a.SubjectID).Scan(&removal)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if SuppressedImport(a, removal) {
				continue
			}
		}
		// An old independent filing may violate the depth limit when moved.
		// Keep the original row and record why the topology could not adopt it.
		work, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		_, err = writeProjectAssignment(ctx, work, subject, a, "", "project_tree_migration", true)
		if err == nil {
			if err := work.Commit(ctx); err != nil {
				return err
			}
			continue
		}
		if rollbackErr := work.Rollback(ctx); rollbackErr != nil {
			return rollbackErr
		}
		if !errors.Is(err, sessiontree.ErrMaxDepthExceeded) && !errors.Is(err, ErrProjectSubject) {
			return err
		}
		skipped := a
		skipped.NodeKey = ""
		skipped.Reason = "tree migration could not move the session: " + err.Error()
		if err := recordProjectAssignmentEvent(ctx, tx, skipped, a.ProjectID, "project_tree_migration", &a); err != nil {
			return err
		}
	}
	for i := range rules.Rules {
		rules.Rules[i].NodeKey = nodeKeys[rules.Rules[i].ProjectID]
	}
	return writeProjectRules(ctx, tx, rules)
}
