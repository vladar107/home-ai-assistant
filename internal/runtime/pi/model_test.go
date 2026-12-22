package pi_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/observability"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	"github.com/vladar107/home-ai-assistant/internal/testutil/pifixture"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func flagValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	index := slices.Index(args, flag)
	if index < 0 || index+1 >= len(args) {
		t.Fatalf("%s missing from %v", flag, args)
	}
	return args[index+1]
}

func TestEveryRunNamesModelAndEffort(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	tests := []struct {
		name         string
		kind         agentruntime.RunKind
		model        string
		effort       string
		wantModel    string
		wantThinking string
	}{
		{"background run without a pair uses the default", agentruntime.RunBackground, "", "", "fixture-model", "low"},
		{"chat run without a pair uses the default", agentruntime.RunChat, "", "", "fixture-model", "low"},
		{"task run with its own pair", agentruntime.RunTask, "task-model", "high", "task-model", "high"},
		{"chat override", agentruntime.RunChat, "chosen-model", "max", "chosen-model", "max"},
		{"model without effort runs on medium", agentruntime.RunChat, "chosen-model", "", "chosen-model", "medium"},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			session := "pair-" + string(rune('a'+i))
			run := request(session, "fixture:model")
			run.Kind, run.Model, run.Effort = tc.kind, tc.model, tc.effort
			result, err := r.Run(context.Background(), run, &eventSink{})
			if err != nil {
				t.Fatal(err)
			}
			report := readReport(t, cfg, testPrincipal, session)
			if got := flagValue(t, report.Args, "--model"); got != tc.wantModel {
				t.Errorf("--model = %q, want %q", got, tc.wantModel)
			}
			if got := flagValue(t, report.Args, "--thinking"); got != tc.wantThinking {
				t.Errorf("--thinking = %q, want %q", got, tc.wantThinking)
			}
			if result.Model != tc.wantModel {
				t.Errorf("answering model = %q, want %q", result.Model, tc.wantModel)
			}
		})
	}
}

func TestResumedSessionIsGivenTheFlagsAgain(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	first := request("resumed", "remember amber")
	first.Model, first.Effort = "first-model", "high"
	if _, err := r.Run(context.Background(), first, &eventSink{}); err != nil {
		t.Fatal(err)
	}
	second := request("resumed", "fixture:model")
	if _, err := r.Run(context.Background(), second, &eventSink{}); err != nil {
		t.Fatal(err)
	}
	report := readReport(t, cfg, testPrincipal, "resumed")
	if got := flagValue(t, report.Args, "--model"); got != "fixture-model" {
		t.Errorf("--model on the resumed run = %q, want the default", got)
	}
	if got := flagValue(t, report.Args, "--thinking"); got != "low" {
		t.Errorf("--thinking on the resumed run = %q, want the default", got)
	}
}

func TestResultReportsAnsweringModelAndTokens(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	reader := sdkmetric.NewManualReader()
	telemetry, err := observability.NewWithReader(reader)
	if err != nil {
		t.Fatal(err)
	}
	r := newRuntime(t, cfg)
	r.SetTelemetry(telemetry)
	run := request("tokens", "fixture:model")
	run.Model, run.Effort = "chosen-model", "high"
	result, err := r.Run(context.Background(), run, &eventSink{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (agentruntime.TokenCounts{Input: 40, Output: 7, CacheRead: 30, CacheWrite: 3}); result.Tokens != want {
		t.Errorf("tokens = %+v, want %+v", result.Tokens, want)
	}
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	efforts := map[string]bool{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "home_agent.model.tokens" {
				continue
			}
			for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
				effort, _ := point.Attributes.Value("home_agent.effort")
				efforts[effort.AsString()] = true
			}
		}
	}
	if len(efforts) != 1 || !efforts["high"] {
		t.Errorf("token metrics carry efforts %v, want only the requested one", efforts)
	}
}

func TestRunRejectsAnUnknownEffortBeforeStartingPi(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	run := request("bad-effort", "fixture:model")
	run.Model, run.Effort = "chosen-model", "extreme"
	if _, err := r.Run(context.Background(), run, &eventSink{}); err == nil {
		t.Fatal("an unknown effort was accepted")
	}
	if _, err := os.Stat(pifixture.ReportPath(sessionDir(cfg, testPrincipal), "bad-effort")); err == nil {
		t.Fatal("Pi was started")
	}
}

func TestEveryRunSavesTheModelsPiOffers(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	catalog := modelcatalog.New(cfg.ProfilesDir, cfg.Provider)
	if _, err := r.Run(context.Background(), request("offered", "fixture:model"), &eventSink{}); err != nil {
		t.Fatal(err)
	}
	if report := readReport(t, cfg, testPrincipal, "offered"); !slices.Equal(report.Commands, []string{"get_available_models"}) {
		t.Errorf("commands before the prompt = %v, want get_available_models", report.Commands)
	}
	models, err := catalog.Models(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"fixture-sol", "fixture-lite"}) {
		t.Fatalf("saved models = %v, want the provider's two models", ids)
	}

	result, err := r.Run(context.Background(), request("offered-fail", "fixture:models-fail"), &eventSink{})
	if err != nil || result.Response != "reply: fixture:models-fail" {
		t.Fatalf("turn with a failed model list = %q, %v; want its reply", result.Response, err)
	}
	if again, err := catalog.Models(context.Background(), testPrincipal); err != nil || len(again) != 2 {
		t.Errorf("after a failed answer: models = %d, %v; want the earlier list kept", len(again), err)
	}
}

