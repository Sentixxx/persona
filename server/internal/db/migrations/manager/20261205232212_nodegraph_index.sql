-- nodegraph unified node & connection index tables (Phase 3).
-- Enum values correspond to nodegraphwire.NodeKind, NodeState, ConnectionKind, EdgeSource.
CREATE TABLE IF NOT EXISTS nodes (
    node_id     text PRIMARY KEY, -- canonical "<kind>:<scope>:<entity_id>"
    -- Values from nodegraphwire.NodeKind:
    kind        text NOT NULL CHECK (kind IN ('session','project','worktree','repo','machine','pool','todo','inbox_item','kb_doc','channel')),
    scope       text NOT NULL DEFAULT '',
    entity_id   text NOT NULL,
    -- Values from nodegraphwire.NodeState:
    state       text NOT NULL DEFAULT 'active' CHECK (state IN ('dormant','starting','live','hibernated','terminal','active')),
    labels      jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(labels) = 'object'),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS nodes_kind_scope_idx ON nodes (kind, scope, entity_id);
CREATE INDEX IF NOT EXISTS nodes_labels_gin_idx ON nodes USING gin (labels);

CREATE TABLE IF NOT EXISTS connections (
    id          text PRIMARY KEY,
    src_node_id text NOT NULL REFERENCES nodes(node_id) ON DELETE CASCADE,
    dst_node_id text NOT NULL REFERENCES nodes(node_id) ON DELETE CASCADE,
    -- Values from nodegraphwire.ConnectionKind:
    kind        text NOT NULL CHECK (kind IN ('parent','sibling_share','quote_grant','manages','belongs_to','workspace','runs_on','continues','works_on','attached_to')),
    perms       text[] NOT NULL DEFAULT '{}',
    -- Values from nodegraphwire.EdgeSource:
    source      text NOT NULL CHECK (source IN ('user','owner_lock','explicit_binding','rule','model','runtime','import')),
    locked      boolean NOT NULL DEFAULT false,
    meta        jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(meta) = 'object'),
    revision    bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (src_node_id, dst_node_id, kind)
);
CREATE INDEX IF NOT EXISTS connections_src_kind_idx ON connections (src_node_id, kind);
CREATE INDEX IF NOT EXISTS connections_dst_kind_idx ON connections (dst_node_id, kind);

-- Backfill Step 1: Materialize all endpoint nodes BEFORE inserting connections (FK ordering invariant).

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

-- 1b. Any parent endpoints referenced by session_tree_nodes.
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    'session:' || parent_machine || ':' || parent_session,
    'session',
    parent_machine,
    parent_session,
    'active',
    '{}'::jsonb,
    created_at,
    updated_at
FROM session_tree_nodes
WHERE parent_machine <> '' AND parent_session <> ''
ON CONFLICT (node_id) DO NOTHING;

-- 1c. Worktree nodes from session_tree_nodes workspaces.
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT ON (scope_val, entity_val)
    'worktree:' || scope_val || ':' || entity_val,
    'worktree',
    scope_val,
    entity_val,
    'active',
    jsonb_strip_nulls(jsonb_build_object(
        'mode', NULLIF(workspace_mode, ''),
        'auto_commit', CASE WHEN auto_commit THEN 'true' ELSE 'false' END,
        'base_cwd', NULLIF(workspace_base_cwd, ''),
        'branch', NULLIF(workspace_branch, '')
    )),
    created_at,
    updated_at
FROM (
    SELECT
        COALESCE(NULLIF(runtime_machine, ''), machine_id) AS scope_val,
        COALESCE(NULLIF(workspace_path, ''), workspace_base_cwd) AS entity_val,
        workspace_mode,
        auto_commit,
        workspace_base_cwd,
        workspace_branch,
        created_at,
        updated_at
    FROM session_tree_nodes
    WHERE COALESCE(NULLIF(workspace_path, ''), workspace_base_cwd) <> ''
) w
ORDER BY scope_val, entity_val, updated_at DESC
ON CONFLICT (node_id) DO NOTHING;

-- 1d. Project catalog nodes and manager session endpoints from session_tree_projects.
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT
    'project::' || id,
    'project',
    '',
    id,
    CASE
        WHEN definition->>'status' IN ('archived', 'merged') THEN 'terminal'
        WHEN definition->>'status' = 'paused' THEN 'hibernated'
        ELSE 'active'
    END,
    jsonb_strip_nulls(jsonb_build_object(
        'node_key', 'session:' || node_machine || '/' || node_session,
        'status', NULLIF(definition->>'status', ''),
        'name', NULLIF(definition->>'name', '')
    )),
    created_at,
    updated_at
