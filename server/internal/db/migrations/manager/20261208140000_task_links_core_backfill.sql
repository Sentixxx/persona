-- Session-tree execution bindings are explicit links, including bindings made before governance.
UPDATE task_links SET source_kind = 'binding' WHERE kind = 'session_tree_node';

-- The historical graph backfill predates governance. On a database that gains the lifecycle migration first,
-- it can still copy tombstones before this migration runs; remove those derived connections, keeping the rows.
DELETE FROM connections
WHERE meta->>'link_id' IN (SELECT id FROM task_links WHERE state = 'rejected');
