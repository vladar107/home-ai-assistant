package placeholder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/vladar107/home-ai-assistant/internal/personal"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

// Runtime is the layer nearest the model. It hides the request's message, memory, jobs and tool
// guidance, deferred groups' guidance included, and every tool result, behind tokens, resolves the
// tokens in the model's tool arguments before a tool runs, and resolves them in the text the model
// streams and returns. The user's own saved email and phone become ⟦my-email⟧ and ⟦my-phone⟧ in
// all of that text, whether or not the rest is hidden. It fails the run when the vault or the
// saved details cannot be read, or the vault written, so raw text never goes out in place of
// tokens, and logs placeholder.vault.failed with the stage that failed.
type Runtime struct {
	inner   agentruntime.AgentRuntime
	vault   Vault
	details personal.Reader
	hide    bool
	logger  *slog.Logger
}

// NewRuntime wraps inner, reading each run's principal's saved details from details. With hide
// false only the user's own email and phone are hidden, but tokens are still resolved, so a token
// already in a resumed session keeps reaching tools and users as its real value. A nil logger logs
// nothing.
func NewRuntime(inner agentruntime.AgentRuntime, vault Vault, details personal.Reader, hide bool, logger *slog.Logger) *Runtime {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Runtime{inner: inner, vault: vault, details: details, hide: hide, logger: logger}
}

// toolGuidance tells the model how to use placeholders, so it never rebuilds a value from one.
const toolGuidance = "Email addresses and phone numbers reach you as placeholders: ⟦email-… domain⟧ or ⟦phone-…⟧. " +
	"Earlier turns may still hold ⟦address-…⟧ placeholders; pass them on exactly as written. " +
	"The user sees the real value wherever you write one, in your reply and in tool arguments alike. " +
	"So when the user asks for a value that reached you as a placeholder, answer with the placeholder exactly as written, brackets included; " +
	"never say it is hidden or that you cannot tell it. Never rewrite a placeholder as an address or number yourself."

// ownGuidance tells the model which fixed tokens stand for the user's saved details and where they
// may go, or returns "" when none are saved. It is added after hiding, which would neutralize its
// brackets, and it names only the saved kinds, never a value, so it changes only when the user
// saves or clears a kind.
func ownGuidance(details personal.Details) string {
	var tokens, names []string
	for _, kind := range []personal.Kind{personal.Email, personal.Phone, personal.Address} {
		if details.Has(kind) {
			token := "⟦my-" + string(kind) + "⟧"
			tokens, names = append(tokens, token), append(names, fixedName[token])
		}
	}
	if len(tokens) == 0 {
		return ""
	}
	verb, them := "stand", "them"
	if len(tokens) == 1 {
		verb, them = "stands", "it"
	}
	return fmt.Sprintf("%s %s for the user's own %s, which the user sees wherever you write %s; "+
		"pass %s exactly as written, use %s only when the task needs the user's contact details, "+
		"and share %s only in an assistant mail the user confirms on its card, since no other tool can store or send %s.",
		inWords(tokens), verb, inWords(names), them, them, them, them, them)
}

