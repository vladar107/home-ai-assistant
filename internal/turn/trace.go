package turn

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	TraceChat      = "chat"
	TraceScheduled = "scheduled"
	TraceTask      = "task"
	TraceCheck     = "check"
	TraceAssess    = "assess"
	// A message that code decided on with no model turn, such as a watch alert a code check raised.
	TraceCode = "code"
)

const (
	MaximumTraceDetailRunes = 4000
	maximumTraceCalls       = 100
	traceStoreTimeout       = 5 * time.Second
	// A longer call ID still matches the call's events and the broker's record, but is not stored.
	maximumCallIDBytes = 1000
)

// The model chooses the name, so one of any other shape is kept as "invalid".
var traceToolPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Holds no arguments and no results. Runs that share a key, such as a background task's run and its
// report run, add up to one trace.
type Trace struct {
	PrincipalID string
	Key         string
	Kind        string
	// Empty means the runtime's default.
	Model      string
	Effort     string
	Detail     string
	StartedAt  time.Time
	FinishedAt time.Time
	External   bool
	Private    bool
	Calls      []TraceCall
}

// Label may be private, so it is kept only in its owner's database and never logged or exported.
type TraceCall struct {
	Sequence    int
	CallID      string
	Tool        string
	Outcome     string
	Duration    time.Duration
	ResultBytes int
	Label       string
}

type TraceStore interface {
	// Adds its calls to those of an earlier trace under the same key.
	SaveTurnTrace(ctx context.Context, trace Trace) error
	MessageRecorder
}

// A message whose key has no trace, such as a reminder's, is not recorded.
type MessageRecorder interface {
	RecordTurnMessage(ctx context.Context, principalID, key string, chatID, messageID int64) error
}

// The message is already in the chat, so a failure costs only its explanation and is logged rather
// than returned.
func RecordMessage(ctx context.Context, recorder MessageRecorder, logger *slog.Logger, principalID, key string, chatID, messageID int64) {
	if recorder == nil || key == "" || messageID <= 0 {
		return
	}
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), traceStoreTimeout)
	defer cancel()
	if err := recorder.RecordTurnMessage(storeCtx, principalID, key, chatID, messageID); err != nil {
		logger.WarnContext(ctx, "turn.trace.message_failed", "principal_id", principalID, "error", err)
	}
}

type traceKey struct{}

// For turns that have no key of their own; without one such a turn keeps no trace.
func WithTraceKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, traceKey{}, key)
}

func TraceKeyFrom(ctx context.Context) string {
	key, _ := ctx.Value(traceKey{}).(string)
	return key
}

// For calls the broker did not report on.
const (
	callSucceeded  = "success"
	callFailed     = "failed"
	callUnfinished = "unfinished"
)

// The runtime's own web search never reaches the broker, so the events are the only record of it.
type traceRecorder struct {
	now func() time.Time

	mu      sync.Mutex
	calls   []TraceCall
	started []time.Time
	ended   []bool
	// End events repeat the name the start event gave, even when the kept name is "invalid".
	names []string
}

func (r *traceRecorder) start(event agentruntime.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) >= maximumTraceCalls {
		return
	}
	call := TraceCall{Sequence: len(r.calls) + 1, CallID: event.CallID, Tool: event.Text}
	if !traceToolPattern.MatchString(call.Tool) {
		call.Tool = "invalid"
	}
	if call.Tool == WebSearchTool {
		call.Label = searchLabel(event.Arguments)
	}
	r.calls = append(r.calls, call)
	r.started = append(r.started, r.now())
	r.ended = append(r.ended, false)
	r.names = append(r.names, event.Text)
}

// A runtime without call IDs has its result matched to the oldest unfinished call of the same tool.
func (r *traceRecorder) end(event agentruntime.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := range r.calls {
		call := &r.calls[index]
		if r.ended[index] || call.CallID != event.CallID || (event.CallID == "" && r.names[index] != event.Tool) {
			continue
		}
		r.ended[index] = true
		call.Duration = r.now().Sub(r.started[index])
		call.ResultBytes = len(event.Text)
		call.Outcome = callSucceeded
		if event.IsError {
			call.Outcome = callFailed
		}
		return
	}
}

