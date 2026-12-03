CREATE TABLE project_ruleset (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision bigint NOT NULL CHECK (revision > 0),
    rules jsonb NOT NULL CHECK (jsonb_typeof(rules) = 'array')
);

INSERT INTO project_ruleset (revision, rules) VALUES (1, '[]');

-- Legacy signal lists were independent alternatives, so each nonempty list becomes its own rule.
WITH signals AS (
    SELECT p.id, p.definition->'signals' AS signals,
           COALESCE((p.definition->'signals'->>'priority')::bigint, 0) AS priority
    FROM projects p
), imported AS (
    SELECT p.id, n.kind, n.kinds, cleaned.terms, p.priority, n.position
    FROM signals p CROSS JOIN (VALUES
        (1, 'folders', 'folders', '["session"]'::jsonb),
        (2, 'repos', 'repos', '["session","todo"]'::jsonb),
        (3, 'keywords', 'keywords', '["session","todo","inbox_item"]'::jsonb),
        (4, 'external_refs', 'channels', '["session","todo","inbox_item"]'::jsonb)
    ) AS n(position, field, kind, kinds)
    CROSS JOIN LATERAL (
        SELECT jsonb_agg(value ORDER BY ordinal) AS terms
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p.signals->n.field) = 'array'
                                      THEN p.signals->n.field END) WITH ORDINALITY AS x(value, ordinal)
        WHERE jsonb_typeof(value) = 'object' OR (value #>> '{}') ~ '[^[:space:]]'
    ) AS cleaned
    WHERE cleaned.terms IS NOT NULL
), base AS (
    SELECT COALESCE(max((r->>'priority')::bigint), 0) AS priority
    FROM project_ruleset CROSS JOIN LATERAL jsonb_array_elements(rules) AS r
), ordered AS (
    SELECT imported.*, base.priority + row_number() OVER
        (ORDER BY imported.priority DESC, id COLLATE "C", position) AS rule_priority
    FROM imported CROSS JOIN base
), added AS (
    SELECT jsonb_agg(jsonb_build_object(
        'id', 'legacy-' || md5(id || ':' || kind), 'priority', rule_priority, 'enabled', true,
        'subject_kinds', kinds, 'conditions', jsonb_build_object(kind, terms), 'project_id', id,
        'note', 'migrated from project signals', 'created_at', now(), 'updated_at', now()
    ) ORDER BY rule_priority) AS rules FROM ordered
)
UPDATE project_ruleset SET rules = project_ruleset.rules || added.rules, revision = revision + 1
FROM added WHERE added.rules IS NOT NULL;

WITH removed AS (
    DELETE FROM project_assignments WHERE source IN ('parent_inherit', 'todo_link')
    RETURNING *
)
INSERT INTO project_assignment_events
    (subject_kind, subject_id, from_project, to_project, state, source, actor, reason, at, candidates,
     superseded_assignment)
SELECT subject_kind, subject_id, COALESCE(project_id, ''), '', 'unassigned', source, 'migration',
       'project inheritance is resolved on read', now(), '{}',
       jsonb_strip_nulls(jsonb_build_object(
           'subject_kind', subject_kind, 'subject_id', subject_id, 'project_id', COALESCE(project_id, ''),
           'state', state, 'source', source, 'locked', locked, 'confidence', confidence,
           'reason', reason, 'updated_at', updated_at, 'candidates', candidates))
FROM removed;

-- Keep old writers compatible during a rolling upgrade. New writers only store direct filings.
CREATE TABLE project_session_attributes (
    id text COLLATE "C" PRIMARY KEY,
    attributes jsonb NOT NULL
);
