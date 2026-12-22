package routes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/transit"
)

type Repository interface {
	CreateRoute(ctx context.Context, route Route, limit int) (bool, error)
	ListRoutes(ctx context.Context, principalID string) ([]Route, error)
	LoadRoute(ctx context.Context, principalID, routeID string) (Route, bool, error)
	UpdateRoute(ctx context.Context, route Route, expectedUpdatedAt time.Time) (bool, error)
	DeleteRoute(ctx context.Context, principalID, routeID string) (bool, error)
	DeleteUnchangedRoute(ctx context.Context, principalID, routeID string, updatedAt time.Time) (bool, error)
}

type Proposer interface {
	Propose(context.Context, string, approval.Proposal) (approval.Record, error)
	Act(context.Context, string, approval.Proposal) (string, error)
}

type Config struct {
	Location *time.Location
	// Trains and Buses check train and bus legs; nil leaves that kind of leg out.
	Trains transit.Departures
	Buses  transit.Departures
	Now    func() time.Time
}

type Service struct {
	repository Repository
	proposer   Proposer
	trains     transit.Departures
	buses      transit.Departures
	location   *time.Location
	now        func() time.Time
	logger     *slog.Logger
}

// A nil proposer leaves out the tools that save, change, and remove routes; /jobs still deletes
// them.
func NewService(cfg Config, repository Repository, proposer Proposer, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("routes repository is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("routes logger is required")
	}
	if cfg.Location == nil {
		return nil, fmt.Errorf("routes location is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		repository: repository,
		proposer:   proposer,
		trains:     cfg.Trains,
		buses:      cfg.Buses,
		location:   cfg.Location,
		now:        now,
		logger:     logger,
	}, nil
}

func (s *Service) Routes(ctx context.Context, principalID string) ([]Route, error) {
	return s.repository.ListRoutes(ctx, principalID)
}

func (s *Service) Delete(ctx context.Context, principalID, routeID string) (bool, error) {
	deleted, err := s.repository.DeleteRoute(ctx, principalID, routeID)
	if err == nil && deleted {
		s.logger.InfoContext(ctx, "route.deleted", "principal_id", principalID, "route_id", routeID)
	}
	return deleted, err
}

func (s *Service) Find(ctx context.Context, principalID, name string) (Route, error) {
	route, refusal, err := s.named(ctx, principalID, name)
	if err != nil {
		return Route{}, err
	}
	if refusal != "" {
		return Route{}, &SelectionError{Text: refusal}
	}
	return route, nil
}

type SelectionError struct {
	Text string
}

func (e *SelectionError) Error() string { return e.Text }

type Verdict int

const (
	VerdictNoTarget Verdict = iota
	VerdictMet
	VerdictMissed
	VerdictUnknown
)

// Start and End are zero where they cannot be worked out.
type LegResult struct {
	Leg Leg
	// The leg's fixed departures come first; alternatives follow only when none of those can be
	// taken.
	Departures []transit.Departure
	// Indexes Departures, or is -1 when the route uses none.
	Taken      int
	Start, End time.Time
	Failed     bool
	Disabled   bool
	// Replies copy this phrase word for word.
	Status string
	// Empty unless the leg continues on an alternative.
	SavedStatus string
	Replace     []Replacement
	Note        string
}

type Replacement struct {
	Planned time.Time
	// Checked reports that the alternatives asked cover Planned; Nearest is set only when Found.
	Checked bool
	Nearest transit.Departure
	Found   bool
}

func (l LegResult) Unusable() bool { return l.Status == statusNoUsable || l.Status == statusMissed }

func (l LegResult) SavedUnusable() bool { return l.Unusable() || l.SavedStatus != "" }

func (l LegResult) Saved() []transit.Departure {
	end := len(l.Departures)
	for end > 0 && l.Departures[end-1].Alternative {
		end--
	}
	return l.Departures[:end]
}

type Result struct {
	Route Route
	// Date is local midnight of the day checked.
	Date time.Time
	Legs []LegResult
	// Zero when unknown.
	Leave, Arrival time.Time
	// Zero when the route has no arrival target.
	Target  time.Time
	Verdict Verdict
	Reason  string
	// Leg numbers are 1-based.
	FailedLegs []int
}

const (
	statusAsStated   = "as stated"
	statusNotChecked = "not checked"
	statusFailed     = "check failed"
	statusNoUsable   = "no usable departure"
	statusMissed     = "connection missed"

	maximumAlternatives = 3
)

// date is taken as the calendar day it has in its own zone, and a zero date means today. No buffer
// is added between legs.
func (s *Service) Check(ctx context.Context, principalID, name string, date time.Time) (Result, error) {
	return s.checkRoute(ctx, principalID, name, date, true)
}

// Naming the nearest real departure costs a trip plan on each check, too much for a watch that
// checks every few minutes.
func (s *Service) CheckForWatch(ctx context.Context, principalID, name string, date time.Time) (Result, error) {
	return s.checkRoute(ctx, principalID, name, date, false)
}

func (s *Service) checkRoute(ctx context.Context, principalID, name string, date time.Time, replacements bool) (Result, error) {
	if date.IsZero() {
		date = s.now().In(s.location)
	}
	day := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, s.location)
	route, err := s.choose(ctx, principalID, name, day)
	if err != nil {
		return Result{}, err
	}
	result := Result{Route: route, Date: day}
	if route.ArriveBy != "" {
		if clock, err := transit.ParseClock(route.ArriveBy); err == nil {
			result.Target = clock.On(day, s.location)
		}
	}
	var ready time.Time
	leadMinutes := 0
	for index, leg := range route.Legs {
		item := LegResult{Leg: leg, Taken: -1}
		if leg.Mode == ModeWalk || leg.Mode == ModeBike {
			item.Status = statusAsStated
			if result.Reason == "" && !ready.IsZero() {
				item.Start, item.End = ready, ready.Add(time.Duration(leg.Minutes)*time.Minute)
				ready = item.End
			} else if result.Reason == "" {
				leadMinutes += leg.Minutes
			}
			result.Legs = append(result.Legs, item)
			continue
		}
		if item.Departures, item.Disabled, item.Note, err = s.checkLeg(ctx, principalID, leg, day); err != nil {
			return Result{}, err
		}
		for _, departure := range item.Departures {
			item.Failed = item.Failed || departure.Status == transit.StatusCheckFailed
		}
		if item.Failed {
			result.FailedLegs = append(result.FailedLegs, index+1)
		}
		broken := result.Reason != ""
		if broken {
			ready = time.Time{}
		}
		item.Taken, item.Status = take(item.Departures, ready)
		if len(item.Departures) == 0 {
			item.Status = statusNotChecked
		}
		if leg.Mode == ModeTrain {
			if err := s.alternatives(ctx, principalID, &item, ready, replacements); err != nil {
				return Result{}, err
			}
		}
		if broken {
			result.Legs = append(result.Legs, item)
			continue
		}
		if item.Taken < 0 {
			result.Reason = fmt.Sprintf("leg %d: %s", index+1, item.Status)
			if len(item.Departures) == 0 {
				result.Reason = fmt.Sprintf("leg %d has no fixed departures saved", index+1)
			}
			result.Legs = append(result.Legs, item)
			continue
		}
		taken := item.Departures[item.Taken]
		item.Start = leaves(taken)
		switch {
		case leg.Mode == ModeTrain:
			item.End = taken.ActualArrival
			if item.End.IsZero() {
				item.End = taken.PlannedArrival
			}
		case leg.Minutes > 0:
			item.End = item.Start.Add(time.Duration(leg.Minutes) * time.Minute)
		}
		if item.End.IsZero() {
			result.Reason = fmt.Sprintf("leg %d has no arrival time", index+1)
			if leg.Mode == ModeBus {
				result.Reason = fmt.Sprintf("leg %d has no ride time saved", index+1)
			}
		}
		if result.Leave.IsZero() {
			result.Leave = item.Start.Add(-time.Duration(leadMinutes) * time.Minute)
			at := result.Leave
			for lead := range result.Legs {
				result.Legs[lead].Start = at
				at = at.Add(time.Duration(result.Legs[lead].Leg.Minutes) * time.Minute)
				result.Legs[lead].End = at
			}
		}
		ready = item.End
		result.Legs = append(result.Legs, item)
	}
	if result.Reason == "" {
		result.Arrival = ready
	}
	switch {
	case result.Target.IsZero():
		result.Verdict = VerdictNoTarget
	case result.Arrival.IsZero():
		result.Verdict = VerdictUnknown
	case result.Arrival.After(result.Target):
		result.Verdict = VerdictMissed
	default:
		result.Verdict = VerdictMet
	}
	return result, nil
}

