-- Task-scoped watches: one external object (a chat thread, a merge request, an
-- extension-defined object) bound to exactly one to-do. A watch's changes are
-- routed to that to-do only, never broadcast through the Inbox triage.
-- Every statement is idempotent so a replayed migration is a no-op.
CREATE TABLE IF NOT EXISTS todo_watches (
 id text PRIMARY KEY,
 todo_id text NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
 kind text NOT NULL CHECK (kind <> ''),
 target_key text NOT NULL CHECK (target_key <> ''),
 target jsonb NOT NULL,
 condition jsonb NOT NULL DEFAULT '{}'::jsonb,
 cursor jsonb NOT NULL DEFAULT '{}'::jsonb,
 pending jsonb,
 status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','ended')),
 ended_reason text NOT NULL DEFAULT '',
 version bigint NOT NULL DEFAULT 1,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL,
 updated_at timestamptz NOT NULL,
 checked_at timestamptz,
 last_error text NOT NULL DEFAULT '',
 fired_at timestamptz,
 fires integer NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS todo_watches_target ON todo_watches (todo_id, kind, target_key);
CREATE INDEX IF NOT EXISTS todo_watches_active ON todo_watches (checked_at NULLS FIRST, id) WHERE status = 'active';
