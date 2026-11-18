package pi_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/vladar107/home-ai-assistant/internal/observability"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	echoGuidance    = "Use echo_tool to repeat text."
	archiveSummary  = "Restore archived items."
	archiveGuidance = "Restore guidance: archive_restore brings an item back."
)

// groupedProvider offers echo_tool directly and archive_restore in the deferred archive group.
type groupedProvider struct {
	echoProvider
}

func (p *groupedProvider) Contribute(ctx context.Context, principal string) (tools.Contribution, error) {
	contribution, err := p.echoProvider.Contribute(ctx, principal)
	if err != nil || principal != p.principal {
		return contribution, err
	}
	contribution.Definitions = append(contribution.Definitions, tools.Definition{
		Name: "archive_restore", Description: "Restore an archived item.", InputSchema: json.RawMessage(`{"type":"object"}`),
		Risk: tools.RiskRead, DeferGroup: "archive",
	})
	contribution.Groups = []tools.Group{{Name: "archive", Summary: archiveSummary, Guidance: archiveGuidance}}
	return contribution, nil
}

func (p *groupedProvider) Execute(ctx context.Context, principal string, call tools.Call) (tools.Result, error) {
	if call.Name == "archive_restore" {
		p.mu.Lock()
		p.calls = append(p.calls, providerCall{principal: principal, call: call})
		p.mu.Unlock()
		return tools.Result{Text: "restored"}, nil
	}
	return p.echoProvider.Execute(ctx, principal, call)
}

func groupedSet(t *testing.T) (agentruntime.ToolSet, *groupedProvider) {
	t.Helper()
	provider := &groupedProvider{echoProvider{principal: testPrincipal, guidance: echoGuidance}}
	return toolSet(t, provider, testPrincipal), provider
}