func (s *Service) choose(ctx context.Context, principalID, name string, day time.Time) (Route, error) {
	routes, err := s.repository.ListRoutes(ctx, principalID)
	if err != nil {
		return Route{}, err
	}
	if len(routes) == 0 {
		return Route{}, &SelectionError{Text: "The user has no saved routes."}
	}
	if strings.TrimSpace(name) != "" {
		if route, found := byName(routes, name); found {
			return route, nil
		}
		return Route{}, &SelectionError{Text: fmt.Sprintf("No route is called %q. The user's routes: %s.", strings.TrimSpace(name), listNames(routes))}
	}
	var matching []Route
	for _, route := range routes {
		if route.AppliesOn(day.Weekday()) {
			matching = append(matching, route)
		}
	}
	switch len(matching) {
	case 1:
		return matching[0], nil
	case 0:
		return Route{}, &SelectionError{Text: fmt.Sprintf("No route applies on %s. The user's routes: %s. Name one.", day.Format("Monday"), listNames(routes))}
	default:
		return Route{}, &SelectionError{Text: fmt.Sprintf("Several routes apply on %s: %s. Name one.", day.Format("Monday"), listNames(matching))}
	}
}

func byName(routes []Route, name string) (Route, bool) {
	wanted := strings.Join(strings.Fields(name), " ")
	for _, route := range routes {
		if strings.EqualFold(route.Name, wanted) {
			return route, true
		}
	}
	return Route{}, false
}

