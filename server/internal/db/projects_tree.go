package db

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

const projectTreeRootQuery = `SELECT node_machine, node_session FROM session_tree_project_root WHERE singleton`

func projectNodeKey(ref string) sessiontree.NodeKey {
	raw, _ := strings.CutPrefix(ref, "session:")
	machine, session, _ := strings.Cut(raw, "/")
	return sessiontree.NodeKey{MachineID: machine, SessionID: session}
}

const (
	projectTreeRepairMarker         = "project_tree.filing_repair"
	projectTreeReconciliationMarker = "project_tree.filing_and_manager_repair"
)

func (s ProjectStore) ProjectTreeRoot(ctx context.Context) (sessiontree.NodeKey, error) {
	var root sessiontree.NodeKey
	err := s.pool.QueryRow(ctx, projectTreeRootQuery).Scan(&root.MachineID, &root.SessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return root, err
}

func (s ProjectStore) InitializeProjectTree(ctx context.Context, machine, main string) error {
	var current sessiontree.NodeKey
	var repaired bool
	err := s.pool.QueryRow(ctx, `SELECT node_machine, node_session,
		EXISTS (SELECT 1 FROM settings WHERE key=$1) FROM session_tree_project_root WHERE singleton`, projectTreeReconciliationMarker).
		Scan(&current.MachineID, &current.SessionID, &repaired)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	requested := sessiontree.NodeKey{MachineID: machine, SessionID: main}
	if machine != "" && main == "" && current.MachineID == "assistant" && current.SessionID == "main" {
		requested.SessionID = "main"
	}
	useRequested := requested.MachineID != "" && requested.SessionID != ""
	if repaired && (!useRequested || current == requested) {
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
		initial := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !initial {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key=$1)`, projectTreeReconciliationMarker).Scan(&repaired); err != nil {
			return err
		}
		if repaired && (!useRequested || root == requested) {
			return nil
		}
		// Reparent acquires tree roots in key order. Take the existing roots
		// before registering Main or locking individual nodes during the import.
		if err := lockProjectTreeRoots(ctx, tx); err != nil {
			return err
		}
		if initial {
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
				if _, err := reparentSessionTreeTx(ctx, tx, root, sessiontree.NodeKey{}); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO session_tree_project_root (node_machine, node_session) VALUES ($1,$2)`, root.MachineID, root.SessionID); err != nil {
				return err
			}
			if err := syncProjectRootLabelTx(ctx, tx, root); err != nil {
				return err
			}
		} else if useRequested && root != requested {
			if err := moveProjectTreeRoot(ctx, tx, root, requested); err != nil {
				return err
			}
			root = requested
		}
		if repaired {
			return nil
		}
		var previouslyRepaired bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key=$1)`, projectTreeRepairMarker).Scan(&previouslyRepaired); err != nil {
			return err
		}
		if previouslyRepaired {
			if err := migrateLegacyProjectFilings(ctx, tx, true, true); err != nil {
				return err
			}
		} else if err := migrateProjectRows(ctx, tx, root, rules, !initial); err != nil {
			return err
		}
		if err := reconcileLegacyProjectManagers(ctx, tx); err != nil {
			return err
		}
		if err := syncProjectRootLabelTx(ctx, tx, root); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1, 'true'::jsonb), ($2, 'true'::jsonb)
   ON CONFLICT (key) DO NOTHING`, projectTreeRepairMarker, projectTreeReconciliationMarker)
		return err
	})
}

// lockProjectTreeRoots is used for multi-tree batches that may touch any saved root.
func lockProjectTreeRoots(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT machine_id, session_id FROM session_tree_nodes WHERE depth=0`)
	if err != nil {
		return err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessiontree.NodeKey, error) {
		var key sessiontree.NodeKey
		err := row.Scan(&key.MachineID, &key.SessionID)
		return key, err
	})
	if err != nil {
		return err
	}
	return lockSessionTreeRoots(ctx, tx, roots)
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
	rows, err := tx.Query(ctx, `UPDATE session_tree_attachments SET node_machine=$3, node_session=$4
		WHERE node_machine=$1 AND node_session=$2
		RETURNING `+projectAssignmentColumns, old.MachineID, old.SessionID, next.MachineID, next.SessionID)
	if err != nil {
		return err
	}
	movedAttachments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectAssignment, error) {
		return scanProjectAssignment(row)
	})
	if err != nil {
		return err
	}
	if len(movedAttachments) > 0 {
		oldSrc := nodegraphwire.SessionNodeID(old.MachineID, old.SessionID)
		if err := deleteGraphConnectionsTx(ctx, tx, nodegraphwire.ConnFilter{Src: &oldSrc, Kind: nodegraphwire.ConnBelongsTo}); err != nil {
			return err
		}
		for _, a := range movedAttachments {
			if err := syncProjectAttachmentGraphTx(ctx, tx, a, next); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE session_tree_project_root SET node_machine=$1, node_session=$2 WHERE singleton`, next.MachineID, next.SessionID); err != nil {
		return err
	}
	return syncProjectRootLabelTx(ctx, tx, next)
}

