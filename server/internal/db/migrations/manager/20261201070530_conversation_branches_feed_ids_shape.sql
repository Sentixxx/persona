-- Pin the shape of conversation_branches.feed_ids (#19388).
-- The column stores the branch's attributed assistant feed IDs as a JSON array
-- ([]proto.FeedID; the Go layer unmarshals into []proto.FeedID and queries it
-- with jsonb_array_length), with the default '[]'. The original CREATE TABLE
-- migration only set the jsonb type; this shape CHECK satisfies the repository
-- migration JSON guard and rejects an object or scalar written by mistake.
ALTER TABLE conversation_branches
    ADD CONSTRAINT conversation_branches_feed_ids_array_check
    CHECK (jsonb_typeof(feed_ids) = 'array');
