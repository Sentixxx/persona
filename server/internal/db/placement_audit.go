package db

import (
	"context"
	"fmt"
	"time"
)

// PlacementAudit returns scheduler decisions newest first. The JSON action timestamp is the audit event time;
// started_at remains the original placement's start time when an existing placement is updated.
func (d *DB) PlacementAudit(ctx context.Context, since time.Time, limit int) ([]PlacementRow, error) {
	if limit <= 0 || limit > 1000 {
		return nil, fmt.Errorf("placement audit limit must be between 1 and 1000")
	}
	var sinceArg any
	if !since.IsZero() {
		sinceArg = since.UTC()
	}
	rows, err := d.pool.Query(ctx, `SELECT id,task_id,machine,session_id,started_at,decision
		FROM agent_placements
		WHERE COALESCE(decision->>'scheduler_action','') <> ''
		  AND ($1::timestamptz IS NULL OR (decision->>'scheduler_at')::timestamptz >= $1)
		ORDER BY (decision->>'scheduler_at')::timestamptz DESC,id DESC
		LIMIT $2`, sinceArg, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlacementRow
	for rows.Next() {
		var row PlacementRow
		if err := rows.Scan(&row.ID, &row.TaskID, &row.Machine, &row.SessionID, &row.At, &row.Decision); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