func registerProjectTreeSession(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey, dormant bool) (proto.SessionTreeNode, error) {
	p := sessiontree.DefaultRootPolicy()
	state := proto.SessionTreeStateActive
	if dormant {
		state = proto.SessionTreeStateArchived
	}
	if _, err := tx.Exec(ctx, `INSERT INTO session_tree_nodes
		(machine_id, session_id, root_machine, root_session, depth, state, max_depth, max_active_children, max_tree_active, hibernated, observed)
		VALUES ($1,$2,$1,$2,0,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, key.MachineID, key.SessionID,
		string(state), p.MaxDepth, p.MaxActiveChildren, p.MaxTreeActive, dormant, dormant); err != nil {
		return proto.SessionTreeNode{}, err
	}
	n, err := sessionTreeNodeTx(ctx, tx, key)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := syncSessionTreeGraphNodeTx(ctx, tx, n); err != nil {
		return proto.SessionTreeNode{}, err
	}
	return n, nil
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
	saved, err := scanProject(tx.QueryRow(ctx, `INSERT INTO session_tree_projects
		(id, definition, revision, created_at, updated_at, node_machine, node_session, manager_direction_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+projectColumns,
		p.ID, definition, max(1, p.Revision), p.CreatedAt, cmp.Or(p.UpdatedAt, p.CreatedAt), n.MachineID, n.SessionID,
		cmp.Or(p.MasterDirectionID, wireids.ConversationID(n.SessionID))))
	if err == nil && p.MasterDirectionID != "" {
		_, err = tx.Exec(ctx, `UPDATE session_tree_nodes SET resume_handle=$3, runtime_machine=COALESCE(
			NULLIF((SELECT value -> $3 ->> 'machine_id' FROM settings WHERE key='assistant.directions'), ''), '')
			WHERE (machine_id, session_id)=($1,$2)`, n.MachineID, n.SessionID, p.MasterDirectionID)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "session_tree_project_manager_unique" {
		return saved, ErrProjectManagerBound
	}
	if err != nil {
		return saved, err
	}
	if treeNode, terr := sessionTreeNodeTx(ctx, tx, sessiontree.NodeKey{MachineID: n.MachineID, SessionID: n.SessionID}); terr == nil {
		if serr := syncSessionTreeGraphNodeTx(ctx, tx, treeNode); serr != nil {
			return saved, serr
		}
	}
	if err := syncProjectGraphTx(ctx, tx, saved); err != nil {
		return saved, err
	}
	return saved, nil
}

// RegisterProjectManager commits a leader and its project binding together. A
// missing NodeKey indicates creation; otherwise the caller supplies the old binding.
func (s ProjectStore) RegisterProjectManager(ctx context.Context, p assistantwire.ProjectRecord, leader wireids.ConversationID,
	keepRuntime bool, values map[string]any,
) (saved assistantwire.ProjectRecord, err error) {
	create := p.NodeKey == ""
	if create {
		if err := s.InitializeProjectTree(ctx, "", ""); err != nil {
			return saved, err
		}
	}
	keys, raws, err := encodeSettings(values)
	if err != nil {
		return saved, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if create {
			p.MasterDirectionID = leader
			saved, err = createProjectTx(ctx, tx, p)
		} else {
			if err := lockProjectsForWrite(ctx, tx); err != nil {
				return err
			}
			saved, err = scanProject(tx.QueryRow(ctx, `UPDATE session_tree_projects SET manager_direction_id=$2,
				definition=jsonb_set(definition,'{master_direction_id}',to_jsonb($2::text)), revision=revision+1
				WHERE id=$1 AND revision=$3 AND manager_direction_id=$4
				AND definition->>'status' NOT IN ('archived','merged') RETURNING `+projectColumns,
				p.ID, leader, p.Revision, p.MasterDirectionID))
			if errors.Is(err, ErrProjectNotFound) {
				return ErrProjectConflict
			}
		}
		if err != nil {
			return err
		}
		if !keepRuntime {
			key := projectNodeKey(saved.NodeKey)
			n, err := lockSessionTreeNode(ctx, tx, key.MachineID, key.SessionID)
			if err != nil {
				return err
			}
			if !create && n.ResumeHandle != "" {
				if err := insertSessionTreeEvent(ctx, tx, ProjectManagerReboundEvent(n)); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE session_tree_launches SET phase='failed'
				WHERE (machine_id,session_id)=($1,$2) AND phase IN ('reserved','dispatched')`, key.MachineID, key.SessionID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET resume_handle='', runtime_machine='', state='active',
				hibernated=true, hibernating=false, hibernated_at=NULL, handover_pending=false, retry_count=0,
				retry_after=NULL, retry_anchor='', last_error='', last_error_kind='', final_failure_notified=false,
				updated_at=clock_timestamp() WHERE (machine_id,session_id)=($1,$2)`, key.MachineID, key.SessionID); err != nil {
				return err
			}
			if updatedNode, nerr := sessionTreeNodeTx(ctx, tx, key); nerr == nil {
				if serr := syncSessionTreeGraphNodeTx(ctx, tx, updatedNode); serr != nil {
					return serr
				}
			}
		} else if !create {
			key := projectNodeKey(saved.NodeKey)
			n, err := lockSessionTreeNode(ctx, tx, key.MachineID, key.SessionID)
			if err != nil {
				return err
			}
			if n.ResumeHandle != "" && n.ResumeHandle != leader.String() {
				if err := insertSessionTreeEvent(ctx, tx, ProjectManagerReboundEvent(n)); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE session_tree_nodes SET resume_handle=$3, runtime_machine=COALESCE(
				NULLIF((SELECT value -> $3 ->> 'machine_id' FROM settings WHERE key='assistant.directions'), ''), runtime_machine),
				updated_at=clock_timestamp() WHERE (machine_id,session_id)=($1,$2)`, key.MachineID, key.SessionID, leader); err != nil {
				return err
			}
			if updatedNode, nerr := sessionTreeNodeTx(ctx, tx, key); nerr == nil {
				if serr := syncSessionTreeGraphNodeTx(ctx, tx, updatedNode); serr != nil {
					return serr
				}
			}
		}
		if err := syncProjectGraphTx(ctx, tx, saved); err != nil {
			return err
		}
		return putSettings(ctx, tx, "settings", keys, raws)
	})
	return saved, err
}

// ProjectManagerReboundEvent preserves the replaced runtime's history address.
func ProjectManagerReboundEvent(n proto.SessionTreeNode) proto.SessionTreeEvent {
	previous := string(proto.SessionEntityRef(sessiontree.RuntimeMachine(n), n.ResumeHandle))
	return proto.SessionTreeEvent{
		EventKey: "project-manager-rebound:" + string(n.EntityRef()) + ":" + previous, Kind: proto.SessionTreeEventManagerRebound,
		NodeRef: n.EntityRef(), RootRef: n.RootEntityRef(), ParentRef: n.ParentEntityRef(),
		Evidence: []string{previous}, CreatedAt: time.Now().UTC(),
	}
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
	key := subject.node
	if !subject.resolved || !ValidFilingNodeKey(key) {
		return sessiontree.NodeKey{}, ErrProjectSubject
	}
	node, err := sessionTreeNodeTx(ctx, tx, key)
	if errors.Is(err, sessiontree.ErrNodeNotFound) {
		node, err = registerProjectTreeSession(ctx, tx, key, true)
	}
	if err != nil {
		return sessiontree.NodeKey{}, err
	}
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

func resolveProjectSubjectTx(ctx context.Context, tx pgx.Tx, subject ProjectSubject) (ProjectSubject, error) {
	return subject.ResolveSession(func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if byHandle {
			n, found, err := scanSessionTreeNode(tx.QueryRow(ctx, `SELECT `+sessionTreeCols+` FROM session_tree_nodes
				WHERE (machine_id=$1 OR runtime_machine=$1) AND resume_handle=$2 ORDER BY updated_at DESC, session_id LIMIT 1`, key.MachineID, key.SessionID))
			if !found || err != nil {
				return nil, err
			}
			return &n, nil
		}
		n, err := sessionTreeNodeTx(ctx, tx, key)
		if errors.Is(err, sessiontree.ErrNodeNotFound) {
			return nil, nil
		}
		return &n, err
	})
}

func projectSessionHeldOutTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `WITH RECURSIVE ancestors AS (
		SELECT machine_id, session_id, parent_machine, parent_session FROM session_tree_nodes
		WHERE (machine_id, session_id) = ($1, $2)
		UNION ALL
		SELECT n.machine_id, n.session_id, n.parent_machine, n.parent_session FROM session_tree_nodes n
		JOIN ancestors a ON (n.machine_id, n.session_id) = (a.parent_machine, a.parent_session)
	)
	SELECT EXISTS (SELECT 1 FROM ancestors a JOIN session_tree_attachments f
		ON (f.node_machine, f.node_session) = (a.machine_id, a.session_id)
		WHERE f.subject_kind = 'session' AND f.state = 'held_out' AND f.locked)`, key.MachineID, key.SessionID).Scan(&held)
	return held, err
}

// nearestTreeProjectTx uses only persisted edges and hold-outs, including on
// intermediate sessions. A direct attachment records a decision, not an edge.
func nearestTreeProjectTx(ctx context.Context, tx pgx.Tx, key sessiontree.NodeKey) (assistantwire.ProjectID, string, error) {
	var project assistantwire.ProjectID
	var status string
	err := tx.QueryRow(ctx, `WITH RECURSIVE ancestors AS (
		SELECT n.machine_id, n.session_id, n.parent_machine, n.parent_session, n.depth
		FROM session_tree_nodes n WHERE (n.machine_id,n.session_id)=($1,$2)
		UNION ALL
		SELECT n.machine_id, n.session_id, n.parent_machine, n.parent_session, n.depth
		FROM session_tree_nodes n JOIN ancestors a ON (n.machine_id,n.session_id)=(a.parent_machine,a.parent_session)
		WHERE NOT EXISTS (SELECT 1 FROM session_tree_attachments f WHERE f.subject_kind='session'
			AND (f.node_machine,f.node_session)=(a.machine_id,a.session_id) AND f.state='held_out' AND f.locked)
	)
	SELECT p.id, p.definition->>'status' FROM ancestors a JOIN session_tree_projects p
		ON (p.node_machine,p.node_session)=(a.machine_id,a.session_id)
	ORDER BY a.depth DESC LIMIT 1`, key.MachineID, key.SessionID).Scan(&project, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return project, status, err
}

func reparentProjectFilingTx(ctx context.Context, tx pgx.Tx, key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	if err := lockProjectsForWrite(ctx, tx); err != nil {
		return proto.SessionTreeNode{}, err
	}
	subject, err := ResolveProjectSubject("session", ProjectSessionKey(key.MachineID, key.SessionID), nil)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	subject, err = resolveProjectSubjectTx(ctx, tx, subject)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	key = subject.node
	if parent.SessionID != "" {
		parentSubject, err := ResolveProjectSubject("session", ProjectSessionKey(parent.MachineID, parent.SessionID), nil)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		parentSubject, err = resolveProjectSubjectTx(ctx, tx, parentSubject)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		parent = parentSubject.node
	}
	cur, err := sessionTreeNodeTx(ctx, tx, key)
	if err != nil || cur.ParentMachineID == parent.MachineID && cur.ParentSessionID == parent.SessionID {
		return cur, err
	}
	var protected bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM session_tree_project_root WHERE (node_machine,node_session)=($1,$2)
		UNION ALL SELECT 1 FROM session_tree_projects WHERE (node_machine,node_session)=($1,$2))`,
		key.MachineID, key.SessionID).Scan(&protected); err != nil {
		return cur, err
	}
	if protected {
		return cur, sessiontree.ErrInvalidState
	}
	if err := lockProjectSubjects(ctx, tx, subject); err != nil {
		return cur, err
	}
	current, err := reconcileProjectSubject(ctx, tx, subject)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return cur, err
	}
	if current.Locked {
		return cur, sessiontree.ErrInvalidState
	}
	before, _, err := nearestTreeProjectTx(ctx, tx, key)
	if err != nil {
		return cur, err
	}
	out, err := reparentSessionTreeTx(ctx, tx, key, parent)
	if err != nil {
		return out, err
	}
	target, status, err := nearestTreeProjectTx(ctx, tx, key)
	if err != nil || before == target {
		return out, err
	}
	if target != "" && status != "active" {
		return out, ErrProjectConflict
	}
	now := time.Now().UTC()
	next, _, err := FilingAfterReparent(current, before, target, now)
	if err != nil {
		return out, err
	}
	if _, err := persistProjectAssignment(ctx, tx, subject, next, key, current.ProjectID, "tree_reparent", false); err != nil {
		return out, err
	}
	return out, updateDescendantFilingsTx(ctx, tx, key, now)
}

func updateDescendantFilingsTx(ctx context.Context, tx pgx.Tx, root sessiontree.NodeKey, now time.Time) error {
	rows, err := tx.Query(ctx, `WITH RECURSIVE descendants(machine_id,session_id) AS (
		SELECT machine_id,session_id FROM session_tree_nodes WHERE (parent_machine,parent_session)=($1,$2)
		UNION ALL SELECT n.machine_id,n.session_id FROM session_tree_nodes n
		JOIN descendants d ON (n.parent_machine,n.parent_session)=(d.machine_id,d.session_id)
	)
	SELECT `+projectAssignmentColumns+` FROM session_tree_attachments
	WHERE subject_kind='session' AND state='assigned' AND NOT pending_move
	AND (node_machine,node_session) IN (SELECT machine_id,session_id FROM descendants) ORDER BY subject_id`, root.MachineID, root.SessionID)
	if err != nil {
		return err
	}
	assignments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectAssignment, error) {
		return scanProjectAssignment(row)
	})
	if err != nil {
		return err
	}
	for _, current := range assignments {
		subject, err := ResolveProjectSubject("session", string(current.SubjectID), nil)
		if err != nil {
			return err
		}
		subject, err = resolveProjectSubjectTx(ctx, tx, subject)
		if err != nil {
			return err
		}
		if err := lockProjectSubjects(ctx, tx, subject); err != nil {
			return err
		}
		target, status, err := nearestTreeProjectTx(ctx, tx, subject.node)
		if err != nil {
			return err
		}
		next, changed, err := FilingAfterReparent(current, current.ProjectID, target, now)
		if err != nil {
			return err
		}
		if changed {
			if target != "" && status != "active" {
				return ErrProjectConflict
			}
			if _, err := persistProjectAssignment(ctx, tx, subject, next, subject.node, current.ProjectID, "tree_reparent", false); err != nil {
				return err
			}
		}
	}
	return nil
}

