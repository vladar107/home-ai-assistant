package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	// Small enough for the summary to show the whole value.
	nestedValueRunes = 300
	keyRunes         = 64
	verbRunes        = 32
	titleRunes       = 160
	toolNameRunes    = 80
)

// These texts never carry what the server said.
const (
	textNotProposed  = "The change could not be proposed."
	textToolGone     = "The service no longer offers this tool; nothing was done."
	textSchemaChange = "The service changed this tool since it was proposed; ask again."
	textWriteRefused = "The service refused the change; nothing is known to have been done."
	textWriteDone    = "The service carried out the change."
	textWriteUnknown = "The service's answer to the change was lost, so it may or may not have been made; the user should check before asking again."
	textReadFirst    = "Nothing was proposed yet: this call names an item only by an ID, so the user could not tell what they confirm. Read the item with this service's tools, then make the call again. If its name still cannot be found, make the same call again."
	textUnreadable   = "The proposed change could not be read; nothing was done."
	textNestedLong   = "An object or array argument must be at most 300 characters as compact JSON, so the user can read it whole before confirming."
)

var (
	userWriteDone       = locale.T("Carried out in %s.", "Выполнено в %s.")
	userNoAccess        = locale.T("%s is no longer available to you; nothing was done.", "%s тебе больше недоступен; ничего не сделано.")
	userWriteGone       = locale.T("%s no longer offers this action; nothing was done.", "%s больше не предлагает это действие; ничего не сделано.")
	userSchemaChanged   = locale.T("The service changed this tool since it was proposed; ask again.", "Сервис изменил это действие после того, как оно было предложено; попроси ещё раз.")
	userReconnect       = locale.T("Your connection to %s is missing or has lapsed; reconnect it in /settings, then ask again.", "Подключения к %s нет или оно истекло; подключи его заново в /settings и попроси ещё раз.")
	userNeedsAccess     = locale.T("%s needs more access than was granted; reconnect it in /settings, then ask again.", "%s нужно больше доступа, чем было выдано; подключи его заново в /settings и попроси ещё раз.")
	userWriteRefused    = locale.T("%s refused the change; nothing is known to have been done.", "%s отклонил изменение; насколько известно, ничего не сделано.")
	userWriteUnknown    = locale.T("%s did not answer in time; check whether the change was made before asking again.", "%s не ответил вовремя; проверь, сделано ли изменение, прежде чем просить снова.")
	userWriteFailed     = locale.T("%s could not carry out the change.", "%s не смог выполнить изменение.")
	userDeletes         = locale.T("Deletes or overwrites data; this may not be reversible.", "Удаляет или перезаписывает данные; отменить это, возможно, не получится.")
	userDeletesShort    = locale.T("deletes data", "удаляет данные")
	userWriteUnreadable = locale.T("The proposed change could not be read; nothing was done.", "Не удалось прочитать предложенное изменение; ничего не сделано.")
)

// A catalog write is always proposed, never acted on at once; only the choice of a project for
// suggestions may be acted on.
type Proposer interface {
	Propose(context.Context, string, approval.Proposal) (approval.Record, error)
	Act(context.Context, string, approval.Proposal) (string, error)
}

var (
	_ approval.Executor       = (*provider)(nil)
	_ approval.PrefixExecutor = (*provider)(nil)
)

type proposedCall struct {
	Arguments  json.RawMessage `json:"arguments"`
	Schema     string          `json:"schema"`
	Suggestion bool            `json:"suggestion,omitempty"`
	// The card warned that the call deletes.
	Deletes bool `json:"deletes,omitempty"`
}

func (s *Service) Executors() []approval.Executor {
	if s.proposer == nil {
		return nil
	}
	var executors []approval.Executor
	for _, p := range s.providers {
		if len(p.ActionTools()) > 0 || p.ActionPrefix() != "" {
			executors = append(executors, p)
		}
	}
	return executors
}

func (p *provider) ActionTools() []string {
	names := make([]string, 0, len(p.writes))
	for name := range p.writes {
		names = append(names, name)
	}
	slices.Sort(names)
	if name := p.projectTool(); name != "" {
		names = append(names, name)
	}
	return names
}

// The tools the catalog does not list are not known when executors are registered.
func (p *provider) ActionPrefix() string {
	if p.server.OnlyListed {
		return ""
	}
	return toolNamePrefix + p.server.Name + "_"
}

// Lets a proposal tell that the tool changed.
func schemaHash(schema json.RawMessage) string {
	digest := sha256.Sum256(schema)
	return hex.EncodeToString(digest[:])
}

