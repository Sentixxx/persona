-- Project streams: second-level topic groups inside a Project ("Directions" in the apps), kept by the project's
-- manager. They are not leader conversations: todos.direction_id and a project's manager_direction_id keep naming
-- those. Purely additive; existing rows and readers are unchanged.
--
-- Rollback (manual, loses only stream data):
--   DROP TABLE IF EXISTS project_intake_wakes;
--   DROP INDEX IF EXISTS todos_project_stream;
--   ALTER TABLE todos DROP COLUMN IF EXISTS project_stream_id;
--   DROP TABLE IF EXISTS project_streams;
CREATE TABLE IF NOT EXISTS project_streams (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES session_tree_projects (id) ON UPDATE CASCADE ON DELETE CASCADE,
    name text NOT NULL CHECK (btrim(name) <> ''),
    description text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    sort_order integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS project_streams_project ON project_streams (project_id, sort_order, id);
-- One active stream per name in a project, so a manager filing twice does not make two.
CREATE UNIQUE INDEX IF NOT EXISTS project_streams_active_name
    ON project_streams (project_id, lower(btrim(name))) WHERE status = 'active';

-- The stream an Issue belongs to; NULL for none. Older managers never write it.
ALTER TABLE todos ADD COLUMN IF NOT EXISTS project_stream_id text
    REFERENCES project_streams (id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS todos_project_stream ON todos (project_stream_id) WHERE project_stream_id IS NOT NULL;

-- The intake patrol's ledger: when a project's manager was last told about an unclaimed Issue, and at which
-- revision of it, so the same Issue is not repeated inside the cooldown.
CREATE TABLE IF NOT EXISTS project_intake_wakes (
    project_id text NOT NULL,
    todo_id text NOT NULL REFERENCES todos (id) ON DELETE CASCADE,
    scope_revision text NOT NULL DEFAULT '',
    woken_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, todo_id)
);
