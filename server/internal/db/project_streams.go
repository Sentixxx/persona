package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	ErrProjectStreamNotFound = errors.New("project stream not found")
	ErrProjectStreamConflict = errors.New("an active project stream already has this name")
	ErrProjectStreamLimit    = errors.New("project stream limit reached")
	ErrProjectStreamArchived = errors.New("project stream is archived")
)

const projectStreamColumns = `id, project_id, name, description, status, sort_order, created_at, updated_at`

func scanProjectStream(row interface{ Scan(...any) error }) (assistantwire.ProjectStream, error) {
	var s assistantwire.ProjectStream
	err := row.Scan(&s.ID, &s.ProjectID, &s.Name, &s.Description, &s.Status, &s.SortOrder, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrProjectStreamNotFound
	}
	return s, err
}

func projectStreamWriteError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrProjectStreamConflict
	}
	return err
}

// ListProjectStreams returns a project's streams, archived ones included, in display order.
func (s ProjectStore) ListProjectStreams(ctx context.Context, project assistantwire.ProjectID) ([]assistantwire.ProjectStream, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectStreamColumns+` FROM project_streams WHERE project_id = $1
		ORDER BY sort_order, created_at, id`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (assistantwire.ProjectStream, error) { return scanProjectStream(row) })
}

// GetProjectStream reads one stream.
func (s ProjectStore) GetProjectStream(ctx context.Context, id assistantwire.ProjectStreamID) (assistantwire.ProjectStream, error) {
	return scanProjectStream(s.pool.QueryRow(ctx, `SELECT `+projectStreamColumns+` FROM project_streams WHERE id = $1`, id))
}

// CreateProjectStream inserts a stream into an existing project under the project's row lock, which bounds the
// project's streams. A zero sort order puts it after the others.
func (s ProjectStore) CreateProjectStream(ctx context.Context, in assistantwire.ProjectStream) (saved assistantwire.ProjectStream, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM session_tree_projects WHERE id = $1 FOR UPDATE`, in.ProjectID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProjectNotFound
		}
		if err != nil {
			return err
		}
		var count, last int
		if err := tx.QueryRow(ctx, `SELECT count(*), COALESCE(max(sort_order), 0) FROM project_streams WHERE project_id = $1`,
			in.ProjectID).Scan(&count, &last); err != nil {
			return err
		}
		if count >= assistantwire.ProjectStreamLimit {
			return ErrProjectStreamLimit
		}
		if in.SortOrder == 0 {
			in.SortOrder = last + 1
		}
		saved, err = scanProjectStream(tx.QueryRow(ctx, `INSERT INTO project_streams
			(id, project_id, name, description, status, sort_order, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7) RETURNING `+projectStreamColumns,
			in.ID, in.ProjectID, strings.TrimSpace(in.Name), in.Description, in.Status, in.SortOrder, in.CreatedAt))
		return projectStreamWriteError(err)
	})
	return saved, err
}

// UpdateProjectStream applies patch to the project's stream at the moment at.
func (s ProjectStore) UpdateProjectStream(ctx context.Context, project assistantwire.ProjectID, id assistantwire.ProjectStreamID,
	patch assistantwire.ProjectStreamPatch, at time.Time) (assistantwire.ProjectStream, error) {
	saved, err := scanProjectStream(s.pool.QueryRow(ctx, `UPDATE project_streams SET
		name = COALESCE($3, name), description = COALESCE($4, description), status = COALESCE($5, status),
		sort_order = COALESCE($6, sort_order), updated_at = $7
		WHERE id = $1 AND project_id = $2 RETURNING `+projectStreamColumns,
		id, project, trimmedPtr(patch.Name), patch.Description, patch.Status, patch.SortOrder, at))
	return saved, projectStreamWriteError(err)
}

func trimmedPtr(v *string) *string {
	if v == nil {
		return nil
	}
	t := strings.TrimSpace(*v)
	return &t
}

// SetTodoProjectStream files to-do id under stream ("" clears it). Only an active stream takes new Issues.
func (s ProjectStore) SetTodoProjectStream(ctx context.Context, id string, stream assistantwire.ProjectStreamID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var target *assistantwire.ProjectStreamID
		if stream != "" {
			var status assistantwire.ProjectStreamStatus
			err := tx.QueryRow(ctx, `SELECT status FROM project_streams WHERE id = $1 FOR SHARE`, stream).Scan(&status)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrProjectStreamNotFound
			}
			if err != nil {
				return err
			}
			if status != assistantwire.ProjectStreamActive {
				return ErrProjectStreamArchived
			}
			target = &stream
		}
		tag, err := tx.Exec(ctx, `UPDATE todos SET project_stream_id = $2 WHERE id = $1`, id, target)
		if err == nil && tag.RowsAffected() == 0 {
			err = ErrTodoNotFound
		}
		return err
	})
}

// TodoProjectStreams maps each to-do filed under a stream to that stream.
func (s ProjectStore) TodoProjectStreams(ctx context.Context) (map[string]assistantwire.ProjectStreamID, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, project_stream_id FROM todos WHERE project_stream_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]assistantwire.ProjectStreamID{}
	for rows.Next() {
		var id string
		var stream assistantwire.ProjectStreamID
		if err := rows.Scan(&id, &stream); err != nil {
			return nil, err
		}
		out[id] = stream
	}
	return out, rows.Err()
}

// ProjectIntakeWake is when a project's manager was last told about an unclaimed Issue, at which revision of it.
type ProjectIntakeWake struct {
	TodoID   string
	Revision string
	WokenAt  time.Time
}

// ProjectIntakeWakes returns the intake ledger of a project by to-do.
func (s ProjectStore) ProjectIntakeWakes(ctx context.Context, project assistantwire.ProjectID) (map[string]ProjectIntakeWake, error) {
	rows, err := s.pool.Query(ctx, `SELECT todo_id, scope_revision, woken_at FROM project_intake_wakes WHERE project_id = $1`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ProjectIntakeWake{}
	for rows.Next() {
		var w ProjectIntakeWake
		if err := rows.Scan(&w.TodoID, &w.Revision, &w.WokenAt); err != nil {
			return nil, err
		}
		out[w.TodoID] = w
	}
	return out, rows.Err()
}

// RecordProjectIntakeWakes records that the project's manager was told about wakes; a to-do gone since is skipped.
func (s ProjectStore) RecordProjectIntakeWakes(ctx context.Context, project assistantwire.ProjectID, wakes []ProjectIntakeWake) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, w := range wakes {
			if _, err := tx.Exec(ctx, `INSERT INTO project_intake_wakes (project_id, todo_id, scope_revision, woken_at)
				SELECT $1, id, $3, $4 FROM todos WHERE id = $2
				ON CONFLICT (project_id, todo_id) DO UPDATE SET scope_revision = EXCLUDED.scope_revision, woken_at = EXCLUDED.woken_at`,
				project, w.TodoID, w.Revision, w.WokenAt); err != nil {
				return err
			}
		}
		return nil
	})
}
