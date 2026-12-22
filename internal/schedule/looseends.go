package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	LooseEndsName    = "Loose ends"
	LooseEndsCron    = "20 7 * * *"
	LooseEndScanType = "looseend.scan"
)

// Derived from the principal, so the job is created once however often the switch is pressed.
func LooseEndsJobID(principalID string) string {
	sum := sha256.Sum256([]byte("loose-ends\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
