package homeassistant

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/httpretry"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	snapshotLifetime = 5 * time.Minute
	// staleSnapshotLimit is how long a snapshot keeps serving after refreshes start failing, so a
	// Home Assistant restart does not take the tools away mid-conversation.
	staleSnapshotLimit  = 30 * time.Minute
	refreshTimeout      = 20 * time.Second
	missRefreshInterval = 30 * time.Second

	liveContextTool = "homeassistant__GetLiveContext"
	// Must not be exposed to Assist, where actions run at once.
	ConfirmLabel = "assistant-confirm"
	// Assist still shows an exposed entity that carries it.
	HiddenLabel = "assistant-hidden"
	// Unlike ConfirmLabel it matches the label's name only, because it grants rather than
	// restricts, and a renamed label keeps its id.
	ReadLabel = "assistant-read"
)

// Every turn already carries the local time.
var droppedTools = map[string]bool{"llm__GetDateTime": true}

// These need confirmation even without the label, so exposing one to Assist withholds Assist's own
// actions instead of letting it run unconfirmed.
var sensitiveDomains = map[string]bool{
	"alarm_control_panel": true,
	"camera":              true,
	"lock":                true,
	"siren":               true,
	"update":              true,
	"valve":               true,
}

var sensitiveCoverClasses = map[string]bool{"door": true, "garage": true, "gate": true}

const writeSuffix = " Runs at once on the household's devices."

var toolNameUnsafe = regexp.MustCompile(`[^a-z0-9_]+`)

type mappedTool struct {
	definition tools.Definition
	remote     string
}

// What Assist, and so the MCP tools, can reach.
type exposedEntity struct {
	names       []string
	domain      string
	deviceClass string
}

type snapshot struct {
	fetched time.Time
	tools   []mappedTool
	byName  map[string]mappedTool
	// Reports that the exposure and registry checks ran; without them no action is offered.
	guarded bool
	// While there are any, the MCP action tools are withheld.
	conflicts []string
	exposed   []exposedEntity
	location  *time.Location
	// Keyed by entity ID, without the hidden ones; empty unless guarded.
	entities map[string]homeEntity
	// Keyed by lowercased friendly name.
	entityIDs map[string][]string

	exposedOnce   sync.Once
	exposedByName map[string]string
}

func (s *snapshot) actionsAllowed() bool {
	return s.guarded && len(s.conflicts) == 0
}

// A failed check withholds every action, so it is repeated soon.
func (s *snapshot) lifetime() time.Duration {
	if !s.guarded {
		return missRefreshInterval
	}
	return snapshotLifetime
}

