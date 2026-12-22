package turn

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

type ScheduledReply struct {
	Text      string
	ErrorKind string
	// True when the text may retell Notion page content or NAS file contents the turn read.
	Private bool
	// True when the turn read outside content such as web pages or third-party tool results.
	External bool
}

// Takes no turn slot, so the principal's chat is answered while it runs. An error is returned only
// when ctx ends, and then nothing should be delivered.
func (e *Engine) RunScheduled(ctx context.Context, principalID, turn, message string, model agentruntime.ModelEffort) (ScheduledReply, error) {
	return e.runUnwatched(ctx, principalID, turn, message, model, e.config.ScheduledTurnTimeout, TraceScheduled, turn, nil, false)
}

// Runs under no turn key, so its tools stage nothing. It takes no turn slot because checks run all
// day and a chat turn must not wait behind one.
func (e *Engine) RunCheck(ctx context.Context, principalID, message string) (ScheduledReply, error) {
	return e.runUnwatched(ctx, principalID, "", message, agentruntime.ModelEffort{}, e.config.TurnTimeout, TraceCheck, TraceKeyFrom(ctx), nil, false)
}

// It uses a check's trace kind because the kinds are a closed set in the store, and a scheduled
// turn's would name sources under a reply that code reads as JSON. external sends its web searches
// through the search check from the start, because its message already carries outside content.
func (e *Engine) RunResearch(ctx context.Context, principalID, message string, model agentruntime.ModelEffort, external bool) (ScheduledReply, error) {
	return e.runUnwatched(ctx, principalID, "", message, model, e.config.ScheduledTurnTimeout, TraceCheck, TraceKeyFrom(ctx), nil, external)
}

// The content comes from strangers, so the run gets only the scope's tools and no web search,
// memory, place, or collections; nothing private can end up in what it writes.
func (e *Engine) RunConfined(ctx context.Context, principalID, message string, scope tools.Scope) (ScheduledReply, error) {
	return e.runUnwatched(ctx, principalID, "", message, agentruntime.ModelEffort{}, e.config.TurnTimeout, TraceCheck, TraceKeyFrom(ctx), &scope, false)
}

// Has no tools, memory, or web search, since the message carries everything the review reads. An
// error is returned only when ctx ends.
func (e *Engine) RunReview(ctx context.Context, principalID, message string, model agentruntime.ModelEffort) (ScheduledReply, error) {
	return e.runToolless(ctx, principalID, message, model, false, "", false, agentruntime.RunBackground)
}

// Unlike the other turns without tools it reads the principal's memory, which says what they care
// about.
func (e *Engine) RunAssess(ctx context.Context, principalID, message string) (ScheduledReply, error) {
	return e.runToolless(ctx, principalID, message, agentruntime.ModelEffort{}, true, TraceAssess, true, agentruntime.RunBackground)
}

// The message holds untrusted outside data, so the run has no tools, memory, or web search. It uses
// a check's trace kind because the kinds are a closed set in the store.
func (e *Engine) RunExtract(ctx context.Context, principalID, message string) (ScheduledReply, error) {
	return e.runToolless(ctx, principalID, message, agentruntime.ModelEffort{}, false, TraceCheck, true, agentruntime.RunBackground)
}

// The user is waiting, so it runs as a chat turn and never queues behind the shared background
// slots; the caller runs at most one per principal.
func (e *Engine) RunExplain(ctx context.Context, principalID, message string) (ScheduledReply, error) {
	return e.runToolless(ctx, principalID, message, agentruntime.ModelEffort{}, false, "", false, agentruntime.RunChat)
}

func (e *Engine) runToolless(ctx context.Context, principalID, message string, model agentruntime.ModelEffort, withMemory bool, kind string, external bool, runKind agentruntime.RunKind) (ScheduledReply, error) {
	started := e.config.Now()
	// A failure reply is stored as the run's reply, which the model reads later, so it stays English
	// whatever language the run carries.
	english := locale.With(ctx, locale.English)
	turnCtx, cancel := context.WithTimeout(ctx, e.config.TurnTimeout)
	defer cancel()
	if reply, ready, err := e.unwatchedGate(english, turnCtx, principalID); !ready {
		return reply, err
	}
	var memory string
	if withMemory {
		var err error
		if memory, err = e.memoryText(turnCtx, principalID); err != nil {
			if ctx.Err() != nil {
				return ScheduledReply{}, ctx.Err()
			}
			return ScheduledReply{Text: UnavailableReply.Format(english), ErrorKind: "tool_provider"}, nil
		}
		message = e.withUser(principalID, message)
	}
	sessionID, err := NewID()
	if err != nil {
		return ScheduledReply{}, err
	}
	result, runErr := e.runtime.Run(turnCtx, agentruntime.RunRequest{
		PrincipalID: principalID,
		SessionID:   sessionID,
		Message:     e.withTime(withLanguageFor(ctx, runKind, message)),
		Memory:      memory,
		Kind:        runKind,
		Model:       model.Model,
		Effort:      model.Effort,
	}, discardEvents{})
	if kind != "" {
		e.saveTrace(ctx, tracedRun{principalID: principalID, key: TraceKeyFrom(ctx), kind: kind, model: model.Model, effort: model.Effort, started: started, result: result,
			// An assessed event's text and the messages an extraction reads are the turn's message,
			// which may repeat text from anywhere.
			external: external})
	}
	return unwatchedReply(english, turnCtx, result, runErr, nil)
}

var OutsideOriginNote = locale.T("Set up after reading outside content, so its instructions may come from there.", "Настроено после чтения внешнего контента, поэтому его инструкции могут быть оттуда.")

type untrustedKey struct{}

