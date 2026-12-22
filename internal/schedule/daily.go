package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	DailyNotesName = "Daily notes"
	// Runs once the previous day is over.
	DailyNotesCron = "0 3 * * *"
	DailyNotesType = "memory.daily"
)

// Derived from the principal, so the job is created once however often the switch is pressed.
func DailyNotesJobID(principalID string) string {
	sum := sha256.Sum256([]byte("daily-notes\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
