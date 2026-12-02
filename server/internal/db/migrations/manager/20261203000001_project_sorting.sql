ALTER TABLE assistant_external_bindings DROP CONSTRAINT assistant_external_bindings_target_kind_check;
ALTER TABLE assistant_external_bindings ADD CHECK (target_kind IN ('direction', 'todo', 'project'));

ALTER TABLE project_assignments ADD COLUMN candidates text[] NOT NULL DEFAULT '{}';
ALTER TABLE project_assignments ADD CHECK (
    cardinality(candidates) = 0 OR (state = 'unassigned' AND NOT locked AND cardinality(candidates) >= 2)
);
ALTER TABLE project_assignment_events ADD COLUMN candidates text[] NOT NULL DEFAULT '{}';

CREATE TABLE project_import_removals (
    session_key text PRIMARY KEY,
    removed_at timestamptz NOT NULL
);

CREATE INDEX project_assignments_unlocked ON project_assignments (subject_kind COLLATE "C", subject_id COLLATE "C")
    WHERE NOT locked;
