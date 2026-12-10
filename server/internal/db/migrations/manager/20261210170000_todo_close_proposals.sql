-- Provider collection time is not a new fact. Preserve the first observation
-- of a state so a repeated poll cannot carry old merged proof into a new round.
ALTER TABLE criterion_observations ADD COLUMN IF NOT EXISTS state_changed_at timestamptz;
UPDATE criterion_observations SET state_changed_at=observed_at WHERE state_changed_at IS NULL;
-- Enforce the semantic clock for both old and new manager writers. A replay
-- uses its captured observed_at, rather than the wall clock of the replay.
CREATE OR REPLACE FUNCTION criterion_observation_state_clock() RETURNS trigger AS $$
BEGIN
 IF TG_OP = 'INSERT' THEN
  NEW.state_changed_at := NEW.observed_at;
 ELSIF OLD.observed_state IS DISTINCT FROM NEW.observed_state THEN
  NEW.state_changed_at := NEW.observed_at;
 ELSE
  NEW.state_changed_at := OLD.state_changed_at;
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS criterion_observation_state_clock ON criterion_observations;
CREATE TRIGGER criterion_observation_state_clock BEFORE INSERT OR UPDATE ON criterion_observations
 FOR EACH ROW EXECUTE FUNCTION criterion_observation_state_clock();
ALTER TABLE criterion_observations ALTER COLUMN state_changed_at SET NOT NULL;

CREATE TABLE IF NOT EXISTS todo_proposals (
 id text PRIMARY KEY,
 todo_id text NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
 fingerprint text NOT NULL,
 content_version text NOT NULL,
 version bigint NOT NULL DEFAULT 1,
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','dismissed','accepted','undone')),
 reopened_at timestamptz,
 evidence_at timestamptz NOT NULL,
 watermark timestamptz NOT NULL,
 machine_id text NOT NULL,
 recipient text NOT NULL,
 language text NOT NULL DEFAULT 'en',
 created_at timestamptz NOT NULL,
 updated_at timestamptz NOT NULL,
 closed_at timestamptz,
 UNIQUE(todo_id,fingerprint)
);
