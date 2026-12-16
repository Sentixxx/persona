-- The project managers' intake patrol ledger: when a project's manager was last told about an unclaimed Issue, and
-- at which revision of it, so the same Issue is not repeated inside the cooldown. Purely additive.
--
-- Rollback (manual, loses only the ledger): DROP TABLE IF EXISTS project_intake_wakes;
CREATE TABLE IF NOT EXISTS project_intake_wakes (
    project_id text NOT NULL,
    todo_id text NOT NULL REFERENCES todos (id) ON DELETE CASCADE,
    scope_revision text NOT NULL DEFAULT '',
    woken_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, todo_id)
);