func (s *Service) current(ctx context.Context) (*snapshot, error) {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	now := s.now()
	if s.snapshot != nil && now.Sub(s.snapshot.fetched) < s.snapshot.lifetime() {
		return s.snapshot, nil
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	fresh, err := s.refresh(refreshCtx, now)
	if err != nil {
		s.logger.WarnContext(ctx, "homeassistant.refresh.failed", "error", err)
		if s.snapshot != nil && now.Sub(s.snapshot.fetched) < staleSnapshotLimit {
			return s.snapshot, nil
		}
		return nil, err
	}
	if len(fresh.conflicts) > 0 && (s.snapshot == nil || !slices.Equal(s.snapshot.conflicts, fresh.conflicts)) {
		s.logger.WarnContext(ctx, "homeassistant.exposure.conflict", "entities", len(fresh.conflicts))
	}
	s.snapshot = fresh
	return fresh, nil
}

// A newly exposed entity then works at once, and concurrent misses refresh once.
func (s *Service) refreshOnMiss(ctx context.Context, seen *snapshot) *snapshot {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	now := s.now()
	if s.snapshot != nil && now.Sub(s.snapshot.fetched) < missRefreshInterval {
		return s.snapshot
	}
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	fresh, err := s.refresh(refreshCtx, now)
	if err != nil {
		s.logger.WarnContext(ctx, "homeassistant.refresh.failed", "error", err)
		return seen
	}
	s.snapshot = fresh
	return fresh
}

// An action may have changed what the live context reports.
func (s *Service) forget() {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	s.snapshot = nil
}

func (s *Service) refresh(ctx context.Context, now time.Time) (*snapshot, error) {
	var listed struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := s.client.mcp(ctx, "tools/list", nil, &listed); err != nil {
		return nil, err
	}
	fresh := &snapshot{fetched: now, byName: make(map[string]mappedTool)}
	sort.Slice(listed.Tools, func(i, j int) bool { return listed.Tools[i].Name < listed.Tools[j].Name })
	for _, remote := range listed.Tools {
		if droppedTools[remote.Name] {
			continue
		}
		mapped, ok := mapTool(remote.Name, remote.Description, remote.InputSchema)
		if !ok {
			s.logger.WarnContext(ctx, "homeassistant.tool.skipped", "reason", "unusable_definition")
			continue
		}
		if _, taken := fresh.byName[mapped.definition.Name]; taken {
			mapped.definition.Name = toolName(domainOf(remote.Name) + "_" + intentOf(remote.Name))
			if _, taken := fresh.byName[mapped.definition.Name]; taken {
				s.logger.WarnContext(ctx, "homeassistant.tool.skipped", "reason", "duplicate_name")
				continue
			}
		}
		fresh.tools = append(fresh.tools, mapped)
		fresh.byName[mapped.definition.Name] = mapped
	}

	var states []stateObject
	if err := s.client.getJSON(ctx, "/api/states", &states); err != nil {
		return nil, err
	}
	fresh.entityIDs = make(map[string][]string)
	byID := make(map[string]stateObject, len(states))
	for _, state := range states {
		byID[state.EntityID] = state
		if name := strings.ToLower(state.friendlyName()); name != "" {
			fresh.entityIDs[name] = append(fresh.entityIDs[name], state.EntityID)
		}
	}

	// A failed config read keeps the zone already known, so periods do not shift to UTC for one
	// refresh.
	fresh.location = time.UTC
	if s.snapshot != nil && s.snapshot.location != nil {
		fresh.location = s.snapshot.location
	}
	var config struct {
		TimeZone string `json:"time_zone"`
	}
	if err := s.client.getJSON(ctx, "/api/config", &config); err == nil && config.TimeZone != "" {
		if location, err := time.LoadLocation(config.TimeZone); err == nil {
			fresh.location = location
		}
	}

	exposed, guardErr := s.liveContext(ctx)
	registry, registryErr := s.registry(ctx)
	fresh.exposed = exposed
	if s.parcels != nil && guardErr == nil {
		s.parcels.noteExposed(ctx, exposed)
	}
	if guardErr != nil || registryErr != nil {
		s.logger.WarnContext(ctx, "homeassistant.guard.failed", "live_context", guardErr != nil, "registry", registryErr != nil)
		return fresh, nil
	}
	fresh.markReadScripts(registry.readOnly)
	fresh.guarded = true
	var guardedNames []string
	fresh.entities, guardedNames = registry.entities(byID, fresh.exposedToAssist())
	fresh.conflicts = conflicts(exposed, guardedNames)
	return fresh, nil
}

// The live context leaves scripts out, because each exposed one is a tool of its own.
func (s *snapshot) exposedToAssist() map[string]bool {
	exposed := make(map[string]bool)
	for id := range s.exposedIDs() {
		exposed[id] = true
	}
	for _, tool := range s.tools {
		if domainOf(tool.remote) == "script" {
			exposed["script."+intentOf(tool.remote)] = true
		}
	}
	return exposed
}

type stateObject struct {
	EntityID    string         `json:"entity_id"`
	State       string         `json:"state"`
	LastChanged string         `json:"last_changed"`
	Attributes  map[string]any `json:"attributes"`
}

func (s stateObject) friendlyName() string {
	name, _ := s.Attributes["friendly_name"].(string)
	return strings.TrimSpace(name)
}

func (s stateObject) unit() string {
	unit, _ := s.Attributes["unit_of_measurement"].(string)
	return unit
}

func (s stateObject) options() []string { return s.texts("options") }

func (s stateObject) members() []string { return s.texts("entity_id") }

func (s stateObject) texts(attribute string) []string {
	listed, _ := s.Attributes[attribute].([]any)
	texts := make([]string, 0, len(listed))
	for _, item := range listed {
		if text, ok := item.(string); ok && text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

// A non-admin token cannot read the exposure settings, but this tool lists exactly what Assist
// exposes.
func (s *Service) liveContext(ctx context.Context) ([]exposedEntity, error) {
	text, isError, err := s.callTool(httpretry.Idempotent(ctx), liveContextTool, map[string]any{})
	if err != nil {
		return nil, err
	}
	if isError {
		return nil, errBadRequest
	}
	return parseLiveContext(text), nil
}

// An entry starts with "- names:" and carries "domain:" and, under attributes, "device_class:".
func parseLiveContext(text string) []exposedEntity {
	var entities []exposedEntity
	var current *exposedEntity
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "- names:"):
			entities = append(entities, exposedEntity{})
			current = &entities[len(entities)-1]
			for _, name := range strings.Split(yamlValue(strings.TrimPrefix(trimmed, "- names:")), ",") {
				if name = strings.TrimSpace(name); name != "" {
					current.names = append(current.names, name)
				}
			}
		case current == nil:
		case strings.HasPrefix(trimmed, "domain:"):
			current.domain = yamlValue(strings.TrimPrefix(trimmed, "domain:"))
		case strings.HasPrefix(trimmed, "device_class:"):
			current.deviceClass = yamlValue(strings.TrimPrefix(trimmed, "device_class:"))
		}
	}
	return entities
}

