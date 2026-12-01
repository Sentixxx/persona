-- Bind homogeneous SessionTree nodes (e.g. kind='issue') to Assistant Todos for two-way governance/supervision sync.
ALTER TABLE session_tree_nodes
    ADD COLUMN IF NOT EXISTS todo_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_session_tree_todo_id
    ON session_tree_nodes (todo_id)
    WHERE todo_id <> '';
