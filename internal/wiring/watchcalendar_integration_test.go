package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connectors/calendar"
	"github.com/vladar107/home-ai-assistant/internal/connectors/google"
	"github.com/vladar107/home-ai-assistant/internal/connectors/ns"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/testutil/calendarsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/nssim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/simkit"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const (
	aliceHome = "alice@home.example"
	aliceWork = "alice@work.example"
	bobHome   = "bob@home.example"
)

// Each account's access token is its address.
type calendarGrants map[string][]string

func (g calendarGrants) Accounts(_ context.Context, principalID string, _ google.Product) ([]google.Account, error) {
	var accounts []google.Account
	for _, address := range g[principalID] {
		accounts = append(accounts, google.Account{ID: address, Address: address})
	}
	return accounts, nil
}

func (g calendarGrants) AccessToken(_ context.Context, principalID, accountID string, _ google.Product, _ bool) (string, error) {
	if !slices.Contains(g[principalID], accountID) {
		return "", google.ErrNotConnected
	}
	return accountID, nil
}

type breakableTransport struct {
	base   http.RoundTripper
	broken atomic.Bool
}

func (b *breakableTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if b.broken.Load() {
		return nil, errors.New("the calendar service is unreachable")
	}
	return b.base.RoundTrip(request)
}

type watchCalendarFixture struct {
	t         *testing.T
	sim       *calendarsim.Simulator
	transport *breakableTransport
	calendar  watchCalendar
}

