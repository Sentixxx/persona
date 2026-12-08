-- One execution binding per persistent node, with todo_agents retained as a
-- compatibility projection. Every operation below is safe to replay.
CREATE INDEX IF NOT EXISTS task_links_node_agent_identity
ON task_links ((meta_json->>'agent_machine_id'),(meta_json->>'agent_session_id'))
WHERE kind='session_tree_node';

-- Materialize declared durable link keys before resolving runtime aliases, so
-- later node creation cannot change the resolution on replay.
INSERT INTO session_tree_nodes (machine_id,session_id,parent_machine,parent_session,root_machine,root_session,depth,
    title,max_depth,max_active_children,max_tree_active,observed,created_at,updated_at)
SELECT DISTINCT ON (external_ref) split_part(external_ref,'/',1),substr(external_ref,strpos(external_ref,'/')+1),
    COALESCE(parent.machine_id,''),COALESCE(parent.session_id,''),
    COALESCE(parent.root_machine,split_part(external_ref,'/',1)),COALESCE(parent.root_session,substr(external_ref,strpos(external_ref,'/')+1)),
    COALESCE(parent.depth+1,0),label,COALESCE(parent.max_depth,3),COALESCE(parent.max_active_children,4),COALESCE(parent.max_tree_active,12),true,l.created_at,l.updated_at
FROM task_links l
LEFT JOIN session_tree_project_root root ON root.singleton
LEFT JOIN session_tree_nodes parent ON (parent.machine_id,parent.session_id)=(root.node_machine,root.node_session)
WHERE l.kind='session_tree_node' AND l.role='delivery'
ORDER BY external_ref,l.created_at,l.id ON CONFLICT DO NOTHING;

-- Resolve every input identity once. Exact nodes outrank live handles, which
-- outrank stored aliases. Later phases only join this materialized resolution.
CREATE TEMP TABLE IF NOT EXISTS todo_node_binding_identities (
    machine_id text, session_id text, node_machine text, node_session text,
    PRIMARY KEY (machine_id,session_id)
) ON COMMIT DROP;
TRUNCATE todo_node_binding_identities;
INSERT INTO todo_node_binding_identities
SELECT ids.machine_id,ids.session_id,COALESCE(n.machine_id,ids.machine_id),COALESCE(n.session_id,ids.session_id)
FROM (
    SELECT machine_id,session_id FROM todo_agents
    UNION SELECT COALESCE(NULLIF(meta_json->>'agent_machine_id',''),split_part(external_ref,'/',1)),
        COALESCE(NULLIF(meta_json->>'agent_session_id',''),substr(external_ref,strpos(external_ref,'/')+1))
        FROM task_links WHERE kind='session_tree_node' AND role='delivery'
    UNION SELECT split_part(external_ref,'/',1),substr(external_ref,strpos(external_ref,'/')+1)
        FROM task_links WHERE kind='session_tree_node' AND role='delivery'
) ids
LEFT JOIN LATERAL (
    SELECT machine_id,session_id FROM session_tree_nodes n
    WHERE (n.machine_id=ids.machine_id AND n.session_id=ids.session_id)
       OR (n.resume_handle=ids.session_id AND (n.machine_id=ids.machine_id OR n.runtime_machine=ids.machine_id))
       OR EXISTS (SELECT 1 FROM task_links l WHERE l.kind='session_tree_node'
           AND l.external_ref=n.machine_id||'/'||n.session_id
           AND l.meta_json->>'agent_machine_id'=ids.machine_id AND l.meta_json->>'agent_session_id'=ids.session_id)
    ORDER BY (n.machine_id=ids.machine_id AND n.session_id=ids.session_id) DESC,
        (n.resume_handle=ids.session_id AND (n.machine_id=ids.machine_id OR n.runtime_machine=ids.machine_id)) DESC,
        (n.successor_ref='') DESC,n.updated_at DESC,n.machine_id,n.session_id LIMIT 1
) n ON true;

CREATE TEMP TABLE IF NOT EXISTS todo_node_binding_backfill (
    todo_id text, machine_id text, session_id text, node_machine text, node_session text,
    PRIMARY KEY (todo_id,machine_id,session_id)
) ON COMMIT DROP;
TRUNCATE todo_node_binding_backfill;
INSERT INTO todo_node_binding_backfill
SELECT a.todo_id,a.machine_id,a.session_id,i.node_machine,i.node_session
FROM todo_agents a JOIN todo_node_binding_identities i USING (machine_id,session_id);

