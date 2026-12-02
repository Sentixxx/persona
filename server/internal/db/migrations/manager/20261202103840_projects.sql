CREATE TABLE projects (
    id          TEXT PRIMARY KEY,
    definition  JSONB NOT NULL,
    revision    BIGINT NOT NULL CHECK (revision > 0),
    created_at  TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL
);

CREATE TABLE project_assignments (
    subject_kind TEXT NOT NULL CHECK (subject_kind IN ('session', 'todo', 'inbox_item')),
    subject_id   TEXT NOT NULL CHECK (octet_length(subject_id) BETWEEN 1 AND 1024),
    project_id   TEXT REFERENCES projects(id),
    state        TEXT NOT NULL CHECK (state IN ('assigned', 'suggested', 'unassigned', 'held_out')),
    source       TEXT NOT NULL CHECK (source IN ('user', 'todo_link', 'parent_inherit', 'explicit_binding', 'rule', 'model', 'import')),
    locked       BOOLEAN NOT NULL,
    confidence   DOUBLE PRECISION NOT NULL CHECK (confidence BETWEEN 0 AND 1),
    reason       TEXT NOT NULL DEFAULT '',
    updated_at   TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (subject_kind, subject_id),
    CHECK ((project_id IS NOT NULL) = (state IN ('assigned', 'suggested'))),
    CHECK (state <> 'held_out' OR locked),
    CHECK ((NOT locked OR source IN ('user', 'import')) AND (source <> 'user' OR locked))
);

CREATE INDEX project_assignments_members ON project_assignments (project_id, state, subject_kind COLLATE "C", subject_id COLLATE "C");
CREATE INDEX project_assignments_unsorted ON project_assignments (subject_kind COLLATE "C", subject_id COLLATE "C")
    WHERE state IN ('suggested', 'unassigned');

CREATE TABLE project_assignment_events (
    id           BIGSERIAL PRIMARY KEY,
    subject_kind TEXT NOT NULL,
    subject_id   TEXT NOT NULL,
    from_project TEXT NOT NULL,
    to_project   TEXT NOT NULL,
    state        TEXT NOT NULL,
    source       TEXT NOT NULL,
    actor        TEXT NOT NULL,
    reason       TEXT NOT NULL,
    at           TIMESTAMPTZ NOT NULL
);
