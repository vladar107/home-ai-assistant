package homeassistant_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
)

type simEntity struct {
	id, name, state string
	platform        string
	device, area    string
	category        string
	labels          []string
	attributes      map[string]any
	unregistered    bool
	concealed       bool
}

func (s *simulator) add(entities ...simEntity) {
	s.set(func(s *simulator) {
		for _, entity := range entities {
			attributes := map[string]any{"friendly_name": entity.name}
			maps.Copy(attributes, entity.attributes)
			state := entity.state
			if state == "" {
				state = "off"
			}
			s.states = append(s.states, map[string]any{"entity_id": entity.id, "state": state, "attributes": attributes})
			if entity.unregistered {
				continue
			}
			platform := entity.platform
			if platform == "" {
				platform = "example"
			}
			entry := map[string]any{"ei": entity.id, "pl": platform, "lb": append([]string{}, entity.labels...)}
			if entity.device != "" {
				entry["di"] = entity.device
			}
			if entity.area != "" {
				entry["ai"] = entity.area
			}
			if entity.category != "" {
				entry["ec"] = map[string]int{"config": 0, "diagnostic": 1}[entity.category]
			}
			if entity.concealed {
				entry["hb"] = true
			}
			s.registry = append(s.registry, entry)
		}
	})
}

func (s *simulator) expose(name, domain, deviceClass string) {
	entry := fmt.Sprintf("- names: %s\n  domain: %s\n  state: 'off'\n", name, domain)
	if deviceClass != "" {
		entry += "  attributes:\n    device_class: " + deviceClass + "\n"
	}
	s.set(func(s *simulator) { s.liveContext += entry })
}

const robotFeatures = 8192 | 4

func household(exposed ...string) *simulator {
	sim := newSimulator(exposed...)
	service := func(target any, fields map[string]any) map[string]any {
		described := map[string]any{"fields": map[string]any{}}
		if fields != nil {
			described["fields"] = fields
		}
		if target != nil {
			described["target"] = target
		}
		return described
	}
	robot := map[string]any{"entity": []map[string]any{{"integration": "example_robot", "domain": []string{"vacuum"}}}}
	withFeatures := func(domain string, masks ...int) map[string]any {
		return map[string]any{"entity": []map[string]any{{"domain": []string{domain}, "supported_features": masks}}}
	}
	dataOnly := service(robot, nil)
	dataOnly["response"] = map[string]any{"optional": false}
	optionalData := service(targeting("sensor"), nil)
	optionalData["response"] = map[string]any{"optional": true}
	chosen := map[string]any{"required": true, "selector": map[string]any{"select": map[string]any{"options": []any{"soft", map[string]any{"value": "deep", "label": "Deep clean"}}}}}
	advanced := map[string]any{"collapsed": true, "fields": map[string]any{"passes": map[string]any{"selector": map[string]any{"number": map[string]any{"min": 1, "max": 3}}}}}

	sim.set(func(s *simulator) {
		s.services = append(s.services,
			map[string]any{"domain": "homeassistant", "services": map[string]any{
				"restart": service(nil, nil),
				"turn_on": service(map[string]any{"entity": []map[string]any{{}}}, nil),
			}},
			map[string]any{"domain": "recorder", "services": map[string]any{"purge": service(nil, map[string]any{"keep_days": map[string]any{}})}},
			map[string]any{"domain": "backup", "services": map[string]any{"create": service(nil, nil)}},
			map[string]any{"domain": "button", "services": map[string]any{"press": service(targeting("button"), nil)}},
			map[string]any{"domain": "switch", "services": map[string]any{"turn_on": service(targeting("switch"), nil), "turn_off": service(targeting("switch"), nil)}},
			map[string]any{"domain": "select", "services": map[string]any{"select_option": service(targeting("select"), map[string]any{"option": map[string]any{"required": true}})}},
			map[string]any{"domain": "number", "services": map[string]any{"set_value": service(targeting("number"), map[string]any{"value": map[string]any{"required": true}})}},
			map[string]any{"domain": "cover", "services": map[string]any{"open_cover": service(targeting("cover"), nil)}},
			map[string]any{"domain": "valve", "services": map[string]any{"open_valve": service(targeting("valve"), nil)}},
			map[string]any{"domain": "siren", "services": map[string]any{"turn_on": service(targeting("siren"), nil)}},
			map[string]any{"domain": "camera", "services": map[string]any{"turn_off": service(targeting("camera"), nil)}},
			map[string]any{"domain": "update", "services": map[string]any{"install": service(targeting("update"), nil)}},
			map[string]any{"domain": "alarm_control_panel", "services": map[string]any{"alarm_disarm": service(targeting("alarm_control_panel"), nil)}},
			map[string]any{"domain": "automation", "services": map[string]any{"trigger": service(targeting("automation"), nil)}},
			map[string]any{"domain": "script", "services": map[string]any{"turn_on": service(targeting("script"), nil)}},
			map[string]any{"domain": "scene", "services": map[string]any{"turn_on": service(targeting("scene"), nil)}},
			map[string]any{"domain": "notify", "services": map[string]any{"send_message": service(targeting("notify"), map[string]any{"message": map[string]any{"required": true}})}},
			map[string]any{"domain": "person", "services": map[string]any{"refresh": service(targeting("person"), nil)}},
			map[string]any{"domain": "todo", "services": map[string]any{"remove_item": service(targeting("todo"), nil), "add_item": service(targeting("todo"), nil)}},
			map[string]any{"domain": "vacuum", "services": map[string]any{
				"start":            service(withFeatures("vacuum", 8192), nil),
				"send_command":     service(targeting("vacuum"), map[string]any{"command": map[string]any{"required": true}}),
				"clean_everything": service(withFeatures("vacuum", 8192|16), nil),
				"locate":           service(withFeatures("vacuum", 512), nil),
				"stop":             service(withFeatures("vacuum", 512, 4), nil),
				"delete_schedule":  service(targeting("vacuum"), nil),
				"clear_errors":     service(targeting("vacuum"), nil),
			}},
			map[string]any{"domain": "example_robot", "services": map[string]any{
				"clean_zone": service(robot, map[string]any{"style": chosen, "advanced": advanced, "device_id": map[string]any{}}),
				"delete_map": service(robot, nil),
				"get_map":    dataOnly,
			}},
			map[string]any{"domain": "example_other", "services": map[string]any{
				"clean_zone": service(map[string]any{"entity": []map[string]any{{"integration": "example_other", "domain": []string{"vacuum"}}}}, nil),
			}},
			map[string]any{"domain": "media_player", "services": map[string]any{
				"join":  service(targeting("media_player"), map[string]any{"group_members": map[string]any{"required": true, "selector": map[string]any{"entity": map[string]any{"multiple": true, "domain": "media_player"}}}}),
				"speak": service(targeting("media_player"), map[string]any{"speaker": map[string]any{"required": true, "selector": map[string]any{"entity": nil}}}),
				"announce": service(targeting("media_player"), map[string]any{"advanced": map[string]any{"fields": map[string]any{
					"speaker": map[string]any{"selector": map[string]any{"entity": map[string]any{"domain": "media_player"}}},
				}}}),
			}},
			map[string]any{"domain": "sensor", "services": map[string]any{"recalibrate": optionalData}},
		)
		s.devices = append(s.devices,
			map[string]any{"id": "device_robot", "name": "Model 100", "name_by_user": "Floor robot", "area_id": "area_hall"},
			map[string]any{"id": "device_plug", "name": "Desk plug", "name_by_user": nil, "area_id": nil},
			map[string]any{"id": "device_phone", "name": "Pocket phone", "name_by_user": nil, "area_id": nil},
		)
		s.areas = append(s.areas, map[string]any{"area_id": "area_hall", "name": "Hallway"}, map[string]any{"area_id": "area_study", "name": "Study"})
	})
	sim.add(
		simEntity{id: "vacuum.robot", name: "Robot", state: "docked", platform: "example_robot", device: "device_robot", attributes: map[string]any{"supported_features": robotFeatures}},
		simEntity{id: "button.robot_reset_filter", name: "Robot Reset filter", state: "unknown", platform: "example_robot", device: "device_robot", category: "diagnostic"},
		simEntity{id: "button.robot_restart", name: "Robot Reboot", state: "unknown", platform: "example_robot", device: "device_robot", attributes: map[string]any{"device_class": "restart"}},
		simEntity{id: "select.robot_mode", name: "Robot Mode", state: "quiet", platform: "example_robot", device: "device_robot", attributes: map[string]any{"options": []any{"quiet", "strong"}}},
		simEntity{id: "number.robot_volume", name: "Robot Volume", state: "40", platform: "example_robot", device: "device_robot", category: "config", attributes: map[string]any{"min": 5, "max": 95}},
		simEntity{id: "switch.desk_plug", name: "Desk plug", state: "on", device: "device_plug", area: "area_study"},
		simEntity{id: "switch.loose", name: "Loose switch", unregistered: true},
		simEntity{id: "switch.behind_lock", name: "Strike relay", concealed: true},
		simEntity{id: "light.desk", name: "Desk"},
		simEntity{id: "light.shelf", name: "Shelf"},
		simEntity{id: "light.outdoor", name: "Outdoor", labels: []string{"assistant_confirm"}},
		simEntity{id: "cover.blinds", name: "Blinds", attributes: map[string]any{"device_class": "blind"}},
		simEntity{id: "cover.yard_gate", name: "Yard gate", attributes: map[string]any{"device_class": "gate"}},
		simEntity{id: "cover.side_door", name: "Side entrance", attributes: map[string]any{"device_class": "door"}},
		simEntity{id: "valve.water", name: "Water valve"},
		simEntity{id: "siren.attic", name: "Attic siren"},
		simEntity{id: "camera.yard", name: "Yard view"},
		simEntity{id: "update.hub", name: "Hub firmware"},
		simEntity{id: "alarm_control_panel.home", name: "Alarm"},
		simEntity{id: "automation.night", name: "Night routine"},
		simEntity{id: "script.goodnight", name: "Goodnight"},
		simEntity{id: "script.water_plants", name: "Water the plants"},
		simEntity{id: "scene.evening", name: "Evening"},
		simEntity{id: "notify.neighbours", name: "Neighbours"},
		simEntity{id: "todo.shopping", name: "Shopping", state: "3"},
		simEntity{id: "sensor.boiler_pressure", name: "Boiler pressure", state: "1.5", attributes: map[string]any{"unit_of_measurement": "bar"}},
	)
	return sim
}

