package turn

import (
	"cmp"
	"context"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

type TaskRun struct {
	PrincipalID string
	// Names the task, so what its tools stage goes out with its report.
	Turn string
	// The report run shares it, so the report can be explained from everything that start of the
	// task did.
	Trace     string
	SessionID string
	Message   string
	// The trusted text the run may open links from; empty means Message.
	Instruction string
	// Earlier runs may have filled the session with outside content, so the run starts as having
	// read it.
	Continued bool
	// Zero still offers the tools but refuses every call, so a report run can only write up what
	// the session already holds.
	CallBudget int
	// Also leaves off the runtime's own web search, which no call budget reaches.
	Report bool
	Model  string
	Effort string
	Sink   agentruntime.EventSink
}

type TaskReply struct {
	Text      string
	ErrorKind string
}

// Takes no turn slot, so chat turns go on beside it, and its deadline is whatever ctx carries. An
// error is returned only when ctx ends.
func (e *Engine) RunTask(ctx context.Context, run TaskRun) (TaskReply, error) {
	// The run's tools write for the user in the caller's language, but its failure text is stored
	// in the task's result, which the model reads, so it stays English.
	english := locale.With(ctx, locale.English)
	record := tools.NewRun(cmp.Or(run.Instruction, run.Message))
	if run.Continued {
		record.MarkExternal("")
	}
	runCtx := tools.WithRun(tools.WithCallBudget(tools.WithTurn(ctx, run.Turn), run.CallBudget), record)
	connected, err := e.gate.Ready(runCtx, run.PrincipalID)
	switch {
	case ctx.Err() != nil:
		return TaskReply{}, ctx.Err()
	case err != nil:
		return TaskReply{Text: UnavailableReply.Format(english), ErrorKind: ErrorKindRuntime}, nil
	case !connected:
		return TaskReply{Text: NotConnectedReply.Format(english), ErrorKind: ErrorKindNotConnected}, nil
	}
	toolSet, err := e.tools.ReadOnlyToolsFor(runCtx, run.PrincipalID)
	var webSearch bool
	if err == nil && !run.Report {
		webSearch, err = e.webSearchEnabled(runCtx, run.PrincipalID)
	}
	var memory string
	if err == nil {
		memory, err = e.memoryText(runCtx, run.PrincipalID)
	}
	if err != nil {
		if ctx.Err() != nil {
			return TaskReply{}, ctx.Err()
		}
		return TaskReply{Text: UnavailableReply.Format(english), ErrorKind: ErrorKindToolProvider}, nil
	}
	message := e.withTime(withLanguage(ctx, e.withUser(run.PrincipalID, withPlace(e.placeLines(runCtx, run.PrincipalID), e.withCollections(runCtx, run.PrincipalID, run.Message)))))
	started := e.config.Now()
	counting := e.newCountingSink(run.PrincipalID, run.Turn, record)
	var sink agentruntime.EventSink = counting
	if run.Sink != nil {
		sink = sinks{sink, run.Sink}
	}
	result, runErr := e.runtime.Run(runCtx, agentruntime.RunRequest{
		PrincipalID: run.PrincipalID,
		SessionID:   run.SessionID,
		Message:     message,
		Tools:       toolSet,
		Memory:      memory,
		Jobs:        sectionsText(runCtx, e.config.Sections, run.PrincipalID),
		WebSearch:   webSearch,
		SearchCheck: e.searchCheck(run.PrincipalID, webSearch, false),
		Kind:        agentruntime.RunTask,
		Model:       run.Model,
		Effort:      run.Effort,
	}, sink)
	e.saveTrace(ctx, tracedRun{
		principalID: run.PrincipalID, key: run.Trace, kind: TraceTask, model: run.Model, effort: run.Effort, started: started,
		result: result, executor: toolSet.Executor, run: record, recorder: counting.trace,
	})
	switch {
	case ctx.Err() != nil:
		return TaskReply{}, ctx.Err()
	case runErr != nil || strings.TrimSpace(result.Final) == "":
		reply, kind := FailureReply(english, runErr)
		return TaskReply{Text: reply, ErrorKind: kind}, nil
	default:
		return TaskReply{Text: result.Final}, nil
	}
}

type sinks []agentruntime.EventSink

func (s sinks) Emit(ctx context.Context, event agentruntime.Event) error {
	for _, sink := range s {
		if err := sink.Emit(ctx, event); err != nil {
			return err
		}
	}
	return nil
}