-- Reuse existing registration, including resume handles. Unregistered history
-- receives an observed root; a later registration can place it normally.
INSERT INTO session_tree_nodes (machine_id, session_id, parent_machine, parent_session, root_machine, root_session, depth,
    title, workspace_path, workspace_base_cwd, max_depth, max_active_children, max_tree_active,
    observed, created_at, updated_at)
SELECT DISTINCT ON (b.node_machine,b.node_session)
    b.node_machine,b.node_session,COALESCE(parent.machine_id,''),COALESCE(parent.session_id,''),
    COALESCE(parent.root_machine,b.node_machine),COALESCE(parent.root_session,b.node_session),COALESCE(parent.depth+1,0),
    a.title,a.cwd,a.cwd,COALESCE(parent.max_depth,3),COALESCE(parent.max_active_children,4),COALESCE(parent.max_tree_active,12),true,a.linked_at,a.linked_at
FROM todo_node_binding_backfill b JOIN todo_agents a USING (todo_id,machine_id,session_id)
LEFT JOIN session_tree_project_root root ON root.singleton
LEFT JOIN session_tree_nodes parent ON (parent.machine_id,parent.session_id)=(root.node_machine,root.node_session)
ORDER BY b.node_machine,b.node_session,a.linked_at DESC,a.todo_id
ON CONFLICT DO NOTHING;

-- A stored release or rejection wins over an old active projection. Importing
-- legacy rows is never an owner request to reactivate execution.
UPDATE todo_agents a SET
    released_at=COALESCE(a.released_at,NULLIF(l.meta_json->>'released_at','')::timestamptz,
        a.dismissed_at,NULLIF(l.meta_json->>'dismissed_at','')::timestamptz,l.rejected_at),
    dismissed_at=COALESCE(a.dismissed_at,NULLIF(l.meta_json->>'dismissed_at','')::timestamptz,l.rejected_at)
FROM todo_node_binding_backfill b JOIN task_links l
  ON l.task_id=b.todo_id AND l.kind='session_tree_node'
 AND l.external_ref=b.node_machine||'/'||b.node_session
WHERE (a.todo_id,a.machine_id,a.session_id)=(b.todo_id,b.machine_id,b.session_id)
  AND (l.state='rejected' OR NULLIF(l.meta_json->>'released_at','') IS NOT NULL
       OR NULLIF(l.meta_json->>'dismissed_at','') IS NOT NULL OR a.dismissed_at IS NOT NULL);

-- Two live handles may resolve to one durable node. Keep the latest membership
-- and retain the others as released history before adding the unique index.
WITH ranked AS (
    SELECT a.todo_id,a.machine_id,a.session_id,a.linked_at,
        row_number() OVER (PARTITION BY b.node_machine,b.node_session
            ORDER BY a.linked_at DESC,a.todo_id,a.machine_id,a.session_id) AS rank
    FROM todo_agents a JOIN todo_node_binding_backfill b USING (todo_id,machine_id,session_id)
    WHERE a.released_at IS NULL
)
UPDATE todo_agents a SET released_at=r.linked_at
FROM ranked r WHERE r.rank>1 AND (a.todo_id,a.machine_id,a.session_id)=(r.todo_id,r.machine_id,r.session_id);

INSERT INTO task_links (id,task_id,kind,external_ref,role,source_kind,state,rejected_at,label,meta_json,created_at,updated_at)
SELECT 'link_binding_'||md5(b.todo_id||':'||b.node_machine||'/'||b.node_session),
    a.todo_id,'session_tree_node',b.node_machine||'/'||b.node_session,'delivery','binding',
    CASE WHEN a.dismissed_at IS NULL THEN 'confirmed' ELSE 'rejected' END,a.dismissed_at,a.title,
    jsonb_strip_nulls(jsonb_build_object('linked_at',a.linked_at,'released_at',a.released_at,
        'source',a.source,'via',a.via,'start_error',a.start_error,'dismissed_at',a.dismissed_at,
        'agent_machine_id',a.machine_id,'agent_session_id',a.session_id)),a.linked_at,COALESCE(a.released_at,a.linked_at)
