package watch_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

type fakeCalendar struct {
	mu     sync.Mutex
	events map[string][]watch.CalendarEvent
	down   bool
	reads  []string
}

func (f *fakeCalendar) EventsOn(_ context.Context, principalID string, day time.Time) ([]watch.CalendarEvent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, principalID+" "+day.Format(time.DateOnly)+" "+day.Location().String())
	if f.down {
		return nil, watch.ErrCalendarUnreadable
	}
	return slices.Clone(f.events[principalID+" "+day.Format(time.DateOnly)]), nil
}

// All-day events, which have no start.
func (f *fakeCalendar) put(principalID, date string, titles ...string) {
	events := make([]watch.CalendarEvent, 0, len(titles))
	for _, title := range titles {
		events = append(events, watch.CalendarEvent{Title: title})
	}
	f.putEvents(principalID, date, events...)
}

func (f *fakeCalendar) putEvents(principalID, date string, events ...watch.CalendarEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events[principalID+" "+date] = events
}

func (f *fakeCalendar) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeCalendar) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	reads := f.reads
	f.reads = nil
	return reads
}

type calendarEngine struct {
	*languageWatch
	calendar *fakeCalendar
	home     *homeFake
}

func newCalendarEngine(t *testing.T) *calendarEngine {
	t.Helper()
	l := newLanguageWatch(t)
	c := &calendarEngine{languageWatch: l, calendar: &fakeCalendar{events: map[string][]watch.CalendarEvent{}}, home: &homeFake{}}
	l.travel = &fakeTravel{}
	service, err := watch.NewService(watch.Config{Zone: "Europe/Amsterdam", Now: l.clock.Now, Travel: l.travel, Calendar: c.calendar}, l.store, l.store, l.sender, l.proposer, slog.New(slog.NewTextHandler(l.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Register(watch.KindDeparture, l.evaluator); err != nil {
		t.Fatal(err)
	}
	if err := service.Register(watch.KindHome, c.home); err != nil {
		t.Fatal(err)
	}
	l.service, l.engine.service = service, service
	c.home.set(doorClosed, nil)
	return c
}

func classSpec(title string) watch.Spec {
	spec := departureSpec()
	spec.CalendarTitle = title
	return spec
}

func (c *calendarEngine) wantReads(want ...string) {
	c.t.Helper()
	if reads := c.calendar.take(); !slices.Equal(reads, want) {
		c.t.Fatalf("calendar reads = %v, want %v", reads, want)
	}
}

func (c *calendarEngine) refused(principalID, tool, arguments string) string {
	c.t.Helper()
	c.proposer.mu.Lock()
	before := len(c.proposer.proposals)
	c.proposer.mu.Unlock()
	result, err := c.service.Execute(c.ctx, principalID, tools.Call{Name: tool, Arguments: json.RawMessage(arguments)})
	if err != nil || !result.IsError {
		c.t.Fatalf("%s %s = %+v %v, want a refusal", tool, arguments, result, err)
	}
	c.proposer.mu.Lock()
	defer c.proposer.mu.Unlock()
	if len(c.proposer.proposals) != before {
		c.t.Fatalf("%s %s was refused but still proposed", tool, arguments)
	}
	return result.Text
}

func (c *calendarEngine) title(id string) string {
	c.t.Helper()
	stored, found, err := c.store.LoadWatch(c.ctx, "alice", id)
	if err != nil || !found {
		c.t.Fatalf("load watch: %v %v", found, err)
	}
	return stored.CalendarTitle
}

func TestCalendarWatchesShareOneReadPerUserAndDay(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.create("alice", watchID, classSpec("weekly class"))
	c.create("alice", "0000000000000002", classSpec("choir"))
	c.create("bob", "0000000000000003", classSpec("weekly class"))
	c.calendar.put("alice", "2026-09-28", "Weekly class")
	c.evaluator.set(late, nil)

	c.at("2026-09-28 06:15")
	if sent := c.wantSent(1, "It is 8 minutes late."); sent[0].watchID != watchID || strings.Contains(sent[0].text, "calendar") {
		t.Fatalf("alert = %+v, want alice's class watch without a word about the calendar", sent[0])
	}
	alice, bob := "alice 2026-09-28 Europe/Amsterdam", "bob 2026-09-28 Europe/Amsterdam"
	reads := c.calendar.take()
	slices.Sort(reads)
	if !slices.Equal(reads, []string{alice, bob}) {
		t.Fatalf("calendar reads = %v, want one for each user", reads)
	}

	c.at("2026-09-28 06:19")
	c.wantReads()
	c.at("2026-09-28 06:20")
	reads = c.calendar.take()
	slices.Sort(reads)
	if !slices.Equal(reads, []string{alice, bob}) {
		t.Fatalf("calendar reads after five minutes = %v, want one for each user", reads)
	}
	c.wantSent(0)
}

func TestCalendarIsReadOnlyForADueWatchWithTheField(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	travel := c.travel.(*fakeTravel)
	c.create("alice", watchID, departureSpec())
	c.at("2026-09-28 06:15")
	if calls, _ := c.evaluator.counts(); calls != 1 {
		t.Fatalf("checks of the watch without the field = %d", calls)
	}
	c.wantReads()

	if _, err := c.service.SetEnabled(c.ctx, "alice", watchID, false); err != nil {
		t.Fatal(err)
	}
	now := c.clock.Now()
	flagged := watch.Watch{ID: "0000000000000002", PrincipalID: "alice", Spec: classSpec("weekly class"), Enabled: true, TravelPause: true, CreatedAt: now, UpdatedAt: now}
	if created, err := c.store.CreateWatch(c.ctx, flagged, watch.MaximumWatchesPerPrincipal); err != nil || !created {
		t.Fatalf("create watch: %v %v", created, err)
	}
	c.at("2026-09-28 05:00")
	c.at("2026-09-28 08:00")
	c.at("2026-10-03 06:15")
	travel.set(true)
	c.at("2026-09-29 06:15")
	travel.set(false)
	if _, err := c.service.SetEnabled(c.ctx, "alice", flagged.ID, false); err != nil {
		t.Fatal(err)
	}
	c.at("2026-09-29 06:20")
	c.wantReads()

	if _, err := c.service.SetEnabled(c.ctx, "alice", flagged.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.service.Mute(c.ctx, "alice", flagged.ID); err != nil {
		t.Fatal(err)
	}
	c.at("2026-09-29 06:25")
	c.wantReads()
	c.at("2026-09-30 06:15")
	c.wantReads("alice 2026-09-30 Europe/Amsterdam")
}

func TestCalendarEventRemovedOrAddedDuringTheWindow(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.create("alice", watchID, classSpec("weekly class"))
	c.calendar.put("alice", "2026-09-28", "Weekly class")
	c.evaluator.set(late, nil)
	c.at("2026-09-28 06:15")
	c.wantSent(1, "It is 8 minutes late.")

	c.calendar.put("alice", "2026-09-28")
	c.evaluator.set(onTime, nil)
	before, _ := c.evaluator.counts()
	for _, at := range []string{"06:20", "06:25", "07:30", "07:42"} {
		c.at("2026-09-28 " + at)
	}
	if after, _ := c.evaluator.counts(); after != before {
		t.Fatalf("checked %d times after the event was removed", after-before)
	}
	c.wantSent(0)

	c.evaluator.set(cancelled, nil)
	c.at("2026-09-29 06:15")
	c.wantSent(0)
	c.calendar.put("alice", "2026-09-29", "Weekly class")
	c.at("2026-09-29 06:20")
	c.wantSent(1, "It is cancelled.")
}

func TestCalendarTitleMatchesAnyPartWhateverTheCase(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.calendar.put("alice", "2026-09-28", "Weekly CLASS in the hall", "Занятие в Клубе", " Evening   choir\tpractice ")
	c.evaluator.set(late, nil)
	matching := map[string]string{
		"0000000000000001": "weekly class", "0000000000000002": "Class In", "0000000000000003": "занятие", "0000000000000004": "КЛУБЕ",
		"0000000000000007": "evening choir practice",
	}
	for id, title := range matching {
		c.create("alice", id, classSpec(title))
	}
	c.create("alice", "0000000000000005", classSpec("classes"))
	c.create("alice", "0000000000000006", classSpec("хор"))

	c.at("2026-09-28 06:15")
	sent := byWatch(c.wantSent(len(matching)))
	for id, title := range matching {
		if sent[id] == "" {
			t.Errorf("the watch for %q did not alert", title)
		}
	}
}

func TestUnreadableCalendarNeverHidesAChange(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.create("alice", watchID, classSpec("weekly class"))
	c.calendar.setDown(true)
	c.evaluator.set(cancelled, nil)
	c.at("2026-09-28 06:15")
	if text := c.wantSent(1)[0].text; !strings.Contains(text, "It is cancelled.") || !strings.Contains(text, "calendar could not be read") {
		t.Fatalf("alert without a readable calendar = %q", text)
	}

	c.calendar.setDown(false)
	c.calendar.put("alice", "2026-09-29", "Weekly class")
	c.evaluator.set(onTime, nil)
	c.at("2026-09-29 06:15")
	c.calendar.setDown(true)
	c.evaluator.set(cancelled, nil)
	c.at("2026-09-29 06:20")
	if alert := c.wantSent(1, "It is cancelled.")[0]; strings.Contains(alert.text, "calendar") {
		t.Fatalf("alert on the day's last answer = %+v", alert)
	}
}

func TestFailedCalendarReadIsRetriedAndKeepsTheLastAnswer(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	spec := homeSpec("00:00", "24:00")
	spec.CalendarTitle = "weekly class"
	c.create("alice", watchID, spec)
	read := "alice 2026-09-28 Europe/Amsterdam"

	c.calendar.setDown(true)
	c.at("2026-09-28 10:00")
	c.at("2026-09-28 10:01")
	c.wantReads(read)
	c.at("2026-09-28 10:02")
	c.wantReads(read)
	c.calendar.setDown(false)
	c.at("2026-09-28 10:03")
	c.wantReads()
	if calls := c.home.calls(); calls != 4 {
		t.Fatalf("checks while the calendar was never read = %d, want every one", calls)
	}

	c.at("2026-09-28 10:04")
	c.wantReads(read)
	c.calendar.setDown(true)
	c.home.set(doorOpen, nil)
	c.at("2026-09-28 10:09")
	c.wantReads(read)
	c.at("2026-09-28 10:10")
	c.wantReads()
	c.at("2026-09-28 10:11")
	c.wantReads(read)
	if calls := c.home.calls(); calls != 4 {
		t.Fatalf("checks after a read without the event = %d, want none more", calls-4)
	}
	c.wantSent(0)
}

func TestCalendarDayTurnsAtMidnightInTheWatchZone(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	spec := homeSpec("00:00", "24:00")
	spec.Zone, spec.CalendarTitle = "America/New_York", "weekly class"
	c.create("alice", watchID, spec)
	c.calendar.put("alice", "2026-09-27", "Weekly class")

	c.at("2026-09-28 05:59")
	if calls := c.home.calls(); calls != 1 {
		t.Fatalf("checks on the day of the event = %d", calls)
	}
	c.at("2026-09-28 06:00")
	if calls := c.home.calls(); calls != 1 {
		t.Fatalf("the watch was checked on the day after the event")
	}
	c.wantReads("alice 2026-09-27 America/New_York", "alice 2026-09-28 America/New_York")
}

// In this zone clocks go forward at midnight, so 6 September 2026 starts at 01:00.
func TestCalendarDayThatHasNoMidnight(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	spec := homeSpec("00:00", "24:00")
	spec.Zone, spec.CalendarTitle = "America/Santiago", "weekly class"
	c.create("alice", watchID, spec)
	c.calendar.put("alice", "2026-09-06", "Weekly class")

	c.at("2026-09-06 18:00")
	if calls := c.home.calls(); calls != 1 {
		t.Fatalf("checks on the day of the event = %d, want 1; calendar reads %v", calls, c.calendar.take())
	}
}

const classWatchNew = `{"kind":"departure","mode":"train","from":"Utrecht","to":"Zwolle","departure":"07:42","days":["mon"],"calendar_title":"Weekly class"}`

func TestCalendarTitleIsShownWhereverTheWatchIs(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.call(c.ctx, "watch_propose", classWatchNew)
	proposal := c.lastProposal()
	if !strings.Contains(proposal.Summary, "Only on days with a calendar event titled: Weekly class") {
		t.Fatalf("summary = %q", proposal.Summary)
	}
	if outcome := c.confirm(c.ctx, watchID, proposal); !strings.Contains(outcome.Text, "First check: Mon ") || !strings.Contains(outcome.Text, "only if the calendar has the event") {
		t.Fatalf("outcome = %q", outcome.Text)
	}
	stored, _, err := c.store.LoadWatch(c.ctx, "alice", watchID)
	if err != nil {
		t.Fatal(err)
	}
	section := watch.NewPromptSection(c.store, slog.New(slog.DiscardHandler)).PromptSection(c.ctx, "alice")
	for where, text := range map[string]string{
		"/jobs": c.service.DescribeState(c.ctx, stored), "watch_list": c.call(c.ctx, "watch_list", `{}`).Text, "the prompt": section,
	} {
		if !strings.Contains(text, "Weekly class") || !strings.Contains(text, "calendar event") {
			t.Errorf("%s = %q, want the calendar event named", where, text)
		}
	}
	c.wantReads("alice 2026-09-28 Europe/Amsterdam")

	c.call(c.russian, "watch_propose", strings.Replace(classWatchNew, "Weekly class", "Занятие", 1))
	proposal = c.lastProposal()
	languageWatchWantRussian(t, proposal.Summary, "в календаре есть событие", "Занятие")
	languageWatchWantRussian(t, c.confirm(c.russian, "0000000000000002", proposal).UserText, "есть событие в календаре")
	if stored, _, err = c.store.LoadWatch(c.ctx, "alice", "0000000000000002"); err != nil {
		t.Fatal(err)
	}
	languageWatchWantRussian(t, c.service.DescribeState(c.russian, stored), "Занятие", "в календаре")
	if plain := c.service.DescribeState(locale.With(c.ctx, locale.English), watch.Watch{Spec: departureSpec(), Enabled: true}); strings.Contains(plain, "calendar") {
		t.Fatalf("state of a watch without the field = %q", plain)
	}
}

func TestWatchUpdateAddsKeepsChangesAndRemovesTheCalendarTitle(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.create("alice", watchID, departureSpec())
	minute := 0
	apply := func(fields, want string) approval.Outcome {
		t.Helper()
		minute++
		c.clock.Set(t, "2026-09-28 05:"+time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC).Format("04"))
		c.call(c.ctx, "watch_update", `{"watch_id":"`+watchID+`",`+fields+`}`)
		proposal := c.lastProposal()
		if named := strings.Contains(proposal.Summary, "calendar event"); named != (want != "") || !strings.Contains(proposal.Summary, want) {
			t.Fatalf("summary of %s = %q, want the event %q", fields, proposal.Summary, want)
		}
		outcome := c.confirm(c.ctx, "00000000000000c1", proposal)
		if got := c.title(watchID); got != want {
			t.Fatalf("after %s the title is %q, want %q", fields, got, want)
		}
		return outcome
	}
	undo := func(outcome approval.Outcome, want string) {
		t.Helper()
		if _, err := c.service.Undo(c.ctx, approval.Record{PrincipalID: "alice", Tool: "watch_update"}, outcome.Undo); err != nil {
			t.Fatal(err)
		}
		if got := c.title(watchID); got != want {
			t.Fatalf("after Undo the title is %q, want %q", got, want)
		}
	}

	undo(apply(`"calendar_title":"Weekly class"`, "Weekly class"), "")
	apply(`"calendar_title":"Weekly class"`, "Weekly class")
	apply(`"departure":"07:50"`, "Weekly class")
	apply(`"departure":"07:52","calendar_title":"","any_calendar_day":false`, "Weekly class")
	undo(apply(`"calendar_title":"Choir"`, "Choir"), "Weekly class")
	undo(apply(`"any_calendar_day":true`, ""), "Weekly class")
	apply(`"any_calendar_day":true`, "")
}

func TestCalendarTitleNeedsAReadableCalendarOnlyWhenItIsSet(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.create("alice", watchID, classSpec("Weekly class"))
	c.create("alice", "0000000000000002", departureSpec())
	c.calendar.setDown(true)

	for tool, arguments := range map[string]string{
		"watch_propose": classWatchNew,
		"watch_update":  `{"watch_id":"0000000000000002","calendar_title":"Weekly class"}`,
	} {
		if text := c.refused("alice", tool, arguments); !strings.Contains(text, "calendar cannot be read") {
			t.Fatalf("%s without a readable calendar = %q", tool, text)
		}
	}
	c.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","calendar_title":"Choir"}`)
	c.call(c.ctx, "watch_update", `{"watch_id":"`+watchID+`","departure":"07:50"}`)
	c.confirm(c.ctx, "00000000000000c1", c.lastProposal())
	if got := c.title(watchID); got != "Weekly class" {
		t.Fatalf("title after an edit without a readable calendar = %q", got)
	}
	c.call(c.ctx, "watch_update", `{"watch_id":"`+watchID+`","any_calendar_day":true}`)

	c.calendar.setDown(false)
	c.call(c.ctx, "watch_propose", classWatchNew)

	bare := newLanguageWatch(t)
	result, err := bare.service.Execute(bare.ctx, "alice", tools.Call{Name: "watch_propose", Arguments: json.RawMessage(classWatchNew)})
	if err != nil || !result.IsError || !strings.Contains(result.Text, "calendar cannot be read") {
		t.Fatalf("watch_propose where no calendar exists = %+v %v", result, err)
	}
}

func TestSettingTheCalendarTitleReadsTheCalendarThen(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	read := "alice 2026-09-28 Europe/Amsterdam"
	c.create("alice", watchID, departureSpec())
	c.call(c.ctx, "watch_propose", classWatchNew)
	c.wantReads(read)

	c.calendar.setDown(true)
	c.clock.Set(t, "2026-09-28 05:04")
	c.call(c.ctx, "watch_propose", classWatchNew)
	c.wantReads()

	c.clock.Set(t, "2026-09-28 05:05")
	c.refused("alice", "watch_propose", classWatchNew)
	c.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","calendar_title":"Weekly class"}`)
	c.wantReads(read, read)

	c.calendar.setDown(false)
	c.call(c.ctx, "watch_update", `{"watch_id":"`+watchID+`","calendar_title":"Weekly class"}`)
	c.wantReads(read)
}

func TestCalendarTitleLength(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	arguments := func(title string) string { return strings.Replace(classWatchNew, "Weekly class", title, 1) }
	for _, title := range []string{"a", strings.Repeat("я", 81)} {
		if text := c.refused("alice", "watch_propose", arguments(title)); !strings.Contains(text, "calendar_title") {
			t.Fatalf("a title of %d characters = %q", len([]rune(title)), text)
		}
	}
	for _, title := range []string{"PE", strings.Repeat("я", 80)} {
		c.call(c.ctx, "watch_propose", arguments(title))
	}
}

func TestJobConditionTakesNoCalendarTitle(t *testing.T) {
	e := newWeatherEngine(t)
	prepared, _, err := e.service.PrepareCondition(e.ctx, "alice", json.RawMessage(`{"kind":"weather","name":"Exampletown"}`), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.service.ValidateCondition(prepared, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.service.PrepareCondition(e.ctx, "alice", json.RawMessage(`{"kind":"weather","name":"Exampletown","calendar_title":"Weekly class"}`), false); err == nil || !strings.Contains(err.Error(), "calendar_title") {
		t.Fatalf("a condition with calendar_title = %v", err)
	}
	var spec watch.Spec
	if err := json.Unmarshal(prepared, &spec); err != nil {
		t.Fatal(err)
	}
	spec.CalendarTitle = "Weekly class"
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.service.ValidateCondition(raw, false); err == nil {
		t.Fatal("a stored condition with a calendar title was accepted")
	}
}

func TestCalendarEventTitlesAreNeitherStoredNorLogged(t *testing.T) {
	t.Parallel()
	c := newCalendarEngine(t)
	c.create("alice", watchID, classSpec("weekly class"))
	c.calendar.put("alice", "2026-09-28", "Weekly class with Robin", "Private appointment")
	c.evaluator.set(late, nil)
	c.at("2026-09-28 06:15")
	c.wantSent(1)
	c.calendar.setDown(true)
	c.at("2026-09-28 06:20")

	kept := c.logs.String()
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(c.path + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		kept += string(data)
	}
	if !strings.Contains(kept, "weekly class") {
		t.Fatal("the watch's own words were not found where it is stored")
	}
	for _, title := range []string{"with Robin", "Private appointment"} {
		if strings.Contains(kept, title) {
			t.Errorf("the event title %q was stored or logged", title)
		}
	}
}