func unfileProjectAliasTx(ctx context.Context, tx pgx.Tx, a assistantwire.ProjectAssignment, keep string) (bool, error) {
	if a.State != "assigned" || a.PendingMove || a.NodeKey == "" || a.NodeKey == keep {
		return false, nil
	}
	root, err := projectParentTx(ctx, tx, "")
	if err != nil {
		return false, err
	}
	_, err = reparentSessionTreeTx(ctx, tx, projectNodeKey(a.NodeKey), root)
	return err == nil, err
}

// legacyProjectOrder visits a project's legacy parent before the project itself.
func legacyProjectOrder(legacy []assistantwire.ProjectRecord) []assistantwire.ProjectRecord {
	index := make(map[assistantwire.ProjectID]assistantwire.ProjectRecord, len(legacy))
	for _, p := range legacy {
		index[p.ID] = p
	}
	seen := make(map[assistantwire.ProjectID]bool, len(legacy))
	ordered := make([]assistantwire.ProjectRecord, 0, len(legacy))
	var visit func(assistantwire.ProjectRecord)
	visit = func(p assistantwire.ProjectRecord) {
		if seen[p.ID] {
			return
		}
		seen[p.ID] = true
		if parent, ok := index[p.ParentID]; ok {
			visit(parent)
		}
		ordered = append(ordered, p)
	}
	for _, p := range legacy {
		visit(p)
	}
	return ordered
}

