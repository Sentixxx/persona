CREATE TABLE assistant_conversation_topic_boards (
    logical_conversation_id text PRIMARY KEY,
    machine_id text NOT NULL,
    space text NOT NULL DEFAULT '',
    goal text NOT NULL DEFAULT '' CHECK (char_length(goal) <= 500),
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0 AND version < 9007199254740991),
    covered_through_item_id text NOT NULL DEFAULT '' CHECK (char_length(covered_through_item_id) <= 512),
    covered_through_seq integer NOT NULL DEFAULT 0 CHECK (covered_through_seq >= 0),
    history text NOT NULL DEFAULT '',
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    projection_version bigint NOT NULL DEFAULT 0 CHECK (projection_version >= 0),
    freshness text NOT NULL CHECK (freshness IN ('fresh', 'stale', 'incomplete', 'error')),
    last_error text NOT NULL DEFAULT '' CHECK (char_length(last_error) <= 2000),
    updated_at timestamptz NOT NULL,
    FOREIGN KEY (machine_id, logical_conversation_id)
        REFERENCES logical_conversations(machine_id, session_id) ON DELETE CASCADE
);

CREATE TABLE assistant_conversation_topics (
    logical_conversation_id text NOT NULL REFERENCES assistant_conversation_topic_boards(logical_conversation_id) ON DELETE CASCADE,
    id text NOT NULL CHECK (char_length(id) BETWEEN 1 AND 64),
    title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 160),
    status text NOT NULL CHECK (status IN ('needs_action', 'handed_off', 'resolved')),
    resolution text NOT NULL DEFAULT '' CHECK (char_length(resolution) <= 1000),
    todo_id text NOT NULL DEFAULT '' CHECK (char_length(todo_id) <= 512),
    target_conversation_id text NOT NULL DEFAULT '' CHECK (char_length(target_conversation_id) <= 512),
    source_item_id text NOT NULL DEFAULT '' CHECK (char_length(source_item_id) <= 512),
    user_override boolean NOT NULL DEFAULT false,
    deleted_at timestamptz,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (logical_conversation_id, id),
    CHECK (status <> 'handed_off' OR todo_id <> '' OR target_conversation_id <> ''),
    CHECK (status <> 'resolved' OR btrim(resolution) <> '')
);

CREATE INDEX assistant_conversation_topics_live
    ON assistant_conversation_topics(logical_conversation_id, updated_at, id)
    WHERE deleted_at IS NULL;
