-- Set when a job or watch was created or changed at once after its conversation read outside
-- content (plan 0187). Its runs then start as external and its instructions are never trusted text;
-- no later edit clears it, only an Undo that restores the row as it was.
-- A conversation's suspicious_at is set when the screener flagged content it read; like its
-- external_at it lasts until /new, and acting after outside content then always proposes.
ALTER TABLE scheduled_jobs ADD COLUMN outside_at TEXT;

ALTER TABLE watches ADD COLUMN outside_at TEXT;

ALTER TABLE conversation_sessions ADD COLUMN suspicious_at TEXT;
