package homeassistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	maximumDataBytes = 4 << 10
	// Above it, matches are listed without their values and services.
	maximumDetailed = 40
	maximumOptions  = 30
	// Two such lists fit one tool result.
	maximumListBytes = 7 << 10
)

var (
	entityIDPattern = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)
	servicePattern  = regexp.MustCompile(`^([a-z0-9_]+\.)?[a-z0-9_]+$`)

	// Home Assistant reads these as more targets, next to the confirmed one.
	targetKeys = map[string]bool{"entity_id": true, "device_id": true, "area_id": true, "floor_id": true, "label_id": true}

	errUnguarded = errors.New("Home Assistant's list of devices could not be checked just now; try again in a minute")
)

var _ approval.Executor = (*Service)(nil)

func (s *Service) ActionTools() []string {
	return []string{toolServiceCall, toolAction}
}

type serviceCallArguments struct {
	EntityID string                     `json:"entity_id"`
	Service  string                     `json:"service"`
	Data     map[string]json.RawMessage `json:"data,omitempty"`
}

func (s *Service) services(ctx context.Context) ([]serviceInfo, error) {
	var listed []struct {
		Domain   string                     `json:"domain"`
		Services map[string]json.RawMessage `json:"services"`
	}
	if err := s.client.getJSON(ctx, "/api/services", &listed); err != nil {
		return nil, err
	}
	var services []serviceInfo
	for _, entry := range listed {
		for name, raw := range entry.Services {
			var service listedService
			// One integration's odd description must not take every other service away.
			if json.Unmarshal(raw, &service) != nil {
				continue
			}
			services = append(services, service.info(entry.Domain, name))
		}
	}
	slices.SortFunc(services, func(a, b serviceInfo) int {
		return cmp.Or(strings.Compare(a.domain, b.domain), strings.Compare(a.name, b.name))
	})
	return services, nil
}

type devicesArguments struct {
	Query string `json:"query"`
}

func (s *Service) devices(ctx context.Context, snap *snapshot, raw json.RawMessage) tools.Result {
	var arguments devicesArguments
	if err := tools.DecodeArguments(raw, &arguments); err != nil {
		return tools.Result{Text: err.Error(), IsError: true}
	}
	if !snap.guarded {
		return failure(errUnguarded)
	}
	words := strings.Fields(strings.ToLower(arguments.Query))
	found := snap.search(words)
	if len(words) > 0 && len(found) == 0 {
		if fresh := s.refreshOnMiss(ctx, snap); fresh != snap && fresh.guarded {
			snap = fresh
			found = snap.search(words)
		}
	}
	if len(found) == 0 {
		text := deviceOverview(snap)
		if len(words) > 0 {
			text = "Nothing matches every word. Names are in the language the household gave them, so search again with a device's name from this list:\n" + text
		}
		return tools.Result{Text: text}
	}
	services, err := s.services(ctx)
	if err != nil {
		return failure(err)
	}
	states, err := s.fetchStates(ctx)
	if err != nil {
		return failure(err)
	}
	for index, entity := range found {
		if state, reported := states[entity.id]; reported {
			found[index].state = state
		}
	}
	return tools.Result{Text: describeDevices(found, services)}
}

// Controls come before what can only be read.
func (s *snapshot) search(words []string) []homeEntity {
	if len(words) == 0 {
		return nil
	}
	var found []homeEntity
	for _, entity := range s.entities {
		text := strings.ToLower(strings.Join([]string{entity.name, entity.device, entity.area, entity.id}, " "))
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(text, word) }) {
			found = append(found, entity)
		}
	}
	slices.SortFunc(found, func(a, b homeEntity) int {
		return cmp.Or(cmp.Compare(readOnlyRank(a), readOnlyRank(b)), strings.Compare(a.id, b.id))
	})
	return found
}

func readOnlyRank(entity homeEntity) int {
	if entity.domain == "sensor" || entity.domain == "binary_sensor" {
		return 1
	}
	return 0
}

