package homeassistant

import (
	"encoding/json"
	"slices"
	"strings"
)

type tier int

const (
	// The zero value, so an entity whose tier was never decided stays out of reach.
	tierHidden tier = iota
	tierConfirm
	tierDirect
)

const configCategory = "config"

// One person's own data, while the home is shared by the household.
var personalDomains = map[string]bool{
	"calendar":       true,
	"device_tracker": true,
	"person":         true,
	"zone":           true,
}

const companionPlatform = "mobile_app"

// These can wrap anything, or reach someone outside the home.
var confirmedDomains = map[string]bool{
	"automation": true,
	"notify":     true,
	"scene":      true,
	"script":     true,
}

var sensitiveButtonClasses = map[string]bool{"restart": true, "update": true}

type homeEntity struct {
	id          string
	name        string
	domain      string
	platform    string
	category    string
	deviceClass string
	device      string
	area        string
	features    int64
	state       stateObject
	registered  bool
	// Home Assistant hides a switch it shows as something else, such as a lock.
	concealed bool
	// Exposed to Assist under a name no other entity of its domain has.
	exposed         bool
	labelledHidden  bool
	labelledConfirm bool
	tier            tier
	// Assist must not act on it at once; a group takes this from its members.
	guarded bool
}

func (e homeEntity) sensitive() bool {
	return sensitive(e.domain, e.deviceClass)
}

func sensitive(domain, deviceClass string) bool {
	return sensitiveDomains[domain] || (domain == "cover" && sensitiveCoverClasses[deviceClass])
}

func (e homeEntity) decideTier() tier {
	_, parcels := parcelDomains[e.platform]
	switch {
	case e.labelledHidden:
		return tierHidden
	case e.labelledConfirm:
		return tierConfirm
	case e.domain == "calendar", !e.exposed && (parcels || e.platform == companionPlatform || personalDomains[e.domain]):
		return tierHidden
	case e.sensitive():
		return tierConfirm
	case e.exposed:
		return tierDirect
	case !e.registered || e.category == configCategory || confirmedDomains[e.domain] || (e.domain == "switch" && e.concealed) || (e.domain == "button" && sensitiveButtonClasses[e.deviceClass]):
		return tierConfirm
	}
	return tierDirect
}

// A group acts on its members, so it asks first when any of them would. Groups can hold groups.
func raiseGroups(entities map[string]homeEntity) {
	for changed := true; changed; {
		changed = false
		for id, entity := range entities {
			members := entity.state.members()
			raised := entity
			if entity.tier == tierDirect && slices.ContainsFunc(members, func(member string) bool { return entities[member].tier != tierDirect }) {
				raised.tier = tierConfirm
			}
			if slices.ContainsFunc(members, func(member string) bool { return entities[member].guarded }) {
				raised.guarded = true
			}
			if raised.tier != entity.tier || raised.guarded != entity.guarded {
				entities[id] = raised
				changed = true
			}
		}
	}
}

type serviceInfo struct {
	domain string
	name   string
	fields map[string]serviceField
	// Empty for a service that acts on no entity, such as restarting Home Assistant.
	targets []entityFilter
	// Such a service only returns data, which this connector does not read.
	responseOnly bool
}

type serviceField struct {
	required bool
	options  []string
	// Its value names more entities the service acts on.
	entities bool
}

type entityFilter struct {
	domains     []string
	integration string
	classes     []string
	features    []int64
}

func (f entityFilter) accepts(e homeEntity) bool {
	if len(f.domains) > 0 && !slices.Contains(f.domains, e.domain) {
		return false
	}
	if f.integration != "" && f.integration != e.platform {
		return false
	}
	if len(f.classes) > 0 && !slices.Contains(f.classes, e.deviceClass) {
		return false
	}
	return len(f.features) == 0 || slices.ContainsFunc(f.features, func(wanted int64) bool { return e.features&wanted == wanted })
}

func (i serviceInfo) accepts(e homeEntity) bool {
	return !i.responseOnly && slices.ContainsFunc(i.targets, func(filter entityFilter) bool { return filter.accepts(e) })
}

func (i serviceInfo) label(e homeEntity) string {
	if i.domain == e.domain {
		return i.name
	}
	return i.domain + "." + i.name
}

// A service can ask for confirmation where the entity alone does not, never the reverse.
func (i serviceInfo) tierFor(e homeEntity) tier {
	if e.tier != tierDirect {
		return e.tier
	}
	if i.domain != e.domain || (i.domain == "vacuum" && i.name == "send_command") {
		return tierConfirm
	}
	for _, prefix := range []string{"delete", "remove", "clear"} {
		if strings.HasPrefix(i.name, prefix) {
			return tierConfirm
		}
	}
	return tierDirect
}

// Home Assistant writes a selector value either alone or in a list.
type oneOrMany[T any] []T

func (o *oneOrMany[T]) UnmarshalJSON(raw []byte) error {
	var many []T
	if json.Unmarshal(raw, &many) == nil {
		*o = many
		return nil
	}
	var one T
	if err := json.Unmarshal(raw, &one); err != nil {
		return err
	}
	*o = []T{one}
	return nil
}

type listedService struct {
	Fields map[string]json.RawMessage `json:"fields"`
	Target *struct {
		Entity oneOrMany[struct {
			Domain      oneOrMany[string] `json:"domain"`
			Integration string            `json:"integration"`
			DeviceClass oneOrMany[string] `json:"device_class"`
			Features    oneOrMany[int64]  `json:"supported_features"`
		}] `json:"entity"`
	} `json:"target"`
	Response *struct {
		Optional bool `json:"optional"`
	} `json:"response"`
}

func (l listedService) info(domain, name string) serviceInfo {
	info := serviceInfo{domain: domain, name: name, fields: map[string]serviceField{}, responseOnly: l.Response != nil && !l.Response.Optional}
	addFields(info.fields, l.Fields)
	if l.Target != nil {
		for _, filter := range l.Target.Entity {
			info.targets = append(info.targets, entityFilter{domains: filter.Domain, integration: filter.Integration, classes: filter.DeviceClass, features: filter.Features})
		}
	}
	return info
}

// Home Assistant groups advanced fields into sections, which are flattened here.
func addFields(into map[string]serviceField, listed map[string]json.RawMessage) {
	for name, raw := range listed {
		var field struct {
			Fields   map[string]json.RawMessage `json:"fields"`
			Required bool                       `json:"required"`
			Selector struct {
				Entity json.RawMessage `json:"entity"`
				Target json.RawMessage `json:"target"`
				Select struct {
					Options []json.RawMessage `json:"options"`
				} `json:"select"`
			} `json:"selector"`
		}
		_ = json.Unmarshal(raw, &field)
		if field.Fields != nil {
			addFields(into, field.Fields)
			continue
		}
		described := serviceField{required: field.Required, entities: field.Selector.Entity != nil || field.Selector.Target != nil}
		for _, option := range field.Selector.Select.Options {
			var plain string
			var labelled struct {
				Value string `json:"value"`
			}
			if json.Unmarshal(option, &plain) == nil {
				described.options = append(described.options, plain)
			} else if json.Unmarshal(option, &labelled) == nil && labelled.Value != "" {
				described.options = append(described.options, labelled.Value)
			}
		}
		into[name] = described
	}
}
