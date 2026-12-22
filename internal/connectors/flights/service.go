package flights

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/flightnumber"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/module"
)

const (
	Integration = "flights"

	// cacheLifetime lets the tool, every user's tracking, and every trip share one lookup of a
	// flight within a few minutes.
	cacheLifetime = 5 * time.Minute
	maximumCached = 256

	// The free plan's terms ask for the source wherever a user reads flight data; a reply that
	// already holds AttributionMark needs no line.
	Attribution     = "Flight data: AeroDataBox (aerodatabox.com)"
	AttributionMark = "aerodatabox.com"

	pausedDayLayout = "Mon 2 Jan"
)

// On by default because the key is the household's.
var Switch = integration.Switch{Integration: Integration, Name: "Flight status", DefaultOn: true}

type Telemetry interface {
	RecordFlightLookup(ctx context.Context, purpose, outcome string)
	RecordFlightUnits(ctx context.Context, used, budget int64)
}

type Config struct {
	APIKey        string
	MonthlyUnits  int
	QuotaResetDay int
	Zone          *time.Location
	BaseURL       string
	Now           func() time.Time
	Sleep         func(ctx context.Context, d time.Duration) error
	// nil uses AeroDataBox; the budget is not applied to a replacement.
	Provider Provider
}

type Service struct {
	provider  Provider
	units     Units
	budget    Budget
	switches  integration.SwitchReader
	logger    *slog.Logger
	telemetry Telemetry
	zone      *time.Location
	now       func() time.Time

	refused atomic.Bool

	cacheMu sync.Mutex
	cache   map[string]cached
	// Callers asking for the same flight at once share one request.
	inflight map[string]*flight

	running atomic.Bool
}

type cached struct {
	legs []Leg
	err  error
	at   time.Time
}

type flight struct {
	done chan struct{}
	legs []Leg
	err  error
}

var (
	_ module.Module        = (*Service)(nil)
	_ integration.Switched = (*Service)(nil)
)

func NewService(cfg Config, units Units, switches integration.SwitchReader, logger *slog.Logger) (*Service, error) {
	switch {
	case units == nil:
		return nil, fmt.Errorf("flight units are required")
	case switches == nil:
		return nil, fmt.Errorf("flight switches are required")
	case logger == nil:
		return nil, fmt.Errorf("flight logger is required")
	case cfg.Zone == nil:
		return nil, fmt.Errorf("flight zone is required")
	case cfg.MonthlyUnits < UnitsPerLookup:
		return nil, fmt.Errorf("flight monthly units must be at least %d", UnitsPerLookup)
	}
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" && cfg.Provider == nil {
		return nil, fmt.Errorf("flight API key is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	wait := cfg.Sleep
	if wait == nil {
		wait = sleep
	}
	service := &Service{
		units: units, budget: NewBudget(cfg.MonthlyUnits, cfg.QuotaResetDay), switches: switches, logger: logger,
		zone: cfg.Zone, now: now, cache: make(map[string]cached), inflight: make(map[string]*flight),
	}
	service.provider = cfg.Provider
	if service.provider == nil {
		base, err := baseURL(cfg.BaseURL)
		if err != nil {
			return nil, err
		}
		metered := &meteredTransport{units: units, budget: service.budget, now: now, used: service.recordUnits,
			limiter: &limiter{gap: requestSpacing, now: now, sleep: wait}}
		service.provider = newAeroDataBox(base, key, metered)
	}
	return service, nil
}

func baseURL(value string) (*url.URL, error) {
	if value == "" {
		value = defaultBaseURL
	}
	parsed, err := url.Parse(strings.TrimRight(value, "/"))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" {
		return nil, fmt.Errorf("flight base URL must be an http or https address without credentials or query")
	}
	return parsed, nil
}

func (s *Service) SetTelemetry(telemetry Telemetry) { s.telemetry = telemetry }

func (s *Service) Descriptor() module.Descriptor {
	return module.Descriptor{ID: Integration, Version: "0.1.0", Kind: module.KindConnector}
}

func (s *Service) Start(context.Context) error {
	s.running.Store(true)
	return nil
}

func (s *Service) Ready(context.Context) error {
	if !s.running.Load() {
		return fmt.Errorf("flight connector is not running")
	}
	return nil
}

func (s *Service) Shutdown(context.Context) error {
	s.running.Store(false)
	if provider, ok := s.provider.(*aeroDataBox); ok {
		provider.http.CloseIdleConnections()
	}
	return nil
}

func (s *Service) Switch() integration.Switch { return Switch }

func (s *Service) Enabled(ctx context.Context, principalID string) (bool, error) {
	return s.switches.Enabled(ctx, principalID, Switch)
}

type Request struct {
	Designator  string
	Day         string
	Role        Role
	Purpose     Purpose
	PrincipalID string
}

type SpentError struct {
	Scope string
	Until time.Time
}

func (e *SpentError) Error() string {
	until := e.Until.Format(pausedDayLayout)
	switch e.Scope {
	case ScopeTool:
		return fmt.Sprintf("The household's flight questions have used this month's share until %s; tracked trips are still followed. Check the airline's app.", until)
	case ScopeUser:
		return fmt.Sprintf("You have used your share of flight questions until %s; tracked trips are still followed. Check the airline's app.", until)
	}
	return PausedText(e.Until)
}

const ScopeUser = "user"

func PausedText(until time.Time) string {
	return fmt.Sprintf("Flight tracking is paused until %s: the household's free flight-status allowance for this month is used up. Check the airline's app.", until.Format(pausedDayLayout))
}