func deviceOverview(snap *snapshot) string {
	counts := map[string]int{}
	for _, entity := range snap.entities {
		line := cmp.Or(entity.device, entity.name)
		if entity.area != "" {
			line += " (" + entity.area + ")"
		}
		counts[line]++
	}
	lines := make([]string, 0, len(counts))
	for line, count := range counts {
		lines = append(lines, fmt.Sprintf("- %s: %d", line, count))
	}
	sort.Strings(lines)
	return joinWithin("Devices, with how many controls and readings each has:", lines, "more devices; search by name or area")
}

func describeDevices(found []homeEntity, services []serviceInfo) string {
	detailed := len(found) <= maximumDetailed
	lines := make([]string, 0, len(found))
	accepted := map[string]bool{}
	var acceptedLines []string
	for _, entity := range found {
		line := fmt.Sprintf("- %s (%s): %s", entity.name, entity.id, withUnit(entity.state.State, entity.state.unit()))
		if entity.area != "" && detailed {
			line += "; area " + entity.area
		}
		if entity.tier == tierConfirm {
			line += "; asks first"
		}
		if detailed {
			line += valueRange(entity.state)
			for _, service := range services {
				if !service.accepts(entity) {
					continue
				}
				described := fmt.Sprintf("- %s: %s", entity.domain, describeService(service, entity))
				if !accepted[described] {
					accepted[described] = true
					acceptedLines = append(acceptedLines, described)
				}
			}
		}
		lines = append(lines, line)
	}
	if !detailed {
		return joinWithin("Too many to detail; search again with more words to see values and services:", lines, "more")
	}
	text := joinWithin("Matching controls and readings:", lines, "more; search again with more words")
	if len(acceptedLines) == 0 {
		return text
	}
	return text + "\n" + joinWithin("Services by kind of control, for "+toolServiceCall+" (* is a required field):", acceptedLines, "more services; search again with more words")
}

func valueRange(state stateObject) string {
	if options := state.options(); len(options) > 0 {
		return "; options " + joinOptions(options)
	}
	low, hasLow := state.Attributes["min"].(float64)
	high, hasHigh := state.Attributes["max"].(float64)
	if hasLow && hasHigh {
		return fmt.Sprintf("; from %s to %s", formatNumber(low), formatNumber(high))
	}
	return ""
}

func joinOptions(options []string) string {
	if len(options) > maximumOptions {
		return fmt.Sprintf("%s and %d more", strings.Join(options[:maximumOptions], "|"), len(options)-maximumOptions)
	}
	return strings.Join(options, "|")
}

func describeService(service serviceInfo, entity homeEntity) string {
	text := service.label(entity)
	names := make([]string, 0, len(service.fields))
	for name := range service.fields {
		names = append(names, name)
	}
	sort.Strings(names)
	for index, name := range names {
		field := service.fields[name]
		if field.required {
			names[index] += "*"
		}
		if len(field.options) > 0 {
			names[index] += " " + joinOptions(field.options)
		}
	}
	if len(names) > 0 {
		text += " (" + strings.Join(names, ", ") + ")"
	}
	if entity.tier == tierDirect && service.tierFor(entity) == tierConfirm {
		text += "; asks first"
	}
	return text
}

func joinWithin(heading string, lines []string, rest string) string {
	var builder strings.Builder
	builder.WriteString(heading)
	for index, line := range lines {
		if builder.Len()+len(line) > maximumListBytes {
			fmt.Fprintf(&builder, "\n… and %d %s", len(lines)-index, rest)
			break
		}
		builder.WriteString("\n" + line)
	}
	return builder.String()
}

type serviceCall struct {
	arguments serviceCallArguments
	entity    homeEntity
	service   serviceInfo
	tier      tier
}

