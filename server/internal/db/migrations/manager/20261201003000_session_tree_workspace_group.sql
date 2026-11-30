-- Unify Core Projects into homogeneous Session Tree nodes:
-- A "Project" is simply a Session with an optional cross-machine directory group
-- (1 primary + 0..N secondary dirs per machine), default_pool, zone, repo, and instructions.
-- Logical belonging is represented directly by parent/child Session hierarchy (with reparenting),
-- while each Session's physical workspace remains completely orthogonal.
DROP INDEX IF EXISTS session_tree_nodes_project_idx;

ALTER TABLE session_tree_nodes
    DROP COLUMN IF EXISTS project_id,
    ADD COLUMN IF NOT EXISTS description  text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS repo         text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS directories  jsonb NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS default_pool text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS zone         text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS instructions text NOT NULL DEFAULT '';

DROP TABLE IF EXISTS core_projects;
