package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/tagchars"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	// The broker refuses anything longer.
	resultBytes = 16 << 10
	// Kept free under resultBytes for the notes on what was clipped or dropped.
	noteBytes = 512
	// Every turn carries the schema in its prompt.
	maximumSchemaBytes  = 8 << 10
	maximumDescription  = 1024
	toolNamePrefix      = "mcp_"
	maximumToolNameSize = 64
	// Of the tools the catalog does not list, for each server.
	maximumOtherTools     = 64
	maximumOtherToolBytes = 64 << 10
	// The broker refuses a longer one.
	groupSummaryRunes = 200
	// Past this many the server is renaming its tools, and all it does not list count as changes.
	maximumChangeNames = 1000
)

// The pattern is the broker's.
var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// The model reads these; they never carry what the server said.
const (
	textNeedsKey       = "This service needs the user's key; they can connect it in /settings."
	textNeedsReconnect = "The service moved since the user connected their key; they can reconnect it in /settings."
	textKeyRefused     = "The service refused the user's key; they can reconnect it in /settings."
	textReconnect      = "The user's sign-in to this service has lapsed; they can reconnect it in /settings."
	textNotConnected   = "This service needs the user to sign in; they can connect it in /settings."
	textSignInChanged  = "The service's sign-in changed since the user connected it; they can reconnect it in /settings."
	textNeedsAccess    = "This service needs more access than the user granted; they can reconnect it in /settings to grant it."
	textAccessRefused  = "This service asked for more access too often; it stays off until the user reconnects it in /settings."
	textScopeExceeded  = "This service asks for more access than the household allows."
	textRefused        = "The service refused the request."
	textTimeout        = "The service did not answer in time."
	textRejected       = "The service rejected the request; check the arguments against the tool's schema."
	textArguments      = "The arguments must be a JSON object."
	textTooLarge       = "The service's answer was too large to read."
	textUnavailable    = "The service is unavailable right now."
	textNoContent      = "The tool returned no content."
	textErrorNoDetail  = "The tool reported an error without details."
)

// Any other kind is named "other", so a server cannot put its own words in the note.
var knownKinds = map[string]bool{"image": true, "audio": true, "resource": true, "resource_link": true, "unknown": true}

type mappedTool struct {
	definition tools.Definition
	remote     string
	deletes    bool
}

type provider struct {
	service *Service
	server  config.MCPServer
	sw      integration.Switch
	// The tools the catalog lists, keyed by offered name. Two listed names that normalize to one
	// offered name are both left out.
	remote map[string]string
	writes map[string]bool
}

var (
	_ tools.Provider       = (*provider)(nil)
	_ integration.Switched = (*provider)(nil)
)

func newProvider(service *Service, server config.MCPServer) *provider {
	counts := make(map[string]int, len(server.Tools))
	for _, tool := range server.Tools {
		if name, ok := offeredName(server.Name, tool.Name); ok {
			counts[name]++
		}
	}
	remote := make(map[string]string, len(server.Tools))
	writes := make(map[string]bool)
	for _, tool := range server.Tools {
		if name, ok := offeredName(server.Name, tool.Name); ok && counts[name] == 1 {
			remote[name] = tool.Name
			if tool.Write {
				writes[name] = true
			}
		}
	}
	return &provider{
		service: service,
		server:  server,
		sw:      integration.Switch{Integration: IntegrationName(server.Name), Name: server.Title},
		remote:  remote,
		writes:  writes,
	}
}

// Offered names a tool the catalog does not list may not take.
func reservedNames(server config.MCPServer) map[string]bool {
	reserved := make(map[string]bool)
	for _, tool := range server.Tools {
		if name, ok := offeredName(server.Name, tool.Name); ok {
			reserved[name] = true
		}
	}
	for _, hidden := range server.Hidden {
		if name, ok := offeredName(server.Name, hidden); ok {
			reserved[name] = true
		}
	}
	if server.Suggestions != nil {
		reserved[toolNamePrefix+server.Name+"_"+config.MCPSuggestionProjectTool] = true
	}
	return reserved
}

