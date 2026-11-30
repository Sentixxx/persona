-- Track real user engagement on sessions separately from read receipts (seen_at),
-- so "Mark all as read" and /seen never pollute personal LRU ranking (#18803, #18806).
ALTER TABLE session_views
    ADD COLUMN IF NOT EXISTS last_opened_at timestamptz,
    ADD COLUMN IF NOT EXISTS last_user_msg_at timestamptz,
    ADD COLUMN IF NOT EXISTS open_ema double precision NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS session_views_last_opened
    ON session_views (last_opened_at)
    WHERE last_opened_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS session_views_last_user_msg
    ON session_views (last_user_msg_at)
    WHERE last_user_msg_at IS NOT NULL;
