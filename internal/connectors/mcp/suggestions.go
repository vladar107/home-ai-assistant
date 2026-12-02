package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	// maximumProjectIDRunes and maximumProjectNameRunes match the mcp_suggestion_projects columns.
	maximumProjectIDRunes   = 256
	maximumProjectNameRunes = 200
)

// Texts the model reads about the target project; like the others, they never carry what the
// server said.
const (
	textProjectArguments = "project_id and project_name must each be a single line of text, the ID at most 256 characters and the name at most 200."
	textProjectNotSet    = "The project could not be stored."
	textProjectSet       = "The project for the assistant's suggestions is stored."
)

var (
	userProjectSummary    = locale.T("Send my task suggestions for you in %s to the project %q (ID %s).", "Отправлять мои предложения задач для тебя в %s в проект %q (ID %s).")
	userProjectSet        = locale.T("My task suggestions in %s will go to %q.", "Мои предложения задач в %s будут попадать в %q.")
	userProjectUnreadable = locale.T("The chosen project could not be read; nothing was changed.", "Не удалось прочитать выбранный проект; ничего не изменено.")
	userSuggestionProject = locale.T("Project: %s", "Проект: %s")
	userSuggestionRefused = locale.T("%s refused the task; the project it was meant for may no longer exist. Ask me to pick the project for my suggestions again.", "%s отклонил задачу; возможно, проекта, для которого она предназначалась, больше нет. Попроси меня выбрать проект для моих предложений заново.")
)

var errSuggestionNeedTitle = errors.New("a task suggestion needs a title")

// Why a task suggestion was not proposed, from the earliest step to the latest; the reason logged
// is that of the server that got furthest.
const (
	skipNoMapping = iota
	skipNotAllowed
	skipOff
	skipNotConnected
	skipMappingInvalid
	skipNoProject
)

var skipReasons = []string{"no_mapping", "not_allowed", "off", "not_connected", "mapping_invalid", "no_project"}

// projectArguments are the project tool's arguments, and what its record stores.
type projectArguments struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
}

// projectTool is the name of the built-in tool that stores the principal's target project for the
// server's suggestions, or "" for a server without suggestions. Catalog validation keeps it apart
// from every offered remote tool.
func (p *provider) projectTool() string {
	if p.server.Suggestions == nil {
		return ""
	}
	return toolNamePrefix + p.server.Name + "_" + config.MCPSuggestionProjectTool
}

// suggests reports whether the principal's list holds the server's suggestions mapping, so the
// project tool can be offered and suggestions proposed.
func (p *provider) suggests(mapped []mappedTool) bool {
	if p.server.Suggestions == nil || p.service.proposer == nil || p.service.projects == nil {
		return false
	}
	_, reason := suggestionTool(p.server, mapped)
	return reason == ""
}

func (p *provider) projectDefinition() tools.Definition {
	title := p.server.Title
	return tools.Definition{
		Name: p.projectTool(),
		Description: title + ": choose the " + title + " project that the assistant's own task suggestions for this user go to. " +
			"Call it when the user asks for the assistant's ideas or suggestions to go to a project. First find the project with " + title + "'s read tools, then pass its ID and its name exactly as " + title + " shows them. " +
			"It is stored at once when the conversation has read no outside content, and otherwise proposed for the user to confirm.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"project_id":{"type":"string","maxLength":256,"description":"The project's ID as the service shows it."},` +
			`"project_name":{"type":"string","maxLength":200,"description":"The project's name as the service shows it."}},` +
			`"required":["project_id","project_name"],"additionalProperties":false}`),
		Risk:     tools.RiskWrite,
		Timeout:  callTimeout,
		Activity: tools.ActivityServices,
	}
}

// suggestionTarget is the tool the server's suggestions map onto, and whether its schema requires
// the details argument, which is left out when empty otherwise.
type suggestionTarget struct {
	tool            mappedTool
	detailsRequired bool
}

