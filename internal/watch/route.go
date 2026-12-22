package watch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/routes"
	"github.com/vladar107/home-ai-assistant/internal/transit"
)

const onTrack = "on_time"

var (
	routeOnTrack      = locale.T("Route %q: on track", "Маршрут %q: всё по плану")
	routeIssues       = locale.T("Route %q: %s", "Маршрут %q: %s")
	routeLegStatus    = locale.T("leg %d %s", "участок %[1]d: %[2]s")
	routeLegCancelled = locale.T("leg %d cancelled", "участок %d отменён")
	routeAlternative  = locale.T("alternative %s", "запасной вариант: %s")
	routeArrivalMiss  = locale.T("arrival target missed", "к нужному времени не успеть")
)

type RouteEvaluator struct {
	routes *routes.Service
}

var (
	_ Evaluator = (*RouteEvaluator)(nil)
	_ Resolver  = (*RouteEvaluator)(nil)
)

func NewRouteEvaluator(service *routes.Service) (*RouteEvaluator, error) {
	if service == nil {
		return nil, fmt.Errorf("route watches need the routes service")
	}
	return &RouteEvaluator{routes: service}, nil
}

func (e *RouteEvaluator) Resolve(ctx context.Context, principalID string, spec Spec) (Spec, error) {
	route, err := e.routes.Find(ctx, principalID, spec.Target.Route)
	if err != nil {
		return Spec{}, err
	}
	spec.Target.Route = route.Name
	return spec, nil
}

// The day is that of the window in the watch's zone, whatever the routes service's zone. A partial
// failure leaves the state of an alert already sent as it was.
func (e *RouteEvaluator) Evaluate(ctx context.Context, principalID string, watch Watch, occurrence Occurrence) (Observation, error) {
	key := strings.Join([]string{KindRoute, principalID, strings.ToLower(watch.Target.Route), occurrence.Date}, "\x00")
	result, err := Cached(ctx, occurrence.Cache, key, func(ctx context.Context) (routes.Result, error) {
		return e.routes.CheckForWatch(ctx, principalID, watch.Target.Route, occurrence.Start)
	})
	if err != nil {
		return Observation{}, err
	}
	if err := allLegsFailed(result); err != nil {
		return Observation{}, err
	}
	return e.observation(ctx, watch.Spec, result, occurrence.Previous), nil
}

// Legs that fail only because the owner switched trains and buses off are not an upstream failure.
func allLegsFailed(result routes.Result) error {
	var notes []string
	disabled := true
	for _, leg := range result.Legs {
		for _, departure := range leg.Departures {
			if departure.Status != transit.StatusCheckFailed {
				return nil
			}
			notes = append(notes, departure.Note)
		}
		if len(leg.Departures) > 0 && !leg.Disabled {
			disabled = false
		}
	}
	if len(notes) == 0 {
		return nil
	}
	if disabled {
		return errors.New(notes[0])
	}
	return &UpstreamError{Service: "routes", Err: fmt.Errorf("no leg of the route %q could be checked", result.Route.Name)}
}

// Legs that failed to check are not part of the state, and while some are failing an alert already
// sent is not called off.
func (e *RouteEvaluator) observation(ctx context.Context, spec Spec, result routes.Result, previous string) Observation {
	watched := func(trigger string) bool { return slices.Contains(spec.Triggers, trigger) }
	var parts, phrases []string
	if watched(TriggerLeg) {
		for index, leg := range result.Legs {
			if leg.Leg.Mode != routes.ModeTrain && leg.Leg.Mode != routes.ModeBus {
				continue
			}
			number := index + 1
			var legParts, legPhrases []string
			if leg.SavedUnusable() {
				legParts = append(legParts, "unusable")
				if allCancelled(leg.Saved()) {
					legPhrases = append(legPhrases, routeLegCancelled.Format(ctx, number))
				} else {
					legPhrases = append(legPhrases, routeLegStatus.Format(ctx, number, cmp.Or(leg.SavedStatus, leg.Status)))
				}
			}
			if leg.Taken >= 0 {
				taken := leg.Departures[leg.Taken]
				changed := len(legParts)
				if taken.DelayMinutes >= spec.DelayMinutes {
					legParts = append(legParts, fmt.Sprintf("delay>=%d", delayBucket(spec.DelayMinutes, taken.DelayMinutes)))
				}
				if taken.PlatformChanged {
					legParts = append(legParts, "platform="+taken.Platform)
				}
				switch {
				case len(legParts) == changed:
				case taken.Alternative:
					legPhrases = append(legPhrases, routeAlternative.Format(ctx, taken.StatusText()))
				default:
					legPhrases = append(legPhrases, routeLegStatus.Format(ctx, number, taken.StatusText()))
				}
			}
			if len(legParts) > 0 {
				parts = append(parts, fmt.Sprintf("leg%d:%s", number, strings.Join(legParts, ",")))
				phrases = append(phrases, strings.Join(legPhrases, ", "))
			}
		}
	}
	if watched(TriggerArrival) && arrivalMissed(result) {
		parts = append(parts, "arrival:missed")
		phrases = append(phrases, routeArrivalMiss.Format(ctx))
	}

	observation := Observation{Details: e.details(result)}
	if len(parts) == 0 {
		observation.State = onTrack
		if len(result.FailedLegs) > 0 && previous != "" && !strings.HasPrefix(previous, onTrack) {
			observation.State, observation.Triggered = previous, true
		}
		observation.Headline = routeOnTrack.Format(ctx, result.Route.Name)
		return observation
	}
	observation.State = strings.Join(parts, "|")
	observation.Triggered = true
	observation.Headline = routeIssues.Format(ctx, result.Route.Name, strings.Join(phrases, "; "))
	return observation
}

func arrivalMissed(result routes.Result) bool {
	switch result.Verdict {
	case routes.VerdictMissed:
		return true
	case routes.VerdictUnknown:
		return slices.ContainsFunc(result.Legs, routes.LegResult.Unusable)
	}
	return false
}

func allCancelled(departures []transit.Departure) bool {
	return len(departures) > 0 && !slices.ContainsFunc(departures, func(departure transit.Departure) bool {
		return departure.Status != transit.StatusCancelled
	})
}

func (e *RouteEvaluator) details(result routes.Result) []string {
	lines := strings.Split(e.routes.Render(result), "\n")
	details := make([]string, 0, len(lines))
	for _, line := range lines[1:] {
		if line = strings.TrimSpace(line); line != "" {
			details = append(details, line)
		}
	}
	return details
}