func lineWith(t *testing.T, text, fragment string) string {
	t.Helper()
	for line := range strings.Lines(text) {
		if strings.Contains(line, fragment) {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("no line has %q:\n%s", fragment, text)
	return ""
}

func (f *fixture) pendingCount() int {
	f.t.Helper()
	records, err := f.state.PendingApprovals(f.t.Context(), "alice", 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(records)
}

func serviceArguments(entityID, service string, data map[string]any) map[string]any {
	arguments := map[string]any{"entity_id": entityID, "service": service}
	if data != nil {
		arguments["data"] = data
	}
	return arguments
}

func servicePath(entityID, service string) string {
	if domain, name, qualified := strings.Cut(service, "."); qualified {
		return "/api/services/" + domain + "/" + name
	}
	domain, _, _ := strings.Cut(entityID, ".")
	return "/api/services/" + domain + "/" + service
}

func wantPost(t *testing.T, post httpCall, entityID, service string, data map[string]any) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(post.body), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"entity_id": entityID}
	maps.Copy(want, data)
	if post.path != servicePath(entityID, service) || !maps.Equal(body, want) {
		t.Fatalf("post = %+v, want %s with %v", post, servicePath(entityID, service), want)
	}
}

func (f *fixture) wantDirect(entityID, service string, data map[string]any) {
	f.t.Helper()
	posted, pending := len(f.sim.posts("/api/services/")), f.pendingCount()
	result := f.call(f.toolSet(), "ha_service_call", serviceArguments(entityID, service, data))
	if result.IsError || !strings.Contains(result.Text, "Done") || strings.Contains(result.Text, approval.ProposedText) {
		f.t.Fatalf("%s on %s = %+v, want it done at once", service, entityID, result)
	}
	posts := f.sim.posts("/api/services/")
	if len(posts) != posted+1 {
		f.t.Fatalf("posts = %+v, want one more than %d", posts, posted)
	}
	wantPost(f.t, posts[posted], entityID, service, data)
	if got := f.pendingCount(); got != pending {
		f.t.Fatalf("%s on %s recorded a proposal", service, entityID)
	}
}

func (f *fixture) wantProposed(entityID, service string, data map[string]any) {
	f.t.Helper()
	posted, pending := len(f.sim.posts("/api/services/")), f.pendingCount()
	result := f.call(f.toolSet(), "ha_service_call", serviceArguments(entityID, service, data))
	if result.IsError || !strings.Contains(result.Text, approval.ProposedText) {
		f.t.Fatalf("%s on %s = %+v, want a proposal", service, entityID, result)
	}
	if posts := f.sim.posts("/api/services/"); len(posts) != posted {
		f.t.Fatalf("%s on %s ran before the confirmation: %+v", service, entityID, posts[posted:])
	}
	if got := f.pendingCount(); got != pending+1 {
		f.t.Fatalf("pending proposals = %d, want %d", got, pending+1)
	}
}

func (f *fixture) wantRefused(entityID, service string, data map[string]any) string {
	f.t.Helper()
	posted, pending := len(f.sim.posts("/api/services/")), f.pendingCount()
	result := f.call(f.toolSet(), "ha_service_call", serviceArguments(entityID, service, data))
	if !result.IsError {
		f.t.Fatalf("%s on %s = %+v, want an error", service, entityID, result)
	}
	if posts := f.sim.posts("/api/services/"); len(posts) != posted {
		f.t.Fatalf("a refused call was posted: %+v", posts[posted:])
	}
	if got := f.pendingCount(); got != pending {
		f.t.Fatal("a refused call recorded a proposal")
	}
	return result.Text
}

// An entry of the live context; name also holds the aliases, as Home Assistant writes them.
type exposedAs struct{ name, domain, deviceClass string }

func TestServiceCallRunsOrAsksByTier(t *testing.T) {
	t.Parallel()
	option := map[string]any{"option": "strong"}
	for _, test := range []struct {
		name            string
		entity, service string
		data            map[string]any
		expose          *exposedAs
		asks            bool
	}{
		{name: "a diagnostic button nobody exposed", entity: "button.robot_reset_filter", service: "press"},
		{name: "a select", entity: "select.robot_mode", service: "select_option", data: option},
		{name: "a light", entity: "light.desk", service: "turn_on"},
		{name: "a light by its qualified service", entity: "light.desk", service: "light.turn_on"},
		{name: "a cover without a sensitive class", entity: "cover.blinds", service: "open_cover"},
		{name: "a service that optionally returns data", entity: "sensor.boiler_pressure", service: "recalibrate"},

		{name: "the confirm label", entity: "light.outdoor", service: "turn_on", asks: true},
		{name: "a lock", entity: "lock.front_door", service: "unlock", asks: true},
		{name: "a gate", entity: "cover.yard_gate", service: "open_cover", asks: true},
		{name: "a door cover", entity: "cover.side_door", service: "open_cover", asks: true},
		{name: "a garage door", entity: "cover.garage_door", service: "open_cover", asks: true},
		{name: "a valve", entity: "valve.water", service: "open_valve", asks: true},
		{name: "a siren", entity: "siren.attic", service: "turn_on", asks: true},
		{name: "a camera", entity: "camera.yard", service: "turn_off", asks: true},
		{name: "firmware", entity: "update.hub", service: "install", asks: true},
		{name: "an alarm", entity: "alarm_control_panel.home", service: "alarm_disarm", asks: true},
		{name: "a setting", entity: "number.robot_volume", service: "set_value", data: map[string]any{"value": 50.0}, asks: true},
		{name: "an entity without a registry entry", entity: "switch.loose", service: "turn_on", asks: true},
		{name: "a switch hidden in Home Assistant", entity: "switch.behind_lock", service: "turn_on", asks: true},
		{name: "a restart button", entity: "button.robot_restart", service: "press", asks: true},
		{name: "an automation", entity: "automation.night", service: "trigger", asks: true},
		{name: "a script that is no Assist tool", entity: "script.goodnight", service: "turn_on", asks: true},
		{name: "a scene", entity: "scene.evening", service: "turn_on", asks: true},
		{name: "a notification", entity: "notify.neighbours", service: "send_message", data: map[string]any{"message": "hi"}, asks: true},

		{name: "an exposed setting", entity: "number.robot_volume", service: "set_value", data: map[string]any{"value": 50.0}, expose: &exposedAs{"Robot Volume", "number", ""}},
		{name: "a script that is an Assist tool", entity: "script.water_plants", service: "turn_on"},
		{name: "an exposed automation", entity: "automation.night", service: "trigger", expose: &exposedAs{"Night routine", "automation", ""}},
		{name: "an exposed lock", entity: "lock.front_door", service: "unlock", expose: &exposedAs{"Front door", "lock", ""}, asks: true},
		{name: "an exposed gate", entity: "cover.yard_gate", service: "open_cover", expose: &exposedAs{"Yard gate", "cover", "gate"}, asks: true},
		{name: "an exposed entity with the confirm label", entity: "light.outdoor", service: "turn_on", expose: &exposedAs{"Outdoor", "light", ""}, asks: true},

		{name: "the robot's own service", entity: "vacuum.robot", service: "start"},
		{name: "a service matching the second feature", entity: "vacuum.robot", service: "stop"},
		{name: "a raw command", entity: "vacuum.robot", service: "send_command", data: map[string]any{"command": "x"}, asks: true},
		{name: "a raw command by its qualified name", entity: "vacuum.robot", service: "vacuum.send_command", data: map[string]any{"command": "x"}, asks: true},
		{name: "the integration's service", entity: "vacuum.robot", service: "example_robot.clean_zone", data: map[string]any{"style": "deep", "passes": 2.0}, asks: true},
		{name: "deleting a map", entity: "vacuum.robot", service: "example_robot.delete_map", asks: true},
		{name: "another domain's service", entity: "light.desk", service: "homeassistant.turn_on", asks: true},
		{name: "a deleting service", entity: "vacuum.robot", service: "delete_schedule", asks: true},
		{name: "a clearing service", entity: "vacuum.robot", service: "clear_errors", asks: true},
		{name: "a removing service", entity: "todo.shopping", service: "remove_item", asks: true},
		{name: "an adding service", entity: "todo.shopping", service: "add_item"},
		{name: "an exposed robot's own service", entity: "vacuum.robot", service: "start", expose: &exposedAs{"Robot", "vacuum", ""}},
		{name: "a raw command to an exposed robot", entity: "vacuum.robot", service: "send_command", data: map[string]any{"command": "x"}, expose: &exposedAs{"Robot", "vacuum", ""}, asks: true},
		{name: "the integration's service on an exposed robot", entity: "vacuum.robot", service: "example_robot.delete_map", expose: &exposedAs{"Robot", "vacuum", ""}, asks: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sim := household()
			if test.expose != nil {
				sim.expose(test.expose.name, test.expose.domain, test.expose.deviceClass)
			}
			f := newFixture(t, sim)
			if !test.asks {
				f.wantDirect(test.entity, test.service, test.data)
				return
			}
			f.wantProposed(test.entity, test.service, test.data)
			record, _ := f.pending()
			if !strings.Contains(record.Summary, test.entity) || strings.Contains(record.Summary, "outside content") {
				t.Fatalf("summary = %q", record.Summary)
			}
			if _, err := f.approval.Press(t.Context(), "alice", approval.ActionConfirm, record.ID); err != nil {
				t.Fatal(err)
			}
			posts := sim.posts("/api/services/")
			if len(posts) != 1 {
				t.Fatalf("posts after the confirmation = %+v", posts)
			}
			wantPost(t, posts[0], test.entity, test.service, test.data)
		})
	}
}