// suggestionTool returns the tool the server's suggestions map onto in a mapped list, or why the
// mapping does not hold against that tool's live input schema: the title, details, and project
// arguments must exist as strings, every constant must exist with a type its value has where the
// schema gives one, and every other required argument must have a constant.
func suggestionTool(server config.MCPServer, mapped []mappedTool) (suggestionTarget, string) {
	mapping := server.Suggestions
	index := slices.IndexFunc(mapped, func(tool mappedTool) bool { return tool.remote == mapping.Tool })
	if index < 0 || mapped[index].definition.Risk != tools.RiskWrite {
		return suggestionTarget{}, "tool_unavailable"
	}
	tool := mapped[index]
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(tool.definition.InputSchema, &schema) != nil {
		return suggestionTarget{}, "schema_unreadable"
	}
	named := []string{mapping.Title, mapping.Details, mapping.Project}
	for _, argument := range named {
		property, found := schema.Properties[argument]
		if !found {
			return suggestionTarget{}, "argument_missing"
		}
		if types, typed := propertyTypes(property); !typed || !slices.Equal(types, []string{"string"}) {
			return suggestionTarget{}, "argument_not_string"
		}
	}
	for name, value := range mapping.Constants {
		property, found := schema.Properties[name]
		if !found {
			return suggestionTarget{}, "constant_missing"
		}
		if !constantFits(property, config.MCPConstantKind(value)) {
			return suggestionTarget{}, "constant_mistyped"
		}
	}
	for _, required := range schema.Required {
		if _, constant := mapping.Constants[required]; !constant && !slices.Contains(named, required) {
			return suggestionTarget{}, "required_without_constant"
		}
	}
	return suggestionTarget{tool: tool, detailsRequired: slices.Contains(schema.Required, mapping.Details)}, ""
}

// propertyTypes are the types a property's schema names, and whether it names any; a property that
// is no object, or whose type is neither a name nor a list of names, names an empty list.
func propertyTypes(property json.RawMessage) ([]string, bool) {
	var described map[string]json.RawMessage
	if json.Unmarshal(property, &described) != nil {
		return nil, true
	}
	raw, typed := described["type"]
	if !typed {
		return nil, false
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return []string{single}, true
	}
	var several []string
	if json.Unmarshal(raw, &several) == nil {
		return several, true
	}
	return nil, true
}

func constantFits(property json.RawMessage, kind string) bool {
	types, typed := propertyTypes(property)
	if !typed {
		return true
	}
	return slices.Contains(types, kind) || (kind == "integer" && slices.Contains(types, "number"))
}

// checkSuggestions logs, once until it holds again, that a list just loaded for the key breaks
// the server's suggestions mapping. The line names the server and the reason, never what the
// server sent nor whose list it is. The caller holds the entry's lock.
func (s *Service) checkSuggestions(ctx context.Context, key sessionKey, server config.MCPServer, mapped []mappedTool) {
	if server.Suggestions == nil {
		return
	}
	_, reason := suggestionTool(server, mapped)
	s.mu.Lock()
	warned := s.suggestionsWarned[key]
	if reason == "" {
		delete(s.suggestionsWarned, key)
	} else {
		s.suggestionsWarned[key] = true
	}
	s.mu.Unlock()
	if reason != "" && !warned {
		s.logger.WarnContext(ctx, "mcp.suggestions.disabled", "server", server.Name, "reason", reason)
	}
}

