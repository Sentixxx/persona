COMMENT ON COLUMN todo_blockers.target_ref IS
    'Polymorphic prerequisite reference. A todo_done reference survives deletion of its target so the wait stays bound.';

-- Managers before this migration could keep a settlement after the prerequisite
-- disappeared, was cancelled or failed to launch. Retire its wake in the same write.
UPDATE todo_blockers AS b
SET state = 'active', edge_epoch = b.edge_epoch + 1, updated_at = now(),
    observed_at = NULL, resolved_at = NULL, wake_pending = false
FROM todos AS downstream
WHERE b.todo_id = downstream.id AND b.kind = 'todo_done' AND b.state = 'satisfied'
  AND (downstream.done_at IS NULL OR downstream.start_error <> '') AND downstream.done_by <> 'cancelled'
  AND COALESCE(downstream.execution_state, 'idle') IN ('idle', 'queued', 'start_failed')
  AND NOT EXISTS (SELECT 1 FROM todo_agents a WHERE a.todo_id = downstream.id AND a.start_error = '')
  AND NOT EXISTS (
      SELECT 1 FROM todos t WHERE t.id = b.target_ref
        AND t.start_error = '' AND t.execution_state IS DISTINCT FROM 'start_failed'
        AND t.done_by <> 'cancelled' AND t.lifecycle IS DISTINCT FROM 'cancelled' AND NOT (
            t.done_at IS NOT NULL AND t.done_by = 'review' AND EXISTS (
                SELECT 1 FROM todo_supervision s WHERE s.todo_id = t.id AND s.state = 'cancelled'
            )
        )
  );