func TestServiceCallRefusesWhatDoesNotTargetTheEntity(t *testing.T) {
	t.Parallel()
	f := newFixture(t, household())
	for name, test := range map[string]struct {
		entity, service string
		data            map[string]any
	}{
		"restarting Home Assistant":              {entity: "light.desk", service: "homeassistant.restart"},
		"purging the history":                    {entity: "light.desk", service: "recorder.purge"},
		"making a backup":                        {entity: "light.desk", service: "backup.create"},
		"a service for another domain":           {entity: "light.desk", service: "lock.unlock"},
		"a service of another integration":       {entity: "vacuum.robot", service: "example_other.clean_zone"},
		"a feature the entity lacks":             {entity: "vacuum.robot", service: "locate"},
		"only a part of the features it needs":   {entity: "vacuum.robot", service: "clean_everything"},
		"a service that only returns data":       {entity: "vacuum.robot", service: "example_robot.get_map"},
		"a service that does not exist":          {entity: "light.desk", service: "explode"},
		"a field the service does not list":      {entity: "light.desk", service: "turn_on", data: map[string]any{"color": "red"}},
		"a second entity in the data":            {entity: "light.desk", service: "turn_on", data: map[string]any{"entity_id": "lock.front_door"}},
		"a second target that the service lists": {entity: "vacuum.robot", service: "example_robot.clean_zone", data: map[string]any{"style": "deep", "device_id": "device_plug"}},
		"an area in the data":                    {entity: "light.desk", service: "turn_on", data: map[string]any{"area_id": "area_hall"}},
		"an entity that does not exist":          {entity: "light.nowhere", service: "turn_on"},
		"a path in the service":                  {entity: "light.desk", service: "../config/reload"},
		"too much data":                          {entity: "select.robot_mode", service: "select_option", data: map[string]any{"option": strings.Repeat("x", 5<<10)}},
	} {
		t.Run(name, func(t *testing.T) { f.wantRefused(test.entity, test.service, test.data) })
	}
}

