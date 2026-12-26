package homeassistant

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const (
	statesCacheKey   = "homeassistant:states"
	maximumCandidate = 5

	watchPending = "pending"
	watchHolding = "holding"
	watchOK      = "ok"
)

var (
	_ watch.Evaluator      = (*Service)(nil)
	_ watch.Resolver       = (*Service)(nil)
	_ watch.InstantChecker = (*Service)(nil)
)

// The live context names an exposed entity by its name and aliases, without an ID, so it counts only
// when they all lead to one entity in its domain.
func (s *snapshot) exposedIDs() map[string]string {
	s.exposedOnce.Do(func() {
		s.exposedByName = make(map[string]string)
		for _, exposed := range s.exposed {
			matches := map[string]string{}
			collect := func(name string) {
				for _, id := range s.entityIDs[strings.ToLower(name)] {
					if exposed.domain == "" || domainOfEntity(id) == exposed.domain {
						matches[id] = name
					}
				}
			}
			// The entity's own name comes first and may itself hold a comma. Without it, an alias
			// could stand for another entity.
			for end := range exposed.names {
				collect(strings.Join(exposed.names[:end+1], ", "))
			}
			if len(matches) == 0 {
				continue
			}
			for _, alias := range exposed.names[1:] {
				collect(alias)
			}
			if len(matches) == 1 {
				maps.Copy(s.exposedByName, matches)
			}
		}
	})
	return s.exposedByName
}

// Without the registries only exposed entities are known, and none can be told to be hidden.
func (s *snapshot) visible() map[string]string {
	if !s.guarded {
		return s.exposedIDs()
	}
	visible := make(map[string]string, len(s.entities))
	for id, entity := range s.entities {
		visible[id] = entity.name
		if name, exposed := s.exposedIDs()[id]; exposed {
			visible[id] = name
		}
	}
	return visible
}

// An exposed device keeps its name when an unexposed one shares it.
func (s *snapshot) matchName(visible map[string]string, name string) []string {
	matches := matchVisible(visible, name)
	exposed := slices.DeleteFunc(slices.Clone(matches), func(id string) bool {
		_, found := s.exposedIDs()[id]
		return !found
	})
	if len(exposed) > 0 {
		return exposed
	}
	return matches
}

func matchVisible(visible map[string]string, name string) []string {
	var matches []string
	for candidate, friendly := range visible {
		if strings.EqualFold(friendly, name) {
			matches = append(matches, candidate)
		}
	}
	sort.Strings(matches)
	return matches
}

func (s *snapshot) watchable(entityID string) error {
	if _, ok := s.visible()[entityID]; ok {
		return nil
	}
	if !s.guarded {
		return &watch.UpstreamError{Service: Integration, Err: errUnguarded}
	}
	return fmt.Errorf("the assistant can no longer see %s", entityID)
}

func (s *Service) Resolve(ctx context.Context, principalID string, spec watch.Spec) (watch.Spec, error) {
	enabled, err := s.enabled(ctx, principalID)
	if err != nil {
		return watch.Spec{}, err
	}
	if !enabled {
		return watch.Spec{}, errors.New("the home is switched off for this user, so its devices cannot be watched")
	}
	snap, err := s.current(ctx)
	if err != nil {
		return watch.Spec{}, err
	}
	visible := snap.visible()
	target := &spec.Target

	id := target.Entity
	if _, ok := visible[id]; !ok {
		id = ""
	}
	if id == "" {
		name := strings.TrimSpace(target.Name)
		if name == "" {
			return watch.Spec{}, errors.New("name the device to watch")
		}
		matches := snap.matchName(visible, name)
		if len(matches) == 0 {
			if fresh := s.refreshOnMiss(ctx, snap); fresh != snap {
				visible = fresh.visible()
				matches = fresh.matchName(visible, name)
			}
		}
		switch {
		case len(matches) == 1:
			id = matches[0]
		case len(matches) > 1:
			return watch.Spec{}, fmt.Errorf("%q means several devices (%s); ask which one", name, strings.Join(matches, ", "))
		default:
			return watch.Spec{}, unknownDevice(name, visible)
		}
	}
	target.Entity = id
	target.Name = visible[id]

	if spec.Condition != nil && domainOfEntity(id) == "binary_sensor" {
		if len(spec.Condition.State) == 0 {
			return watch.Spec{}, fmt.Errorf("%s is a binary sensor; watch for it being on or off, not for a number", target.Name)
		}
		states := make([]string, 0, len(spec.Condition.State))
		for _, wanted := range spec.Condition.State {
			mapped, ok := binaryState(wanted)
			if !ok {
				return watch.Spec{}, fmt.Errorf("binary sensors report on or off, not %q; for a door, open is on", wanted)
			}
			states = append(states, mapped)
		}
		condition := *spec.Condition
		condition.State = states
		spec.Condition = &condition
	} else if spec.Condition != nil && len(spec.Condition.State) > 0 {
		var current stateObject
		if err := s.client.getJSON(ctx, "/api/states/"+url.PathEscape(id), &current); err != nil {
			return watch.Spec{}, err
		}
		if options := current.options(); len(options) > 0 {
			for _, wanted := range spec.Condition.State {
				if !slices.ContainsFunc(options, func(option string) bool { return strings.EqualFold(option, wanted) }) {
					return watch.Spec{}, fmt.Errorf("%s never reports %q; it reports one of: %s", target.Name, wanted, strings.Join(options, ", "))
				}
			}
		}
	}
	if spec.Condition != nil && (spec.Condition.Above != nil || spec.Condition.Below != nil) {
		var current stateObject
		if err := s.client.getJSON(ctx, "/api/states/"+url.PathEscape(id), &current); err != nil {
			return watch.Spec{}, err
		}
		if unusable(current.State) {
			return watch.Spec{}, fmt.Errorf("%s is %s right now, so its value cannot be checked yet", target.Name, current.State)
		}
		if _, err := strconv.ParseFloat(current.State, 64); err != nil {
			return watch.Spec{}, fmt.Errorf("%s reports %q, not a number; use a state condition instead", target.Name, current.State)
		}
	}
	return spec, nil
}

