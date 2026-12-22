//go:build pismoke

package pi_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
)

// The profile has no credentials, so Pi rejecting the prompt before any model call proves it
// accepted every flag and loaded both extensions; a bad one ends Pi at startup. HOME_AGENT_SMOKE_PI
// names the Pi binary, and HOME_AGENT_SMOKE_NODE the Node binary when Pi's shebang cannot find one.
func TestRealPiAcceptsTheRuntimeArguments(t *testing.T) {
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
		cfg.ExpectedVersion = "1.10.0"
	}
	r := newRuntime(t, cfg)
	// A chat turn with a group makes Pi parse a deferred registration, load_tools, and the bridge's
	// session handlers too.
	set, _ := groupedSet(t)
	run := toolRequest("smoke", "hello", set)
	run.Kind = agentruntime.RunChat
	run.WebSearch = true

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err = r.Run(ctx, run, &eventSink{})
	if err == nil || !strings.Contains(err.Error(), "rejected the prompt") {
		t.Fatalf("error = %v, want Pi to start and reject the prompt for its missing credentials", err)
	}
}