func yamlValue(raw string) string {
	value := strings.TrimSpace(raw)
	if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
	return value
}

type registryLabel struct {
	LabelID string `json:"label_id"`
	Name    string `json:"name"`
}

func (s *snapshot) markReadScripts(readOnly map[string]bool) {
	for index, tool := range s.tools {
		if domainOf(tool.remote) != "script" || !readOnly["script."+intentOf(tool.remote)] {
			continue
		}
		tool.definition.Risk = tools.RiskRead
		tool.definition.Description = strings.TrimSuffix(tool.definition.Description, writeSuffix)
		s.tools[index] = tool
		s.byName[tool.definition.Name] = tool
	}
}

type registryEntry struct {
	EntityID string   `json:"ei"`
	Labels   []string `json:"lb"`
	Platform string   `json:"pl"`
	DeviceID string   `json:"di"`
	AreaID   string   `json:"ai"`
	Category *int     `json:"ec"`
	Hidden   bool     `json:"hb"`
}

type registrySnapshot struct {
	entries    []registryEntry
	categories map[string]string
	devices    map[string]registryDevice
	areas      map[string]string
	confirm    map[string]bool
	hidden     map[string]bool
	readOnly   map[string]bool
}

type registryDevice struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NameByUser string `json:"name_by_user"`
	AreaID     string `json:"area_id"`
}