// What a call of the offered name runs. Until a list was fetched only the listed tools are known.
func (p *provider) resolve(principalID, name string) (remote string, write, found bool) {
	key := listKey(principalID, p.server)
	if tool, listed := p.service.listed(key, name); listed {
		return tool.remote, tool.definition.Risk == tools.RiskWrite, true
	}
	remote, found = p.remote[name]
	if !found || !p.service.offers(key, name) {
		return "", false, false
	}
	return remote, p.writes[name], true
}

func (p *provider) Switch() integration.Switch {
	return p.sw
}

// A name over the broker's length is not shortened, since a shortened one could collide.
func offeredName(server, remote string) (string, bool) {
	tail := config.MCPToolNameTail(remote)
	if tail == "" {
		return "", false
	}
	name := toolNamePrefix + server + "_" + tail
	return name, len(name) <= maximumToolNameSize && toolNamePattern.MatchString(name)
}

// Never fails: a server the principal cannot use offers nothing. Write tools are offered only while
// there is a proposer.
func (p *provider) Contribute(ctx context.Context, principalID string) (tools.Contribution, error) {
	s := p.service
	if !p.server.Allows(principalID) {
		return tools.Contribution{}, nil
	}
	key := listKey(principalID, p.server)
	// The generation is read before the key, so a key removed meanwhile cannot open a session.
	gen := s.generation(key)
	cred, state, err := s.credentialFor(ctx, principalID, p.server)
	if err != nil {
		s.logger.WarnContext(ctx, "mcp.connection.unreadable", "principal_id", principalID, "server", p.server.Name)
		return tools.Contribution{}, nil
	}
	if !state.usable() {
		return tools.Contribution{}, nil
	}
	mapped := s.toolList(ctx, principalID, key, p.server, cred, gen)
	if len(mapped) == 0 {
		return tools.Contribution{}, nil
	}
	definitions := make([]tools.Definition, 0, len(mapped))
	directWrites, otherWrites := false, false
	var others []string
	for _, tool := range mapped {
		other := tool.definition.DeferGroup != ""
		if tool.definition.Risk == tools.RiskWrite {
			if s.proposer == nil {
				continue
			}
			directWrites, otherWrites = directWrites || !other, otherWrites || other
		}
		if other {
			others = append(others, strings.TrimPrefix(tool.definition.Name, toolNamePrefix+p.server.Name+"_"))
		}
		definitions = append(definitions, tool.definition)
	}
	direct := len(definitions) > len(others)
	if p.suggests(mapped) {
		definitions = append(definitions, p.projectDefinition())
	}
	contribution := tools.Contribution{Definitions: definitions}
	if direct {
		contribution.Guidance = p.server.Guidance
	}
	if directWrites {
		contribution.WriteGuidance = writeGuidance
	}
	if len(others) > 0 {
		group := tools.Group{Name: toolNamePrefix + p.server.Name, Summary: groupSummary(p.server, direct, others)}
		group.Guidance = chatOnlyGuidance
		if !direct && p.server.Guidance != "" {
			group.Guidance = p.server.Guidance + "\n" + chatOnlyGuidance
		}
		if otherWrites && !directWrites {
			group.WriteGuidance = writeGuidance
		}
		contribution.Groups = []tools.Group{group}
	}
	return contribution, nil
}

func groupSummary(server config.MCPServer, direct bool, names []string) string {
	summary := server.Title + " \u2014 " + server.Description
	if direct {
		summary = "More " + server.Title + " tools"
	}
	summary = clip.Runes(summary, groupSummaryRunes)
	for count := len(names); count > 0; count-- {
		listed := strings.Join(names[:count], ", ")
		if count < len(names) {
			listed += fmt.Sprintf(" and %d more", len(names)-count)
		}
		if text := summary + ": " + listed; utf8.RuneCountInString(text) <= groupSummaryRunes {
			return text
		}
	}
	return summary
}

