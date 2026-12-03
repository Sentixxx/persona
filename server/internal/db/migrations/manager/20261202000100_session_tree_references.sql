ALTER TABLE session_tree_nodes
    ADD COLUMN reference_allowlist jsonb NOT NULL DEFAULT '[]'::jsonb;

CREATE INDEX session_tree_nodes_resume_handle_idx
    ON session_tree_nodes (machine_id, resume_handle)
    WHERE resume_handle <> '';

CREATE TABLE session_tree_user_references (
    granted_to_machine text NOT NULL,
    granted_to_session text NOT NULL,
    target_machine text NOT NULL,
    target_session text NOT NULL,
    message_id text NOT NULL,
    granted_by text NOT NULL DEFAULT 'user' CHECK (granted_by = 'user'),
    granted_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (granted_to_machine, granted_to_session, target_machine, target_session, message_id)
);
