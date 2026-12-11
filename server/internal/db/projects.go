package db

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	ErrProjectManagerBound = errors.New("project manager is bound")
	ErrProjectNotFound     = errors.New("project not found")
	ErrProjectConflict     = errors.New("project revision or ID conflict")
	ErrProjectLimit        = errors.New("project limit reached")
	ErrProjectLinkTarget   = errors.New("project link target does not exist")
	ErrProjectLinkCycle    = errors.New("project links form a cycle")
)

// ProjectStore persists a single manager's Projects and assignment history.
type ProjectStore struct{ pool *guardedPool }

// Projects uses the manager's existing pool.
func (d *DB) Projects() ProjectStore { return ProjectStore{pool: d.pool} }

const projectColumns = `id, definition, revision, created_at, updated_at, node_machine, node_session, pending_parent_id, manager_direction_id`

func scanProject(row interface{ Scan(...any) error }) (assistantwire.ProjectRecord, error) {
	var p assistantwire.ProjectRecord
	var raw []byte
	var id assistantwire.ProjectID
	var machine, session string
	var manager wireids.ConversationID
	if err := row.Scan(&id, &raw, &p.Revision, &p.CreatedAt, &p.UpdatedAt, &machine, &session, &p.PendingParentID, &manager); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrProjectNotFound
		}
		return p, err
	}
	if err := json.Unmarshal(raw, &p.ProjectSpec); err != nil {
		return p, err
	}
	p.ID = id
	if manager != "" {
		p.MasterDirectionID = manager
	}
	p.NodeKey = string(proto.SessionEntityRef(machine, session))
	return p, nil
}

// ListProjects returns every project in ID order, including archived projects.
// DisplayVersion fingerprints the tables a session tree's project memberships read besides the graph listing:
// filings, import removals, To-do links and To-dos, and the tree rows. Any insert, update or delete changes a
// table's row count or the sum of its tuples' (ctid, xmin) hashes.
func (s ProjectStore) DisplayVersion(ctx context.Context) (string, error) {
	fingerprint := func(table string) string {
		return `(SELECT count(*)::text || '/' || coalesce(sum(hashtextextended(ctid::text || ':' || xmin::text, 0)), 0)::text FROM ` + table + `)`
	}
	var v string
	err := s.pool.QueryRow(ctx, `SELECT concat_ws(':', `+fingerprint("session_tree_attachments")+`, `+
		fingerprint("project_import_removals")+`, `+fingerprint("task_links")+`, `+fingerprint("todos")+`, `+
		fingerprint("session_tree_nodes")+`)`).Scan(&v)
	return v, err
}

func (s ProjectStore) ListProjects(ctx context.Context) ([]assistantwire.ProjectRecord, error) {
	return listProjects(ctx, s.pool)
}

func listProjects(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]assistantwire.ProjectRecord, error) {
	rows, err := q.Query(ctx, `SELECT `+projectColumns+` FROM session_tree_projects ORDER BY id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectRecord, error) { return scanProject(row) })
}

// GetProject retrieves a project by ID.
func (s ProjectStore) GetProject(ctx context.Context, id assistantwire.ProjectID) (assistantwire.ProjectRecord, error) {
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectColumns+` FROM session_tree_projects WHERE id = $1`, id))
}

// CreateProject inserts a project at revision one, checking the capacity under a write lock.
func (s ProjectStore) CreateProject(ctx context.Context, p assistantwire.ProjectRecord) (saved assistantwire.ProjectRecord, err error) {
	if err = s.InitializeProjectTree(ctx, "", ""); err != nil {
		return saved, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		saved, err = createProjectTx(ctx, tx, p)
		return err
	})
	return saved, err
}

func createProjectTx(ctx context.Context, tx pgx.Tx, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	count, err := projectCountForWrite(ctx, tx)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	if count >= assistantwire.ProjectLimit {
		var exists bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_projects WHERE id = $1)`, p.ID).Scan(&exists)
		if err != nil {
			return assistantwire.ProjectRecord{}, err
		}
		if exists {
			return assistantwire.ProjectRecord{}, ErrProjectConflict
		}
		return assistantwire.ProjectRecord{}, ErrProjectLimit
	}
	return insertProject(ctx, tx, p)
}

