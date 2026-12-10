package telegram

import (
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

// Turning daily notes on creates their job, turning them off deletes it and keeps the notes, and
// with memory off the buttons do nothing.
func TestDailyNotesSwitchCreatesAndDeletesTheJobAndKeepsTheNotes(t *testing.T) {
	t.Parallel()
	h := newReviewHarness(t)
	id := schedule.DailyNotesJobID("alice")

	page := h.press(10, 101, h.settings, "memory:daily_off")
	if !strings.Contains(page.text, localetest.English(MemoryDailyOffLine)) || !slices.Contains(buttonData(page.keyboard), "memory:daily_on") {
		t.Fatalf("memory page with daily notes off = %+v", page)
	}
	page = h.press(11, 101, h.settings, "memory:daily_on")
	if !strings.Contains(page.text, localetest.English(MemoryDailyOnLine)) || !slices.Contains(buttonData(page.keyboard), "memory:daily_off") {
		t.Fatalf("memory page after turning daily notes on = %+v", page)
	}
	job, found := h.storedJob(id)
	if !found || job.Name != schedule.DailyNotesName || job.Cron != schedule.DailyNotesCron || job.Type != schedule.DailyNotesType ||
		job.Zone != h.scheduler.DefaultZone() || !job.Enabled {
		t.Fatalf("job = %+v, found %v", job, found)
	}
	if runs := h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ?`, id); runs != 0 {
		t.Fatalf("turning daily notes on queued %d runs", runs)
	}

	if saved, err := h.store.SaveDailyNote(h.ctx, "alice", memory.DailyNote{Day: "2026-10-01", Note: "We planned the trip."}); err != nil || !saved {
		t.Fatalf("save note: %v %v", saved, err)
	}
	page = h.press(12, 101, h.settings, "memory:daily_off")
	if !strings.Contains(page.text, localetest.English(MemoryDailyOffLine)) || !slices.Contains(buttonData(page.keyboard), "memory:daily_on") {
		t.Fatalf("memory page after turning daily notes off = %+v", page)
	}
	if _, found := h.storedJob(id); found {
		t.Fatal("turning daily notes off kept the job")
	}
	notes, err := h.store.ListDailyNotes(h.ctx, "alice", "2026-10-01", "2026-10-01")
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes after turning daily notes off = %+v %v", notes, err)
	}

	h.press(13, 101, h.settings, "memory:off")
	page = h.press(14, 101, h.settings, "memory:daily_on")
	if strings.Contains(page.text, "Daily notes") || slices.Contains(buttonData(page.keyboard), "memory:daily_off") {
		t.Fatalf("memory page with memory off = %+v", page)
	}
	if _, found := h.storedJob(id); found {
		t.Fatal("daily notes turned on while memory was off")
	}
}

// Turning daily notes on again after the job was paused in /jobs creates it anew, so the run covers
// nothing said while it was paused.
func TestDailyNotesTurnedOnAfterAPauseStartFresh(t *testing.T) {
	t.Parallel()
	h := newReviewHarness(t)
	id := schedule.DailyNotesJobID("alice")

	h.press(10, 101, h.settings, "memory:daily_on")
	first, found := h.storedJob(id)
	if !found || !first.Enabled {
		t.Fatalf("job = %+v, found %v", first, found)
	}
	if changed, err := h.scheduler.SetEnabled(h.ctx, "alice", id, false); err != nil || !changed {
		t.Fatalf("pause = %v %v", changed, err)
	}
	h.clock.Set(t, "2026-10-05T08:00:00+02:00")

	page := h.press(11, 101, h.settings, "memory:daily_on")
	if !strings.Contains(page.text, localetest.English(MemoryDailyOnLine)) {
		t.Fatalf("memory page after turning daily notes on again = %+v", page)
	}
	job, found := h.storedJob(id)
	if !found || !job.Enabled || !job.CreatedAt.Equal(h.clock.Now()) || !job.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("job = %+v, found %v; want it created again at %v", job, found, h.clock.Now())
	}
}

// A user who holds only daily notes still reaches Forget everything in /memory, and it deletes
// them.
func TestMemoryWithOnlyDailyNotesOffersForgetEverything(t *testing.T) {
	t.Parallel()
	h := newMemoryHarness(t, newControlledRuntime())
	if saved, err := h.store.SaveDailyNote(h.ctx, "alice", memory.DailyNote{Day: "2026-10-01", Note: "We planned the trip."}); err != nil || !saved {
		t.Fatalf("save note: %v %v", saved, err)
	}

	h.push(textUpdate(1, 101, "/memory"))
	list := h.nextMessage()
	if list.text != localetest.English(MemoryOnlyNotesReply) || !slices.Equal(buttonData(list.keyboard), []string{"mem:ask:1"}) {
		t.Fatalf("/memory with only daily notes = %+v", list)
	}
	h.push(callbackUpdate(2, 101, settingsMessageID(1), "mem:ask:1"))
	h.wantAnswer(2)
	ask := h.nextEdit()
	if ask.text != localetest.English(memoryForgetNotesQuestion) || !slices.Equal(buttonData(ask.keyboard), []string{"mem:clear:1", "mem:back:1"}) {
		t.Fatalf("confirmation = %+v", ask)
	}
	h.push(callbackUpdate(3, 101, settingsMessageID(1), "mem:clear:1"))
	h.wantAnswer(3)
	if cleared := h.nextEdit(); cleared.text != localetest.English(NoMemoryReply) || len(cleared.keyboard) != 0 {
		t.Fatalf("after clearing = %+v", cleared)
	}
	h.wantMessage(101, localetest.English(MemoryClearedNote))
	if notes, err := h.store.ListDailyNotes(h.ctx, "alice", "2000-01-01", "2099-12-31"); err != nil || len(notes) != 0 {
		t.Fatalf("notes after Forget everything = %+v %v", notes, err)
	}
}
