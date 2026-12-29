//go:build pismoke

package pi_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/observability"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// HOME_AGENT_SMOKE_PI names the Pi binary, and HOME_AGENT_SMOKE_NODE the Node binary when Pi's
// shebang cannot find one.
func smokeConfig(t *testing.T) pi.Config {
	t.Helper()
	binary := os.Getenv("HOME_AGENT_SMOKE_PI")
	if binary == "" {
		t.Skip("HOME_AGENT_SMOKE_PI names the Pi binary to start")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	webSearch, err := filepath.Abs("../../../third_party/pi-web-search/src/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	cfg := pi.Config{
		Binary: binary, NodeBinary: os.Getenv("HOME_AGENT_SMOKE_NODE"), Provider: "openai-codex",
		Model:           agentruntime.ModelEffort{Model: "gpt-6-luna", Effort: "low"},
		ExpectedVersion: os.Getenv("HOME_AGENT_PI_VERSION"), ProfilesDir: filepath.Join(t.TempDir(), "profiles"),
		WebSearchExtension: webSearch,
	}
	if cfg.ExpectedVersion == "" {
		cfg.ExpectedVersion = "1.12.0"
	}
	return cfg
}

// The profile has no credentials, so Pi rejecting the prompt before any model call proves it
// accepted every flag and loaded both extensions; a bad one ends Pi at startup.
func TestRealPiAcceptsTheRuntimeArguments(t *testing.T) {
	cfg := smokeConfig(t)
	r := newRuntime(t, cfg)
	// A chat turn with a group makes Pi parse a deferred registration, load_tools, and the bridge's
	// session handlers too.
	set, _ := groupedSet(t)
	run := toolRequest("smoke", "hello", set)
	run.Kind = agentruntime.RunChat
	run.WebSearch = true

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err := r.Run(ctx, run, &eventSink{})
	if err == nil || !strings.Contains(err.Error(), "rejected the prompt") {
		t.Fatalf("error = %v, want Pi to start and reject the prompt for its missing credentials", err)
	}
	path := sessionFile(t, cfg, "smoke")
	assertNewSession(t, cfg, path, "smoke")
	if contents := readFile(t, path); !strings.Contains(contents, `"modelId":"gpt-6-luna"`) {
		t.Errorf("Pi did not go on in the session file it was given: %s", contents)
	}
}

// Pi opens files synchronously, so one it cannot read stands in for a directory too slow to scan.
func TestRealPiStartsWithoutReadingOtherSessions(t *testing.T) {
	cfg := smokeConfig(t)
	cfg.StallTimeout = 10 * time.Second
	r := newRuntime(t, cfg)
	if err := os.Mkdir(sessionDir(cfg, testPrincipal), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(sessionDir(cfg, testPrincipal), "2026-01-01T00-00-00-000Z_blocked.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.StallTimeout)
	defer cancel()
	// The second turn resumes the session the first one created.
	for _, message := range []string{"hello", "hello again"} {
		_, err := r.Run(ctx, request("smoke", message), &eventSink{})
		if err == nil || !strings.Contains(err.Error(), "rejected the prompt") {
			t.Fatalf("error = %v, want Pi to start and reject the prompt for its missing credentials", err)
		}
	}
	assertNewSession(t, cfg, sessionFile(t, cfg, "smoke"), "smoke")
}

// The provider is a local server that answers both the conversation and the search, so Pi's own
// loader, level clamping and tool events take part.
func TestRealPiCountsAWebSearch(t *testing.T) {
	var mu sync.Mutex
	var searches []map[string]any
	turns := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("provider request: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		text := `{"type":"response.output_text.delta","output_index":0,"content_index":0,"item_id":"msg-1","delta":"synthetic answer"}`
		item, usage := `{"type":"message","id":"msg-1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"synthetic answer","annotations":[]}]}`,
			`{"input_tokens":30,"output_tokens":0,"total_tokens":30}`
		if body["model"] == "search-model" {
			searches = append(searches, body)
			usage = `{"input_tokens":1000,"input_tokens_details":{"cached_tokens":300,"cache_write_tokens":200},"output_tokens":50,"total_tokens":1050}`
		} else if turns++; turns == 1 {
			item = `{"type":"function_call","id":"fc-1","call_id":"call-1","name":"web_search","arguments":"{\"query\":\"synthetic query\"}","status":"completed"}`
			text = `{"type":"response.function_call_arguments.done","output_index":0,"item_id":"fc-1","arguments":"{\"query\":\"synthetic query\"}"}`
			usage = `{"input_tokens":100,"output_tokens":0,"total_tokens":100}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"response-1","status":"in_progress"}}`,
			`{"type":"response.output_item.added","output_index":0,"item":` + item + `}`,
			text,
			`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
			`{"type":"response.completed","response":{"id":"response-1","status":"completed","output":[` + item + `],"usage":` + usage + `}}`,
		} {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
		}
	}))
	defer server.Close()

	cfg := smokeConfig(t)
	cfg.Provider, cfg.Model = "smoke-provider", agentruntime.ModelEffort{Model: "chat-model", Effort: "high"}
	r := newRuntime(t, cfg)
	reader := sdkmetric.NewManualReader()
	telemetry, err := observability.NewWithReader(reader)
	if err != nil {
		t.Fatal(err)
	}
	r.SetTelemetry(telemetry)
	for name, contents := range map[string]string{
		"models.json": `{"providers":{"smoke-provider":{"baseUrl":"` + server.URL + `","api":"openai-responses","apiKey":"synthetic","models":[
			{"id":"chat-model","reasoning":true},
			{"id":"search-model","reasoning":true,"thinkingLevelMap":{"low":null,"medium":"middling"}}]}}}`,
		"web-search.json": `{"provider":"smoke-provider","model":"search-model"}`,
	} {
		if err := os.WriteFile(filepath.Join(agentDir(cfg, testPrincipal), name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := request("smoke-search", "search for something")
	run.Kind = agentruntime.RunChat
	run.WebSearch = true
	run.SearchCheck = func(context.Context, string) agentruntime.SearchDecision {
		return agentruntime.SearchDecision{Verdict: agentruntime.SearchAllow}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	result, err := r.Run(ctx, run, &eventSink{})
	if err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(searches) != 1 {
		t.Fatalf("search requests = %v, want one", searches)
	}
	if want := map[string]any{"effort": "middling"}; !reflect.DeepEqual(searches[0]["reasoning"], want) {
		t.Errorf("search reasoning = %v, want %v", searches[0]["reasoning"], want)
	}
	if want := (agentruntime.Usage{ModelCalls: 2, PromptTokens: 130}); result.Usage != want {
		t.Errorf("usage = %+v, want %+v", result.Usage, want)
	}
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &collected); err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{
		"test-principal/smoke-provider/search-model/middling/chat/no/input":       500,
		"test-principal/smoke-provider/search-model/middling/chat/no/output":      50,
		"test-principal/smoke-provider/search-model/middling/chat/no/cache_read":  300,
		"test-principal/smoke-provider/search-model/middling/chat/no/cache_write": 200,
	}
	if got := searchTokenPoints(collected); !maps.Equal(got, want) {
		t.Errorf("search tokens = %v, want %v", got, want)
	}
}