func TestAServiceFieldNamingEntitiesTakesTheirStrictestTier(t *testing.T) {
	t.Parallel()
	sim := household()
	sim.add(
		simEntity{id: "media_player.study", name: "Study speaker"},
		simEntity{id: "media_player.kitchen", name: "Kitchen speaker"},
		simEntity{id: "media_player.nursery", name: "Nursery speaker", labels: []string{"assistant_confirm"}},
		simEntity{id: "media_player.private", name: "Private speaker", labels: []string{"assistant_hidden"}},
	)
	f := newFixture(t, sim)
	const direct, asks, refused = "direct", "asks", "refused"
	for name, test := range map[string]struct {
		service string
		data    map[string]any
		want    string
	}{
		"a direct one":                     {"speak", map[string]any{"speaker": "media_player.kitchen"}, direct},
		"one that asks":                    {"speak", map[string]any{"speaker": "media_player.nursery"}, asks},
		"a lock":                           {"speak", map[string]any{"speaker": "lock.front_door"}, asks},
		"a hidden one":                     {"speak", map[string]any{"speaker": "media_player.private"}, refused},
		"an unknown one":                   {"speak", map[string]any{"speaker": "media_player.nowhere"}, refused},
		"several in one string":            {"speak", map[string]any{"speaker": "media_player.kitchen, media_player.private"}, refused},
		"not an entity":                    {"speak", map[string]any{"speaker": map[string]any{"id": "media_player.private"}}, refused},
		"one that asks inside a section":   {"announce", map[string]any{"speaker": "media_player.nursery"}, asks},
		"a hidden one inside a section":    {"announce", map[string]any{"speaker": "media_player.private"}, refused},
		"a list with one that asks":        {"join", map[string]any{"group_members": []any{"media_player.kitchen", "media_player.nursery"}}, asks},
		"a list with a hidden one":         {"join", map[string]any{"group_members": []any{"media_player.kitchen", "media_player.private"}}, refused},
		"a hidden one after one that asks": {"join", map[string]any{"group_members": []any{"media_player.nursery", "media_player.private"}}, refused},
	} {
		t.Run(name, func(t *testing.T) {
			switch test.want {
			case direct:
				f.wantDirect("media_player.study", test.service, test.data)
			case asks:
				f.wantProposed("media_player.study", test.service, test.data)
			default:
				f.wantRefused("media_player.study", test.service, test.data)
			}
		})
	}
	t.Run("a list of direct ones", func(t *testing.T) {
		result := f.call(f.toolSet(), "ha_service_call", serviceArguments("media_player.study", "join", map[string]any{"group_members": []string{"media_player.kitchen"}}))
		if result.IsError || !strings.Contains(result.Text, "Done") {
			t.Fatalf("result = %+v", result)
		}
	})
}

func TestAGroupAsksWhenAMemberDoes(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		members map[string][]any
		entity  string
		exposed bool
		asks    bool
	}{
		"direct members":                  {members: map[string][]any{"light.group": {"light.desk", "light.shelf"}}},
		"a member that asks":              {members: map[string][]any{"light.group": {"light.desk", "light.outdoor"}}, asks: true},
		"a hidden member":                 {members: map[string][]any{"light.group": {"light.desk", "light.private"}}, asks: true},
		"a nested member that asks":       {members: map[string][]any{"light.group": {"light.desk", "light.middle"}, "light.middle": {"light.inner"}, "light.inner": {"light.outdoor"}}, asks: true},
		"nested direct members":           {members: map[string][]any{"light.group": {"light.middle"}, "light.middle": {"light.desk"}}},
		"groups that hold each other":     {members: map[string][]any{"light.group": {"light.middle"}, "light.middle": {"light.group", "light.outdoor"}}, asks: true},
		"exposed with a member that asks": {members: map[string][]any{"light.group": {"light.desk", "light.outdoor"}}, exposed: true, asks: true},
		"exposed with a hidden member":    {members: map[string][]any{"light.group": {"light.private"}}, exposed: true, asks: true},
		"exposed with direct members":     {members: map[string][]any{"light.group": {"light.desk"}}, exposed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sim := household()
			sim.add(simEntity{id: "light.private", name: "Private lamp", labels: []string{"assistant_hidden"}})
			for id, members := range test.members {
				sim.add(simEntity{id: id, name: "All of " + id, attributes: map[string]any{"entity_id": members}})
			}
			if test.exposed {
				sim.expose("All of light.group", "light", "")
			}
			f := newFixture(t, sim)
			line := lineWith(t, f.find("light.group"), "(light.group)")
			if strings.Contains(line, "asks first") != test.asks || strings.Contains(line, "rivate") {
				t.Fatalf("listed as %q, want asks first = %v", line, test.asks)
			}
			if test.asks {
				f.wantProposed("light.group", "turn_on", nil)
			} else {
				f.wantDirect("light.group", "turn_on", nil)
			}
		})
	}
}

