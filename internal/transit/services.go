package transit

import (
	"context"
	"time"
)

type RefusalError struct {
	Text string
	// The refusal is about the service itself, such as it being off or failing, rather than about
	// the query.
	Unavailable bool
	// A Disabled refusal is also Unavailable.
	Disabled bool
}

func (e *RefusalError) Error() string { return e.Text }

// Each service reads only the fields it knows: a train service From, To, and Via; a bus service
// From, Line, and Towards.
type DepartureQuery struct {
	// A bus service reads empty as its home stop.
	From string
	To   string
	Via  string
	// Empty takes any line leaving at the planned minute.
	Line string
	// Part of the destination's name, for a stop the line serves both ways.
	Towards string
	// Only the calendar day counts, whatever its location.
	Date  time.Time
	Times []Clock
}

// role names the field in a refusal, such as "from"; a *RefusalError is told to the caller.
type Resolver interface {
	ResolvePlace(ctx context.Context, principalID, role, query string) (string, error)
}

// Each departure is checked exactly at its planned minute, never a nearby one. One that could not
// be checked comes back with StatusCheckFailed, so the others still answer; a *RefusalError refuses
// the whole query.
type Checker interface {
	CheckDepartures(ctx context.Context, principalID string, query DepartureQuery) ([]Departure, error)
}

type Departures interface {
	Resolver
	Checker
}

type AlternativeQuery struct {
	From  string
	To    string
	Via   string
	At    time.Time
	Limit int
}

// None of the trips is cancelled, and each comes back marked Alternative. A *RefusalError refuses
// the query as a whole.
type Alternatives interface {
	Alternatives(ctx context.Context, principalID string, query AlternativeQuery) ([]Departure, error)
}

type ArrivalQuery struct {
	From string
	To   string
	Via  string
	By   time.Time
}

// The trips planned to arrive by then at the latest, cancelled ones included, in the order they are
// planned to leave. A *RefusalError refuses the query as a whole.
type ArrivalPlanner interface {
	ArrivingBy(ctx context.Context, principalID string, query ArrivalQuery) ([]Departure, error)
}

type Level int

const (
	LevelOnTime Level = iota
	LevelSlower
	LevelDisrupted
)

type Cause int

const (
	CauseNone Cause = iota
	CauseDelay
	CauseLonger
	CauseCancelled
	CauseAlternative
	CauseMissedConnection
	CauseDisruption
	CauseNoTrip
)

// At's wall clock is read as Dutch local time, whatever its location.
type TripQuery struct {
	From     string
	To       string
	At       time.Time
	ArriveBy bool
}

// Times are in Dutch local time; an actual time is zero when there is no live time for it.
type TripStatus struct {
	Level     Level
	Cause     Cause
	From      string
	To        string
	Found     bool
	Cancelled bool

	PlannedDeparture time.Time
	ActualDeparture  time.Time
	PlannedArrival   time.Time
	ActualArrival    time.Time
	// The larger of the departure and arrival delays, never negative.
	DelayMinutes int
	// How much longer than planned the journey takes, never negative.
	ExtraMinutes int
	Transfers    int
	Reason       string
}

// A *RefusalError is told to the caller.
type Trips interface {
	Enabled(ctx context.Context, principalID string) (bool, error)
	TripStatus(ctx context.Context, principalID string, query TripQuery) (TripStatus, error)
}

// The text comes from the service: data to report on, never instructions.
type Disruption struct {
	ID string
	// calamity, disruption, or maintenance.
	Kind        string
	Title       string
	Situation   string
	Cause       string
	Advice      string
	Period      string
	ExpectedEnd string
	// The bounds of the entry, or of the timespan covering the moment; either may be zero.
	Start    time.Time
	End      time.Time
	Stations []AffectedStation
}

type AffectedStation struct {
	Code string
	Name string
}

// Calamities come first, then disruptions, then engineering works. An empty station asks about the
// whole network; a zero at means now.
type Disruptions interface {
	Resolver
	Disruptions(ctx context.Context, principalID, station string, at time.Time) ([]Disruption, error)
}