// The model reads this in English whatever the user's language.
const writeGuidance = "Before calling a write tool, put what the user said and why they want it into the tool's descriptive fields, such as the title, description, or comment: the user confirms the call from a card that shows only those arguments. " +
	"Before you change or delete an existing item, read it with this service's tools in this conversation: the card can name an item only if you read it, and otherwise shows a bare ID."

const chatOnlyGuidance = "These tools work only in this chat: a scheduled job, a background task, or an agent watch does not have them, so do not set one up that needs them."

type unconnectedNotice struct {
	service *Service
}

var _ tools.Provider = unconnectedNotice{}

func (n unconnectedNotice) Contribute(ctx context.Context, principalID string) (tools.Contribution, error) {
	var named []string
	for _, p := range n.service.providers {
		if !p.server.Allows(principalID) {
			continue
		}
		_, state, err := n.service.credentialFor(ctx, principalID, p.server)
		if err != nil || state.usable() {
			continue
		}
		named = append(named, p.server.Title+" \u2014 "+p.server.Description)
	}
	if len(named) == 0 {
		return tools.Contribution{}, nil
	}
	line := strings.Join(named, "; ") + " \u2014 is available but not connected; if the user asks for it, say they can connect it in /settings."
	if len(named) > 1 {
		line = strings.Join(named, "; ") + " \u2014 are available but not connected; if the user asks for one, say they can connect it in /settings."
	}
	return tools.Contribution{Notice: line}, nil
}

func (n unconnectedNotice) Execute(context.Context, string, tools.Call) (tools.Result, error) {
	return tools.Result{Text: prompt.ToolUnavailable, IsError: true}, nil
}

// Rechecks the principal list and the key itself rather than trusting that Contribute ran. A write
// tool is not run: its call is proposed for the user's confirmation.
func (p *provider) Execute(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	s := p.service
	if name := p.projectTool(); name != "" && call.Name == name {
		return p.setProject(ctx, principalID, call)
	}
	remote, write, found := p.resolve(principalID, call.Name)
	if !p.server.Allows(principalID) || !found || (write && s.proposer == nil) {
		return tools.Result{Text: prompt.ToolUnavailable, IsError: true}, nil
	}
	key := sessionKey{server: p.server.Name, principal: principalID}
	gen := s.generation(key)
	cred, state, err := s.credentialFor(ctx, principalID, p.server)
	if err != nil {
		return tools.Result{Text: prompt.ToolUnavailableNow, IsError: true}, nil
	}
	if text, blocked := stateText(state); blocked {
		return tools.Result{Text: text, IsError: true}, nil
	}
	if write {
		return p.propose(ctx, principalID, call)
	}
	client, release, err := s.clientFor(key, p.server, cred, gen)
	switch {
	case errors.Is(err, errRetired):
		return tools.Result{Text: prompt.ToolUnavailableNow, IsError: true}, nil
	case err != nil:
		return tools.Result{Text: p.failureText(err), IsError: true}, nil
	}
	defer release()
	result, err := client.CallTool(ctx, remote, call.Arguments)
	if err != nil {
		if ctx.Err() != nil {
			return tools.Result{}, ctx.Err()
		}
		if errors.Is(err, ErrUnauthorized) {
			s.markProblem(ctx, principalID, p.server)
		}
		s.logger.WarnContext(ctx, "mcp.call.failed", "principal_id", principalID, "server", p.server.Name, "class", ClassOf(err))
		return tools.Result{Text: p.failureText(err), IsError: true}, nil
	}
	if p.server.Auth == config.MCPAuthKey {
		s.clearProblem(principalID, p.server)
	}
	if !result.IsError {
		s.namesFor(principalID, p.server.Name).remember(result.Texts(), s.now())
	}
	return render(result), nil
}

func stateText(state standing) (string, bool) {
	switch {
	case state.key == KeyMissing:
		return textNeedsKey, true
	case state.key == KeyStale:
		return textNeedsReconnect, true
	case state.grant == GrantNotConnected:
		return textNotConnected, true
	case state.grant == GrantStale:
		return textSignInChanged, true
	case state.grant == GrantReconnect:
		return textReconnect, true
	case state.grant == GrantRefused:
		return textAccessRefused, true
	default:
		return "", false
	}
}