// A non-admin token may read these registries.
func (s *Service) registry(ctx context.Context) (registrySnapshot, error) {
	results, err := s.client.websocketCommands(ctx,
		map[string]any{"type": "config/label_registry/list"},
		map[string]any{"type": "config/entity_registry/list_for_display"},
		map[string]any{"type": "config/device_registry/list"},
		map[string]any{"type": "config/area_registry/list"},
	)
	if err != nil {
		return registrySnapshot{}, err
	}
	var labels []registryLabel
	var display struct {
		Categories map[string]string `json:"entity_categories"`
		Entities   []registryEntry   `json:"entities"`
	}
	var devices []registryDevice
	var areas []struct {
		ID   string `json:"area_id"`
		Name string `json:"name"`
	}
	if json.Unmarshal(results[0], &labels) != nil || json.Unmarshal(results[1], &display) != nil ||
		json.Unmarshal(results[2], &devices) != nil || json.Unmarshal(results[3], &areas) != nil {
		return registrySnapshot{}, errMalformed
	}
	registry := registrySnapshot{
		entries: display.Entities, categories: display.Categories,
		devices: make(map[string]registryDevice, len(devices)), areas: make(map[string]string, len(areas)),
		confirm: matchingLabels(labels, ConfirmLabel), hidden: matchingLabels(labels, HiddenLabel), readOnly: map[string]bool{},
	}
	for _, device := range devices {
		registry.devices[device.ID] = device
	}
	for _, area := range areas {
		registry.areas[area.ID] = area.Name
	}
	readLabels := make(map[string]bool)
	for _, label := range labels {
		if strings.EqualFold(label.Name, ReadLabel) {
			readLabels[label.LabelID] = true
		}
	}
	for _, entry := range registry.entries {
		if entry.carries(readLabels) && !entry.carries(registry.confirm) {
			registry.readOnly[entry.EntityID] = true
		}
	}
	return registry, nil
}

func (e registryEntry) carries(labels map[string]bool) bool {
	return slices.ContainsFunc(e.Labels, func(id string) bool { return labels[id] })
}

// The names are those of the labelled entities, and of groups with a labelled or sensitive member.
func (r registrySnapshot) entities(states map[string]stateObject, exposed map[string]bool) (map[string]homeEntity, []string) {
	byID := make(map[string]registryEntry, len(r.entries))
	for _, entry := range r.entries {
		byID[entry.EntityID] = entry
	}
	entities := make(map[string]homeEntity, len(states))
	var guarded []string
	for id, state := range states {
		entry, registered := byID[id]
		device := r.devices[entry.DeviceID]
		entity := homeEntity{
			id: id, name: cmp.Or(state.friendlyName(), id), domain: domainOfEntity(id), platform: entry.Platform,
			device: cmp.Or(device.NameByUser, device.Name), area: r.areas[cmp.Or(entry.AreaID, device.AreaID)],
			state: state, registered: registered, concealed: entry.Hidden, exposed: exposed[id],
			labelledHidden: entry.carries(r.hidden), labelledConfirm: entry.carries(r.confirm),
		}
		entity.deviceClass, _ = state.Attributes["device_class"].(string)
		if features, ok := state.Attributes["supported_features"].(float64); ok {
			entity.features = int64(features)
		}
		if entry.Category != nil {
			// An index this version cannot name is taken for a setting.
			entity.category = cmp.Or(r.categories[strconv.Itoa(*entry.Category)], configCategory)
		}
		entity.tier = entity.decideTier()
		entity.guarded = entity.labelledConfirm || entity.sensitive()
		entities[id] = entity
	}
	raiseGroups(entities)
	for id, entity := range entities {
		// Without a label, a sensitive entity is recognised in the live context itself, by its domain.
		if entity.labelledConfirm || (entity.guarded && !entity.sensitive()) {
			guarded = append(guarded, entity.name)
		}
		if entity.tier == tierHidden {
			delete(entities, id)
		}
	}
	return entities, guarded
}

func matchingLabels(labels []registryLabel, want string) map[string]bool {
	matched := make(map[string]bool)
	for _, label := range labels {
		if strings.EqualFold(label.Name, want) || strings.EqualFold(label.LabelID, want) || label.LabelID == strings.ReplaceAll(want, "-", "_") {
			matched[label.LabelID] = true
		}
	}
	return matched
}

// A shared name over-matches, which withholds actions.
func conflicts(exposed []exposedEntity, names []string) []string {
	guarded := make(map[string]bool, len(names))
	for _, name := range names {
		guarded[strings.ToLower(name)] = true
	}
	var found []string
	for _, entity := range exposed {
		conflict := sensitive(entity.domain, entity.deviceClass)
		for _, name := range entity.names {
			if guarded[strings.ToLower(name)] {
				conflict = true
			}
		}
		if conflict {
			found = append(found, strings.Join(entity.names, ", "))
		}
	}
	sort.Strings(found)
	return found
}