// cachedList is the list cached for the key, or nil when none was listed.
func (s *Service) cachedList(key sessionKey) []mappedTool {
	s.mu.Lock()
	entry := s.lists[key]
	s.mu.Unlock()
	if entry == nil {
		return nil
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if !entry.listed {
		return nil
	}
	return entry.mapped
}

// setProject stores the project the principal named for the server's suggestions the way a place is
// saved: at once in a clean chat turn, and as a proposal for the user's confirmation otherwise.
func (p *provider) setProject(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	s := p.service
	key := listKey(principalID, p.server)
	if !p.server.Allows(principalID) || !p.suggests(s.cachedList(key)) {
		return tools.Result{Text: prompt.ToolUnavailable, IsError: true}, nil
	}
	_, state, err := s.credentialFor(ctx, principalID, p.server)
	if err != nil {
		return tools.Result{Text: prompt.ToolUnavailableNow, IsError: true}, nil
	}
	if text, blocked := stateText(state); blocked {
		return tools.Result{Text: text, IsError: true}, nil
	}
	var arguments projectArguments
	if err := tools.DecodeArguments(call.Arguments, &arguments); err != nil {
		return tools.Result{Text: err.Error(), IsError: true}, nil
	}
	arguments, ok := validProject(arguments)
	if !ok {
		return tools.Result{Text: textProjectArguments, IsError: true}, nil
	}
	canonical, err := json.Marshal(arguments)
	if err != nil {
		return tools.Result{Text: textProjectNotSet, IsError: true}, nil
	}
	proposal := approval.Proposal{
		Tool: call.Name, Arguments: canonical,
		Summary: userProjectSummary.Format(ctx, p.server.Title, arguments.ProjectName, arguments.ProjectID),
		Intent:  approval.Intent{Verb: "choose", TargetKind: p.server.Title + " project for suggestions", TargetName: arguments.ProjectName},
	}
	text, err := s.proposer.Act(ctx, principalID, proposal)
	if err != nil {
		if approval.Refused(err) {
			return tools.Result{Text: err.Error(), IsError: true}, nil
		}
		s.logger.WarnContext(ctx, "mcp.project.failed", "principal_id", principalID, "server", p.server.Name, "error", err)
		return tools.Result{Text: textProjectNotSet, IsError: true}, nil
	}
	return tools.Result{Text: text}, nil
}

func validProject(arguments projectArguments) (projectArguments, bool) {
	id, name, ok := ValidProject(arguments.ProjectID, arguments.ProjectName)
	return projectArguments{ProjectID: id, ProjectName: name}, ok
}

// ValidProject trims a target project's ID and name and reports whether both are single lines of
// text without control or format characters, within the stored lengths.
func ValidProject(id, name string) (string, string, bool) {
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	for _, value := range []struct {
		text  string
		runes int
	}{{id, maximumProjectIDRunes}, {name, maximumProjectNameRunes}} {
		if value.text == "" || utf8.RuneCountInString(value.text) > value.runes || !utf8.ValidString(value.text) ||
			strings.IndexFunc(value.text, func(r rune) bool {
				return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
			}) >= 0 {
			return "", "", false
		}
	}
	return id, name, true
}

// storeProject runs a confirmed or direct project choice. It fails closed when the principal may no
// longer use the server or their connection is not usable, so a disconnect in between leaves no
// project behind.
func (p *provider) storeProject(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	s := p.service
	principalID := record.PrincipalID
	if s.projects == nil {
		return approval.Outcome{}, writeFailure("tool_gone", textToolGone, userWriteGone.Format(ctx, p.server.Title))
	}
	if !p.server.Allows(principalID) {
		return approval.Outcome{}, writeFailure("no_access", prompt.ToolUnavailable, userNoAccess.Format(ctx, p.server.Title))
	}
	var stored projectArguments
	if err := json.Unmarshal(record.Arguments, &stored); err != nil {
		return approval.Outcome{}, writeFailure("malformed", textUnreadable, userProjectUnreadable.Format(ctx))
	}
	stored, ok := validProject(stored)
	if !ok {
		return approval.Outcome{}, writeFailure("malformed", textUnreadable, userProjectUnreadable.Format(ctx))
	}
	_, state, err := s.credentialFor(ctx, principalID, p.server)
	if err != nil {
		return approval.Outcome{}, err
	}
	if text, blocked := stateText(state); blocked {
		return approval.Outcome{}, writeFailure("reconnect", text, userReconnect.Format(ctx, p.server.Title))
	}
	project := integration.MCPProject{PrincipalID: principalID, Server: p.server.Name, ProjectID: stored.ProjectID, Name: stored.ProjectName}
	if err := s.projects.SaveMCPProject(ctx, project); err != nil {
		return approval.Outcome{}, err
	}
	// A disconnect that cleared the project between the check above and the save must not leave it.
	_, state, err = s.credentialFor(ctx, principalID, p.server)
	if text, blocked := stateText(state); err != nil || blocked {
		if clearErr := s.clearProject(context.WithoutCancel(ctx), principalID, p.server.Name); clearErr != nil {
			return approval.Outcome{}, clearErr
		}
		if err != nil {
			return approval.Outcome{}, err
		}
		return approval.Outcome{}, writeFailure("reconnect", text, userReconnect.Format(ctx, p.server.Title))
	}
	s.logger.InfoContext(ctx, "mcp.project.stored", "principal_id", principalID, "server", p.server.Name)
	return approval.Outcome{Text: textProjectSet, UserText: userProjectSet.Format(ctx, p.server.Title, stored.ProjectName)}, nil
}

// clearProject forgets the principal's target project for the server, as their connection goes.
func (s *Service) clearProject(ctx context.Context, principalID, server string) error {
	if s.projects == nil {
		return nil
	}
	_, err := s.projects.DeleteMCPProject(ctx, principalID, server)
	return err
}

// TaskProposal builds the write proposal for a task suggestion with the title and details, for the
// first catalog server, in catalog order, whose suggestions mapping holds against its live schema,
// that the principal may use, has turned on and has a usable connection to, and that holds their
// target project. Its arguments are the mapping's, with its constants and that project, and it is
// replayed on Confirm as a chat write is. It reports false, and logs why, when no server qualifies.
func (s *Service) TaskProposal(ctx context.Context, principalID, title, details string) (approval.Proposal, bool, error) {
	title, details = strings.TrimSpace(title), strings.TrimSpace(details)
	if title == "" {
		return approval.Proposal{}, false, errSuggestionNeedTitle
	}
	furthest := skipNoMapping
	for _, p := range s.providers {
		if p.server.Suggestions == nil || s.proposer == nil || s.projects == nil {
			continue
		}
		proposal, skipped, err := p.taskProposal(ctx, principalID, title, details)
		if err != nil {
			return approval.Proposal{}, false, err
		}
		if skipped < 0 {
			return proposal, true, nil
		}
		furthest = max(furthest, skipped)
	}
	s.logger.InfoContext(ctx, "mcp.suggestion.skipped", "principal_id", principalID, "reason", skipReasons[furthest])
	return approval.Proposal{}, false, nil
}

// SuggestTask records TaskProposal's proposal for the principal's confirmation, and reports whether
// there was one.
func (s *Service) SuggestTask(ctx context.Context, principalID, title, details string) (bool, error) {
	proposal, found, err := s.TaskProposal(ctx, principalID, title, details)
	if err != nil || !found {
		return false, err
	}
	if _, err := s.proposer.Propose(ctx, principalID, proposal); err != nil {
		return false, err
	}
	s.logger.InfoContext(ctx, "mcp.suggestion.proposed", "principal_id", principalID, "tool", proposal.Tool)
	return true, nil
}

// taskProposal is TaskProposal for one server; skipped is -1 once a proposal is built, and why the
// server was passed over otherwise.
func (p *provider) taskProposal(ctx context.Context, principalID, title, details string) (approval.Proposal, int, error) {
	s := p.service
	if !p.server.Allows(principalID) {
		return approval.Proposal{}, skipNotAllowed, nil
	}
	enabled, err := s.switches.Enabled(ctx, principalID, p.sw)
	if err != nil {
		return approval.Proposal{}, 0, err
	}
	if !enabled {
		return approval.Proposal{}, skipOff, nil
	}
	key := listKey(principalID, p.server)
	gen := s.generation(key)
	cred, state, err := s.credentialFor(ctx, principalID, p.server)
	if err != nil {
		return approval.Proposal{}, 0, err
	}
	if !state.usable() {
		return approval.Proposal{}, skipNotConnected, nil
	}
	target, reason := suggestionTool(p.server, s.toolList(ctx, principalID, key, p.server, cred, gen))
	if reason != "" {
		return approval.Proposal{}, skipMappingInvalid, nil
	}
	project, found, err := s.projects.LoadMCPProject(ctx, principalID, p.server.Name)
	if err != nil {
		return approval.Proposal{}, 0, err
	}
	if !found {
		return approval.Proposal{}, skipNoProject, nil
	}
	arguments, err := p.suggestionArguments(title, details, project.ProjectID, target.detailsRequired)
	if err != nil {
		return approval.Proposal{}, 0, err
	}
	lines, err := argumentLines(arguments)
	if err != nil {
		return approval.Proposal{}, 0, fmt.Errorf("render the suggestion's arguments: %w", err)
	}
	tool := target.tool
	stored, err := json.Marshal(proposedCall{Arguments: arguments, Schema: schemaHash(tool.definition.InputSchema), Suggestion: true})
	if err != nil {
		return approval.Proposal{}, 0, err
	}
	lines = append(lines, userSuggestionProject.Format(ctx, project.Name))
	// No intent: the user asked for none of the review's suggestions, so the intent check would flag
	// every one, as it would the review's other proposals, which carry none either.
	return approval.Proposal{
		Tool: tool.definition.Name, Arguments: stored,
		Summary: strings.Join(append([]string{p.server.Title + ": " + tool.remote}, lines...), "\n"),
	}, -1, nil
}

// suggestionArguments is the call's object: the title, details, and project, then the constants in
// name order. Empty details are left out unless the schema requires them.
func (p *provider) suggestionArguments(title, details, projectID string, detailsRequired bool) (json.RawMessage, error) {
	mapping := p.server.Suggestions
	type member struct {
		name  string
		value any
	}
	members := []member{{mapping.Title, title}}
	if details != "" || detailsRequired {
		members = append(members, member{mapping.Details, details})
	}
	members = append(members, member{mapping.Project, projectID})
	names := make([]string, 0, len(mapping.Constants))
	for name := range mapping.Constants {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		members = append(members, member{name, mapping.Constants[name]})
	}
	var object bytes.Buffer
	object.WriteByte('{')
	for index, member := range members {
		if index > 0 {
			object.WriteByte(',')
		}
		key, err := json.Marshal(member.name)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(member.value)
		if err != nil {
			return nil, err
		}
		object.Write(key)
		object.WriteByte(':')
		object.Write(value)
	}
	object.WriteByte('}')
	return object.Bytes(), nil
}

// ClearProject forgets the principal's target project for the server, and reports whether there
// was one. The principal must be one the server's list allows.
func (s *Service) ClearProject(ctx context.Context, principalID, server string) (bool, error) {
	if _, err := s.allowed(principalID, server); err != nil {
		return false, err
	}
	if s.projects == nil {
		return false, nil
	}
	return s.projects.DeleteMCPProject(ctx, principalID, server)
}
