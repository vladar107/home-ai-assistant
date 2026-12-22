package web

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// The six hours a weather watch may look ahead, the slot the request falls in, and the 10
	// minutes a forecast is reused, with a slot to spare.
	precipitationSlots = 27
	minutelyLayout     = "2006-01-02T15:04"
)

type Place struct {
	Name      string
	Latitude  float64
	Longitude float64
}

// Covers the 15 minutes from Start.
type PrecipitationSlot struct {
	Start time.Time
	MM    float64
}

// The forecast goes through the principal's web access, so that switch decides.
func (s *Service) WeatherEnabled(ctx context.Context, principalID string) (bool, error) {
	return s.switches.Enabled(ctx, principalID, Switch)
}

// An empty name is the household's home.
func (s *Service) FindPlace(ctx context.Context, principalID, name string) (Place, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = s.weatherHome
	}
	if name == "" {
		return Place{}, fmt.Errorf("name the place to watch the weather at")
	}
	if len([]rune(name)) > maximumPlaceRunes {
		return Place{}, fmt.Errorf("the place must be at most %d characters", maximumPlaceRunes)
	}
	resolved, err := s.resolvePlace(ctx, principalID, placeRequest{name: name})
	var refusal *placeRefusal
	switch {
	case errors.As(err, &refusal):
		return Place{}, errors.New(refusal.text)
	case err != nil:
		s.logger.InfoContext(ctx, "web.weather.failed", "principal_id", principalID, "error_class", errorClass(err))
		return Place{}, fmt.Errorf("%s", weatherUnavailableText)
	case resolved.incomplete:
		// A watch keeps the coordinates and has no reply to carry a note asking to check them.
		s.logger.InfoContext(ctx, "web.weather.failed", "principal_id", principalID, "stage", "find_place", "error_class", "incomplete_lookup")
		return Place{}, fmt.Errorf("%s", weatherUnavailableText)
	case resolved.saved:
		return Place{Name: resolved.shown, Latitude: resolved.Latitude, Longitude: resolved.Longitude}, nil
	}
	return Place{Name: placeName(resolved.place), Latitude: resolved.Latitude, Longitude: resolved.Longitude}, nil
}

func (s *Service) savedPlace(ctx context.Context, principalID, name string) (Place, bool, error) {
	if s.places == nil {
		return Place{}, false, nil
	}
	return s.places.FindSavedPlace(ctx, principalID, name)
}

func (s *Service) Precipitation(ctx context.Context, principalID string, latitude, longitude float64) ([]PrecipitationSlot, error) {
	if !validCoordinates(latitude, longitude) {
		return nil, fmt.Errorf("the coordinates are out of range")
	}
	query := url.Values{
		"latitude":             {strconv.FormatFloat(latitude, 'f', 4, 64)},
		"longitude":            {strconv.FormatFloat(longitude, 'f', 4, 64)},
		"minutely_15":          {"precipitation"},
		"forecast_minutely_15": {strconv.Itoa(precipitationSlots)},
		"timezone":             {"GMT"},
	}
	var result struct {
		Minutely *struct {
			Time          []string   `json:"time"`
			Precipitation []*float64 `json:"precipitation"`
		} `json:"minutely_15"`
	}
	if err := s.getJSON(ctx, s.forecastURL, query, &result); err != nil {
		// The request's own error names its URL, which carries the coordinates, so only its class
		// leaves here.
		class := errorClass(err)
		if errors.Is(err, errWeatherMalformed) {
			class = "unexpected_response"
		}
		s.logger.InfoContext(ctx, "web.weather.failed", "principal_id", principalID, "error_class", class)
		return nil, fmt.Errorf("the weather service failed: %s", class)
	}
	if result.Minutely == nil || len(result.Minutely.Time) == 0 || len(result.Minutely.Time) != len(result.Minutely.Precipitation) {
		return nil, errWeatherMalformed
	}
	slots := make([]PrecipitationSlot, 0, len(result.Minutely.Time))
	for index, value := range result.Minutely.Time {
		start, err := time.ParseInLocation(minutelyLayout, value, time.UTC)
		if err != nil {
			return nil, errWeatherMalformed
		}
		amount := result.Minutely.Precipitation[index]
		if amount == nil || math.IsNaN(*amount) || *amount < 0 {
			continue
		}
		slots = append(slots, PrecipitationSlot{Start: start, MM: *amount})
	}
	return slots, nil
}
