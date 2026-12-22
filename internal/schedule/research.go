package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	ResearchName = "Research"
	// After Loose ends and Heads-up, so their reports of the day are there to read.
	ResearchCron = "0 10 * * *"
	ResearchType = "research.run"
)

// Derived from the principal, so the job is created once however often the switch is pressed.
func ResearchJobID(principalID string) string {
	sum := sha256.Sum256([]byte("research\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
