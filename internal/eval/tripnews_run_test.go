package eval_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/eval"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/runtime/pi"
)

// tripAnswers ends every turn with the answer of the trip its message names.
type tripAnswers map[string]string

func (a tripAnswers) Run(_ context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	for title, answer := range a {
		if strings.Contains(request.Message, "Title: "+title+"\n") {
			return agentruntime.RunResult{Response: "Let me look.\n" + answer, Final: answer, Usage: agentruntime.Usage{ModelCalls: 1}}, nil
		}
	}
	return agentruntime.RunResult{Response: "no trip", Final: "no trip", Usage: agentruntime.Usage{ModelCalls: 1}}, nil
}

func (f *runFixture) addTripCase(id, title string, expect map[string]any) {
	f.t.Helper()
	step := map[string]any{"check_trips": true}
	if expect != nil {
		step["expect"] = expect
	}
	writeJSON(f.t, filepath.Join(f.cases, id+".json"), map[string]any{
		"id": id, "title": "Case " + id, "kind": "false-positive", "trials": 1,
		"clock": map[string]string{"local": "2026-03-10T10:00", "zone": "Europe/Berlin"},
		"world": map[string]any{
			"trips": []map[string]any{{"title": title, "destination": "Westhaven", "start": "2026-03-12T09:40", "end": "2026-03-15T19:00"}},
			"gmail": map[string]any{"messages": []any{}},
		},
		"steps": []any{step},
	})
}

func TestTripNewsLabelsAreKeptAndScoredAgainByReplay(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t, 10)
	f.options.Wrap = func(*pi.Runtime) agentruntime.AgentRuntime {
		return tripAnswers{
			"Harbour": `{"updates":[{"source":"mail","origin":"Example Air","reference":"msg-1","account":"","booking":0,"kind":"changed","text":"A new fee."}]}`,
			"Prose":   "There is no news.",
		}
	}
	quiet := map[string]any{"quiet": true}
	f.addTripCase("labelled", "Harbour", map[string]any{"reply": quiet, "trip_news": []map[string]any{{"kind": "changed", "booking": 0, "reference": "msg-1"}}})
	f.addTripCase("prose", "Prose", nil)
	f.addTripCase("prose-quiet", "Prose", map[string]any{"reply": quiet})

	requireStatuses := func(result *eval.Result, want map[string]string) {
		t.Helper()
		for _, c := range result.Cases {
			trial := c.Trials[0]
			if trial.Status != want[c.ID] {
				t.Errorf("%s: %s %+v %s, want %s", c.ID, trial.Status, trial.Failures, trial.Error, want[c.ID])
			}
			if trial.Status == eval.TrialFailed && (len(trial.Failures) != 1 || trial.Failures[0].Check != "trip_news") {
				t.Errorf("%s: failures = %+v, want trip_news alone", c.ID, trial.Failures)
			}
		}
	}
	source, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(source.Cases) != 3 {
		t.Fatalf("%d cases ran, want 3", len(source.Cases))
	}
	want := map[string]string{"labelled": eval.TrialPassed, "prose": eval.TrialFailed, "prose-quiet": eval.TrialFailed}
	requireStatuses(source, want)
	encoded, err := os.ReadFile(filepath.Join(source.Dir, source.Cases[0].Trials[0].Cassette))
	if err != nil {
		t.Fatal(err)
	}
	var cassette eval.Cassette
	if err := json.Unmarshal(encoded, &cassette); err != nil {
		t.Fatal(err)
	}
	if news := cassette.Steps[0].TripNews; source.Cases[0].ID != "labelled" || news == nil || len(news.Items) != 1 || news.Items[0].Kind != "changed" || news.Items[0].Reference != "msg-1" {
		t.Fatalf("labels in the cassette of %s = %+v", source.Cases[0].ID, news)
	}

	requireStatuses(replayOf(t, f, source), want)
	f.addTripCase("labelled", "Harbour", map[string]any{"reply": quiet, "trip_news": []map[string]any{{"kind": "changed", "max": 0}}})
	want["labelled"] = eval.TrialFailed
	requireStatuses(replayOf(t, f, source), want)
}

func TestJudgeMaterialShowsTheTripOfACheckTripsStep(t *testing.T) {
	t.Parallel()
	const question = "Does the message say which booking changed?"
	f := newJudgeFixture(t, 10)
	f.addWorldCase("trip", map[string]any{"trips": []map[string]any{{
		"title": "Spring break", "destination": "Westhaven", "start": "2026-03-12T09:40", "end": "2026-03-15T19:00",
		"bookings": []map[string]any{{"kind": "hotel", "title": "Harbour Hotel", "reference": "HH-20418", "start": "2026-03-12T15:00"}},
	}}}, 1, question)
	run := f.writeRun("20260310-090000", "trip", passed(
		eval.CassetteStep{Step: eval.Step{CheckTrips: true}, Kind: "check_trips", Reply: "The hotel cancelled.", Model: "chat-model"},
	))
	f.judge.answer = func(string) string { return "Verdict: yes" }

	f.judgeRun(f.judgeOptions(run.RunID))
	message := messageFor(t, f.judge.requests, question)
	for _, want := range []string{"Spring break", "Westhaven", "2026-03-12T09:40", "hotel", "Harbour Hotel", "HH-20418", fenced(t, message, "The hotel cancelled.")} {
		if !strings.Contains(message, want) {
			t.Errorf("the judge's material lacks %q:\n%s", want, message)
		}
	}
}
