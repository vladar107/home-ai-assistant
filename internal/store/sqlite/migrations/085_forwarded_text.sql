-- Text the user forwarded from someone else, kept apart from the user's own words in message
-- (plan 0209). It is cleared together with message. A request waiting from before holds it in message.
ALTER TABLE conversation_requests ADD COLUMN forwarded_text TEXT NOT NULL DEFAULT ''
    CHECK (length(forwarded_text) <= 16384);
UPDATE conversation_requests SET forwarded_text = message, message = ''
    WHERE forwarded = 1 AND state IN ('queued', 'running');
