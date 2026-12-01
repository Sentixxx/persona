-- Additive runtime lifecycle columns for session_tree_nodes:
-- hibernation & resume handles, bounded turn error retries with anchor deduplication,
-- and long-lived parent handover snapshots & continuation lineage.

ALTER TABLE session_tree_nodes
    DROP CONSTRAINT IF EXISTS session_tree_nodes_state_check;

ALTER TABLE session_tree_nodes
    ADD CONSTRAINT session_tree_nodes_state_check
    CHECK (state IN ('active', 'waiting', 'retrying', 'in_review', 'needs_you', 'completed', 'failed', 'error', 'canceled'));

ALTER TABLE session_tree_nodes
    ADD COLUMN IF NOT EXISTS hibernated boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS hibernating boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS hibernated_at timestamptz,
    ADD COLUMN IF NOT EXISTS resume_handle text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS retry_count integer NOT NULL DEFAULT 0 CHECK (retry_count >= 0),
    ADD COLUMN IF NOT EXISTS retry_after timestamptz,
    ADD COLUMN IF NOT EXISTS retry_anchor text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_error text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_error_kind text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS final_failure_notified boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS handover_artifact text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS handover_pending boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS handover_count integer NOT NULL DEFAULT 0 CHECK (handover_count >= 0),
    ADD COLUMN IF NOT EXISTS predecessor_ref text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS successor_ref text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS session_tree_nodes_hibernated_idx
    ON session_tree_nodes (machine_id, hibernated, hibernating)
    WHERE hibernated = true OR hibernating = true;

CREATE INDEX IF NOT EXISTS session_tree_nodes_retrying_idx
    ON session_tree_nodes (retry_after)
    WHERE state = 'retrying';
