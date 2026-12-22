package telegram

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
	"github.com/vladar107/home-ai-assistant/internal/testutil/pifixture"
)

func TestMain(m *testing.M) {
	pifixture.RunIfRequested()
	os.Exit(m.Run())
}

func newFixtureRuntime(t *testing.T, profilesDir string) *pi.Runtime {
	t.Helper()
	return newFixtureRuntimeOf(t, profilesDir, "fixture-provider")
}

func newFixtureRuntimeOf(t *testing.T, profilesDir, provider string) *pi.Runtime {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := pi.New(t.Context(), pi.Config{
		Binary: binary, Provider: provider, Model: agentruntime.ModelEffort{Model: "fixture-model", Effort: "low"},
		ExpectedVersion: pifixture.Version, ProfilesDir: profilesDir, StopGrace: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return runtime
}

func TestProviderFailuresProduceActionableReplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		scenario string
		reply    string
		category agentruntime.FailureCategory
	}{
		{"quota", localetest.English(conversation.QuotaReply), agentruntime.FailureQuota},
		{"auth", localetest.English(conversation.ReconnectReply), agentruntime.FailureAuth},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			profiles := filepath.Join(t.TempDir(), "profiles")
			h := newConversationHarnessWithOptions(t, newFixtureRuntime(t, profiles), harnessOptions{profilesDir: profiles})
			h.provision("alice", "acct-alice")
			h.start()
			receive(t, h.ctx, h.registrations)
			if err := h.client.SendTyping(h.ctx, 101); err != nil {
				t.Fatalf("typing indicator failed against a True result: %v", err)
			}
			h.push(textUpdate(1, 101, "fixture:"+tc.scenario))
			h.wantReply(101, 1, tc.reply)
			h.waitState(1, "delivered")
			turn := receive(t, h.ctx, h.turns)
			if turn.outcome != "error" || turn.errorKind != string(tc.category) {
				t.Fatalf("telemetry turn = %+v, want error with %s", turn, tc.category)
			}
			var stored string
			if err := h.db.QueryRowContext(h.ctx, `SELECT COALESCE(error_kind, '') FROM conversation_requests WHERE telegram_update_id = 1`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != "runtime" {
				t.Fatalf("stored error_kind = %q, want runtime", stored)
			}
			h.push(textUpdate(2, 101, "hello"))
			h.wantReply(101, 2, "reply: hello")
			h.waitState(2, "delivered")
			if logs := h.logs.String(); strings.Contains(logs, "synthetic-private-text") {
				t.Fatal("logs contain provider text")
			}
			// The real adapter must have run inside Alice's own Pi directory.
			reports, err := filepath.Glob(filepath.Join(profiles, "alice", "sessions", "*.fixture.json"))
			if err != nil || len(reports) == 0 {
				t.Fatalf("no fixture report under Alice's profile: %v", err)
			}
			data, err := os.ReadFile(reports[len(reports)-1])
			if err != nil {
				t.Fatal(err)
			}
			var report pifixture.Report
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(report.Environment, "PI_CODING_AGENT_DIR="+filepath.Join(profiles, "alice")) {
				t.Fatalf("turn ran outside the principal directory: %v", report.Environment)
			}
		})
	}
}
