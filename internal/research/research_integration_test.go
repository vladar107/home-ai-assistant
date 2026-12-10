package research_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/delivery"
	"github.com/vladar107/home-ai-assistant/internal/export"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/research"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
)

var amsterdam = mustZone("Europe/Amsterdam")

func mustZone(name string) *time.Location {
	location, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return location
}

// local is a wall-clock time in the test zone.
func local(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, amsterdam)
}

type fixture struct {
	t              *testing.T
	store          *sqlite.Store
	service        *research.Service
	now            time.Time
	researchSwitch researchSwitch
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "state", "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{
		{ID: "alice", DisplayName: "Alice", TelegramUserID: 101},
		{ID: "bob", DisplayName: "Bob", TelegramUserID: 102},
	}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, store: store, now: local(2026, 12, 1, 10, 0)}
	service, err := research.NewService(store, amsterdam, func() time.Time { return f.now }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	f.service = service
	return f
}

func (f *fixture) notes(principalID string) research.Notes {
	f.t.Helper()
	notes, err := f.service.Notes(f.t.Context(), principalID)
	if err != nil {
		f.t.Fatal(err)
	}
	return notes
}

func (f *fixture) save(principalID, text string, outside bool) {
	f.t.Helper()
	if err := f.service.SaveNotes(f.t.Context(), principalID, text, outside, false); err != nil {
		f.t.Fatal(err)
	}
}

// log records a find sent at at, with an ID made from n.
func (f *fixture) log(principalID string, n int, at time.Time) string {
	f.t.Helper()
	id := strings.Repeat("0", 15) + string(rune('a'+n))
	if err := f.service.LogFind(f.t.Context(), principalID, research.Find{ID: id, Text: "A refund you can still claim", SentAt: at}); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) finds(principalID string, since time.Time) []research.Find {
	f.t.Helper()
	finds, err := f.service.Finds(f.t.Context(), principalID, since)
	if err != nil {
		f.t.Fatal(err)
	}
	return finds
}

func (f *fixture) capped(principalID string, at time.Time) bool {
	f.t.Helper()
	reached, err := f.service.CapReached(f.t.Context(), principalID, at)
	if err != nil {
		f.t.Fatal(err)
	}
	return reached
}

func TestNotesRoundTripAndAreCut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if notes := f.notes("alice"); notes.Text != "" || notes.Outside {
		t.Fatalf("notes before any run = %+v", notes)
	}
	f.save("alice", "  Looked at the energy bill; nothing yet.\n", false)
	notes := f.notes("alice")
	if notes.Text != "Looked at the energy bill; nothing yet." || notes.Outside || !notes.UpdatedAt.Equal(f.now) {
		t.Fatalf("notes = %+v", notes)
	}

	f.save("alice", strings.Repeat("я", research.MaximumNotesRunes+50), false)
	if text := f.notes("alice").Text; len([]rune(text)) != research.MaximumNotesRunes || !strings.HasPrefix(text, "яя") {
		t.Fatalf("notes over the limit kept %d runes", len([]rune(text)))
	}
}

// A clean run that rewrites outside notes keeps them outside; only empty notes or Forget clear the
// mark.
func TestOutsideMarkStaysUntilTheNotesGo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.save("alice", "Read a newsletter.", true)
	f.save("alice", "Rewritten by a clean run.", false)
	if notes := f.notes("alice"); notes.Text != "Rewritten by a clean run." || !notes.Outside {
		t.Fatalf("a clean rewrite cleared the mark: %+v", notes)
	}

	f.save("alice", "   ", false)
	if notes := f.notes("alice"); notes.Text != "" || notes.Outside {
		t.Fatalf("empty notes left %+v", notes)
	}
	f.save("alice", "Fresh notes.", false)
	if f.notes("alice").Outside {
		t.Fatal("the mark came back after empty notes")
	}

	f.save("alice", "Outside again.", true)
	f.log("alice", 0, f.now)
	if err := f.service.Forget(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if notes := f.notes("alice"); notes.Text != "" || notes.Outside {
		t.Fatalf("Forget left the notes: %+v", notes)
	}
	if finds := f.finds("alice", time.Time{}); len(finds) != 0 {
		t.Fatalf("Forget left the finds: %+v", finds)
	}
	f.save("alice", "After forgetting.", false)
	if f.notes("alice").Outside {
		t.Fatal("the mark came back after Forget")
	}
}

