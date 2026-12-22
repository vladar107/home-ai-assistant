package schedule

import (
	"crypto/sha256"
	"encoding/hex"
)

const (
	TripsName    = "Trips"
	TripsCron    = "30 7 * * *"
	TripScanType = "trip.scan"
)

// Derived from the principal, so the job is created once however often the switch is pressed.
func TripsJobID(principalID string) string {
	sum := sha256.Sum256([]byte("trips\x00" + principalID))
	return hex.EncodeToString(sum[:8])
}
