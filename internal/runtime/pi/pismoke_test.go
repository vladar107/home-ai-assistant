//go:build pismoke

package pi_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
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