// inWords joins items as a list in a sentence: "a", "a and b", "a, b and c".
func inWords(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// webSearchTool is the runtime's own web search, which never reaches the tool executor.
const webSearchTool = "web_search"

const (
	stageDetails = "details"
	stageHide    = "hide"
	stageResolve = "resolve"
)

func (r *Runtime) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	failed := &failure{cancel: cancel, logger: r.logger, principalID: request.PrincipalID}
	details, err := r.details.PersonalDetails(ctx, request.PrincipalID)
	if err != nil {
		return agentruntime.RunResult{}, failed.fail(ctx, stageDetails, fmt.Errorf("placeholder: read personal details: %w", err))
	}
	mapper := New(r.vault, request.PrincipalID).WithDetails(details)
	for _, text := range []*string{&request.Message, &request.Memory, &request.Jobs, &request.Tools.Guidance} {
		if *text == "" {
			continue
		}
		hidden, err := mapper.conceal(ctx, *text, r.hide)
		if err != nil {
			return agentruntime.RunResult{}, failed.fail(ctx, stageHide, err)
		}
		*text = hidden
	}
	request.Tools.Groups = slices.Clone(request.Tools.Groups)
	for i, group := range request.Tools.Groups {
		if group.Guidance == "" {
			continue
		}
		hidden, err := mapper.conceal(ctx, group.Guidance, r.hide)
		if err != nil {
			return agentruntime.RunResult{}, failed.fail(ctx, stageHide, err)
		}
		request.Tools.Groups[i].Guidance = hidden
	}
	if !request.Tools.Empty() {
		if r.hide {
			request.Tools.Guidance = strings.TrimSpace(request.Tools.Guidance + "\n\n" + toolGuidance)
		}
		if own := ownGuidance(details); own != "" {
			request.Tools.Guidance = strings.TrimSpace(request.Tools.Guidance + "\n\n" + own)
		}
	}
	if request.Tools.Executor != nil {
		request.Tools.Executor = &executor{inner: request.Tools.Executor, mapper: mapper, hide: r.hide, failed: failed}
	}
	if request.SearchCheck != nil {
		request.SearchCheck = searchCheck(request.SearchCheck, mapper, failed)
	}
	events := &resolvingSink{inner: sink, mapper: mapper, stream: mapper.Stream(runCtx), failed: failed}
	result, err := r.inner.Run(runCtx, request, events)
	if err == nil {
		err = events.flush(runCtx)
	}
	if cause := failed.cause(); cause != nil {
		return agentruntime.RunResult{Usage: result.Usage, Model: result.Model, Tokens: result.Tokens}, cause
	}
	for _, text := range []*string{&result.Response, &result.Final} {
		resolved, resolveErr := mapper.ResolveText(ctx, *text)
		if resolveErr != nil {
			return agentruntime.RunResult{Usage: result.Usage, Model: result.Model, Tokens: result.Tokens}, failed.fail(ctx, stageResolve, resolveErr)
		}
		*text = resolved
	}
	return result, err
}

// ForgetImages forwards to the inner runtime when it keeps transcripts and does nothing otherwise.
func (r *Runtime) ForgetImages(ctx context.Context, principalID, runtimeSessionID string) error {
	if forgetter, ok := r.inner.(interface {
		ForgetImages(context.Context, string, string) error
	}); ok {
		return forgetter.ForgetImages(ctx, principalID, runtimeSessionID)
	}
	return nil
}

// failure keeps the first vault error of a run, logs it, and stops the run with it. A tool
// executor's error only reaches the model as a failed call, so the run is cancelled to fail the
// turn instead.
type failure struct {
	cancel      context.CancelCauseFunc
	logger      *slog.Logger
	principalID string

	mu  sync.Mutex
	err error
}

func (f *failure) fail(ctx context.Context, stage string, err error) error {
	f.mu.Lock()
	first := f.err == nil
	if first {
		f.err = err
	}
	f.mu.Unlock()
	if first {
		f.logger.WarnContext(ctx, "placeholder.vault.failed", "principal_id", f.principalID, "stage", stage, "error", err)
	}
	f.cancel(err)
	return err
}

func (f *failure) cause() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

type executor struct {
	inner  agentruntime.ToolExecutor
	mapper *Mapper
	hide   bool
	failed *failure
}

// undecodableArguments is what the model reads for a call whose arguments are not one JSON value.
const undecodableArguments = "The tool arguments could not be read; send them as one JSON object."

