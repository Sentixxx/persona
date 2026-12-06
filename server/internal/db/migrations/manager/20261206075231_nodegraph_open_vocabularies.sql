-- The graph's vocabularies are open (nodegraphwire.ValidName): a node kind or state, a connection kind or source, and
-- a signal kind is any well-formed name, not one from a list this build knows. A component adds a kind by naming it,
-- with no migration. Every value the earlier lists allowed is well formed, so no row changes.
ALTER TABLE nodes
    DROP CONSTRAINT nodes_kind_check,
    DROP CONSTRAINT nodes_state_check,
    ADD CONSTRAINT nodes_kind_check CHECK (kind ~ '^[a-z][a-z0-9_.-]{0,63}$'),
    ADD CONSTRAINT nodes_state_check CHECK (state ~ '^[a-z][a-z0-9_.-]{0,63}$');

ALTER TABLE connections
    DROP CONSTRAINT connections_kind_check,
    DROP CONSTRAINT connections_source_check,
    ADD CONSTRAINT connections_kind_check CHECK (kind ~ '^[a-z][a-z0-9_.-]{0,63}$'),
    ADD CONSTRAINT connections_source_check CHECK (source ~ '^[a-z][a-z0-9_.-]{0,63}$');

-- A signal's kind had no check at all. Its delivery state stays the closed list: that is the queue's own state machine.
ALTER TABLE nodegraph_signals
    ADD CONSTRAINT nodegraph_signals_kind_check CHECK (kind ~ '^[a-z][a-z0-9_.-]{0,63}$'),
    ADD CONSTRAINT nodegraph_signals_authority_check CHECK (jsonb_typeof(authority) = 'object');

COMMENT ON COLUMN nodes.meta IS 'opaque: the payload of the node''s owner; the graph stores it without reading it';
COMMENT ON COLUMN nodegraph_signals.payload IS 'opaque: the payload of the signal''s sender; the queue delivers it without reading it';