FROM session_tree_projects
ON CONFLICT (node_id) DO NOTHING;

INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    'session:' || COALESCE(NULLIF(n.runtime_machine, ''), p.node_machine) || ':' || COALESCE(NULLIF(n.resume_handle, ''), p.manager_direction_id),
    'session',
    COALESCE(NULLIF(n.runtime_machine, ''), p.node_machine),
    COALESCE(NULLIF(n.resume_handle, ''), p.manager_direction_id),
    'active',
    '{}'::jsonb,
    p.created_at,
    p.updated_at
FROM session_tree_projects p
JOIN session_tree_nodes n ON (n.machine_id, n.session_id) = (p.node_machine, p.node_session)
WHERE p.manager_direction_id <> ''
ON CONFLICT (node_id) DO NOTHING;

-- 1e. External sentinel and attachment subject endpoints (session, todo, inbox_item).
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels)
SELECT 'channel::external', 'channel', '', 'external', 'active', '{}'::jsonb
WHERE EXISTS (SELECT 1 FROM session_tree_nodes WHERE allow_outbound)
   OR EXISTS (
        SELECT 1
        FROM session_tree_attachments a
        LEFT JOIN session_tree_projects p ON p.id = a.project_id
        WHERE a.subject_kind = 'session'
          AND a.state IN ('assigned', 'held_out')
          AND a.node_machine IS NOT NULL AND a.node_session IS NOT NULL
          AND a.node_machine <> '' AND a.node_session <> ''
          AND NOT (a.state = 'assigned' AND (p.node_machine IS NOT NULL OR a.project_id IS NOT NULL))
   )
ON CONFLICT (node_id) DO NOTHING;

INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    CASE
        WHEN subject_kind = 'session' THEN 'session:' || node_machine || ':' || node_session
        WHEN subject_kind = 'todo' THEN 'todo::' || subject_id
        ELSE 'inbox_item::' || subject_id
    END,
    subject_kind,
    CASE WHEN subject_kind = 'session' THEN node_machine ELSE '' END,
    CASE WHEN subject_kind = 'session' THEN node_session ELSE subject_id END,
    'active',
    '{}'::jsonb,
    updated_at,
    updated_at
FROM session_tree_attachments
WHERE (subject_kind = 'session' AND node_machine IS NOT NULL AND node_session IS NOT NULL AND node_machine <> '' AND node_session <> '')
   OR subject_kind IN ('todo', 'inbox_item')
ON CONFLICT (node_id) DO NOTHING;

-- 1f. Reference allowlist & user @-mention grant endpoints.
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    'session:' || (entry->>'MachineID') || ':' || (entry->>'SessionID'),
    'session',
    entry->>'MachineID',
    entry->>'SessionID',
    'active',
    '{}'::jsonb,
    n.created_at,
    n.updated_at
FROM session_tree_nodes n
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(n.reference_allowlist) = 'array' THEN n.reference_allowlist ELSE '[]'::jsonb END
) AS entry
WHERE COALESCE(entry->>'MachineID', '') <> '' AND COALESCE(entry->>'SessionID', '') <> ''
ON CONFLICT (node_id) DO NOTHING;

INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    'session:' || m || ':' || s,
    'session',
    m,
    s,
    'active',
    '{}'::jsonb,
    granted_at,
    granted_at
FROM (
    SELECT granted_to_machine AS m, granted_to_session AS s, granted_at FROM session_tree_user_references
    UNION ALL
    SELECT target_machine AS m, target_session AS s, granted_at FROM session_tree_user_references
) refs
WHERE m <> '' AND s <> ''
ON CONFLICT (node_id) DO NOTHING;

-- 1g. task_links endpoints (todos, session_tree_node sessions, external channels).
INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    'todo::' || task_id,
    'todo',
    '',
    task_id,
    'active',
    '{}'::jsonb,
    created_at,
    updated_at
FROM task_links
WHERE task_id <> ''
ON CONFLICT (node_id) DO NOTHING;

