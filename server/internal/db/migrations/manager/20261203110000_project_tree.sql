-- The compatibility project ID points at one durable session-tree node.
CREATE TABLE session_tree_project_root (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    node_machine text NOT NULL,
    node_session text NOT NULL,
    FOREIGN KEY (node_machine, node_session) REFERENCES session_tree_nodes (machine_id, session_id)
);

CREATE TABLE session_tree_projects (
    id text NOT NULL UNIQUE,
    node_machine text NOT NULL,
    node_session text NOT NULL,
    definition jsonb NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (node_machine, node_session),
    FOREIGN KEY (node_machine, node_session) REFERENCES session_tree_nodes (machine_id, session_id)
);

-- For a session the attachment records its filing metadata. The session node
-- itself owns the parent edge. Other subjects hang directly off this node key.
CREATE TABLE session_tree_attachments (
    subject_kind text NOT NULL CHECK (subject_kind IN ('session', 'todo', 'inbox_item')),
    subject_id text NOT NULL CHECK (octet_length(subject_id) BETWEEN 1 AND 1024),
    node_machine text NOT NULL,
    node_session text NOT NULL,
    project_id text REFERENCES session_tree_projects (id),
    state text NOT NULL CHECK (state IN ('assigned', 'suggested', 'unassigned', 'held_out')),
    source text NOT NULL CHECK (source IN ('user', 'explicit_binding', 'rule', 'model', 'import')),
    locked boolean NOT NULL,
    confidence double precision NOT NULL CHECK (confidence BETWEEN 0 AND 1),
    reason text NOT NULL DEFAULT '',
    candidates text[] NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (subject_kind, subject_id),
    FOREIGN KEY (node_machine, node_session) REFERENCES session_tree_nodes (machine_id, session_id),
    CHECK ((project_id IS NOT NULL) = (state IN ('assigned', 'suggested'))),
    CHECK (state <> 'held_out' OR locked),
    CHECK ((NOT locked OR source IN ('user', 'import')) AND (source <> 'user' OR locked))
);

CREATE INDEX session_tree_attachments_members ON session_tree_attachments
    (project_id, state, subject_kind COLLATE "C", subject_id COLLATE "C");
CREATE INDEX session_tree_attachments_node ON session_tree_attachments (node_machine, node_session);
CREATE INDEX session_tree_attachments_unsorted ON session_tree_attachments
    (subject_kind COLLATE "C", subject_id COLLATE "C") WHERE state IN ('suggested', 'unassigned');

ALTER TABLE project_assignment_events ADD COLUMN node_key text NOT NULL DEFAULT '';
