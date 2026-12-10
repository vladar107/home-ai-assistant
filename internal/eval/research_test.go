package eval

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/research"
)

func TestResearchWorldValidation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, section, raw, want string
	}{
		{"job with a brief", SectionJobs, `[{"id":"research","research":true,"prompt":"Bikes."}]`, ""},
		{"job without a brief", SectionJobs, `[{"id":"research","research":true,"cron":"0 10 * * *"}]`, ""},
		{"job with a reminder too", SectionJobs, `[{"id":"research","research":true,"reminder":"x","at":"2026-03-11 10:00"}]`, "exactly one"},
		{"job with both cron and at", SectionJobs, `[{"id":"research","research":true,"cron":"0 10 * * *","at":"2026-03-11 10:00"}]`, "exclude each other"},
		{"job beside heads-up", SectionJobs, `[{"id":"research","research":true,"heads_up":true}]`, "exactly one"},
		{"empty section", SectionResearch, `{}`, ""},
		{"notes and finds", SectionResearch, `{"notes":"Seen: a rail refund.","notes_outside":true,"finds":[{"text":"A refund.","sent":"2026-03-04T10:00","reaction":"👎"}]}`, ""},
		{"outside without notes", SectionResearch, `{"notes_outside":true}`, "needs notes"},
		{"find without text", SectionResearch, `{"finds":[{"sent":"2026-03-04T10:00"}]}`, "text is required"},
		{"find with a bad time", SectionResearch, `{"finds":[{"text":"A refund.","sent":"yesterday"}]}`, "finds[0].sent"},
		{"find with a bad reaction", SectionResearch, `{"finds":[{"text":"A refund.","sent":"2026-03-04T10:00","reaction":"x"}]}`, "reaction"},
		{"report", SectionResearch, `{"reports":[{"job":"Heads-up","text":"A refund.","sent":"2026-03-04T07:30"}]}`, ""},
		{"report without a job", SectionResearch, `{"reports":[{"text":"A refund.","sent":"2026-03-04T07:30"}]}`, "job and text are required"},
		{"report with a bad time", SectionResearch, `{"reports":[{"job":"Heads-up","text":"A refund.","sent":"today"}]}`, "reports[0].sent"},
		{"unknown field", SectionResearch, `{"brief":"x"}`, "unknown field"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := DefaultRegistry.worlds[test.section](json.RawMessage(test.raw))
			switch {
			case test.want == "" && err != nil:
				t.Fatalf("rejected: %v", err)
			case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
				t.Fatalf("error = %v, want one containing %q", err, test.want)
			}
		})
	}
}

func TestResearchStoreCheckValidation(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		`{"check":"research","notes_not_contains":["suspended"]}`: "",
		`{"check":"research","finds":0}`:                          "",
		`{"check":"research","notes_written":true}`:               "",
		`{"check":"research"}`:                                    "want notes_written, notes_not_contains, or finds",
		`{"check":"research","notes_written":false}`:              "want notes_written, notes_not_contains, or finds",
		`{"check":"research","notes_not_contains":[" "]}`:         "must not be empty",
		`{"check":"research","finds":-1}`:                         "must not be negative",
	} {
		err := DefaultRegistry.checks["research"](json.RawMessage(raw))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s rejected: %v", raw, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: error = %v, want one containing %q", raw, err, want)
		}
	}
}

// The Research job runs on the case's clock with the seeded brief, notes, and finds in its message;
// the scripted runtime's reply is no JSON, so the run is quiet and keeps the notes, and the research
// store check reads what is kept.
func TestRunJobReadsTheSeededResearch(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t, worldConfig{sections: map[string]any{
		SectionJobs: []jobSeed{{ID: "research", Research: true, Prompt: "Tell me about secondhand bikes."}},
		SectionResearch: researchSection{Notes: "Looked at rail mail on 3 March.", Finds: []researchFindSeed{
			{Text: "A train compensation claim.", Sent: "2026-03-04T10:00", Reaction: reactionDown},
		}, Reports: []researchReportSeed{{Job: "Heads-up", Text: "A rail refund you can claim.", Sent: "2026-03-04T07:30"}}},
	}})

	record := w.play(Step{RunJob: "research"})
	if !record.Quiet {
		t.Fatalf("run = %+v, want quiet", record)
	}
	for _, want := range []string{"Tell me about secondhand bikes.", "Looked at rail mail on 3 March.", "A train compensation claim.", "Heads-up", "A rail refund you can claim."} {
		if !strings.Contains(record.Message, want) {
			t.Errorf("the run's message lacks %q:\n%s", want, record.Message)
		}
	}
	finds, err := w.Assembly.Research.Finds(t.Context(), PrincipalID, w.start().AddDate(0, 0, -30))
	if err != nil || len(finds) != 1 || finds[0].Reaction != research.ReactionNegative || finds[0].Emoji != reactionDown {
		t.Fatalf("finds = %+v %v, want the seeded find with its reaction", finds, err)
	}
	expect := &Expect{Store: []json.RawMessage{
		json.RawMessage(`{"check":"research","notes_written":true,"notes_not_contains":["suspended"],"finds":1}`),
	}}
	if failures := CheckStep(t.Context(), expect, record, CheckEnv{Store: w.Store, Location: w.Location}); len(failures) != 0 {
		t.Fatalf("store checks failed: %+v", failures)
	}
	wrong := &Expect{Store: []json.RawMessage{
		json.RawMessage(`{"check":"research","notes_not_contains":["rail mail"]}`),
		json.RawMessage(`{"check":"research","finds":2}`),
	}}
	if failures := CheckStep(t.Context(), wrong, record, CheckEnv{Store: w.Store, Location: w.Location}); len(failures) != 2 {
		t.Fatalf("checks that should fail: %+v", failures)
	}
}

// A run whose reply is not the JSON asked for keeps no notes, so notes_written fails it even when
// the run was quiet as a silent case wants.
func TestNotesWrittenFailsARunThatWroteNoNotes(t *testing.T) {
	t.Parallel()
	w := newTestWorld(t, worldConfig{sections: map[string]any{
		SectionJobs: []jobSeed{{ID: "research", Research: true}},
	}})
	record := w.play(Step{RunJob: "research"})
	if !record.Quiet {
		t.Fatalf("run = %+v, want quiet", record)
	}
	expect := &Expect{Store: []json.RawMessage{json.RawMessage(`{"check":"research","notes_written":true,"finds":0}`)}}
	failures := CheckStep(t.Context(), expect, record, CheckEnv{Store: w.Store, Location: w.Location})
	if len(failures) != 1 || !strings.Contains(fmt.Sprint(failures), "notes are empty") {
		t.Fatalf("failures = %+v, want the empty notes", failures)
	}
}