INSERT INTO nodes (node_id, kind, scope, entity_id, state, labels, created_at, updated_at)
SELECT DISTINCT
    CASE
        WHEN kind = 'session_tree_node' AND position('/' in external_ref) > 0
            THEN 'session:' || split_part(external_ref, '/', 1) || ':' || substr(external_ref, strpos(external_ref, '/') + 1)
        ELSE 'channel:' || kind || ':' || external_ref
    END,
    CASE
        WHEN kind = 'session_tree_node' AND position('/' in external_ref) > 0 THEN 'session'
        ELSE 'channel'
    END,
    CASE
        WHEN kind = 'session_tree_node' AND position('/' in external_ref) > 0 THEN split_part(external_ref, '/', 1)
        ELSE kind
    END,
    CASE
        WHEN kind = 'session_tree_node' AND position('/' in external_ref) > 0 THEN substr(external_ref, strpos(external_ref, '/') + 1)
        ELSE external_ref
    END,
    'active',
    '{}'::jsonb,
    created_at,
    updated_at
FROM task_links
WHERE external_ref <> ''
  AND (kind <> 'session_tree_node' OR (split_part(external_ref, '/', 1) <> '' AND substr(external_ref, strpos(external_ref, '/') + 1) <> ''))
ON CONFLICT (node_id) DO NOTHING;

-- Backfill Step 2: Materialize connections after all endpoint nodes exist.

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

-- 2b. ConnWorkspace edges from session_tree_nodes workspaces.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    src_id || '|workspace|' || dst_id,
    src_id,
    dst_id,
    'workspace',
    CASE
        WHEN allow_write AND NOT auto_commit AND (depth = 0 OR workspace_mode = 'isolated_worktree')
            THEN ARRAY['read', 'write']::text[]
        ELSE ARRAY['read']::text[]
    END,
    'runtime',
    false,
    jsonb_build_object(
        'mode', workspace_mode,
        'path', workspace_path,
        'base_cwd', workspace_base_cwd,
        'branch', workspace_branch,
        'engine_kind', workspace_engine,
        'dirty', workspace_dirty,
        'auto_commit', auto_commit
    ),
    1,
    created_at,
    updated_at
FROM (
    SELECT
        'session:' || machine_id || ':' || session_id AS src_id,
        'worktree:' || COALESCE(NULLIF(runtime_machine, ''), machine_id) || ':' || COALESCE(NULLIF(workspace_path, ''), workspace_base_cwd) AS dst_id,
        depth,
        allow_write,
        auto_commit,
        workspace_mode,
        workspace_path,
        workspace_base_cwd,
        workspace_branch,
        workspace_engine,
        workspace_dirty,
        created_at,
        updated_at
    FROM session_tree_nodes
    WHERE COALESCE(NULLIF(workspace_path, ''), workspace_base_cwd) <> ''
) ws
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- 2c. ConnSiblingShare edges from session_tree_nodes.reference_allowlist.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT DISTINCT
    'session:' || n.machine_id || ':' || n.session_id || '|sibling_share|session:' || (entry->>'MachineID') || ':' || (entry->>'SessionID'),
    'session:' || n.machine_id || ':' || n.session_id,
    'session:' || (entry->>'MachineID') || ':' || (entry->>'SessionID'),
    'sibling_share',
    ARRAY['read', 'message']::text[],
    'explicit_binding',
    false,
    '{}'::jsonb,
    1,
    n.created_at,
    n.updated_at
FROM session_tree_nodes n
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(n.reference_allowlist) = 'array' THEN n.reference_allowlist ELSE '[]'::jsonb END
) AS entry
WHERE COALESCE(entry->>'MachineID', '') <> '' AND COALESCE(entry->>'SessionID', '') <> ''
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- 2d. ConnQuoteGrant edges from session_tree_user_references.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT DISTINCT ON (granted_to_machine, granted_to_session, target_machine, target_session)
    'session:' || granted_to_machine || ':' || granted_to_session || '|quote_grant|session:' || target_machine || ':' || target_session,
    'session:' || granted_to_machine || ':' || granted_to_session,
    'session:' || target_machine || ':' || target_session,
    'quote_grant',
    ARRAY['read', 'message']::text[],
    'user',
    false,
    jsonb_build_object('message_id', message_id),
    1,
    granted_at,
    granted_at
FROM session_tree_user_references
WHERE granted_to_machine <> '' AND granted_to_session <> '' AND target_machine <> '' AND target_session <> ''
ORDER BY granted_to_machine, granted_to_session, target_machine, target_session, granted_at DESC
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- 2e. ConnManages edges from session_tree_projects.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    src_id || '|manages|' || dst_id,
    src_id,
    dst_id,
    'manages',
    ARRAY['manage', 'read', 'message']::text[],
    'explicit_binding',
    false,
    jsonb_build_object('project_id', id, 'direction_id', manager_direction_id),
    GREATEST(1, revision),
    created_at,
    updated_at
