package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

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
