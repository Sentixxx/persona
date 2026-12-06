ALTER TABLE session_tree_nodes
    DROP CONSTRAINT IF EXISTS session_tree_nodes_state_check;

ALTER TABLE session_tree_nodes
    ADD CONSTRAINT session_tree_nodes_state_check
    CHECK (state = ANY (ARRAY[
        'active'::text,
        'waiting'::text,
        'retrying'::text,
        'in_review'::text,
        'needs_you'::text,
        'completed'::text,
        'failed'::text,
        'error'::text,
        'canceled'::text,
        'archived'::text
    ]));
