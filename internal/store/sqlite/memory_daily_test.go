package sqlite

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/export"
	"github.com/vladar107/home-ai-assistant/internal/memory"
)

var dailyNow = time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)

func saveDailyNote(t *testing.T, store *Store, principalID, day, text string, leftOut int) bool {
	t.Helper()
	saved, err := store.SaveDailyNote(t.Context(), principalID, memory.DailyNote{Day: day, Note: text, LeftOut: leftOut, CreatedAt: dailyNow})
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func listDailyNotes(t *testing.T, store *Store, principalID, from, until string) []memory.DailyNote {
	t.Helper()
	notes, err := store.ListDailyNotes(t.Context(), principalID, from, until)
	if err != nil {
		t.Fatal(err)
	}
	return notes
}

func dailyNoteDays(notes []memory.DailyNote) []string {
	days := make([]string, 0, len(notes))
	for _, note := range notes {
		days = append(days, note.Day)
	}
	return days
}

func TestDailyNotesListARangeNewestFirstAndKeepTheFirstOfADay(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	for _, day := range []string{"2026-12-05", "2026-12-07", "2026-12-06", "2026-12-09"} {
		if !saveDailyNote(t, store, "alice", day, "Planned the weekend trip on "+day+".", 2) {
			t.Fatalf("the note of %s was not saved", day)
		}
	}
	if !saveDailyNote(t, store, "alice", "2026-12-08", "", 0) {
		t.Fatal("an empty note was not saved")
	}
	if saveDailyNote(t, store, "alice", "2026-12-06", "A second note of the same day.", 0) {
		t.Fatal("a second note of a day was saved")
	}

	notes := listDailyNotes(t, store, "alice", "2026-12-06", "2026-12-08")
	if got := dailyNoteDays(notes); !reflect.DeepEqual(got, []string{"2026-12-08", "2026-12-07", "2026-12-06"}) {
		t.Fatalf("days = %v", got)
	}
	if empty := notes[0]; empty.Note != "" || empty.LeftOut != 0 || !empty.CreatedAt.Equal(dailyNow) {
		t.Fatalf("empty note = %+v", empty)
	}
	if kept := notes[2]; kept.Note != "Planned the weekend trip on 2026-12-06." || kept.LeftOut != 2 {
		t.Fatalf("the first note of the day was not kept: %+v", kept)
	}

	days, err := store.DailyNoteDays(ctx, "alice", "2026-12-04", "2026-12-08")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"2026-12-05": true, "2026-12-06": true, "2026-12-07": true, "2026-12-08": true}; !reflect.DeepEqual(days, want) {
		t.Fatalf("days with notes = %v", days)
	}
	if _, err := store.SaveDailyNote(ctx, "alice", memory.DailyNote{Day: "2026-12-11", Note: strings.Repeat("я", memory.MaximumDailyNoteRunes+1), CreatedAt: dailyNow}); err == nil {
		t.Fatal("an over-long note was saved")
	}
	if _, err := store.SaveDailyNote(ctx, "alice", memory.DailyNote{Day: "2026-12-11", LeftOut: -1, CreatedAt: dailyNow}); err == nil {
		t.Fatal("a negative count was saved")
	}
	if !saveDailyNote(t, store, "alice", "2026-12-11", strings.Repeat("я", memory.MaximumDailyNoteRunes), 0) {
		t.Fatal("a note at the limit was not saved")
	}
}

func TestDailyNotesStayWithTheirPrincipal(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	saveDailyNote(t, store, "alice", "2026-12-08", "Alice asked about the dentist.", 0)
	saveDailyNote(t, store, "alice", "2026-12-09", "Alice booked a table.", 1)
	if !saveDailyNote(t, store, "bob", "2026-12-08", "Bob asked about the bike.", 0) {
		t.Fatal("bob's note of a day alice has a note for was not saved")
	}

	if notes := listDailyNotes(t, store, "bob", "2026-01-01", "2026-12-31"); len(notes) != 1 || notes[0].Note != "Bob asked about the bike." {
		t.Fatalf("bob sees %+v", notes)
	}
	if days, err := store.DailyNoteDays(ctx, "bob", "2026-12-09", "2026-12-09"); err != nil || len(days) != 0 {
		t.Fatalf("bob's days = %v %v", days, err)
	}
}

