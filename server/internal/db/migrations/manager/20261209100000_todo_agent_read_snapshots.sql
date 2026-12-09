-- Database-owned initialization state cannot collide with old JSON annotations.
-- New rows are owned by the new writer; only pre-upgrade rows start at zero.
ALTER TABLE task_links ADD COLUMN IF NOT EXISTS agent_projection_version smallint NOT NULL DEFAULT 0;

-- Preserve the compatibility display fields and retired runtime identities before
-- switching reads. Lifecycle remains in governed binding metadata, never here.
WITH resolved AS (
 SELECT a.*,COALESCE(n.machine_id,a.machine_id)||'/'||COALESCE(n.session_id,a.session_id) AS node_ref
 FROM todo_agents a LEFT JOIN LATERAL (
SELECT machine_id,session_id FROM (
 SELECT machine_id,session_id,0 AS priority,(machine_id=a.machine_id AND session_id=a.session_id) AS exact,
  (successor_ref='') AS current,updated_at,'' AS id FROM session_tree_nodes
 WHERE (machine_id=a.machine_id AND session_id=a.session_id) OR
  (resume_handle=a.session_id AND (machine_id=a.machine_id OR runtime_machine=a.machine_id))
 UNION ALL
 SELECT n.machine_id,n.session_id,1,false,(l.state='confirmed' AND NULLIF(l.meta_json->>'released_at','') IS NULL),l.updated_at,l.id
 FROM task_links l JOIN session_tree_nodes n ON n.machine_id=split_part(l.external_ref,'/',1) AND n.session_id=substr(l.external_ref,strpos(l.external_ref,'/')+1)
 WHERE l.kind='session_tree_node' AND l.meta_json->>'agent_machine_id'=a.machine_id AND l.meta_json->>'agent_session_id'=a.session_id
 ) candidates ORDER BY priority,exact DESC,current DESC,updated_at DESC,id LIMIT 1
 ) n ON true
), snapshots AS (
 SELECT l.id,
  (SELECT to_jsonb(a)-'node_ref' FROM resolved a WHERE a.todo_id=l.task_id AND a.node_ref=l.external_ref
   AND a.machine_id=COALESCE(NULLIF(l.meta_json->>'agent_machine_id',''),split_part(l.external_ref,'/',1))
   AND a.session_id=COALESCE(NULLIF(l.meta_json->>'agent_session_id',''),substr(l.external_ref,strpos(l.external_ref,'/')+1))) AS current_agent,
  COALESCE((SELECT jsonb_agg(to_jsonb(a)-'node_ref' ORDER BY a.machine_id,a.session_id) FROM resolved a
   WHERE a.todo_id=l.task_id AND a.node_ref=l.external_ref AND
    (a.machine_id,a.session_id)<>(COALESCE(NULLIF(l.meta_json->>'agent_machine_id',''),split_part(l.external_ref,'/',1)),
     COALESCE(NULLIF(l.meta_json->>'agent_session_id',''),substr(l.external_ref,strpos(l.external_ref,'/')+1)))),'[]'::jsonb) AS history
 FROM task_links l WHERE l.kind='session_tree_node' AND l.agent_projection_version=0
  AND jsonb_typeof(l.meta_json)='object'
)
-- The field names were unrestricted annotations before this schema version.
-- Archive their exact old values (and any annotation using the archive key)
-- before initializing both reserved fields from authoritative legacy rows.
UPDATE task_links l SET meta_json=(l.meta_json-'agent_snapshot'-'agent_history')
 || CASE WHEN l.meta_json ?| ARRAY['agent_snapshot','agent_history'] THEN
  jsonb_build_object('agent_projection_prior_annotations',
   CASE WHEN l.meta_json ? 'agent_projection_prior_annotations'
    THEN jsonb_build_object('previous_value',l.meta_json->'agent_projection_prior_annotations') ELSE '{}'::jsonb END
   || jsonb_build_object('reserved_fields',(SELECT jsonb_object_agg(key,value) FROM jsonb_each(l.meta_json)
      WHERE key IN ('agent_snapshot','agent_history')))) ELSE '{}'::jsonb END
 || CASE WHEN s.current_agent IS NOT NULL THEN jsonb_build_object('agent_snapshot',s.current_agent) ELSE '{}'::jsonb END
 || jsonb_build_object('agent_history',s.history)
FROM snapshots s WHERE l.id=s.id;

-- Earlier workspace removal already retained a rejected/released link while
-- deleting its compatibility row. Preserve that list omission on upgrade. A
-- release whose row remains present is still returned, including dismissals.
UPDATE task_links l SET meta_json=l.meta_json || jsonb_build_object('agent_snapshot',
 COALESCE(NULLIF(l.meta_json->'agent_snapshot','null'::jsonb),'{}'::jsonb)
 || jsonb_build_object('projection_removed',true))
WHERE l.kind='session_tree_node' AND l.agent_projection_version=0 AND l.meta_json->>'source'='space'
 AND NULLIF(l.meta_json->>'released_at','') IS NOT NULL
 AND NULLIF(l.meta_json->>'dismissed_at','') IS NOT NULL
 AND NOT EXISTS (SELECT 1 FROM todo_agents a WHERE a.todo_id=l.task_id
  AND a.machine_id=COALESCE(NULLIF(l.meta_json->>'agent_machine_id',''),split_part(l.external_ref,'/',1))
  AND a.session_id=COALESCE(NULLIF(l.meta_json->>'agent_session_id',''),substr(l.external_ref,strpos(l.external_ref,'/')+1)));

UPDATE task_links SET agent_projection_version=1 WHERE kind='session_tree_node' AND agent_projection_version=0;
ALTER TABLE task_links ALTER COLUMN agent_projection_version SET DEFAULT 1;
