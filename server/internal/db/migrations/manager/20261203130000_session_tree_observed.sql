ALTER TABLE session_tree_nodes
    ADD COLUMN observed boolean NOT NULL DEFAULT false,
    ADD COLUMN observed_activity_at timestamptz;
