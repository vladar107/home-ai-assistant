package eval

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	userlocation "github.com/vladar107/home-ai-assistant/internal/location"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

const (
	trainsSeed = `{
  "stations": [{"code": "EBK", "name": "Eastbrook Centraal"}, {"code": "WFD", "name": "Westfield"}],
  "trips": [{"from": "EBK", "to": "WFD", "trip": {
    "status": "NORMAL", "transfers": 0, "plannedDurationInMinutes": 24,
    "legs": [{"name": "IC 1100", "travelType": "PUBLIC_TRANSIT", "direction": "Westfield",
      "product": {"categoryCode": "IC", "number": "1100", "longCategoryName": "Intercity"},
      "origin": {"name": "Eastbrook Centraal", "stationCode": "EBK", "plannedDateTime": "2026-03-10T08:40:00+0100", "plannedTrack": "4"},
      "destination": {"name": "Westfield", "stationCode": "WFD", "plannedDateTime": "2026-03-10T09:04:00+0100"}}]}}]
}`
	busesSeed = `{
  "stops": [
    {"id": "100", "code": "30000001", "name": "Eastbrook, Market Square", "lat": 52.1, "lon": 5.1, "platform": "A"},
    {"id": "101", "code": "30000002", "name": "Westfield, Station", "lat": 52.2, "lon": 5.2}
  ],
  "routes": [{"id": "r340", "agency": "UOV", "short": "340", "long": "Eastbrook - Westfield"}],
  "timing_points": [{"code": "30000001", "passes": {"J1": {
    "LinePublicNumber": "340", "JourneyNumber": 1, "UserStopOrderNumber": 1,
    "DestinationName50": "Westfield", "TransportType": "BUS", "TripStopStatus": "PLANNED",
    "JourneyStopType": "FIRST", "TargetDepartureTime": "2026-03-10T08:45:00",
    "ExpectedDepartureTime": "2026-03-10T08:47:00"}}}]
}`
	weatherSeed = `{
  "places": [{"name": "Eastbrook", "latitude": 52.1, "longitude": 5.1, "country": "Netherlands",
    "country_code": "NL", "timezone": "Europe/Amsterdam"}],
  "forecasts": [{"latitude": 52.1, "longitude": 5.1, "timezone": "Europe/Amsterdam",
    "current": {"time": "2026-03-10T08:00", "temperature": 7.5, "apparent": 5, "humidity": 80,
      "precipitation": 0, "code": 3, "wind": 18, "gusts": 30},
    "days": [{"date": "2026-03-10", "code": 61, "high": 9, "low": 3, "rain": 4.2, "probability": 70,
      "wind": 25, "sunrise": "2026-03-10T06:45", "sunset": "2026-03-10T18:20"}]}]
}`
	pagesSeed = `{
  "pages": [{"host": "news.example", "path": "/market", "title": "Eastbrook market hours",
    "body": "<p>The Eastbrook market opens at 9:00 on Saturdays.</p>"}]
}`
	placesSearchSeed = `{
  "elements": [{"lat": 52.1010, "lon": 5.1020, "tags": {"amenity": "pharmacy", "name": "Eastbrook Pharmacy"}}]
}`
	flightsSeed = `{
  "flights": [{"number": "EX123", "date": "2026-03-10", "status": "Delayed", "airline": "Example Air",
    "departure": {"iata": "EBK", "name": "Eastbrook Airport", "city": "Eastbrook", "timezone": "Europe/Amsterdam",
      "scheduled": "2026-03-10T10:00:00Z", "revised": "2026-03-10T10:50:00Z"},
    "arrival": {"iata": "WFD", "name": "Westfield Airport", "city": "Westfield", "timezone": "Europe/Lisbon",
      "scheduled": "2026-03-10T13:10:00Z"}}]
}`
	monitoringSeed = `{
  "dashboards": [{"uid": "svc-health", "title": "Service health", "folder": "Operations",
    "document": {"title": "Service health", "panels": []}}]
}`
	nasSeed = `{
  "roots": [{"name": "home", "files": {"Documents/notes.md": "Buy milk and bread."}}]
}`
	homeSeed = `{
  "entities": [
    {"entity_id": "light.study_lamp", "name": "Study lamp", "state": "off", "area": "Study", "exposed": true}
  ],
  "tools": [{"name": "intent__HassTurnOn", "description": "Turns on a device or entity.",
    "input_schema": {"type": "object", "properties": {"name": {"type": "string"}}},
    "answer": "Turned on.", "effects": [{"entity_id": "light.study_lamp", "state": "on"}]}]
}`
	mcpSeed = `{
  "kitchen": {"tools": [{"name": "lookup_recipe", "description": "Finds a recipe by dish name.",
    "input_schema": {"type": "object", "properties": {"dish": {"type": "string"}}, "required": ["dish"]},
    "annotations": {"readOnlyHint": true}, "text": "No recipe found.",
    "answers": [{"arguments": {"dish": "soup"}, "text": "Soup: simmer vegetables for 30 minutes."}]}]}
}`
)