FROM (
    SELECT DISTINCT ON (todo_id,node_machine,node_session) * FROM todo_node_binding_backfill b
    ORDER BY todo_id,node_machine,node_session,
      (SELECT a.released_at IS NULL FROM todo_agents a WHERE (a.todo_id,a.machine_id,a.session_id)=(b.todo_id,b.machine_id,b.session_id)) DESC,
      machine_id,session_id
) b JOIN todo_agents a USING (todo_id,machine_id,session_id)
ON CONFLICT (task_id,kind,external_ref) DO UPDATE SET
    role='delivery',
    source_kind=CASE WHEN task_links.state='suggested' AND EXCLUDED.meta_json->>'released_at' IS NOT NULL
        THEN task_links.source_kind ELSE 'binding' END,
    state=CASE WHEN task_links.state='rejected' THEN task_links.state
        WHEN EXCLUDED.state='rejected' THEN EXCLUDED.state
        WHEN EXCLUDED.meta_json->>'released_at' IS NULL THEN 'confirmed' ELSE task_links.state END,
    rejected_at=COALESCE(task_links.rejected_at,EXCLUDED.rejected_at),
    meta_json=task_links.meta_json||EXCLUDED.meta_json
        ||CASE WHEN NULLIF(task_links.meta_json->>'released_at','') IS NOT NULL
            THEN jsonb_build_object('released_at',task_links.meta_json->'released_at') ELSE '{}'::jsonb END
        ||CASE WHEN NULLIF(task_links.meta_json->>'dismissed_at','') IS NOT NULL
            THEN jsonb_build_object('dismissed_at',task_links.meta_json->'dismissed_at') ELSE '{}'::jsonb END;

-- Legacy tree-only bindings also need the reverse projection. An active
-- todo_agents membership wins over a conflicting old tree-only association.
UPDATE task_links l SET meta_json=l.meta_json||jsonb_build_object('released_at',l.updated_at)
WHERE l.kind='session_tree_node' AND l.role='delivery' AND l.state='confirmed'
  AND NULLIF(l.meta_json->>'released_at','') IS NULL
  AND EXISTS (SELECT 1 FROM todo_node_binding_backfill b JOIN todo_agents a USING (todo_id,machine_id,session_id)
      WHERE b.node_machine||'/'||b.node_session=l.external_ref AND a.released_at IS NULL AND a.todo_id<>l.task_id);
WITH ranked AS (
    SELECT id,updated_at,row_number() OVER (PARTITION BY external_ref ORDER BY updated_at DESC,id) AS rank
    FROM task_links WHERE kind='session_tree_node' AND role='delivery' AND state='confirmed'
      AND NULLIF(meta_json->>'released_at','') IS NULL
)
UPDATE task_links l SET meta_json=l.meta_json||jsonb_build_object('released_at',r.updated_at)
FROM ranked r WHERE l.id=r.id AND r.rank>1;

INSERT INTO todo_agents (todo_id,machine_id,session_id,linked_at,released_at,title,start_error,source,via,dismissed_at)
SELECT l.task_id,
    CASE WHEN actor.node_machine||'/'||actor.node_session=l.external_ref THEN actor.machine_id ELSE split_part(l.external_ref,'/',1) END,
    CASE WHEN actor.node_machine||'/'||actor.node_session=l.external_ref THEN actor.session_id ELSE substr(l.external_ref,strpos(l.external_ref,'/')+1) END,
    COALESCE((l.meta_json->>'linked_at')::timestamptz,l.created_at),
    CASE WHEN l.state<>'confirmed' THEN COALESCE((l.meta_json->>'released_at')::timestamptz,l.rejected_at,l.updated_at)
         ELSE (l.meta_json->>'released_at')::timestamptz END,
    l.label,COALESCE(l.meta_json->>'start_error',''),COALESCE(l.meta_json->>'source','binding'),
    COALESCE(l.meta_json->>'via',''),COALESCE((l.meta_json->>'dismissed_at')::timestamptz,l.rejected_at)
FROM task_links l JOIN todo_node_binding_identities actor
    ON actor.machine_id=COALESCE(NULLIF(l.meta_json->>'agent_machine_id',''),split_part(l.external_ref,'/',1))
   AND actor.session_id=COALESCE(NULLIF(l.meta_json->>'agent_session_id',''),substr(l.external_ref,strpos(l.external_ref,'/')+1))
WHERE l.kind='session_tree_node' AND l.role='delivery'
ON CONFLICT DO NOTHING;

-- Include reverse projections without resolving aliases again.
INSERT INTO todo_node_binding_backfill
SELECT a.todo_id,a.machine_id,a.session_id,i.node_machine,i.node_session
FROM todo_agents a JOIN todo_node_binding_identities i USING (machine_id,session_id)
ON CONFLICT DO NOTHING;

