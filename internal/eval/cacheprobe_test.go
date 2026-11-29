package eval_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/eval"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil/codexauth"
	"github.com/vladar107/home-ai-assistant/internal/testutil/pifixture"
)

type sleeps struct {
	mu   sync.Mutex
	seen []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, d)
	return nil
}

// newCacheProbe sets up a logged-in eval profile whose Pi fixture plays the script, keyed by the
// label each pair puts at the head of its system prompt, such as "retention off 1]".
func newCacheProbe(t *testing.T, script pifixture.CacheScript) (eval.CacheProbeOptions, *sleeps) {
	t.Helper()
	sim := codexauth.New(t)
	profiles, err := eval.PrepareProfiles(filepath.Join(t.TempDir(), "profiles"), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	login(t, profiles, sim)
	var seen []string
	stub := usageStub(t, 10, &seen)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	waits := &sleeps{}
	return eval.CacheProbeOptions{
		Profiles:  profiles,
		Endpoints: eval.Endpoints{AuthBaseURL: sim.URL(), ChatGPTBaseURL: stub.URL},
		Pi:        eval.PiOptions{Binary: binary, ExpectedVersion: pifixture.Version},
		Model:     agentruntime.ModelEffort{Model: "gpt-test", Effort: "low"},
		Repeats:   2, Sleep: waits.sleep, Commit: "v0-test",
		Question: "fixture:cache " + string(encoded),
	}, waits
}

func call(input, cacheRead int) []pifixture.CacheMessage {
	return []pifixture.CacheMessage{{Input: input, Output: 9, CacheRead: cacheRead}}
}

func pair(first, measured []pifixture.CacheMessage) [][]pifixture.CacheMessage {
	return [][]pifixture.CacheMessage{first, measured}
}

func tokens(run eval.CacheRun) [2]int64 { return [2]int64{run.Tokens.Input, run.Tokens.CacheRead} }

func fixtureReports(t *testing.T, opts eval.CacheProbeOptions) []pifixture.Report {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(opts.Profiles.Dir, "sessions", "*.fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reports []pifixture.Report
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var report pifixture.Report
		if err := json.Unmarshal(data, &report); err != nil {
			t.Fatal(err)
		}
		reports = append(reports, report)
	}
	return reports
}

func TestCacheProbeReportsTheCountsItWasFed(t *testing.T) {
	t.Parallel()
	opts, waits := newCacheProbe(t, pifixture.CacheScript{
		"retention off 1]": pair(call(3100, 0), call(3150, 10)),
		"retention off 2]": pair(call(3101, 0), call(3151, 11)),
		"retention on 1]":  pair(call(3102, 0), call(150, 3000)),
		"retention on 2]":  pair(call(3103, 0), call(151, 3001)),
		"key off 1]":       pair(call(3104, 0), call(3105, 12)),
		"key off 2]":       pair(call(3106, 0), call(3107, 13)),
		"key on 1]":        pair(call(3108, 0), call(152, 2960)),
		"key on 2]":        pair(call(3109, 0), call(153, 2961)),
		"key gap 1]":       pair(call(3110, 0), call(154, 2962)),
		"key gap 2]":       pair(call(3111, 0), call(3112, 14)),
	})
	opts.Gap, opts.Pause = 20*time.Minute, 7*time.Second

	result, err := eval.CacheProbe(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stopped != "" || result.PlannedCalls != 20 || result.ModelCalls != 20 {
		t.Fatalf("stopped %q, planned %d, spent %d", result.Stopped, result.PlannedCalls, result.ModelCalls)
	}
	want := [][][2][2]int64{
		{{{3100, 0}, {3150, 10}}, {{3101, 0}, {3151, 11}}},
		{{{3102, 0}, {150, 3000}}, {{3103, 0}, {151, 3001}}},
		{{{3104, 0}, {3105, 12}}, {{3106, 0}, {3107, 13}}},
		{{{3108, 0}, {152, 2960}}, {{3109, 0}, {153, 2961}}},
		{{{3110, 0}, {154, 2962}}, {{3111, 0}, {3112, 14}}},
	}
	sides := append(slices.Clone(result.Retention.Sides), result.StableKey.Sides...)
	for s, side := range sides {
		for i, pair := range side.Pairs {
			for j, run := range pair.Runs {
				if run.Status != eval.CacheRunOK || run.ModelCalls != 1 || tokens(run) != want[s][i][j] || run.Tokens.Output != 9 {
					t.Errorf("%s repeat %d run %d = %+v, want %v", side.Setting, i+1, j+1, run, want[s][i][j])
				}
			}
		}
	}
	if verdict := result.Retention.Verdict(); !strings.HasPrefix(verdict, "**Conclusive:** with retention 24h, the measured call's cached share averaged 95.2% (2 run(s)) against 0.3% with retention off (2 run(s))") {
		t.Errorf("retention verdict = %q", verdict)
	}
	verdict := result.StableKey.Verdict()
	for _, line := range []string{
		"**Conclusive:**",
		"- With the stable key off, 7s apart: 0 of 2 usable run(s) hit the cache, mean cached share 0.4%.",
		"- With the stable key on, 7s apart: 2 of 2 usable run(s) hit the cache, mean cached share 95.1%.",
		"- With the stable key and retention 24h on, 20m0s apart: 1 of 2 usable run(s) hit the cache, mean cached share 47.8%.",
	} {
		if !strings.Contains(verdict, line) {
			t.Errorf("stable key verdict lacks %q:\n%s", line, verdict)
		}
	}
	report := result.Markdown()
	for _, row := range []string{
		"| off | 1 | measured | ok | 1 | 3150 | 10 | 0 | 0.3% |  |",
		"| 24h | 2 | measured | ok | 1 | 151 | 3001 | 0 | 95.2% |  |",
		"| on, 7s | 1 | first | ok | 1 | 3108 | 0 | 0 | 0.0% |  |",
		"| on with 24h, 20m0s | 2 | measured | ok | 1 | 3112 | 14 | 0 | 0.4% |  |",
		"show only whether the body's cache key routes a fresh session",
		"is the one relevant to production",
		"Model calls: 20 spent, 20 planned",
	} {
		if !strings.Contains(report, row) {
			t.Errorf("report lacks %q:\n%s", row, report)
		}
	}
	slices.Sort(waits.seen)
	pauses, gaps := slices.Repeat([]time.Duration{7 * time.Second}, 4), slices.Repeat([]time.Duration{20 * time.Minute}, 6)
	if want := append(pauses, gaps...); !slices.Equal(waits.seen, want) {
		t.Errorf("waits = %v, want %v", waits.seen, want)
	}
	if result.PrefixWords < 2000 {
		t.Errorf("the synthetic prefix has %d words, want at least 2000 to stay well above the 1024-token minimum", result.PrefixWords)
	}

	// Each side reached Pi with its own settings, a chat pair's second turn resumed its first
	// turn's session while a background run never did, and no session file outlived the probe.
	for _, seen := range fixtureReports(t, opts) {
		label := strings.SplitN(seen.SystemPrompt, "\n", 2)[0]
		retention := slices.Contains(seen.Environment, "HOME_AGENT_TOOL_BRIDGE_CACHE_RETENTION=24h")
		keyed := slices.ContainsFunc(seen.Environment, func(v string) bool { return strings.HasPrefix(v, "HOME_AGENT_TOOL_BRIDGE_CACHE_KEY=") })
		wantRetention := strings.Contains(label, "retention on") || strings.Contains(label, "key gap")
		wantKey := strings.Contains(label, "key on") || strings.Contains(label, "key gap")
		if retention != wantRetention || keyed != wantKey {
			t.Errorf("a run of %q had retention %v and a stable key %v", label, retention, keyed)
		}
		if chat := strings.Contains(label, "retention"); seen.Resumed != chat {
			t.Errorf("a run of %q resumed %v, want %v", label, seen.Resumed, chat)
		}
	}
	if left, err := filepath.Glob(filepath.Join(opts.Profiles.Dir, "sessions", "*.jsonl")); err != nil || len(left) > 0 {
		t.Errorf("session files left after the probe: %v (%v)", left, err)
	}
}

func TestCacheProbeCallsAnOffRunThatHitInconclusive(t *testing.T) {
	t.Parallel()
	opts, _ := newCacheProbe(t, pifixture.CacheScript{
		"retention off 1]": pair(call(3100, 0), call(200, 2950)),
		"retention off 2]": pair(call(3100, 0), call(3150, 0)),
		"retention on 1]":  pair(call(3100, 0), call(150, 3000)),
		"retention on 2]":  pair(call(3100, 0), call(150, 3000)),
		"key off 1]":       pair(call(3100, 0), append(call(3100, 0), call(3300, 3100)...)),
		"key off 2]":       pair(call(3100, 0), call(3100, 0)),
		"key on 1]":        pair(call(3100, 0), call(150, 2950)),
		"key on 2]":        pair(call(3100, 0), call(150, 2950)),
		"key gap 1]":       pair(call(3100, 0), call(150, 2950)),
		"key gap 2]":       pair(call(3100, 0), call(150, 2950)),
	})

	result, err := eval.CacheProbe(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if verdict := result.Retention.Verdict(); !strings.HasPrefix(verdict, "**Inconclusive:** 1 of 2 run(s) with retention off hit the cache") || !strings.Contains(verdict, "gap was too short") {
		t.Errorf("retention verdict = %q", verdict)
	}
	// The off pair whose measured run made two calls is left out, which leaves that side one run short.
	if verdict := result.StableKey.Verdict(); !strings.HasPrefix(verdict, "**Inconclusive:** too few usable runs (1 with the stable key off, 10s apart; each side needs 2).") {
		t.Errorf("stable key verdict = %q", verdict)
	}
	if report := result.Markdown(); !strings.Contains(report, "| off, 10s | 1 | measured | ok | 2 | 6400 | 3100 | 0 | 32.6% | the measured run made 2 model calls, not one |") {
		t.Errorf("report lacks the two-call run:\n%s", report)
	}
	if result.ModelCalls != 21 {
		t.Errorf("spent %d model calls, want 21 with the extra call", result.ModelCalls)
	}
}

func TestCacheProbeReportsARejectedSettingAndCarriesOn(t *testing.T) {
	t.Parallel()
	refusal := "400 invalid_request_error: Unsupported parameter: prompt_cache_retention"
	rejected := [][]pifixture.CacheMessage{{{Error: refusal}}}
	opts, _ := newCacheProbe(t, pifixture.CacheScript{
		"retention off 1]": pair(call(3100, 0), call(3150, 0)),
		"retention off 2]": pair(call(3100, 0), call(3150, 0)),
		"retention on 1]":  rejected,
		"retention on 2]":  rejected,
		"key off 1]":       pair(call(3100, 0), call(3100, 0)),
		"key off 2]":       pair(call(3100, 0), call(3100, 0)),
		"key on 1]":        pair(call(3100, 0), call(150, 2950)),
		"key on 2]":        pair(call(3100, 0), call(150, 2950)),
		"key gap 1]":       rejected,
		"key gap 2]":       pair(call(3100, 0), call(150, 2950)),
	})

	result, err := eval.CacheProbe(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stopped != "" {
		t.Fatalf("stopped %q: %s", result.Stopped, result.StoppedDetail)
	}
	for _, pair := range result.Retention.Sides[1].Pairs {
		if pair.Runs[0].Status != eval.CacheRunRejected || pair.Runs[1].Status != eval.CacheRunNotRun {
			t.Errorf("retention on repeat %d = %+v", pair.Repeat, pair.Runs)
		}
	}
	if verdict := result.Retention.Verdict(); verdict != "**Rejected:** the provider refused every run with retention 24h (2 of 2): the provider refused the request: "+refusal+"." {
		t.Errorf("retention verdict = %q", verdict)
	}
	verdict := result.StableKey.Verdict()
	for _, line := range []string{
		"1 of 3 run(s) with the stable key and retention 24h on, 15m0s apart failed: the provider refused the request: " + refusal + ".",
		"**Inconclusive:** too few usable runs (1 with the stable key and retention 24h on, 15m0s apart; each side needs 2).",
		"- With the stable key on, 10s apart: 2 of 2 usable run(s) hit the cache",
	} {
		if !strings.Contains(verdict, line) {
			t.Errorf("stable key verdict lacks %q:\n%s", line, verdict)
		}
	}
	if strings.Contains(verdict, "**Rejected:**") {
		t.Errorf("a side with one refusal of three was called rejected:\n%s", verdict)
	}
	if report := result.Markdown(); !strings.Contains(report, "| 24h | 1 | first | rejected | 1 | 0 | 0 | 0 | - | the provider refused the request: "+refusal+" |") {
		t.Errorf("report lacks the rejection:\n%s", report)
	}
}

func TestCacheProbeRefusesBeforeAnyModelCall(t *testing.T) {
	t.Parallel()
	profiles, err := eval.PrepareProfiles(filepath.Join(t.TempDir(), "profiles"), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		opts eval.CacheProbeOptions
		want string
	}{
		"over budget":    {eval.CacheProbeOptions{Repeats: 3, Budget: 29}, "plans 30 model calls, above the budget of 29"},
		"other provider": {eval.CacheProbeOptions{Pi: eval.PiOptions{Provider: "fixture-provider"}}, "runs only on the openai-codex provider"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.opts.Profiles, tc.opts.Model = profiles, agentruntime.ModelEffort{Model: "gpt-test"}
			if _, err := eval.CacheProbe(t.Context(), tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