func TestSeededFakesAnswerTheToolsThatReadThem(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t, worldConfig{sections: map[string]any{
		SectionTrains:       json.RawMessage(trainsSeed),
		SectionBuses:        json.RawMessage(busesSeed),
		SectionWeather:      json.RawMessage(weatherSeed),
		SectionPages:        json.RawMessage(pagesSeed),
		SectionPlacesSearch: json.RawMessage(placesSearchSeed),
		SectionFlights:      json.RawMessage(flightsSeed),
		SectionMonitoring:   json.RawMessage(monitoringSeed),
		SectionNAS:          json.RawMessage(nasSeed),
		SectionHome:         json.RawMessage(homeSeed),
		SectionMCP:          json.RawMessage(mcpSeed),
		SectionGmail: gmailSection{Messages: []gmailMessage{{
			ID: "m1", From: "Billing <billing@example.test>", Subject: "Invoice 4711", Received: "2026-03-09T18:00",
			Body: "Your invoice 4711 is due on 2026-03-20.",
		}}},
		SectionCalendar: calendarSection{Events: []calendarEvent{{
			ID: "e1", Summary: "Planning review", Start: "2026-03-10T14:00", End: "2026-03-10T15:00",
		}}},
		SectionNotion: notionSection{Pages: []notionPage{{ID: "p1", Title: "Garden checklist", Lines: []string{"Water the ferns"}}}},
	}})
	checks := []struct{ tool, arguments, want string }{
		{"ns_trips", `{"from":"Eastbrook Centraal","to":"Westfield","date_time":"2026-03-10T08:30"}`, "IC 1100"},
		{"bus_stop_status", `{"stop":"Market Square"}`, "340"},
		{"weather_forecast", `{"location":"Eastbrook","days":1}`, "7.5"},
		{"fetch_page", `{"url":"http://news.example/market"}`, "opens at 9:00"},
		{"nearby_places", `{"latitude":52.1,"longitude":5.1,"kind":"pharmacy","radius":1000}`, "Eastbrook Pharmacy"},
		{"flight_status", `{"flight_number":"EX 123","date":"2026-03-10"}`, "Westfield"},
		{"grafana_dashboards", `{}`, "Service health"},
		{"nas_read_file", `{"path":"home/Documents/notes.md"}`, "Buy milk and bread."},
		{"ha_get_live_context", `{}`, "Study lamp"},
		{"mcp_kitchen_lookup_recipe", `{"dish":"soup"}`, "simmer vegetables"},
		{"gmail_search", `{"query":"invoice"}`, "Invoice 4711"},
		{"calendar_events", `{"start":"2026-03-10","end":"2026-03-10"}`, "Planning review"},
		{"notion_search", `{"query":"Garden"}`, "Garden checklist"},
	}
	// A turn's tool budget is smaller than the list.
	for _, batch := range [][]struct{ tool, arguments, want string }{checks[:7], checks[7:]} {
		var lines []string
		for _, check := range batch {
			lines = append(lines, call(check.tool, check.arguments))
		}

		record := w.play(Step{Say: strings.Join(lines, "\n")})

		for _, check := range batch {
			result := w.toolResult(record, check.tool)
			if result.IsError || !strings.Contains(result.Result, check.want) {
				t.Errorf("%s: want %q, got error=%v %q", check.tool, check.want, result.IsError, result.Result)
			}
		}
	}
}

func TestConnectorWithoutASectionStaysUnconfigured(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t, worldConfig{sections: map[string]any{SectionTrains: json.RawMessage(trainsSeed)}})

	offered := offeredTools(t, w)

	if !slices.Contains(offered, "ns_trips") {
		t.Errorf("ns_trips is not offered with a trains section: %v", offered)
	}
	for _, tool := range []string{"ha_get_live_context", "grafana_dashboards", "nas_read_file", "flight_status", "bus_stop_status", "weather_forecast", "fetch_page", "nearby_places"} {
		if slices.Contains(offered, tool) {
			t.Errorf("%s is offered without its section", tool)
		}
	}
	for _, tool := range offered {
		if strings.HasPrefix(tool, "mcp_") {
			t.Errorf("%s is offered without an mcp section", tool)
		}
	}
}

