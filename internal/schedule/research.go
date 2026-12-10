package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	ResearchName = "Research"
	// ResearchCron runs the job after Loose ends and Heads-up, so their reports of the day are there
	// to read.
	ResearchCron = "0 10 * * *"
	// ResearchType is the job type of the daily Research run, whose handler lives in the research
	// package.
	ResearchType = "research.run"
)

// ResearchJobID is the principal's Research job ID, so the job is found and created once however
// often the switch is pressed.
func ResearchJobID(principalID string) string {
	sum := sha256.Sum256([]byte("research\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
