ALTER TABLE session_tree_projects ADD COLUMN pending_parent_id text NOT NULL DEFAULT '';

ALTER TABLE session_tree_attachments
    ADD COLUMN pending_move boolean NOT NULL DEFAULT false,
    ALTER COLUMN node_machine DROP NOT NULL,
    ALTER COLUMN node_session DROP NOT NULL,
    ADD CONSTRAINT session_tree_attachments_node_required CHECK (
        (node_machine IS NOT NULL AND node_session IS NOT NULL)
        OR (node_machine IS NULL AND node_session IS NULL AND subject_kind = 'session' AND pending_move)
    );

-- The existing edge can reflect the losing decision. The manager repairs it
-- after this schema migration and keeps the winning decision if the move fails.
WITH duplicates AS (
    SELECT subject_kind, subject_id, count(*) OVER node AS copies,
           row_number() OVER (node ORDER BY CASE WHEN locked AND source = 'user' THEN 2
                                                WHEN locked THEN 1 ELSE 0 END DESC,
                                            updated_at DESC, subject_id COLLATE "C") AS priority
    FROM session_tree_attachments
    WHERE subject_kind = 'session'
    WINDOW node AS (PARTITION BY node_machine, node_session)
), removed AS (
    DELETE FROM session_tree_attachments a USING duplicates d
    WHERE (a.subject_kind, a.subject_id) = (d.subject_kind, d.subject_id) AND d.priority > 1
    RETURNING a.*
), history AS (
    INSERT INTO project_assignment_events
        (subject_kind, subject_id, from_project, to_project, state, source, actor, reason, at, superseded_assignment, candidates)
    SELECT r.subject_kind, r.subject_id, COALESCE(r.project_id, ''), COALESCE(a.project_id, ''), a.state, a.source,
           'project_tree_repair', a.reason, a.updated_at, to_jsonb(r), a.candidates
    FROM removed r JOIN session_tree_attachments a USING (node_machine, node_session)
    JOIN duplicates d ON (a.subject_kind, a.subject_id) = (d.subject_kind, d.subject_id) AND d.priority = 1
)
UPDATE session_tree_attachments a SET pending_move = true FROM duplicates d
WHERE (a.subject_kind, a.subject_id) = (d.subject_kind, d.subject_id) AND d.copies > 1 AND d.priority = 1;

CREATE UNIQUE INDEX session_tree_one_filing_per_session ON session_tree_attachments (node_machine, node_session)
    WHERE subject_kind = 'session';

ALTER TABLE session_tree_launches ADD COLUMN start_params jsonb;

-- Each project owns one direction. Reuse an explicitly selected lead when it
-- has a single owner, and keep separate generated identities for the others.
ALTER TABLE session_tree_projects ADD COLUMN manager_direction_id text;
WITH leaders AS (
    SELECT id, node_session, NULLIF(definition->>'master_direction_id', '') AS existing,
           row_number() OVER (PARTITION BY definition->>'master_direction_id' ORDER BY created_at, id) AS priority
    FROM session_tree_projects
)
UPDATE session_tree_projects p SET manager_direction_id =
    CASE WHEN leaders.priority = 1 AND leaders.existing IS NOT NULL THEN leaders.existing ELSE leaders.node_session END
FROM leaders WHERE leaders.id=p.id;
ALTER TABLE session_tree_projects ALTER COLUMN manager_direction_id SET NOT NULL;
ALTER TABLE session_tree_projects ADD CONSTRAINT session_tree_project_manager_unique UNIQUE (manager_direction_id);
ALTER TABLE session_tree_projects ADD CONSTRAINT session_tree_project_manager_required CHECK (manager_direction_id <> '');
ALTER TABLE session_tree_project_root ADD COLUMN unsorted_direction_id text NOT NULL DEFAULT '';

ALTER TABLE session_tree_nodes ADD COLUMN runtime_machine text NOT NULL DEFAULT '';
UPDATE session_tree_nodes n SET
    resume_handle=p.manager_direction_id,
    runtime_machine=COALESCE(NULLIF((SELECT value -> p.manager_direction_id ->> 'machine_id'
                                    FROM settings WHERE key='assistant.directions'), ''), '')
FROM session_tree_projects p
WHERE (n.machine_id,n.session_id)=(p.node_machine,p.node_session)
  AND n.resume_handle='' AND p.manager_direction_id=p.definition->>'master_direction_id';