-- Enrich only projections that resolved to this exact task/node pair. Historical
-- releases are retained even if another projection of this task is still active.
WITH projection AS (
    SELECT DISTINCT ON (l.id) l.id,a.*
    FROM task_links l JOIN todo_node_binding_backfill b
      ON b.todo_id=l.task_id AND b.node_machine||'/'||b.node_session=l.external_ref
    JOIN todo_agents a USING (todo_id,machine_id,session_id)
    WHERE l.kind='session_tree_node' AND l.role='delivery'
    ORDER BY l.id,(a.released_at IS NULL) DESC,a.linked_at DESC,a.machine_id,a.session_id
)
UPDATE task_links l SET meta_json=l.meta_json||
    jsonb_strip_nulls(jsonb_build_object('linked_at',p.linked_at,'released_at',p.released_at,
        'source',p.source,'via',p.via,'start_error',p.start_error,'dismissed_at',p.dismissed_at,
        'agent_machine_id',p.machine_id,'agent_session_id',p.session_id))
    ||CASE WHEN NULLIF(l.meta_json->>'released_at','') IS NOT NULL
        THEN jsonb_build_object('released_at',l.meta_json->'released_at') ELSE '{}'::jsonb END
    ||CASE WHEN NULLIF(l.meta_json->>'dismissed_at','') IS NOT NULL
        THEN jsonb_build_object('dismissed_at',l.meta_json->'dismissed_at') ELSE '{}'::jsonb END
FROM projection p WHERE l.id=p.id;

CREATE UNIQUE INDEX IF NOT EXISTS task_links_one_open_node_delivery
ON task_links (external_ref)
WHERE kind='session_tree_node' AND role='delivery' AND state<>'rejected'
  AND NULLIF(meta_json->>'released_at','') IS NULL;

-- Historical links no longer project current execution graph edges.
DELETE FROM connections WHERE meta->>'link_id' IN (
    SELECT id FROM task_links WHERE kind='session_tree_node'
      AND (state='rejected' OR (role='delivery'
          AND (state<>'confirmed' OR NULLIF(meta_json->>'released_at','') IS NOT NULL)))
);

-- The graph is a projection too: materialize endpoints before their connections.
-- 1a. Primary session and project-tree nodes from session_tree_nodes.
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT
    'session:' || n.machine_id || ':' || n.session_id,
    CASE WHEN n.kind = 'project' THEN 'project' ELSE 'session' END,
    n.machine_id,
    n.session_id,
    CASE
        WHEN n.state IN ('completed', 'failed', 'error', 'canceled') THEN 'terminal'
        WHEN n.hibernated THEN 'hibernated'
        WHEN n.hibernating THEN 'starting'
        WHEN n.resume_handle <> '' THEN 'live'
        ELSE 'active'
    END,
    jsonb_strip_nulls(jsonb_build_object(
        'tree_kind', n.kind,
        'allow_write', CASE WHEN n.allow_write THEN 'true' ELSE 'false' END,
        'allow_outbound', CASE WHEN n.allow_outbound THEN 'true' ELSE 'false' END,
        'auto_commit', CASE WHEN n.auto_commit THEN 'true' ELSE 'false' END,
        'workspace_mode', NULLIF(n.workspace_mode, ''),
        'root', CASE WHEN n.root_session <> '' THEN 'session:' || n.root_machine || ':' || n.root_session END,
        'parent', CASE WHEN n.parent_session <> '' THEN 'session:' || n.parent_machine || ':' || n.parent_session END,
        'observed', CASE WHEN n.observed THEN 'true' END,
        'role', CASE WHEN r.node_session IS NOT NULL THEN 'project_root' END,
        'hidden_in_tree', CASE WHEN r.node_session IS NOT NULL THEN 'true' END
    )),
    n.created_at,
    n.updated_at
FROM session_tree_nodes n
LEFT JOIN session_tree_project_root r
    ON r.singleton AND (r.node_machine, r.node_session) = (n.machine_id, n.session_id)
ON CONFLICT (node_id) DO NOTHING;