func (s *Service) Lookup(ctx context.Context, request Request) ([]Leg, error) {
	designator, ok := flightnumber.Normalize(request.Designator)
	if !ok {
		return nil, fmt.Errorf("a flight number is an airline code and a number, such as EX123 or Z0 4567")
	}
	if _, err := time.Parse(time.DateOnly, request.Day); err != nil {
		return nil, fmt.Errorf("the day must be YYYY-MM-DD")
	}
	if request.Role != RoleDeparture && request.Role != RoleBoth {
		request.Role = RoleDeparture
	}
	if request.Purpose != PurposeTool {
		request.Purpose = PurposeTracking
	}
	if s.refused.Load() {
		s.record(ctx, request.Purpose, "unauthorized")
		return nil, ErrUnauthorized
	}
	if ctx.Err() != nil {
		return nil, errTimeout
	}
	key := designator + "|" + request.Day + "|" + string(request.Role)
	for {
		if legs, err, found := s.cached(key, s.now()); found {
			s.record(ctx, request.Purpose, "cached")
			return legs, err
		}
		s.cacheMu.Lock()
		running, waiting := s.inflight[key]
		if !waiting {
			running = &flight{done: make(chan struct{})}
			s.inflight[key] = running
		}
		s.cacheMu.Unlock()
		if !waiting {
			running.legs, running.err = s.request(ctx, request, designator, key)
			s.cacheMu.Lock()
			delete(s.inflight, key)
			s.cacheMu.Unlock()
			close(running.done)
			return running.legs, running.err
		}
		select {
		case <-running.done:
		case <-ctx.Done():
			return nil, errTimeout
		}
		// The shared answer is reused through the cache; one that failed is not cached, so this
		// caller asks again, under its own purpose and budget.
	}
}

func (s *Service) request(ctx context.Context, request Request, designator, key string) ([]Leg, error) {
	now := s.now()
	legs, err := s.provider.Flights(withRequest(ctx, request.Purpose, request.PrincipalID), designator, request.Day, request.Role)
	outcome := "ok"
	var spent *spentError
	var budget *budgetError
	switch {
	case err == nil:
	case errors.As(err, &spent):
		_, until := s.budget.Period(now)
		scope := spent.scope
		switch {
		case scope == ScopeTool:
		case strings.HasPrefix(scope, scopeUser):
			scope = ScopeUser
		default:
			scope = ScopeAll
			s.logger.WarnContext(ctx, "flights.allowance.spent", "purpose", request.Purpose, "until", until)
		}
		s.record(ctx, request.Purpose, "spent_"+scope)
		return nil, &SpentError{Scope: scope, Until: until}
	case errors.As(err, &budget):
		s.logger.WarnContext(ctx, "flights.budget.failed", "error", budget.err)
		s.record(ctx, request.Purpose, "budget_failed")
		return nil, errUnavailable
	case errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrNotSubscribed):
		s.refused.Store(true)
		outcome = ErrorClass(err)
		s.logger.WarnContext(ctx, "flights.request.failed", "error_class", outcome)
	default:
		outcome = ErrorClass(err)
		if outcome != "not_found" && ctx.Err() == nil {
			s.logger.InfoContext(ctx, "flights.request.failed", "purpose", request.Purpose, "error_class", outcome)
		}
	}
	s.record(ctx, request.Purpose, outcome)
	if err == nil || errors.Is(err, ErrNotFound) {
		s.store(key, legs, err, now)
	}
	return legs, err
}

func (s *Service) Unavailable() string {
	if s.refused.Load() {
		return "Flight status is unavailable: the flight status provider refused the operator's key, so nothing is looked up until the operator fixes it and restarts."
	}
	return ""
}

func (s *Service) PeriodEnd(at time.Time) time.Time {
	_, end := s.budget.Period(at)
	return end
}

func (s *Service) UnitsLeft(ctx context.Context) (int, time.Time, error) {
	start, end := s.budget.Period(s.now())
	period := periodKey(start)
	spent, err := s.units.FlightPeriodSpent(ctx, period)
	if err != nil || spent {
		return 0, end, err
	}
	used, err := s.units.FlightUnitsUsed(ctx, period, ScopeAll)
	if err != nil {
		return 0, end, err
	}
	return max(s.budget.Monthly-used, 0), end, nil
}

func (s *Service) cached(key string, now time.Time) ([]Leg, error, bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	entry, found := s.cache[key]
	if !found || now.Sub(entry.at) >= cacheLifetime || now.Before(entry.at) {
		return nil, nil, false
	}
	return entry.legs, entry.err, true
}

func (s *Service) store(key string, legs []Leg, err error, now time.Time) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if len(s.cache) >= maximumCached {
		for old, entry := range s.cache {
			if now.Sub(entry.at) >= cacheLifetime {
				delete(s.cache, old)
			}
		}
		if len(s.cache) >= maximumCached {
			clear(s.cache)
		}
	}
	s.cache[key] = cached{legs: legs, err: err, at: now}
}

func (s *Service) record(ctx context.Context, purpose Purpose, outcome string) {
	if s.telemetry != nil {
		s.telemetry.RecordFlightLookup(ctx, string(purpose), outcome)
	}
}

func (s *Service) recordUnits(ctx context.Context, used int) {
	if s.telemetry != nil {
		s.telemetry.RecordFlightUnits(ctx, int64(used), int64(s.budget.Monthly))
	}
}

func ErrorClass(err error) string {
	var failure *apiError
	var spent *SpentError
	switch {
	case errors.As(err, &failure):
		return failure.class
	case errors.As(err, &spent):
		return "spent_" + spent.Scope
	}
	return "other"
}

func ModelText(err error) string {
	var failure *apiError
	var spent *SpentError
	switch {
	case errors.As(err, &spent):
		return spent.Error()
	case errors.As(err, &failure):
		return failure.text
	}
	return errUnavailable.text
}