func newWatchCalendarFixture(t *testing.T) *watchCalendarFixture {
	t.Helper()
	f := &watchCalendarFixture{t: t}
	f.sim = calendarsim.New(t, func(token string) (string, bool) { return token, true })
	for _, account := range []string{aliceHome, aliceWork, bobHome} {
		f.sim.AddCalendar(account, calendarsim.Calendar{ID: "primary", Primary: true, ListsCancelled: true})
	}
	f.transport = &breakableTransport{base: f.sim.Client().Transport}
	service, err := calendar.NewService(calendar.Config{Location: time.UTC, APIBaseURL: f.sim.APIBaseURL(), HTTPClient: &http.Client{Transport: f.transport}},
		calendarGrants{"alice": {aliceHome, aliceWork}, "bob": {bobHome}}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f.calendar = watchCalendar{a: &Assembly{tripState: &tripScanState{calendar: service}}}
	return f
}

func titlesOf(events []watch.CalendarEvent) []string {
	titles := make([]string, 0, len(events))
	for _, event := range events {
		titles = append(titles, event.Title)
	}
	return titles
}

// All-day events have no start.
func TestWatchCalendarPicksTheEventsOfADay(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"Europe/Amsterdam", "America/New_York"} {
		t.Run(zone, func(t *testing.T) {
			t.Parallel()
			location, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			f := newWatchCalendarFixture(t)
			f.sim.AddCalendar(aliceHome, calendarsim.Calendar{ID: "shared"})
			f.sim.AddCalendar(aliceHome, calendarsim.Calendar{ID: "hidden", Hidden: true})
			at := func(day, hour, minute int) time.Time { return time.Date(2026, 10, day, hour, minute, 0, 0, location) }
			add := func(account, calendarID, title string, start, end time.Time, change func(*calendarsim.Event)) {
				event := calendarsim.Event{ID: title, Summary: title, Start: start, End: end}
				if change != nil {
					change(&event)
				}
				f.sim.AddEvents(account, calendarID, event)
			}
			// The last day is inclusive.
			allDay := func(title string, first, last int) {
				add(aliceHome, "primary", title, time.Date(2026, 10, first, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, last+1, 0, 0, 0, 0, time.UTC),
					func(event *calendarsim.Event) { event.AllDay = true })
			}
			answered := func(self bool) func(*calendarsim.Event) {
				return func(event *calendarsim.Event) {
					event.Attendees = []calendarsim.Attendee{
						{Email: aliceHome, Self: true, Response: map[bool]string{true: "declined", false: "accepted"}[self]},
						{Email: "robin@example.com", Response: map[bool]string{true: "accepted", false: "declined"}[self]},
					}
				}
			}

			add(aliceHome, "primary", "at midnight", at(5, 0, 0), at(5, 1, 0), nil)
			add(aliceHome, "primary", "evening", at(5, 19, 0), at(5, 20, 0), nil)
			add(aliceHome, "primary", "runs past midnight", at(5, 23, 30), at(6, 1, 0), nil)
			add(aliceHome, "primary", "declined by another guest", at(5, 12, 0), at(5, 13, 0), answered(false))
			add(aliceHome, "shared", "in another calendar", at(5, 14, 0), at(5, 15, 0), nil)
			add(aliceWork, "primary", "in another account", at(5, 15, 0), at(5, 16, 0), nil)
			allDay("all day", 5, 5)
			allDay("all day in the middle", 4, 6)
			allDay("last of the days", 3, 5)

			add(aliceHome, "primary", "previous evening", at(4, 23, 0), at(5, 2, 0), nil)
			add(aliceHome, "primary", "next midnight", at(6, 0, 0), at(6, 1, 0), nil)
			add(aliceHome, "primary", "declined by the user", at(5, 12, 0), at(5, 13, 0), answered(true))
			add(aliceHome, "primary", "cancelled", at(5, 12, 0), at(5, 13, 0), func(event *calendarsim.Event) { event.Cancelled = true })
			add(aliceHome, "hidden", "in a hidden calendar", at(5, 12, 0), at(5, 13, 0), nil)
			allDay("all day before", 4, 4)
			allDay("all day after", 6, 6)
			add(bobHome, "primary", "of another user", at(5, 12, 0), at(5, 13, 0), nil)

			events, err := f.calendar.EventsOn(t.Context(), "alice", at(5, 12, 0))
			if err != nil {
				t.Fatal(err)
			}
			titles := titlesOf(events)
			slices.Sort(titles)
			want := []string{"all day", "all day in the middle", "at midnight", "declined by another guest", "evening", "in another account", "in another calendar", "last of the days", "runs past midnight"}
			if !slices.Equal(titles, want) {
				t.Fatalf("titles = %q\nwant     %q", titles, want)
			}
			starts := map[string]time.Time{
				"at midnight": at(5, 0, 0), "evening": at(5, 19, 0), "runs past midnight": at(5, 23, 30), "declined by another guest": at(5, 12, 0),
				"in another calendar": at(5, 14, 0), "in another account": at(5, 15, 0),
			}
			for _, event := range events {
				if !event.Start.Equal(starts[event.Title]) {
					t.Errorf("%q starts at %v, want %v", event.Title, event.Start, starts[event.Title])
				}
			}
		})
	}
}

func TestWatchCalendarOnDaysTheClocksChange(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, zone, day            string
		before, first, last, after string
	}{
		{"no midnight", "America/Santiago", "2026-09-06", "2026-09-05T23:59:00-04:00", "2026-09-06T01:00:00-03:00", "2026-09-06T23:59:00-03:00", "2026-09-07T00:00:00-03:00"},
		{"25 hours", "Europe/Amsterdam", "2026-10-25", "2026-10-24T23:59:00+02:00", "2026-10-25T00:00:00+02:00", "2026-10-25T23:59:00+01:00", "2026-10-26T00:00:00+01:00"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newWatchCalendarFixture(t)
			for title, value := range map[string]string{"before": test.before, "first": test.first, "last": test.last, "after": test.after} {
				start, err := time.Parse(time.RFC3339, value)
				if err != nil {
					t.Fatal(err)
				}
				f.sim.AddEvents(aliceHome, "primary", calendarsim.Event{ID: title, Summary: title, Start: start, End: start.Add(time.Hour)})
			}
			location, err := time.LoadLocation(test.zone)
			if err != nil {
				t.Fatal(err)
			}
			noon, err := time.ParseInLocation("2006-01-02 15", test.day+" 12", location)
			if err != nil {
				t.Fatal(err)
			}
			events, err := f.calendar.EventsOn(t.Context(), "alice", noon)
			if titles := titlesOf(events); err != nil || !slices.Equal(titles, []string{"first", "last"}) {
				t.Fatalf("titles = %q %v", titles, err)
			}
		})
	}
}

