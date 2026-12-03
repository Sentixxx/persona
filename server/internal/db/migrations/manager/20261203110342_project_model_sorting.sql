-- One record per subject bounds repeated model calls across worker restarts.
CREATE TABLE project_model_attempts (
    subject_kind text NOT NULL,
    subject_id text NOT NULL,
    revision text NOT NULL,
    versions text[] NOT NULL CHECK (cardinality(versions) BETWEEN 1 AND 2),
    PRIMARY KEY (subject_kind, subject_id)
);

CREATE TABLE project_model_calls (
    called_at timestamptz NOT NULL
);

CREATE INDEX project_model_calls_at ON project_model_calls (called_at);
CREATE INDEX project_owner_filing_events ON project_assignment_events (id DESC)
    WHERE source = 'user';