func (s *Service) validateServiceCall(ctx context.Context, snap *snapshot, raw json.RawMessage) (serviceCall, error) {
	var call serviceCall
	if err := tools.DecodeArguments(raw, &call.arguments); err != nil {
		return call, err
	}
	arguments := call.arguments
	if !snap.guarded {
		return call, errUnguarded
	}
	if !entityIDPattern.MatchString(arguments.EntityID) || !servicePattern.MatchString(arguments.Service) {
		return call, fmt.Errorf("entity_id and service must be Home Assistant identifiers, such as lock.front_door and unlock")
	}
	entity, known := snap.entities[arguments.EntityID]
	if !known {
		return call, fmt.Errorf("no control has that entity ID; find it with %s", toolDevices)
	}
	// Home Assistant accepts a call to an unavailable entity and does nothing.
	var current stateObject
	if err := s.client.getJSON(ctx, "/api/states/"+entity.id, &current); err != nil {
		return call, err
	}
	if current.State == "unavailable" {
		return call, fmt.Errorf("%s is unavailable in Home Assistant right now, so nothing was done", entity.name)
	}
	call.entity = entity
	encoded, err := json.Marshal(arguments.Data)
	if err != nil || len(encoded) > maximumDataBytes {
		return call, fmt.Errorf("data must be a JSON object of at most %d bytes", maximumDataBytes)
	}
	services, err := s.services(ctx)
	if err != nil {
		return call, err
	}
	domain, name, qualified := strings.Cut(arguments.Service, ".")
	if !qualified {
		domain, name = entity.domain, arguments.Service
	}
	index := slices.IndexFunc(services, func(service serviceInfo) bool {
		return service.domain == domain && service.name == name && service.accepts(entity)
	})
	if index < 0 {
		return call, fmt.Errorf("%s does not accept the service %s; %s lists the ones it does", entity.name, arguments.Service, toolDevices)
	}
	call.service = services[index]
	call.tier = call.service.tierFor(entity)
	for name, field := range call.service.fields {
		if _, given := arguments.Data[name]; field.required && !given {
			return call, fmt.Errorf("%s needs the field %s", arguments.Service, name)
		}
	}
	for key, value := range arguments.Data {
		field, listed := call.service.fields[key]
		if !listed || targetKeys[key] {
			return call, fmt.Errorf("%s does not take the field %s", arguments.Service, key)
		}
		if !field.entities {
			continue
		}
		var named oneOrMany[string]
		if json.Unmarshal(value, &named) != nil {
			return call, fmt.Errorf("%s takes an entity ID or a list of them", key)
		}
		for _, id := range named {
			other, known := snap.entities[id]
			if !known {
				return call, fmt.Errorf("no control has the entity ID in %s; find it with %s", key, toolDevices)
			}
			call.tier = min(call.tier, other.tier)
		}
	}
	return call, nil
}

func (s *Service) serviceCall(ctx context.Context, principalID string, snap *snapshot, raw json.RawMessage) (tools.Result, error) {
	call, err := s.validateServiceCall(ctx, snap, raw)
	if err != nil {
		return tools.Result{}, err
	}
	outside := s.exposure != nil && s.exposure.External(ctx, principalID)
	if outside || call.tier != tierDirect {
		text, err := s.propose(ctx, principalID, call, outside)
		return tools.Result{Text: text}, err
	}
	err = s.post(ctx, call)
	s.logger.InfoContext(ctx, "homeassistant.action", "principal_id", principalID, "tool", toolServiceCall, "domain", call.entity.domain, "is_error", err != nil)
	if err != nil {
		return tools.Result{}, err
	}
	return tools.Result{Text: serviceDone.FormatIn(locale.English, call.verb(), call.entity.name)}, nil
}

func (c serviceCall) verb() string {
	return strings.ReplaceAll(c.service.label(c.entity), "_", " ")
}

func (s *Service) post(ctx context.Context, call serviceCall) error {
	body := map[string]any{}
	for key, value := range call.arguments.Data {
		body[key] = value
	}
	body["entity_id"] = call.entity.id
	defer s.forget()
	return s.client.postJSON(ctx, "/api/services/"+call.service.domain+"/"+call.service.name, body, nil)
}