func unknownDevice(name string, visible map[string]string) error {
	lowered := strings.ToLower(name)
	var near []string
	for _, friendly := range visible {
		other := strings.ToLower(friendly)
		if strings.Contains(other, lowered) || strings.Contains(lowered, other) || sharesWord(other, lowered) {
			near = append(near, friendly)
		}
	}
	sort.Strings(near)
	if len(near) > maximumCandidate {
		near = near[:maximumCandidate]
	}
	if len(near) == 0 {
		return fmt.Errorf("no device the assistant can see is called %q", name)
	}
	return fmt.Errorf("no device the assistant can see is called %q; did you mean %s?", name, strings.Join(near, ", "))
}

func sharesWord(a, b string) bool {
	words := make(map[string]bool)
	for _, word := range strings.Fields(a) {
		if len(word) > 2 {
			words[word] = true
		}
	}
	for _, word := range strings.Fields(b) {
		if words[word] {
			return true
		}
	}
	return false
}

// A state Home Assistant cannot report, or an entity the assistant no longer sees, fails the check
// rather than counting as normal, so it never clears an alert.
func (s *Service) Evaluate(ctx context.Context, principalID string, w watch.Watch, occ watch.Occurrence) (watch.Observation, error) {
	condition := w.Condition
	if condition == nil {
		return watch.Observation{}, errors.New("the watch has no condition")
	}
	enabled, err := s.enabled(ctx, principalID)
	if err != nil {
		return watch.Observation{}, err
	}
	if !enabled {
		return watch.Observation{}, fmt.Errorf("the home is switched off: %w", watch.ErrSkip)
	}
	snap, err := s.current(ctx)
	if err != nil {
		return watch.Observation{}, &watch.UpstreamError{Service: Integration, Err: err}
	}
	if err := snap.watchable(w.Target.Entity); err != nil {
		return watch.Observation{}, err
	}
	states, err := watch.Cached(ctx, occ.Cache, statesCacheKey, s.fetchStates)
	if err != nil {
		return watch.Observation{}, &watch.UpstreamError{Service: Integration, Err: err}
	}
	entity, found := states[w.Target.Entity]
	if !found {
		return watch.Observation{}, fmt.Errorf("Home Assistant no longer reports %s", w.Target.Entity)
	}
	name := entity.friendlyName()
	if name == "" {
		name = w.Target.Name
	}
	if name == "" {
		name = w.Target.Entity
	}

	holds, err := conditionHolds(*condition, entity)
	if err != nil {
		return watch.Observation{}, fmt.Errorf("%s: %w", name, err)
	}
	if !holds {
		return watch.Observation{State: watchOK, Headline: normalHeadline(name, *condition, entity)}, nil
	}

	now := s.now()
	since := heldSince(*condition, entity, occ, now)
	if now.Sub(since) < time.Duration(condition.ForMinutes)*time.Minute {
		return watch.Observation{State: watchPending, Silent: true, Since: since}, nil
	}
	return watch.Observation{State: watchHolding, Triggered: true, Headline: holdingHeadline(name, *condition, entity), Since: since}, nil
}

