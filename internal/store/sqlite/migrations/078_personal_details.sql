-- Each principal's own email address, phone number and postal address, saved in /settings (plan
-- 0184): an email lowercased, a phone as + and digits, an address as typed. One row per kind.
CREATE TABLE personal_details (
    principal_id TEXT NOT NULL,
    kind TEXT NOT NULL
        CHECK (kind IN ('email', 'phone', 'address')),
    value TEXT NOT NULL
        CHECK (length(value) BETWEEN 1 AND 2000),
    updated_at TEXT NOT NULL,
    PRIMARY KEY (principal_id, kind),
    FOREIGN KEY (principal_id) REFERENCES principals (id)
        ON UPDATE CASCADE ON DELETE CASCADE
) STRICT;