func TestExposureNeedsEveryNameToLeadToOneEntity(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		// How the live context lists the exposed pump.
		friendly, listed string
		direct           bool
	}{
		"only its name":                                  {"Pump", "Pump", true},
		"an alias no entity has":                         {"Pump", "Pump, Water mover", true},
		"a comma in its name":                            {"Pump, upper", "Pump, upper", true},
		"an alias that is another's name":                {"Pump", "Pump, Child lock", false},
		"a comma in its name and an alias of another's":  {"Pump, upper", "Pump, upper, Child lock", false},
		"a name no entity has and an alias of another's": {"Old pump", "Pump, Child lock", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sim := household()
			sim.add(
				simEntity{id: "switch.pump", name: test.friendly, category: "config"},
				simEntity{id: "switch.child_lock", name: "Child lock", category: "config"},
			)
			sim.expose(test.listed, "switch", "")
			f := newFixture(t, sim)
			f.wantProposed("switch.child_lock", "turn_on", nil)
			if test.direct {
				f.wantDirect("switch.pump", "turn_on", nil)
			}
		})
	}
}

func TestAnAliasNeverRevealsAHiddenEntity(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]string{
		"after the name":            "Tank level, Phone battery",
		"after a name with a comma": "Tank level, upper, Phone battery",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sim := household()
			friendly, _ := strings.CutSuffix(listed, ", Phone battery")
			sim.add(
				simEntity{id: "sensor.tank", name: friendly, state: "3"},
				simEntity{id: "sensor.phone_battery", name: "Phone battery", state: "80", platform: "mobile_app"},
			)
			sim.expose(listed, "sensor", "")
			f := newFixture(t, sim)
			if text := f.find("battery"); strings.Contains(text, "sensor.phone_battery") {
				t.Fatalf("listed:\n%s", text)
			}
			wantError(t, f.call(f.toolSet(), "ha_history", map[string]any{"name": "Phone battery", "period": "today"}), "No sensor has that name")
			if result := f.call(f.toolSet(), "ha_history", map[string]any{"name": friendly, "period": "today"}); result.IsError {
				t.Fatalf("the exposed sensor = %+v", result)
			}
		})
	}
}

func TestServiceCallReportsAFailureOfHomeAssistant(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"refused": http.StatusBadRequest, "broken": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sim := household()
			sim.set(func(s *simulator) { s.serviceStatus = status })
			f := newFixture(t, sim)
			result := f.call(f.toolSet(), "ha_service_call", serviceArguments("light.desk", "turn_on", nil))
			if !result.IsError || strings.Contains(result.Text, "Done") {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestServiceCallGoesByTheCurrentAvailabilityNotTheSnapshots(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		entity, service string
		want            func(*fixture, string, string, map[string]any)
	}{
		"direct":      {"light.desk", "turn_on", (*fixture).wantDirect},
		"asked first": {"cover.yard_gate", "open_cover", (*fixture).wantProposed},
	} {
		for direction, states := range map[string][2]string{
			"became unavailable": {"off", "unavailable"},
			"came back":          {"unavailable", "off"},
			"stayed unavailable": {"unavailable", "unavailable"},
		} {
			t.Run(name+" "+direction, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t, household())
				setEntity(f, test.entity, states[0], start)
				f.toolSet()
				setEntity(f, test.entity, states[1], start)
				if states[1] != "unavailable" {
					test.want(f, test.entity, test.service, nil)
				} else if text := f.wantRefused(test.entity, test.service, nil); !strings.Contains(text, "unavailable") {
					t.Fatalf("text = %q", text)
				}
				if got := f.sim.listRequests(); states[1] == "unavailable" && got != 1 {
					t.Fatalf("the snapshot was read %d times, so it was not stale", got)
				}
			})
		}
	}
}

func TestServiceCallNamesAMissingRequiredField(t *testing.T) {
	t.Parallel()
	f := newFixture(t, household())
	f.sim.add(simEntity{id: "media_player.study", name: "Study speaker"})
	for name, test := range map[string]struct {
		entity, service string
		data            map[string]any
		field           string
	}{
		"direct":                 {"select.robot_mode", "select_option", nil, "option"},
		"direct with empty data": {"select.robot_mode", "select_option", map[string]any{}, "option"},
		"asked first":            {"number.robot_volume", "set_value", nil, "value"},
		"with an optional field": {"vacuum.robot", "example_robot.clean_zone", map[string]any{"passes": 2}, "style"},
		"naming another entity":  {"media_player.study", "speak", nil, "speaker"},
		"a notification":         {"notify.neighbours", "send_message", nil, "message"},
	} {
		t.Run(name, func(t *testing.T) {
			if text := f.wantRefused(test.entity, test.service, test.data); !strings.Contains(text, "field "+test.field) {
				t.Fatalf("text = %q, want it to name %s", text, test.field)
			}
		})
	}
	f.wantDirect("media_player.study", "announce", nil)
}

func TestAnExposedGroupWithAGuardedMemberWithholdsAssistsActions(t *testing.T) {
	t.Parallel()
	const group = "Everything"
	for name, test := range map[string]struct {
		groups    map[string][]any
		id        string
		unexposed bool
		withholds bool
		groupAsks bool
	}{
		"a labelled member":                 {groups: map[string][]any{"light.group": {"light.desk", "light.outdoor"}}, withholds: true, groupAsks: true},
		"a gate":                            {groups: map[string][]any{"cover.group": {"cover.blinds", "cover.yard_gate"}}, withholds: true, groupAsks: true},
		"a lock behind another group":       {groups: map[string][]any{"switch.group": {"switch.inner"}, "switch.inner": {"switch.innermost"}, "switch.innermost": {"lock.front_door"}}, withholds: true, groupAsks: true},
		"a labelled member two levels down": {groups: map[string][]any{"light.group": {"light.desk", "light.inner"}, "light.inner": {"light.outdoor"}}, withholds: true, groupAsks: true},
		"only settings":                     {groups: map[string][]any{"switch.group": {"switch.child_lock"}}, groupAsks: true},
		"only everyday entities":            {groups: map[string][]any{"light.group": {"light.desk", "light.shelf"}}},
		"a labelled member, unexposed":      {groups: map[string][]any{"light.group": {"light.outdoor"}}, unexposed: true, groupAsks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sim := household(livingTV)
			sim.add(simEntity{id: "switch.child_lock", name: "Child lock", category: "config"})
			exposedID := ""
			for id, members := range test.groups {
				entity := simEntity{id: id, name: "Part " + id, attributes: map[string]any{"entity_id": members}}
				if strings.HasSuffix(id, ".group") {
					exposedID, entity.name = id, group
				}
				sim.add(entity)
			}
			domain, _, _ := strings.Cut(exposedID, ".")
			if !test.unexposed {
				sim.expose(group, domain, "")
			}
			f := newFixture(t, sim)
			set := f.toolSet()
			var conflicts []string
			if test.withholds {
				conflicts = []string{group}
				wantTools(t, set, []string{"ha_service_call", "ha_devices"}, actionTools...)
				wantError(t, f.call(set, "ha_turn_on", map[string]any{"name": group}), "available")
				if calls := turnOnCalls(sim); len(calls) != 0 {
					t.Fatalf("calls = %+v", calls)
				}
			} else {
				wantTools(t, set, append(slices.Clone(actionTools), "ha_service_call"))
			}
			if exposure := f.service.Exposure(t.Context()); !exposure.Checked || !slices.Equal(exposure.Conflicts, conflicts) {
				t.Fatalf("exposure = %+v, want the conflicts %v", exposure, conflicts)
			}
			f.wantDirect("light.desk", "turn_on", nil)
			service := "turn_on"
			if domain == "cover" {
				service = "open_cover"
			}
			if test.groupAsks {
				f.wantProposed(exposedID, service, nil)
			} else {
				f.wantDirect(exposedID, service, nil)
			}
		})
	}
}

