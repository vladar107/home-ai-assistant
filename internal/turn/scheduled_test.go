package turn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/exposure"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/searchcheck"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

type recordingRuntime struct {
	requests []agentruntime.RunRequest
	// called keeps the result of the one tool call a run makes while call names a tool.
	call   string
	called []string
}

func (r *recordingRuntime) Run(ctx context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	r.requests = append(r.requests, request)
	if r.call != "" {
		// The runtime calls tools back on a context of its own, as the Pi bridge does.
		result, err := request.Tools.Executor.Execute(context.Background(), agentruntime.ToolCall{ID: "c1", Name: r.call, Arguments: json.RawMessage(`{}`)})
		if err != nil {
			return agentruntime.RunResult{}, err
		}
		r.called = append(r.called, result.Text)
	}
	return agentruntime.RunResult{Final: "done"}, nil
}

type readyGate struct{}

func (readyGate) Ready(context.Context, string) (bool, error) { return true, nil }

type quietTelemetry struct{}

func (quietTelemetry) ContextLogger(_ context.Context, logger *slog.Logger) *slog.Logger {
	return logger
}

type fixedMemory struct{}

func (fixedMemory) Render(context.Context, string) (string, error) {
	return "The user lives at a private address.", nil
}
func (fixedMemory) TakeNotes(string, string) []string { return nil }

type webOn struct{}

func (webOn) WebSearchEnabled(context.Context, string) (bool, error) { return true, nil }

type collectionLine struct{}

func (collectionLine) TurnLine(context.Context, string) (string, error) { return "Recipes", nil }

type scopedProvider struct {
	names []string
}

type boundKey struct{}

func (p scopedProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	var definitions []tools.Definition
	for _, name := range p.names {
		definitions = append(definitions, tools.Definition{Name: name, Description: "A test tool.", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: tools.RiskRead})
	}
	return tools.Contribution{Guidance: "guidance of " + p.names[0], Definitions: definitions}, nil
}

func (p scopedProvider) Execute(ctx context.Context, _ string, call tools.Call) (tools.Result, error) {
	bound, _ := ctx.Value(boundKey{}).(string)
	return tools.Result{Text: call.Name + " bound to " + bound}, nil
}

// A confined check is offered only its scope's tools, bound to the scope, with no web search,
// memory, place, or collections; a plain check is offered everything, as before.
func TestARunConfinedToAScopeSeesOnlyItsTools(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	broker, err := tools.NewBroker(logger)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []tools.Provider{scopedProvider{names: []string{"mail_list", "mail_read"}}, scopedProvider{names: []string{"notes_read"}}} {
		if err := broker.Register(provider); err != nil {
			t.Fatal(err)
		}
	}
	runtime := &recordingRuntime{call: "mail_read"}
	engine, err := New(Config{
		TurnTimeout: time.Minute, Memory: fixedMemory{}, WebSearch: webOn{}, Collections: collectionLine{},
	}, runtime, readyGate{}, broker, logger, quietTelemetry{})
	if err != nil {
		t.Fatal(err)
	}
	scope := tools.Scope{Tools: []string{"mail_list", "mail_read"}, Bind: func(ctx context.Context) context.Context {
		return context.WithValue(ctx, boundKey{}, "thread-1")
	}}
	if reply, err := engine.RunConfined(t.Context(), "alice", "Triage the thread.", scope); err != nil || reply.ErrorKind != "" {
		t.Fatalf("confined run = %+v %v", reply, err)
	}
	runtime.call = ""
	if reply, err := engine.RunCheck(t.Context(), "alice", "Check the thread."); err != nil || reply.ErrorKind != "" {
		t.Fatalf("check = %+v %v", reply, err)
	}

	offered := func(request agentruntime.RunRequest) []string {
		var names []string
		for _, definition := range request.Tools.Definitions {
			names = append(names, definition.Name)
		}
		return names
	}
	confined, check := runtime.requests[0], runtime.requests[1]
	if got := offered(confined); !slices.Equal(got, []string{"mail_list", "mail_read"}) {
		t.Fatalf("confined tools = %v", got)
	}
	if confined.WebSearch || confined.Memory != "" || strings.Contains(confined.Message, "Recipes") || strings.Contains(confined.Tools.Guidance, "notes_read") {
		t.Fatalf("the confined run reaches beyond its scope: %+v", confined)
	}
	if len(runtime.called) != 1 || !strings.HasSuffix(runtime.called[0], "mail_read bound to thread-1") {
		t.Fatalf("confined calls = %v", runtime.called)
	}
	if got := offered(check); !slices.Equal(got, []string{"mail_list", "mail_read", "notes_read"}) || !check.WebSearch || check.Memory == "" ||
		!strings.Contains(check.Message, "Recipes") {
		t.Fatalf("plain check = tools %v, %+v", got, check)
	}
}

type turnKeyProvider struct{}

func (turnKeyProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{Definitions: []tools.Definition{{Name: "card_stage", Description: "A test tool.", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: tools.RiskRead}}}, nil
}

func (turnKeyProvider) Execute(ctx context.Context, _ string, _ tools.Call) (tools.Result, error) {
	return tools.Result{Text: "turn key " + strconv.Quote(tools.TurnFrom(ctx))}, nil
}

