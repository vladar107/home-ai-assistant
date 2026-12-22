package location

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaximumPlacesPerPrincipal = 20
	MinimumRadius             = 50
	MaximumRadius             = 2000
	DefaultRadius             = 150
	maximumPlaceNameRunes     = 40

	EdgeArrive = "arrive"
	EdgeLeave  = "leave"

	PresenceInside  = "inside"
	PresenceOutside = "outside"

	confirmFixes = 2
	confirmAfter = 2 * time.Minute
	// Between inside and this distance the previous state is kept.
	outsideFactor = 1.5
	earthRadius   = 6371000.0
)

var (
	ErrTooManyPlaces  = errors.New("the principal already has the maximum number of places")
	ErrPlaceNameTaken = errors.New("another place already has that name")
	ErrPlaceGone      = errors.New("that place no longer exists")
)

// Coordinates are private: they are stored and compared, never logged.
type Place struct {
	ID          string
	PrincipalID string
	Name        string
	Latitude    float64
	Longitude   float64
	RadiusM     int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// A place without a presence is unknown.
type Presence struct {
	PrincipalID    string
	PlaceID        string
	State          string
	Candidate      string
	CandidateSince time.Time
	CandidateFixes int
	LiveMessageID  int64
	UpdatedAt      time.Time
}

type PlaceEvent struct {
	PrincipalID string
	PlaceID     string
	PlaceName   string
	Edge        string
	At          time.Time
}

type PlaceListener interface {
	PlaceEvent(ctx context.Context, event PlaceEvent)
}

type PlaceDependents interface {
	PlaceDependents(ctx context.Context, principalID, placeID string) ([]string, error)
}

// A deleted place is kept, unseen, while it can be undone, so its point is never copied elsewhere
// to restore it.
type PlaceRepository interface {
	// A place whose ID exists is left alone and reported as not created.
	CreatePlace(ctx context.Context, place Place, limit int) (bool, error)
	ListPlaces(ctx context.Context, principalID string) ([]Place, error)
	LoadPlace(ctx context.Context, principalID, placeID string) (Place, bool, error)
	UpdatePlace(ctx context.Context, place Place, expectedUpdatedAt time.Time) (bool, error)
	DeletePlace(ctx context.Context, principalID, placeID string, updatedAt, now time.Time) (bool, error)
	RestorePlace(ctx context.Context, principalID, placeID string, deletedAt time.Time, limit int) (bool, error)
	PurgePlaces(ctx context.Context, before time.Time) error
	ListPresence(ctx context.Context, principalID string) ([]Presence, error)
	SavePresence(ctx context.Context, presence Presence) error
	// Zero liveMessageID forgets all of the principal's presence.
	ResetPresence(ctx context.Context, principalID string, liveMessageID int64) error
}

func NameKey(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func normalizePlaceName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maximumPlaceNameRunes || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("a place's name must be a single line of 1 to %d characters", maximumPlaceNameRunes)
	}
	return name, nil
}

func checkRadius(radius int) error {
	if radius < MinimumRadius || radius > MaximumRadius {
		return fmt.Errorf("radius_m must be between %d and %d metres", MinimumRadius, MaximumRadius)
	}
	return nil
}

func distance(latitude1, longitude1, latitude2, longitude2 float64) float64 {
	toRadians := func(degrees float64) float64 { return degrees * math.Pi / 180 }
	phi1, phi2 := toRadians(latitude1), toRadians(latitude2)
	deltaPhi, deltaLambda := toRadians(latitude2-latitude1), toRadians(longitude2-longitude1)
	a := math.Sin(deltaPhi/2)*math.Sin(deltaPhi/2) + math.Cos(phi1)*math.Cos(phi2)*math.Sin(deltaLambda/2)*math.Sin(deltaLambda/2)
	return 2 * earthRadius * math.Asin(math.Min(1, math.Sqrt(a)))
}

// A fix without its accuracy never tells.
func classify(place Place, fix Fix) string {
	if fix.Accuracy <= 0 {
		return ""
	}
	radius := float64(place.RadiusM)
	away := distance(place.Latitude, place.Longitude, fix.Latitude, fix.Longitude)
	switch {
	case away <= radius && fix.Accuracy <= radius:
		return PresenceInside
	case away > outsideFactor*radius+fix.Accuracy:
		return PresenceOutside
	}
	return ""
}

// An unknown presence, or one another live share left, is set by the first fix that tells, without
// an edge. A fix that cannot tell neither confirms nor contradicts a change.
func step(place Place, current Presence, known bool, fix Fix) (Presence, bool, string) {
	seen := classify(place, fix)
	if !known || current.LiveMessageID != fix.LiveMessageID {
		if seen == "" {
			return Presence{}, false, ""
		}
		return Presence{PrincipalID: fix.PrincipalID, PlaceID: place.ID, State: seen, LiveMessageID: fix.LiveMessageID, UpdatedAt: fix.UpdatedAt}, true, ""
	}
	next := current
	next.UpdatedAt = fix.UpdatedAt
	switch {
	case seen == current.State:
		next.Candidate, next.CandidateSince, next.CandidateFixes = "", time.Time{}, 0
		return next, true, ""
	case seen == "" && current.Candidate == "":
		return current, false, ""
	case seen != "" && seen != current.Candidate:
		next.Candidate, next.CandidateSince, next.CandidateFixes = seen, fix.UpdatedAt, 1
	case seen != "":
		next.CandidateFixes++
	}
	if next.CandidateFixes >= confirmFixes || !fix.UpdatedAt.Before(next.CandidateSince.Add(confirmAfter)) {
		return commit(next, fix.UpdatedAt)
	}
	return next, true, ""
}

// A share may send no further fix, such as from a phone left still on arrival, so a change no fix
// contradicted is confirmed by time.
func settle(current Presence, now time.Time) (Presence, string) {
	if current.Candidate == "" || now.Before(current.CandidateSince.Add(confirmAfter)) {
		return current, ""
	}
	next, _, edge := commit(current, now)
	return next, edge
}

func commit(presence Presence, at time.Time) (Presence, bool, string) {
	edge := EdgeLeave
	if presence.Candidate == PresenceInside {
		edge = EdgeArrive
	}
	presence.State, presence.Candidate, presence.CandidateSince, presence.CandidateFixes, presence.UpdatedAt = presence.Candidate, "", time.Time{}, 0, at
	return presence, true, edge
}
