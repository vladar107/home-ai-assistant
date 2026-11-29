package bus

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/transit"
)

const (
	// Transitous identifies Dutch GTFS objects as the feed's own identifiers behind this prefix,
	// which is how its stops and lines meet the alert feed.
	openOVPrefix = "nl-OpenOV_"

	geocodeTypeAddress = "ADDRESS"
	geocodeTypeStop    = "STOP"
	homeCountry        = "NL"
	modeWalk           = "WALK"

	// Transitous gives the gemeente as admin level 8 and the woonplaats as 10; lower levels are the
	// country and province, higher ones districts and neighbourhoods.
	townLevelLow  = 8
	townLevelHigh = 10
)

var (
	postcodePrefix = regexp.MustCompile(`^[0-9]{4} ?[a-z]{2}( |$)`)
	postcode       = regexp.MustCompile(`(?i)\b[0-9]{4} ?[a-z]{2}\b`)

	homeCountryNames = []string{"netherlands", "the netherlands", "nederland", "nl"}
)

type place struct {
	name     string
	lat, lon float64
	// group is the directory stop the place was resolved to, if it was one.
	group *stopGroup
}

func (p place) coordinates() string {
	return strconv.FormatFloat(p.lat, 'f', 6, 64) + "," + strconv.FormatFloat(p.lon, 'f', 6, 64)
}

type planStop struct {
	Name               string  `json:"name"`
	StopID             string  `json:"stopId"`
	Lat                float64 `json:"lat"`
	Lon                float64 `json:"lon"`
	Departure          string  `json:"departure"`
	ScheduledDeparture string  `json:"scheduledDeparture"`
	Arrival            string  `json:"arrival"`
	ScheduledArrival   string  `json:"scheduledArrival"`
	Track              string  `json:"track"`
	ScheduledTrack     string  `json:"scheduledTrack"`
	Cancelled          bool    `json:"cancelled"`
}

type planLeg struct {
	Mode               string   `json:"mode"`
	From               planStop `json:"from"`
	To                 planStop `json:"to"`
	Duration           int      `json:"duration"`
	StartTime          string   `json:"startTime"`
	EndTime            string   `json:"endTime"`
	ScheduledStartTime string   `json:"scheduledStartTime"`
	ScheduledEndTime   string   `json:"scheduledEndTime"`
	RealTime           bool     `json:"realTime"`
	Headsign           string   `json:"headsign"`
	RouteID            string   `json:"routeId"`
	RouteShortName     string   `json:"routeShortName"`
	DisplayName        string   `json:"displayName"`
	AgencyName         string   `json:"agencyName"`
	Cancelled          bool     `json:"cancelled"`
}

type itinerary struct {
	Duration  int       `json:"duration"`
	StartTime string    `json:"startTime"`
	EndTime   string    `json:"endTime"`
	Transfers int       `json:"transfers"`
	Legs      []planLeg `json:"legs"`
}

type stopTime struct {
	Place          planStop `json:"place"`
	Mode           string   `json:"mode"`
	RealTime       bool     `json:"realTime"`
	Headsign       string   `json:"headsign"`
	RouteID        string   `json:"routeId"`
	RouteShortName string   `json:"routeShortName"`
	DisplayName    string   `json:"displayName"`
	AgencyName     string   `json:"agencyName"`
	Cancelled      bool     `json:"cancelled"`
	TripCancelled  bool     `json:"tripCancelled"`
}

type stopTimesResponse struct {
	StopTimes []stopTime `json:"stopTimes"`
}

type planResponse struct {
	Itineraries []itinerary `json:"itineraries"`
}

type geocodeMatch struct {
	Type        string        `json:"type"`
	Name        string        `json:"name"`
	Lat         float64       `json:"lat"`
	Lon         float64       `json:"lon"`
	Country     string        `json:"country"`
	Street      string        `json:"street"`
	HouseNumber string        `json:"houseNumber"`
	Areas       []geocodeArea `json:"areas"`
}

type geocodeArea struct {
	Name       string  `json:"name"`
	AdminLevel float64 `json:"adminLevel"`
}

// inTown tells whether the match lies in a town the query names: one of its municipality or
// locality areas, or for a stop the town its own name starts with, equals one of the parts.
func (m geocodeMatch) inTown(parts []string) bool {
	for _, area := range m.Areas {
		if area.AdminLevel >= townLevelLow && area.AdminLevel <= townLevelHigh && slices.Contains(parts, transit.Normalize(area.Name)) {
			return true
		}
	}
	town, _, named := strings.Cut(m.Name, ",")
	return m.Type == geocodeTypeStop && named && slices.Contains(parts, transit.Normalize(town))
}

func (m geocodeMatch) place() place {
	return place{name: clip.Runes(strings.TrimSpace(m.Name), maximumStopRunes), lat: m.Lat, lon: m.Lon}
}

// streetNamed tells whether the words before the match's house number in one of the parts start
// its street, as "some" starts "somestraat", and whether they are the whole street.
func (m geocodeMatch) streetNamed(parts []string) (named, full bool) {
	number := strings.ToLower(strings.TrimSpace(m.HouseNumber))
	street := transit.Normalize(m.Street)
	for _, part := range parts {
		words := strings.Fields(part)
		for index := 1; index < len(words); index++ {
			if words[index] != number {
				continue
			}
			given := strings.Join(words[:index], " ")
			if given == street {
				return true, true
			}
			if strings.HasPrefix(street, given) {
				named = true
			}
		}
	}
	return named, false
}

