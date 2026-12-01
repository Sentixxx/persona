CREATE TABLE task_links (
    id               TEXT PRIMARY KEY,
    task_id          TEXT NOT NULL REFERENCES todos(id) ON DELETE CASCADE,
    kind             TEXT NOT NULL CHECK (kind <> ''),
    external_ref     TEXT NOT NULL,
    source_extension TEXT NOT NULL DEFAULT '',
    role             TEXT NOT NULL DEFAULT 'reference' CHECK (role IN ('delivery', 'reference', 'context')),
    -- Delivery producers define their state values. Acceptance state belongs to delivery links.
    delivery_state   TEXT NOT NULL DEFAULT '' CHECK (role = 'delivery' OR delivery_state = ''),
    label            TEXT NOT NULL DEFAULT '',
    url              TEXT NOT NULL DEFAULT '',
    -- opaque: the source of each link kind owns the metadata shape.
    meta_json        JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL,
    updated_at       TIMESTAMPTZ NOT NULL,
    UNIQUE (task_id, kind, external_ref)
);

CREATE INDEX idx_task_links_reverse ON task_links (kind, external_ref);
