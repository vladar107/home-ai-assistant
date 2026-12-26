package homesim_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/chart"
	"github.com/vladar107/home-ai-assistant/internal/connectors/homeassistant"
	"github.com/vladar107/home-ai-assistant/internal/testutil/homesim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/simkit"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const seed = `{
  "time_zone": "Europe/Amsterdam",
  "entities": [
    {"entity_id": "light.study_lamp", "name": "Study lamp", "state": "off", "area": "Study", "exposed": true},
    {"entity_id": "sensor.hall_temperature", "name": "Hall temperature", "state": "21.4", "unit": "°C",
      "device_class": "temperature", "area": "Hall", "exposed": true,
      "statistics": [{"start": "2026-03-09T00:00:00Z", "mean": 20.5, "min": 19, "max": 22},
                     {"start": "2026-03-10T00:00:00Z", "mean": 21.5, "min": 20, "max": 23}]},
    {"entity_id": "vacuum.hall_robot", "name": "Hall robot", "state": "docked", "area": "Hall", "exposed": true,
      "device": "Hall robot", "integration": "acme_robots", "supported_features": 8192,
      "attributes": {"schedule": "Mon 09:00; Thu 09:00"}},
    {"entity_id": "button.robot_reset_filter", "name": "Reset filter", "state": "unknown",
      "device": "Hall robot", "integration": "acme_robots", "category": "diagnostic"},
    {"entity_id": "button.robot_reset_brush", "name": "Reset brush", "state": "unknown",
      "device": "Hall robot", "integration": "acme_robots", "category": "diagnostic"},
    {"entity_id": "sensor.robot_filter_left", "name": "Filter left", "state": "4", "unit": "%",
      "device": "Hall robot", "integration": "acme_robots", "category": "diagnostic"},
    {"entity_id": "number.robot_volume", "name": "Robot voice volume", "state": "30",
      "device": "Hall robot", "integration": "acme_robots", "category": "config"},
    {"entity_id": "switch.study_heater", "name": "Study heater", "state": "off", "area": "Study", "labels": ["assistant-hidden"]},
    {"entity_id": "script.good_night", "name": "Good night", "state": "off", "exposed": true},
    {"entity_id": "calendar.bins", "name": "Bin days", "state": "off", "exposed": true},
    {"entity_id": "lock.garden_gate", "name": "Garden gate", "state": "locked", "labels": ["assistant-confirm"]}
  ],
  "tools": [
    {"name": "intent__HassTurnOn", "description": "Turns on a device or entity.",
      "input_schema": {"type": "object", "properties": {"name": {"type": "string"}}},
      "answer": "Turned on.", "effects": [{"entity_id": "light.study_lamp", "state": "on"}]}
  ],
  "services": [
    {"domain": "lock", "services": {"unlock": []}},
    {"domain": "button", "services": {"press": {"effects": [
      {"when": {"entity_id": "button.robot_reset_filter"}, "entity_id": "sensor.robot_filter_left", "state": "100"}]}}},
    {"domain": "number", "services": {"set_value": ["value"]}},
    {"domain": "vacuum", "services": {
      "start": {"target": [{"domain": ["vacuum"], "supported_features": [8192]}]},
      "locate": {"target": [{"domain": ["vacuum"], "supported_features": [512]}]}}},
    {"domain": "acme_robots", "services": {"delete_map": {"fields": ["map_id"], "target": [{"integration": "acme_robots", "domain": ["vacuum"]}]}}},
    {"domain": "other_robots", "services": {"spin": {"target": [{"integration": "other_robots", "domain": ["vacuum"]}]}}},
    {"domain": "homeassistant", "services": {"restart": {"target": []}}}
  ]
}`

func fixture(t *testing.T) (*homeassistant.Service, *homesim.Server) {
	t.Helper()
	now := func() time.Time { return time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC) }
	fake := homesim.New(t, json.RawMessage(seed), now)
	service, err := homeassistant.NewService(homeassistant.Config{Token: fake.Token(), BaseURL: fake.URL(), Now: now},
		simkit.AlwaysOn{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return service, fake
}

func call(t *testing.T, service *homeassistant.Service, name, arguments string) tools.Result {
	t.Helper()
	result, err := service.Execute(t.Context(), "alice", tools.Call{Name: name, Arguments: json.RawMessage(arguments)})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("%s failed: %s", name, result.Text)
	}
	return result
}

