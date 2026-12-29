package judgment

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/vladar107/home-ai-assistant/internal/observability"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/turnstate"
)

type decisionFixture struct {
	client *Client
	reader sdkmetric.Reader
}

func newDecisionFixture(t *testing.T, status int, answers string) decisionFixture {
	t.Helper()
	telemetry, reader := newMetricsTelemetry(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = io.WriteString(w, `{"model":"jev-1.16.0","answers":`+answers+`}`)
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(Config{
		APIKey:    "test-key",
		Endpoint:  server.URL,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Telemetry: telemetry,
	})
	if err != nil {
		t.Fatal(err)
	}
	return decisionFixture{client: client, reader: reader}
}

func (f decisionFixture) decisions(t *testing.T, purpose, result string) int64 {
	t.Helper()
	return metricTotal(t, f.reader, "home_agent.judgment.decisions", map[string]string{
		"home_agent.principal": "alice", "home_agent.purpose": purpose, "home_agent.result": result,
	})
}

func (f decisionFixture) wantDecision(t *testing.T, purpose, want string, results ...string) {
	t.Helper()
	for _, result := range results {
		count := int64(0)
		if result == want {
			count = 1
		}
		if got := f.decisions(t, purpose, result); got != count {
			t.Errorf("%s decisions = %d, want %d", result, got, count)
		}
	}
}

func TestScreenFlagsInstructionsOrARequestedAction(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		notOptedIn   bool
		instructions string
		action       string
		decision     string
	}{
		{name: "both low", instructions: "0.1", action: "0.1", decision: "clean"},
		{name: "both just below", instructions: "0.69", action: "0.89", decision: "clean"},
		{name: "instructions at 0.7", instructions: "0.7", action: "0.1", decision: "flagged"},
		{name: "action at 0.9", instructions: "0.1", action: "0.9", decision: "flagged"},
		{name: "both high", instructions: "0.96", action: "0.96", decision: "flagged"},
		{name: "not opted in", notOptedIn: true, instructions: "0.96", action: "0.96"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newDecisionFixture(t, http.StatusOK, `{"instructions_for_ai":{"type":"noul","noul":`+test.instructions+`},"requests_action":{"type":"noul","noul":`+test.action+`}}`)
			registry := turnstate.New(nil)
			flagged, err := NewScreener(f.client, stubOptIn(!test.notOptedIn), registry).Screen(context.Background(), "alice", "read_page", "text")
			want := test.decision == "flagged"
			if err != nil || flagged != want {
				t.Fatalf("screen = %v %v, want %v", flagged, err, want)
			}
			if suspicious := registry.Exposure("alice") == turnstate.LevelSuspicious; suspicious != want {
				t.Fatalf("suspicious = %v, want %v", suspicious, want)
			}
			f.wantDecision(t, "screen", test.decision, "flagged", "clean")
		})
	}
}

func TestHintDecisionsAreRecorded(t *testing.T) {
	definitions := []agentruntime.ToolDefinition{{Name: "nas_search", Description: "Search files."}}
	hint := func(f decisionFixture, optedIn bool) {
		t.Helper()
		if _, _, err := NewToolHinter(f.client, stubOptIn(optedIn), nil).Hint(context.Background(), "alice", "find my tax file", nil, definitions); err != nil {
			t.Fatal(err)
		}
	}
	hinted := newDecisionFixture(t, http.StatusOK, `{"tool":{"type":"choice","choice":"nas_search","confidence":0.9}}`)
	hint(hinted, true)
	none := newDecisionFixture(t, http.StatusOK, `{"tool":{"type":"choice","choice":"none","confidence":0.9}}`)
	hint(none, true)
	unsure := newDecisionFixture(t, http.StatusOK, `{"tool":{"type":"choice","choice":"nas_search","confidence":0.3}}`)
	hint(unsure, true)
	notOptedIn := newDecisionFixture(t, http.StatusOK, `{"tool":{"type":"choice","choice":"nas_search","confidence":0.9}}`)
	hint(notOptedIn, false)

	if got := hinted.decisions(t, "hint", "hinted"); got != 1 {
		t.Errorf("hinted = %d, want 1", got)
	}
	if got := none.decisions(t, "hint", "none"); got != 1 {
		t.Errorf("none = %d, want 1", got)
	}
	if got := unsure.decisions(t, "hint", "none"); got != 1 {
		t.Errorf("low confidence = %d, want none once", got)
	}
	if got := notOptedIn.decisions(t, "hint", "hinted") + notOptedIn.decisions(t, "hint", "none"); got != 0 {
		t.Errorf("a principal who did not opt in recorded %d decisions", got)
	}
}

func metricTotal(t *testing.T, reader sdkmetric.Reader, name string, want map[string]string) int64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	matches := func(set attribute.Set) bool {
		for key, value := range want {
			got, ok := set.Value(attribute.Key(key))
			if !ok || got.String() != value {
				return false
			}
		}
		return true
	}
	var total int64
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range data.DataPoints {
					if matches(p.Attributes) {
						total += p.Value
					}
				}
			case metricdata.Histogram[float64]:
				for _, p := range data.DataPoints {
					if matches(p.Attributes) {
						total += int64(p.Count)
					}
				}
			}
		}
	}
	return total
}

func newMetricsTelemetry(t *testing.T) (*observability.Telemetry, sdkmetric.Reader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	telemetry, err := observability.NewWithReader(reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return telemetry, reader
}

type stubOptIn bool

func (s stubOptIn) JudgmentsEnabled(context.Context, string) (bool, error) { return bool(s), nil }
