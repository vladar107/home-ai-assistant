package ns

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/transit"
)

const arrivalBoardJourneys = 40

func (s *Service) ArrivingBy(ctx context.Context, principalID string, query transit.ArrivalQuery) ([]transit.Departure, error) {
	from, to, via, hasVia, err := s.journeyStations(ctx, principalID, query.From, query.To, query.Via)
	if err != nil {
		return nil, err
	}
	by := query.By.In(s.location).Truncate(time.Minute)
	response, err := s.planTrips(ctx, from, to, via, hasVia, true, by, 0)
	if err != nil {
		s.logger.InfoContext(ctx, "ns.request.failed", "principal_id", principalID, "tool", "arrivals", "error_class", errorClass(err))
		return nil, &transit.RefusalError{Text: modelText(err), Unavailable: true}
	}
	var found []transit.Departure
	for _, item := range response.Trips {
		first, ok := firstRide(item)
		if !ok || !atStation(first.Origin, from) {
			continue
		}
		planned, ok := parseTime(first.Origin.PlannedDateTime)
		if !ok {
			continue
		}
		departure := departureFrom(transit.Departure{Planned: planned.In(s.location), From: from.name, To: to.name}, item, 0, s.location)
		if departure.PlannedArrival.IsZero() || departure.PlannedArrival.After(by) {
			continue
		}
		found = append(found, departure)
	}
	slices.SortStableFunc(found, func(a, b transit.Departure) int {
		return cmp.Or(a.Planned.Compare(b.Planned), b.PlannedArrival.Compare(a.PlannedArrival))
	})
	return append(found, s.dropped(ctx, principalID, found, from, to, via, hasVia, by)...), nil
}

// NS may leave a cancelled train out of its trip plans, so the departure board is asked for those
// that leave after the last planned trip. One counts when it serves the destination or that trip's
// first change, and would be in time if the journey took as long.
func (s *Service) dropped(ctx context.Context, principalID string, found []transit.Departure, from, to, via station, hasVia bool, by time.Time) []transit.Departure {
	if len(found) == 0 {
		return nil
	}
	last := found[len(found)-1]
	response, err := s.board(ctx, from, last.Planned, arrivalBoardJourneys)
	if err != nil {
		s.logger.InfoContext(ctx, "ns.request.failed", "principal_id", principalID, "tool", "arrivals_board", "error_class", errorClass(err))
		return nil
	}
	change := s.firstChange(ctx, principalID, last)
	duration := last.PlannedArrival.Sub(last.Planned)
	var cancelled []transit.Departure
	for _, item := range response.Payload.Departures {
		planned, ok := parseTime(item.PlannedDateTime)
		if !ok || !item.Cancelled || !planned.After(last.Planned) || planned.Add(duration).After(by) ||
			!serves(item, to, via, hasVia) && !serves(item, change, station{}, false) {
			continue
		}
		cancelled = append(cancelled, transit.Departure{Planned: planned.In(s.location), From: from.name, To: to.name, Status: transit.StatusCancelled})
	}
	slices.SortStableFunc(cancelled, func(a, b transit.Departure) int { return a.Planned.Compare(b.Planned) })
	return cancelled
}

func (s *Service) firstChange(ctx context.Context, principalID string, trip transit.Departure) station {
	list, failure := s.stationList(ctx, principalID)
	if failure != nil {
		return station{}
	}
	for _, leg := range trip.Legs {
		if leg.Name == walkName {
			continue
		}
		name := transit.Normalize(leg.To)
		for _, known := range list {
			if slices.Contains(known.forms, name) {
				return known
			}
		}
		return station{name: leg.To, forms: []string{name}}
	}
	return station{}
}
