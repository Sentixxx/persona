CREATE FUNCTION pg_temp.canonical_larkx_external_ref(ref jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE
        WHEN NOT ref ? 'container' AND NOT ref ? 'item'
          OR ref#>>'{container,kind}' = 'chat' AND ref#>>'{container,id}' <> ''
             AND (NOT ref ? 'item' OR ref#>>'{item,kind}' = 'thread' AND ref#>>'{item,id}' <> '')
        THEN ref || '{"provider":"lark"}'::jsonb
        WHEN ref->'container' = '{"kind":"source","id":"larkx"}'::jsonb
         AND ref#>>'{item,kind}' = 'item' AND ref#>>'{item,id}' ~ '^[^:[:space:]]+(:[^:[:space:]]+)?$'
        THEN (ref - 'item') || jsonb_build_object(
            'provider', 'lark',
            'container', jsonb_build_object('kind', 'chat', 'id', split_part(ref#>>'{item,id}', ':', 1))
        ) || CASE WHEN position(':' IN (ref#>>'{item,id}')) > 0
                  THEN jsonb_build_object('item', jsonb_build_object('kind', 'thread', 'id', split_part(ref#>>'{item,id}', ':', 2)))
                  ELSE '{}'::jsonb END
    END;
$$;

WITH candidates AS (
    SELECT id, target_kind, target_id, pg_temp.canonical_larkx_external_ref(external_ref) AS canonical
    FROM assistant_external_bindings WHERE external_ref->>'provider' = 'larkx'
), winners AS (
    SELECT DISTINCT ON (canonical, target_kind, target_id) *
    FROM candidates WHERE canonical IS NOT NULL ORDER BY canonical, target_kind, target_id, id
)
UPDATE assistant_external_bindings binding SET external_ref = winner.canonical
FROM winners winner
WHERE binding.id = winner.id AND NOT EXISTS (
    SELECT 1 FROM assistant_external_bindings existing
    WHERE existing.target_kind = winner.target_kind AND existing.target_id = winner.target_id
      AND existing.external_ref = winner.canonical
);

WITH candidates AS (
    SELECT external_ref, pg_temp.canonical_larkx_external_ref(external_ref) AS canonical
    FROM assistant_external_source_policies WHERE external_ref->>'provider' = 'larkx'
), winners AS (
    SELECT DISTINCT ON (canonical) * FROM candidates WHERE canonical IS NOT NULL
    ORDER BY canonical, external_ref
)
UPDATE assistant_external_source_policies policy SET external_ref = winner.canonical
FROM winners winner
WHERE policy.external_ref = winner.external_ref AND NOT EXISTS (
    SELECT 1 FROM assistant_external_source_policies existing WHERE existing.external_ref = winner.canonical
);

DROP FUNCTION pg_temp.canonical_larkx_external_ref(jsonb);
