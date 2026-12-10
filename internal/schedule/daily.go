package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	DailyNotesName = "Daily notes"
	// DailyNotesCron is 03:00 in the job's zone, once the previous day is over.
	DailyNotesCron = "0 3 * * *"
	// DailyNotesType is the job type of the daily notes run, whose handler lives in the memory
	// package.
	DailyNotesType = "memory.daily"
)

// DailyNotesJobID is the principal's daily notes job ID, so the job is found and created once
// however often the switch is pressed.
func DailyNotesJobID(principalID string) string {
	sum := sha256.Sum256([]byte("daily-notes\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
