// Every request goes through one guarded client that refuses the home network, so no address the
// model is given or redirected to can reach anything inside the house.
package web

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/module"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	"github.com/vladar107/home-ai-assistant/internal/transit"
)

const (
	Integration         = "web"
	defaultGeocodingURL = "https://geocoding-api.open-meteo.com/v1/search"
	defaultForecastURL  = "https://api.open-meteo.com/v1/forecast"
	maximumPlaceRunes   = 200
)

type Config struct {
	// Used when the user names no place; empty means the model asks.
	WeatherHome string
	// Empty means the public Open-Meteo endpoints.
	GeocodingURL string
	ForecastURL  string
	// nil means the system resolver and a plain dialer. The guard vets every resolved address
	// before Dial sees it, so a test can route approved public addresses to a local server without
	// widening the guard.
	Resolver Resolver
	Dial     DialFunc
	// nil means time.Now.
	Now func() time.Time
	// Zero means defaultLookupTimeout.
	LookupTimeout time.Duration
	// Bounds an hourly forecast's date for coordinates, which come without a zone of their own; nil
	// means UTC.
	Location *time.Location
	// nil leaves weather_card out.
	Cards Cards
	// nil leaves trains off the card. A *transit.RefusalError is told to the model; any other error
	// fails the call.
	Trains transit.Trips
}

type Cards interface {
	StageOnce(once *outbox.Once, principalID, turn string, png []byte) error
}

type Service struct {
	guard        *guard
	switches     integration.SwitchReader
	weatherHome  string
	geocodingURL *url.URL
	forecastURL  *url.URL
	logger       *slog.Logger
	now          func() time.Time
	location     *time.Location
	cards        Cards
	trains       transit.Trips
	telemetry    Telemetry
	exposure     ExposureChecker
	places       SavedPlaces

	lookupTimeout time.Duration

	geocodeMu sync.Mutex
	geocoded  map[string]geocodeEntry

	running atomic.Bool
}

var (
	_ module.Module        = (*Service)(nil)
	_ integration.Switched = (*Service)(nil)
)

type Telemetry interface {
	RecordDayCardRender(ctx context.Context, outcome string, duration time.Duration)
}

type ExposureChecker interface {
	External(ctx context.Context, principalID string) bool
}

// Set at wiring time, before turns start. Without a check, fetch_page opens any public address.
func (s *Service) SetExposure(exposure ExposureChecker) {
	s.exposure = exposure
}

// A forecast for a saved place needs no geocoding.
type SavedPlaces interface {
	FindSavedPlace(ctx context.Context, principalID, name string) (Place, bool, error)
}

// Call at wiring time, before turns start.
func (s *Service) SetSavedPlaces(places SavedPlaces) {
	s.places = places
}

// Call at wiring time, before turns start.
func (s *Service) SetTelemetry(telemetry Telemetry) {
	s.telemetry = telemetry
}

func NewService(cfg Config, switches integration.SwitchReader, logger *slog.Logger) (*Service, error) {
	if switches == nil {
		return nil, fmt.Errorf("web switches are required")
	}
	if logger == nil {
		return nil, fmt.Errorf("web logger is required")
	}
	home := strings.TrimSpace(cfg.WeatherHome)
	if len([]rune(home)) > maximumPlaceRunes {
		return nil, fmt.Errorf("weather home must be at most %d characters", maximumPlaceRunes)
	}
	geocoding, err := endpoint(cfg.GeocodingURL, defaultGeocodingURL)
	if err != nil {
		return nil, fmt.Errorf("weather geocoding URL: %w", err)
	}
	forecast, err := endpoint(cfg.ForecastURL, defaultForecastURL)
	if err != nil {
		return nil, fmt.Errorf("weather forecast URL: %w", err)
	}
	guard, err := newGuard(cfg.Resolver, cfg.Dial)
	if err != nil {
		return nil, fmt.Errorf("web guard: %w", err)
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	location := cfg.Location
	if location == nil {
		location = time.UTC
	}
	return &Service{
		now:           now,
		location:      location,
		cards:         cfg.Cards,
		trains:        cfg.Trains,
		guard:         guard,
		switches:      switches,
		weatherHome:   home,
		geocodingURL:  geocoding,
		forecastURL:   forecast,
		logger:        logger,
		lookupTimeout: cmp.Or(cfg.LookupTimeout, defaultLookupTimeout),
		geocoded:      make(map[string]geocodeEntry),
	}, nil
}

func endpoint(configured, fallback string) (*url.URL, error) {
	if configured == "" {
		configured = fallback
	}
	parsed, err := url.Parse(configured)
	if err != nil {
		return nil, err
	}
	if err := checkURL(parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

func (s *Service) Descriptor() module.Descriptor {
	return module.Descriptor{ID: Integration, Version: "0.1.0", Kind: module.KindConnector}
}

func (s *Service) Start(context.Context) error {
	s.running.Store(true)
	return nil
}

func (s *Service) Ready(context.Context) error {
	if !s.running.Load() {
		return fmt.Errorf("web connector is not running")
	}
	return nil
}

func (s *Service) Shutdown(context.Context) error {
	s.running.Store(false)
	s.guard.client.CloseIdleConnections()
	return nil
}

// On by default wherever the operator enabled it, since nothing here signs in anywhere.
var Switch = integration.Switch{Integration: Integration, Name: "Web access", DefaultOn: true}

func (s *Service) Switch() integration.Switch { return Switch }

func (s *Service) WebSearchEnabled(ctx context.Context, principalID string) (bool, error) {
	return s.switches.Enabled(ctx, principalID, Switch)
}