func projectCountForWrite(ctx context.Context, tx pgx.Tx) (int, error) {
	if err := lockProjectsForWrite(ctx, tx); err != nil {
		return 0, err
	}
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM session_tree_projects`).Scan(&count)
	return count, err
}

func lockProjectsForWrite(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `LOCK TABLE session_tree_projects IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

func insertProject(ctx context.Context, tx pgx.Tx, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session_tree_projects WHERE id=$1)`, p.ID).Scan(&exists); err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	if exists {
		return assistantwire.ProjectRecord{}, ErrProjectConflict
	}
	if err := checkProjectLinks(ctx, tx, p); err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	parent, err := projectParentTx(ctx, tx, p.ParentID)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	return insertProjectNodeTx(ctx, tx, parent, p)
}

// UpdateProject replaces the definition only if its revision still matches the supplied revision.
func (s ProjectStore) UpdateProject(ctx context.Context, p assistantwire.ProjectRecord) (saved assistantwire.ProjectRecord, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		saved, err = updateProjectTx(ctx, tx, p)
		return err
	})
	return saved, err
}

func updateProjectTx(ctx context.Context, tx pgx.Tx, p assistantwire.ProjectRecord) (saved assistantwire.ProjectRecord, err error) {
	definition, err := json.Marshal(p.ProjectSpec)
	if err != nil {
		return saved, err
	}
	var bound wireids.ConversationID
	if err := tx.QueryRow(ctx, `SELECT manager_direction_id FROM session_tree_projects WHERE id=$1`, p.ID).Scan(&bound); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return saved, ErrProjectNotFound
		}
		return saved, err
	}
	if p.MasterDirectionID != "" && p.MasterDirectionID != bound {
		return saved, ErrProjectManagerBound
	}
	saved, err = scanProject(tx.QueryRow(ctx, `UPDATE session_tree_projects SET definition =
		CASE WHEN NOT ($2::jsonb ? 'manager_settings') AND definition ? 'manager_settings'
		THEN $2::jsonb || jsonb_build_object('manager_settings', definition->'manager_settings') ELSE $2::jsonb END,
		revision = revision + 1,
 pending_parent_id = CASE WHEN COALESCE(definition->>'parent_id', '') = COALESCE($2::jsonb->>'parent_id', '') THEN pending_parent_id ELSE '' END,
			updated_at = GREATEST(updated_at, $3) WHERE id = $1 AND revision = $4 RETURNING `+projectColumns,
		p.ID, definition, p.UpdatedAt, p.Revision))
	if errors.Is(err, ErrProjectNotFound) {
		if _, readErr := scanProject(tx.QueryRow(ctx, `SELECT `+projectColumns+` FROM session_tree_projects WHERE id = $1`, p.ID)); readErr != nil {
			return saved, readErr
		}
		return saved, ErrProjectConflict
	}
	if err != nil {
		return saved, err
	}
	if err := checkProjectLinks(ctx, tx, saved); err != nil {
		return saved, err
	}
	parent, err := projectParentTx(ctx, tx, saved.ParentID)
	if err != nil {
		return saved, err
	}
	key := projectNodeKey(saved.NodeKey)
	if _, err := reparentSessionTreeTx(ctx, tx, key, parent); err != nil {
		return saved, err
	}
	_, err = tx.Exec(ctx, `UPDATE session_tree_nodes SET title=$3, description=$4, default_pool=$5, instructions=$6
			WHERE machine_id=$1 AND session_id=$2`, key.MachineID, key.SessionID, p.Name, p.Description, p.DefaultPool, p.Scope)
	if err != nil {
		return saved, err
	}
	if err := syncProjectGraphTx(ctx, tx, saved); err != nil {
		return saved, err
	}
	return saved, err
}

func checkProjectLinks(ctx context.Context, tx pgx.Tx, p assistantwire.ProjectRecord) error {
	if p.ParentID == "" && p.MergedInto == "" {
		return nil
	}
	rows, err := listProjects(ctx, tx)
	if err != nil {
		return err
	}
	projects := make(map[assistantwire.ProjectID]assistantwire.ProjectRecord, len(rows))
	for _, row := range rows {
		projects[row.ID] = row
	}
	return ValidateProjectLinks(p, projects)
}

// ValidateProjectLinks checks the graph reachable from a proposed definition.
// Callers must serialize writes to the project set while checking and saving the definition.
func ValidateProjectLinks(p assistantwire.ProjectRecord, projects map[assistantwire.ProjectID]assistantwire.ProjectRecord) error {
	if p.ParentID == "" && p.MergedInto == "" {
		return nil
	}
	visited := make(map[assistantwire.ProjectID]bool)
	var visit func(assistantwire.ProjectRecord) error
	visit = func(row assistantwire.ProjectRecord) error {
		visited[row.ID] = false
		for _, id := range [...]assistantwire.ProjectID{row.ParentID, row.MergedInto} {
			if id == "" {
				continue
			}
			if complete, seen := visited[id]; seen {
				if !complete {
					return ErrProjectLinkCycle
				}
				continue
			}
			target, ok := projects[id]
			if !ok {
				return ErrProjectLinkTarget
			}
			if err := visit(target); err != nil {
				return err
			}
		}
		visited[row.ID] = true
		return nil
	}
	return visit(p)
}

const projectAssignmentColumns = `subject_kind, subject_id, COALESCE(project_id, ''), state, source, locked, confidence, reason, updated_at, candidates, COALESCE(node_machine, ''), COALESCE(node_session, ''), pending_move`
const selectProjectAssignment = `SELECT ` + projectAssignmentColumns + ` FROM session_tree_attachments WHERE subject_kind = $1 AND subject_id = $2`

func scanProjectAssignment(row interface{ Scan(...any) error }) (assistantwire.ProjectAssignment, error) {
	var a assistantwire.ProjectAssignment
	var key sessiontree.NodeKey
	err := row.Scan(&a.SubjectKind, &a.SubjectID, &a.ProjectID, &a.State, &a.Source, &a.Locked, &a.Confidence, &a.Reason, &a.UpdatedAt, &a.Candidates, &key.MachineID, &key.SessionID, &a.PendingMove)
	if key.SessionID != "" {
		a.NodeKey = string(proto.SessionEntityRef(key.MachineID, key.SessionID))
	}
	return a, err
}

// GetProjectAssignment retrieves the one recorded decision for a subject.
func (s ProjectStore) GetProjectAssignment(ctx context.Context, subject ProjectSubject) (a assistantwire.ProjectAssignment, err error) {
	a, _, err = s.GetProjectAssignmentWithGraphChange(ctx, subject)
	return a, err
}

// GetProjectAssignmentWithGraphChange also reports whether committed alias repair could have changed the session tree.
func (s ProjectStore) GetProjectAssignmentWithGraphChange(ctx context.Context, subject ProjectSubject) (a assistantwire.ProjectAssignment, graphChanged bool, err error) {
	if subject.id == "" {
		return a, false, ErrProjectSubject
	}
	if subject.kind != "session" {
		a, err = scanProjectAssignment(s.pool.QueryRow(ctx, selectProjectAssignment, subject.kind, subject.id))
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrProjectNotFound
		}
		return a, false, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		subject, err = resolveProjectSubjectTx(ctx, tx, subject)
		if err != nil {
			return err
		}
		if err := lockProjectSubjects(ctx, tx, subject); err != nil {
			return err
		}
		a, graphChanged, err = reconcileProjectSubjectWithGraphChange(ctx, tx, subject)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	graphChanged = graphChanged && err == nil
	if errors.Is(err, pgx.ErrNoRows) || err == nil && a.SubjectID == "" {
		err = ErrProjectNotFound
	}
	return a, graphChanged, err
}

// ListProjectAssignments pages assigned members of a project, or suggested and unassigned records when projectID is empty.
func (s ProjectStore) ListProjectAssignments(ctx context.Context, projectID assistantwire.ProjectID, kind, afterKind string, afterID assistantwire.ProjectSubjectID, limit int) ([]assistantwire.ProjectAssignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectAssignmentColumns+` FROM session_tree_attachments
		WHERE (($1 = '' AND state IN ('suggested', 'unassigned')) OR (project_id = $1 AND state = 'assigned'))
          AND source NOT IN ('parent_inherit', 'todo_link')
		  AND ($2 = '' OR subject_kind = $2)
		  AND (subject_kind COLLATE "C", subject_id COLLATE "C") > ($3, $4)
		ORDER BY subject_kind COLLATE "C", subject_id COLLATE "C" LIMIT $5`, projectID, kind, afterKind, afterID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectAssignment, error) {
		return scanProjectAssignment(row)
	})
}

// AssignProject serializes decisions on one subject, keeping the assignment and its event in one transaction.
// decide is a pure policy called with the current row while the transaction holds the subject's lock.
func (s ProjectStore) AssignProject(ctx context.Context, filing ProjectFiling, actor string,
	decide func(*assistantwire.ProjectAssignment, assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error),
) (saved assistantwire.ProjectAssignmentChange, err error) {
	subject, proposed := filing.subject, filing.assignment
	if subject.id == "" {
		return saved, ErrProjectSubject
	}
	if IsDerivedProjectSource(proposed.Source) {
		return saved, ErrProjectSubject
	}
	if err = s.InitializeProjectTree(ctx, "", ""); err != nil {
		return saved, err
	}

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if filing.rulesetRevision != 0 {
			var revision int64
			err := tx.QueryRow(ctx, `SELECT revision FROM project_ruleset WHERE singleton FOR SHARE`).Scan(&revision)
			if errors.Is(err, pgx.ErrNoRows) {
				revision = 1
			} else if err != nil {
				return err
			}
			if err := filing.ValidateRulesetRevision(revision); err != nil {
				return err
			}
		}
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		if err := filing.ValidateProjectCatalogRevision(func() (string, error) {
			var revision string
			err := tx.QueryRow(ctx, `SELECT COALESCE(string_agg(id || ':' || revision::text, ',' ORDER BY id COLLATE "C"), '')
				FROM session_tree_projects`).Scan(&revision)
			return revision, err
		}); err != nil {
			return err
		}
		subject, err := resolveProjectSubjectTx(ctx, tx, subject)
		if err != nil {
			return err
		}
		proposed := subject.Bind(proposed)
		if err := lockProjectSubjects(ctx, tx, subject); err != nil {
			return err
		}
		current, err := reconcileProjectSubject(ctx, tx, subject)
		var old *assistantwire.ProjectAssignment
		switch {
		case err == nil:
			if current.Locked && proposed.Source != "user" {
				saved.Assignment = current
				return nil
			}
			old = &current
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if subject.kind == "session" {
			if err := filing.ValidateProjectHoldOut(func() (bool, error) {
				return projectSessionHeldOutTx(ctx, tx, subject.node)
			}); err != nil {
				return err
			}
		}
		saved, err = decide(old, proposed)
		if err != nil || !saved.Changed && !(current.PendingMove && proposed.Source == "user") {
			return err
		}
		if saved.Assignment.ProjectID != "" {
			var status string
			var revision int64
			// Keep the project definition stable through the membership and history writes.
			err := tx.QueryRow(ctx, `SELECT definition->>'status', revision FROM session_tree_projects WHERE id = $1 FOR SHARE`,
				saved.Assignment.ProjectID).Scan(&status, &revision)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrProjectNotFound
			}
			if err != nil {
				return err
			}
			if err := filing.ValidateTarget(status, revision); err != nil {
				return err
			}
		}
		saved.Changed = true
		saved.Assignment.PendingMove = false
		saved.Assignment, err = writeProjectAssignment(ctx, tx, subject, saved.Assignment, AssignedProjectID(current), actor, false)
		return err
	})
	if err != nil {
		saved = assistantwire.ProjectAssignmentChange{}
	}
	return saved, err
}

func (s ProjectSubject) lockKeys() []string {
	keys := make([]string, 0, len(s.ids))
	for _, id := range s.ids {
		keys = append(keys, "project-assignment:"+s.kind+":"+id)
	}
	return keys
}

// Locks cover absent keys as well as stored rows. Every caller takes them in key order.
func lockProjectSubjects(ctx context.Context, tx pgx.Tx, subject ProjectSubject) error {
	if subject.kind == "session" && !subject.resolved {
		return ErrProjectSubject
	}
	for _, key := range subject.lockKeys() {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
			return err
		}
	}
	return nil
}

func reconcileProjectSubject(ctx context.Context, tx pgx.Tx, subject ProjectSubject) (assistantwire.ProjectAssignment, error) {
	a, _, err := reconcileProjectSubjectWithGraphChange(ctx, tx, subject)
	return a, err
}

func reconcileProjectSubjectWithGraphChange(ctx context.Context, tx pgx.Tx, subject ProjectSubject) (assistantwire.ProjectAssignment, bool, error) {
	if subject.kind != "session" {
		a, err := scanProjectAssignment(tx.QueryRow(ctx, selectProjectAssignment, subject.kind, subject.id))
		return a, false, err
	}
	if !subject.resolved {
		return assistantwire.ProjectAssignment{}, false, ErrProjectSubject
	}
	rows, err := tx.Query(ctx, `SELECT `+projectAssignmentColumns+` FROM session_tree_attachments
		WHERE subject_kind = $1 AND (subject_id = ANY($2) OR (node_machine, node_session) = ($3, $4))
		ORDER BY subject_id COLLATE "C"`, subject.kind, subject.ids, subject.node.MachineID, subject.node.SessionID)
	if err != nil {
		return assistantwire.ProjectAssignment{}, false, err
	}
	assignments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectAssignment, error) {
		return scanProjectAssignment(row)
	})
	if err != nil {
		return assistantwire.ProjectAssignment{}, false, err
	}
	graphChanged := false
	if slices.ContainsFunc(assignments, func(a assistantwire.ProjectAssignment) bool { return a.Source == "import" }) {
		var removal time.Time
		err := tx.QueryRow(ctx, `SELECT removed_at FROM project_import_removals
			WHERE session_key = ANY($1) ORDER BY removed_at DESC LIMIT 1`, subject.ids).Scan(&removal)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return assistantwire.ProjectAssignment{}, false, err
		}
		kept := assignments[:0]
		for _, a := range assignments {
			if !SuppressedImport(a, removal) {
				kept = append(kept, a)
				continue
			}
			if _, err := tx.Exec(ctx, `DELETE FROM session_tree_attachments WHERE subject_kind = $1 AND subject_id = $2`, a.SubjectKind, a.SubjectID); err != nil {
				return assistantwire.ProjectAssignment{}, false, err
			}
			removed := subject.Bind(assistantwire.ProjectAssignment{State: "unassigned", Source: "import", Reason: "newer legacy removal", UpdatedAt: removal})
			if err := syncProjectAttachmentGraphTx(ctx, tx, removed, subject.node); err != nil {
				return assistantwire.ProjectAssignment{}, false, err
			}
			unfiled, err := unfileProjectAliasTx(ctx, tx, a, "")
			if err != nil {
				return assistantwire.ProjectAssignment{}, false, err
			}
			graphChanged = graphChanged || unfiled
			if err := recordProjectAssignmentEvent(ctx, tx, removed, a.ProjectID, ProjectAliasReconciliationActor, &a); err != nil {
				return assistantwire.ProjectAssignment{}, false, err
			}
		}
		assignments = kept
	}
	if len(assignments) == 0 {
		return assistantwire.ProjectAssignment{}, graphChanged, pgx.ErrNoRows
	}
	winner, losers := subject.Reconcile(assignments)
	canonical := subject.Bind(winner)
	for _, loser := range losers {
		if _, err := tx.Exec(ctx, `DELETE FROM session_tree_attachments WHERE subject_kind = $1 AND subject_id = $2`,
			loser.SubjectKind, loser.SubjectID); err != nil {
			return assistantwire.ProjectAssignment{}, false, err
		}
		unfiled, err := unfileProjectAliasTx(ctx, tx, loser, winner.NodeKey)
		if err != nil {
			return assistantwire.ProjectAssignment{}, false, err
		}
		graphChanged = graphChanged || unfiled
		if err := recordProjectAssignmentEvent(ctx, tx, canonical, loser.ProjectID, ProjectAliasReconciliationActor, &loser); err != nil {
			return assistantwire.ProjectAssignment{}, false, err
		}
	}
	if winner.SubjectID != canonical.SubjectID {
		if _, err := tx.Exec(ctx, `UPDATE session_tree_attachments SET subject_id = $3 WHERE subject_kind = $1 AND subject_id = $2`,
			canonical.SubjectKind, winner.SubjectID, canonical.SubjectID); err != nil {
			return assistantwire.ProjectAssignment{}, false, err
		}
	}
	return canonical, graphChanged, nil
}

// AssignedProjectID returns the previous direct attachment, excluding a suggestion.
func AssignedProjectID(a assistantwire.ProjectAssignment) assistantwire.ProjectID {
	if a.State == "assigned" {
		return a.ProjectID
	}
	return ""
}

func writeProjectAssignment(ctx context.Context, tx pgx.Tx, subject ProjectSubject, a assistantwire.ProjectAssignment, previous assistantwire.ProjectID, actor string, createOnly bool) (assistantwire.ProjectAssignment, error) {
	key, err := projectFilingNodeTx(ctx, tx, subject, a, previous)
	if err != nil {
		return assistantwire.ProjectAssignment{}, err
	}
	return persistProjectAssignment(ctx, tx, subject, a, key, previous, actor, createOnly)
}

func persistProjectAssignment(ctx context.Context, tx pgx.Tx, subject ProjectSubject, a assistantwire.ProjectAssignment, key sessiontree.NodeKey, previous assistantwire.ProjectID, actor string, createOnly bool) (assistantwire.ProjectAssignment, error) {
	if subject.kind == "session" && !subject.resolved {
		return assistantwire.ProjectAssignment{}, ErrProjectSubject
	}
	a = subject.Bind(a)
	saved, err := scanProjectAssignment(tx.QueryRow(ctx, `INSERT INTO session_tree_attachments
		(subject_kind, subject_id, project_id, state, source, locked, confidence, reason, updated_at, candidates, node_machine, node_session, pending_move)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $9, COALESCE($11::text[], '{}'), NULLIF($12, ''), NULLIF($13, ''), $14)
		ON CONFLICT (subject_kind, subject_id) DO UPDATE SET
			project_id = EXCLUDED.project_id, state = EXCLUDED.state, source = EXCLUDED.source,
			locked = EXCLUDED.locked, confidence = EXCLUDED.confidence, reason = EXCLUDED.reason, updated_at = EXCLUDED.updated_at,
			candidates = EXCLUDED.candidates, node_machine = EXCLUDED.node_machine, node_session = EXCLUDED.node_session, pending_move = EXCLUDED.pending_move
		WHERE NOT $10 AND (NOT session_tree_attachments.locked OR EXCLUDED.source = 'user')
		RETURNING `+projectAssignmentColumns,
		a.SubjectKind, a.SubjectID, a.ProjectID, a.State, a.Source, a.Locked, a.Confidence, a.Reason, a.UpdatedAt, createOnly, a.Candidates, key.MachineID, key.SessionID, a.PendingMove))
	if createOnly && errors.Is(err, pgx.ErrNoRows) {
		return saved, nil
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "session_tree_attachments_project_id_fkey" {
			return saved, ErrProjectNotFound
		}
		return saved, err
	}
	if err := syncProjectAttachmentGraphTx(ctx, tx, saved, key); err != nil {
		return saved, err
	}
	return saved, recordProjectAssignmentEvent(ctx, tx, saved, previous, actor, nil)
}

func recordProjectAssignmentEvent(ctx context.Context, tx pgx.Tx, a assistantwire.ProjectAssignment, previous assistantwire.ProjectID, actor string, superseded *assistantwire.ProjectAssignment) error {
	_, err := tx.Exec(ctx, `INSERT INTO project_assignment_events
		(subject_kind, subject_id, from_project, to_project, state, source, actor, reason, at, superseded_assignment, candidates, node_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, COALESCE($11::text[], '{}'), $12)`,
		a.SubjectKind, a.SubjectID, previous, a.ProjectID, a.State, a.Source, actor, a.Reason, a.UpdatedAt, superseded, a.Candidates, a.NodeKey)
	return err
}

// ValidateProjectImportAssignment applies the assignment table's row constraints to a callback's filing.
// The target Project's existence is checked separately when a row is inserted.
func ValidateProjectImportAssignment(a assistantwire.ProjectAssignment) error {
	if !validProjectSubjectKind(a.SubjectKind) {
		return errors.New("invalid imported assignment subject kind")
	}
	if len(a.SubjectID) < 1 || len(a.SubjectID) > 1024 {
		return errors.New("invalid imported assignment subject ID")
	}
	for _, value := range [...]string{string(a.SubjectID), string(a.ProjectID), a.Reason} {
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return errors.New("invalid imported assignment text")
		}
	}
	switch a.Source {
	case "user", "explicit_binding", "rule", "model", "import":
	default:
		return errors.New("invalid imported assignment source")
	}
	if !(a.Confidence >= 0 && a.Confidence <= 1) {
		return errors.New("invalid imported assignment confidence")
	}
	if a.Locked && a.Source != "user" && a.Source != "import" || !a.Locked && a.Source == "user" {
		return errors.New("invalid imported assignment lock")
	}
	switch a.State {
	case "assigned", "suggested":
		if a.ProjectID != "" {
			return nil
		}
	case "held_out":
		if a.Locked && a.ProjectID == "" {
			return nil
		}
	case "unassigned":
		if a.ProjectID == "" {
			return nil
		}
	}
	return errors.New("invalid imported assignment state")
}

// ProjectImportPlan returns new projects and failure reasons by legacy ID, using the current project IDs.
type ProjectImportPlan func(existing []assistantwire.ProjectID) ([]assistantwire.ProjectRecord, map[string]string)

// ImportProjects commits the planned projects, new filings, failure reasons and version marker atomically.
// The callbacks are pure. Existing filings are preserved.
func (s ProjectStore) ImportProjects(ctx context.Context, marker string, plan ProjectImportPlan, filings func([]assistantwire.ProjectRecord) []ProjectFiling, removals ...[]ProjectRemoval) error {
	if err := s.InitializeProjectTree(ctx, "", ""); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rules, err := lockProjectRules(ctx, tx)
		if err != nil {
			return err
		}
		if err := lockProjectsForWrite(ctx, tx); err != nil {
			return err
		}
		var cutoff time.Time
		err = tx.QueryRow(ctx, `SELECT updated_at FROM settings WHERE key = $1 AND value = 'true'::jsonb`, marker).Scan(&cutoff)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if len(removals) > 0 {
			if err := saveProjectImportRemovals(ctx, tx, marker+".removals", cutoff, removals[0]); err != nil {
				return err
			}
		}
		if !cutoff.IsZero() {
			return nil
		}
		current, err := listProjects(ctx, tx)
		if err != nil {
			return err
		}
		existing := make([]assistantwire.ProjectID, 0, len(current))
		bound := make(map[wireids.ConversationID]bool, len(current))
		for _, p := range current {
			existing = append(existing, p.ID)
			bound[p.MasterDirectionID] = true
		}
		projects, failures := plan(existing)
		if len(existing)+len(projects) > assistantwire.ProjectLimit {
			return ErrProjectLimit
		}
		if err := lockProjectTreeRoots(ctx, tx); err != nil {
			return err
		}
		inserted := make([]assistantwire.ProjectRecord, 0, len(projects))
		for _, p := range projects {
			legacyMaster := p.MasterDirectionID
			if bound[legacyMaster] {
				p.MasterDirectionID = ""
			}
			saved, err := insertProject(ctx, tx, p)
			if err != nil {
				return err
			}
			bound[saved.MasterDirectionID] = true
			// Filing import must still see ambiguous legacy directions.
			saved.MasterDirectionID = legacyMaster
			inserted = append(inserted, saved)
		}
		for _, filing := range filings(inserted) {
			if err := ValidateProjectImportAssignment(filing.assignment); err != nil {
				return err
			}
			if err := importProjectFilingTx(ctx, tx, filing.subject, filing.assignment, "import", false); err != nil {
				return err
			}
		}
		if imported := AppendImportedProjectRules(rules, inserted); imported.Revision != rules.Revision {
			if err := writeProjectRules(ctx, tx, imported); err != nil {
				return err
			}
		}
		if len(failures) > 0 {
			raw, err := json.Marshal(failures)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, now())
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, marker+".failures", raw); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, 'true'::jsonb, now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, marker)
		return err
	})
}

// saveProjectImportRemovals keeps the migration snapshot for aliases learned later.
func saveProjectImportRemovals(ctx context.Context, tx pgx.Tx, marker string, cutoff time.Time, removals []ProjectRemoval) error {
	var done bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key = $1 AND value = 'true'::jsonb)`, marker).Scan(&done); err != nil || done {
		return err
	}
	keys := make([]string, 0, len(removals))
	times := make([]time.Time, 0, len(removals))
	for _, removal := range removals {
		if !cutoff.IsZero() && removal.At.After(cutoff) {
			continue
		}
		keys = append(keys, removal.SessionKey)
		times = append(times, removal.At)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO project_import_removals (session_key, removed_at)
		SELECT * FROM unnest($1::text[], $2::timestamptz[]) ON CONFLICT (session_key) DO NOTHING`, keys, times); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, 'true'::jsonb, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, marker)
	return err
}

// SessionProjectAssignments reads a bounded set of session and alias keys for projection.
func (s ProjectStore) SessionProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, map[string]time.Time, error) {
	var machines, sessions []string
	subjects := make(map[string]ProjectSubject)
	for _, id := range ids {
		subject, err := ResolveProjectSubject("session", id, nil)
		if err != nil {
			continue
		}
		var ref [2]string
		_ = json.Unmarshal([]byte(id), &ref)
		machines = append(machines, strings.TrimSpace(ref[0]))
		sessions = append(sessions, strings.TrimSpace(ref[1]))
		subjects[id] = subject
	}
	rows, err := s.pool.Query(ctx, `WITH keys(machine,session) AS (SELECT * FROM unnest($1::text[], $2::text[]))
		SELECT `+sessionTreeCols+` FROM session_tree_nodes
		WHERE (machine_id,session_id) IN (SELECT * FROM keys)
		   OR (machine_id,resume_handle) IN (SELECT * FROM keys)
		ORDER BY updated_at DESC, session_id`, machines, sessions)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (proto.SessionTreeNode, error) {
		node, _, err := scanSessionTreeNode(row)
		return node, err
	})
	if err != nil {
		return nil, nil, err
	}
	exact, handles := make(map[sessiontree.NodeKey]*proto.SessionTreeNode), make(map[sessiontree.NodeKey]*proto.SessionTreeNode)
	for i := range nodes {
		n := &nodes[i]
		exact[sessiontree.KeyOf(*n)] = n
		handle := sessiontree.NodeKey{MachineID: n.MachineID, SessionID: n.ResumeHandle}
		if n.ResumeHandle != "" && handles[handle] == nil {
			handles[handle] = n
		}
	}
	all := make(map[string]bool)
	for id, subject := range subjects {
		resolved, err := subject.ResolveSession(func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
			if byHandle {
				return handles[key], nil
			}
			return exact[key], nil
		})
		if err != nil {
			return nil, nil, err
		}
		subjects[id] = resolved
		for _, key := range resolved.ids {
			all[key] = true
		}
	}
	keys := slices.Collect(maps.Keys(all))
	records, err := s.projectAssignmentsByID(ctx, "session", keys)
	if err != nil {
		return nil, nil, err
	}
	byNode := make(map[string]assistantwire.ProjectAssignment, len(records))
	for _, a := range records {
		if a.NodeKey != "" {
			byNode[a.NodeKey] = a
		}
	}
	byID := make(map[string]assistantwire.ProjectAssignment)
	for id, subject := range subjects {
		if a, ok := records[id]; ok {
			byID[id] = a
		} else if key := subject.node; key.SessionID != "" {
			ref := string(proto.SessionEntityRef(key.MachineID, key.SessionID))
			if a, ok := byNode[ref]; ok {
				byID[id] = a
			}
		}
	}
	rows, err = s.pool.Query(ctx, `SELECT session_key, removed_at FROM project_import_removals WHERE session_key = ANY($1)`, keys)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	removals := make(map[string]time.Time)
	for rows.Next() {
		var key string
		var at time.Time
		if err := rows.Scan(&key, &at); err != nil {
			return nil, nil, err
		}
		removals[key] = at
	}
	for id, subject := range subjects {
		for _, alias := range subject.ids {
			if removals[alias].After(removals[id]) {
				removals[id] = removals[alias]
			}
		}
	}
	return byID, removals, rows.Err()
}

// TodoProjectAssignments reads the direct filings for a batch of linked to-dos.
func (s ProjectStore) TodoProjectAssignments(ctx context.Context, ids []string) (map[string]assistantwire.ProjectAssignment, error) {
	return s.projectAssignmentsByID(ctx, "todo", ids)
}

func (s ProjectStore) projectAssignmentsByID(ctx context.Context, kind string, ids []string) (map[string]assistantwire.ProjectAssignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectAssignmentColumns+` FROM session_tree_attachments
		WHERE subject_kind = $1 AND subject_id = ANY($2)`, kind, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]assistantwire.ProjectAssignment)
	for rows.Next() {
		a, err := scanProjectAssignment(rows)
		if err != nil {
			return nil, err
		}
		out[string(a.SubjectID)] = a
	}
	return out, rows.Err()
}