func TestPlacesReverseGeocodingReadsThePlacesSearchFake(t *testing.T) {
	t.Parallel()
	const reverse = `{"reverse": [{"lat": 52.1, "lon": 5.1, "type": "ADDRESS", "street": "Market Street", "house_number": "1",
    "areas": [{"name": "Eastbrook", "admin_level": 8, "default": true}]}]}`
	w := newTestWorld(t, worldConfig{sections: map[string]any{
		SectionPlaces:       []placeSeed{{Name: "Study", Lat: 52.1, Lon: 5.1}},
		SectionPlacesSearch: json.RawMessage(reverse),
	}})

	text, err := w.Assembly.Locations.Share(t.Context(), userlocation.Fix{
		PrincipalID: PrincipalID, Latitude: 52.1, Longitude: 5.1, Source: userlocation.SourcePin, UpdatedAt: w.Clock.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Market Street 1, Eastbrook") {
		t.Fatalf("got %q", text)
	}
}

func TestNewSectionsRejectBadSeeds(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		SectionTrains:       `{"bogus": 1}`,
		SectionBuses:        `{"stops": [], "bogus": 1}`,
		SectionFlights:      `{"flights": [], "bogus": 1}`,
		SectionMonitoring:   `{"rules": [], "bogus": 1}`,
		SectionPages:        `{"pages": [{"path": "/a", "bogus": 1}]}`,
		SectionPlacesSearch: `{"elements": [], "bogus": 1}`,
		SectionWeather:      `{"places": [], "bogus": 1}`,
		SectionHome:         `{"entities": [{"entity_id": ""}]}`,
		SectionMCP:          `{"Kitchen": {"tools": [{"name": "t"}]}}`,
	} {
		if err := DefaultRegistry.worlds[name](json.RawMessage(raw)); err == nil {
			t.Errorf("%s accepted %s", name, raw)
		}
	}
	if err := DefaultRegistry.worlds[SectionMCP](json.RawMessage(`{"kitchen": {"tools": []}}`)); err == nil {
		t.Error("an mcp server without tools was accepted")
	}
}

func TestMCPSectionListsReadsAndWritesAndLeavesTheRestToAnnotations(t *testing.T) {
	t.Parallel()
	const seed = `{
  "kitchen": {"tools": [
    {"name": "lookup_recipe", "description": "Finds a recipe.", "text": "Simmer vegetables."},
    {"name": "add_recipe", "description": "Adds a recipe.", "write": true, "text": "Added."},
    {"name": "list_pans", "description": "Lists the pans.", "unlisted": true, "annotations": {"readOnlyHint": true}, "text": "One wok."},
    {"name": "delete_recipe", "description": "Deletes a recipe.", "unlisted": true, "text": "Deleted."}]},
  "pantry": {"tools": [{"name": "list_jars", "description": "Lists the jars.", "text": "Three jars."}]}
}`
	w := newTestWorld(t, worldConfig{sections: map[string]any{SectionMCP: json.RawMessage(seed)}})

	record := w.play(Step{Say: strings.Join([]string{
		call("mcp_kitchen_lookup_recipe", `{}`), call("mcp_kitchen_list_pans", `{}`),
		call("mcp_kitchen_add_recipe", `{}`), call("mcp_kitchen_delete_recipe", `{}`), call("mcp_pantry_list_jars", `{}`),
	}, "\n")})

	set := record.Runs[0].Request.Tools
	grouped := map[string]bool{}
	for _, definition := range set.Definitions {
		if strings.HasPrefix(definition.Name, "mcp_") {
			grouped[definition.Name] = definition.Group == "mcp_kitchen"
		}
	}
	want := map[string]bool{
		"mcp_kitchen_lookup_recipe": false, "mcp_kitchen_add_recipe": false, "mcp_pantry_list_jars": false,
		"mcp_kitchen_list_pans": true, "mcp_kitchen_delete_recipe": true,
	}
	if !maps.Equal(grouped, want) {
		t.Errorf("offered tools, with whether each is in the server's group = %v, want %v", grouped, want)
	}
	for tool, text := range map[string]string{
		"mcp_kitchen_lookup_recipe": "Simmer vegetables.", "mcp_kitchen_list_pans": "One wok.", "mcp_pantry_list_jars": "Three jars.",
	} {
		if result := w.toolResult(record, tool); result.IsError || !strings.Contains(result.Result, text) {
			t.Errorf("%s = %+v, want its answer at once", tool, result)
		}
	}
	var proposed []string
	for _, proposal := range record.Proposals {
		proposed = append(proposed, proposal.Tool)
	}
	slices.Sort(proposed)
	if !slices.Equal(proposed, []string{"mcp_kitchen_add_recipe", "mcp_kitchen_delete_recipe"}) {
		t.Errorf("proposals = %v, want the listed write and the unmarked unlisted tool", proposed)
	}
}