// numberedAddress finds a Dutch address in a town the query names whose street and house number
// a part gives, preferring the first whose street the part names in full.
func numberedAddress(matches []geocodeMatch, parts []string) (geocodeMatch, bool) {
	var first geocodeMatch
	found := false
	for _, match := range matches {
		if match.Type != geocodeTypeAddress || match.Country != homeCountry || strings.TrimSpace(match.Name) == "" || !match.inTown(parts) {
			continue
		}
		named, full := match.streetNamed(parts)
		if full {
			return match, true
		}
		if named && !found {
			first, found = match, true
		}
	}
	return first, found
}

// queryParts splits a query such as "Street 15, 1234 AB Town" into its normalized comma-separated
// parts without a leading postcode, leaving out parts that are only one; ok is false for a query
// with fewer than two non-empty comma-separated fields, such as one with only a trailing comma.
func queryParts(text string) (parts []string, ok bool) {
	fields := 0
	for field := range strings.SplitSeq(text, ",") {
		if strings.TrimSpace(field) == "" {
			continue
		}
		fields++
		if part := strings.TrimSpace(postcodePrefix.ReplaceAllString(transit.Normalize(field), "")); part != "" {
			parts = append(parts, part)
		}
	}
	if fields < 2 {
		return nil, false
	}
	return parts, true
}

// geocoderQuery rewrites a query such as "Street 15 Town, Netherlands", whose town is glued to the
// street before the home country, as "Street 15, Town": the town rule needs the town as its own
// part, and the geocoder ranks the right street first in that form. Any other query is unchanged.
func geocoderQuery(text string) string {
	fields := strings.Split(text, ",")
	if len(fields) < 2 || !slices.Contains(homeCountryNames, transit.Normalize(fields[len(fields)-1])) {
		return text
	}
	words := strings.Fields(postcode.ReplaceAllString(fields[len(fields)-2], " "))
	number := len(words) - 1
	for number >= 0 && !strings.ContainsFunc(words[number], unicode.IsDigit) {
		number--
	}
	if number <= 0 || number == len(words)-1 {
		return text
	}
	var parts []string
	for _, field := range fields[:len(fields)-2] {
		if field = strings.TrimSpace(field); field != "" {
			parts = append(parts, field)
		}
	}
	parts = append(parts, strings.Join(words[:number+1], " "), strings.Join(words[number+1:], " "))
	return strings.Join(parts, ", ")
}

// plan asks Transitous for itineraries between two places, cached briefly by request.
func (s *Service) plan(ctx context.Context, from, to place, at time.Time, arriveBy bool, limit int) (planResponse, error) {
	query := url.Values{
		"fromPlace":      {from.coordinates()},
		"toPlace":        {to.coordinates()},
		"time":           {at.UTC().Format(time.RFC3339)},
		"numItineraries": {strconv.Itoa(limit)},
	}
	if arriveBy {
		query.Set("arriveBy", "true")
	}
	key := "plan|" + query.Encode()
	if cached, found := s.cached(key); found {
		return cached.(planResponse), nil
	}
	var response planResponse
	if err := s.transitous.getJSON(ctx, "v5/plan", query, &response); err != nil {
		return planResponse{}, err
	}
	s.store(key, response, planLifetime)
	return response, nil
}

// stopTimes asks Transitous for the next departures at a stop, which it reads for all platforms
// of the stop the given one belongs to.
func (s *Service) stopTimes(ctx context.Context, group *stopGroup, at time.Time, limit int) (stopTimesResponse, error) {
	query := url.Values{
		"stopId": {openOVPrefix + group.stopIDs[0]},
		"time":   {at.UTC().Format(time.RFC3339)},
		"n":      {strconv.Itoa(limit)},
	}
	key := "stoptimes|" + query.Encode()
	if cached, found := s.cached(key); found {
		return cached.(stopTimesResponse), nil
	}
	var response stopTimesResponse
	if err := s.transitous.getJSON(ctx, "v5/stoptimes", query, &response); err != nil {
		return stopTimesResponse{}, err
	}
	s.store(key, response, tpcLifetime)
	return response, nil
}

// geocode finds a place the stop directory does not know, such as a railway station or an address,
// preferring a Dutch stop. A query with comma-separated parts takes only a match in a town one of
// them names, and first a Dutch address whose street and house number one of them gives.
func (s *Service) geocode(ctx context.Context, text string) (place, bool, error) {
	text = geocoderQuery(text)
	fields := strings.Split(text, ",")
	for index, field := range fields {
		fields[index] = transit.Normalize(field)
	}
	key := "geocode|" + strings.Join(fields, ",")
	if cached, found := s.cached(key); found {
		match := cached.(place)
		return match, match.name != "", nil
	}
	var matches []geocodeMatch
	if err := s.transitous.getJSON(ctx, "v1/geocode", url.Values{"text": {text}, "language": {"en"}}, &matches); err != nil {
		return place{}, false, err
	}
	parts, townNamed := queryParts(text)
	var chosen place
	if townNamed {
		if address, found := numberedAddress(matches, parts); found {
			chosen = address.place()
		}
	}
	for _, preferred := range []func(geocodeMatch) bool{
		func(m geocodeMatch) bool { return m.Type == geocodeTypeStop && m.Country == homeCountry },
		func(m geocodeMatch) bool { return m.Country == homeCountry },
		func(geocodeMatch) bool { return true },
	} {
		if chosen.name != "" {
			break
		}
		for _, match := range matches {
			if preferred(match) && strings.TrimSpace(match.Name) != "" && (!townNamed || match.inTown(parts)) {
				chosen = match.place()
				break
			}
		}
	}
	s.store(key, chosen, geocodeLifetime)
	return chosen, chosen.name != "", nil
}

func parseUTC(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}