func TestDirectServiceCallAfterOutsideContentIsProposed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, household())
	f.service.SetExposure(&externalFlag{external: true})
	f.wantProposed("button.robot_reset_filter", "press", nil)
	record, _ := f.pending()
	if !strings.Contains(record.Summary, "Robot Reset filter") || !strings.Contains(record.Summary, "I read outside content in this conversation") {
		t.Fatalf("summary = %q", record.Summary)
	}
	if _, err := f.approval.Press(t.Context(), "alice", approval.ActionConfirm, record.ID); err != nil {
		t.Fatal(err)
	}
	posts := f.sim.posts("/api/services/")
	if len(posts) != 1 {
		t.Fatalf("posts = %+v", posts)
	}
	wantPost(t, posts[0], "button.robot_reset_filter", "press", nil)
}

func TestAProposalStoredBeforeTheChangeStillRuns(t *testing.T) {
	t.Parallel()
	sim := household()
	sim.labelFrontDoor()
	f := newFixture(t, sim)
	record := approval.Record{PrincipalID: "alice", Tool: "ha_service_call", Arguments: json.RawMessage(`{"entity_id":"lock.front_door","service":"unlock","data":{"code":"1234"}}`)}
	if _, err := f.service.ExecuteApproved(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	posts := sim.posts("/api/services/")
	if len(posts) != 1 {
		t.Fatalf("posts = %+v", posts)
	}
	wantPost(t, posts[0], "lock.front_door", "unlock", map[string]any{"code": "1234"})
}

func (f *fixture) find(query string) string {
	f.t.Helper()
	result := f.call(f.toolSet(), "ha_devices", map[string]any{"query": query})
	if result.IsError || !strings.HasPrefix(result.Text, untrustedPrefix) {
		f.t.Fatalf("ha_devices %q = %+v", query, result)
	}
	return result.Text
}

func TestDevicesFindsEntitiesByEveryWord(t *testing.T) {
	t.Parallel()
	f := newFixture(t, household())
	for query, test := range map[string]struct{ found, missing []string }{
		"FILTER robot":     {found: []string{"button.robot_reset_filter"}, missing: []string{"select.robot_mode", "light.desk"}},
		"floor":            {found: []string{"vacuum.robot", "select.robot_mode", "number.robot_volume"}, missing: []string{"switch.desk_plug"}},
		"hallway":          {found: []string{"vacuum.robot"}, missing: []string{"switch.desk_plug", "light.desk"}},
		"study":            {found: []string{"switch.desk_plug"}, missing: []string{"light.desk", "vacuum.robot"}},
		"cover.yard_gate":  {found: []string{"cover.yard_gate"}, missing: []string{"cover.blinds", "camera.yard"}},
		"hallway mode":     {found: []string{"select.robot_mode"}, missing: []string{"number.robot_volume"}},
		"boiler pressure":  {found: []string{"sensor.boiler_pressure"}, missing: []string{"light.desk"}},
		"loose switch":     {found: []string{"switch.loose"}, missing: []string{"switch.desk_plug"}},
		"living tv":        {found: []string{"media_player.living_tv"}, missing: []string{"light.desk"}},
		"reset filter jam": {missing: []string{"button.robot_reset_filter"}},
	} {
		text := f.find(query)
		for _, id := range test.found {
			if !strings.Contains(text, id) {
				t.Errorf("%q lacks %s:\n%s", query, id, text)
			}
		}
		for _, id := range test.missing {
			if strings.Contains(text, id) {
				t.Errorf("%q includes %s:\n%s", query, id, text)
			}
		}
	}
}

func TestDevicesDescribesValuesServicesAndWhatAsksFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t, household())
	text := f.find("robot")
	for fragment, test := range map[string]struct {
		want []string
		asks bool
	}{
		"(select.robot_mode)":         {want: []string{"Robot Mode", "quiet", "strong", "Hallway"}},
		"(number.robot_volume)":       {want: []string{"Robot Volume", "40", "5", "95"}, asks: true},
		"(button.robot_reset_filter)": {want: []string{"Robot Reset filter"}},
		"(button.robot_restart)":      {asks: true},
		"(vacuum.robot)":              {want: []string{"docked"}},
		"press":                       {},
		"select_option":               {want: []string{"option"}},
		"set_value":                   {want: []string{"value"}},
		"vacuum: start":               {},
		"send_command":                {want: []string{"command"}, asks: true},
		"delete_schedule":             {asks: true},
		"example_robot.clean_zone":    {want: []string{"style", "soft", "deep", "passes"}, asks: true},
		"example_robot.delete_map":    {asks: true},
	} {
		line := lineWith(t, text, fragment)
		for _, want := range test.want {
			if !strings.Contains(line, want) {
				t.Errorf("the line of %s lacks %q: %s", fragment, want, line)
			}
		}
		if strings.Contains(line, "asks first") != test.asks {
			t.Errorf("the line of %s asks first = %v, want %v: %s", fragment, !test.asks, test.asks, line)
		}
	}
	for _, unusable := range []string{"restart:", "homeassistant.restart", "purge", "example_other", "locate", "clean_everything", "get_map", "unlock"} {
		if strings.Contains(text, unusable) {
			t.Errorf("a service that cannot be called is listed (%s):\n%s", unusable, text)
		}
	}
}