func (s *Service) listed(key sessionKey, name string) (mappedTool, bool) {
	s.mu.Lock()
	entry := s.lists[key]
	s.mu.Unlock()
	if entry == nil {
		return mappedTool{}, false
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if !entry.listed {
		return mappedTool{}, false
	}
	for _, tool := range entry.mapped {
		if tool.definition.Name == name {
			return tool, true
		}
	}
	return mappedTool{}, false
}

func (p *provider) propose(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	s := p.service
	tool, found := s.listed(listKey(principalID, p.server), call.Name)
	if !found {
		return tools.Result{Text: prompt.ToolUnavailable, IsError: true}, nil
	}
	arguments := call.Arguments
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	items := p.itemNotes(ctx, principalID)
	lines, err := argumentLines(arguments, items.note)
	if err != nil {
		return tools.Result{Text: err.Error(), IsError: true}, nil
	}
	if items.askToRead(call.Name) {
		return tools.Result{Text: textReadFirst, IsError: true}, nil
	}
	stored, err := json.Marshal(proposedCall{Arguments: arguments, Schema: schemaHash(tool.definition.InputSchema), Deletes: tool.deletes})
	if err != nil {
		return tools.Result{Text: textNotProposed, IsError: true}, nil
	}
	action := p.server.Title + ": " + clip.Runes(printable(lineBreaks.Replace(tool.remote), false), toolNameRunes)
	head, title := []string{action}, action
	if tool.deletes {
		head = append(head, userDeletes.Format(ctx))
		title += " (" + userDeletesShort.Format(ctx) + ")"
	}
	if len(items.found) > 0 {
		title += " \u2014 " + strings.Join(items.found, ", ")
	}
	summary := strings.Join(append(head, lines...), "\n")
	proposal := approval.Proposal{
		Tool: call.Name, Arguments: stored, Summary: summary, Title: clip.Runes(title, titleRunes),
		Intent: approval.Intent{Verb: verbOf(tool.remote), TargetKind: p.server.Title},
	}
	if _, err := s.proposer.Propose(ctx, principalID, proposal); err != nil {
		if approval.Refused(err) {
			return tools.Result{Text: err.Error(), IsError: true}, nil
		}
		s.logger.WarnContext(ctx, "mcp.proposal.failed", "principal_id", principalID, "server", p.server.Name, "error", err)
		return tools.Result{Text: textNotProposed, IsError: true}, nil
	}
	return tools.Result{Text: approval.ProposedText}, nil
}

var (
	errArguments  = errors.New(textArguments)
	errNestedLong = errors.New(textNestedLong)
)

// A string's further lines are indented so they cannot pass for another member, and a repeated key
// is refused because only one of its values would be sent. A nil note adds nothing to the values.
func argumentLines(arguments json.RawMessage, note func(key string, value json.RawMessage) string) ([]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errArguments
	}
	var lines []string
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, errArguments
		}
		key, _ := token.(string)
		if seen[key] {
			return nil, errArguments
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errArguments
		}
		readable, err := readableValue(value)
		if err != nil {
			return nil, err
		}
		if note != nil {
			readable += note(key, value)
		}
		lines = append(lines, readableKey(key)+": "+readable)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errArguments
	}
	if _, err := decoder.Token(); err == nil {
		return nil, errArguments
	}
	return lines, nil
}

// lineBreaks are every separator a reader may see as a new line.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

// Format characters include bidi overrides.
func printable(text string, lines bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines:
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		default:
			return r
		}
	}, text)
}

func readableKey(key string) string {
	return clip.Runes(printable(lineBreaks.Replace(key), false), keyRunes)
}

func readableValue(value json.RawMessage) (string, error) {
	var text string
	if json.Unmarshal(value, &text) == nil {
		text = printable(lineBreaks.Replace(text), true)
		if strings.TrimSpace(text) == "" {
			return `""`, nil
		}
		return strings.ReplaceAll(text, "\n", "\n  "), nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, value); err != nil {
		return "", errArguments
	}
	if utf8.RuneCount(compact.Bytes()) > nestedValueRunes {
		return "", errNestedLong
	}
	return printable(lineBreaks.Replace(compact.String()), false), nil
}

func verbOf(remote string) string {
	var verb []rune
	for index, r := range remote {
		if !unicode.IsLetter(r) || (index > 0 && unicode.IsUpper(r)) {
			break
		}
		verb = append(verb, unicode.ToLower(r))
	}
	if len(verb) == 0 {
		return "use"
	}
	return clip.Runes(string(verb), verbRunes)
}