// The broker's outcome is finer than the runtime's error flag.
func (r *traceRecorder) finish(log *tools.CallLog) []TraceCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := make([]TraceCall, len(r.calls))
	copy(calls, r.calls)
	for index := range calls {
		call := &calls[index]
		if log != nil && call.CallID != "" {
			if record, found := log.Call(call.CallID); found {
				call.Outcome = record.Outcome
				if record.Label != "" {
					call.Label = record.Label
				}
			}
		}
		if call.Outcome == "" {
			call.Outcome = callUnfinished
		}
		if len(call.CallID) > maximumCallIDBytes {
			call.CallID = ""
		}
	}
	return calls
}

// The arguments are read in memory only and never stored.
func searchLabel(arguments json.RawMessage) string {
	var search struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(arguments, &search); err != nil {
		return ""
	}
	return tools.CleanLabel(strings.TrimSpace(search.Query))
}

func callLogOf(executor agentruntime.ToolExecutor) *tools.CallLog {
	logged, ok := executor.(interface{ CallLog() *tools.CallLog })
	if !ok {
		return nil
	}
	return logged.CallLog()
}

type tracedRun struct {
	principalID string
	key         string
	kind        string
	model       string
	effort      string
	started     time.Time
	result      agentruntime.RunResult
	executor    agentruntime.ToolExecutor
	run         *tools.Run
	recorder    *traceRecorder
	// The run's message is itself outside content, such as an inbound event's assessment.
	external bool
}

func (e *Engine) traceOf(traced tracedRun) Trace {
	trace := Trace{
		PrincipalID: traced.principalID,
		Key:         traced.key,
		Kind:        traced.kind,
		Model:       traced.result.Model,
		Effort:      traced.effort,
		StartedAt:   traced.started,
		FinishedAt:  e.config.Now(),
		External:    traced.external,
	}
	if trace.Model == "" {
		trace.Model = traced.model
	}
	if traced.run != nil {
		trace.External, trace.Private = trace.External || traced.run.External(), traced.run.Private()
	}
	if traced.recorder != nil {
		trace.Calls = traced.recorder.finish(callLogOf(traced.executor))
	}
	return trace
}

// A failure never fails the turn and is logged without any label, which may be private.
func (e *Engine) saveTrace(ctx context.Context, traced tracedRun) {
	if e.config.Traces == nil || traced.key == "" {
		return
	}
	e.storeTrace(ctx, e.traceOf(traced))
}

// Keeps the write off the path to the reply; RecordTurnMessage waits for it, so a reply is never
// linked before its trace is there.
func (e *Engine) saveTraceLater(ctx context.Context, traced tracedRun) {
	if e.config.Traces == nil || traced.key == "" {
		return
	}
	trace := e.traceOf(traced)
	id := pendingID(trace.PrincipalID, trace.Key)
	e.pendingMu.Lock()
	if e.pendingClosed {
		e.pendingMu.Unlock()
		e.storeTrace(ctx, trace)
		return
	}
	done := make(chan struct{})
	e.pending[id] = done
	e.pendingWG.Add(1)
	e.pendingMu.Unlock()
	go func() {
		defer e.pendingWG.Done()
		e.storeTrace(ctx, trace)
		e.pendingMu.Lock()
		if e.pending[id] == done {
			delete(e.pending, id)
		}
		e.pendingMu.Unlock()
		close(done)
	}()
}

func pendingID(principalID, key string) string { return principalID + "\x00" + key }

func (e *Engine) storeTrace(ctx context.Context, trace Trace) {
	storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), traceStoreTimeout)
	defer cancel()
	if err := e.config.Traces.SaveTurnTrace(storeCtx, trace); err != nil {
		e.telemetry.ContextLogger(ctx, e.logger).WarnContext(ctx, "turn.trace.failed", "principal_id", trace.PrincipalID, "kind", trace.Kind, "error", err)
	}
}

// Waits for a write of the trace still on its way, so the link finds it.
func (e *Engine) RecordTurnMessage(ctx context.Context, principalID, key string, chatID, messageID int64) error {
	if e.config.Traces == nil {
		return nil
	}
	e.pendingMu.Lock()
	done := e.pending[pendingID(principalID, key)]
	e.pendingMu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return e.config.Traces.RecordTurnMessage(ctx, principalID, key, chatID, messageID)
}

func (e *Engine) Shutdown(ctx context.Context) error {
	e.pendingMu.Lock()
	e.pendingClosed = true
	e.pendingMu.Unlock()
	done := make(chan struct{})
	go func() {
		e.pendingWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("shutdown turn traces: %w", ctx.Err())
	}
}