func TestDevicesListsDevicesWithCountsWithoutAMatch(t *testing.T) {
	t.Parallel()
	sim := household()
	sim.add(
		simEntity{id: "sensor.phone_battery", name: "Phone battery", platform: "mobile_app", device: "device_phone"},
		simEntity{id: "sensor.robot_owner", name: "Robot owner", platform: "example_robot", device: "device_robot", labels: []string{"assistant_hidden"}},
	)
	f := newFixture(t, sim)
	for name, arguments := range map[string]map[string]any{
		"no query":    {},
		"empty query": {"query": "  "},
		"no match":    {"query": "submarine"},
	} {
		result := f.call(f.toolSet(), "ha_devices", arguments)
		if result.IsError {
			t.Fatalf("%s: %+v", name, result)
		}
		if line := lineWith(t, result.Text, "Floor robot"); !strings.Contains(line, "Hallway") || !strings.HasSuffix(line, ": 5") {
			t.Fatalf("%s: the robot is listed as %q, want its 5 visible entities", name, line)
		}
		if line := lineWith(t, result.Text, "Desk plug"); !strings.Contains(line, "Study") || !strings.HasSuffix(line, ": 1") {
			t.Fatalf("%s: the plug is listed as %q", name, line)
		}
		for _, absent := range []string{"Model 100", "phone", "Phone", "owner", "button.robot_reset_filter"} {
			if strings.Contains(result.Text, absent) {
				t.Fatalf("%s: the overview has %q:\n%s", name, absent, result.Text)
			}
		}
	}
}

func TestDevicesSaysHowMuchAWideQueryLeavesOut(t *testing.T) {
	t.Parallel()
	sim := newSimulator()
	for index := range 900 {
		sim.add(simEntity{id: fmt.Sprintf("light.strip_%03d", index), name: fmt.Sprintf("Strip %03d", index)})
	}
	f := newFixture(t, sim)
	text := f.find("strip")
	shown := strings.Count(text, "(light.strip_")
	if shown == 0 || shown == 900 || !strings.Contains(text, fmt.Sprintf("%d more", 900-shown)) {
		t.Fatalf("%d of 900 shown, and the text does not say how many are left out:\n%s", shown, text)
	}
}

func TestDevicesRefreshesForANewEntityAndAfterAnAction(t *testing.T) {
	t.Parallel()
	sim := household()
	f := newFixture(t, sim)
	f.find("desk")
	sim.add(simEntity{id: "fan.attic", name: "Attic fan"})
	f.clock.advance(time.Minute)
	if text := f.find("attic fan"); !strings.Contains(text, "fan.attic") {
		t.Fatalf("a new entity is not found:\n%s", text)
	}

	f.wantDirect("select.robot_mode", "select_option", map[string]any{"option": "strong"})
	setEntity(f, "select.robot_mode", "strong", start)
	if line := lineWith(t, f.find("robot mode"), "(select.robot_mode)"); !strings.Contains(line, "): strong") {
		t.Fatalf("after the action the mode is listed as %q", line)
	}
}

func TestDevicesReportsTheCurrentStateWithItsUnit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, household())
	if line := lineWith(t, f.find("boiler"), "(sensor.boiler_pressure)"); !strings.Contains(line, "1.5 bar") {
		t.Fatalf("listed as %q", line)
	}
	setEntity(f, "sensor.boiler_pressure", "2.5", start)
	if line := lineWith(t, f.find("boiler"), "(sensor.boiler_pressure)"); !strings.Contains(line, "2.5 bar") {
		t.Fatalf("a change within the snapshot's lifetime is listed as %q", line)
	}
}

func TestDevicesShortensALongListOfOptions(t *testing.T) {
	t.Parallel()
	options := make([]any, 600)
	for index := range options {
		options[index] = fmt.Sprintf("Station number %03d", index)
	}
	sim := household()
	sim.add(simEntity{id: "select.radio_a", name: "Radio station", state: "Station number 000", attributes: map[string]any{"options": options}},
		simEntity{id: "switch.radio_z", name: "Radio power"})
	f := newFixture(t, sim)
	text := f.find("radio")
	if line := lineWith(t, text, "(select.radio_a)"); strings.Contains(line, "Station number 599") || !strings.Contains(line, "Station number 001") || !strings.Contains(line, "more") {
		t.Fatalf("listed as %q", line)
	}
	lineWith(t, text, "(switch.radio_z)")
	lineWith(t, text, "select_option")
	lineWith(t, text, "switch: turn_on")
}

func TestHiddenEntitiesAreOutOfReachOfEveryTool(t *testing.T) {
	t.Parallel()
	for name, entity := range map[string]simEntity{
		"postnl parcel":  {id: "sensor.private_thing", platform: "postnl"},
		"dhl_nl parcel":  {id: "sensor.private_thing", platform: "dhl_nl"},
		"dhl parcel":     {id: "sensor.private_thing", platform: "dhl"},
		"gls parcel":     {id: "sensor.private_thing", platform: "gls"},
		"companion app":  {id: "sensor.private_thing", platform: "mobile_app"},
		"labelled":       {id: "sensor.private_thing", labels: []string{"assistant_hidden"}},
		"both labels":    {id: "light.private_thing", labels: []string{"assistant_confirm", "assistant_hidden"}},
		"a hidden lock":  {id: "lock.private_thing", labels: []string{"assistant_hidden"}},
		"person":         {id: "person.private_thing"},
		"device tracker": {id: "device_tracker.private_thing"},
		"zone":           {id: "zone.private_thing", unregistered: true},
		"calendar":       {id: "calendar.private_thing"},
		// The live context lists it, and still only the confirm label opens it.
		"exposed calendar": {id: "calendar.private_thing"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entity.name, entity.state, entity.device = "Private thing", "7", "device_phone"
			sim := household()
			sim.add(entity)
			if strings.HasPrefix(name, "exposed") {
				sim.expose("Private thing", "calendar", "")
			}
			f := newFixture(t, sim)
			set := f.toolSet()

			for _, query := range []string{"private", entity.id, "pocket phone", ""} {
				result := f.call(set, "ha_devices", map[string]any{"query": query})
				if result.IsError || strings.Contains(result.Text, "rivate") || strings.Contains(result.Text, "Pocket") {
					t.Fatalf("ha_devices %q = %+v", query, result)
				}
			}
			domain, _, _ := strings.Cut(entity.id, ".")
			service := map[string]string{"sensor": "recalibrate", "light": "turn_on", "lock": "unlock", "person": "refresh"}[domain]
			if service == "" {
				service = "homeassistant.turn_on"
			}
			if hidden, missing := f.wantRefused(entity.id, service, nil), f.wantRefused(domain+".nowhere", service, nil); hidden != missing {
				t.Fatalf("the refusal gives the entity away: %q, and %q for one that does not exist", hidden, missing)
			}
			for _, wanted := range []string{"Private thing", "private", entity.id} {
				hidden := f.call(set, "ha_history", map[string]any{"name": wanted, "period": "today"})
				missing := f.call(set, "ha_history", map[string]any{"name": "sensor.nowhere", "period": "today"})
				if !hidden.IsError || hidden.Text != missing.Text {
					t.Fatalf("ha_history %q = %+v, and %+v for one that does not exist", wanted, hidden, missing)
				}
			}
			sim.mu.Lock()
			defer sim.mu.Unlock()
			if len(sim.statCommands) != 0 {
				t.Fatalf("statistics were read: %+v", sim.statCommands)
			}
		})
	}
}

