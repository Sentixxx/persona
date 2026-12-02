-- SessionTree nodes bind To-dos through task_links (kind 'session_tree_node', external_ref '<machine_id>/<session_id>',
-- role 'delivery') instead of session_tree_nodes.todo_id. Copy every existing binding whose To-do still exists, then
-- drop the column and its index: task_links is the one store of the binding.
INSERT INTO task_links (id, task_id, kind, external_ref, role, label, created_at, updated_at)
SELECT 'link_' || substr(md5(n.machine_id || '/' || n.session_id || '/' || n.todo_id), 1, 16),
       n.todo_id, 'session_tree_node', n.machine_id || '/' || n.session_id, 'delivery', n.title, n.created_at, n.updated_at
  FROM session_tree_nodes n
 WHERE n.todo_id <> ''
   AND EXISTS (SELECT 1 FROM todos t WHERE t.id = n.todo_id)
ON CONFLICT (task_id, kind, external_ref) DO NOTHING;

DROP INDEX IF EXISTS idx_session_tree_todo_id;

ALTER TABLE session_tree_nodes DROP COLUMN IF EXISTS todo_id;