func TestWatchCalendarRefusesAnIncompleteRead(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	f := newWatchCalendarFixture(t)
	if events, err := f.calendar.EventsOn(t.Context(), "alice", day); err != nil || len(events) != 0 {
		t.Fatalf("an empty day = %+v %v", events, err)
	}
	if _, err := f.calendar.EventsOn(t.Context(), "carol", day); !errors.Is(err, watch.ErrCalendarUnreadable) {
		t.Fatalf("a user without a calendar account = %v", err)
	}
	if _, err := (watchCalendar{a: &Assembly{tripState: &tripScanState{}}}).EventsOn(t.Context(), "alice", day); !errors.Is(err, watch.ErrCalendarUnreadable) {
		t.Fatalf("without the calendar connector = %v", err)
	}

	f.sim.AddEvents(aliceHome, "primary", calendarsim.Event{ID: "e1", Summary: "Weekly class", Start: day.Add(7 * time.Hour), End: day.Add(8 * time.Hour)})
	f.sim.AddCalendar(aliceWork, calendarsim.Calendar{ID: "withdrawn", Forbidden: true})
	if events, err := f.calendar.EventsOn(t.Context(), "alice", day); err == nil {
		t.Fatalf("a read with one calendar refused = %+v, want an error", events)
	}
}

const classTrains = `{
  "stations": [{"code": "EXA", "name": "Example Station"}, {"code": "SAM", "name": "Sample Station"}],
  "trips": [
    {"from": "EXA", "to": "SAM", "trip": {"status": "CANCELLED", "transfers": 0, "legs": [{"name": "IC 1100", "cancelled": true, "travelType": "PUBLIC_TRANSIT", "direction": "Sample Station",
      "product": {"categoryCode": "IC", "number": "1100", "longCategoryName": "Intercity"},
      "origin": {"name": "Example Station", "stationCode": "EXA", "plannedDateTime": "2026-10-05T18:10:00+0200", "plannedTrack": "4"},
      "destination": {"name": "Sample Station", "stationCode": "SAM", "plannedDateTime": "2026-10-05T18:34:00+0200"}}]}},
    {"from": "EXA", "to": "SAM", "trip": {"status": "CANCELLED", "transfers": 0, "legs": [{"name": "IC 1100", "cancelled": true, "travelType": "PUBLIC_TRANSIT", "direction": "Sample Station",
      "product": {"categoryCode": "IC", "number": "1100", "longCategoryName": "Intercity"},
      "origin": {"name": "Example Station", "stationCode": "EXA", "plannedDateTime": "2026-10-12T18:10:00+0200", "plannedTrack": "4"},
      "destination": {"name": "Sample Station", "stationCode": "SAM", "plannedDateTime": "2026-10-12T18:34:00+0200"}}]}}
  ],
  "departures": [], "disruptions": [], "ovfiets": []
}`

type keptAlerts struct{ texts []string }

func (k *keptAlerts) SendAlert(_ context.Context, _ int64, _, text string) (int64, int64, error) {
	k.texts = append(k.texts, text)
	return int64(len(k.texts)), 0, nil
}

type classWatchFixture struct {
	*watchCalendarFixture
	location *time.Location
	now      time.Time
	requests atomic.Int64
	alerts   *keptAlerts
	store    *sqlite.Store
	service  *watch.Service
}