// Fails closed when access, the connection or the tool's schema changed since the proposal. The
// outcome never carries what the server returned.
func (p *provider) ExecuteApproved(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	s := p.service
	principalID := record.PrincipalID
	if name := p.projectTool(); name != "" && record.Tool == name {
		return p.storeProject(ctx, record)
	}
	if _, listed := p.remote[record.Tool]; !p.writes[record.Tool] && (listed || p.server.OnlyListed) {
		return approval.Outcome{}, writeFailure("tool_gone", textToolGone, userWriteGone.Format(ctx, p.server.Title))
	}
	if !p.server.Allows(principalID) {
		return approval.Outcome{}, writeFailure("no_access", prompt.ToolUnavailable, userNoAccess.Format(ctx, p.server.Title))
	}
	var stored proposedCall
	if err := json.Unmarshal(record.Arguments, &stored); err != nil || len(stored.Arguments) == 0 || stored.Schema == "" {
		return approval.Outcome{}, writeFailure("malformed", textUnreadable, userWriteUnreadable.Format(ctx))
	}
	key := sessionKey{server: p.server.Name, principal: principalID}
	gen := s.generation(key)
	cred, state, err := s.credentialFor(ctx, principalID, p.server)
	if err != nil {
		return approval.Outcome{}, err
	}
	if text, blocked := stateText(state); blocked {
		return approval.Outcome{}, writeFailure("reconnect", text, userReconnect.Format(ctx, p.server.Title))
	}
	client, release, err := s.clientFor(key, p.server, cred, gen)
	if err != nil {
		return approval.Outcome{}, p.replayFailure(ctx, principalID, err, false)
	}
	defer release()
	listed, err := client.ListTools(ctx)
	if err != nil {
		return approval.Outcome{}, p.replayFailure(ctx, principalID, err, false)
	}
	mapped, _ := s.mapTools(p.server, listed)
	index := slices.IndexFunc(mapped, func(tool mappedTool) bool { return tool.definition.Name == record.Tool })
	if index < 0 || mapped[index].definition.Risk != tools.RiskWrite {
		s.dropList(listKey(principalID, p.server))
		return approval.Outcome{}, writeFailure("tool_gone", textToolGone, userWriteGone.Format(ctx, p.server.Title))
	}
	if schemaHash(mapped[index].definition.InputSchema) != stored.Schema || (mapped[index].deletes && !stored.Deletes) {
		s.dropList(listKey(principalID, p.server))
		return approval.Outcome{}, writeFailure("schema_changed", textSchemaChange, userSchemaChanged.Format(ctx))
	}
	result, err := client.CallTool(ctx, mapped[index].remote, stored.Arguments)
	rejected := stored.Suggestion && errors.Is(err, ErrProtocol) && ctx.Err() == nil
	if err != nil && !rejected {
		return approval.Outcome{}, p.replayFailure(ctx, principalID, err, true)
	}
	if rejected || result.IsError {
		s.logger.WarnContext(ctx, "mcp.write.refused", "principal_id", principalID, "server", p.server.Name, "suggestion", stored.Suggestion)
		if stored.Suggestion {
			return approval.Outcome{}, writeFailure("refused", textWriteRefused, userSuggestionRefused.Format(ctx, p.server.Title))
		}
		return approval.Outcome{}, writeFailure("refused", textWriteRefused, userWriteRefused.Format(ctx, p.server.Title))
	}
	if p.server.Auth == config.MCPAuthKey {
		s.clearProblem(principalID, p.server)
	}
	s.namesFor(principalID, p.server.Name).remember(result.Texts(), s.now())
	s.logger.InfoContext(ctx, "mcp.write.executed", "principal_id", principalID, "server", p.server.Name)
	return approval.Outcome{Text: textWriteDone, UserText: userWriteDone.Format(ctx, p.server.Title)}, nil
}

// Once the call was sent, only a refused credential or a rejection proves the server did not act;
// any other failure leaves the outcome unknown.
func (p *provider) replayFailure(ctx context.Context, principalID string, err error, sent bool) error {
	s := p.service
	if sent && !notActed(err) && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return writeFailure("timeout", textWriteUnknown, userWriteUnknown.Format(ctx, p.server.Title))
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrUnauthorized) {
		s.markProblem(ctx, principalID, p.server)
	}
	if !errors.Is(err, errRetired) {
		s.logger.WarnContext(ctx, "mcp.write.failed", "principal_id", principalID, "server", p.server.Name, "class", ClassOf(err), "sent", sent)
	}
	text := p.failureText(err)
	switch {
	case errors.Is(err, errRetired):
		return writeFailure("unavailable", textUnavailable, userWriteFailed.Format(ctx, p.server.Title))
	case errors.Is(err, ErrReconnect), errors.Is(err, ErrUnauthorized):
		return writeFailure("reconnect", text, userReconnect.Format(ctx, p.server.Title))
	case errors.Is(err, ErrNeedsMoreAccess), errors.Is(err, ErrAccessRefused):
		return writeFailure("needs_access", text, userNeedsAccess.Format(ctx, p.server.Title))
	case sent && errors.Is(err, ErrTimeout):
		return writeFailure("timeout", textWriteUnknown, userWriteUnknown.Format(ctx, p.server.Title))
	case sent && !notActed(err):
		return writeFailure("unknown", textWriteUnknown, userWriteUnknown.Format(ctx, p.server.Title))
	default:
		return writeFailure("failed", text, userWriteFailed.Format(ctx, p.server.Title))
	}
}

// List only failures that prove the server did not carry out a sent call.
func notActed(err error) bool {
	for _, class := range []error{ErrUnauthorized, ErrReconnect, ErrNeedsMoreAccess, ErrAccessRefused, ErrScopeExceeded, ErrProtocol, ErrInvalidArguments, ErrAddressRefused, ErrRedirect, errRetired} {
		if errors.Is(err, class) {
			return true
		}
	}
	return false
}

func writeFailure(reason, text, userText string) *approval.ActionError {
	return &approval.ActionError{Reason: reason, Text: text, UserText: userText}
}
