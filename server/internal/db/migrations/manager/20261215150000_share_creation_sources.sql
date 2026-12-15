ALTER TABLE node_sessions ADD COLUMN creation_conversation uuid;
ALTER TABLE session_creation_receipts ADD COLUMN agy_conversation uuid;
CREATE INDEX session_share_claim_intents_age ON session_share_claim_intents (created_at);

DROP TRIGGER node_session_creation ON node_sessions;
CREATE OR REPLACE FUNCTION reconcile_session_creation() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 session_key text;
BEGIN
 FOR session_key IN
  SELECT DISTINCT machine_id || '/' || session_id FROM changed
  WHERE creation_id <> '' AND incarnation <> '' ORDER BY 1
 LOOP
  PERFORM pg_advisory_xact_lock(hashtextextended(session_key, 0));
 END LOOP;

 INSERT INTO session_creation_receipts(machine_id,session_id,creation_id,incarnation,agy_conversation)
 SELECT machine_id,session_id,creation_id,incarnation,creation_conversation FROM changed
 WHERE creation_id <> '' AND incarnation <> ''
 ORDER BY machine_id, session_id ON CONFLICT DO NOTHING;

 INSERT INTO session_share_ownership(machine_id,session_id,issuer,owner_subject,incarnation,assignment_generation,creation_id,agy_conversation)
 SELECT r.machine_id,r.session_id,i.issuer,i.owner_subject,i.incarnation,i.assignment_generation,i.creation_id,r.agy_conversation
 FROM changed c JOIN session_creation_receipts r USING (machine_id,session_id,creation_id,incarnation)
 JOIN session_creation_intents i ON i.machine_id=r.machine_id AND i.creation_id=r.creation_id AND i.incarnation=r.incarnation
 ORDER BY r.machine_id, r.session_id ON CONFLICT DO NOTHING;

 INSERT INTO session_share_claim_candidates(machine_id,session_id,issuer,candidate_subject,incarnation,assignment_generation,creation_id)
 SELECT r.machine_id,r.session_id,i.issuer,i.candidate_subject,i.incarnation,i.assignment_generation,i.creation_id
 FROM changed c JOIN session_creation_receipts r USING (machine_id,session_id,creation_id,incarnation)
 JOIN session_share_claim_intents i ON i.machine_id=r.machine_id AND i.creation_id=r.creation_id AND i.incarnation=r.incarnation
 WHERE i.created_at > statement_timestamp() - interval '10 minutes'
 AND NOT EXISTS (SELECT 1 FROM session_share_ownership o WHERE o.machine_id=r.machine_id AND o.session_id=r.session_id)
 ORDER BY r.machine_id, r.session_id ON CONFLICT DO NOTHING;
 RETURN NULL;
END $$;

CREATE TRIGGER node_session_creation AFTER INSERT ON node_sessions
 REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION reconcile_session_creation();
CREATE TRIGGER node_session_creation_update AFTER UPDATE ON node_sessions
 REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION reconcile_session_creation();