// Alice watches the 18:10 train on Mondays, cancelled on both 5 and 12 October 2026.
func newClassWatchFixture(t *testing.T) *classWatchFixture {
	t.Helper()
	location, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	f := &classWatchFixture{watchCalendarFixture: newWatchCalendarFixture(t), location: location, alerts: &keptAlerts{}}
	f.now = time.Date(2026, 10, 4, 12, 0, 0, 0, location)
	clock := func() time.Time { return f.now }
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "state", "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}

	f.store = store
	timetable := nssim.New(t, json.RawMessage(classTrains))
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		request, err := http.NewRequestWithContext(r.Context(), r.Method, timetable.URL()+r.URL.RequestURI(), nil)
		if err != nil {
			t.Error(err)
			return
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Error(err)
			return
		}
		defer response.Body.Close()
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	t.Cleanup(counted.Close)
	logger := slog.New(slog.DiscardHandler)
	trains, err := ns.NewService(ns.Config{APIKey: "test-key", BaseURL: counted.URL + nssim.APIPrefix, Now: clock}, simkit.AlwaysOn{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	departures, err := watch.NewDepartureEvaluator(trains, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.service, err = watch.NewService(watch.Config{Zone: "Europe/Amsterdam", Now: clock, Calendar: f.calendar}, store, store, f.alerts, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.service.Register(watch.KindDeparture, departures); err != nil {
		t.Fatal(err)
	}
	created, err := store.CreateWatch(t.Context(), watch.Watch{ID: "0000000000000001", PrincipalID: "alice", Enabled: true, CreatedAt: f.now, UpdatedAt: f.now, Spec: watch.Spec{
		Kind: watch.KindDeparture, Target: watch.Target{Mode: watch.ModeTrain, From: "Example Station", To: "Sample Station"},
		Triggers: []string{watch.TriggerCancelled}, Days: []string{"mon"}, Start: "17:00", End: "18:10", Zone: "Europe/Amsterdam", CalendarTitle: "weekly class",
	}}, watch.MaximumWatchesPerPrincipal)
	if err != nil || !created {
		t.Fatalf("create watch: %v %v", created, err)
	}
	return f
}

func (f *classWatchFixture) at(day, hour, minute int) {
	f.now = time.Date(2026, 10, day, hour, minute, 0, 0, f.location)
	f.service.Cycle(f.t.Context())
}

func (f *classWatchFixture) class(day int) calendarsim.Event {
	start := time.Date(2026, 10, day, 19, 0, 0, 0, f.location)
	return calendarsim.Event{ID: "class", Summary: "Weekly Class, hall 2", Start: start, End: start.Add(time.Hour)}
}

func (f *classWatchFixture) wantAlerts(contains ...string) {
	f.t.Helper()
	texts := f.alerts.texts
	f.alerts.texts = nil
	if len(texts) != len(contains) {
		f.t.Fatalf("alerts = %q, want %d", texts, len(contains))
	}
	for index, want := range contains {
		if !strings.Contains(texts[index], want) {
			f.t.Fatalf("alert = %q, want it to contain %q", texts[index], want)
		}
	}
}

func TestWatchRunsOnlyWhileItsEventIsInTheCalendar(t *testing.T) {
	t.Parallel()
	f := newClassWatchFixture(t)
	f.sim.AddEvents(aliceWork, "primary", f.class(12))

	for minute := 0; minute <= 70; minute++ {
		f.at(5, 17, minute)
	}
	f.wantAlerts()
	if n := f.requests.Load(); n != 0 {
		t.Fatalf("transit requests on a day without the event = %d", n)
	}

	f.at(12, 17, 0)
	f.wantAlerts("cancelled")
	if f.requests.Load() == 0 {
		t.Fatal("no transit request on the day of the event")
	}

	removed := f.class(12)
	removed.Cancelled = true
	f.sim.ReplaceEvent(aliceWork, "primary", removed)
	f.at(12, 17, 5)
	before := f.requests.Load()
	for minute := 6; minute <= 70; minute++ {
		f.at(12, 17, minute)
	}
	if after := f.requests.Load(); after != before {
		t.Fatalf("%d transit requests after the event was removed", after-before)
	}
	f.wantAlerts()
}

func TestWatchStartsWhenItsEventIsAdded(t *testing.T) {
	t.Parallel()
	f := newClassWatchFixture(t)
	f.at(5, 17, 0)
	f.sim.AddEvents(aliceHome, "primary", f.class(5))
	f.at(5, 17, 5)
	f.wantAlerts("cancelled")
}

func TestWatchChecksAnywayWhenTheCalendarCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newClassWatchFixture(t)
	f.transport.broken.Store(true)
	f.at(5, 17, 0)
	f.wantAlerts("calendar could not be read")

	f.transport.broken.Store(false)
	f.at(12, 17, 0)
	f.transport.broken.Store(true)
	before := f.requests.Load()
	for minute := 1; minute <= 70; minute++ {
		f.at(12, 17, minute)
	}
	f.wantAlerts()
	if after := f.requests.Load(); after != before {
		t.Fatalf("%d transit requests although the last answer had no event", after-before)
	}
}

// The class is at 19:00, and its train at 18:10 arrives at 18:34, 26 minutes before.
func TestTrainWatchFollowsTheEventInTheCalendar(t *testing.T) {
	t.Parallel()
	f := newClassWatchFixture(t)
	created, err := f.store.CreateWatch(t.Context(), watch.Watch{ID: "0000000000000002", PrincipalID: "alice", Enabled: true, CreatedAt: f.now, UpdatedAt: f.now, Spec: watch.Spec{
		Kind: watch.KindDeparture, Target: watch.Target{Mode: watch.ModeTrain, From: "Example Station", To: "Sample Station"},
		Triggers: []string{watch.TriggerCancelled}, Days: []string{"mon"}, Start: "00:00", End: "24:00", Zone: "Europe/Amsterdam",
		CalendarTitle: "weekly class", ArriveBefore: 25, LeadMinutes: 90,
	}}, watch.MaximumWatchesPerPrincipal)
	if err != nil || !created {
		t.Fatalf("create watch: %v %v", created, err)
	}
	if deleted, err := f.store.DeleteWatch(t.Context(), "alice", "0000000000000001"); err != nil || !deleted {
		t.Fatalf("delete the fixed watch: %v %v", deleted, err)
	}
	allDay := calendarsim.Event{ID: "day", Summary: "Weekly class", AllDay: true, Start: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)}
	f.sim.AddEvents(aliceHome, "primary", allDay)
	for hour := 9; hour < 20; hour++ {
		f.at(5, hour, 0)
	}
	f.wantAlerts()
	if n := f.requests.Load(); n != 0 {
		t.Fatalf("transit requests on a day with only an all-day event = %d", n)
	}

	f.sim.AddEvents(aliceWork, "primary", f.class(12))
	f.at(12, 11, 0)
	f.at(12, 16, 39)
	f.wantAlerts()
	f.at(12, 16, 40)
	f.wantAlerts("18:10 Example Station → Sample Station: cancelled")
}

func TestPlaceWatchTakesNoCalendarTitle(t *testing.T) {
	t.Parallel()
	f := newPlacesFixture(t)
	f.share("alice", 0)
	if result := f.call("alice", "place_save", `{"name":"Gym"}`); result.IsError {
		t.Fatalf("place_save = %+v", result)
	}
	if result := f.call("alice", "watch_propose", `{"kind":"place","name":"Gym","calendar_title":"Weekly class"}`); !result.IsError || !strings.Contains(result.Text, "place watch cannot depend on a calendar event") {
		t.Fatalf("a place watch with calendar_title = %+v", result)
	}
	if n := f.count(`SELECT COUNT(*) FROM watches`); n != 0 {
		t.Fatalf("%d watches were set up", n)
	}
	if result := f.call("alice", "watch_propose", `{"kind":"place","name":"Gym"}`); result.IsError {
		t.Fatalf("the same watch without calendar_title = %+v", result)
	}
}
