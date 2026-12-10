package memory_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/conversation/history"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
)

// The runs happen at 03:00 UTC on 28 October 2026, so they cover 25, 26, and 27 October.
var dailyNow = time.Date(2026, 10, 28, 3, 0, 0, 0, time.UTC)

type sessionDirectories map[string]string

func (d sessionDirectories) SessionDirectory(principalID string) (string, error) {
	return d[principalID], nil
}

type plainText struct{}

func (plainText) ResolveText(_ context.Context, _ string, text string) (string, error) {
	return text, nil
}

type noTelemetry struct{}

func (noTelemetry) RecordConversationSearch(context.Context, string, string) {}

type entry struct {
	role, at, text, stop string
}

func user(at, text string) entry { return entry{role: "user", at: at, text: text} }
func assistant(at, text string) entry {
	return entry{role: "assistant", at: at, text: text, stop: "stop"}
}

type reply struct{ text, errorKind string }

// scriptedChecker is the model boundary: it records each turn's message and answers with the
// scripted replies in order, then with a plain note.
type scriptedChecker struct {
	messages []string
	replies  []reply
	// during runs inside each turn, before it answers.
	during func()
}

func (c *scriptedChecker) RunReview(_ context.Context, _, message string) (string, string, error) {
	c.messages = append(c.messages, message)
	if c.during != nil {
		c.during()
	}
	if len(c.replies) == 0 {
		return `{"note":"- A plain day."}`, "", nil
	}
	next := c.replies[0]
	c.replies = c.replies[1:]
	return next.text, next.errorKind, nil
}

type createdJobs map[string]time.Time

func (j createdJobs) Jobs(_ context.Context, principalID string) ([]schedule.Job, error) {
	created, found := j[principalID]
	if !found {
		return nil, nil
	}
	return []schedule.Job{
		{ID: "another", PrincipalID: principalID, CreatedAt: dailyNow},
		{ID: schedule.DailyNotesJobID(principalID), PrincipalID: principalID, CreatedAt: created},
	}, nil
}

type dailyFixture struct {
	t           *testing.T
	store       *sqlite.Store
	db          *sql.DB
	directories sessionDirectories
	reader      *history.Service
	checker     *scriptedChecker
	jobs        createdJobs
	count       int
	now         time.Time
}

func newDailyFixture(t *testing.T) *dailyFixture {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "assistant.sqlite")
	store, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `INSERT INTO principals (id, display_name) VALUES ('alice', 'Alice'), ('bob', 'Bob')`); err != nil {
		t.Fatal(err)
	}
	directories := sessionDirectories{}
	for _, principal := range []string{"alice", "bob"} {
		directories[principal] = filepath.Join(t.TempDir(), principal, "sessions")
		if err := os.MkdirAll(directories[principal], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := history.NewService(store, directories, plainText{}, time.UTC, noTelemetry{})
	if err != nil {
		t.Fatal(err)
	}
	return &dailyFixture{
		t: t, store: store, db: db, directories: directories, reader: reader,
		checker: &scriptedChecker{},
		jobs:    createdJobs{"alice": time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)},
		now:     dailyNow,
	}
}

