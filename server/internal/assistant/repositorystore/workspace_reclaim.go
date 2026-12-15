package repositorystore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// ReclaimCandidates includes old cross-machine operations. Aliases of the
// same physical receipt never authorize a second cleanup.
func (d *Store) ReclaimCandidates(ctx context.Context, manager string, window taskworkspace.ReclaimWindow) ([]taskworkspace.ReclaimCandidate, error) {
	var candidates []taskworkspace.ReclaimCandidate
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.revision, o.record, t.done_at, t.reopen_epoch
			FROM task_workspace_operations o JOIN todos t ON t.id=o.todo_id
			LEFT JOIN task_workspace_heads h ON h.todo_id=o.todo_id AND h.operation_id=o.operation_id
			WHERE o.record->'plan'->'source'->>'manager'=$1 AND t.done_at IS NOT NULL
			  AND (o.record ? 'reclaim_claim' OR (t.done_at BETWEEN $2 AND $3
			    AND (NULLIF(o.record->>'node_operation_id','') IS NULL OR o.record->>'node_operation_id'=o.operation_id)
			    AND NOT EXISTS (SELECT 1 FROM task_workspace_operations successor
			      WHERE successor.todo_id=o.todo_id AND successor.workspace_id=o.workspace_id
			        AND successor.record #>> '{plan,source,machine_id}'=o.record #>> '{plan,source,machine_id}'
			        AND successor.record->>'previous_operation_id'=o.operation_id
			        AND successor.record->>'node_operation_id'=successor.operation_id)
			    AND o.record->>'state' IN ('ready','cancelled','failed','cleaning')))
			ORDER BY t.done_at, h.operation_id IS NULL, o.operation_id`, manager, window.Setting.Since, window.Cutoff)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r taskworkspace.Record
			var raw []byte
			var revision, reopenEpoch int64
			var closed time.Time
			if err := rows.Scan(&revision, &raw, &closed, &reopenEpoch); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &r); err != nil {
				return err
			}
			r.InferLegacyOrigins()
			r.Revision = revision
			candidates = append(candidates, taskworkspace.NewReclaimCandidate(r, closed, reopenEpoch))
		}
		return rows.Err()
	})
	return candidates, err
}

func lockReclaimCandidate(ctx context.Context, tx pgx.Tx, candidate taskworkspace.ReclaimCandidate) (*taskworkspace.Record, error) {
	old, _ := candidate.Snapshot()
	todo, op := old.Plan.Source.TodoID, old.OperationID
	var closed *time.Time
	var reopenEpoch int64
	err := tx.QueryRow(ctx, `SELECT done_at, reopen_epoch FROM todos WHERE id=$1 FOR UPDATE`, todo).Scan(&closed, &reopenEpoch)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (closed == nil || !candidate.MatchesClosure(*closed, reopenEpoch)) {
		return nil, workspaceProblem("not_ready", op)
	}
	if err != nil {
		return nil, err
	}
	r, err := readTaskWorkspace(ctx, tx, todo, op)
	if err == nil && (r == nil || r.Revision != old.Revision || r.Plan.Source.Manager != old.Plan.Source.Manager ||
		r.Plan.Source.TodoID != todo || r.OperationID != op || r.WorkspaceID != old.WorkspaceID ||
		r.Plan.Source.MachineID != old.Plan.Source.MachineID || r.InputDigest != old.InputDigest || r.Plan.Digest != old.Plan.Digest) {
		return nil, workspaceProblem("revision_conflict", op)
	}
	return r, err
}

func checkWorkspaceReferences(ctx context.Context, tx pgx.Tx, record *taskworkspace.Record, machines []string) error {
	var busy bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM task_workspace_operations op
		WHERE op.todo_id=$1 AND op.operation_id<>$2 AND op.workspace_id=$3
		AND (NULLIF(op.record #>> '{plan,source,machine_id}','') IS NULL OR op.record #>> '{plan,source,machine_id}'=ANY($4::text[]))
		AND (op.record ? 'reclaim_claim' OR jsonb_array_length(NULLIF(op.record->'uses','null'))>0
			OR (op.record->>'previous_operation_id'=$2 AND op.record->>'node_operation_id'=op.operation_id))
	)`, record.Plan.Source.TodoID, record.OperationID, record.WorkspaceID, machines).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return workspaceProblem("worktree_in_use", record.OperationID)
	}
	rows, err := tx.Query(ctx, `WITH bound AS (
		SELECT external_ref FROM task_links WHERE task_id=$1 AND kind='session_tree_node'
		AND state='confirmed' AND role='delivery' AND NULLIF(meta_json->>'released_at','') IS NULL
	) SELECT n.workspace_path, n.workspace_base_cwd, b.external_ref IS NOT NULL
		FROM session_tree_nodes n FULL JOIN bound b ON b.external_ref=n.machine_id || '/' || n.session_id
		WHERE (b.external_ref IS NOT NULL OR n.machine_id=ANY($2::text[]) OR n.runtime_machine=ANY($2::text[]))
		AND (n.state IS NULL OR n.state NOT IN ('completed','failed','canceled') OR n.hibernating
			OR n.handover_pending OR n.resident OR n.retry_after IS NOT NULL OR n.workspace_dirty)`,
		record.Plan.Source.TodoID, machines)
	if err != nil {
		return err
	}
	defer rows.Close()
	root := strings.TrimRight(strings.ReplaceAll(proto.NodeKey(record.Plan.RootPath), `\`, "/"), "/")
	for rows.Next() {
		var path, base *string
		var bound bool
		if err := rows.Scan(&path, &base, &bound); err != nil {
			return err
		}
		if bound {
			return workspaceProblem("worktree_in_use", record.OperationID)
		}
		for _, dir := range []*string{path, base} {
			if dir != nil && *dir != "" && root != "" {
				key := strings.ReplaceAll(proto.NodeKey(*dir), `\`, "/")
				if key == root || strings.HasPrefix(key, root+"/") {
					return workspaceProblem("worktree_in_use", record.OperationID)
				}
			}
		}
	}
	return rows.Err()
}

func checkRetentionWindow(ctx context.Context, tx pgx.Tx, op string, closedAt time.Time, window taskworkspace.ReclaimWindow) error {
	var setting taskworkspace.RetentionSetting
	if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1 FOR SHARE`, taskworkspace.RetentionSettingKey).Scan(&setting); err != nil {
		return err
	}
	if !window.Includes(closedAt) || setting.Override != window.Setting.Override || !setting.Since.Equal(window.Setting.Since) {
		return workspaceProblem("retention_changed", op)
	}
	return nil
}