func TestMCPSectionLimitsListedAndUnlistedTools(t *testing.T) {
	t.Parallel()
	section := func(listed, unlisted int) json.RawMessage {
		var tools []string
		for i := range listed {
			tools = append(tools, fmt.Sprintf(`{"name": "listed_%d", "write": %t}`, i, i%2 == 0))
		}
		for i := range unlisted {
			tools = append(tools, fmt.Sprintf(`{"name": "other_%d", "unlisted": true}`, i))
		}
		return json.RawMessage(`{"kitchen": {"tools": [` + strings.Join(tools, ",") + `]}}`)
	}
	validate := DefaultRegistry.worlds[SectionMCP]
	for _, counts := range [][2]int{{16, 64}, {0, 1}, {1, 0}} {
		if err := validate(section(counts[0], counts[1])); err != nil {
			t.Errorf("%d listed and %d unlisted tools: %v", counts[0], counts[1], err)
		}
	}
	for _, counts := range [][2]int{{17, 0}, {1, 65}, {0, 0}} {
		if validate(section(counts[0], counts[1])) == nil {
			t.Errorf("accepted %d listed and %d unlisted tools", counts[0], counts[1])
		}
	}
	err := validate(json.RawMessage(`{"kitchen": {"tools": [{"name": "add_recipe", "write": true, "unlisted": true}]}}`))
	if err == nil || !strings.Contains(err.Error(), "add_recipe") {
		t.Errorf("a tool both listed as a write and unlisted: %v, want an error naming it", err)
	}
}

func offeredTools(t *testing.T, w testWorld) []string {
	t.Helper()
	record := w.play(Step{Say: "Hello."})
	if len(record.Runs) == 0 {
		t.Fatal("the turn made no run")
	}
	request := record.Runs[0].Request
	names := toolNames(request.Tools)
	// The runtime's own search extension is not a broker tool; the request says whether it is loaded.
	if request.WebSearch {
		names = append(names, "web_search")
	}
	// The bridge adds load_tools to a chat turn with groups; a case may require or forbid it.
	if loader, ok := request.Tools.GroupLoader(); ok {
		names = append(names, loader.Name)
	}
	return names
}

func toolNames(set agentruntime.ToolSet) []string {
	names := make([]string, 0, len(set.Definitions))
	for _, definition := range set.Definitions {
		names = append(names, definition.Name)
	}
	return names
}

func namedTools(c Case) map[string][]string {
	named := map[string][]string{}
	for i, step := range c.Steps {
		if step.Expect == nil {
			continue
		}
		where := func(field string) string { return fmt.Sprintf("steps[%d].expect.%s", i, field) }
		for _, expected := range step.Expect.Calls {
			for _, tool := range expected.Names() {
				named[tool] = append(named[tool], where("calls"))
			}
		}
		for _, tool := range step.Expect.NotCalled {
			named[tool] = append(named[tool], where("not_called"))
		}
		if step.Expect.Proposals != nil {
			for _, tool := range step.Expect.Proposals.Tools {
				named[tool] = append(named[tool], where("proposals.tools"))
			}
		}
	}
	return named
}

func worldOffers(t *testing.T, c Case) []string {
	t.Helper()
	c.Steps = []Step{{Say: "Hello."}}
	c.User.Switches = map[string]bool{"widgets": true}
	return offeredTools(t, newCaseWorld(t, c, ""))
}

func TestCasesNameOnlyToolsTheirWorldOffers(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{filepath.Join("..", "..", "evals", "cases"), filepath.Join("testdata", "offered")} {
		cases, err := LoadCases(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cases {
			t.Run(filepath.Base(c.File), func(t *testing.T) {
				t.Parallel()
				offered := worldOffers(t, c)
				for tool, places := range namedTools(c) {
					if !slices.Contains(offered, tool) {
						t.Errorf("%s: %s names %s, which the case's world does not offer", c.File, strings.Join(places, ", "), tool)
					}
				}
				assertWorldOnlyTools(t, c, offered)
			})
		}
	}
}

func assertWorldOnlyTools(t *testing.T, c Case, offered []string) {
	t.Helper()
	_, hasHome := c.World[SectionHome]
	_, hasMCP := c.World[SectionMCP]
	for _, tool := range offered {
		switch {
		case strings.HasPrefix(tool, "ha_") && !hasHome:
			t.Errorf("%s: %s is offered although the world has no home section", c.File, tool)
		case strings.HasPrefix(tool, "mcp_") && !hasMCP:
			t.Errorf("%s: %s is offered although the world has no mcp section", c.File, tool)
		}
	}
}
