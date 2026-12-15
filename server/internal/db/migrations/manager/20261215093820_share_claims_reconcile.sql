ALTER TABLE session_share_ownership ADD COLUMN agy_conversation uuid;
CREATE UNIQUE INDEX session_share_ownership_agy_source
 ON session_share_ownership (machine_id, (COALESCE('agy-' || agy_conversation::text, session_id)))
 WHERE session_id LIKE 'agy-%';

CREATE OR REPLACE FUNCTION reconcile_session_creation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.creation_id <> '' AND NEW.incarnation <> '' THEN
  PERFORM pg_advisory_xact_lock(hashtextextended(NEW.machine_id || '/' || NEW.session_id, 0));
  INSERT INTO session_creation_receipts(machine_id,session_id,creation_id,incarnation)
  VALUES(NEW.machine_id,NEW.session_id,NEW.creation_id,NEW.incarnation)
  ON CONFLICT DO NOTHING;

  INSERT INTO session_share_ownership(machine_id,session_id,issuer,owner_subject,incarnation,assignment_generation,creation_id)
  SELECT NEW.machine_id,NEW.session_id,i.issuer,i.owner_subject,i.incarnation,i.assignment_generation,i.creation_id
  FROM session_creation_intents i JOIN session_creation_receipts r
   ON r.machine_id=i.machine_id AND r.creation_id=i.creation_id AND r.incarnation=i.incarnation
  WHERE i.machine_id=NEW.machine_id AND i.creation_id=NEW.creation_id AND i.incarnation=NEW.incarnation AND r.session_id=NEW.session_id
  ON CONFLICT DO NOTHING;

  INSERT INTO session_share_claim_candidates(machine_id,session_id,issuer,candidate_subject,incarnation,assignment_generation,creation_id)
  SELECT NEW.machine_id,NEW.session_id,i.issuer,i.candidate_subject,i.incarnation,i.assignment_generation,i.creation_id
  FROM session_share_claim_intents i JOIN session_creation_receipts r
   ON r.machine_id=i.machine_id AND r.creation_id=i.creation_id AND r.incarnation=i.incarnation
  WHERE i.machine_id=NEW.machine_id AND i.creation_id=NEW.creation_id AND i.incarnation=NEW.incarnation AND r.session_id=NEW.session_id
   AND NOT EXISTS (SELECT 1 FROM session_share_ownership o WHERE o.machine_id=NEW.machine_id AND o.session_id=NEW.session_id)
  ON CONFLICT(machine_id,session_id) DO NOTHING;
 END IF;
 RETURN NEW;
END $$;

CREATE INDEX session_share_claim_intents_machine ON session_share_claim_intents (machine_id);