func (s *Service) propose(ctx context.Context, principalID string, call serviceCall, outside bool) (string, error) {
	if s.proposer == nil {
		return "", fmt.Errorf("this action needs the user's confirmation, which is unavailable; it was not taken")
	}
	encoded, err := json.Marshal(call.arguments)
	if err != nil {
		return "", errMalformed
	}
	summary := serviceCallSummary.Format(ctx, call.verb(), call.entity.name, call.entity.id)
	keys := make([]string, 0, len(call.arguments.Data))
	for key := range call.arguments.Data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(call.arguments.Data[key]))
		decoder.UseNumber()
		rendered := string(call.arguments.Data[key])
		if decoder.Decode(&value) == nil {
			if text, err := renderValue(value); err == nil {
				rendered = text
			}
		}
		summary += fmt.Sprintf("\n%s: %s", key, rendered)
	}
	if outside {
		summary += "\n" + outsideReason.Format(ctx)
	}
	intent := approval.Intent{Verb: call.verb(), TargetKind: call.entity.domain, TargetName: call.entity.name}
	if _, err := s.proposer.Propose(ctx, principalID, approval.Proposal{Tool: toolServiceCall, Arguments: encoded, Summary: summary, Intent: intent}); err != nil {
		if approval.Refused(err) {
			return "", err
		}
		s.logger.WarnContext(ctx, "homeassistant.proposal.failed", "principal_id", principalID, "error", err)
		return "", fmt.Errorf("the proposal could not be recorded")
	}
	return approval.ProposedText, nil
}

func (s *Service) ExecuteApproved(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	switch record.Tool {
	case toolServiceCall:
	case toolAction:
		return s.executeApprovedAction(ctx, record)
	default:
		return approval.Outcome{}, actionFailed(ctx, "unknown_tool", actionUnsupported)
	}
	s.forget()
	snap, err := s.current(ctx)
	if err != nil {
		return approval.Outcome{}, actionError(ctx, err)
	}
	call, err := s.validateServiceCall(ctx, snap, record.Arguments)
	if err != nil {
		return approval.Outcome{}, actionError(ctx, err)
	}
	if err := s.post(ctx, call); err != nil {
		return approval.Outcome{}, actionError(ctx, err)
	}
	s.logger.InfoContext(ctx, "homeassistant.confirmed_action", "principal_id", record.PrincipalID, "domain", call.entity.domain)
	return approval.Outcome{Text: serviceDone.FormatIn(locale.English, call.verb(), call.entity.name), UserText: serviceDone.Format(ctx, call.verb(), call.entity.name)}, nil
}

var (
	actionUnsupported = locale.T("This action is not supported.", "Это действие не поддерживается.")
	serviceDone       = locale.T("Done: %s %s.", "Выполнено: %[1]s для %[2]s.")
	// The service is Home Assistant's own name for it, such as "turn on", in every language.
	serviceCallSummary = locale.T("Home Assistant: %s %s (%s)", "Home Assistant: %[1]s для %[2]s (%[3]s)")

	outsideReason = locale.T("I read outside content in this conversation, so I need your confirmation.", "В этом разговоре был прочитан внешний контент, поэтому нужно твоё подтверждение.")

	apiErrorTexts = map[string]locale.Text{
		errUnauthorized.class: locale.T("Home Assistant refused the household token; the operator needs to check it.", "Home Assistant отклонил токен дома; оператору нужно его проверить."),
		errNotFound.class:     locale.T("Home Assistant does not know that entity, service, or tool.", "Home Assistant не знает такого устройства, службы или инструмента."),
		errBadRequest.class:   locale.T("Home Assistant could not carry out that request.", "Home Assistant не смог выполнить этот запрос."),
		errUnavailable.class:  locale.T("Home Assistant is unavailable right now.", "Home Assistant сейчас недоступен."),
		errTimeout.class:      locale.T("Home Assistant did not respond in time.", "Home Assistant не ответил вовремя."),
		errMalformed.class:    locale.T("Home Assistant returned an unexpected response.", "Home Assistant вернул неожиданный ответ."),
	}
)

func actionError(ctx context.Context, err error) error {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		failed := &approval.ActionError{Reason: apiErr.class, Text: apiErr.text}
		if message, known := apiErrorTexts[apiErr.class]; known && message.FormatIn(locale.English) == apiErr.text {
			failed.UserText = message.Format(ctx)
		}
		return failed
	}
	return &approval.ActionError{Reason: "rejected", Text: err.Error()}
}