// A condition that must hold for some minutes needs a watch's history, so it is refused.
func (s *Service) CheckAt(ctx context.Context, principalID string, spec watch.Spec, _ time.Time) (watch.Verdict, error) {
	condition := spec.Condition
	if condition == nil || condition.ForMinutes > 0 {
		return watch.Verdict{}, errors.New("a home condition compares the current state only")
	}
	enabled, err := s.enabled(ctx, principalID)
	if err != nil {
		return watch.Verdict{}, err
	}
	if !enabled {
		return watch.Verdict{}, errors.New("the home is switched off in /settings")
	}
	snap, err := s.current(ctx)
	if err != nil {
		return watch.Verdict{}, &watch.UpstreamError{Service: Integration, Err: err}
	}
	if err := snap.watchable(spec.Target.Entity); err != nil {
		return watch.Verdict{}, err
	}
	states, err := s.fetchStates(ctx)
	if err != nil {
		return watch.Verdict{}, &watch.UpstreamError{Service: Integration, Err: err}
	}
	entity, found := states[spec.Target.Entity]
	if !found {
		return watch.Verdict{}, fmt.Errorf("Home Assistant no longer reports %s", spec.Target.Entity)
	}
	name := entity.friendlyName()
	if name == "" {
		name = spec.Target.Name
	}
	if name == "" {
		name = spec.Target.Entity
	}
	holds, err := conditionHolds(*condition, entity)
	if err != nil {
		return watch.Verdict{}, fmt.Errorf("%s: %w", name, err)
	}
	if !holds {
		return watch.Verdict{Value: normalHeadline(name, *condition, entity)}, nil
	}
	return watch.Verdict{Met: true, Value: holdingHeadline(name, *condition, entity)}, nil
}

func (s *Service) fetchStates(ctx context.Context) (map[string]stateObject, error) {
	var states []stateObject
	if err := s.client.getJSON(ctx, "/api/states", &states); err != nil {
		return nil, err
	}
	byID := make(map[string]stateObject, len(states))
	for _, state := range states {
		byID[state.EntityID] = state
	}
	return byID, nil
}

func unusable(state string) bool {
	return state == "unavailable" || state == "unknown"
}

func conditionHolds(condition watch.Condition, entity stateObject) (bool, error) {
	if len(condition.State) > 0 {
		for _, wanted := range condition.State {
			if strings.EqualFold(wanted, entity.State) {
				return true, nil
			}
		}
		if unusable(entity.State) {
			return false, fmt.Errorf("the state is %s", entity.State)
		}
		return false, nil
	}
	if unusable(entity.State) {
		return false, fmt.Errorf("the state is %s", entity.State)
	}
	value, err := strconv.ParseFloat(entity.State, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return false, fmt.Errorf("the state %q is not a number", entity.State)
	}
	if condition.Above != nil {
		return value > *condition.Above, nil
	}
	return value < *condition.Below, nil
}

// The stored start stays, because a Home Assistant restart moves every last_changed. A numeric
// value carries no useful change time, so its start is the first check that saw it hold.
func heldSince(condition watch.Condition, entity stateObject, occ watch.Occurrence, now time.Time) time.Time {
	if !occ.Since.IsZero() && (occ.Previous == watchPending || occ.Previous == watchHolding) {
		return occ.Since
	}
	if len(condition.State) == 0 {
		return now
	}
	changed, err := time.Parse(time.RFC3339Nano, entity.LastChanged)
	if err != nil || changed.After(now) {
		return now
	}
	return changed
}

func holdingHeadline(name string, condition watch.Condition, entity stateObject) string {
	duration := ""
	if condition.ForMinutes > 0 {
		duration = fmt.Sprintf(" for %d %s", condition.ForMinutes, plural(condition.ForMinutes, "minute"))
	}
	if len(condition.State) > 0 {
		if duration == "" {
			return fmt.Sprintf("%s is %s.", name, displayState(entity))
		}
		return fmt.Sprintf("%s has been %s%s.", name, displayState(entity), duration)
	}
	limit, relation := 0.0, "below"
	if condition.Above != nil {
		limit, relation = *condition.Above, "above"
	} else {
		limit = *condition.Below
	}
	return fmt.Sprintf("%s is %s, %s %s%s.", name, withUnit(entity.State, entity.unit()), relation, withUnit(strconv.FormatFloat(limit, 'f', -1, 64), entity.unit()), duration)
}

func normalHeadline(name string, condition watch.Condition, entity stateObject) string {
	if len(condition.State) > 0 {
		return fmt.Sprintf("%s is %s.", name, displayState(entity))
	}
	return fmt.Sprintf("%s is %s.", name, withUnit(entity.State, entity.unit()))
}

func withUnit(value, unit string) string {
	switch unit {
	case "":
		return value
	case "%":
		return value + unit
	}
	return value + " " + unit
}

func plural(count int, word string) string {
	if count == 1 {
		return word
	}
	return word + "s"
}

func binaryState(word string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "on", "open", "opened", "detected", "wet", "motion":
		return "on", true
	case "off", "closed", "clear", "dry", "not detected":
		return "off", true
	}
	return "", false
}

var binaryWords = map[string][2]string{
	"door":        {"open", "closed"},
	"window":      {"open", "closed"},
	"opening":     {"open", "closed"},
	"garage_door": {"open", "closed"},
	"moisture":    {"wet", "dry"},
	"motion":      {"detected", "clear"},
	"occupancy":   {"detected", "clear"},
	"presence":    {"detected", "clear"},
}

func displayState(entity stateObject) string {
	if domainOfEntity(entity.EntityID) != "binary_sensor" {
		return entity.State
	}
	class, _ := entity.Attributes["device_class"].(string)
	if words, ok := binaryWords[class]; ok {
		switch entity.State {
		case "on":
			return words[0]
		case "off":
			return words[1]
		}
	}
	return entity.State
}
