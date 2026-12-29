package prompt

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// The golden files pin the exact bytes the model reads, so any change to the wording is a visible
// diff. Run go test ./internal/prompt -update after an intended change.
func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".txt")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v; run with -update to create it", path, err)
	}
	if got != string(want) {
		t.Errorf("%s changed; run with -update if the change is intended\ngot:\n%s\nwant:\n%s", name, got, want)
	}
}

const (
	guidance = "  Weather: weather_get answers forecasts.\nCalendar: calendar_list shows events.  "
	memory   = "Memory:\n- Prefers short answers."
	jobs     = "Scheduled jobs:\n- Morning summary, every day at 07:00."
)

func TestSystemPrompt(t *testing.T) {
	cases := map[string]string{
		"system-no-tools":          System(false, "", false),
		"system-web-search":        System(false, "", true),
		"system-tools":             System(true, guidance, false),
		"system-tools-web-search":  System(true, guidance, true),
		"system-tools-no-guidance": System(true, "", false),
		"system-tools-sections":    WithSections(System(true, guidance, true), memory, " ", jobs),
		"system-no-tools-sections": WithSections(System(false, "", false), memory),
		"system-tools-groups": System(true, guidance, false,
			ToolGroup{Name: "archive", Summary: "Restore or delete archived items."},
			ToolGroup{Name: "charts", Summary: "Draw a chart of numbers."}),
	}
	for name, got := range cases {
		checkGolden(t, name, got)
		// Per-turn lines belong in the message; one in the system prompt would break its cache.
		if strings.Contains(got, Marker) {
			t.Errorf("%s carries a %s line", name, Marker)
		}
	}
	if System(false, guidance, false) != System(false, "", false) {
		t.Error("a turn without tools took the guidance of tools it does not have")
	}
}

func TestTurnLines(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 3, 8, 0, 0, 0, time.UTC)
	message := Prepend(Forwarded, "Can you look at this?")
	for _, line := range []string{
		ToolHint("weather_get", ""),
		Notice("The user confirmed your schedule_create proposal and it was executed."),
		Place("User's location: near the station."),
		User("Alex"),
		AboutJob(`Morning "summary"`, "j1"),
		ConversationLanguage("en"),
		Time(now, zone),
	} {
		message = Prepend(line, message)
	}
	checkGolden(t, "turn-lines", message)
	checkGolden(t, "turn-about-watch", AboutWatch("", "w1"))
	checkGolden(t, "turn-about-trip", AboutTrip("Conference", "t1"))
	checkGolden(t, "turn-about-project", AboutProject("Find a dentist", "p1", `status active; open items (1 of 2): [a1] "Call the clinic" due 2026-11-03; next due 2026-11-03.`))
	checkGolden(t, "turn-forwarded-along", ForwardedAlong)
	checkGolden(t, "turn-hint-group", ToolHint("archive_restore", "archive"))
	checkGolden(t, "turn-language-held", ConversationLanguageHeld("ru"))
	checkGolden(t, "turn-continue", Continue)
	checkGolden(t, "turn-reconsider", ReconsiderAt(now.In(zone), false))
	checkGolden(t, "turn-reconsider-learn", ReconsiderAt(now.In(zone), true))

	if got := Notice("Reports:\n- job one\n\nThe user is replying to this report:\nfirst\n \n\nsecond"); got != Marker+" Reports:\n- job one\nThe user is replying to this report:\nfirst\nsecond" {
		t.Errorf("a notice of several paragraphs = %q, want one paragraph", got)
	}
	for _, empty := range []string{ToolHint("", "archive"), Notice(""), Place(""), User("")} {
		if empty != "" {
			t.Errorf("an empty value gave the line %q", empty)
		}
	}
	if got := Prepend("", "hi"); got != "hi" {
		t.Errorf("an empty line changed the message to %q", got)
	}
}

func TestUnattendedTurns(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	slot := time.Date(2026, 10, 3, 5, 0, 0, 0, time.UTC)
	checkGolden(t, "scheduled-job", ScheduledJob(`Morning "summary"`, slot, zone, "Summarise today's calendar."))
	checkGolden(t, "scheduled-scan", ScheduledScan("Trip scan", slot, zone, "Search the mail for bookings."))
	checkGolden(t, "trip-updates", TripUpdates("Conference trip", slot, zone, "Look for news about the trip."))
	checkGolden(t, "watch-check", WatchCheck("Price", slot, time.UTC, "Check: the page.\nTell the user when: below 10."))
	checkGolden(t, "weekly-review", WeeklyReview(slot, zone, "Replies the user marked 👎: none."))
	checkGolden(t, "dutch-phrase", DutchPhrase(slot, zone, locale.Russian, []string{"Mag ik de bon?", "Het regent pijpenstelen."}, "Prefer phrases for work.\nSummarise the calendar first."))
	checkGolden(t, "dutch-phrase-first", DutchPhrase(slot, zone, locale.English, nil, ""))
	checkGolden(t, "inbound-event", InboundEvent("Backups", slot, zone, "warning", "Nightly backup slow", "Took 3h instead of 1h."))
	checkGolden(t, "explain-message", ExplainMessage("Tools, in order:\n1. web_search \"train strike\": success", "The trains run normally today.", "Do the trains run today?"))
	checkGolden(t, "background-task", BackgroundTask(`Read "mail"`, 100, "1h", "Go through last week's mail."))
	checkGolden(t, "background-task-limit", BackgroundTaskLimit("time limit"))
	checkGolden(t, "background-task-resume", BackgroundTaskResume)
}

func TestToolResults(t *testing.T) {
	checkGolden(t, "tool-results", strings.Join([]string{
		ToolResultUntrusted + ToolResultScreened + "result text",
		ToolResultConfirmed + "result text",
		ToolUnavailable,
		ToolUnavailableNow,
		ToolTimedOut,
		ToolFailed,
		ToolOversized,
		ToolPersonalDetailsRefused,
		ToolPersonalDetailsUnchecked,
		ToolBudgetExhausted(""),
		ToolBudgetExhausted("task_start"),
	}, "\n---\n"))
	checkGolden(t, "act-results", strings.Join([]string{
		Proposed,
		ActDone,
		ActUndoable,
		ActNotUndoable,
		ActUndone,
		ActRepeated,
		ActRetried,
		ActExecuting,
	}, "\n---\n"))
	checkGolden(t, "group-loads", strings.Join([]string{
		LoadToolsDescription,
		LoadToolsGroupDescription,
		ToolGroupLoaded("archive"),
		ToolGroupAlreadyLoaded("archive", "Restore guidance."),
		ToolGroupAlreadyLoaded("archive", ""),
		ToolGroupUnknown([]string{"archive", "charts"}),
	}, "\n---\n"))
}
