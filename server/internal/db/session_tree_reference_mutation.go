package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// clearReparentedSessionReferences removes the old siblings' grants to a moved node
// in the transaction that changes its parent.
func clearReparentedSessionReferences(ctx context.Context, tx pgx.Tx, machine, session, parentMachine, parentSession string) error {
	if parentSession == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE session_tree_nodes AS node
		SET reference_allowlist=COALESCE((
			SELECT jsonb_agg(entry) FROM jsonb_array_elements(node.reference_allowlist) AS allowed(entry)
			WHERE entry <> jsonb_build_object('MachineID', $1::text, 'SessionID', $2::text)
		), '[]'::jsonb)
		WHERE parent_machine=$3 AND parent_session=$4
		  AND reference_allowlist @> jsonb_build_array(jsonb_build_object('MachineID', $1::text, 'SessionID', $2::text))`,
		machine, session, parentMachine, parentSession)
	return err
}