func (d *Store) CheckWorkspaceClaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, proofs []taskworkspace.MergeProof, window taskworkspace.ReclaimWindow) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		record, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		prior, closedAt := candidate.Snapshot()
		if record.ReclaimClaim == nil || prior.ReclaimClaim == nil || record.ReclaimClaim.Attempt != prior.ReclaimClaim.Attempt ||
			!record.ReclaimClaim.ExpiresAt.Equal(prior.ReclaimClaim.ExpiresAt) || time.Until(record.ReclaimClaim.ExpiresAt) <= taskworkspace.RPCTimeout ||
			!slices.Equal(record.ReclaimClaim.Selected, prior.ReclaimClaim.Selected) || !record.ReclaimClaim.PriorState.Valid() || len(record.Uses) != 0 {
			return workspaceProblem("not_ready", record.OperationID)
		}
		if err := checkRetentionWindow(ctx, tx, record.OperationID, closedAt, window); err != nil {
			return err
		}
		if err := checkWorkspaceReferences(ctx, tx, record, candidate.OccupancyMachines()); err != nil {
			return err
		}
		current, err := workspaceDeliveryProofs(ctx, tx, record)
		if err != nil {
			return err
		}
		if !slices.Equal(current, proofs) || record.ConflictingDeliveryMerges() {
			return workspaceProblem("identity_mismatch", record.OperationID)
		}
		return nil
	})
}

func (d *Store) ReconcileWorkspaceLease(ctx context.Context, candidate taskworkspace.ReclaimCandidate, now time.Time) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		record, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		if record.ReclaimClaim == nil {
			return workspaceProblem("not_ready", record.OperationID)
		}
		if record.ReclaimClaim.ExpiresAt.IsZero() {
			record.ReclaimClaim.StartLease(now)
			record.Revision++
			if err := writeTaskWorkspace(ctx, tx, record); err != nil {
				return err
			}
		}
		return db.ExpireWorkspaceClaimsTx(ctx, tx, record.Plan.Source.TodoID, now)
	})
}