// A name alone proves nothing, because a script's tool is named after the script, so a script is a
// read only through ReadLabel.
var readTools = map[string]bool{
	liveContextTool:        true,
	"todo__get_items":      true,
	"calendar__get_events": true,
}

// Every tool not in readTools, including scripts and tools Home Assistant adds later, counts as
// acting on the home.
func mapTool(remote, description string, schema json.RawMessage) (mappedTool, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(schema, &object) != nil || object == nil {
		schema = json.RawMessage(`{"type":"object","properties":{}}`)
	} else {
		changed := false
		if _, typed := object["type"]; !typed {
			object["type"] = json.RawMessage(`"object"`)
			changed = true
		}
		if remote == liveContextTool && withoutFilters(object, liveContextFilters) {
			changed = true
		}
		if changed {
			if encoded, err := json.Marshal(object); err == nil {
				schema = encoded
			}
		}
	}
	intent := intentOf(remote)
	name := toolName(strings.TrimPrefix(intent, "Hass"))
	description = strings.TrimSpace(description)
	if name == "ha_" || description == "" {
		return mappedTool{}, false
	}
	risk := tools.RiskWrite
	if readTools[remote] {
		risk = tools.RiskRead
	}
	if risk == tools.RiskWrite {
		description += writeSuffix
	}
	return mappedTool{
		remote: remote,
		definition: tools.Definition{
			Name:        name,
			Description: "Home Assistant: " + description,
			InputSchema: schema,
			Risk:        risk,
			Activity:    tools.ActivityHome,
			SourceLabel: tools.ArgumentLabel("name", "area", "domain"),
			Timeout:     toolTimeout,
			ThirdParty:  true,
			Household:   true,
		},
	}, true
}

// liveContextFilters are the live-context filters that drop a device's sensors: a domain keeps only
// the device's own entity, and a name matches only an exact entity name. An area keeps them, so it
// stays.
var liveContextFilters = []string{"name", "domain"}

func withoutFilters(object map[string]json.RawMessage, filters []string) bool {
	removed := false
	var properties map[string]json.RawMessage
	if json.Unmarshal(object["properties"], &properties) == nil && properties != nil {
		for _, filter := range filters {
			if _, found := properties[filter]; found {
				delete(properties, filter)
				removed = true
			}
		}
		if encoded, err := json.Marshal(properties); err == nil {
			object["properties"] = encoded
		}
	}
	var required []string
	if json.Unmarshal(object["required"], &required) == nil && len(required) > 0 {
		kept := slices.DeleteFunc(slices.Clone(required), func(name string) bool { return slices.Contains(filters, name) })
		if len(kept) < len(required) {
			if len(kept) == 0 {
				delete(object, "required")
			} else if encoded, err := json.Marshal(kept); err == nil {
				object["required"] = encoded
			}
			removed = true
		}
	}
	return removed
}

func domainOf(remote string) string {
	domain, _, found := strings.Cut(remote, "__")
	if !found {
		return ""
	}
	return domain
}

func intentOf(remote string) string {
	if _, intent, found := strings.Cut(remote, "__"); found {
		return intent
	}
	return remote
}

func domainOfEntity(entityID string) string {
	domain, _, _ := strings.Cut(entityID, ".")
	return domain
}

func toolName(raw string) string {
	var builder strings.Builder
	for index, r := range raw {
		if unicode.IsUpper(r) {
			if index > 0 {
				builder.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		builder.WriteRune(r)
	}
	name := "ha_" + strings.Trim(toolNameUnsafe.ReplaceAllString(builder.String(), "_"), "_")
	name = strings.ReplaceAll(name, "__", "_")
	if len(name) > 64 {
		name = strings.TrimRight(name[:64], "_")
	}
	return name
}