func TestHasDailyNotesCountsOnlyThePrincipalsNotesThatAreNotEmpty(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	has := func(principalID string) bool {
		t.Helper()
		found, err := store.HasDailyNotes(ctx, principalID)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if has("alice") {
		t.Fatal("a principal without notes has notes")
	}
	saveDailyNote(t, store, "alice", "2026-12-08", "", 0)
	saveDailyNote(t, store, "bob", "2026-12-08", "Bob asked about the bike.", 0)
	if has("alice") {
		t.Fatal("only an empty note, or another principal's note, counts as a note")
	}
	saveDailyNote(t, store, "alice", "2026-12-09", "Alice booked a table.", 0)
	if !has("alice") || !has("bob") {
		t.Fatal("a note that is not empty is not found")
	}
}

func TestPruneDailyNotesRemovesOnlyDaysBeforeTheCutoff(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	saveDailyNote(t, store, "alice", "2025-12-09", "Old.", 0)
	saveDailyNote(t, store, "alice", "2025-12-10", "Kept.", 0)
	saveDailyNote(t, store, "bob", "2025-11-30", "Bob's old note.", 0)
	saveDailyNote(t, store, "bob", "2026-12-09", "Bob's new note.", 0)
	pruned, err := store.PruneDailyNotes(ctx, "2025-12-10")
	if err != nil || pruned != 2 {
		t.Fatalf("prune = %d %v", pruned, err)
	}
	if got := dailyNoteDays(listDailyNotes(t, store, "alice", "2000-01-01", "2099-12-31")); !reflect.DeepEqual(got, []string{"2025-12-10"}) {
		t.Fatalf("alice's days = %v", got)
	}
	if got := dailyNoteDays(listDailyNotes(t, store, "bob", "2000-01-01", "2099-12-31")); !reflect.DeepEqual(got, []string{"2026-12-09"}) {
		t.Fatalf("bob's days = %v", got)
	}
}

// Forget everything deletes the notes with the memory and sets the notes' floor, but the count it
// reports is the entries and procedures /memory lists.
func TestClearMemoryDeletesDailyNotesWithoutCountingThem(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	if err := store.AddMemory(ctx, memory.Entry{ID: "f1f1f1f1", PrincipalID: "alice", Kind: memory.KindFact, Text: "Likes tea.", Source: memory.SourceConfirmed, CreatedAt: dailyNow, UpdatedAt: dailyNow}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMemoryEnabled(ctx, "bob", false); err != nil {
		t.Fatal(err)
	}
	saveDailyNote(t, store, "alice", "2026-12-08", "Talked about tea.", 0)
	saveDailyNote(t, store, "alice", "2026-12-09", "", 0)
	saveDailyNote(t, store, "bob", "2026-12-09", "Bob's note.", 0)
	if floor, err := store.DailyNotesFloor(ctx, "alice"); err != nil || !floor.IsZero() {
		t.Fatalf("floor before Forget everything = %v %v", floor, err)
	}
	cleared, err := store.ClearMemory(ctx, "alice", dailyNow)
	if err != nil || cleared != 1 {
		t.Fatalf("clear = %d %v, want 1", cleared, err)
	}
	if notes := listDailyNotes(t, store, "alice", "2000-01-01", "2099-12-31"); len(notes) != 0 {
		t.Fatalf("notes after Forget everything = %+v", notes)
	}
	if notes := listDailyNotes(t, store, "bob", "2000-01-01", "2099-12-31"); len(notes) != 1 {
		t.Fatalf("alice's Forget everything removed bob's notes: %+v", notes)
	}
	if floor, err := store.DailyNotesFloor(ctx, "alice"); err != nil || !floor.Equal(dailyNow) {
		t.Fatalf("floor = %v %v, want %v", floor, err, dailyNow)
	}
	if enabled, err := store.MemoryEnabled(ctx, "alice"); err != nil || !enabled {
		t.Fatalf("memory after Forget everything = %v %v, want on", enabled, err)
	}

	later := dailyNow.Add(time.Hour)
	if _, err := store.ClearMemory(ctx, "bob", later); err != nil {
		t.Fatal(err)
	}
	if floor, err := store.DailyNotesFloor(ctx, "bob"); err != nil || !floor.Equal(later) {
		t.Fatalf("bob's floor = %v %v, want %v", floor, err, later)
	}
	if enabled, err := store.MemoryEnabled(ctx, "bob"); err != nil || enabled {
		t.Fatalf("bob's memory after Forget everything = %v %v, want it left off", enabled, err)
	}
}

// Turning memory back on from off sets the notes' floor to the database's now, so nothing said
// while it was off reaches a note; turning it on while it is on, or off, leaves the floor as it
// was.
func TestTurningMemoryBackOnSetsTheDailyNotesFloor(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	floor := func() time.Time {
		t.Helper()
		at, err := store.DailyNotesFloor(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	if err := store.SetMemoryEnabled(ctx, "alice", true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMemoryEnabled(ctx, "alice", false); err != nil {
		t.Fatal(err)
	}
	if at := floor(); !at.IsZero() {
		t.Fatalf("floor before memory was turned back on = %v", at)
	}
	before := time.Now().Add(-time.Second)
	if err := store.SetMemoryEnabled(ctx, "alice", true); err != nil {
		t.Fatal(err)
	}
	set := floor()
	if set.Before(before) || set.After(time.Now().Add(time.Second)) {
		t.Fatalf("floor = %v, want about now", set)
	}
	if enabled, err := store.MemoryEnabled(ctx, "alice"); err != nil || !enabled {
		t.Fatalf("memory = %v %v, want on", enabled, err)
	}
	if err := store.SetMemoryEnabled(ctx, "alice", true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMemoryEnabled(ctx, "alice", false); err != nil {
		t.Fatal(err)
	}
	if at := floor(); !at.Equal(set) {
		t.Fatalf("floor = %v, want it left at %v", at, set)
	}
	if at, err := store.DailyNotesFloor(ctx, "bob"); err != nil || !at.IsZero() {
		t.Fatalf("bob's floor = %v %v", at, err)
	}
}

func dailyNotesExports(t *testing.T, keyPath string, store export.Store) *export.Service {
	t.Helper()
	service, err := export.NewService(export.Config{KeyPath: keyPath, Now: func() time.Time { return dailyNow }}, store, parcelFiles{}, parcelOffers{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Register(memory.DailyNotesExporter()); err != nil {
		t.Fatal(err)
	}
	return service
}

// The daily notes section carries every note, empty ones included, to another database field by
// field; a day that already has a note keeps it, and restoring again adds nothing.
func TestDailyNotesExportRestoresIntoAnotherDatabase(t *testing.T) {
	t.Parallel()
	source, ctx := openTestStore(t)
	target, _ := openTestStore(t)
	saveDailyNote(t, source, "alice", "2026-12-07", "Asked how to renew a passport.", 0)
	saveDailyNote(t, source, "alice", "2026-12-08", "", 0)
	saveDailyNote(t, source, "alice", "2026-12-09", "Decided to repaint the hallway.", 3)
	saveDailyNote(t, source, "bob", "2026-12-09", "Bob's note.", 0)
	saveDailyNote(t, target, "alice", "2026-12-09", "Another note of the same day.", 0)

	keyPath := filepath.Join(t.TempDir(), "export.key")
	file, err := dailyNotesExports(t, keyPath, source).Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(file.Data), "Bob's note") {
		t.Fatal("bob's note is in alice's export")
	}
	report, err := dailyNotesExports(t, keyPath, target).Restore(ctx, "alice", file.Data)
	if err != nil {
		t.Fatal(err)
	}
	section := report.Sections[0]
	if section.Failed || len(section.Added) != 2 || len(section.Skipped) != 1 || section.Skipped[0].Reason != "you already have a note for that day" {
		t.Fatalf("section = %+v, want two added and the held day skipped", section)
	}
	want := listDailyNotes(t, source, "alice", "2026-12-07", "2026-12-08")
	if got := listDailyNotes(t, target, "alice", "2026-12-07", "2026-12-08"); !reflect.DeepEqual(got, want) {
		t.Fatalf("restored notes %+v, want %+v", got, want)
	}
	if held := listDailyNotes(t, target, "alice", "2026-12-09", "2026-12-09"); len(held) != 1 || held[0].Note != "Another note of the same day." {
		t.Fatalf("a restore replaced the held note: %+v", held)
	}
	if notes := listDailyNotes(t, target, "bob", "2000-01-01", "2099-12-31"); len(notes) != 0 {
		t.Fatalf("bob's notes were restored: %+v", notes)
	}

	fresh, _ := openTestStore(t)
	if _, err := dailyNotesExports(t, keyPath, fresh).Restore(ctx, "alice", file.Data); err != nil {
		t.Fatal(err)
	}
	if got, want := listDailyNotes(t, fresh, "alice", "2000-01-01", "2099-12-31"), listDailyNotes(t, source, "alice", "2000-01-01", "2099-12-31"); !reflect.DeepEqual(got, want) {
		t.Fatalf("restored notes %+v, want %+v", got, want)
	}
	report, err = dailyNotesExports(t, keyPath, fresh).Restore(ctx, "alice", file.Data)
	if err != nil || report.Additions() != 0 || len(report.Sections[0].Skipped) != 0 || report.Sections[0].Present != 3 {
		t.Fatalf("second restore = %+v %v", report.Sections, err)
	}
}

// tamperedDailyNotes stands in for a source store whose notes are rows a file could carry but the
// run would never write.
type tamperedDailyNotes struct{ *Store }

func (s tamperedDailyNotes) ExportRows(ctx context.Context, table, principalID string, omit []string) ([]export.Row, error) {
	rows, err := s.Store.ExportRows(ctx, table, principalID, omit)
	if err != nil || table != "memory_daily_notes" {
		return rows, err
	}
	row := func(day, note string, leftOut int64) export.Row {
		return export.Row{"day": day, "note": note, "left_out": leftOut, "created_at": "2026-12-10T03:00:00.000Z"}
	}
	untimed := row("2026-12-04", "No time.", 0)
	untimed["created_at"] = "yesterday"
	extra := row("2026-12-05", "An extra column.", 0)
	extra["principal_id"] = "bob"
	offset := row("2026-12-06", "Kept, with its time rewritten.", 1)
	offset["created_at"] = "2026-12-07T04:00:00+01:00"
	return []export.Row{
		row("2026-02-30", "Not a day.", 0),
		row("12/01/2026", "Not the layout.", 0),
		row("2026-12-01", strings.Repeat("a", memory.MaximumDailyNoteRunes+1), 0),
		row("2026-12-02", "Negative.", -1),
		row("2026-12-03", " Untrimmed.", 0),
		untimed, extra, offset,
	}, nil
}

func TestDailyNotesRestoreSkipsUnreadableRows(t *testing.T) {
	t.Parallel()
	source, ctx := openTestStore(t)
	target, _ := openTestStore(t)
	keyPath := filepath.Join(t.TempDir(), "export.key")
	file, err := dailyNotesExports(t, keyPath, tamperedDailyNotes{source}).Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	report, err := dailyNotesExports(t, keyPath, target).Restore(ctx, "alice", file.Data)
	if err != nil {
		t.Fatal(err)
	}
	section := report.Sections[0]
	if section.Failed || len(section.Added) != 1 || len(section.Skipped) != 7 {
		t.Fatalf("section = %+v, want one added and seven skipped", section)
	}
	notes := listDailyNotes(t, target, "alice", "2000-01-01", "2099-12-31")
	if len(notes) != 1 || notes[0].Day != "2026-12-06" || notes[0].LeftOut != 1 || !notes[0].CreatedAt.Equal(time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("restored notes = %+v", notes)
	}
	if rows := countRows(t, target, `SELECT COUNT(*) FROM memory_daily_notes WHERE created_at = '2026-12-07T03:00:00.000Z'`); rows != 1 {
		t.Fatal("the restored time was not stored as the store writes it")
	}
}
