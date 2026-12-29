package pi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/observability"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

const testStallTimeout = 1500 * time.Millisecond

func stallRuntime(t *testing.T) (*pi.Runtime, pi.Config, *metric.ManualReader, *bytes.Buffer) {
	t.Helper()
	reader := metric.NewManualReader()
	telemetry, err := observability.NewWithReader(reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := webSearchConfig(t)
	cfg.StallTimeout = testStallTimeout
	var logs bytes.Buffer
	cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	r := newRuntime(t, cfg)
	r.SetTelemetry(telemetry)
	return r, cfg, reader, &logs
}

func stallOutcomes(t *testing.T, reader *metric.ManualReader) map[string]int64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]int64{}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "home_agent.model.stalls" {
				continue
			}
			for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
				outcome, _ := point.Attributes.Value("home_agent.outcome")
				outcomes[outcome.AsString()] += point.Value
			}
		}
	}
	return outcomes
}

func assertStallLogged(t *testing.T, logs *bytes.Buffer, kind string, piStarted, retried bool) {
	t.Helper()
	var stalls []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "pi.turn.stalled" {
			stalls = append(stalls, entry)
		}
	}
	want := map[string]any{"level": "WARN", "msg": "pi.turn.stalled", "principal_id": testPrincipal, "kind": kind, "pi_started": piStarted, "retried": retried}
	if len(stalls) != 1 {
		t.Fatalf("stalls logged = %v, want one", stalls)
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if stalls[0][key] != want[key] {
			t.Errorf("logged %s = %v, want %v", key, stalls[0][key], want[key])
		}
	}
}

func userMessages(t *testing.T, cfg pi.Config, session, message string) int {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(sessionDir(cfg, testPrincipal), "*_"+session+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("session files = %v, %v", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.Contains(line, `"role":"user"`) && strings.Contains(line, `"content":"`+message+`"`) {
			count++
		}
	}
	return count
}

// Serial: a start-up slowed by parallel tests must not read as a 1.5 s stall.
func TestSilentTurnIsRetriedOnceWithoutRepeatingTheUserMessage(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		prior         bool
		kind          agentruntime.RunKind
		loggedKind    string
		piStarted     bool
	}{
		{"new session", "fixture:stall-once", false, agentruntime.RunChat, "chat", true},
		{"resumed session", "fixture:stall-once", true, agentruntime.RunTask, "task", true},
		{"Pi never started", "fixture:never-start-once", false, agentruntime.RunBackground, "background", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, cfg, reader, logs := stallRuntime(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if tc.prior {
				if _, err := r.Run(ctx, request("stalled", "remember amber"), &eventSink{}); err != nil {
					t.Fatal(err)
				}
			}
			run := request("stalled", tc.message)
			run.Kind = tc.kind
			result, err := r.Run(ctx, run, &eventSink{})
			if err != nil {
				t.Fatal(err)
			}
			if result.Response != "recovered" {
				t.Fatalf("response = %q", result.Response)
			}
			if count := userMessages(t, cfg, "stalled", tc.message); count != 1 {
				t.Errorf("session holds the user message %d times, want once", count)
			}
			if tc.prior && userMessages(t, cfg, "stalled", "remember amber") != 1 {
				t.Error("the earlier turn was lost from the session")
			}
			assertNewSession(t, cfg, sessionFile(t, cfg, "stalled"), "stalled")
			assertStallLogged(t, logs, tc.loggedKind, tc.piStarted, true)
			if got := stallOutcomes(t, reader); len(got) != 1 || got["retried_ok"] != 1 {
				t.Errorf("stall outcomes = %v, want one retried_ok", got)
			}
		})
	}
}

// Serial: a start-up slowed by parallel tests must not read as a 1.5 s stall.
func TestSilenceAfterOnlyAGroupLoadIsRetried(t *testing.T) {
	r, cfg, reader, logs := stallRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	set, _ := groupedSet(t)
	run := toolRequest("load-stall", "fixture:stall-after-load", set)
	run.Kind = agentruntime.RunChat
	result, err := r.Run(ctx, run, &eventSink{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Response != "recovered" {
		t.Fatalf("response = %q", result.Response)
	}
	starts, err := os.ReadFile(filepath.Join(sessionDir(cfg, testPrincipal), "load-stall.starts"))
	if err != nil || len(starts) != 2 {
		t.Errorf("Pi started %d times (%v), want twice", len(starts), err)
	}
	if got := stallOutcomes(t, reader); len(got) != 1 || got["retried_ok"] != 1 {
		t.Errorf("stall outcomes = %v, want one retried_ok", got)
	}
	assertStallLogged(t, logs, "chat", true, true)
}

// Serial: a start-up slowed by parallel tests must not read as a 1.5 s stall.
func TestSilenceAfterAToolCallWaitsForTheTurnDeadline(t *testing.T) {
	r, cfg, reader, logs := stallRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	run := request("tool-stall", "fixture:stall-after-tool")
	run.WebSearch = true
	run.Kind = agentruntime.RunTask
	_, err := r.Run(ctx, run, &eventSink{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the turn's own deadline", err)
	}
	starts, err := os.ReadFile(filepath.Join(sessionDir(cfg, testPrincipal), "tool-stall.starts"))
	if err != nil || len(starts) != 1 {
		t.Errorf("Pi started %d times (%v), want once", len(starts), err)
	}
	if got := stallOutcomes(t, reader); len(got) != 1 || got["not_retried"] != 1 {
		t.Errorf("stall outcomes = %v, want one not_retried", got)
	}
	assertStallLogged(t, logs, "task", true, false)
}
