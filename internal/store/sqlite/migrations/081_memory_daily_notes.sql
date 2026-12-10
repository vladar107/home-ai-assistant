-- The daily notes run's record of each local day's conversations, one row per principal and day,
-- which chat turns, the notes tool, and the Research run read. An empty note marks a day the run
-- processed and found nothing worth keeping, so it is not tried again. left_out is how many
-- assistant replies were left out of the run's input because outside or private content came
-- before them. Turning daily notes off keeps the rows; Forget everything deletes them, and the run
-- prunes rows older than a year.
CREATE TABLE memory_daily_notes (
    principal_id TEXT NOT NULL,
    day TEXT NOT NULL
        CHECK (day GLOB '[0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]'),
    note TEXT NOT NULL
        CHECK (length(note) <= 1200),
    left_out INTEGER NOT NULL DEFAULT 0
        CHECK (left_out >= 0),
    created_at TEXT NOT NULL,
    PRIMARY KEY (principal_id, day),
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;

CREATE INDEX memory_daily_notes_day_idx
    ON memory_daily_notes (day);

-- The earliest time the principal's daily notes may cover: set when they choose Forget everything,
-- so the run does not rebuild the forgotten notes from the session files, and when they turn memory
-- back on, so nothing said while it was off reaches a note. It is kept apart from memory_settings,
-- whose row would otherwise read as switches the user chose. Nothing exports it: a restore
-- elsewhere has no session files to protect.
CREATE TABLE memory_daily_floor (
    principal_id TEXT PRIMARY KEY NOT NULL,
    since TEXT NOT NULL,
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;