func migrateProjectRows(ctx context.Context, tx pgx.Tx, root sessiontree.NodeKey, rules assistantwire.ProjectRuleset, repair bool) error {
	rows, err := tx.Query(ctx, `SELECT id, definition, revision, created_at, updated_at, '', '', '', '' FROM projects ORDER BY id`)
	if err != nil {
		return err
	}
	legacy, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectRecord, error) {
		return scanProject(row)
	})
	if err != nil {
		return err
	}
	current, err := listProjects(ctx, tx)
	if err != nil {
		return err
	}
	existing := make(map[assistantwire.ProjectID]assistantwire.ProjectRecord, len(current))
	for _, p := range current {
		existing[p.ID] = p
	}
	for _, p := range legacyProjectOrder(legacy) {
		saved, err := restoreLegacyProject(ctx, tx, root, p, existing)
		if err != nil {
			return err
		}
		existing[p.ID] = saved
	}
	if err := repairDuplicateFilingMoves(ctx, tx); err != nil {
		return err
	}
	if err := migrateLegacyProjectFilings(ctx, tx, repair, false); err != nil {
		return err
	}
	for i := range rules.Rules {
		rules.Rules[i].NodeKey = existing[rules.Rules[i].ProjectID].NodeKey
	}
	return writeProjectRules(ctx, tx, rules)
}