func (p *provider) failureText(err error) string {
	switch {
	case errors.Is(err, ErrReconnect):
		return textReconnect
	case errors.Is(err, ErrNeedsMoreAccess):
		return textNeedsAccess
	case errors.Is(err, ErrAccessRefused):
		return textAccessRefused
	case errors.Is(err, ErrScopeExceeded):
		return textScopeExceeded
	case errors.Is(err, ErrUnauthorized) && p.server.Auth == config.MCPAuthKey:
		return textKeyRefused
	case errors.Is(err, ErrUnauthorized):
		return textRefused
	case errors.Is(err, ErrTimeout):
		return textTimeout
	case errors.Is(err, ErrProtocol):
		return textRejected
	case errors.Is(err, ErrInvalidArguments):
		return textArguments
	case errors.Is(err, ErrTooLarge):
		return textTooLarge
	default:
		return textUnavailable
	}
}

func render(result Result) tools.Result {
	body := strings.Join(result.Texts(), "\n\n")
	var notes []string
	if len(body) > resultBytes-noteBytes {
		body = clip.Bytes(body, resultBytes-noteBytes)
		notes = append(notes, fmt.Sprintf("[The result was clipped to its first %d bytes.]", len(body)))
	}
	var kinds []string
	seen := map[string]bool{}
	for _, kind := range result.OtherKinds() {
		if !knownKinds[kind] {
			kind = "other"
		}
		if !seen[kind] {
			seen[kind] = true
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) > 0 {
		notes = append(notes, "[Not shown: "+strings.Join(kinds, ", ")+" content.]")
	}
	switch {
	case body == "" && result.IsError && len(notes) == 0:
		body = textErrorNoDetail
	case body == "" && len(notes) == 0:
		body = textNoContent
	}
	text := body
	if len(notes) > 0 {
		text = strings.TrimSpace(body + "\n\n" + strings.Join(notes, "\n"))
	}
	return tools.Result{Text: text, IsError: result.IsError}
}

// Listed tools come first, in catalog order, then the rest in the server's.
func (s *Service) mapTools(server config.MCPServer, listed []Tool) ([]mappedTool, int) {
	byRemote := make(map[string]Tool, len(listed))
	repeated := make(map[string]bool)
	for _, tool := range listed {
		if _, seen := byRemote[tool.Name]; seen {
			repeated[tool.Name] = true
		}
		byRemote[tool.Name] = tool
	}
	counts := make(map[string]int, len(server.Tools))
	for _, allowed := range server.Tools {
		if name, ok := offeredName(server.Name, allowed.Name); ok {
			counts[name]++
		}
	}
	var mapped []mappedTool
	dropped := 0
	for _, allowed := range server.Tools {
		tool, found := byRemote[allowed.Name]
		if !found {
			continue
		}
		definition, ok := define(server, allowed, tool)
		if !ok || repeated[allowed.Name] || counts[definition.Name] != 1 {
			dropped++
			continue
		}
		mapped = append(mapped, mappedTool{definition: definition, remote: allowed.Name, deletes: deletes(allowed.Name, tool.Destructive)})
	}
	if server.OnlyListed {
		return mapped, dropped
	}
	others, left := s.mapOthers(server, listed, repeated)
	return append(mapped, others...), dropped + left
}

// A tool the catalog does not list is a read only if the server marks it so. It is loaded on demand
// and works in chat only, where the user sees what the mark led to.
func (s *Service) mapOthers(server config.MCPServer, listed []Tool, repeated map[string]bool) ([]mappedTool, int) {
	reserved := reservedNames(server)
	known := make(map[string]bool, len(server.Tools)+len(server.Hidden))
	for _, tool := range server.Tools {
		known[tool.Name] = true
	}
	for _, hidden := range server.Hidden {
		known[hidden] = true
	}
	counts := make(map[string]int)
	for _, tool := range listed {
		if name, ok := offeredName(server.Name, tool.Name); ok && !known[tool.Name] {
			counts[name]++
		}
	}
	var mapped []mappedTool
	dropped, size := 0, 0
	for _, tool := range listed {
		if known[tool.Name] {
			continue
		}
		name, ok := offeredName(server.Name, tool.Name)
		if !ok || repeated[tool.Name] || counts[name] != 1 || reserved[name] {
			dropped++
			continue
		}
		write := s.changesData(server.Name, name, !tool.ReadOnly || config.MCPToolDeletes(tool.Name))
		definition, ok := define(server, config.MCPTool{Name: tool.Name, Write: write}, tool)
		bytes := len(definition.Name) + len(definition.Description) + len(definition.InputSchema)
		if !ok || len(mapped) == maximumOtherTools || size+bytes > maximumOtherToolBytes {
			dropped++
			continue
		}
		size += bytes
		definition.DeferGroup, definition.ChatOnly = toolNamePrefix+server.Name, true
		mapped = append(mapped, mappedTool{definition: definition, remote: tool.Name, deletes: deletes(tool.Name, tool.Destructive)})
	}
	return mapped, dropped
}

// A tool that was once a change stays one until a restart: a turn that was offered it as a change
// would not treat a read's answer as outside content.
func (s *Service) changesData(server, name string, change bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := s.changes[server]
	if names == nil {
		names = make(map[string]bool)
		s.changes[server] = names
	}
	if len(names) >= maximumChangeNames {
		return true
	}
	if change {
		names[name] = true
	}
	return names[name]
}

// A write call returns only the connector's own proposal text, never the server's, so its result is
// neither outside content nor screened.
func define(server config.MCPServer, allowed config.MCPTool, tool Tool) (tools.Definition, bool) {
	name, ok := offeredName(server.Name, allowed.Name)
	if !ok {
		return tools.Definition{}, false
	}
	description := allowed.Description
	if description == "" {
		description = strings.TrimSpace(tagchars.Strip(tool.Description))
	}
	if description == "" {
		return tools.Definition{}, false
	}
	schema, ok := cleanSchema(tool.InputSchema)
	if !ok {
		return tools.Definition{Name: name}, false
	}
	risk, outside := tools.RiskRead, true
	if allowed.Write {
		risk, outside = tools.RiskWrite, false
	}
	return tools.Definition{
		Name:           name,
		Description:    tagchars.Strip(clip.Runes(server.Title+": "+description, maximumDescription)),
		InputSchema:    schema,
		Risk:           risk,
		Timeout:        callTimeout,
		MaxResultBytes: resultBytes,
		ThirdParty:     outside,
		Screen:         outside,
		Activity:       tools.ActivityServices,
	}, true
}

// The top-level $schema is dropped because the runtime's validator may not know the draft it names.
func cleanSchema(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || len(raw) > maximumSchemaBytes {
		return nil, false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, false
	}
	if kind, typed := object["type"]; typed {
		var name string
		if json.Unmarshal(kind, &name) != nil || name != "object" {
			return nil, false
		}
	} else {
		object["type"] = json.RawMessage(`"object"`)
	}
	if properties, present := object["properties"]; present {
		var fields map[string]json.RawMessage
		if json.Unmarshal(properties, &fields) != nil || fields == nil {
			return nil, false
		}
	}
	delete(object, "$schema")
	encoded, err := json.Marshal(object)
	if err != nil || len(encoded) > maximumSchemaBytes {
		return nil, false
	}
	return stripSchema(encoded)
}

// The raw schema can spell a hidden character as an escape, so the check reads it decoded. Only a
// schema that holds one is encoded again, which sorts its properties.
func stripSchema(schema json.RawMessage) (json.RawMessage, bool) {
	var decoded any
	if err := json.Unmarshal(schema, &decoded); err != nil {
		return nil, false
	}
	plain, err := json.Marshal(decoded)
	if err != nil {
		return nil, false
	}
	stripped := tagchars.Strip(string(plain))
	if stripped == string(plain) {
		return schema, true
	}
	return json.RawMessage(stripped), true
}