func (e *executor) Execute(ctx context.Context, call agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	if len(bytes.TrimSpace(call.Arguments)) > 0 && !json.Valid(call.Arguments) {
		return agentruntime.ToolResult{Text: undecodableArguments, IsError: true}, nil
	}
	arguments, err := e.mapper.ResolveArguments(ctx, call.Arguments)
	var refused *ResolveError
	if errors.As(err, &refused) {
		return agentruntime.ToolResult{Text: refused.Error(), IsError: true}, nil
	}
	if err != nil {
		return agentruntime.ToolResult{}, e.failed.fail(ctx, stageResolve, err)
	}
	call.Arguments = arguments
	result, err := e.inner.Execute(ctx, call)
	if err != nil {
		return agentruntime.ToolResult{}, err
	}
	if result.Text, err = e.mapper.conceal(ctx, result.Text, e.hide); err != nil {
		return agentruntime.ToolResult{}, e.failed.fail(ctx, stageHide, err)
	}
	return result, nil
}

// hiddenSearch is what the model reads for a web search whose query holds a placeholder.
const hiddenSearch = "The search was not run: its query holds a placeholder, and hidden values cannot be searched. Search without them."

// ownSearch is what the model reads for a web search whose query holds one of the user's own saved
// details as written.
const ownSearch = "The search was not run: its query holds the user's own email address, phone number or postal address, which never go into a web search. Search without them."

// searchCheck denies a web search whose query holds a placeholder, which the search would send out
// in place of the value, or one of the user's own saved details as written, such as the postal
// address, which is never hidden. Both are denied before check is asked, so no card offers them;
// other queries go to check.
func searchCheck(check agentruntime.SearchCheck, mapper *Mapper, failed *failure) agentruntime.SearchCheck {
	return func(ctx context.Context, query string) agentruntime.SearchDecision {
		held, err := mapper.HoldsPlaceholder(ctx, query)
		if err != nil {
			failed.fail(ctx, stageResolve, err)
		}
		if err != nil || held {
			return agentruntime.SearchDecision{Verdict: agentruntime.SearchDeny, Reason: "placeholder", Text: hiddenSearch}
		}
		if mapper.details.Contains(query) {
			return agentruntime.SearchDecision{Verdict: agentruntime.SearchDeny, Reason: "personal_details", Text: ownSearch}
		}
		return check(ctx, query)
	}
}

// resolvingSink resolves the tokens in the model's streamed text and in tool call arguments. Its stream holds a token split
// across deltas until it is whole, and releases what it holds before any other event, since a
// token never spans two messages.
type resolvingSink struct {
	inner  agentruntime.EventSink
	mapper *Mapper
	failed *failure

	mu     sync.Mutex
	stream *StreamResolver
}

func (s *resolvingSink) Emit(ctx context.Context, event agentruntime.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if event.Type == "text_delta" {
		text, err := s.stream.Write(event.Text)
		if err != nil {
			return s.failed.fail(ctx, stageResolve, err)
		}
		if text == "" {
			return nil
		}
		event.Text = text
		return s.emit(ctx, event)
	}
	if err := s.release(ctx); err != nil {
		return err
	}
	if event.Type == "tool_call" && len(event.Arguments) > 0 {
		// A web search holding a fixed token is always denied, and the turn's trace keeps its query
		// as the label, so the user's own detail stays a token there.
		resolved, err := s.mapper.resolveJSON(ctx, string(event.Arguments), event.Tool == webSearchTool)
		if err != nil {
			return s.failed.fail(ctx, stageResolve, err)
		}
		if json.Valid([]byte(resolved)) {
			event.Arguments = json.RawMessage(resolved)
		}
	}
	return s.emit(ctx, event)
}

func (s *resolvingSink) flush(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.release(ctx)
}

func (s *resolvingSink) release(ctx context.Context) error {
	held, err := s.stream.Flush()
	if err != nil {
		return s.failed.fail(ctx, stageResolve, err)
	}
	if held == "" {
		return nil
	}
	return s.emit(ctx, agentruntime.Event{Type: "text_delta", Text: held})
}

func (s *resolvingSink) emit(ctx context.Context, event agentruntime.Event) error {
	if s.inner == nil {
		return nil
	}
	return s.inner.Emit(ctx, event)
}