// ClaimWorkspaceReclaim serializes with reopening and use admission on the
// todo row. The transaction ends before the Manager calls the Node.
func (d *Store) ClaimWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow) (*taskworkspace.Record, []taskworkspace.MergeProof, error) {
	return d.claimWorkspaceReclaim(ctx, candidate, window, nil, time.Now())
}

func (d *Store) ClaimSelectedWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, selected []repositorywire.StorageTarget, now time.Time) (*taskworkspace.Record, []taskworkspace.MergeProof, error) {
	if len(selected) == 0 || len(selected) > proto.StorageSelectionLimit {
		return nil, nil, workspaceProblem("invalid_input", "")
	}
	return d.claimWorkspaceReclaim(ctx, candidate, window, selected, now)
}

func (d *Store) claimWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, selected []repositorywire.StorageTarget, now time.Time) (*taskworkspace.Record, []taskworkspace.MergeProof, error) {
	var claimed *taskworkspace.Record
	var merges []taskworkspace.MergeProof
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		_, closedAt := candidate.Snapshot()
		if !window.Includes(closedAt) || selected != nil && r.ReclaimClaim != nil || len(r.Uses) != 0 ||
			r.Plan.Source.MachineID == "" || r.WorkspaceID == "" || r.NodeOperationID == "" ||
			r.NodeOperationID != r.OperationID || r.InputDigest != taskworkspace.InputKey(r.Plan) {
			return workspaceProblem("not_ready", r.OperationID)
		}
		if r.ReclaimClaim != nil && r.ReclaimClaim.Attempt < 0 {
			return workspaceProblem("operation_busy", r.OperationID)
		}
		if err := checkWorkspaceReferences(ctx, tx, r, candidate.OccupancyMachines()); err != nil {
			return err
		}
		if err := checkRetentionWindow(ctx, tx, r.OperationID, closedAt, window); err != nil {
			return err
		}
		switch r.State {
		case "ready", "cancelled", "failed", "cleaning":
		case "removed":
			if selected == nil {
				return workspaceProblem("not_ready", r.OperationID)
			}
		default:
			return workspaceProblem("not_ready", r.OperationID)
		}
		if r.ReclaimClaim == nil {
			r.Revision++
			r.ReclaimClaim = &taskworkspace.ReclaimClaim{Attempt: r.Revision, PriorState: repositorywire.WorkspaceReclaimPriorState(r.State)}
			r.ReclaimClaim.StartLease(now)
			if selected != nil {
				r.ReclaimClaim.Attempt = -r.Revision
				r.ReclaimClaim.Selected = selected
			}
			r.State = "cleaning"
			if err := writeTaskWorkspace(ctx, tx, r); err != nil {
				return err
			}
		}
		merges, err = workspaceDeliveryProofs(ctx, tx, r)
		claimed = r
		return err
	})
	return claimed, merges, err
}

// SaveWorkspaceReclaim records the Node's refusal or progress without making
// the worktree unlaunchable after a skip. An uncertain reply keeps the fence.
func (d *Store) SaveWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, reply taskworkspace.Record) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		r.ReclaimError = reply.Error
		if r.ReclaimClaim != nil && r.ReclaimClaim.PriorState.Valid() && reply.ReclaimAttempt == taskworkspace.ClaimAttempt(*r) &&
			r.MatchesReclaimReceipt(reply) {
			r.State = string(r.ReclaimClaim.PriorState)
			if reply.Cleanup != nil {
				if err := taskworkspace.ValidateCleanup(reply); err != nil {
					r.ReclaimError = taskworkspace.Failure("result_mismatch", "reclaim", r.OperationID, "", r.Plan.RootPath)
				} else {
					r.Repositories, r.Cleanup = reply.Repositories, reply.Cleanup
					r.State = "cancelled"
					if reply.State == "removed" && reply.Cleanup.Removed {
						r.State = "removed"
					}
				}
			}
			r.NodeOperationID, r.ReclaimClaim = reply.NodeOperationID, nil
			r.Revision++
		}
		return writeTaskWorkspace(ctx, tx, r)
	})
}
