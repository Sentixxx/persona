package db

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ProjectCatalogRevision describes the full Project catalog, including inactive rule targets.
func ProjectCatalogRevision(projects map[assistantwire.ProjectID]int64) string {
	var b strings.Builder
	for _, id := range slices.Sorted(maps.Keys(projects)) {
		if b.Len() != 0 {
			b.WriteByte(',')
		}
		b.WriteString(string(id))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(projects[id], 10))
	}
	return b.String()
}

// ProjectModelInput identifies a subject and the hash of the evidence shown to the sorter.
type ProjectModelInput struct {
	Subject ProjectSubject
	Version string
}

// ReserveProjectModelCall claims eligible inputs and one rolling-hour budget slot atomically.
// The model call happens after this transaction commits.
func (s ProjectStore) ReserveProjectModelCall(ctx context.Context, revision string, inputs []ProjectModelInput, budget int, now time.Time) (claimed []int, err error) {
	if budget <= 0 || len(inputs) == 0 {
		return nil, nil
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE project_model_calls IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM project_model_calls WHERE called_at <= $1`, now.Add(-time.Hour)); err != nil {
			return err
		}
		var used int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM project_model_calls`).Scan(&used); err != nil || used >= budget {
			return err
		}
		for i, in := range inputs {
			subject, err := resolveProjectSubjectTx(ctx, tx, in.Subject)
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `INSERT INTO project_model_attempts (subject_kind, subject_id, revision, versions)
				VALUES ($1, $2, $3, ARRAY[$4]::text[])
				ON CONFLICT (subject_kind, subject_id) DO UPDATE SET revision = EXCLUDED.revision,
					versions = CASE WHEN project_model_attempts.revision = EXCLUDED.revision
						THEN array_append(project_model_attempts.versions, $4) ELSE EXCLUDED.versions END
				WHERE project_model_attempts.revision <> EXCLUDED.revision OR
					(cardinality(project_model_attempts.versions) < 2 AND NOT $4 = ANY(project_model_attempts.versions))`,
				subject.kind, subject.id, revision, in.Version)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 0 {
				claimed = append(claimed, i)
			}
		}
		if len(claimed) == 0 {
			return nil
		}
		_, err := tx.Exec(ctx, `INSERT INTO project_model_calls (called_at) VALUES ($1)`, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// ProjectOwnerCorrections returns recent owner filings from the assignment event log.
func (s ProjectStore) ProjectOwnerCorrections(ctx context.Context) ([]assistantwire.ProjectAssignment, error) {
	rows, err := s.pool.Query(ctx, `SELECT subject_kind, subject_id, to_project, state
		FROM project_assignment_events WHERE source = 'user' ORDER BY id DESC LIMIT 8`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (a assistantwire.ProjectAssignment, err error) {
		err = row.Scan(&a.SubjectKind, &a.SubjectID, &a.ProjectID, &a.State)
		return a, err
	})
}