// A clean run that rewrites private notes keeps them private; only empty notes or Forget clear the
// mark.
func TestPrivateMarkStaysUntilTheNotesGo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	savePrivate := func(text string, private bool) {
		t.Helper()
		if err := f.service.SaveNotes(ctx, "alice", text, false, private); err != nil {
			t.Fatal(err)
		}
	}
	savePrivate("Read a private page.", true)
	savePrivate("Rewritten by a clean run.", false)
	if notes := f.notes("alice"); notes.Text != "Rewritten by a clean run." || !notes.Private || notes.Outside {
		t.Fatalf("a clean rewrite cleared the mark: %+v", notes)
	}
	savePrivate("", false)
	savePrivate("Fresh notes.", false)
	if f.notes("alice").Private {
		t.Fatal("the mark came back after empty notes")
	}
	savePrivate("Private again.", true)
	if err := f.service.Forget(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	savePrivate("After forgetting.", false)
	if f.notes("alice").Private {
		t.Fatal("the mark came back after Forget")
	}
}

func TestFindsAreNewestFirstWithTheirReactions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	first := f.log("alice", 0, local(2026, 11, 20, 10, 0))
	second := f.log("alice", 1, local(2026, 11, 25, 10, 0))
	third := f.log("alice", 2, local(2026, 11, 30, 10, 0))
	if err := f.service.LogFind(ctx, "alice", research.Find{ID: "short", Text: "x"}); err == nil {
		t.Fatal("a find with a malformed ID was logged")
	}
	if err := f.service.LogFind(ctx, "alice", research.Find{ID: strings.Repeat("1", 16), Text: " "}); err == nil {
		t.Fatal("an empty find was logged")
	}

	finds := f.finds("alice", time.Time{})
	if got := []string{finds[0].ID, finds[1].ID, finds[2].ID}; !reflect.DeepEqual(got, []string{third, second, first}) || len(finds) != 3 {
		t.Fatalf("finds = %+v", finds)
	}
	if since := f.finds("alice", local(2026, 11, 25, 10, 0)); len(since) != 2 || since[1].ID != second {
		t.Fatalf("finds since = %+v", since)
	}

	reacted, err := f.service.React(ctx, "alice", second, research.ReactionNegative, "👎")
	if err != nil || !reacted {
		t.Fatalf("react = %v %v", reacted, err)
	}
	if find := f.finds("alice", time.Time{})[1]; find.Reaction != research.ReactionNegative || find.Emoji != "👎" || !find.ReactedAt.Equal(f.now) {
		t.Fatalf("reacted find = %+v", find)
	}
	f.now = f.now.Add(time.Hour)
	if reacted, err := f.service.React(ctx, "alice", second, research.ReactionPositive, "👍"); err != nil || !reacted {
		t.Fatalf("replace reaction = %v %v", reacted, err)
	}
	if find := f.finds("alice", time.Time{})[1]; find.Reaction != research.ReactionPositive || find.Emoji != "👍" || !find.ReactedAt.Equal(f.now) {
		t.Fatalf("replaced reaction = %+v", find)
	}
	if reacted, err := f.service.React(ctx, "alice", second, "", "👍"); err != nil || !reacted {
		t.Fatalf("clear reaction = %v %v", reacted, err)
	}
	if find := f.finds("alice", time.Time{})[1]; find.Reaction != "" || find.Emoji != "" || !find.ReactedAt.IsZero() {
		t.Fatalf("cleared reaction = %+v", find)
	}
	if reacted, err := f.service.React(ctx, "alice", strings.Repeat("f", 16), research.ReactionNegative, "👎"); err != nil || reacted {
		t.Fatalf("react to an unknown find = %v %v", reacted, err)
	}
	if _, err := f.service.React(ctx, "alice", second, "other", "🤔"); err == nil {
		t.Fatal("an unknown class was accepted")
	}
}

func TestCapCountsTheLocalDayAndTheRollingWeek(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if f.capped("alice", local(2026, 12, 1, 10, 0)) {
		t.Fatal("capped with no finds")
	}

	f.log("alice", 0, local(2026, 12, 1, 23, 30))
	if !f.capped("alice", local(2026, 12, 1, 23, 45)) || !f.capped("alice", local(2026, 12, 1, 8, 0)) {
		t.Fatal("a second find on the same local day was not capped")
	}
	if f.capped("alice", local(2026, 12, 2, 0, 30)) {
		t.Fatal("a find late yesterday capped today")
	}

	f.log("alice", 1, local(2026, 12, 3, 10, 0))
	f.log("alice", 2, local(2026, 12, 5, 10, 0))
	if !f.capped("alice", local(2026, 12, 7, 10, 0)) {
		t.Fatal("a fourth find in seven days was not capped")
	}
	if f.capped("alice", local(2026, 12, 8, 23, 31)) {
		t.Fatal("a find more than seven days back still counted")
	}
	if f.capped("bob", local(2026, 12, 5, 12, 0)) {
		t.Fatal("alice's finds capped bob")
	}
}

