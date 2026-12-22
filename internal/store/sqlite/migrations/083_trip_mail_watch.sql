-- The watch for booking mail of trips near or under way (plan 0198): how far it has searched, and
-- the messages it looked at, as JSON. Kept beside the news check's state and deleted with the trip.
ALTER TABLE trip_update_states ADD COLUMN mail_watched_at TEXT;
ALTER TABLE trip_update_states ADD COLUMN mail_watched TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(mail_watched));