// conversation stores one of the principal's chat conversations last active at lastActive and
// marked as having read outside content at exposedAt ("" for never), and writes its session file.
func (f *dailyFixture) conversation(principal, lastActive, exposedAt string, entries ...entry) {
	f.t.Helper()
	f.count++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.count)
	runtimeID := fmt.Sprintf("11111111-1111-4111-8111-%012d", f.count)
	if _, err := f.db.ExecContext(f.t.Context(),
		`INSERT INTO conversation_sessions (id, principal_id, runtime_session_id, status, close_reason, created_at, updated_at, closed_at, exposed_at, external_at)
		 VALUES (?, ?, ?, 'closed', 'user_reset', ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''))`,
		id, principal, runtimeID, lastActive, lastActive, lastActive, exposedAt, exposedAt); err != nil {
		f.t.Fatal(err)
	}
	lines := []string{fmt.Sprintf(`{"type":"session","version":3,"id":%q,"timestamp":"2026-10-01T00:00:00.000Z"}`, runtimeID)}
	for index, current := range entries {
		content, err := json.Marshal([]map[string]string{{"type": "text", "text": current.text}})
		if err != nil {
			f.t.Fatal(err)
		}
		message := map[string]any{"role": current.role, "content": json.RawMessage(content)}
		if current.stop != "" {
			message["stopReason"] = current.stop
		}
		line, err := json.Marshal(map[string]any{"type": "message", "id": fmt.Sprintf("e%d", index), "timestamp": current.at, "message": message})
		if err != nil {
			f.t.Fatal(err)
		}
		lines = append(lines, string(line))
	}
	name := "2026-10-01T00-00-00-000Z_" + runtimeID + ".jsonl"
	if err := os.WriteFile(filepath.Join(f.directories[principal], name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// chat stores a short clean exchange of alice's on the given day of October 2026.
func (f *dailyFixture) chat(day int, text string) {
	f.t.Helper()
	at := func(clock string) string { return fmt.Sprintf("2026-10-%02dT%s.000Z", day, clock) }
	f.conversation("alice", at("12:01:00"), "", user(at("12:00:00"), text), assistant(at("12:01:00"), "Noted."))
}

func (f *dailyFixture) run(days memory.DayReader) {
	f.t.Helper()
	now := func() time.Time { return f.now }
	service, err := memory.NewService(memory.Config{Now: now}, f.store, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		f.t.Fatal(err)
	}
	jobType, err := service.DailyNotesJobType(memory.DailyNotesConfig{
		Checker: f.checker, Notes: f.store, Days: days, Jobs: f.jobs, Now: now,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := jobType.Handler.Run(f.t.Context(), schedule.Occurrence{
		PrincipalID: "alice", JobID: schedule.DailyNotesJobID("alice"), ScheduledFor: f.now, Location: time.UTC,
	})
	if err != nil || !result.Quiet || result.Text != "" {
		f.t.Fatalf("run = %+v, %v; want a quiet run", result, err)
	}
}

func (f *dailyFixture) notes(principal string) map[string]memory.DailyNote {
	f.t.Helper()
	notes, err := f.store.ListDailyNotes(f.t.Context(), principal, "2000-01-01", "2100-01-01")
	if err != nil {
		f.t.Fatal(err)
	}
	byDay := make(map[string]memory.DailyNote)
	for _, note := range notes {
		byDay[note.Day] = note
	}
	return byDay
}

func (f *dailyFixture) save(principal, day, note string) {
	f.t.Helper()
	if _, err := f.store.SaveDailyNote(f.t.Context(), principal, memory.DailyNote{Day: day, Note: note, CreatedAt: dailyNow}); err != nil {
		f.t.Fatal(err)
	}
}

func TestDailyNotesStoreTheDaysNoteFromItsCleanText(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	long := strings.TrimSpace(strings.Repeat("word ", 300))
	answer := strings.TrimSpace(strings.Repeat("reply ", 150))
	f.conversation("alice", "2026-10-27T10:01:00.000Z", "2026-10-27T10:00:30.000Z",
		user("2026-10-27T09:00:00.000Z", "plan\nthe weekend"),
		assistant("2026-10-27T09:01:00.000Z", "A walk on Saturday."),
		user("2026-10-27T09:30:00.000Z", long),
		assistant("2026-10-27T09:31:00.000Z", answer),
		user("2026-10-27T10:00:00.000Z", "check my mail"),
		assistant("2026-10-27T10:01:00.000Z", "A message from the school."),
	)
	f.checker.replies = []reply{{text: `{"note":"  - Weekend: a walk on Saturday.\r\n- Mail checked.\u2028- Bread bought.\r- Dentist on Friday.\u2029  "}`}}

	f.run(f.reader)

	if len(f.checker.messages) != 1 {
		t.Fatalf("turns = %d, want 1: the other covered days have no chat", len(f.checker.messages))
	}
	message := f.checker.messages[0]
	for _, want := range []string{
		"daily note for Tuesday 27 October 2026",
		"09:00 the user: plan the weekend\n",
		"09:01 you: A walk on Saturday.\n",
		"09:30 the user: " + clip.Runes(long, 1000) + "\n",
		"09:31 you: " + clip.Runes(answer, 600) + "\n",
		"10:00 the user: check my mail",
		"1 of your replies that day are left out because they came after you read outside or private content; do not guess what they said.",
		`{"note":""}`,
	} {
		if !strings.Contains(message, want) {
			t.Errorf("message lacks %q:\n%s", want, message)
		}
	}
	if strings.Contains(message, "school") || strings.Contains(message, "oldest messages") {
		t.Errorf("message carries a left-out reply or a size cut:\n%s", message)
	}

	note, found := f.notes("alice")["2026-10-27"]
	if !found || note.Note != "- Weekend: a walk on Saturday.\n- Mail checked.\n- Bread bought.\n- Dentist on Friday." || note.LeftOut != 1 || !note.Valid() {
		t.Fatalf("note = %+v, %v", note, found)
	}
	if len(f.notes("alice")) != 1 {
		t.Fatalf("notes = %v, want only the day with chat", f.notes("alice"))
	}

	f.run(f.reader)
	if len(f.checker.messages) != 1 {
		t.Fatalf("turns = %d, want no turn for a day that has a note", len(f.checker.messages))
	}
}

func TestDailyNotesDropTheOldestMessagesPastTheSizeBound(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	var entries []entry
	for index := range 120 {
		at := time.Date(2026, 10, 27, 0, index, 0, 0, time.UTC).Format("2006-01-02T15:04:05.000Z")
		entries = append(entries, user(at, fmt.Sprintf("m%03d ", index)+strings.Repeat("x", 995)))
	}
	f.conversation("alice", "2026-10-27T02:00:00.000Z", "", entries...)

	f.run(f.reader)

	if len(f.checker.messages) != 1 {
		t.Fatalf("turns = %d, want 1", len(f.checker.messages))
	}
	message := f.checker.messages[0]
	// Each line is 1016 bytes and a line break, so 48 fit in 48 KiB.
	if !strings.Contains(message, "The 72 oldest messages of the day are left out") {
		t.Fatalf("message does not say what was dropped:\n%.600s", message)
	}
	if strings.Contains(message, "m071 ") || !strings.Contains(message, "01:12 the user: m072 ") || !strings.Contains(message, "m119 ") {
		t.Fatalf("message keeps the wrong lines")
	}
	lines := message[strings.LastIndex(message, "\n\n")+2:]
	if len(lines) > 48<<10 {
		t.Fatalf("lines = %d bytes, past 48 KiB", len(lines))
	}
}

func TestDailyNotesMakeNoTurn(t *testing.T) {
	t.Parallel()
	t.Run("memory off", func(t *testing.T) {
		t.Parallel()
		f := newDailyFixture(t)
		f.chat(27, "remind me about the dentist")
		if err := f.store.SetMemoryEnabled(t.Context(), "alice", false); err != nil {
			t.Fatal(err)
		}
		f.run(f.reader)
		if len(f.checker.messages) != 0 || len(f.notes("alice")) != 0 {
			t.Fatalf("turns = %d, notes = %v", len(f.checker.messages), f.notes("alice"))
		}
	})
	t.Run("no messages", func(t *testing.T) {
		t.Parallel()
		f := newDailyFixture(t)
		f.conversation("alice", "2026-10-27T12:01:00.000Z", "2026-10-27T11:00:00.000Z",
			assistant("2026-10-27T12:01:00.000Z", "A reply after outside content."))
		f.chat(20, "a day long past")
		f.chat(28, "today")
		f.conversation("bob", "2026-10-27T12:01:00.000Z", "", user("2026-10-27T12:00:00.000Z", "bob's question"))
		f.run(f.reader)
		if len(f.checker.messages) != 0 || len(f.notes("alice")) != 0 {
			t.Fatalf("turns = %d, notes = %v", len(f.checker.messages), f.notes("alice"))
		}
	})
	t.Run("days with notes", func(t *testing.T) {
		t.Parallel()
		f := newDailyFixture(t)
		for _, day := range []int{25, 26, 27} {
			f.chat(day, "a question")
			f.save("alice", fmt.Sprintf("2026-10-%02d", day), "")
		}
		f.run(f.reader)
		if len(f.checker.messages) != 0 {
			t.Fatalf("turns = %d", len(f.checker.messages))
		}
	})
	t.Run("no session files", func(t *testing.T) {
		t.Parallel()
		f := newDailyFixture(t)
		f.chat(27, "a question")
		f.run(nil)
		if len(f.checker.messages) != 0 || len(f.notes("alice")) != 0 {
			t.Fatalf("turns = %d, notes = %v", len(f.checker.messages), f.notes("alice"))
		}
	})
	t.Run("no job", func(t *testing.T) {
		t.Parallel()
		f := newDailyFixture(t)
		f.chat(27, "a question")
		f.jobs = createdJobs{}
		f.run(f.reader)
		if len(f.checker.messages) != 0 {
			t.Fatalf("turns = %d", len(f.checker.messages))
		}
	})
}

func TestDailyNotesCoverTheLastThreeDaysOldestFirst(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	for _, day := range []int{24, 25, 26, 27} {
		f.chat(day, fmt.Sprintf("a question on the %dth", day))
	}
	f.save("alice", "2026-10-26", "- Already noted.")

	f.run(f.reader)

	if len(f.checker.messages) != 2 ||
		!strings.Contains(f.checker.messages[0], "Sunday 25 October 2026") || !strings.Contains(f.checker.messages[0], "on the 25th") ||
		!strings.Contains(f.checker.messages[1], "Tuesday 27 October 2026") || !strings.Contains(f.checker.messages[1], "on the 27th") {
		t.Fatalf("messages = %q, want the 25th then the 27th", f.checker.messages)
	}
	notes := f.notes("alice")
	if len(notes) != 3 || notes["2026-10-26"].Note != "- Already noted." || notes["2026-10-25"].Note != "- A plain day." {
		t.Fatalf("notes = %v", notes)
	}
}

func TestDailyNotesCoverNoDayBeforeTheyWereTurnedOn(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	for _, day := range []int{25, 26, 27} {
		f.chat(day, fmt.Sprintf("a question on the %dth", day))
	}
	f.conversation("alice", "2026-10-26T21:01:00.000Z", "",
		user("2026-10-26T21:00:00.000Z", "an evening question on the 26th"), assistant("2026-10-26T21:01:00.000Z", "Noted."))
	// A reply left out before daily notes were turned on is not counted either.
	f.conversation("alice", "2026-10-26T15:01:00.000Z", "2026-10-26T15:00:30.000Z",
		user("2026-10-26T15:00:00.000Z", "check my mail"), assistant("2026-10-26T15:01:00.000Z", "A message from the school."))
	// Turned on in the evening of the 26th: what was said before then that day is not covered.
	f.jobs["alice"] = time.Date(2026, 10, 26, 20, 0, 0, 0, time.UTC)

	f.run(f.reader)

	if len(f.checker.messages) != 2 || !strings.Contains(f.checker.messages[0], "evening question on the 26th") ||
		strings.Contains(f.checker.messages[0], "a question on the 26th") || !strings.Contains(f.checker.messages[1], "on the 27th") {
		t.Fatalf("messages = %q, want the 26th's evening then the 27th", f.checker.messages)
	}
	if _, found := f.notes("alice")["2026-10-25"]; found {
		t.Fatal("the day before daily notes were turned on has a note")
	}
	if note := f.notes("alice")["2026-10-26"]; note.LeftOut != 0 || strings.Contains(f.checker.messages[0], "left out") {
		t.Fatalf("the 26th counts %d replies left out, message %q; want none from before daily notes were turned on", note.LeftOut, f.checker.messages[0])
	}
}

func TestDailyNotesDoNotRewriteWhatWasForgotten(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	for _, day := range []int{25, 26, 27} {
		f.chat(day, fmt.Sprintf("a question on the %dth", day))
	}
	f.conversation("alice", "2026-10-27T13:01:00.000Z", "2026-10-27T13:00:30.000Z",
		user("2026-10-27T13:00:00.000Z", "check my mail"), assistant("2026-10-27T13:01:00.000Z", "A message from the school."))
	f.save("alice", "2026-10-25", "- Talked on the 25th.")
	if _, err := f.store.ClearMemory(t.Context(), "alice", time.Date(2026, 10, 27, 15, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	f.conversation("alice", "2026-10-27T20:01:00.000Z", "",
		user("2026-10-27T20:00:00.000Z", "an evening question after forgetting"), assistant("2026-10-27T20:01:00.000Z", "Noted."))

	f.run(f.reader)

	if len(f.checker.messages) != 1 || !strings.Contains(f.checker.messages[0], "an evening question after forgetting") ||
		strings.Contains(f.checker.messages[0], "on the 27th") || strings.Contains(f.checker.messages[0], "left out") {
		t.Fatalf("messages = %q, want one turn for what was said on the 27th after forgetting", f.checker.messages)
	}
	notes := f.notes("alice")
	if _, found := notes["2026-10-27"]; len(notes) != 1 || !found {
		t.Fatalf("notes = %v, want only the 27th's", notes)
	}
}

// Turning memory back on sets the floor to the database's clock, so this test runs on the real
// clock rather than the fixture's October.
func TestDailyNotesDoNotCoverWhatWasSaidWhileMemoryWasOff(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	start := time.Now().UTC()
	stamp := func(at time.Time) string { return at.Format("2006-01-02T15:04:05.000Z") }
	f.jobs["alice"] = start.AddDate(0, 0, -5)
	if err := f.store.SetMemoryEnabled(t.Context(), "alice", false); err != nil {
		t.Fatal(err)
	}
	f.conversation("alice", stamp(start.Add(-time.Hour+time.Minute)), "",
		user(stamp(start.Add(-time.Hour)), "a question while memory was off"), assistant(stamp(start.Add(-time.Hour+time.Minute)), "Noted."))
	if err := f.store.SetMemoryEnabled(t.Context(), "alice", true); err != nil {
		t.Fatal(err)
	}
	after := start.AddDate(0, 0, 1)
	f.conversation("alice", stamp(after.Add(time.Minute)), "",
		user(stamp(after), "a question after memory was back on"), assistant(stamp(after.Add(time.Minute)), "Noted."))
	year, month, day := start.Date()
	f.now = time.Date(year, month, day+2, 3, 0, 0, 0, time.UTC)

	f.run(f.reader)

	if len(f.checker.messages) != 1 || !strings.Contains(f.checker.messages[0], "after memory was back on") ||
		strings.Contains(f.checker.messages[0], "while memory was off") {
		t.Fatalf("messages = %q, want one turn for what was said after memory was back on", f.checker.messages)
	}
	if notes := f.notes("alice"); len(notes) != 1 {
		t.Fatalf("notes = %v, want only the day after memory was back on", notes)
	}
}

func TestDailyNotesSaveNothingForgottenDuringTheTurn(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	f.chat(26, "a question on the 26th")
	f.chat(27, "a question on the 27th")
	f.checker.during = func() {
		if _, err := f.store.ClearMemory(t.Context(), "alice", dailyNow); err != nil {
			t.Error(err)
		}
	}

	f.run(f.reader)

	if len(f.checker.messages) == 0 {
		t.Fatal("no turn ran")
	}
	if notes := f.notes("alice"); len(notes) != 0 {
		t.Fatalf("notes = %v, want none after Forget everything during the turn", notes)
	}
}

func TestDailyNotesRetryADayWhoseTurnFailedOrWhoseReplyDidNotParse(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]reply{
		"failed turn":   {text: "The model is unavailable.", errorKind: "model_unavailable"},
		"prose":         {text: "Here is the note: - A plain day."},
		"unknown field": {text: `{"note":"- A plain day.","extra":true}`},
		"no note":       {text: `{}`},
		"two values":    {text: `{"note":"- A plain day."}{"note":""}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDailyFixture(t)
			f.chat(27, "a question")
			f.checker.replies = []reply{failure, {text: "```json\n{\"note\":\"- Noted on retry.\"}\n```"}}

			f.run(f.reader)
			if len(f.checker.messages) != 1 || len(f.notes("alice")) != 0 {
				t.Fatalf("turns = %d, notes = %v; want one turn and no note", len(f.checker.messages), f.notes("alice"))
			}
			f.run(f.reader)
			if note := f.notes("alice")["2026-10-27"]; len(f.checker.messages) != 2 || note.Note != "- Noted on retry." {
				t.Fatalf("turns = %d, note = %+v; want the day retried", len(f.checker.messages), note)
			}
		})
	}
}

func TestDailyNotesStoreAnEmptyNoteForADayWithNothingWorthKeeping(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	f.chat(27, "hi")
	f.checker.replies = []reply{{text: `{"note":"   "}`}}

	f.run(f.reader)
	note, found := f.notes("alice")["2026-10-27"]
	if !found || note.Note != "" || !note.Valid() {
		t.Fatalf("note = %+v, %v; want an empty row", note, found)
	}
	f.run(f.reader)
	if len(f.checker.messages) != 1 {
		t.Fatalf("turns = %d, want the day done", len(f.checker.messages))
	}
}

func TestDailyNotesCutAnOverlongNote(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	f.chat(27, "a long day")
	long := strings.Repeat("- день ", 300)
	encoded, err := json.Marshal(map[string]string{"note": long})
	if err != nil {
		t.Fatal(err)
	}
	f.checker.replies = []reply{{text: string(encoded)}}

	f.run(f.reader)
	note := f.notes("alice")["2026-10-27"]
	if runes := utf8.RuneCountInString(note.Note); runes == 0 || runes > memory.MaximumDailyNoteRunes || !note.Valid() || !strings.HasSuffix(note.Note, "…") {
		t.Fatalf("note = %d runes, valid %v: %q", runes, note.Valid(), note.Note)
	}
}

func TestDailyNotesPruneNotesPastAYear(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	f.save("alice", "2025-10-27", "- Too old.")
	f.save("alice", "2025-10-28", "- Kept for a year.")
	f.save("bob", "2025-01-01", "- Bob's old note.")
	f.save("bob", "2026-10-01", "- Bob's recent note.")

	f.run(f.reader)

	alice, bob := f.notes("alice"), f.notes("bob")
	if len(alice) != 1 || alice["2025-10-28"].Note == "" || len(bob) != 1 || bob["2026-10-01"].Note == "" {
		t.Fatalf("alice = %v, bob = %v", alice, bob)
	}
}

func TestDailyNotesTakeNoSettings(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	service, err := memory.NewService(memory.Config{}, f.store, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	jobType, err := service.DailyNotesJobType(memory.DailyNotesConfig{Checker: f.checker, Notes: f.store, Jobs: f.jobs})
	if err != nil {
		t.Fatal(err)
	}
	if err := jobType.Handler.Validate(memory.DailyNotesConfigJSON()); err != nil {
		t.Fatal(err)
	}
	if err := jobType.Handler.Validate(json.RawMessage(`{"notes":"x"}`)); err == nil {
		t.Fatal("settings accepted")
	}
}

// failingJobs is a job list that cannot be read, as a store failure would leave it.
type failingJobs struct{}

func (failingJobs) Jobs(context.Context, string) ([]schedule.Job, error) {
	return nil, errors.New("database is locked")
}

func TestDailyNotesStayQuietWhenTheStoreFails(t *testing.T) {
	t.Parallel()
	f := newDailyFixture(t)
	f.chat(27, "a question on the 27th")
	service, err := memory.NewService(memory.Config{Now: func() time.Time { return dailyNow }}, f.store, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	jobType, err := service.DailyNotesJobType(memory.DailyNotesConfig{
		Checker: f.checker, Notes: f.store, Days: f.reader, Jobs: failingJobs{}, Now: func() time.Time { return dailyNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := jobType.Handler.Run(t.Context(), schedule.Occurrence{PrincipalID: "alice", JobID: schedule.DailyNotesJobID("alice"), ScheduledFor: dailyNow})
	if err != nil || !result.Quiet || result.Text != "" || len(f.checker.messages) != 0 {
		t.Fatalf("run = %+v, %v after %d turns; want a quiet run with no turn", result, err, len(f.checker.messages))
	}
}
