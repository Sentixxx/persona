ALTER TABLE session_tree_launches
    ADD COLUMN resume boolean NOT NULL DEFAULT false;

-- Old hibernation rows may still have a live process. Keep their capacity
-- reserved until the node confirms whether the process is present.
UPDATE session_tree_nodes SET hibernating = true
    WHERE hibernated AND NOT hibernating AND depth > 0 AND resume_handle <> '' AND kind <> 'project';

-- Pending prompts on the old protocol did not necessarily request a reply marker.
UPDATE session_tree_nodes SET handover_pending = false
    WHERE handover_pending AND NOT hibernated;
