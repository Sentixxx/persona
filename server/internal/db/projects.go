package db

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	ErrProjectNotFound = errors.New("project not found")
	ErrProjectConflict = errors.New("project revision or ID conflict")
	ErrProjectLimit    = errors.New("project limit reached")
)

// ProjectStore persists a single manager's Projects and assignment history.
type ProjectStore struct{ pool *guardedPool }

// Projects uses the manager's existing pool.
func (d *DB) Projects() ProjectStore { return ProjectStore{pool: d.pool} }

const projectColumns = `id, definition, revision, created_at, updated_at`

func scanProject(row interface{ Scan(...any) error }) (assistantwire.ProjectRecord, error) {
	var p assistantwire.ProjectRecord
	var raw []byte
	var id assistantwire.ProjectID
	if err := row.Scan(&id, &raw, &p.Revision, &p.CreatedAt, &p.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrProjectNotFound
		}
		return p, err
	}
	if err := json.Unmarshal(raw, &p.ProjectSpec); err != nil {
		return p, err
	}
	p.ID = id
	return p, nil
}

// ListProjects returns every project in ID order, including archived projects.
func (s ProjectStore) ListProjects(ctx context.Context) ([]assistantwire.ProjectRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectColumns+` FROM projects ORDER BY id COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectRecord, error) { return scanProject(row) })
}

// GetProject retrieves a project by ID.
func (s ProjectStore) GetProject(ctx context.Context, id assistantwire.ProjectID) (assistantwire.ProjectRecord, error) {
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = $1`, id))
}

// CreateProject inserts a project at revision one, checking the capacity under a write lock.
func (s ProjectStore) CreateProject(ctx context.Context, p assistantwire.ProjectRecord) (saved assistantwire.ProjectRecord, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		count, err := projectCountForWrite(ctx, tx)
		if err != nil {
			return err
		}
		if count >= assistantwire.ProjectLimit {
			var exists bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, p.ID).Scan(&exists)
			if err != nil {
				return err
			}
			if exists {
				return ErrProjectConflict
			}
			return ErrProjectLimit
		}
		saved, err = insertProject(ctx, tx, p)
		return err
	})
	return saved, err
}

func projectCountForWrite(ctx context.Context, tx pgx.Tx) (int, error) {
	if _, err := tx.Exec(ctx, `LOCK TABLE projects IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return 0, err
	}
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM projects`).Scan(&count)
	return count, err
}

func insertProject(ctx context.Context, tx pgx.Tx, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	definition, err := json.Marshal(p.ProjectSpec)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	saved, err := scanProject(tx.QueryRow(ctx, `INSERT INTO projects (id, definition, revision, created_at, updated_at)
		VALUES ($1, $2, 1, $3, $3) ON CONFLICT (id) DO NOTHING RETURNING `+projectColumns, p.ID, definition, p.CreatedAt))
	if errors.Is(err, ErrProjectNotFound) {
		err = ErrProjectConflict
	}
	return saved, err
}

// UpdateProject replaces the definition only if its revision still matches the supplied revision.
func (s ProjectStore) UpdateProject(ctx context.Context, p assistantwire.ProjectRecord) (assistantwire.ProjectRecord, error) {
	definition, err := json.Marshal(p.ProjectSpec)
	if err != nil {
		return assistantwire.ProjectRecord{}, err
	}
	saved, err := scanProject(s.pool.QueryRow(ctx, `UPDATE projects SET definition = $2, revision = revision + 1,
		updated_at = GREATEST(updated_at, $3) WHERE id = $1 AND revision = $4 RETURNING `+projectColumns,
		p.ID, definition, p.UpdatedAt, p.Revision))
	if errors.Is(err, ErrProjectNotFound) {
		if _, readErr := s.GetProject(ctx, p.ID); readErr != nil {
			return saved, readErr
		}
		return saved, ErrProjectConflict
	}
	return saved, err
}

const projectAssignmentColumns = `subject_kind, subject_id, COALESCE(project_id, ''), state, source, locked, confidence, reason, updated_at`
const selectProjectAssignment = `SELECT ` + projectAssignmentColumns + ` FROM project_assignments WHERE subject_kind = $1 AND subject_id = $2`

func scanProjectAssignment(row interface{ Scan(...any) error }) (assistantwire.ProjectAssignment, error) {
	var a assistantwire.ProjectAssignment
	err := row.Scan(&a.SubjectKind, &a.SubjectID, &a.ProjectID, &a.State, &a.Source, &a.Locked, &a.Confidence, &a.Reason, &a.UpdatedAt)
	return a, err
}

