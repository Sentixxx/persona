CREATE TABLE session_tree_launches (
    operation_id text PRIMARY KEY,
    machine_id text NOT NULL,
    session_id text NOT NULL,
    target_session text NOT NULL,
    phase text NOT NULL CHECK (phase IN ('reserved', 'dispatched', 'started', 'failed')),
    brief text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (machine_id, session_id) REFERENCES session_tree_nodes (machine_id, session_id) ON DELETE CASCADE
);

CREATE INDEX session_tree_pending_launches_idx ON session_tree_launches (created_at)
    WHERE phase IN ('reserved', 'dispatched');

CREATE TABLE session_tree_briefs (
    machine_id text NOT NULL,
    target_session text NOT NULL,
    node_session text NOT NULL,
    text text NOT NULL,
    PRIMARY KEY (machine_id, target_session)
);

CREATE TABLE session_tree_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    parent_ref text NOT NULL,
    node_ref text NOT NULL,
    event jsonb NOT NULL
);

CREATE INDEX session_tree_events_parent_idx ON session_tree_events (parent_ref, id);
CREATE INDEX session_tree_events_node_idx ON session_tree_events (node_ref, id);

CREATE INDEX session_tree_live_children_idx ON session_tree_nodes (machine_id)
    WHERE depth > 0 AND resume_handle <> '' AND (NOT hibernated OR hibernating);

CREATE INDEX session_tree_resume_handle_idx ON session_tree_nodes (machine_id, resume_handle)
    WHERE resume_handle <> '';
