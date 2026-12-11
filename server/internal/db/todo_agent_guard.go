package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// ErrTodoAgentIdentityQuarantined prevents automatic work from treating a task
// with an undecodable execution identity/lifecycle as an unowned session.
var ErrTodoAgentIdentityQuarantined = errors.New("task execution identity is unavailable")

// TodoAgentAutomaticGuard reads execution records only. Identity hints from the
// node and link snapshots can restrict a send. An explicit task guard checks
// every execution binding of that task.
func (s TaskLinkStore) TodoAgentAutomaticGuard(ctx context.Context, taskID, machine, session string, aliases ...string) error {
	read := func(tx pgx.Tx) error {
		ids := []string{taskID}
		if taskID == "" {
			names := append([]string{session}, aliases...)
			refs := make([]string, 0, len(names))
			for _, name := range names {
				key, err := findTodoNodeKeyTx(ctx, tx, sessiontree.NodeKey{MachineID: machine, SessionID: name})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				refs = append(refs, SessionTreeTodoLinkRef(key.MachineID, key.SessionID))
			}
			if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(DISTINCT task_id),'{}'::text[]) FROM (
    SELECT task_id FROM task_links WHERE kind='session_tree_node' AND
     (external_ref=ANY($1::text[]) OR (meta_json->>'agent_machine_id'=$2 AND meta_json->>'agent_session_id'=ANY($3::text[]))
      OR (meta_json#>>'{agent_snapshot,machine_id}'=$2 AND meta_json#>>'{agent_snapshot,session_id}'=ANY($3::text[]))
      OR EXISTS (SELECT 1 FROM unnest($3::text[]) AS names(session)
       WHERE meta_json->'agent_history' @> jsonb_build_array(jsonb_build_object('machine_id',$2::text,'session_id',names.session))))
   ) candidates`, refs, machine, names).Scan(&ids); err != nil {
				return err
			}
			// No task can be attributed safely to this session. An undecodable binding
			// must not silently turn a previously owned wake into unowned automation.
			// Other identifiable tasks still use only their own execution records.
			if len(ids) == 0 {
				ids = nil
			}
		}
		rows, err := tx.Query(ctx, `SELECT id,task_id,external_ref,created_at,updated_at,`+todoAgentExecutionJSON+` FROM task_links
   WHERE kind='session_tree_node' AND role='delivery' AND state='confirmed'
    AND ($1::text[] IS NULL OR task_id=ANY($1))`, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		writer := todoNodeBindingWriter.Load()
		if writer == nil {
			return ErrTodoAgentIdentityQuarantined
		}
		for rows.Next() {
			var l TaskLinkRow
			if err := rows.Scan(&l.ID, &l.TaskID, &l.ExternalRef, &l.CreatedAt, &l.UpdatedAt, &l.MetaJSON); err != nil {
				return err
			}
			l.Kind, l.Role, l.State = sessionTreeTodoLinkKind, TaskLinkDelivery(), "confirmed"
			if (*writer).DecodeTodoNodeExecution(l).Quarantined {
				return ErrTodoAgentIdentityQuarantined
			}
		}
		return rows.Err()
	}
	if s.pool != nil {
		return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, read)
	}
	if tx, ok := s.queries.(pgx.Tx); ok {
		return read(tx)
	}
	return errors.New("execution guard requires a transaction")
}
