package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	ReviewName = "Weekly review"
	ReviewCron = "0 18 * * 0"
	ReviewType = "memory.review"
)

// Derived from the principal, so the job is created once however often the switch is pressed.
func ReviewJobID(principalID string) string {
	sum := sha256.Sum256([]byte("weekly-review\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