func runKind(t *testing.T, r *pi.Runtime, session, message string, set agentruntime.ToolSet, kind agentruntime.RunKind) *eventSink {
	t.Helper()
	run := toolRequest(session, message, set)
	run.Kind = kind
	sink := &eventSink{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := r.Run(ctx, run, sink); err != nil {
		t.Fatal(err)
	}
	return sink
}

func TestChatTurnDefersGroupedToolsUntilTheModelLoadsThem(t *testing.T) {
	cfg := config(t)
	r := newRuntime(t, cfg)
	set, _ := groupedSet(t)
	runKind(t, r, "grouped", "hello", set, agentruntime.RunChat)
	report := readReport(t, cfg, testPrincipal, "grouped")

	want := `{"tools":[` +
		`{"name":"echo_tool","description":"Echo the text back.","parameters":` + echoSchema + `},` +
		`{"name":"archive_restore","description":"Restore an archived item.","parameters":{"type":"object"},"group":"archive"}],` +
		`"groups":[{"name":"archive","loaded":"` + archiveGuidance + `","reloaded":"The archive tools are already loaded; call them directly.\n\n` + archiveGuidance + `"}],` +
		`"loader":{"name":"load_tools","description":"` + prompt.LoadToolsDescription + `","parameters":` +
		`{"additionalProperties":false,"properties":{"group":{"description":"` + prompt.LoadToolsGroupDescription + `","enum":["archive"],"type":"string"}},"required":["group"],"type":"object"},` +
		`"unknown":"There is no tool group with that name. The groups are: archive."}}`
	if got := string(report.Tools); got != want {
		t.Errorf("tools.json =\n%s\nwant\n%s", got, want)
	}
	wantPrompt := prompt.System(true, echoGuidance, false, prompt.ToolGroup{Name: "archive", Summary: archiveSummary})
	if report.SystemPrompt != wantPrompt {
		t.Errorf("system prompt = %q, want %q", report.SystemPrompt, wantPrompt)
	}
	if !strings.Contains(report.SystemPrompt, "\n- archive: "+archiveSummary) || strings.Contains(report.SystemPrompt, archiveGuidance) {
		t.Errorf("system prompt should list the group without its guidance: %q", report.SystemPrompt)
	}
}

func TestUnattendedRunsDeclareEveryToolDirectly(t *testing.T) {
	for name, kind := range map[string]agentruntime.RunKind{"background": agentruntime.RunBackground, "task": agentruntime.RunTask} {
		t.Run(name, func(t *testing.T) {
			cfg := config(t)
			r := newRuntime(t, cfg)
			set, _ := groupedSet(t)
			runKind(t, r, "flat", "hello", set, kind)
			report := readReport(t, cfg, testPrincipal, "flat")

			want := `[{"name":"echo_tool","description":"Echo the text back.","parameters":` + echoSchema + `},` +
				`{"name":"archive_restore","description":"Restore an archived item.","parameters":{"type":"object"}}]`
			if got := string(report.Tools); got != want {
				t.Errorf("tools.json = %s, want %s", got, want)
			}
			if want := prompt.System(true, echoGuidance+"\n"+archiveGuidance, false); report.SystemPrompt != want {
				t.Errorf("system prompt = %q, want %q", report.SystemPrompt, want)
			}
		})
	}
}

func TestSetWithoutGroupsRunsAsBeforeGroupsExisted(t *testing.T) {
	// A set as the broker built it before groups: no Group on any definition and no Groups.
	set, _ := groupedSet(t)
	plain := agentruntime.ToolSet{
		Definitions: []agentruntime.ToolDefinition{{Name: "echo_tool", Description: "Echo the text back.", InputSchema: json.RawMessage(echoSchema)}},
		Guidance:    echoGuidance,
		Executor:    set.Executor,
	}
	for name, kind := range map[string]agentruntime.RunKind{"chat": agentruntime.RunChat, "background": agentruntime.RunBackground} {
		t.Run(name, func(t *testing.T) {
			cfg := config(t)
			r := newRuntime(t, cfg)
			runKind(t, r, "plain", "hello", plain, kind)
			report := readReport(t, cfg, testPrincipal, "plain")
			if got, want := string(report.Tools), `[{"name":"echo_tool","description":"Echo the text back.","parameters":`+echoSchema+`}]`; got != want {
				t.Errorf("tools.json = %s, want %s", got, want)
			}
			if got, want := report.SystemPrompt, prompt.System(true, echoGuidance, false); got != want {
				t.Errorf("system prompt = %q, want %q", got, want)
			}
		})
	}
}

func TestGroupLoadsStayInTheRuntimeAndAreCountedByGroup(t *testing.T) {
	cfg := config(t)
	reader := sdkmetric.NewManualReader()
	telemetry, err := observability.NewWithReader(reader)
	if err != nil {
		t.Fatal(err)
	}
	r := newRuntime(t, cfg)
	r.SetTelemetry(telemetry)
	set, provider := groupedSet(t)

	sink := runKind(t, r, "load", "fixture:load archive archive_restore {}", set, agentruntime.RunChat)
	if !slices.ContainsFunc(sink.events, func(event agentruntime.Event) bool {
		return event.Type == "tool_call" && event.Tool == agentruntime.LoadToolsName && event.LoadsTools() && string(event.Arguments) == `{"group":"archive"}`
	}) {
		t.Errorf("no load_tools call reached the sink: %+v", sink.events)
	}
	if !slices.ContainsFunc(sink.events, func(event agentruntime.Event) bool {
		return event.Type == "tool_result" && event.LoadsTools() && event.Text == archiveGuidance && !event.IsError
	}) {
		t.Errorf("the load did not answer with the group's guidance: %+v", sink.events)
	}
	if calls := provider.recorded(); len(calls) != 1 || calls[0].call.Name != "archive_restore" {
		t.Errorf("provider calls = %+v, want only the loaded tool's call", calls)
	}

	sink = runKind(t, r, "load-unknown", "fixture:load nonsense", set, agentruntime.RunChat)
	if !slices.ContainsFunc(sink.events, func(event agentruntime.Event) bool {
		return event.Type == "tool_result" && event.LoadsTools() && event.IsError && strings.Contains(event.Text, "The groups are: archive.")
	}) {
		t.Errorf("an unknown group was not refused with the valid ones: %+v", sink.events)
	}

	loads := map[string]int64{}
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "home_agent.tool.group_loads" {
				continue
			}
			for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
				group, _ := point.Attributes.Value("home_agent.group")
				loads[group.AsString()] += point.Value
			}
		}
	}
	if len(loads) != 2 || loads["archive"] != 1 || loads["unknown"] != 1 {
		t.Errorf("group loads = %v, want one of archive and one unknown", loads)
	}
}