// The local day is 23 or 25 hours long on a daylight-saving change, and the cap follows it.
func TestCapFollowsTheLocalDayAcrossDaylightSaving(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// Clocks go back on 2026-10-25: the day is 25 hours long, so a find at 00:30 and a check at
	// 23:30 are 24 hours apart and still on the same day.
	f.log("alice", 0, local(2026, 10, 25, 0, 30))
	if !f.capped("alice", local(2026, 10, 25, 23, 30)) {
		t.Fatal("the long day's late check was not capped")
	}
	if f.capped("alice", local(2026, 10, 26, 0, 10)) {
		t.Fatal("the next day was capped")
	}

	// Clocks go forward on 2026-03-29: the day is 23 hours long.
	g := newFixture(t)
	g.log("alice", 0, local(2026, 3, 28, 23, 30))
	if g.capped("alice", local(2026, 3, 29, 0, 30)) {
		t.Fatal("a find before midnight capped the short day")
	}
	g.log("alice", 1, local(2026, 3, 29, 0, 15))
	if !g.capped("alice", local(2026, 3, 29, 23, 50)) {
		t.Fatal("the short day's late check was not capped")
	}
}

func TestPruneRemovesOnlyOldFinds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.log("alice", 0, f.now.Add(-research.FindRetention-time.Minute))
	kept := f.log("alice", 1, f.now.Add(-research.FindRetention+time.Minute))
	bobs := f.log("bob", 2, f.now.Add(-research.FindRetention-time.Hour))
	if err := f.service.Prune(t.Context(), f.now); err != nil {
		t.Fatal(err)
	}
	if finds := f.finds("alice", time.Time{}); len(finds) != 1 || finds[0].ID != kept {
		t.Fatalf("after prune %s, finds = %+v", old, finds)
	}
	if finds := f.finds("bob", time.Time{}); len(finds) != 0 {
		t.Fatalf("bob's old find %s was kept: %+v", bobs, finds)
	}
}

func TestPrincipalsNeverSeeEachOthersResearch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.save("alice", "Alice's notes.", true)
	id := f.log("alice", 0, f.now)
	if notes := f.notes("bob"); notes.Text != "" || notes.Outside {
		t.Fatalf("bob sees %+v", notes)
	}
	if finds := f.finds("bob", time.Time{}); len(finds) != 0 {
		t.Fatalf("bob sees %+v", finds)
	}
	if reacted, err := f.service.React(ctx, "bob", id, research.ReactionNegative, "👎"); err != nil || reacted {
		t.Fatalf("bob reacted to alice's find: %v %v", reacted, err)
	}
	if err := f.service.Forget(ctx, "bob"); err != nil {
		t.Fatal(err)
	}
	if f.notes("alice").Text == "" || len(f.finds("alice", time.Time{})) != 1 {
		t.Fatal("bob's Forget removed alice's research")
	}
}

type noFiles struct{}

func (noFiles) SendFile(context.Context, string, delivery.File) error { return nil }

type noOffers struct{}

func (noOffers) Offer(context.Context, string, int64, int64, string, time.Duration, []approval.Proposal) ([]approval.Record, error) {
	return nil, nil
}