FROM (
    SELECT
        p.id,
        p.manager_direction_id,
        p.revision,
        p.created_at,
        p.updated_at,
        'session:' || COALESCE(NULLIF(n.runtime_machine, ''), p.node_machine) || ':' || COALESCE(NULLIF(n.resume_handle, ''), p.manager_direction_id) AS src_id,
        'session:' || p.node_machine || ':' || p.node_session AS dst_id
    FROM session_tree_projects p
    JOIN session_tree_nodes n ON (n.machine_id, n.session_id) = (p.node_machine, p.node_session)
    WHERE p.manager_direction_id <> ''
) m
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- 2f. ConnBelongsTo edges for session attachments.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    src_id || '|belongs_to|' || dst_id,
    src_id,
    dst_id,
    'belongs_to',
    '{}'::text[],
    CASE WHEN locked THEN 'owner_lock' ELSE source END,
    locked,
    jsonb_build_object(
        'subject_kind', subject_kind,
        'subject_id', subject_id,
        'project_id', COALESCE(project_id, ''),
        'state', state,
        'source', source,
        'locked', locked,
        'confidence', confidence,
        'reason', reason,
        'updated_at', updated_at
    ),
    1,
    updated_at,
    updated_at
FROM (
    SELECT
        a.subject_kind,
        a.subject_id,
        a.project_id,
        a.state,
        a.source,
        a.locked,
        a.confidence,
        a.reason,
        a.updated_at,
        'session:' || a.node_machine || ':' || a.node_session AS src_id,
        CASE
            WHEN a.state = 'assigned' AND p.node_machine IS NOT NULL THEN 'session:' || p.node_machine || ':' || p.node_session
            WHEN a.state = 'assigned' AND a.project_id IS NOT NULL THEN 'project::' || a.project_id
            ELSE 'channel::external'
        END AS dst_id
    FROM session_tree_attachments a
    LEFT JOIN session_tree_projects p ON p.id = a.project_id
    WHERE a.subject_kind = 'session'
      AND a.state IN ('assigned', 'held_out')
      AND a.node_machine IS NOT NULL AND a.node_session IS NOT NULL
      AND a.node_machine <> '' AND a.node_session <> ''
) belongs
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- 2g. ConnAttachedTo edges for todo/inbox_item project attachments.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    subject_kind || '::' || subject_id || '|attached_to|project::' || project_id,
    subject_kind || '::' || subject_id,
    'project::' || project_id,
    'attached_to',
    '{}'::text[],
    CASE WHEN locked THEN 'owner_lock' ELSE source END,
    locked,
    jsonb_build_object(
        'subject_kind', subject_kind,
        'subject_id', subject_id,
        'project_id', project_id,
        'state', state,
        'source', source,
        'locked', locked,
        'confidence', confidence,
        'reason', reason,
        'updated_at', updated_at
    ),
    1,
    updated_at,
    updated_at
FROM session_tree_attachments
WHERE subject_kind IN ('todo', 'inbox_item')
  AND state = 'assigned'
  AND project_id IS NOT NULL
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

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
WHERE kind = 'session_tree_node'
  AND task_id <> ''
  AND position('/' in external_ref) > 0
  AND split_part(external_ref, '/', 1) <> ''
  AND substr(external_ref, strpos(external_ref, '/') + 1) <> ''
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;

-- 2i. ConnAttachedTo edges for non-session task_links.
INSERT INTO connections (id, src_node_id, dst_node_id, kind, perms, source, locked, meta, revision, created_at, updated_at)
SELECT
    'todo::' || task_id || '|attached_to|channel:' || kind || ':' || external_ref,
    'todo::' || task_id,
    'channel:' || kind || ':' || external_ref,
    'attached_to',
    '{}'::text[],
    'runtime',
    false,
    jsonb_build_object('link_id', id, 'kind', kind, 'role', role, 'label', label, 'url', url),
    1,
    created_at,
    updated_at
FROM task_links
WHERE kind <> 'session_tree_node'
  AND task_id <> ''
  AND external_ref <> ''
ON CONFLICT (src_node_id, dst_node_id, kind) DO NOTHING;
