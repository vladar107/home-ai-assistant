package trip

import (
	"context"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/localtime"
)

// Reads the repository alone, so the scheduler and the watches can ask without the trip service.
type Travel struct {
	repository Repository
}

func NewTravel(repository Repository) Travel { return Travel{repository: repository} }

// The trip's end is not included.
func (t Travel) Traveling(ctx context.Context, principalID string, at time.Time) (bool, error) {
	active, err := t.repository.ListActiveTrips(ctx, principalID, at)
	return len(active) > 0, err
}

// Needs only the repository and the clock, not the trip service with its reminders and tabs.
type Reader struct {
	repository Repository
	now        func() time.Time
}

func NewReader(repository Repository, now func() time.Time) Reader {
	if now == nil {
		now = time.Now
	}
	return Reader{repository: repository, now: now}
}

func (r Reader) Now() time.Time { return r.now() }

func (r Reader) Trip(ctx context.Context, principalID, id string) (Trip, bool, error) {
	return r.repository.LoadTrip(ctx, principalID, id)
}

// Zero forgets the message.
func (r Reader) SetSummaryMessage(ctx context.Context, principalID, id string, messageID int64) error {
	return r.repository.SetTripSummary(ctx, principalID, id, messageID)
}

func (r Reader) TurnLine(ctx context.Context, principalID string) (string, error) {
	planned, err := r.repository.ListTrips(ctx, principalID, StatusPlanned)
	if err != nil {
		return "", err
	}
	now := r.now()
	var next *Trip
	for index := range planned {
		trip := planned[index]
		if trip.Active(now) {
			location := localtime.SavedZone(trip.Zone)
			return fmt.Sprintf("User is traveling: %q, destination %q, %s to %s (%s); local time there is %s.",
				trip.Title, trip.Destination, trip.StartsAt.In(location).Format("Mon 2006-01-02"),
				trip.EndLabel(turnDateLayout, turnDateLayout), location, now.In(location).Format("Mon 2006-01-02 15:04")), nil
		}
		if trip.StartsAt.After(now) && trip.StartsAt.Sub(now) <= turnLineHorizon && (next == nil || trip.StartsAt.Before(next.StartsAt)) {
			next = &planned[index]
		}
	}
	if next == nil {
		return "", nil
	}
	location := localtime.SavedZone(next.Zone)
	return fmt.Sprintf("User's next trip: %q, destination %q, %s to %s (%s).",
		next.Title, next.Destination, next.StartsAt.In(location).Format("Mon 2006-01-02"),
		next.EndLabel(turnDateLayout, turnDateLayout), location), nil
}