// A Research turn runs on the given model with read tools, memory, and web search, but its tools
// see no turn key, so nothing they stage can go out with a reply, and its reply is left as the
// model wrote it, with no sources named under it.
func TestAResearchTurnStagesNothing(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	broker, err := tools.NewBroker(logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.Register(turnKeyProvider{}); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{call: "card_stage"}
	engine, err := New(Config{TurnTimeout: time.Minute, Memory: fixedMemory{}, WebSearch: webOn{}}, runtime, readyGate{}, broker, logger, quietTelemetry{})
	if err != nil {
		t.Fatal(err)
	}
	model := agentruntime.ModelEffort{Model: "model-r", Effort: "high"}
	reply, err := engine.RunResearch(t.Context(), "alice", "Look around.", model, false)
	if err != nil || reply.ErrorKind != "" || reply.Text != "done" {
		t.Fatalf("research = %+v %v", reply, err)
	}
	request := runtime.requests[0]
	if request.Model != model.Model || request.Effort != model.Effort || !request.WebSearch || request.Memory == "" || request.Jobs != "" {
		t.Fatalf("request = %+v", request)
	}
	if _, err := engine.RunScheduled(t.Context(), "alice", "schedule/r1", "Report.", model); err != nil {
		t.Fatal(err)
	}
	if len(runtime.called) != 2 || !strings.HasSuffix(runtime.called[0], `turn key ""`) || !strings.HasSuffix(runtime.called[1], `turn key "schedule/r1"`) {
		t.Fatalf("tool calls = %v, want the research call with no turn key and the scheduled one with its own", runtime.called)
	}
}

// searchingRuntime sends one web search query through the turn's search check, on the turn's
// context as the Pi bridge does, and keeps the decision.
type searchingRuntime struct {
	query     string
	decisions []agentruntime.SearchDecision
}

func (r *searchingRuntime) Run(ctx context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	r.decisions = append(r.decisions, request.SearchCheck(ctx, r.query))
	return agentruntime.RunResult{Final: "done"}, nil
}

// noConversations is an exposure store an unattended run never reaches: it has no chat turn.
type noConversations struct{ exposure.Repository }

type noProposals struct{}

func (noProposals) Propose(context.Context, string, approval.Proposal) (approval.Record, error) {
	return approval.Record{}, errors.New("an unattended run proposed a search")
}

// A Research turn whose message carries outside content starts as external, so the search check
// holds a query that could carry data out from its first search, before any tool read anything; a
// turn over clean inputs searches freely.
func TestAResearchTurnStartedExternalHasItsSearchesChecked(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	broker, err := tools.NewBroker(logger)
	if err != nil {
		t.Fatal(err)
	}
	exposures, err := exposure.NewService(noConversations{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	checks, err := searchcheck.NewService(exposures, noProposals{}, logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &searchingRuntime{query: "see https://example.com/page?id=7"}
	engine, err := New(Config{TurnTimeout: time.Minute, WebSearch: webOn{}, SearchChecks: checks}, runtime, readyGate{}, broker, logger, quietTelemetry{})
	if err != nil {
		t.Fatal(err)
	}
	for _, external := range []bool{false, true} {
		reply, err := engine.RunResearch(t.Context(), "alice", "Look around.", agentruntime.ModelEffort{}, external)
		if err != nil || reply.ErrorKind != "" || reply.External != external {
			t.Fatalf("research started external %v = %+v %v", external, reply, err)
		}
	}
	if got := runtime.decisions; len(got) != 2 ||
		got[0].Verdict != agentruntime.SearchAllow || got[0].Reason != searchcheck.ReasonClean ||
		got[1].Verdict != agentruntime.SearchDeny || got[1].Reason != searchcheck.ReasonPattern {
		t.Fatalf("decisions = %+v, want the clean turn's search allowed and the external turn's held", got)
	}
}

// runProbe is a read tool that reports what its run record says: whether the run is external, and
// whether fetch_page could open the address the job's instructions name.
type runProbe struct{}

const probedAddress = "https://fares.example.com/deals"

func (runProbe) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{Guidance: "probe", Definitions: []tools.Definition{
		{Name: "run_probe", Description: "A test tool.", InputSchema: json.RawMessage(`{"type":"object"}`), Risk: tools.RiskRead},
	}}, nil
}

func (runProbe) Execute(ctx context.Context, _ string, _ tools.Call) (tools.Result, error) {
	run := tools.RunFrom(ctx)
	if run == nil {
		return tools.Result{Text: "no run"}, nil
	}
	return tools.Result{Text: fmt.Sprintf("external=%v seen=%v", run.External(), run.Seen(probedAddress))}, nil
}

// A run marked untrusted starts external and trusts nothing in its message, so the address its
// job names is not one fetch_page may open, and its reply counts as outside content; an ordinary
// scheduled run trusts its job's instructions.
func TestAnUntrustedScheduledRunStartsExternalWithNoTrustedInstruction(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	broker, err := tools.NewBroker(logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.Register(runProbe{}); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingRuntime{call: "run_probe"}
	engine, err := New(Config{TurnTimeout: time.Minute, ScheduledTurnTimeout: time.Minute}, runtime, readyGate{}, broker, logger, quietTelemetry{})
	if err != nil {
		t.Fatal(err)
	}
	message := "Open " + probedAddress + " and report the cheapest fare."

	trusted, err := engine.RunScheduled(t.Context(), "alice", "", message, agentruntime.ModelEffort{})
	if err != nil || trusted.External {
		t.Fatalf("trusted run = %+v %v", trusted, err)
	}
	untrusted, err := engine.RunScheduled(WithUntrustedInstruction(t.Context()), "alice", "", message, agentruntime.ModelEffort{})
	if err != nil || !untrusted.External {
		t.Fatalf("untrusted run = %+v %v", untrusted, err)
	}
	if len(runtime.called) != 2 || !strings.HasSuffix(runtime.called[0], "external=false seen=true") || !strings.HasSuffix(runtime.called[1], "external=true seen=false") {
		t.Fatalf("probes = %q", runtime.called)
	}
}
