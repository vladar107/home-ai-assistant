package pi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	"github.com/vladar107/home-ai-assistant/internal/testutil/pifixture"
)

const (
	cacheRetentionVariable = "HOME_AGENT_TOOL_BRIDGE_CACHE_RETENTION"
	cacheKeyVariable       = "HOME_AGENT_TOOL_BRIDGE_CACHE_KEY"
	// codexPayload is a request body as Pi builds it for the Codex backend, with the session ID as
	// prompt_cache_key.
	codexPayload = `{"model":"fixture-model","store":false,"stream":true,"instructions":"You are a private personal home assistant.",` +
		`"input":[{"role":"user","content":[{"type":"input_text","text":"hello"}]}],"text":{"verbosity":"low"},` +
		`"include":["reasoning.encrypted_content"],"prompt_cache_key":"cache-session","tool_choice":"auto","parallel_tool_calls":true,` +
		`"tools":[{"type":"function","name":"echo_tool","description":"Echo the text back.","parameters":{"type":"object"},"strict":null}],` +
		`"reasoning":{"effort":"low","summary":"auto"}}`
)

var (
	codexModel    = map[string]string{"provider": "openai-codex", "api": "openai-codex-responses", "id": "fixture-model"}
	stableKeyForm = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type cacheStep struct {
	Payload       json.RawMessage `json:"payload"`
	Model         any             `json:"model"`
	BrokenContext bool            `json:"brokenContext,omitempty"`
}

type cacheResult struct {
	Error   string `json:"error"`
	Handled bool   `json:"handled"`
	Payload string `json:"payload"`
}

func cacheRun(t *testing.T, cfg pi.Config, r *pi.Runtime, principal, session string, run agentruntime.RunRequest) pifixture.Report {
	t.Helper()
	run.PrincipalID, run.SessionID = principal, session
	if run.Message == "" {
		run.Message = "hello"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := r.Run(ctx, run, &eventSink{}); err != nil {
		t.Fatal(err)
	}
	return readReport(t, cfg, principal, session)
}

func cacheVariables(report pifixture.Report) map[string]string {
	found := map[string]string{}
	for _, entry := range report.Environment {
		name, value, _ := strings.Cut(entry, "=")
		if name == cacheRetentionVariable || name == cacheKeyVariable {
			found[name] = value
		}
	}
	return found
}

// runCacheDriver runs the real bridge.ts with the tools and cache settings a run's report shows,
// and sends it each provider request.
func runCacheDriver(t *testing.T, node string, report pifixture.Report, steps []cacheStep) []cacheResult {
	t.Helper()
	driver, err := filepath.Abs(filepath.Join("testdata", "bridge-driver.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	toolsPath := filepath.Join(directory, "tools.json")
	if err := os.WriteFile(toolsPath, report.Tools, 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("bridge.ts")
	if err != nil {
		t.Fatal(err)
	}
	extension := filepath.Join(directory, "bridge.ts")
	if err := os.WriteFile(extension, source, 0o600); err != nil {
		t.Fatal(err)
	}
	wrapped := make([]map[string]cacheStep, 0, len(steps))
	for _, step := range steps {
		wrapped = append(wrapped, map[string]cacheStep{"request": step})
	}
	input, err := json.Marshal(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(node, driver, extension)
	command.Env = append(os.Environ(),
		"HOME_AGENT_TOOL_BRIDGE_URL=http://127.0.0.1:9/call",
		"HOME_AGENT_TOOL_BRIDGE_TOKEN=unused",
		"HOME_AGENT_TOOL_BRIDGE_TOOLS="+toolsPath,
	)
	for name, value := range cacheVariables(report) {
		command.Env = append(command.Env, name+"="+value)
	}
	command.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, stderr.String())
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(output, &raw); err != nil || len(raw) != len(steps)+1 {
		t.Fatalf("driver output %s: %v", output, err)
	}
	results := make([]cacheResult, len(steps))
	for i, entry := range raw[1:] {
		if err := json.Unmarshal(entry, &results[i]); err != nil {
			t.Fatal(err)
		}
	}
	return results
}

func TestCacheSettingsReachTheCodexPayload(t *testing.T) {
	t.Parallel()
	node := nodeWithTypeStripping(t)
	withRetention := strings.TrimSuffix(codexPayload, "}") + `,"prompt_cache_retention":"24h"}`
	for _, tc := range []struct {
		name      string
		retention string
		stable    bool
		kind      agentruntime.RunKind
		stableKey bool
		want      string
	}{
		{name: "both off", kind: agentruntime.RunBackground, want: codexPayload},
		{name: "retention on a chat turn", retention: "24h", kind: agentruntime.RunChat, want: withRetention},
		{name: "stable key on a chat turn", stable: true, kind: agentruntime.RunChat, want: codexPayload},
		{name: "stable key on a task", stable: true, kind: agentruntime.RunTask, want: codexPayload},
		{name: "stable key on a background run", stable: true, kind: agentruntime.RunBackground, stableKey: true, want: codexPayload},
		{name: "both on a background run", retention: "24h", stable: true, kind: agentruntime.RunBackground, stableKey: true, want: withRetention},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config(t)
			cfg.CacheRetention, cfg.StableCacheKey = tc.retention, tc.stable
			r := newRuntime(t, cfg)
			set, _ := groupedSet(t)
			report := cacheRun(t, cfg, r, testPrincipal, "cache-session", agentruntime.RunRequest{Tools: set, Kind: tc.kind})
			variables := cacheVariables(report)
			key, keyed := variables[cacheKeyVariable]
			if keyed != tc.stableKey || (keyed && !stableKeyForm.MatchString(key)) {
				t.Fatalf("cache key = %q (set %v), want set %v and 32 hex characters", key, keyed, tc.stableKey)
			}
			want := tc.want
			if keyed {
				want = strings.Replace(want, `"prompt_cache_key":"cache-session"`, `"prompt_cache_key":"`+key+`"`, 1)
			}

			results := runCacheDriver(t, node, report, []cacheStep{{Payload: json.RawMessage(codexPayload), Model: codexModel}})
			if results[0].Error != "" || results[0].Payload != want {
				t.Errorf("payload = %s (error %q), want %s", results[0].Payload, results[0].Error, want)
			}
			if want := tc.retention != "" || keyed; results[0].Handled != want {
				t.Errorf("handler registered = %v with retention %q and key %v", results[0].Handled, tc.retention, keyed)
			}
		})
	}
}

func TestCacheHandlerLeavesOtherPayloadsAlone(t *testing.T) {
	t.Parallel()
	node := nodeWithTypeStripping(t)
	cfg := config(t)
	cfg.CacheRetention, cfg.StableCacheKey = "24h", true
	r := newRuntime(t, cfg)
	set, _ := groupedSet(t)
	report := cacheRun(t, cfg, r, testPrincipal, "cache-session", agentruntime.RunRequest{Tools: set})

	withoutKey := strings.Replace(codexPayload, `"prompt_cache_key":"cache-session",`, "", 1)
	numericKey := strings.Replace(codexPayload, `"prompt_cache_key":"cache-session"`, `"prompt_cache_key":7`, 1)
	steps := []cacheStep{
		{Payload: json.RawMessage(codexPayload), Model: map[string]string{"provider": "openai", "api": "openai-responses", "id": "fixture-model"}},
		{Payload: json.RawMessage(codexPayload), Model: map[string]string{"provider": "openai-codex", "api": "openai-completions", "id": "fixture-model"}},
		{Payload: json.RawMessage(codexPayload), Model: map[string]string{"provider": "custom-proxy", "api": "openai-codex-responses", "id": "fixture-model"}},
		{Payload: json.RawMessage(codexPayload), Model: nil},
		{Payload: json.RawMessage(codexPayload), BrokenContext: true},
		{Payload: json.RawMessage(withoutKey), Model: codexModel},
		{Payload: json.RawMessage(numericKey), Model: codexModel},
		{Payload: json.RawMessage(`[{"prompt_cache_key":"cache-session"}]`), Model: codexModel},
		{Payload: json.RawMessage(`"cache-session"`), Model: codexModel},
		{Payload: json.RawMessage(`null`), Model: codexModel},
	}
	for i, result := range runCacheDriver(t, node, report, steps) {
		if !result.Handled || result.Error != "" || result.Payload != string(steps[i].Payload) {
			t.Errorf("step %d: payload = %s (handled %v, error %q), want it unchanged: %s", i, result.Payload, result.Handled, result.Error, steps[i].Payload)
		}
	}
}

func TestStableCacheKeyFollowsThePrefixAlone(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	cfg.StableCacheKey = true
	r := newRuntime(t, cfg)
	const other = "other-principal"
	prepareProfile(t, cfg, other)
	set, _ := groupedSet(t)
	otherSet := toolSet(t, &groupedProvider{echoProvider{principal: other, guidance: echoGuidance}}, other)
	key := func(principal, session string, run agentruntime.RunRequest) string {
		t.Helper()
		value := cacheVariables(cacheRun(t, cfg, r, principal, session, run))[cacheKeyVariable]
		if !stableKeyForm.MatchString(value) {
			t.Fatalf("%s: cache key = %q, want 32 hex characters", session, value)
		}
		return value
	}
	jobs := "Scheduled jobs:\n- Morning summary at 07:00"
	first := key(testPrincipal, "run-one", agentruntime.RunRequest{Tools: set, Jobs: jobs})

	// Another session, another principal with the same prompt and tools, and another message share it.
	for name, got := range map[string]string{
		"session":   key(testPrincipal, "run-two", agentruntime.RunRequest{Tools: set, Jobs: jobs}),
		"principal": key(other, "run-three", agentruntime.RunRequest{Tools: otherSet, Jobs: jobs}),
		"message":   key(testPrincipal, "run-four", agentruntime.RunRequest{Tools: set, Jobs: jobs, Message: "another job's instructions"}),
	} {
		if got != first {
			t.Errorf("another %s changed the key: %s, want %s", name, got, first)
		}
	}
	echoOnly := toolSet(t, &echoProvider{principal: testPrincipal, guidance: echoGuidance}, testPrincipal)
	for name, got := range map[string]string{
		"jobs section": key(testPrincipal, "run-five", agentruntime.RunRequest{Tools: set, Jobs: jobs + "\n- Evening review at 21:00"}),
		"memory":       key(testPrincipal, "run-six", agentruntime.RunRequest{Tools: set, Jobs: jobs, Memory: "Prefers short answers."}),
		"tool set":     key(testPrincipal, "run-seven", agentruntime.RunRequest{Tools: echoOnly, Jobs: jobs}),
		"model":        key(testPrincipal, "run-eight", agentruntime.RunRequest{Tools: set, Jobs: jobs, Model: "other-model", Effort: "low"}),
	} {
		if got == first {
			t.Errorf("another %s kept the key %s", name, got)
		}
	}
}

func TestCacheSettingsSkipRunsWithoutTheBridge(t *testing.T) {
	t.Parallel()
	cfg := config(t)
	cfg.CacheRetention, cfg.StableCacheKey = "24h", true
	r := newRuntime(t, cfg)
	report := cacheRun(t, cfg, r, testPrincipal, "toolless", agentruntime.RunRequest{})
	if variables := cacheVariables(report); len(variables) != 0 {
		t.Errorf("a run without tools got cache settings: %v", variables)
	}
}
