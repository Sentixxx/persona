-- A machine a mesh member carries has an id the center's carrier assigns to its path. The binding records that path
-- (member hub and the member's own machine id), so an id reused for another computer starts a new generation and
-- no ownership or link of the previous one carries over. Roster machines keep the empty binding.
ALTER TABLE share_machine_authorities ADD COLUMN binding text NOT NULL DEFAULT '';