// saveOlderModels gives the principal the list an earlier Pi release offered.
func saveOlderModels(t *testing.T, cfg pi.Config) {
	t.Helper()
	older := []json.RawMessage{json.RawMessage(`{"id":"older-model","name":"Older","provider":"fixture-provider","reasoning":true}`)}
	if err := modelcatalog.SaveOffered(agentDir(cfg, testPrincipal), cfg.Provider, older); err != nil {
		t.Fatal(err)
	}
}

func wantSavedModels(t *testing.T, cfg pi.Config, want ...string) {
	t.Helper()
	models, err := modelcatalog.New(cfg.ProfilesDir, cfg.Provider).Models(context.Background(), testPrincipal)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, want) {
		t.Errorf("saved models = %v, want %v", ids, want)
	}
}

// readModelsReport reads what the stand-in was started with to list its models, and false before
// it was asked.
func readModelsReport(t *testing.T, cfg pi.Config) (pifixture.Report, bool) {
	t.Helper()
	var report pifixture.Report
	data, err := os.ReadFile(pifixture.ModelsReportPath(agentDir(cfg, testPrincipal)))
	if errors.Is(err, os.ErrNotExist) {
		return report, false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	return report, true
}

func TestRefreshModelsSavesWhatPiOffersWithoutASession(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	r := newRuntime(t, cfg)
	saveOlderModels(t, cfg)
	if err := r.RefreshModels(context.Background(), testPrincipal); err != nil {
		t.Fatal(err)
	}
	wantSavedModels(t, cfg, "fixture-sol", "fixture-lite")
	report, asked := readModelsReport(t, cfg)
	if !asked || !slices.Equal(report.Commands, []string{"get_available_models"}) {
		t.Fatalf("commands = %v, want only get_available_models", report.Commands)
	}
	assertProcessStopped(t, report)
	if files, err := os.ReadDir(sessionDir(cfg, testPrincipal)); err != nil && !errors.Is(err, os.ErrNotExist) || len(files) != 0 {
		t.Errorf("session directory holds %v, %v; want nothing", files, err)
	}

	// A turn without tools is started the same way, except for its session and its prompt.
	if _, err := r.Run(context.Background(), request("turn", "hello"), &eventSink{}); err != nil {
		t.Fatal(err)
	}
	turn := readReport(t, cfg, testPrincipal, "turn")
	want := []string{"--no-session"}
	for i := 0; i < len(turn.Args); i++ {
		switch turn.Args[i] {
		case "--session-id", "--session-dir", "--system-prompt":
			i++
		default:
			want = append(want, turn.Args[i])
		}
	}
	got := slices.Clone(report.Args)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("flags = %v, want a turn's without its session: %v", got, want)
	}
	slices.Sort(report.Environment)
	slices.Sort(turn.Environment)
	if !slices.Equal(report.Environment, turn.Environment) {
		t.Errorf("environment = %v, want a turn's: %v", report.Environment, turn.Environment)
	}
}

func TestRefreshModelsFailureKeepsTheSavedList(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{pifixture.ModelsFail, pifixture.ModelsExit, pifixture.ModelsNone, pifixture.ModelsGarbage} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			cfg := config(t)
			r := newRuntime(t, cfg)
			saveOlderModels(t, cfg)
			if err := pifixture.SetModelsScenario(agentDir(cfg, testPrincipal), scenario); err != nil {
				t.Fatal(err)
			}
			err := r.RefreshModels(context.Background(), testPrincipal)
			if err == nil {
				t.Error("the failure was not reported")
			} else if strings.Contains(err.Error(), "synthetic-private-text") {
				t.Errorf("error carries Pi's output: %v", err)
			}
			wantSavedModels(t, cfg, "older-model")
			report, asked := readModelsReport(t, cfg)
			if !asked {
				t.Fatal("Pi was not asked for its models")
			}
			assertProcessStopped(t, report)
		})
	}
}

func TestRefreshModelsStopsASilentPiWhenCancelled(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	// Pi outlives its closed input here, so a stop that waited for it to end would take this long.
	cfg.StopGrace = time.Minute
	r := newRuntime(t, cfg)
	saveOlderModels(t, cfg)
	if err := pifixture.SetModelsScenario(agentDir(cfg, testPrincipal), pifixture.ModelsSilent); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refreshed := make(chan error, 1)
	go func() { refreshed <- r.RefreshModels(ctx, testPrincipal) }()
	report, asked := readModelsReport(t, cfg)
	for !asked {
		select {
		case err := <-refreshed:
			t.Fatalf("refresh ended before Pi was asked: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
		report, asked = readModelsReport(t, cfg)
	}
	cancel()
	select {
	case err := <-refreshed:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want the cancellation", err)
		}
	case <-time.After(cfg.StopGrace / 2):
		t.Fatal("the refresh waited for a Pi that does not answer")
	}
	assertProcessStopped(t, report)
	wantSavedModels(t, cfg, "older-model")
}
