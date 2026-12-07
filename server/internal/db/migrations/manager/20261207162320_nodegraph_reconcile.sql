-- Core made the NodeGraph tables before upstream did (20261205232212_nodegraph_index.sql,
-- 20261206041919_nodegraph_signals.sql, 20261206075231_nodegraph_open_vocabularies.sql), with the same columns but
-- other index names, stricter checks and fewer defaults. Upstream's 20261206100000_nodegraph_l0.sql and
-- 20261207044519_nodegraph_json_checks.sql then find the tables in place (CREATE TABLE IF NOT EXISTS), add their own
-- indexes and the labels check, and change nothing else. This migration brings what is left to upstream's schema, so a
-- database that ran core's files (every core database, fresh or not: core's files sort first) ends up with the
-- tables upstream's files make. No row changes except signals without a destination, which upstream refuses.

-- nodes: upstream's indexes (idx_nodes_kind_scope, idx_nodes_labels_gin) and labels check (nodes_labels_shape) are
-- in place; core's copies go, as does the revision check upstream does not have.
DROP INDEX IF EXISTS nodes_kind_scope_idx;
DROP INDEX IF EXISTS nodes_labels_gin_idx;
ALTER TABLE nodes
    DROP CONSTRAINT IF EXISTS nodes_labels_check,
    DROP CONSTRAINT IF EXISTS nodes_revision_check;

-- connections: upstream's indexes (idx_connections_src_kind, idx_connections_dst_kind, idx_connections_expires_at) are
-- in place. connections.meta is opaque (its comment says so), so its shape check goes with the revision and epoch
-- checks; a connection's source defaults to runtime.
DROP INDEX IF EXISTS connections_src_kind_idx;
DROP INDEX IF EXISTS connections_dst_kind_idx;
ALTER TABLE connections
    DROP CONSTRAINT IF EXISTS connections_meta_check,
    DROP CONSTRAINT IF EXISTS connections_revision_check,
    DROP CONSTRAINT IF EXISTS connections_epoch_check,
    ALTER COLUMN source SET DEFAULT 'runtime';

-- nodegraph_signals: every signal has a destination (nodegraphwire.CheckSignal). One stored without takes its
-- sender as destination; one with neither has no node to be delivered to and goes.
UPDATE nodegraph_signals SET dst_node_id = src_node_id WHERE dst_node_id IS NULL AND src_node_id IS NOT NULL;
DELETE FROM nodegraph_signals WHERE dst_node_id IS NULL;
DROP INDEX IF EXISTS nodegraph_signals_state_deliver_at_idx;
ALTER TABLE nodegraph_signals
    DROP CONSTRAINT IF EXISTS nodegraph_signals_epoch_check,
    DROP CONSTRAINT IF EXISTS nodegraph_signals_attempts_check,
    DROP CONSTRAINT IF EXISTS nodegraph_signals_max_attempts_check,
    DROP CONSTRAINT IF EXISTS nodegraph_signals_generation_check,
    DROP CONSTRAINT IF EXISTS nodegraph_signals_check,
    DROP CONSTRAINT IF EXISTS nodegraph_signals_check1,
    ALTER COLUMN dst_node_id SET NOT NULL,
    ALTER COLUMN created_at SET DEFAULT now(),
    ALTER COLUMN updated_at SET DEFAULT now();
