package eval

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

type ToolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Result    string          `json:"result"`
	IsError   bool            `json:"is_error,omitempty"`
}

type RunRecord struct {
	Request   agentruntime.RunRequest
	Events    []agentruntime.Event
	ToolCalls []ToolCall
	Result    agentruntime.RunResult
	Err       error
}

// It must forward the optional interfaces the wiring looks for on a runtime.
type Recorder struct {
	inner agentruntime.AgentRuntime
	// nil leaves production's prompt.
	sections *prompt.Sections

	mu   sync.Mutex
	runs []RunRecord
}

func NewRecorder(inner agentruntime.AgentRuntime) *Recorder { return &Recorder{inner: inner} }

func (r *Recorder) Mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.runs)
}

func (r *Recorder) Since(mark int) []RunRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]RunRecord(nil), r.runs[mark:]...)
}

func (r *Recorder) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	record := &runLog{}
	if r.sections != nil {
		request.PromptSections = r.sections
	}
	if request.Tools.Executor != nil {
		request.Tools.Executor = &recordingExecutor{inner: request.Tools.Executor, log: record}
	}
	result, err := r.inner.Run(ctx, request, &recordingSink{inner: sink, log: record})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, RunRecord{Request: request, Events: record.events, ToolCalls: record.toolCalls(), Result: result, Err: err})
	return result, err
}

func (r *Recorder) ForgetImages(ctx context.Context, principalID, runtimeSessionID string) error {
	if forgetter, ok := r.inner.(interface {
		ForgetImages(context.Context, string, string) error
	}); ok {
		return forgetter.ForgetImages(ctx, principalID, runtimeSessionID)
	}
	return nil
}

// A run's tools may be called in parallel.
type runLog struct {
	mu     sync.Mutex
	events []agentruntime.Event
	calls  []ToolCall
	ids    []string
}

// Tools the runtime runs itself, such as web_search inside Pi, show only in its tool_call and
// tool_result events.
func (l *runLog) toolCalls() []ToolCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	executed := make(map[string]int, len(l.ids))
	for i, id := range l.ids {
		if id != "" {
			executed[id] = i
		}
	}
	results := map[string]agentruntime.Event{}
	for _, event := range l.events {
		if event.Type == "tool_result" && event.CallID != "" {
			results[event.CallID] = event
		}
	}
	used := make([]bool, len(l.calls))
	var calls []ToolCall
	seen := map[string]bool{}
	for _, event := range l.events {
		if event.Type != "tool_call" || event.CallID == "" || seen[event.CallID] {
			continue
		}
		seen[event.CallID] = true
		if i, ok := executed[event.CallID]; ok {
			used[i] = true
			calls = append(calls, l.calls[i])
			continue
		}
		recorded := ToolCall{Name: event.Tool, Arguments: event.Arguments}
		if result, ok := results[event.CallID]; ok {
			recorded.Result, recorded.IsError = result.Text, result.IsError
		}
		calls = append(calls, recorded)
	}
	for i, call := range l.calls {
		if !used[i] {
			calls = append(calls, call)
		}
	}
	return calls
}

type recordingSink struct {
	inner agentruntime.EventSink
	log   *runLog
}

func (s *recordingSink) Emit(ctx context.Context, event agentruntime.Event) error {
	s.log.mu.Lock()
	s.log.events = append(s.log.events, event)
	s.log.mu.Unlock()
	if s.inner == nil {
		return nil
	}
	return s.inner.Emit(ctx, event)
}

type recordingExecutor struct {
	inner agentruntime.ToolExecutor
	log   *runLog
}

func (e *recordingExecutor) Execute(ctx context.Context, call agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	result, err := e.inner.Execute(ctx, call)
	recorded := ToolCall{Name: call.Name, Arguments: call.Arguments, Result: result.Text, IsError: result.IsError}
	if err != nil {
		recorded.IsError = true
	}
	e.log.mu.Lock()
	e.log.calls = append(e.log.calls, recorded)
	e.log.ids = append(e.log.ids, call.ID)
	e.log.mu.Unlock()
	return result, err
}
