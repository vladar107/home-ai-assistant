package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	// resultBytes is the cap a result is clipped to; the broker refuses anything longer.
	resultBytes = 16 << 10
	// noteBytes is kept free under resultBytes for the notes on what was clipped or dropped.
	noteBytes = 512
	// maximumSchemaBytes bounds a tool's input schema, which every turn carries in its prompt.
	maximumSchemaBytes  = 8 << 10
	maximumDescription  = 1024
	toolNamePrefix      = "mcp_"
	maximumToolNameSize = 64
)

// toolNamePattern is the broker's.
var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Texts the model reads when a call fails. They never carry what the server said.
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

// knownKinds are the content kinds a dropped-content note may name; anything else is "other", so a
// server cannot put its own words in the note.
var knownKinds = map[string]bool{"image": true, "audio": true, "resource": true, "resource_link": true, "unknown": true}

type mappedTool struct {
	definition tools.Definition
	remote     string
}

// provider offers one catalog server's allowlisted tools.
type provider struct {
	service *Service
	server  config.MCPServer
	sw      integration.Switch
	// remote maps an offered name back to the allowlisted remote name. Two allowlisted names that
	// normalize to one offered name are both left out.
	remote map[string]string
	// writes are the offered names of the catalog's write tools.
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

func (p *provider) Switch() integration.Switch {
	return p.sw
}

// offeredName is mcp_<server>_<tool> with the remote name lowered and every run of other
// characters made one underscore. A name over the broker's length is not shortened, since a
// shortened one could collide.
func offeredName(server, remote string) (string, bool) {
	tail := config.MCPToolNameTail(remote)
	if tail == "" {
		return "", false
	}
	name := toolNamePrefix + server + "_" + tail
	return name, len(name) <= maximumToolNameSize && toolNamePattern.MatchString(name)
}

// Contribute offers the server's allowlisted tools the principal may use. It never fails: a
// principal outside the entry's list, a keyed server without a usable key, and a server with no
// list to serve each offer nothing. Write tools are offered only while there is a proposer.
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
	writes := false
	for _, tool := range mapped {
		if tool.definition.Risk == tools.RiskWrite {
			if s.proposer == nil {
				continue
			}
			writes = true
		}
		definitions = append(definitions, tool.definition)
	}
	if p.suggests(mapped) {
		definitions = append(definitions, p.projectDefinition())
	}
	contribution := tools.Contribution{Guidance: p.server.Guidance, Definitions: definitions}
	if writes {
		contribution.WriteGuidance = writeGuidance
	}
	return contribution, nil
}

// writeGuidance is for the model, which reads it in English whatever the user's language.
const writeGuidance = "Before calling a write tool, put what the user said and why they want it into the tool's descriptive fields, such as the title, description, or comment: the user confirms the call from a card that shows only those arguments."

// unconnectedNotice is the provider that names, in one guidance line, the catalog servers a
// principal may use but has not connected. It offers no tool and has no switch of its own.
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

// Execute runs an allowlisted tool in the principal's own session. It rechecks the principal list
// and the key itself rather than trusting that Contribute ran, and refuses a tool the cached list
// dropped. A write tool is not run: its call is proposed for the user's confirmation.
func (p *provider) Execute(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	s := p.service
	if name := p.projectTool(); name != "" && call.Name == name {
		return p.setProject(ctx, principalID, call)
	}
	remote, allowlisted := p.remote[call.Name]
	write := p.writes[call.Name]
	if !p.server.Allows(principalID) || !allowlisted || !s.offers(listKey(principalID, p.server), call.Name) || (write && s.proposer == nil) {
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
	return render(result), nil
}

// stateText is what the model reads when the principal's credential cannot be sent, and whether
// it cannot.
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

// render keeps a result's text, clipped to resultBytes, and names the kinds of content it dropped.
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

// mapTools turns the tools a server listed into definitions, in catalog order. Only allowlisted
// tools are kept, and only when their definition would pass the broker; dropped counts the
// allowlisted tools the server listed that were left out.
func mapTools(server config.MCPServer, listed []Tool) ([]mappedTool, int) {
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
		mapped = append(mapped, mappedTool{definition: definition, remote: allowed.Name})
	}
	return mapped, dropped
}

// define builds the definition of one allowlisted tool. The server's title is ignored; its
// description is used, clipped, only when the catalog pins none. A tool the catalog marks write is
// RiskWrite, and left out when its annotations call it destructive. A write call returns only the
// connector's own proposal text, never the server's, so its result is neither outside content nor
// screened.
func define(server config.MCPServer, allowed config.MCPTool, tool Tool) (tools.Definition, bool) {
	name, ok := offeredName(server.Name, allowed.Name)
	if !ok {
		return tools.Definition{}, false
	}
	description := allowed.Description
	if description == "" {
		description = strings.TrimSpace(tool.Description)
	}
	if description == "" {
		return tools.Definition{}, false
	}
	if allowed.Write && tool.Destructive {
		return tools.Definition{Name: name}, false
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
		Description:    clip.Runes(server.Title+": "+description, maximumDescription),
		InputSchema:    schema,
		Risk:           risk,
		Timeout:        callTimeout,
		MaxResultBytes: resultBytes,
		ThirdParty:     outside,
		Screen:         outside,
		Activity:       tools.ActivityServices,
	}, true
}

// cleanSchema accepts a schema that is a JSON object of at most maximumSchemaBytes describing an
// object: a missing type becomes "object", and the top-level $schema is dropped because the
// runtime's validator may not know the draft it names.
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
	return encoded, true
}
