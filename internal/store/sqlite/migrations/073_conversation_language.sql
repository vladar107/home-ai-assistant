-- The language a conversation is written in. language is the BCP-47 tag of the language the user
-- writes in, such as en, ru or nl, and fixed_language the last English or Russian it held, which
-- the conversation's fixed texts are written in. A conversation starts with both set to its user's
-- interface language; one started before these columns existed holds neither and reads that
-- interface language.
ALTER TABLE conversation_sessions ADD COLUMN language TEXT
    CHECK (language IS NULL OR length(language) BETWEEN 2 AND 35);
ALTER TABLE conversation_sessions ADD COLUMN fixed_language TEXT
    CHECK (fixed_language IS NULL OR fixed_language IN ('en', 'ru'));