func migrateLegacyProjectFilings(ctx context.Context, tx pgx.Tx, repair, lockedOnly bool) error {
	rows, err := tx.Query(ctx, `SELECT subject_kind, subject_id, COALESCE(project_id, ''), state, source, locked,
		confidence, reason, updated_at, candidates, '', '', false FROM project_assignments
		WHERE source NOT IN ('parent_inherit', 'todo_link') AND (NOT $1 OR locked) ORDER BY subject_kind, subject_id`, lockedOnly)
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
		if repair && !a.Locked {
			var imported bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_assignment_events
				WHERE subject_kind=$1 AND subject_id=$2 AND actor='project_tree_migration' AND node_key<>'')`,
				a.SubjectKind, a.SubjectID).Scan(&imported); err != nil {
				return err
			}
			if imported {
				continue
			}
		}
		subject, err := ResolveProjectSubject(a.SubjectKind, string(a.SubjectID), nil)
		if errors.Is(err, ErrProjectSubject) {
			// A malformed historical key has no filing API identity. Keep its legacy row.
			continue
		}
		if err != nil {
			return err
		}
		if err := importProjectFilingTx(ctx, tx, subject, a, "project_tree_migration", true); err != nil {
			return err
		}
	}
	return nil
}

func reconcileLegacyProjectManagers(ctx context.Context, tx pgx.Tx) error {
	// Preserve the old conversation address in the tree's history before
	// changing the live destination. The old conversation and its history
	// stay at their original address.
	rows, err := tx.Query(ctx, `WITH replacements AS (
   SELECT n.machine_id, n.session_id, n.parent_machine, n.parent_session, n.root_machine, n.root_session,
    n.resume_handle AS previous_handle,
    COALESCE(NULLIF(n.runtime_machine,''), CASE WHEN n.machine_id='assistant' THEN n.root_machine ELSE n.machine_id END) AS previous_machine,
    p.manager_direction_id AS lead, COALESCE(NULLIF(d.value -> p.manager_direction_id ->> 'machine_id',''),'') AS lead_machine
   FROM session_tree_projects p
   JOIN session_tree_nodes n ON (n.machine_id,n.session_id)=(p.node_machine,p.node_session)
   LEFT JOIN settings d ON d.key='assistant.directions'
   WHERE p.manager_direction_id=p.definition->>'master_direction_id'
     AND p.manager_direction_id<>p.node_session AND n.resume_handle<>p.manager_direction_id
     AND n.resume_handle<>''
 ), history AS (
   INSERT INTO session_tree_events (parent_ref, node_ref, event)
   SELECT 'session:'||parent_machine||'/'||parent_session, 'session:'||machine_id||'/'||session_id,
    jsonb_build_object('event_key', 'legacy-manager:'||machine_id||'/'||session_id,
     'kind', 'manager_rebound', 'node_ref', 'session:'||machine_id||'/'||session_id,
     'root_ref', 'session:'||root_machine||'/'||root_session,
     'parent_ref', 'session:'||parent_machine||'/'||parent_session,
     'evidence', jsonb_build_array('session:'||previous_machine||'/'||previous_handle),
     'created_at', now())
   FROM replacements
 ), launches AS (
   UPDATE session_tree_launches l SET phase='failed' FROM replacements r
   WHERE (l.machine_id,l.session_id)=(r.machine_id,r.session_id) AND l.phase IN ('reserved','dispatched')
 )
 UPDATE session_tree_nodes n SET resume_handle=r.lead, runtime_machine=r.lead_machine,
   state='active', hibernated=true, hibernating=false, hibernated_at=NULL, handover_pending=false,
   retry_count=0, retry_after=NULL, retry_anchor='', last_error='', last_error_kind='',
   final_failure_notified=false, updated_at=clock_timestamp()
 FROM replacements r WHERE (n.machine_id,n.session_id)=(r.machine_id,r.session_id)
 RETURNING n.machine_id, n.session_id`)
	if err != nil {
		return err
	}
	reboundKeys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessiontree.NodeKey, error) {
		var key sessiontree.NodeKey
		err := row.Scan(&key.MachineID, &key.SessionID)
		return key, err
	})
	if err != nil {
		return err
	}
	for _, key := range reboundKeys {
		n, err := sessionTreeNodeTx(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := syncSessionTreeGraphNodeTx(ctx, tx, n); err != nil {
			return err
		}
	}
	projs, err := listProjects(ctx, tx)
	if err != nil {
		return err
	}
	for _, p := range projs {
		if err := syncProjectGraphTx(ctx, tx, p); err != nil {
			return err
		}
	}
	return nil
}

func restoreLegacyProject(ctx context.Context, tx pgx.Tx, root sessiontree.NodeKey, p assistantwire.ProjectRecord,
	existing map[assistantwire.ProjectID]assistantwire.ProjectRecord,
) (assistantwire.ProjectRecord, error) {
	saved, found := existing[p.ID]
	if found && (p.ParentID == "" || saved.ParentID != "" || saved.Revision != p.Revision) {
		return saved, nil
	}
	wanted := p.ParentID
	parent := root
	if previous, ok := existing[wanted]; ok && !legacyParentCycle(p.ID, previous, existing) {
		parent = projectNodeKey(previous.NodeKey)
	} else {
		p.ParentID = ""
	}

	var err error
	if found {
		p = saved
		if parent != root {
			p.ParentID = wanted
			_, err = reparentSessionTreeTx(ctx, tx, projectNodeKey(saved.NodeKey), parent)
			if errors.Is(err, sessiontree.ErrMaxDepthExceeded) {
				p.ParentID, err = "", nil
			}
		}
	} else {
		// Check depth before inserting so an over-limit project starts under Main.
		n, readErr := sessionTreeNodeTx(ctx, tx, parent)
		if readErr != nil {
			return saved, readErr
		}
		if n.Depth+1 > min(n.Policy.MaxDepth, sessiontree.HardMaxDepth) {
			parent, p.ParentID = root, ""
		}
		for _, other := range existing {
			if p.MasterDirectionID != "" && other.MasterDirectionID == p.MasterDirectionID {
				p.MasterDirectionID = ""
				break
			}
		}
		p, err = insertProjectNodeTx(ctx, tx, parent, p)
	}
	if err != nil {
		return p, err
	}
	if p.ParentID == "" {
		p.PendingParentID = wanted
	}
	definition, err := json.Marshal(p.ProjectSpec)
	if err != nil {
		return p, err
	}
	_, err = tx.Exec(ctx, `UPDATE session_tree_projects SET definition=$2, pending_parent_id=$3 WHERE id=$1`,
		p.ID, definition, p.PendingParentID)
	return p, err
}

func legacyParentCycle(id assistantwire.ProjectID, parent assistantwire.ProjectRecord, existing map[assistantwire.ProjectID]assistantwire.ProjectRecord) bool {
	for parent.ID != "" {
		if parent.ID == id {
			return true
		}
		parent = existing[parent.ParentID]
	}
	return false
}

func importProjectFilingTx(ctx context.Context, tx pgx.Tx, subject ProjectSubject, a assistantwire.ProjectAssignment, actor string, reconcileLocks bool) error {
	subject, err := resolveProjectSubjectTx(ctx, tx, subject)
	if err != nil {
		return err
	}
	if err := lockProjectSubjects(ctx, tx, subject); err != nil {
		return err
	}
	current, err := reconcileProjectSubject(ctx, tx, subject)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	replace := err == nil
	if replace && (!reconcileLocks || !a.Locked || subject.compareAssignments(subject.Bind(a), current) <= 0) {
		return nil
	}
	if subject.kind == "session" && a.Source == "import" {
		var removal time.Time
		err := tx.QueryRow(ctx, `SELECT removed_at FROM project_import_removals
			WHERE session_key = ANY($1) ORDER BY removed_at DESC LIMIT 1`, subject.ids).Scan(&removal)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) || SuppressedImport(a, removal) {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
	}
	// Move the edge in a savepoint. If the move fails, the same decision
	// can be recorded against the current edge in the outer transaction.
	var key sessiontree.NodeKey
	err = pgx.BeginFunc(ctx, tx, func(work pgx.Tx) error {
		var moveErr error
		key, moveErr = projectFilingNodeTx(ctx, work, subject, a, current.ProjectID)
		return moveErr
	})
	if err != nil {
		if subject.kind != "session" || !errors.Is(err, sessiontree.ErrMaxDepthExceeded) && !errors.Is(err, ErrProjectSubject) {
			return err
		}
		key, err = pendingProjectFilingNode(ctx, tx, subject)
		if err != nil {
			return err
		}
		a.PendingMove = true
	}
	if replace {
		// The subject lock covers the canonical key. Remove the losing row
		// only after the winning edge or pending decision is ready to save.
		if _, err := tx.Exec(ctx, `DELETE FROM session_tree_attachments WHERE subject_kind=$1 AND subject_id=$2`,
			current.SubjectKind, current.SubjectID); err != nil {
			return err
		}
	}
	_, err = persistProjectAssignment(ctx, tx, subject, a, key, current.ProjectID, actor, true)
	return err
}

func pendingProjectFilingNode(ctx context.Context, tx pgx.Tx, subject ProjectSubject) (sessiontree.NodeKey, error) {
	var key sessiontree.NodeKey
	if ValidFilingNodeKey(subject.node) {
		node, err := sessionTreeNodeTx(ctx, tx, subject.node)
		if err != nil && !errors.Is(err, sessiontree.ErrNodeNotFound) {
			return key, err
		}
		if err == nil && node.Kind != proto.SessionTreeKindProject {
			root, err := projectParentTx(ctx, tx, "")
			if err != nil {
				return key, err
			}
			if subject.node != root {
				key = subject.node
			}
		}
	}
	return key, nil
}

func repairDuplicateFilingMoves(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT `+projectAssignmentColumns+` FROM session_tree_attachments
		WHERE subject_kind='session' AND pending_move AND node_machine IS NOT NULL ORDER BY subject_id`)
	if err != nil {
		return err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectAssignment, error) {
		return scanProjectAssignment(row)
	})
	if err != nil {
		return err
	}
	for _, a := range pending {
		subject, err := ResolveProjectSubject("session", string(a.SubjectID), nil)
		if err != nil {
			return err
		}
		subject, err = resolveProjectSubjectTx(ctx, tx, subject)
		if err != nil {
			return err
		}
		if err := lockProjectSubjects(ctx, tx, subject); err != nil {
			return err
		}
		// An unassigned winner can still need to undo the losing filing's move.
		if _, err := projectFilingNodeTx(ctx, tx, subject, a, "previous"); err != nil {
			if errors.Is(err, sessiontree.ErrMaxDepthExceeded) || errors.Is(err, ErrProjectSubject) {
				continue
			}
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE session_tree_attachments SET pending_move=false
			WHERE subject_kind='session' AND subject_id=$1`, a.SubjectID); err != nil {
			return err
		}
	}
	return nil
}

func (s ProjectStore) UnsortedProjectManager(ctx context.Context) (string, error) {
	var manager string
	err := s.pool.QueryRow(ctx, `SELECT unsorted_direction_id FROM session_tree_project_root WHERE singleton`).Scan(&manager)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return manager, err
}

// SaveProjectRouting commits the studio's definitions, rules and Unsorted
// manager alongside its remaining global preferences.
func (s ProjectStore) SaveProjectRouting(ctx context.Context, key, unsorted string, config any, onlyIfMissing, replaceRules bool,
	plan func([]assistantwire.ProjectRecord, assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error),
) error {
	raw, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := lockProjectRules(ctx, tx)
		if err != nil {
			return err
		}
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		if onlyIfMissing {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key=$1)`, key).Scan(&exists); err != nil || exists {
				return err
			}
		}
		current, err := listProjects(ctx, tx)
		if err != nil {
			return err
		}
		updates, rules, err := plan(current, old)
		if err != nil {
			return err
		}
		if err := lockProjectTreeRoots(ctx, tx); err != nil {
			return err
		}
		for _, p := range updates {
			if p.Revision == 0 {
				if len(current) >= assistantwire.ProjectLimit {
					return ErrProjectLimit
				}
				saved, err := insertProject(ctx, tx, p)
				if err != nil {
					return err
				}
				current = append(current, saved)
			} else if _, err := updateProjectTx(ctx, tx, p); err != nil {
				return err
			}
		}
		next, err := NextProjectRules(old, rules, current)
		if err != nil {
			return err
		}
		if replaceRules && next.Revision == old.Revision {
			next.Revision++
		}
		if next.Revision != old.Revision {
			if err := writeProjectRules(ctx, tx, next); err != nil {
				return err
			}
		}
		if unsorted != "" {
			var bound bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_projects WHERE manager_direction_id=$1)`, unsorted).Scan(&bound); err != nil {
				return err
			}
			if bound {
				return ErrProjectManagerBound
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE session_tree_project_root SET unsorted_direction_id=$1 WHERE singleton`, unsorted); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1,$2) ON CONFLICT (key)
			DO UPDATE SET value=CASE WHEN $3 THEN
    settings.value || (EXCLUDED.value - 'rules' - 'legacy_rule_order')
    ELSE EXCLUDED.value END, updated_at=now()`, key, raw, !replaceRules && !onlyIfMissing)
		return err
	})
}