// The research section carries the notes with their marks and the finds with their marks and
// reactions to another database field by field, and restoring it again adds nothing.
func TestExportRestoresNotesAndFindsIntoAnotherDatabase(t *testing.T) {
	t.Parallel()
	source, target := newFixture(t), newFixture(t)
	ctx := t.Context()
	if err := source.service.SaveNotes(ctx, "alice", "Checked the rail operator's refund rules.", true, true); err != nil {
		t.Fatal(err)
	}
	quiet := source.log("alice", 0, local(2026, 11, 20, 10, 0))
	if err := source.service.LogFind(ctx, "alice", research.Find{ID: "00000000000000f1", Text: "A warranty you can still use.", Outside: true, Private: true, SentAt: local(2026, 11, 22, 10, 0)}); err != nil {
		t.Fatal(err)
	}
	disliked := source.log("alice", 1, local(2026, 11, 25, 10, 0))
	if _, err := source.service.React(ctx, "alice", disliked, research.ReactionNegative, "👎"); err != nil {
		t.Fatal(err)
	}
	source.save("bob", "Bob's notes.", false)
	source.log("bob", 2, local(2026, 11, 26, 10, 0))

	keyPath := filepath.Join(t.TempDir(), "export.key")
	build := func(f *fixture) *export.Service {
		service, err := export.NewService(export.Config{KeyPath: keyPath, Now: func() time.Time { return f.now }}, f.store, noFiles{}, noOffers{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Register(research.Exporter()); err != nil {
			t.Fatal(err)
		}
		return service
	}
	file, err := build(source).Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	report, err := build(target).Restore(ctx, "alice", file.Data)
	if err != nil {
		t.Fatal(err)
	}
	if report.Additions() != 4 {
		t.Fatalf("report = %+v, want four additions", report.Sections)
	}
	if want, got := source.notes("alice"), target.notes("alice"); want != got || !got.Outside || !got.Private {
		t.Fatalf("restored notes %+v, want %+v", got, want)
	}
	if want, got := source.finds("alice", time.Time{}), target.finds("alice", time.Time{}); !reflect.DeepEqual(want, got) {
		t.Fatalf("restored finds %+v, want %+v", got, want)
	}
	if got := target.finds("alice", time.Time{}); got[2].ID != quiet || got[0].Reaction != research.ReactionNegative || !got[1].Outside || !got[1].Private || got[2].Private {
		t.Fatalf("restored finds = %+v", got)
	}
	if notes := target.notes("bob"); notes.Text != "" || len(target.finds("bob", time.Time{})) != 0 {
		t.Fatal("bob's research was restored")
	}
	report, err = build(target).Restore(ctx, "alice", file.Data)
	if err != nil || report.Additions() != 0 {
		t.Fatalf("second restore = %+v %v", report.Sections, err)
	}

	// Notes already here are kept rather than replaced.
	other := newFixture(t)
	other.save("alice", "Other notes.", false)
	if _, err := build(other).Restore(ctx, "alice", file.Data); err != nil {
		t.Fatal(err)
	}
	if notes := other.notes("alice"); notes.Text != "Other notes." || notes.Outside {
		t.Fatalf("a restore replaced the notes: %+v", notes)
	}
	if len(other.finds("alice", time.Time{})) != 3 {
		t.Fatal("the finds were not restored beside existing notes")
	}
}

// tamperedFinds stands in for a source store whose finds are rows a file could carry but the
// service would never write: a time with an offset, an unknown reaction, a reaction time without a
// reaction, and an ID that is not a run's.
type tamperedFinds struct{ *sqlite.Store }

func (s tamperedFinds) ExportRows(ctx context.Context, table, principalID string, omit []string) ([]export.Row, error) {
	rows, err := s.Store.ExportRows(ctx, table, principalID, omit)
	if err != nil || table != "research_finds" {
		return rows, err
	}
	row := func(id, sent string) export.Row {
		return export.Row{"id": id, "text": "A refund you can claim.", "outside": int64(0), "private": int64(0), "sent_at": sent,
			"reaction_class": "", "reaction_emoji": "", "reacted_at": nil}
	}
	offset := row("00000000000000a1", "2026-12-01T23:30:00+05:00")
	unknown := row("00000000000000a2", "2026-11-20T09:00:00.000Z")
	unknown["reaction_class"], unknown["reaction_emoji"], unknown["reacted_at"] = "other", "🤔", "2026-11-20T10:00:00.000Z"
	timeOnly := row("00000000000000a3", "2026-11-21T09:00:00.000Z")
	timeOnly["reacted_at"] = "2026-11-21T10:00:00.000Z"
	return []export.Row{offset, unknown, timeOnly, row("ZZZZZZZZZZZZZZZZ", "2026-11-22T09:00:00.000Z")}, nil
}

// A find the service could not have written is skipped on its own, and a time written with an
// offset is restored as the instant it names, so the cap counts it on its local day.
func TestRestoreSkipsUnreadableFindsAndStoresTimesAsTheStoreDoes(t *testing.T) {
	t.Parallel()
	source, target := newFixture(t), newFixture(t)
	ctx := t.Context()
	keyPath := filepath.Join(t.TempDir(), "export.key")
	build := func(store export.Store) *export.Service {
		service, err := export.NewService(export.Config{KeyPath: keyPath, Now: func() time.Time { return source.now }}, store, noFiles{}, noOffers{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Register(research.Exporter()); err != nil {
			t.Fatal(err)
		}
		return service
	}
	file, err := build(tamperedFinds{source.store}).Export(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	report, err := build(target.store).Restore(ctx, "alice", file.Data)
	if err != nil {
		t.Fatal(err)
	}
	section := report.Sections[0]
	if section.Failed || len(section.Added) != 1 || len(section.Skipped) != 3 {
		t.Fatalf("section = %+v, want one added and three skipped", section)
	}
	finds := target.finds("alice", time.Time{})
	if len(finds) != 1 || !finds[0].SentAt.Equal(local(2026, 12, 1, 19, 30)) {
		t.Fatalf("restored finds = %+v", finds)
	}
	if !target.capped("alice", local(2026, 12, 1, 23, 0)) || target.capped("alice", local(2026, 12, 2, 0, 30)) {
		t.Fatal("the restored find was not counted on its own local day")
	}
}
