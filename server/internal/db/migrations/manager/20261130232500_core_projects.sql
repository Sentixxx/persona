-- Core Projects: cross-machine directory groups (1 primary + 0..N secondary dirs per machine)
-- with optional default execution pool, topology zone, and project-level instructions.
-- Sessions link optionally via session_tree_nodes.project_id; a project-bound Session is free
-- to run in any directory (primary, secondary, isolated worktree, external path, or no directory).
CREATE TABLE core_projects (
    id              text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 64),
    name            text NOT NULL DEFAULT '',
    description     text NOT NULL DEFAULT '',
    repo            text NOT NULL DEFAULT '',
    directories     jsonb NOT NULL DEFAULT '[]'::jsonb,
    default_pool    text NOT NULL DEFAULT '',
    zone            text NOT NULL DEFAULT '',
    instructions    text NOT NULL DEFAULT '',
    revision        bigint NOT NULL DEFAULT 1,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX core_projects_updated_idx
    ON core_projects (updated_at DESC);

ALTER TABLE session_tree_nodes
    ADD COLUMN IF NOT EXISTS project_id text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS session_tree_nodes_project_idx
    ON session_tree_nodes (project_id, updated_at DESC)
    WHERE project_id <> '';