func listNames(routes []Route) string {
	names := make([]string, 0, len(routes))
	for _, route := range routes {
		names = append(names, fmt.Sprintf("%q (%s)", route.Name, route.DescribeDays()))
	}
	return strings.Join(names, ", ")
}

// A service that is off or refuses the leg makes each departure a failed check, so the other legs
// still answer.
func (s *Service) checkLeg(ctx context.Context, principalID string, leg Leg, day time.Time) ([]transit.Departure, bool, string, error) {
	if len(leg.Departures) == 0 {
		return nil, false, "No fixed departures are saved for this leg.", nil
	}
	clocks := make([]transit.Clock, 0, len(leg.Departures))
	for _, value := range leg.Departures {
		clock, err := transit.ParseClock(value)
		if err != nil {
			return nil, false, "", err
		}
		clocks = append(clocks, clock)
	}
	var departures []transit.Departure
	var err error
	unavailable, disabled := "", false
	from, to := leg.From, leg.To
	switch {
	case leg.Mode == ModeTrain && s.trains != nil:
		departures, err = s.trains.CheckDepartures(ctx, principalID, transit.DepartureQuery{From: leg.From, To: leg.To, Via: leg.Via, Date: day, Times: clocks})
	case leg.Mode == ModeTrain:
		unavailable = "Train information is not set up."
	case s.buses != nil:
		from, to = leg.Stop, ""
		departures, err = s.buses.CheckDepartures(ctx, principalID, transit.DepartureQuery{From: leg.Stop, Line: leg.Line, Towards: leg.Towards, Date: day, Times: clocks})
	default:
		from, to = leg.Stop, ""
		unavailable = "Bus information is not set up."
	}
	var refusal *transit.RefusalError
	switch {
	case errors.As(err, &refusal):
		unavailable, disabled = refusal.Text, refusal.Disabled
	case err != nil:
		return nil, false, "", err
	}
	if unavailable == "" {
		return departures, false, "", nil
	}
	failed := make([]transit.Departure, 0, len(clocks))
	for _, clock := range clocks {
		failed = append(failed, transit.Departure{Planned: clock.On(day, s.location), From: from, To: to, Status: transit.StatusCheckFailed, Note: unavailable})
	}
	return failed, disabled, "", nil
}

func (s *Service) alternatives(ctx context.Context, principalID string, item *LegResult, ready time.Time, replacements bool) error {
	planner, ok := s.trains.(transit.Alternatives)
	if !ok {
		return nil
	}
	unusable := item.Taken < 0 && (item.Status == statusNoUsable || item.Status == statusMissed)
	var missing []time.Time
	for _, departure := range item.Departures {
		if departure.Status == transit.StatusNotInTimetable {
			missing = append(missing, departure.Planned)
		}
	}
	if !unusable && (len(missing) == 0 || !replacements) {
		return nil
	}
	at := ready
	switch {
	case !unusable:
		at = missing[0]
	case at.IsZero():
		at = item.Departures[0].Planned
	}
	found, err := planner.Alternatives(ctx, principalID, transit.AlternativeQuery{From: item.Leg.From, To: item.Leg.To, Via: item.Leg.Via, At: at, Limit: maximumAlternatives})
	var refusal *transit.RefusalError
	switch {
	case errors.As(err, &refusal):
		found = nil
		if unusable {
			item.Note = "No alternative could be planned: " + refusal.Text
		}
	case err != nil:
		return err
	case unusable && len(found) == 0:
		item.Note = fmt.Sprintf("No alternative train is planned from %s.", at.In(s.location).Format("15:04"))
	}
	for _, planned := range missing {
		// Alternatives start at at, so one before it has no nearest real departure among them.
		replacement := Replacement{Planned: planned, Checked: refusal == nil && !planned.Before(at)}
		if replacement.Checked {
			for _, alternative := range found {
				if !alternative.Planned.Before(planned) {
					replacement.Nearest, replacement.Found = alternative, true
					break
				}
			}
		}
		item.Replace = append(item.Replace, replacement)
	}
	if !unusable || len(found) == 0 {
		return nil
	}
	saved := item.Status
	item.Departures = append(item.Departures, found...)
	if item.Taken, item.Status = take(item.Departures, ready); item.Taken >= 0 {
		item.SavedStatus = saved
	} else {
		item.Status = saved
	}
	return nil
}

func take(departures []transit.Departure, ready time.Time) (int, string) {
	usable, failed := 0, 0
	for index, departure := range departures {
		switch departure.Status {
		case transit.StatusOnTime, transit.StatusDelayed, transit.StatusChangedPlatform:
			usable++
			if ready.IsZero() || !leaves(departure).Before(ready) {
				return index, departure.StatusText()
			}
		case transit.StatusCheckFailed:
			failed++
		}
	}
	switch {
	case len(departures) > 0 && failed == len(departures):
		return -1, statusFailed
	case usable > 0:
		return -1, statusMissed
	default:
		return -1, statusNoUsable
	}
}

func leaves(departure transit.Departure) time.Time {
	if !departure.ActualDeparture.IsZero() {
		return departure.ActualDeparture
	}
	return departure.Planned
}
