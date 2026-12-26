-- The train a watch chose for the day's calendar event (plan 0206), and that event's start, which is
-- NULL while the day has no such event ahead.
ALTER TABLE watch_states ADD COLUMN departure TEXT;
ALTER TABLE watch_states ADD COLUMN event_start TEXT;
