// Package web is the web connector: for a principal whose web access is on, their turns can
// read a public page or PDF by its address and get a weather forecast for a named place. Every
// request goes through one guarded client that refuses the home network, so no address the model
// is given or redirected to can reach the NAS, the router, or anything else inside the house.
package web

import (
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
	// WeatherHome is the household's place name, used when the user names none; empty means the
	// model asks.
	WeatherHome string
	// GeocodingURL and ForecastURL override the Open-Meteo endpoints; empty means the public ones.
	GeocodingURL string
	ForecastURL  string
	// Resolver and Dial replace name resolution and the final connection; nil means the system
	// resolver and a plain dialer. The guard vets every resolved address before Dial sees it, so
	// a test can route approved public addresses to a local server without widening the guard.
	Resolver Resolver
	Dial     DialFunc
	// Now is the clock that bounds an hourly forecast's date; nil means time.Now.
	Now func() time.Time
	// Location is the household's time zone, the calendar that bounds an hourly forecast's date
	// for coordinates, which come without a zone of their own; nil means UTC.
	Location *time.Location
	// Cards keeps a day card for the reply of the turn that drew it; nil leaves weather_card out.
	Cards Cards
	// Trains reports train statuses for a day card's trains; nil leaves trains off the card. A
	// *transit.RefusalError is told to the model; any other error fails the call.
	Trains transit.Trips
}

// Cards stages a PNG for the reply of a principal's turn, once per run.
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

	// geocoded keeps the geocoder's answers by language and name.
	geocodeMu sync.Mutex
	geocoded  map[string]geocodeEntry

	running atomic.Bool
}

var (
	_ module.Module        = (*Service)(nil)
	_ integration.Switched = (*Service)(nil)
)

// Telemetry records day-card render metrics.
type Telemetry interface {
	RecordDayCardRender(ctx context.Context, outcome string, duration time.Duration)
}

// ExposureChecker reports whether the principal's conversation has read content from outside the
// household.
type ExposureChecker interface {
	External(ctx context.Context, principalID string) bool
}

// SetExposure sets the check that limits fetch_page to addresses the run has seen, at wiring time
// before turns start. Without one, fetch_page opens any public address.
func (s *Service) SetExposure(exposure ExposureChecker) {
	s.exposure = exposure
}

// SavedPlaces finds one of the principal's saved places by name, so a forecast for it needs no
// geocoding.
type SavedPlaces interface {
	FindSavedPlace(ctx context.Context, principalID, name string) (Place, bool, error)
}

// SetSavedPlaces lets weather_forecast and weather watches name the user's saved places, at wiring
// time before turns start.
func (s *Service) SetSavedPlaces(places SavedPlaces) {
	s.places = places
}

// SetTelemetry sets where render metrics are recorded, at wiring time before turns start.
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
		now:          now,
		location:     location,
		cards:        cfg.Cards,
		trains:       cfg.Trains,
		guard:        guard,
		switches:     switches,
		weatherHome:  home,
		geocodingURL: geocoding,
		forecastURL:  forecast,
		logger:       logger,
		geocoded:     make(map[string]geocodeEntry),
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

// Switch is each principal's web access switch. Web access is on by default wherever the
// operator enabled it, since nothing here signs in anywhere.
var Switch = integration.Switch{Integration: Integration, Name: "Web access", DefaultOn: true}

func (s *Service) Switch() integration.Switch { return Switch }

// WebSearchEnabled tells the conversation whether the principal's turns load the search extension;
// it follows the same switch as the tools here.
func (s *Service) WebSearchEnabled(ctx context.Context, principalID string) (bool, error) {
	return s.switches.Enabled(ctx, principalID, Switch)
}
