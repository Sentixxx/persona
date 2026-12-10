-- Stable identities are scoped by to-do; text edits retain the existing ID.
WITH projected AS (
 SELECT s.todo_id, COALESCE((SELECT jsonb_agg(
  COALESCE((SELECT c FROM jsonb_array_elements(s.criteria) c WHERE c->>'criterion'=text LIMIT 1),
           jsonb_build_object('criterion',text,'state','pending')) ||
  jsonb_build_object('id',COALESCE(NULLIF((SELECT c->>'id' FROM jsonb_array_elements(s.criteria) c WHERE c->>'criterion'=text LIMIT 1),''),'crit_'||md5(text)))
  ORDER BY n)
  FROM jsonb_array_elements_text(s.done_when) WITH ORDINALITY AS x(text,n)), '[]'::jsonb) AS criteria
 FROM todo_supervision s
)
UPDATE todo_supervision s SET criteria=p.criteria FROM projected p
WHERE s.todo_id=p.todo_id AND s.criteria IS DISTINCT FROM p.criteria;

CREATE TABLE IF NOT EXISTS criterion_observations (
 todo_id text NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
 criterion_id text NOT NULL,
 artifact_key text NOT NULL,
 observed_state text NOT NULL CHECK (observed_state IN ('open','closed','merged')),
 head_oid text NOT NULL DEFAULT '',
 observed_at timestamptz NOT NULL,
 version_changed_at timestamptz NOT NULL,
 PRIMARY KEY (todo_id, criterion_id, artifact_key)
);
CREATE INDEX IF NOT EXISTS criterion_observations_artifact ON criterion_observations(artifact_key);
