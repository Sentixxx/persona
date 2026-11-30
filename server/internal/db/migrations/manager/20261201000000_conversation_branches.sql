-- Pre-rewind history branch snapshots for in-place message editing and read-only branch viewing (#18238).
CREATE TABLE conversation_branches (
    id text PRIMARY KEY CHECK (octet_length(id) BETWEEN 1 AND 128),
    group_id text NOT NULL CHECK (octet_length(group_id) BETWEEN 1 AND 128),
    machine_id text NOT NULL CHECK (octet_length(machine_id) BETWEEN 1 AND 256),
    session_id text NOT NULL CHECK (octet_length(session_id) BETWEEN 1 AND 256),
    anchor_item_id text NOT NULL DEFAULT '' CHECK (octet_length(anchor_item_id) <= 512),
    replaced_item_id text NOT NULL CHECK (octet_length(replaced_item_id) BETWEEN 1 AND 512),
    superseded_by_item_id text NOT NULL DEFAULT '' CHECK (octet_length(superseded_by_item_id) <= 512),
    version_index integer NOT NULL CHECK (version_index >= 1),
    kind text NOT NULL CHECK (kind IN ('edit', 'rewind')),
    preview text NOT NULL DEFAULT '',
    item_count integer NOT NULL DEFAULT 0 CHECK (item_count >= 0),
    feed_ids jsonb NOT NULL DEFAULT '[]'::jsonb,
    source_history text NOT NULL DEFAULT '' CHECK (octet_length(source_history) <= 512),
    state text NOT NULL CHECK (state IN ('pending', 'committed')),
    partial boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX conversation_branches_session_state
    ON conversation_branches (machine_id, session_id, state, created_at DESC, id);

CREATE INDEX conversation_branches_group
    ON conversation_branches (machine_id, session_id, group_id, version_index);

CREATE INDEX conversation_branches_superseded
    ON conversation_branches (machine_id, session_id, superseded_by_item_id)
    WHERE state = 'committed';

CREATE TABLE conversation_branch_items (
    branch_id text NOT NULL REFERENCES conversation_branches(id) ON DELETE CASCADE,
    seq integer NOT NULL CHECK (seq > 0),
    position integer NOT NULL CHECK (position >= 0),
    item_id text NOT NULL CHECK (octet_length(item_id) BETWEEN 1 AND 512),
    payload bytea NOT NULL CHECK (octet_length(payload) <= 65536),
    complete boolean NOT NULL,
    source_bytes integer NOT NULL CHECK (source_bytes >= 0),
    PRIMARY KEY (branch_id, seq, position)
);

CREATE INDEX conversation_branch_items_lookup
    ON conversation_branch_items (item_id, branch_id);
