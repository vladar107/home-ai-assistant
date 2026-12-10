-- The Research run's private notes, one row per principal, which each run reads and replaces.
-- outside marks notes written after the run read text someone else wrote, and private notes
-- written after it read private content; each stays set while the notes do, so a later run cannot
-- launder copied text, and goes with the row.
CREATE TABLE research_notes (
    principal_id TEXT PRIMARY KEY NOT NULL,
    notes TEXT NOT NULL
        CHECK (length(notes) BETWEEN 1 AND 4000),
    outside INTEGER NOT NULL DEFAULT 0
        CHECK (outside IN (0, 1)),
    private INTEGER NOT NULL DEFAULT 0
        CHECK (private IN (0, 1)),
    updated_at TEXT NOT NULL,
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;

-- Each find the Research run sent, kept for its cap and for the user's reaction, which the next
-- runs read. id is the run's, and so its job report's. reaction_class is empty without a reaction,
-- and reacted_at is set only with one. The run prunes finds older than 90 days.
CREATE TABLE research_finds (
    principal_id TEXT NOT NULL,
    id TEXT NOT NULL
        CHECK (length(id) = 16),
    text TEXT NOT NULL
        CHECK (length(text) BETWEEN 1 AND 1500),
    outside INTEGER NOT NULL DEFAULT 0
        CHECK (outside IN (0, 1)),
    private INTEGER NOT NULL DEFAULT 0
        CHECK (private IN (0, 1)),
    sent_at TEXT NOT NULL,
    reaction_class TEXT NOT NULL DEFAULT ''
        CHECK (reaction_class IN ('', 'positive', 'negative')),
    reaction_emoji TEXT NOT NULL DEFAULT ''
        CHECK (length(reaction_emoji) <= 32),
    reacted_at TEXT,
    CHECK ((reaction_class = '') = (reacted_at IS NULL)),
    PRIMARY KEY (principal_id, id),
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;

CREATE INDEX research_finds_sent_idx
    ON research_finds (principal_id, sent_at);