// GetProjectAssignment retrieves the one recorded decision for a subject.
func (s ProjectStore) GetProjectAssignment(ctx context.Context, kind string, id assistantwire.ProjectSubjectID) (assistantwire.ProjectAssignment, error) {
	a, err := scanProjectAssignment(s.pool.QueryRow(ctx, selectProjectAssignment, kind, id))
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrProjectNotFound
	}
	return a, err
}

// ListProjectAssignments pages assigned members of a project, or suggested and unassigned records when projectID is empty.
func (s ProjectStore) ListProjectAssignments(ctx context.Context, projectID assistantwire.ProjectID, kind, afterKind string, afterID assistantwire.ProjectSubjectID, limit int) ([]assistantwire.ProjectAssignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectAssignmentColumns+` FROM project_assignments
		WHERE (($1 = '' AND state IN ('suggested', 'unassigned')) OR (project_id = $1 AND state = 'assigned'))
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
func (s ProjectStore) AssignProject(ctx context.Context, proposed assistantwire.ProjectAssignment, actor string,
	decide func(*assistantwire.ProjectAssignment, assistantwire.ProjectAssignment) (assistantwire.ProjectAssignmentChange, error),
) (saved assistantwire.ProjectAssignmentChange, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockProjectSubject(ctx, tx, proposed); err != nil {
			return err
		}
		current, err := scanProjectAssignment(tx.QueryRow(ctx, selectProjectAssignment, proposed.SubjectKind, proposed.SubjectID))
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
		saved, err = decide(old, proposed)
		if err != nil || !saved.Changed {
			return err
		}
		saved.Assignment, err = writeProjectAssignment(ctx, tx, saved.Assignment, current.ProjectID, actor, false)
		return err
	})
	return saved, err
}

func lockProjectSubject(ctx context.Context, tx pgx.Tx, a assistantwire.ProjectAssignment) error {
	// An advisory transaction lock also covers a subject whose row has not been inserted yet.
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "project-assignment:"+a.SubjectKind+":"+string(a.SubjectID))
	return err
}

func writeProjectAssignment(ctx context.Context, tx pgx.Tx, a assistantwire.ProjectAssignment, previous assistantwire.ProjectID, actor string, createOnly bool) (assistantwire.ProjectAssignment, error) {
	saved, err := scanProjectAssignment(tx.QueryRow(ctx, `INSERT INTO project_assignments
		(subject_kind, subject_id, project_id, state, source, locked, confidence, reason, updated_at)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $9)
		ON CONFLICT (subject_kind, subject_id) DO UPDATE SET
			project_id = EXCLUDED.project_id, state = EXCLUDED.state, source = EXCLUDED.source,
			locked = EXCLUDED.locked, confidence = EXCLUDED.confidence, reason = EXCLUDED.reason, updated_at = EXCLUDED.updated_at
		WHERE NOT $10 AND (NOT project_assignments.locked OR EXCLUDED.source = 'user')
		RETURNING `+projectAssignmentColumns,
		a.SubjectKind, a.SubjectID, a.ProjectID, a.State, a.Source, a.Locked, a.Confidence, a.Reason, a.UpdatedAt, createOnly))
	if createOnly && errors.Is(err, pgx.ErrNoRows) {
		return saved, nil
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "project_assignments_project_id_fkey" {
			return saved, ErrProjectNotFound
		}
		return saved, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO project_assignment_events
		(subject_kind, subject_id, from_project, to_project, state, source, actor, reason, at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		saved.SubjectKind, saved.SubjectID, previous, saved.ProjectID, saved.State, saved.Source, actor, saved.Reason, saved.UpdatedAt)
	return saved, err
}

// ImportProjects inserts new records and the version marker atomically. An existing ID or filing wins over import.
// filings computes the assignments from the inserted projects without performing I/O.
func (s ProjectStore) ImportProjects(ctx context.Context, marker string, projects []assistantwire.ProjectRecord, filings func([]assistantwire.ProjectRecord) []assistantwire.ProjectAssignment) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		count, err := projectCountForWrite(ctx, tx)
		if err != nil {
			return err
		}
		var done bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE key = $1 AND value = 'true'::jsonb)`, marker).Scan(&done); err != nil || done {
			return err
		}
		inserted := make([]assistantwire.ProjectRecord, 0, len(projects))
		for _, p := range projects {
			if count >= assistantwire.ProjectLimit {
				break
			}
			saved, err := insertProject(ctx, tx, p)
			if errors.Is(err, ErrProjectConflict) {
				continue
			} else if err != nil {
				return err
			}
			inserted = append(inserted, saved)
			count++
		}
		for _, a := range filings(inserted) {
			if err := lockProjectSubject(ctx, tx, a); err != nil {
				return err
			}
			if _, err := writeProjectAssignment(ctx, tx, a, "", "import", true); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, 'true'::jsonb, now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, marker)
		return err
	})
}
