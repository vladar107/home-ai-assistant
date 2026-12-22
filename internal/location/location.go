// Only the latest position is kept, and nothing about it may ever be logged.
package location

import (
	"context"
	"fmt"
	"math"
	"time"
)

type Source string

const (
	SourcePin   Source = "pin"
	SourceVenue Source = "venue"
	SourceLive  Source = "live"

	// MaximumAccuracy is Telegram's own bound on horizontal_accuracy, in metres.
	MaximumAccuracy = 1500
)

type Fix struct {
	PrincipalID   string
	Latitude      float64
	Longitude     float64
	Accuracy      float64
	Source        Source
	VenueTitle    string
	VenueAddress  string
	LiveMessageID int64
	// Zero for a share that runs until the user stops it.
	LiveUntil time.Time
	EndedAt   time.Time
	UpdatedAt time.Time
}

func (f Fix) Validate() error {
	if math.IsNaN(f.Latitude) || math.IsNaN(f.Longitude) || math.Abs(f.Latitude) > 90 || math.Abs(f.Longitude) > 180 {
		return fmt.Errorf("coordinates are out of range")
	}
	if math.IsNaN(f.Accuracy) || f.Accuracy < 0 || f.Accuracy > MaximumAccuracy {
		return fmt.Errorf("accuracy is out of range")
	}
	switch f.Source {
	case SourcePin, SourceVenue:
		if f.LiveMessageID != 0 {
			return fmt.Errorf("a %s has no live message", f.Source)
		}
	case SourceLive:
		if f.LiveMessageID <= 0 {
			return fmt.Errorf("a live location needs its message")
		}
	default:
		return fmt.Errorf("unknown source %q", f.Source)
	}
	if f.UpdatedAt.IsZero() {
		return fmt.Errorf("a position needs its time")
	}
	return nil
}

func (f Fix) Live(now time.Time) bool {
	return f.Source == SourceLive && f.EndedAt.IsZero() && (f.LiveUntil.IsZero() || now.Before(f.LiveUntil))
}

type Repository interface {
	PutLocation(context.Context, Fix) error
	// Nothing is stored when the principal forgot that message, when another share has replaced it,
	// or when the stored position is newer.
	MoveLiveLocation(context.Context, Fix) (bool, error)
	LoadLocation(ctx context.Context, principalID string) (Fix, bool, error)
	ListLocations(context.Context) ([]Fix, error)
	// Deletes only the position updated at updatedAt, so a prune cannot delete one that moved
	// meanwhile.
	DeleteLocation(ctx context.Context, principalID string, updatedAt time.Time) error
	// While the position follows a running live share, later edits of that message must be ignored
	// for good, even once another position came and went.
	ForgetLocation(ctx context.Context, principalID string, now time.Time) (bool, error)
	PlaceRepository
}
