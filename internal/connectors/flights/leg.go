package flights

import "time"

type Role string

const (
	RoleDeparture Role = "Departure"
	RoleBoth      Role = "Both"
)

// The names are AeroDataBox's.
const (
	StatusUnknown           = "Unknown"
	StatusExpected          = "Expected"
	StatusEnRoute           = "EnRoute"
	StatusCheckIn           = "CheckIn"
	StatusBoarding          = "Boarding"
	StatusGateClosed        = "GateClosed"
	StatusDeparted          = "Departed"
	StatusDelayed           = "Delayed"
	StatusApproaching       = "Approaching"
	StatusArrived           = "Arrived"
	StatusCanceled          = "Canceled"
	StatusDiverted          = "Diverted"
	StatusCanceledUncertain = "CanceledUncertain"
)

const (
	CodeshareOperator = "operator"
	CodeshareMarketed = "codeshare"
	CodeshareUnknown  = "unknown"
)

type Airport struct {
	Code string
	Name string
	Zone string
}

func (a Airport) Location() *time.Location {
	if a.Zone != "" {
		if location, err := time.LoadLocation(a.Zone); err == nil {
			return location
		}
	}
	return time.UTC
}

func (a Airport) Label() string {
	switch {
	case a.Name == "":
		return a.Code
	case a.Code == "":
		return a.Name
	}
	return a.Name + " (" + a.Code + ")"
}

// Revised is the provider's announced time, Predicted its own estimate, and Runway the actual
// take-off or landing; a zero time is unknown.
type Movement struct {
	Airport   Airport
	Scheduled time.Time
	Revised   time.Time
	Predicted time.Time
	Runway    time.Time
	Gate      string
	Terminal  string
}

func (m Movement) Expected() time.Time {
	if !m.Revised.IsZero() {
		return m.Revised
	}
	return m.Predicted
}

func (m Movement) Delay() time.Duration {
	at := m.Runway
	if at.IsZero() {
		at = m.Expected()
	}
	if at.IsZero() || m.Scheduled.IsZero() || !at.After(m.Scheduled) {
		return 0
	}
	return at.Sub(m.Scheduled).Truncate(time.Minute)
}

// Live is false when the provider has only its schedule, so a delay cannot be seen.
type Leg struct {
	Designator string
	Codeshare  string
	Airline    string
	Departure  Movement
	Arrival    Movement
	Live       bool
	Status     string
}

func (l Leg) Departed() bool {
	switch l.Status {
	case StatusDeparted, StatusEnRoute, StatusApproaching, StatusArrived, StatusDiverted:
		return true
	}
	return !l.Departure.Runway.IsZero()
}
