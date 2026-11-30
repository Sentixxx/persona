-- Additive durable storage for arbitrary-depth hierarchical Sessions.
-- Every node is a homogeneous Session entity; parent/root links, workspace bindings,
-- and monotonically attenuated policy ceilings live on the node itself.
CREATE TABLE session_tree_nodes (
    machine_id          text NOT NULL CHECK (length(machine_id) BETWEEN 1 AND 128),
    session_id          text NOT NULL CHECK (length(session_id) BETWEEN 1 AND 256),
    parent_machine      text NOT NULL DEFAULT '',
    parent_session      text NOT NULL DEFAULT '',
    root_machine        text NOT NULL CHECK (length(root_machine) BETWEEN 1 AND 128),
    root_session        text NOT NULL CHECK (length(root_session) BETWEEN 1 AND 256),
    depth               integer NOT NULL CHECK (depth >= 0 AND depth <= 16),
    kind                text NOT NULL DEFAULT 'session' CHECK (kind IN ('session', 'issue', 'project')),
    title               text NOT NULL DEFAULT '',
    state               text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'waiting', 'in_review', 'needs_you', 'completed', 'failed', 'canceled')),
    profile_artifact    text NOT NULL DEFAULT '',
    workspace_mode      text NOT NULL DEFAULT 'shared_ro' CHECK (workspace_mode IN ('shared_ro', 'isolated_worktree')),
    workspace_path      text NOT NULL DEFAULT '',
    workspace_base_cwd  text NOT NULL DEFAULT '',
    workspace_branch    text NOT NULL DEFAULT '',
    workspace_engine    text NOT NULL DEFAULT '',
    workspace_dirty     boolean NOT NULL DEFAULT false,
    auto_commit         boolean NOT NULL DEFAULT false CHECK (auto_commit = false),
    max_depth           integer NOT NULL CHECK (max_depth >= 0 AND max_depth <= 16),
    max_active_children integer NOT NULL CHECK (max_active_children >= 0 AND max_active_children <= 32),
    max_tree_active     integer NOT NULL CHECK (max_tree_active >= 0 AND max_tree_active <= 128),
    allow_write         boolean NOT NULL DEFAULT false,
    allow_outbound      boolean NOT NULL DEFAULT false,
    policy_artifact     text NOT NULL DEFAULT '',
    artifact_summary    text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (machine_id, session_id),
    CHECK ((depth = 0 AND parent_machine = '' AND parent_session = '') OR (depth > 0 AND parent_machine <> '' AND parent_session <> ''))
);

CREATE INDEX session_tree_nodes_root_idx
    ON session_tree_nodes (root_machine, root_session, depth, created_at);

CREATE INDEX session_tree_nodes_parent_idx
    ON session_tree_nodes (parent_machine, parent_session)
    WHERE parent_session <> '';

CREATE INDEX session_tree_nodes_roots_recent_idx
    ON session_tree_nodes (updated_at DESC)
    WHERE depth = 0;
