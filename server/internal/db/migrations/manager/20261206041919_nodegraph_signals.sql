ALTER TABLE nodes
    ADD COLUMN revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    ADD COLUMN meta jsonb;

ALTER TABLE connections
    ADD COLUMN epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    ADD COLUMN expires_at timestamptz,
    DROP CONSTRAINT connections_kind_check,
    ADD CONSTRAINT connections_kind_check CHECK (kind IN (
        'parent', 'sibling_share', 'quote_grant', 'manages', 'belongs_to', 'workspace',
        'runs_on', 'continues', 'works_on', 'attached_to', 'lease'
    ));

-- Keep the delivery record when a graph edge is removed so workers can fence it.
CREATE TABLE nodegraph_signals (
    id text PRIMARY KEY,
    kind text NOT NULL,
    src_node_id text,
    dst_node_id text,
    deliver_at timestamptz NOT NULL,
    idempotency_key text NOT NULL UNIQUE,
    correlation_id text NOT NULL DEFAULT '',
    authority jsonb NOT NULL DEFAULT '{}',
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    lease_edge_id text,
    state text NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'leased', 'delivered', 'fenced', 'dead', 'cancelled')),
    payload jsonb,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 0 CHECK (max_attempts >= 0),
    generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
    lease_owner text NOT NULL DEFAULT '',
    lease_until timestamptz,
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    delivered_at timestamptz,
    CHECK ((state = 'leased') = (lease_until IS NOT NULL)),
    CHECK ((state = 'leased') = (lease_owner <> ''))
);
CREATE INDEX nodegraph_signals_state_deliver_at_idx ON nodegraph_signals (state, deliver_at);
