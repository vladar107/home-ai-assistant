package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

const (
	InboxName = "Inbox intake"
	// Hourly is the scan type's own minimum interval.
	InboxCron = "0 8-22 * * *"
	// The schedule inbox jobs were created with before.
	legacyInboxCron = "0 8-22/3 * * *"
	InboxScanType   = "intake.scan"
)

const inboxNotesLabel = "Notes (the user's preferences; how Inbox intake checks mail is built in)"

// Derived from the principal, so the job is created once however often the switch is pressed.
func InboxJobID(principalID string) string {
	sum := sha256.Sum256([]byte("inbox-intake\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}

func (s *Service) MigrateInbox(ctx context.Context) error {
	return s.moveBuiltInJobs(ctx, "inbox", []string{legacyInboxCron}, InboxCron, InboxJobID)
}