func TestToolsAndDevicesComeFromSeed(t *testing.T) {
	service, _ := fixture(t)
	contribution, err := service.Contribute(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, definition := range contribution.Definitions {
		names = append(names, definition.Name)
	}
	for _, want := range []string{"ha_get_live_context", "ha_turn_on", "ha_history"} {
		if !slices.Contains(names, want) {
			t.Errorf("tools %v lack %s", names, want)
		}
	}
	live := call(t, service, "ha_get_live_context", `{}`).Text
	for _, want := range []string{"Study lamp", "Hall robot", "Mon 09:00; Thu 09:00"} {
		if !strings.Contains(live, want) {
			t.Errorf("live context lacks %q:\n%s", want, live)
		}
	}
	for _, unwanted := range []string{"Garden gate", "Good night", "Bin days"} {
		if strings.Contains(live, unwanted) {
			t.Errorf("the live context shows %q, which Home Assistant leaves out:\n%s", unwanted, live)
		}
	}
}

func TestActionChangesState(t *testing.T) {
	service, fake := fixture(t)
	if text := call(t, service, "ha_turn_on", `{"name":"Study lamp"}`).Text; text != "Turned on." {
		t.Fatalf("got %q", text)
	}
	if state, _ := fake.State("light.study_lamp"); state != "on" {
		t.Fatalf("state = %q", state)
	}
	if calls := fake.Calls(); len(calls) == 0 || calls[len(calls)-1].Tool != "intent__HassTurnOn" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestHistoryAndTrendFromSeededStatistics(t *testing.T) {
	service, _ := fixture(t)
	if text := call(t, service, "ha_history", `{"name":"Hall temperature","period":"all"}`).Text; !strings.Contains(text, "mean: 21") {
		t.Errorf("history lacks the mean:\n%s", text)
	}
	if text := call(t, service, "ha_history", `{"name":"Hall temperature","period":"last_7_days","points":"day"}`).Text; !strings.Contains(text, "2026-03-10: 21.5 °C") {
		t.Errorf("trend lacks the seeded day:\n%s", text)
	}
}

func TestChartReadsSeededStatisticsByTheHour(t *testing.T) {
	service, _ := fixture(t)
	fetched, err := service.ChartSeries(t.Context(), chart.HomeQuery{Sensor: "Hall temperature", Period: "this_week", Resolution: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fetched.Points) != 2 || fetched.Points[1].Value != 21.5 {
		t.Errorf("points = %+v", fetched.Points)
	}
}

func lineOf(t *testing.T, text, part string) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, part) {
			return line
		}
	}
	t.Fatalf("no line has %q:\n%s", part, text)
	return ""
}

func TestDevicesCarryTheSeededRegistry(t *testing.T) {
	service, _ := fixture(t)
	// The button has no area of its own, so only its device's area can match.
	found := call(t, service, "ha_devices", `{"query":"hall reset filter"}`).Text
	if line := lineOf(t, found, "button.robot_reset_filter"); strings.Contains(line, "asks first") || !strings.Contains(line, "Hall") {
		t.Errorf("reset button: %q", line)
	}
	if !strings.Contains(found, "press") {
		t.Errorf("the button's service is missing:\n%s", found)
	}
	for query, id := range map[string]string{"voice volume": "number.robot_volume", "garden": "lock.garden_gate"} {
		if line := lineOf(t, call(t, service, "ha_devices", `{"query":"`+query+`"}`).Text, id); !strings.Contains(line, "asks first") {
			t.Errorf("%s: %q", id, line)
		}
	}
	for _, arguments := range []string{`{}`, `{"query":"study"}`, `{"query":"heater"}`} {
		if text := call(t, service, "ha_devices", arguments).Text; strings.Contains(text, "heater") {
			t.Errorf("%s shows an entity labelled hidden:\n%s", arguments, text)
		}
	}
}

func TestServicesReachOnlyTheirSeededTargets(t *testing.T) {
	service, _ := fixture(t)
	found := call(t, service, "ha_devices", `{"query":"vacuum.hall_robot"}`).Text
	for _, want := range []string{"start", "acme_robots.delete_map (map_id)"} {
		if !strings.Contains(found, want) {
			t.Errorf("services lack %q:\n%s", want, found)
		}
	}
	for _, unwanted := range []string{"locate", "spin", "restart", "press", "unlock"} {
		if strings.Contains(found, unwanted) {
			t.Errorf("services include %q, which does not target the vacuum:\n%s", unwanted, found)
		}
	}
}

func TestServiceCallAppliesTheEffectsForItsArguments(t *testing.T) {
	service, fake := fixture(t)
	for _, step := range []struct{ button, left string }{{"button.robot_reset_brush", "4"}, {"button.robot_reset_filter", "100"}} {
		call(t, service, "ha_service_call", `{"entity_id":"`+step.button+`","service":"press"}`)
		if state, _ := fake.State("sensor.robot_filter_left"); state != step.left {
			t.Errorf("after %s the filter is %q, want %q", step.button, state, step.left)
		}
	}
	calls := fake.Calls()
	if len(calls) == 0 || calls[len(calls)-1].Tool != "service:button.press" {
		t.Errorf("calls = %+v", calls)
	}
	if line := lineOf(t, call(t, service, "ha_devices", `{"query":"filter left"}`).Text, "sensor.robot_filter_left"); !strings.Contains(line, "100") {
		t.Errorf("the changed state is not read back: %q", line)
	}
}

func TestSeedKeepsItsServicesWhenEncodedAgain(t *testing.T) {
	var parsed homesim.Seed
	if err := json.Unmarshal([]byte(seed), &parsed); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if err := homesim.Validate(encoded); err != nil {
		t.Fatal(err)
	}
	var again homesim.Seed
	if err := json.Unmarshal(encoded, &again); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed.Services, again.Services) {
		t.Errorf("services changed: %+v, then %+v", parsed.Services, again.Services)
	}
}

func TestValidateRejectsUnknownFieldsAndBadEffects(t *testing.T) {
	if err := homesim.Validate(json.RawMessage(seed)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"entities":[],"nonsense":1}`,
		`{"tools":[{"name":"x","effects":[{"entity_id":"light.none","state":"on"}]}]}`,
		`{"entities":[{"entity_id":"light.a","name":"A"},{"entity_id":"light.a","name":"B"}]}`,
		`{"entities":[{"entity_id":"light.a","name":"A","category":"settings"}]}`,
		`{"services":[{"domain":"light","services":{"turn_on":{"nonsense":1}}}]}`,
		`{"services":[{"domain":"light","services":{"turn_on":{"target":[{"platform":"acme"}]}}}]}`,
		`{"services":[{"domain":"light","services":{"turn_on":{"effects":[{"entity_id":"light.none","state":"on"}]}}}]}`,
	} {
		if err := homesim.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