func TestExposingOrLabellingAPersonalEntityKeepsItReachable(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		entity  simEntity
		exposed bool
	}{
		"exposed parcel sensor": {simEntity{id: "sensor.parcel_count", platform: "gls"}, true},
		"exposed phone sensor":  {simEntity{id: "sensor.parcel_count", platform: "mobile_app"}, true},
		"exposed person":        {simEntity{id: "person.parcel_count"}, true},
		"labelled calendar":     {simEntity{id: "calendar.parcel_count", labels: []string{"assistant_confirm"}}, false},
		"labelled phone sensor": {simEntity{id: "sensor.parcel_count", platform: "mobile_app", labels: []string{"assistant_confirm"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.entity.name = "Parcel count"
			sim := household()
			sim.add(test.entity)
			if test.exposed {
				domain, _, _ := strings.Cut(test.entity.id, ".")
				sim.expose("Parcel count", domain, "")
			}
			f := newFixture(t, sim)
			if text := f.find("parcel count"); !strings.Contains(text, test.entity.id) {
				t.Fatalf("not listed:\n%s", text)
			}
		})
	}
}

func TestTheHiddenLabelWinsOverExposure(t *testing.T) {
	t.Parallel()
	sim := household()
	sim.add(simEntity{id: "sensor.private_thing", name: "Private thing", state: "7", labels: []string{"assistant_hidden"}})
	sim.expose("Private thing", "sensor", "")
	f := newFixture(t, sim)
	if text := f.find("private"); strings.Contains(text, "rivate") {
		t.Fatalf("listed:\n%s", text)
	}
	f.wantRefused("sensor.private_thing", "recalibrate", nil)
	wantError(t, f.call(f.toolSet(), "ha_history", map[string]any{"name": "Private thing", "period": "today"}), "No sensor has that name")
}

func TestNoActionWithoutACompleteCheckOfTheHome(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"config/label_registry/list", "config/entity_registry/list_for_display", "config/device_registry/list", "config/area_registry/list"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			sim := household(livingTV, solarToday)
			f := newFixture(t, sim)
			before := f.toolSet()
			wantTools(t, before, append(slices.Clone(actionTools), "ha_devices", "ha_service_call"))
			if !strings.Contains(before.Guidance, "ha_devices") {
				t.Fatalf("guidance = %q", before.Guidance)
			}

			sim.set(func(s *simulator) { s.failing = map[string]bool{command: true} })
			f.clock.advance(6 * time.Minute)
			unchecked := f.toolSet()
			wantTools(t, unchecked, []string{"ha_get_live_context", "ha_history"}, append(slices.Clone(actionTools), "ha_devices", "ha_service_call")...)
			if strings.Contains(unchecked.Guidance, "ha_devices") || strings.Contains(unchecked.Guidance, "ha_service_call") {
				t.Fatalf("guidance names a tool that is not offered: %q", unchecked.Guidance)
			}
			for name, arguments := range map[string]map[string]any{
				"ha_service_call": serviceArguments("light.desk", "turn_on", nil),
				"ha_devices":      {"query": "desk"},
				"ha_turn_on":      {"name": "Living TV"},
			} {
				if result := f.call(before, name, arguments); !result.IsError {
					t.Fatalf("%s = %+v, want an error", name, result)
				}
			}
			if posts := sim.posts("/api/services/"); len(posts) != 0 || len(turnOnCalls(sim)) != 0 || f.pendingCount() != 0 {
				t.Fatalf("something was done or proposed: %+v", posts)
			}

			if result := f.call(before, "ha_history", map[string]any{"name": "Solar production today", "period": "today"}); result.IsError {
				t.Fatalf("the exposed sensor = %+v", result)
			}
			if result := f.call(before, "ha_history", map[string]any{"name": "Boiler pressure", "period": "today"}); !result.IsError {
				t.Fatalf("a sensor that may be hidden = %+v", result)
			}

			sim.set(func(s *simulator) { s.failing = nil })
			checks := sim.listRequests()
			f.clock.advance(29 * time.Second)
			f.toolSet()
			if got := sim.listRequests(); got != checks {
				t.Fatalf("the check was repeated within 30 seconds")
			}
			f.clock.advance(2 * time.Second)
			f.wantDirect("light.desk", "turn_on", nil)
		})
	}
}

func TestHistoryReadsASensorNobodyExposed(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Boiler pressure", "boiler", "sensor.boiler_pressure"} {
		sim := household(solarToday)
		f := newFixture(t, sim)
		result := f.call(f.toolSet(), "ha_history", map[string]any{"name": name, "period": "today"})
		if result.IsError || !strings.Contains(result.Text, "12.5 bar") {
			t.Fatalf("%q = %+v", name, result)
		}
		if asked := sim.statCommands[0]["statistic_id"]; asked != "sensor.boiler_pressure" {
			t.Fatalf("%q read %v", name, asked)
		}
	}
}

func TestHistoryPrefersTheExposedSensorOfATie(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ wanted, read string }{
		"both match in part":           {"solar production", "sensor.solar_production_today"},
		"the unexposed one matches it": {"Solar production forecast", "sensor.solar_production_forecast"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sim := household(solarToday)
			sim.add(simEntity{id: "sensor.solar_production_forecast", name: "Solar production forecast", state: "4"})
			f := newFixture(t, sim)
			if result := f.call(f.toolSet(), "ha_history", map[string]any{"name": test.wanted, "period": "today"}); result.IsError {
				t.Fatalf("result = %+v", result)
			}
			if asked := sim.statCommands[0]["statistic_id"]; asked != test.read {
				t.Fatalf("read %v, want %s", asked, test.read)
			}
		})
	}
}

func TestHistoryTellsSensorsWithOneNameApartByTheirID(t *testing.T) {
	t.Parallel()
	sim := household()
	sim.add(
		simEntity{id: "sensor.cellar_one", name: "Cellar humidity", state: "50"},
		simEntity{id: "sensor.cellar_two", name: "Cellar humidity", state: "60"},
		simEntity{id: "sensor.cellar_private", name: "Cellar humidity", state: "70", labels: []string{"assistant_hidden"}},
	)
	f := newFixture(t, sim)
	set := f.toolSet()
	result := f.call(set, "ha_history", map[string]any{"name": "Cellar humidity", "period": "today"})
	wantError(t, result, "sensor.cellar_one")
	if !strings.Contains(result.Text, "sensor.cellar_two") || strings.Contains(result.Text, "sensor.cellar_private") {
		t.Fatalf("candidates = %s", result.Text)
	}
	if result := f.call(set, "ha_history", map[string]any{"name": "sensor.cellar_two", "period": "today"}); result.IsError {
		t.Fatalf("by ID = %+v", result)
	}
	if asked := sim.statCommands[0]["statistic_id"]; asked != "sensor.cellar_two" {
		t.Fatalf("read %v", asked)
	}
}
