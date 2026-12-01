-- Machine events for running Agents (docs/assistant/agent-work.md, "Agent event delivery"): the full text of an event
-- the manager cut to a preview before it reached an Agent (spill), and the events that wait for a busy Agent's next
-- idle (queued). One table serves both: a queued event's text is spilled the same way when its batch goes out.
--
-- machine_id/session_id: the target Agent ('' for an initial task brief spilled before its session exists).
-- idem_key: the sender's idempotency key, unique per target; a repeated event is dropped, not queued twice.
-- body/tail: the event's text and the protocol section the system appends to it (kept whole when the body is cut).
-- queued: waits for delivery; delivered_at is set when its batch reached the Agent.
--
-- The table is additive: a build from before ignores it, so the previous binary still runs on this schema.
CREATE TABLE agent_events (
    id           text PRIMARY KEY CHECK (length(id) BETWEEN 8 AND 64),
    machine_id   text NOT NULL DEFAULT '',
    session_id   text NOT NULL DEFAULT '',
    source       text NOT NULL CHECK (source IN ('child_report', 'timer', 'watchdog', 'inbox', 'supervision', 'brief')),
    idem_key     text NOT NULL DEFAULT '' CHECK (length(idem_key) <= 256),
    body         text NOT NULL CHECK (length(body) <= 1048576),
    tail         text NOT NULL DEFAULT '' CHECK (length(tail) <= 65536),
    created_at   timestamptz NOT NULL DEFAULT now(),
    queued       boolean NOT NULL DEFAULT false,
    delivered_at timestamptz,
    CHECK (NOT queued OR (machine_id <> '' AND session_id <> ''))
);

CREATE UNIQUE INDEX agent_events_idem ON agent_events (machine_id, session_id, idem_key) WHERE idem_key <> '';

CREATE INDEX agent_events_waiting ON agent_events (machine_id, session_id, created_at)
    WHERE queued AND delivered_at IS NULL;

CREATE INDEX agent_events_created ON agent_events (created_at);