-- Informational session links also need endpoints, even if their sessions have
-- not been registered as tree nodes. They do not create execution bindings.
INSERT INTO nodes (node_id,kind,scope,entity_id,state,labels,created_at,updated_at)
SELECT DISTINCT ON (external_ref)
    'session:'||split_part(external_ref,'/',1)||':'||substr(external_ref,strpos(external_ref,'/')+1),
    'session',split_part(external_ref,'/',1),substr(external_ref,strpos(external_ref,'/')+1),
    'active','{}'::jsonb,created_at,updated_at
FROM task_links WHERE kind='session_tree_node'
  AND position('/' in external_ref)>0 AND split_part(external_ref,'/',1)<>''
  AND substr(external_ref,strpos(external_ref,'/')+1)<>''
ORDER BY external_ref,created_at,id ON CONFLICT DO NOTHING;


INSERT INTO nodes (node_id,kind,scope,entity_id,state,labels,created_at,updated_at)
SELECT DISTINCT ON (task_id) 'todo::'||task_id,'todo','',task_id,'active','{}'::jsonb,created_at,updated_at
FROM task_links WHERE kind='session_tree_node' ORDER BY task_id,created_at,id ON CONFLICT DO NOTHING;

-- 2a. ConnParent edges from session_tree_nodes.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    'session:' || machine_id || ':' || session_id || '|parent|session:' || parent_machine || ':' || parent_session,
    'session:' || machine_id || ':' || session_id,
    'session:' || parent_machine || ':' || parent_session,
    'parent',
    '{}'::text[],
    'runtime',
    false,
    '{}'::jsonb,
    1,
    created_at,
    updated_at
FROM session_tree_nodes
WHERE parent_machine <> '' AND parent_session <> ''
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- References and context retain their graph association without claiming that
-- the session is currently delivering the task.
INSERT INTO connections (id,src_node_id,dst_node_id,kind,perms,source,locked,meta,revision,created_at,updated_at)
SELECT 'todo::'||task_id||'|attached_to|session:'||split_part(external_ref,'/',1)||':'||substr(external_ref,strpos(external_ref,'/')+1),
    'todo::'||task_id,
    'session:'||split_part(external_ref,'/',1)||':'||substr(external_ref,strpos(external_ref,'/')+1),
    'attached_to','{}'::text[],'runtime',false,
    jsonb_build_object('link_id',id,'role',role,'label',label),1,created_at,updated_at
FROM task_links WHERE kind='session_tree_node' AND role<>'delivery' AND state<>'rejected'
  AND position('/' in external_ref)>0 AND split_part(external_ref,'/',1)<>''
  AND substr(external_ref,strpos(external_ref,'/')+1)<>''
ON CONFLICT (src_node_id,dst_node_id,kind) DO NOTHING;

-- 2h. ConnWorksOn edges for task_links bound to session_tree_node.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    'session:' || split_part(external_ref, '/', 1) || ':' || substr(external_ref, strpos(external_ref, '/') + 1) || '|works_on|todo::' || task_id,
    'session:' || split_part(external_ref, '/', 1) || ':' || substr(external_ref, strpos(external_ref, '/') + 1),
    'todo::' || task_id,
    'works_on',
    '{}'::text[],
    'runtime',
    false,
    jsonb_build_object('link_id', id, 'role', role, 'label', label),
    1,
    created_at,
    updated_at
FROM task_links
WHERE kind = 'session_tree_node' AND role='delivery' AND state='confirmed'
  AND NULLIF(meta_json->>'released_at','') IS NULL
  AND task_id <> ''
  AND position('/' in external_ref) > 0
  AND split_part(external_ref, '/', 1) <> ''
  AND substr(external_ref, strpos(external_ref, '/') + 1) <> ''
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;


-- Older tree writers did not put link_id on their graph edges. Remove obsolete
-- execution edges by their endpoints as well as by the metadata cleanup above.
DELETE FROM connections c USING task_links l
WHERE l.kind='session_tree_node' AND (
  (c.kind='works_on'
    AND c.src_node_id='session:'||split_part(l.external_ref,'/',1)||':'||substr(l.external_ref,strpos(l.external_ref,'/')+1)
    AND c.dst_node_id='todo::'||l.task_id
    AND (l.state<>'confirmed' OR l.role<>'delivery' OR NULLIF(l.meta_json->>'released_at','') IS NOT NULL))
  OR (c.kind='attached_to'
    AND c.src_node_id='todo::'||l.task_id
    AND c.dst_node_id='session:'||split_part(l.external_ref,'/',1)||':'||substr(l.external_ref,strpos(l.external_ref,'/')+1)
    AND (l.state='rejected' OR l.role='delivery')));