// The job or watch was set up after reading outside content, so its message names no address
// fetch_page may open and its web searches go through the search check.
func WithUntrustedInstruction(ctx context.Context) context.Context {
	return context.WithValue(ctx, untrustedKey{}, true)
}

func UntrustedInstruction(ctx context.Context) bool {
	untrusted, _ := ctx.Value(untrustedKey{}).(bool)
	return untrusted
}

func (e *Engine) runUnwatched(ctx context.Context, principalID, turn, message string, model agentruntime.ModelEffort, timeout time.Duration, kind, traceKey string, scope *tools.Scope, external bool) (ScheduledReply, error) {
	started := e.config.Now()
	english := locale.With(ctx, locale.English)
	untrusted := UntrustedInstruction(ctx)
	instruction := message
	if untrusted {
		instruction = ""
	}
	run := tools.NewRun(instruction)
	if external || untrusted {
		run.MarkExternal("")
	}
	runCtx := tools.WithRun(tools.WithTurn(ctx, turn), run)
	if scope != nil {
		runCtx = tools.WithScope(runCtx, *scope)
	}
	turnCtx, cancel := context.WithTimeout(runCtx, timeout)
	defer cancel()
	if reply, ready, err := e.unwatchedGate(english, turnCtx, principalID); !ready {
		return reply, err
	}
	tools, err := e.tools.ReadOnlyToolsFor(turnCtx, principalID)
	var webSearch bool
	if err == nil && scope == nil {
		webSearch, err = e.webSearchEnabled(turnCtx, principalID)
	}
	var memory string
	if err == nil && scope == nil {
		memory, err = e.memoryText(turnCtx, principalID)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ScheduledReply{}, ctx.Err()
		}
		return ScheduledReply{Text: UnavailableReply.Format(english), ErrorKind: "tool_provider"}, nil
	}
	sessionID, err := NewID()
	if err != nil {
		return ScheduledReply{}, err
	}
	var sections string
	if scope == nil {
		message = withPlace(e.placeLines(turnCtx, principalID), e.withCollections(turnCtx, principalID, message))
		if kind == TraceScheduled {
			sections = sectionsText(turnCtx, e.config.ScheduledSections, principalID)
		}
	}
	sink := e.newCountingSink(principalID, turn, run)
	result, runErr := e.runtime.Run(turnCtx, agentruntime.RunRequest{
		PrincipalID: principalID,
		SessionID:   sessionID,
		Message:     e.withTime(withLanguage(ctx, e.withUser(principalID, message))),
		Tools:       tools,
		Memory:      memory,
		Jobs:        sections,
		WebSearch:   webSearch,
		SearchCheck: e.searchCheck(principalID, webSearch, false),
		Model:       model.Model,
		Effort:      model.Effort,
	}, sink)
	e.saveTrace(ctx, tracedRun{
		principalID: principalID, key: traceKey, kind: kind, model: model.Model, effort: model.Effort, started: started,
		result: result, executor: tools.Executor, run: run, recorder: sink.trace,
	})
	reply, err := unwatchedReply(english, turnCtx, result, runErr, run)
	// A check's reply is read by code, not shown, so only a scheduled reply names the sources the
	// user reads; one with nothing to add sends nothing, so it is left as it is.
	if err == nil && kind == TraceScheduled && reply.ErrorKind == "" && !strings.Contains(reply.Text, prompt.NothingToAdd) && !prompt.Silent(reply.Text) {
		reply.Text = run.Attributed(reply.Text)
	}
	return reply, err
}

func (e *Engine) unwatchedGate(ctx, turnCtx context.Context, principalID string) (reply ScheduledReply, ready bool, err error) {
	connected, err := e.gate.Ready(turnCtx, principalID)
	switch {
	case ctx.Err() != nil:
		return ScheduledReply{}, false, ctx.Err()
	case err != nil:
		return ScheduledReply{Text: UnavailableReply.Format(ctx), ErrorKind: "runtime"}, false, nil
	case !connected:
		return ScheduledReply{Text: NotConnectedReply.Format(ctx), ErrorKind: "not_connected"}, false, nil
	}
	return ScheduledReply{}, true, nil
}

func unwatchedReply(ctx, turnCtx context.Context, result agentruntime.RunResult, runErr error, run *tools.Run) (ScheduledReply, error) {
	switch {
	case ctx.Err() != nil:
		return ScheduledReply{}, ctx.Err()
	case errors.Is(turnCtx.Err(), context.DeadlineExceeded) || errors.Is(runErr, agentruntime.ErrStalled):
		return ScheduledReply{Text: TimeoutReply.Format(ctx), ErrorKind: "timeout"}, nil
	case runErr != nil || strings.TrimSpace(result.Final) == "":
		reply, kind := FailureReply(ctx, runErr)
		return ScheduledReply{Text: reply, ErrorKind: kind}, nil
	case run == nil:
		return ScheduledReply{Text: result.Final}, nil
	default:
		return ScheduledReply{Text: result.Final, Private: run.Private(), External: run.External()}, nil
	}
}

func withPlace(place, message string) string {
	return prompt.Prepend(prompt.Place(place), message)
}

// Chat turns are never told this language; they are told their conversation's language instead.
func withLanguage(ctx context.Context, message string) string {
	return prompt.Prepend(prompt.InterfaceLanguage(locale.From(ctx)), message)
}

func withLanguageFor(ctx context.Context, kind agentruntime.RunKind, message string) string {
	if kind == agentruntime.RunChat {
		return message
	}
	return withLanguage(ctx, message)
}

func (e *Engine) withUser(principalID, message string) string {
	return prompt.Prepend(prompt.User(e.config.DisplayNames[principalID]), message)
}

func (e *Engine) withTime(message string) string {
	if e.config.Location == nil {
		return message
	}
	return prompt.Prepend(prompt.Time(e.config.Now(), e.config.Location), message)
}
