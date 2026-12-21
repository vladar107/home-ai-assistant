-- The check for trip news no longer reads the calendar (plan 0195). Its snapshot held the titles
-- and places of the owner's events, so both columns are emptied; they stay, at their defaults,
-- since rebuilding the table to drop them buys nothing.
UPDATE trip_update_states SET calendar_snapshot = '[]', missing = '[]';
