package watch_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/connectors/ns"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/testutil/nssim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/simkit"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const (
	followMonday  = "2026-09-28"
	followTuesday = "2026-09-29"
)

type train struct {
	leaves, arrives string
	cancelled       bool
	late            int
}

type tripSearch struct {
	at        time.Time
	byArrival bool
}

// NS over HTTP, with a timetable that can change and searches that can fail.
type timetable struct {
	t        *testing.T
	clock    *testClock
	mu       sync.Mutex
	server   *nssim.Server
	refuse   func(byArrival bool, at time.Time) bool
	held     *heldSearch
	searches []tripSearch
}

type heldSearch struct{ arrived, release chan struct{} }

// Keeps the next search waiting until it is released.
func (n *timetable) hold() *heldSearch {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.held = &heldSearch{arrived: make(chan struct{}), release: make(chan struct{})}
	return n.held
}

func (n *timetable) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	server, refuse, held := n.server, n.refuse, n.held
	if strings.HasSuffix(r.URL.Path, "/v3/trips") {
		n.held = nil
		byArrival := r.URL.Query().Get("searchForArrival") == "true"
		n.searches = append(n.searches, tripSearch{at: n.clock.Now(), byArrival: byArrival})
		at, err := time.Parse(time.RFC3339, r.URL.Query().Get("dateTime"))
		if err != nil {
			n.t.Errorf("dateTime of %s: %v", r.URL, err)
		}
		if refuse != nil && refuse(byArrival, at) {
			n.mu.Unlock()
			// An unreadable answer is not retried, so the test does not wait.
			_, _ = io.WriteString(w, "unavailable")
			return
		}
	} else {
		held = nil
	}
	n.mu.Unlock()
	if held != nil {
		close(held.arrived)
		<-held.release
	}
	response, err := http.Get(server.URL() + r.URL.RequestURI())
	if err != nil {
		n.t.Error(err)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func (n *timetable) fail(refuse func(byArrival bool, at time.Time) bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refuse = refuse
}

func (n *timetable) take() []tripSearch {
	n.mu.Lock()
	defer n.mu.Unlock()
	searches := n.searches
	n.searches = nil
	return searches
}

// A cancelled train is also on the departure board when onBoard names it.
func (n *timetable) serve(days map[string][]train, onBoard ...string) {
	n.t.Helper()
	const layout = "2006-01-02T15:04:05-0700"
	moment := func(date, clock string) time.Time {
		at, err := time.Parse("2006-01-02 15:04 -0700", date+" "+clock+" +0200")
		if err != nil {
			n.t.Fatal(err)
		}
		return at
	}
	trips, board := []any{}, []any{}
	for date, trains := range days {
		for _, item := range trains {
			leaves, arrives := moment(date, item.leaves), moment(date, item.arrives)
			delay := time.Duration(item.late) * time.Minute
			status := "NORMAL"
			if item.cancelled {
				status = "CANCELLED"
			}
			name := "IC " + strings.ReplaceAll(item.leaves, ":", "")
			trips = append(trips, map[string]any{"from": "UT", "to": "ZL", "trip": map[string]any{
				"status": status, "transfers": 0, "legs": []any{map[string]any{
					"name": name, "travelType": "PUBLIC_TRANSIT", "direction": "Zwolle", "cancelled": item.cancelled,
					"origin": map[string]any{"name": "Utrecht", "stationCode": "UT", "plannedTrack": "4", "actualTrack": "4",
						"plannedDateTime": leaves.Format(layout), "actualDateTime": leaves.Add(delay).Format(layout)},
					"destination": map[string]any{"name": "Zwolle", "stationCode": "ZL",
						"plannedDateTime": arrives.Format(layout), "actualDateTime": arrives.Add(delay).Format(layout)},
				}},
			}})
		}
		for _, clock := range onBoard {
			board = append(board, map[string]any{"station": "UT", "departure": map[string]any{
				"name": "NS 1", "direction": "Zwolle", "cancelled": true, "plannedTrack": "4", "plannedDateTime": moment(date, clock).Format(layout),
			}})
		}
	}
	seed, err := json.Marshal(map[string]any{
		"stations": []any{map[string]any{"code": "UT", "name": "Utrecht"}, map[string]any{"code": "ZL", "name": "Zwolle"}},
		"trips":    trips, "departures": board, "disruptions": []any{}, "ovfiets": []any{},
	})
	if err != nil {
		n.t.Fatal(err)
	}
	server := nssim.New(n.t, seed)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.server = server
}

func evening(change func(trains map[string]*train)) []train {
	trains := []train{
		{leaves: "16:10", arrives: "16:34"}, {leaves: "16:40", arrives: "17:04"}, {leaves: "17:10", arrives: "17:34"},
		{leaves: "17:40", arrives: "18:04"}, {leaves: "18:10", arrives: "18:34"}, {leaves: "18:40", arrives: "19:04"},
		{leaves: "19:10", arrives: "19:34"},
	}
	if change != nil {
		byTime := map[string]*train{}
		for index := range trains {
			byTime[trains[index].leaves] = &trains[index]
		}
		change(byTime)
	}
	return trains
}

func cancelling(clocks ...string) func(map[string]*train) {
	return func(trains map[string]*train) {
		for _, clock := range clocks {
			trains[clock].cancelled = true
		}
	}
}

func without(trains []train, clock string) []train {
	return slices.DeleteFunc(trains, func(item train) bool { return item.leaves == clock })
}

type followEngine struct {
	*calendarEngine
	trains *timetable
}

func newFollowEngine(t *testing.T) *followEngine {
	t.Helper()
	f := &followEngine{calendarEngine: &calendarEngine{languageWatch: newLanguageWatch(t), calendar: &fakeCalendar{events: map[string][]watch.CalendarEvent{}}}}
	f.trains = &timetable{t: t, clock: f.clock}
	f.trains.serve(map[string][]train{followMonday: evening(nil)})
	f.restart()
	return f
}

// A new process on the same database, with nothing kept in memory.
func (f *followEngine) restart() {
	f.t.Helper()
	server := httptest.NewServer(f.trains)
	f.t.Cleanup(server.Close)
	logger := slog.New(slog.NewTextHandler(f.logs, nil))
	trains, err := ns.NewService(ns.Config{APIKey: "test-key", BaseURL: server.URL + nssim.APIPrefix, Now: f.clock.Now}, simkit.AlwaysOn{}, logger)
	if err != nil {
		f.t.Fatal(err)
	}
	departures, err := watch.NewDepartureEvaluator(trains, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	service, err := watch.NewService(watch.Config{Zone: "Europe/Amsterdam", Now: f.clock.Now, Calendar: f.calendar, Languages: f.store}, f.store, f.store, f.sender, f.proposer, logger)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := service.Register(watch.KindDeparture, departures); err != nil {
		f.t.Fatal(err)
	}
	for _, kind := range []string{watch.KindRoute, watch.KindDisruptions, watch.KindHome, watch.KindWeather, watch.KindAgent, watch.KindPlace} {
		if err := service.Register(kind, f.evaluator); err != nil {
			f.t.Fatal(err)
		}
	}
	f.service, f.engine.service = service, service
}

func timed(t *testing.T, title, local string) watch.CalendarEvent {
	t.Helper()
	clock := &testClock{}
	clock.Set(t, local)
	return watch.CalendarEvent{Title: title, Start: clock.Now()}
}

func (f *followEngine) class(date string, clocks ...string) {
	f.t.Helper()
	events := []watch.CalendarEvent{}
	for _, clock := range clocks {
		events = append(events, timed(f.t, "Weekly class", date+" "+clock))
	}
	f.calendar.putEvents("alice", date, events...)
}

const followNew = `{"kind":"departure","mode":"train","from":"Utrecht","to":"Zwolle","days":["mon","tue"],"calendar_title":"Weekly class","arrive_minutes_before":40}`

func (f *followEngine) follow(fields string) {
	f.t.Helper()
	arguments := followNew
	if fields != "" {
		arguments = strings.TrimSuffix(followNew, "}") + "," + fields + "}"
	}
	f.call(f.ctx, "watch_propose", arguments)
	f.confirm(f.ctx, watchID, f.lastProposal())
}

func (f *followEngine) update(fields string) approval.Outcome {
	f.t.Helper()
	f.call(f.ctx, "watch_update", `{"watch_id":"`+watchID+`",`+fields+`}`)
	return f.confirm(f.ctx, "00000000000000c1", f.lastProposal())
}

func (f *followEngine) stored() watch.Watch {
	f.t.Helper()
	stored, found, err := f.store.LoadWatch(f.ctx, "alice", watchID)
	if err != nil || !found {
		f.t.Fatalf("load watch: %v %v", found, err)
	}
	return stored
}

// One cycle a minute, both ends included.
func (f *followEngine) run(date, from, to string) {
	f.t.Helper()
	end := &testClock{}
	end.Set(f.t, date+" "+to)
	for f.at(date + " " + from); f.clock.Now().Before(end.Now()); {
		f.at(f.clock.Now().In(end.Now().Location()).Add(time.Minute).Format("2006-01-02 15:04"))
	}
}

var todaysTrain = regexp.MustCompile(`Today's train.*?(\d\d:\d\d)`)

// Empty when watch_list names no train.
func (f *followEngine) wantTrain(want string) {
	f.t.Helper()
	list := f.call(f.ctx, "watch_list", `{}`).Text
	got := ""
	if match := todaysTrain.FindStringSubmatch(list); match != nil {
		got = match[1]
	}
	if got != want {
		f.t.Fatalf("today's train at %s = %q, want %q; watch_list:\n%s", f.clock.Now().Format("Mon 15:04"), got, want, list)
	}
	state := f.service.DescribeState(f.ctx, f.stored())
	if want != "" && !strings.Contains(state, "today's train at "+want) || want == "" && strings.Contains(state, "today's train") {
		f.t.Fatalf("the /jobs line = %q, want today's train %q", state, want)
	}
}

func lineAbout(text, clock string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, "train: "+clock) {
			return line
		}
	}
	return ""
}

func wantNearby(t *testing.T, text, clock string, contains ...string) {
	t.Helper()
	line := lineAbout(text, clock)
	for _, want := range contains {
		if !strings.Contains(line, want) {
			t.Fatalf("the line about the %s = %q, want %q in it; alert:\n%s", clock, line, want, text)
		}
	}
}

func TestFollowingWatchTakesEachDaysOwnTrain(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.class(followTuesday, "20:00")
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("18:40")), followTuesday: evening(cancelling("17:40"))})
	f.follow("")

	f.run(followMonday, "05:00", "10:59")
	f.wantTrain("")
	f.at(followMonday + " 11:00")
	f.wantTrain("17:40")
	f.run(followMonday, "11:01", "17:00")
	f.wantSent(0)
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40", "18:40")), followTuesday: evening(cancelling("17:40"))})
	f.run(followMonday, "17:01", "23:59")
	f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")
	f.wantTrain("")

	f.run(followTuesday, "00:00", "17:45")
	f.wantTrain("18:40")
	f.wantSent(0)
	f.trains.serve(map[string][]train{followTuesday: evening(func(trains map[string]*train) { trains["18:40"].late = 9 })})
	f.run(followTuesday, "17:46", "20:30")
	f.wantSent(1, "18:40 Utrecht → Zwolle: delayed +9 min")
}

func TestFollowingWatchChecksItsTrainOnlyInItsWindow(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.trains.take()
	f.calendar.take()

	f.run(followMonday, "05:00", "15:00")
	if reads := len(f.calendar.take()); reads < 30 || reads > 41 {
		t.Fatalf("%d calendar reads in ten hours, want one every fifteen minutes", reads)
	}
	f.run(followMonday, "15:01", "16:09")
	f.calendar.take()
	f.run(followMonday, "16:10", "17:40")
	if reads := len(f.calendar.take()); reads < 17 || reads > 19 {
		t.Fatalf("%d calendar reads in ninety minutes of checks, want one every five minutes", reads)
	}
	f.run(followMonday, "17:41", "20:00")

	var chosen, checked []string
	location := f.clock.Now().Location()
	for _, search := range f.trains.take() {
		if clock := search.at.In(location).Format("15:04"); search.byArrival {
			chosen = append(chosen, clock)
		} else {
			checked = append(checked, clock)
		}
	}
	if !slices.Equal(chosen, []string{"11:00"}) {
		t.Fatalf("journeys were searched at %v, want once, eight hours before the event", chosen)
	}
	var want []string
	first := time.Date(2026, 9, 28, 16, 10, 0, 0, time.UTC)
	for minute := 0; minute <= 90; {
		want = append(want, first.Add(time.Duration(minute)*time.Minute).Format("15:04"))
		if minute < 60 {
			minute += 5
		} else {
			minute += 2
		}
	}
	if !slices.Equal(checked, want) {
		t.Fatalf("the train was checked at %v\nwant %v", checked, want)
	}
	f.wantSent(0)
}

func TestFollowingWatchStartsMinutesBeforeTheTrain(t *testing.T) {
	t.Parallel()
	for minutes, first := range map[int]string{10: "17:30", 120: "15:40", 240: "13:40"} {
		t.Run(fmt.Sprint(minutes), func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.follow(fmt.Sprintf(`"minutes_before":%d`, minutes))
			f.at(followMonday + " 11:00")
			f.trains.take()
			f.run(followMonday, "11:01", first)
			searches := f.trains.take()
			if len(searches) != 1 || !searches[0].at.Equal(f.clock.Now()) {
				t.Fatalf("searches up to %s = %+v, want the first check there", first, searches)
			}
		})
	}
}

func TestFollowingWatchChoosesTheLastTrainPlannedToArriveInTime(t *testing.T) {
	t.Parallel()
	trains := func(items ...train) []train { return items }
	for _, test := range []struct {
		name   string
		before int
		trains []train
		want   string
	}{
		{"arriving on the minute is in time", 56, evening(nil), "17:40"},
		{"a minute later is not", 57, evening(nil), "17:10"},
		{"a cancelled train counts", 40, evening(cancelling("17:40")), "17:40"},
		{"a delay does not count", 56, evening(func(trains map[string]*train) { trains["17:40"].late = 45 }), "17:40"},
		{"the last to leave, not the last to arrive", 40, trains(train{leaves: "17:20", arrives: "18:15"}, train{leaves: "17:40", arrives: "18:04"}, train{leaves: "17:50", arrives: "18:25"}), "17:40"},
		{"the longest time before", 180, evening(func(trains map[string]*train) { trains["16:10"].leaves, trains["16:10"].arrives = "15:10", "15:34" }), "15:10"},
		{"the shortest time before", 1, evening(nil), "18:10"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.trains.serve(map[string][]train{followMonday: test.trains})
			f.follow(`"minutes_before":10`)
			if test.before != 40 {
				f.update(fmt.Sprintf(`"arrive_minutes_before":%d`, test.before))
			}
			f.at(followMonday + " 12:00")
			f.wantTrain(test.want)
		})
	}
}

func TestFollowingWatchKeepsItsTrainWhenThePlannerDropsIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		board   []string
		restart bool
		want    string
	}{
		{"cancelled on the board", []string{"17:40"}, false, "17:40 Utrecht → Zwolle: cancelled"},
		{"cancelled on the board, after a restart", []string{"17:40"}, true, "17:40 Utrecht → Zwolle: cancelled"},
		{"gone everywhere, after a restart", nil, true, "17:40 Utrecht → Zwolle: not in the timetable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.follow("")
			f.at(followMonday + " 11:00")
			f.trains.serve(map[string][]train{followMonday: without(evening(nil), "17:40")}, test.board...)
			if test.restart {
				f.restart()
			}
			f.wantTrain("17:40")
			f.run(followMonday, "11:01", "20:00")
			text := f.wantSent(1, test.want)[0].text
			wantNearby(t, text, "17:10", "17:34", "in time")
			wantNearby(t, text, "18:10", "18:34", "14 min too late")
			if strings.Contains(text, "18:40") {
				t.Fatalf("the alert names more than the nearest trains: %s", text)
			}
		})
	}
}

func TestFollowingWatchReportsATrainCancelledBeforeTheChoice(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:10", "17:40", "18:10"))})
	f.follow("")
	f.at(followMonday + " 11:00")
	f.wantTrain("17:40")
	f.run(followMonday, "11:01", "16:09")
	f.wantSent(0)
	f.at(followMonday + " 16:10")
	text := f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")[0].text
	wantNearby(t, text, "16:40", "17:04", "in time")
	wantNearby(t, text, "18:40", "19:04", "44 min too late")
	if lineAbout(text, "17:10") != "" || lineAbout(text, "18:10") != "" {
		t.Fatalf("a cancelled train is offered: %s", text)
	}
	f.run(followMonday, "16:11", "20:00")
	f.wantSent(0)
}

func TestFollowingWatchTellsWhetherADelayedNearbyTrainIsInTime(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.trains.serve(map[string][]train{followMonday: evening(func(trains map[string]*train) {
		trains["17:40"].cancelled, trains["17:10"].late = true, 56
	})})
	f.follow("")
	f.run(followMonday, "16:00", "16:10")
	text := f.wantSent(1, "cancelled")[0].text
	wantNearby(t, text, "17:10", "18:30", "10 min too late")
}

func TestFailedLookupOfNearbyTrainsDoesNotHoldBackTheAlert(t *testing.T) {
	t.Parallel()
	watched := time.Date(2026, 9, 28, 15, 40, 0, 0, time.UTC)
	for _, test := range []struct {
		name           string
		refuse         func(byArrival bool, at time.Time) bool
		earlier, later bool
	}{
		{"the earlier ones", func(byArrival bool, _ time.Time) bool { return byArrival }, false, true},
		{"the later ones", func(byArrival bool, at time.Time) bool { return !byArrival && !at.Equal(watched) }, true, false},
		{"both", func(byArrival bool, at time.Time) bool { return byArrival || !at.Equal(watched) }, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.follow("")
			f.at(followMonday + " 11:00")
			f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
			f.trains.fail(test.refuse)
			f.at(followMonday + " 16:10")
			text := f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")[0].text
			if earlier, later := lineAbout(text, "17:10") != "", lineAbout(text, "18:10") != ""; earlier != test.earlier || later != test.later {
				t.Fatalf("alert names earlier %v, later %v:\n%s", earlier, later, text)
			}
			f.run(followMonday, "16:11", "17:45")
			f.wantSent(0)
		})
	}
}

func TestMovedEventMovesTheWatchToAnotherTrain(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.run(followMonday, "11:00", "12:00")
	f.wantTrain("17:40")

	f.class(followMonday, "20:00")
	f.run(followMonday, "12:01", "12:25")
	f.wantTrain("18:40")

	f.class(followMonday, "18:30")
	f.run(followMonday, "12:26", "12:50")
	f.wantTrain("17:10")

	f.class(followMonday, "20:00")
	f.run(followMonday, "12:51", "13:15")
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:10", "17:40"))})
	f.run(followMonday, "13:16", "17:45")
	f.wantSent(0)
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:10", "17:40", "18:40"))})
	f.run(followMonday, "17:46", "20:30")
	f.wantSent(1, "18:40 Utrecht → Zwolle: cancelled")
}

func TestEventMovedAfterAnAlert(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, start, train string
		alerts             []string
	}{
		{"the same train still fits", "19:05", "17:40", nil},
		{"another train that runs", "20:00", "18:40", nil},
		{"another train that is cancelled too", "19:30", "18:10", []string{"18:10 Utrecht → Zwolle: cancelled"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40", "18:10"))})
			f.follow("")
			f.run(followMonday, "16:00", "16:30")
			f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")

			f.class(followMonday, test.start)
			f.run(followMonday, "16:31", "16:50")
			f.wantTrain(test.train)
			f.run(followMonday, "16:51", "20:30")
			f.wantSent(len(test.alerts), test.alerts...)
		})
	}
}

func TestRemovedEventSilencesTheWatch(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.run(followMonday, "11:00", "16:30")
	f.wantTrain("17:40")
	f.class(followMonday)
	f.run(followMonday, "16:31", "16:36")
	f.wantTrain("")
	f.trains.take()
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
	f.run(followMonday, "16:37", "17:00")
	f.wantSent(0)
	if searches := f.trains.take(); len(searches) != 0 {
		t.Fatalf("NS was asked %d times after the event was removed", len(searches))
	}

	f.class(followMonday, "19:00")
	f.run(followMonday, "17:01", "17:20")
	f.wantTrain("17:40")
	f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")
}

func TestFollowingWatchTakesTheFirstTimedEventNotStarted(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.trains.serve(map[string][]train{followMonday: append(evening(nil), train{leaves: "11:40", arrives: "12:04"})})
	f.calendar.putEvents("alice", followMonday,
		timed(t, "Weekly class, evening group", followMonday+" 19:00"),
		watch.CalendarEvent{Title: "Weekly class trip"},
		timed(t, "Dentist", followMonday+" 12:45"),
		timed(t, "WEEKLY  class", followMonday+" 13:00"),
	)
	f.follow("")
	f.run(followMonday, "05:00", "09:00")
	f.wantTrain("11:40")
	f.run(followMonday, "09:01", "13:30")
	f.wantTrain("17:40")
}

func TestAllDayEventGivesNoTrain(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.calendar.put("alice", followMonday, "Weekly class")
	f.follow("")
	f.trains.take()
	f.run(followMonday, "07:00", "20:00")
	f.wantTrain("")
	f.wantSent(0)
	if searches := f.trains.take(); len(searches) != 0 {
		t.Fatalf("NS was asked %d times on a day with only an all-day event", len(searches))
	}
}

func TestUnreadableCalendarKeepsTheChosenTrain(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart %v", restart), func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.follow("")
			f.at(followMonday + " 11:00")
			f.calendar.setDown(true)
			if restart {
				f.restart()
			}
			f.run(followMonday, "11:01", "16:30")
			f.wantTrain("17:40")
			f.wantSent(0)
			f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
			f.run(followMonday, "16:31", "20:00")
			f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")
		})
	}
}

func TestUnreadableCalendarWithNoTrainChosenGivesOneNoticeByDay(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.restart()
	f.calendar.setDown(true)
	f.run(followMonday, "05:01", "08:09")
	f.wantSent(0)
	f.run(followMonday, "08:10", "08:15")
	if text := f.wantSent(1, "Utrecht")[0].text; !strings.Contains(text, "calendar") || !strings.Contains(text, "which train") {
		t.Fatalf("notice = %q", text)
	}
	f.run(followMonday, "08:16", "14:00")
	f.wantSent(0)
	f.wantTrain("")

	f.calendar.setDown(false)
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
	f.run(followMonday, "14:01", "14:15")
	f.wantTrain("17:40")
	f.run(followMonday, "14:16", "20:00")
	f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")
}

func TestFailedJourneySearchIsToldOnlyNearTheChecks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		breakIt func(*followEngine)
	}{
		{"NS is down", func(f *followEngine) { f.trains.fail(func(bool, time.Time) bool { return true }) }},
		{"no train arrives in time", func(f *followEngine) {
			f.trains.serve(map[string][]train{followMonday: {{leaves: "18:10", arrives: "18:34"}}})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.follow("")
			test.breakIt(f)
			// Failures count from 15:50, 90 minutes and an hour before the arrival wanted at 18:20.
			f.run(followMonday, "10:55", "15:57")
			f.wantSent(0)
			f.run(followMonday, "15:58", "16:05")
			f.wantSent(1, "can't find a train")
			f.wantTrain("")
			f.run(followMonday, "16:06", "16:30")
			f.wantSent(0)

			f.trains.fail(nil)
			f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
			f.run(followMonday, "16:31", "20:00")
			f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")
		})
	}
}

func TestTrainCancelledAndDroppedBeforeTheChoiceIsStillChosen(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.trains.serve(map[string][]train{followMonday: without(evening(nil), "17:40")}, "17:40")
	f.follow("")
	f.at(followMonday + " 11:00")
	f.wantTrain("17:40")
	f.run(followMonday, "16:00", "17:45")
	text := f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")[0].text
	wantNearby(t, text, "17:10", "17:34", "in time")
	wantNearby(t, text, "18:10", "18:34", "14 min too late")
}

func TestLaterFailuresAreToldAfterAChoiceSucceeds(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.restart()
	f.calendar.setDown(true)
	f.run(followMonday, "08:00", "10:00")
	f.wantSent(1, "calendar")
	f.calendar.setDown(false)
	f.run(followMonday, "10:01", "11:10")
	f.wantTrain("17:40")

	f.trains.fail(func(bool, time.Time) bool { return true })
	f.run(followMonday, "16:00", "16:19")
	f.wantSent(0)
	f.run(followMonday, "16:20", "17:40")
	f.wantSent(1, "I can't check this right now")
}

func TestEditDuringACheckForgetsWhatTheCheckFound(t *testing.T) {
	t.Parallel()
	seventy := func(f *followEngine) { f.update(`"arrive_minutes_before":70`) }
	for _, test := range []struct {
		name, at string
		before   func(f *followEngine) func()
		train    string
	}{
		{"an edit while a train is chosen", "11:00", func(f *followEngine) func() { return func() { seventy(f) } }, "17:10"},
		{"an edit while the train is checked", "16:10", func(f *followEngine) func() { return func() { seventy(f) } }, "17:10"},
		{"an undo while a train is chosen", "11:00", func(f *followEngine) func() {
			outcome := f.update(`"arrive_minutes_before":10`)
			return func() {
				if _, err := f.service.Undo(f.ctx, approval.Record{PrincipalID: "alice", Tool: "watch_update"}, outcome.Undo); err != nil {
					t.Fatal(err)
				}
			}
		}, "17:40"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFollowEngine(t)
			f.class(followMonday, "19:00")
			f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40", "18:10"))})
			f.follow("")
			f.clock.Set(t, followMonday+" 05:01")
			change := test.before(f)
			if test.at != "11:00" {
				f.at(followMonday + " 11:00")
				f.wantTrain("17:40")
			}
			held := f.trains.hold()
			f.clock.Set(t, followMonday+" "+test.at)
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.service.Cycle(f.ctx)
			}()
			select {
			case <-held.arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("NS was not asked")
			}
			change()
			close(held.release)
			<-done
			f.wantSent(0)
			f.wantTrain("")
			f.at(f.clock.Now().Add(time.Minute).In(time.FixedZone("CEST", 2*60*60)).Format("2006-01-02 15:04"))
			f.wantTrain(test.train)
			f.wantSent(0)
		})
	}
}

func TestEditingAFollowingWatchChoosesAgain(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.run(followMonday, "11:00", "12:00")
	f.wantTrain("17:40")
	f.update(`"arrive_minutes_before":70`)
	f.at(followMonday + " 12:01")
	f.wantTrain("17:10")
	if _, err := f.service.SetEnabled(f.ctx, "alice", watchID, false); err != nil {
		t.Fatal(err)
	}
	f.wantTrain("")
}

func TestMutedFollowingWatchStaysSilent(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	f.follow("")
	f.at(followMonday + " 11:00")
	if muted, err := f.service.Mute(f.ctx, "alice", watchID); err != nil || !muted {
		t.Fatalf("mute = %v %v", muted, err)
	}
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
	f.run(followMonday, "16:00", "18:00")
	f.wantSent(0)
}

// The nearby trains and today's train belong only to a watch that follows an event.
func TestFixedDepartureWithACalendarTitleIsNotChosenForTheUser(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "20:00")
	f.call(f.ctx, "watch_propose", strings.Replace(followNew, `"arrive_minutes_before":40`, `"departure":"17:40","arrive_minutes_before":0`, 1))
	f.confirm(f.ctx, watchID, f.lastProposal())
	if stored := f.stored(); stored.Start != "16:10" || stored.End != "17:40" || stored.ArriveBefore != 0 || stored.LeadMinutes != 0 {
		t.Fatalf("stored = %+v", stored.Spec)
	}
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
	f.run(followMonday, "11:00", "16:09")
	if searches := f.trains.take(); len(searches) != 0 {
		t.Fatalf("NS was asked %+v before the window", searches)
	}
	f.run(followMonday, "16:10", "16:20")
	f.wantTrain("")
	text := f.wantSent(1, "17:40 Utrecht → Zwolle: cancelled")[0].text
	if lineAbout(text, "17:10") != "" || lineAbout(text, "18:10") != "" {
		t.Fatalf("a fixed watch names other trains: %s", text)
	}
	if slices.ContainsFunc(f.trains.take(), func(search tripSearch) bool { return search.byArrival }) {
		t.Fatal("a fixed watch searched journeys by arrival")
	}
}

func TestArriveMinutesBeforeInTheTools(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	for _, test := range []struct{ fields, stored string }{
		{`"arrive_minutes_before":1`, "1 90"},
		{`"arrive_minutes_before":180,"minutes_before":240`, "180 240"},
		{`"arrive_minutes_before":40,"minutes_before":10`, "40 10"},
	} {
		f.call(f.ctx, "watch_propose", strings.Replace(followNew, `"arrive_minutes_before":40`, test.fields, 1))
		proposal := f.lastProposal()
		var spec watch.Spec
		if err := json.Unmarshal(proposal.Arguments, &spec); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(spec.ArriveBefore, " ", spec.LeadMinutes); got != strings.Join(strings.Fields(test.stored), " ") {
			t.Errorf("%s is stored as %s, want %s", test.fields, got, test.stored)
		}
		if number := strings.Fields(test.stored)[0]; !strings.Contains(proposal.Summary, number+" min before the event") || !strings.Contains(proposal.Summary, "Weekly class") {
			t.Errorf("summary = %q", proposal.Summary)
		}
	}

	replaced := func(old, new string) string { return strings.Replace(followNew, old, new, 1) }
	for name, arguments := range map[string]string{
		"with a departure":       replaced(`"days"`, `"departure":"17:40","days"`),
		"without calendar_title": replaced(`"calendar_title":"Weekly class",`, ""),
		"181 minutes":            replaced(":40", ":181"),
		"a negative number":      replaced(":40", ":-5"),
		"a bus":                  replaced(`"mode":"train","from":"Utrecht","to":"Zwolle"`, `"mode":"bus","stop":"Example Square","line":"5"`),
		"a route":                `{"kind":"route","route":"to work","days":["mon"],"calendar_title":"Weekly class","arrive_minutes_before":40}`,
		"a route that leaves":    `{"kind":"route","route":"to work","departure":"08:00","days":["mon"],"calendar_title":"Weekly class","arrive_minutes_before":40}`,
		"disruptions":            `{"kind":"disruptions","stations":["Utrecht"],"window_from":"08:00","window_until":"09:00","days":["mon"],"calendar_title":"Weekly class","arrive_minutes_before":40}`,
		"home":                   `{"kind":"home","name":"Door","entity":"binary_sensor.door","condition":{"state":["on"]},"calendar_title":"Weekly class","arrive_minutes_before":40}`,
		"weather":                `{"kind":"weather","name":"Exampletown","calendar_title":"Weekly class","arrive_minutes_before":40}`,
		"agent":                  `{"kind":"agent","name":"Price","check":{"instruction":"Look.","condition":"It fell."},"calendar_title":"Weekly class","arrive_minutes_before":40}`,
	} {
		if text := f.refused("alice", "watch_propose", arguments); !strings.Contains(text, "arrive_minutes_before") {
			t.Errorf("%s is refused with %q, want arrive_minutes_before named", name, text)
		}
	}
	f.refused("alice", "watch_propose", `{"kind":"place","name":"Gym","arrive_minutes_before":40}`)
	f.refused("alice", "watch_propose", replaced(`"days"`, `"window_from":"16:00","window_until":"18:00","days"`))
	f.refused("alice", "watch_propose", replaced(`:40`, `:40,"minutes_before":241`))
	if text := f.refused("alice", "watch_propose", replaced(":40", ":0")); !strings.Contains(text, "departure") {
		t.Errorf("zero without a departure is refused with %q, want a departure asked for", text)
	}
}

func TestWatchUpdateSwitchesBetweenAFixedAndAFollowingTrain(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.class(followMonday, "19:00")
	minute := 0
	step := func() {
		minute++
		f.clock.Set(t, fmt.Sprintf("%s 05:%02d", followMonday, minute))
	}
	f.follow(`"minutes_before":120`)
	following := f.stored().Spec
	want := func(spec watch.Spec) {
		t.Helper()
		if got, wanted := fmt.Sprintf("%+v", f.stored().Spec), fmt.Sprintf("%+v", spec); got != wanted {
			t.Fatalf("stored = %s\nwant     %s", got, wanted)
		}
	}
	undo := func(outcome approval.Outcome) {
		t.Helper()
		step()
		if _, err := f.service.Undo(f.ctx, approval.Record{PrincipalID: "alice", Tool: "watch_update"}, outcome.Undo); err != nil {
			t.Fatal(err)
		}
	}

	step()
	outcome := f.update(`"departure":"17:10","arrive_minutes_before":0`)
	fixed := f.stored().Spec
	if fixed.ArriveBefore != 0 || fixed.LeadMinutes != 0 || fixed.Start != "15:10" || fixed.End != "17:10" || fixed.CalendarTitle != "Weekly class" {
		t.Fatalf("the fixed watch = %+v", fixed)
	}
	undo(outcome)
	want(following)
	step()
	f.update(`"departure":"17:10"`)
	want(fixed)

	step()
	outcome = f.update(`"arrive_minutes_before":40`)
	want(following)
	undo(outcome)
	want(fixed)

	f.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","departure":"17:40","arrive_minutes_before":40}`)
	step()
	f.update(`"any_calendar_day":true`)
	if text := f.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","arrive_minutes_before":40}`); !strings.Contains(text, "calendar_title") {
		t.Fatalf("following without an event is refused with %q", text)
	}
	step()
	f.update(`"arrive_minutes_before":40,"calendar_title":"Weekly class"`)
	want(following)

	f.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","departure":"17:40","arrive_minutes_before":40}`)
	f.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","any_calendar_day":true}`)
	f.refused("alice", "watch_update", `{"watch_id":"`+watchID+`","mode":"bus","stop":"Example Square","line":"5"}`)
	want(following)
	step()
	f.update(`"minutes_before":30,"arrive_minutes_before":0`)
	changed := following
	changed.LeadMinutes = 30
	want(changed)
	step()
	f.update(`"days":["mon"]`)
	changed.Days = []string{"mon"}
	want(changed)

	step()
	f.call(f.ctx, "watch_remove", `{"watch_id":"`+watchID+`"}`)
	removed := f.confirm(f.ctx, "00000000000000c2", f.lastProposal())
	if _, err := f.service.Undo(f.ctx, approval.Record{PrincipalID: "alice", Tool: "watch_remove"}, removed.Undo); err != nil {
		t.Fatal(err)
	}
	want(changed)
}

func TestFollowingWatchReadsInRussian(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	if err := f.store.SaveLanguage(f.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	f.calendar.putEvents("alice", followMonday, timed(t, "Занятие", followMonday+" 19:00"))
	f.call(f.russian, "watch_propose", strings.Replace(followNew, "Weekly class", "Занятие", 1))
	proposal := f.lastProposal()
	languageWatchWantRussian(t, proposal.Summary, "Поезд Utrecht → Zwolle", "Занятие", "за 40 мин до")
	languageWatchWantRussian(t, f.confirm(f.russian, watchID, proposal).UserText, "Наблюдение включено.")
	f.at(followMonday + " 11:00")
	languageWatchWantRussian(t, f.service.DescribeState(f.russian, f.stored()), "сегодня поезд в 17:40", "Занятие")

	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
	f.at(followMonday + " 16:10")
	text := f.wantSent(1, "17:40")[0].text
	for _, want := range []string{"Поезд Utrecht → Zwolle", "17:10, прибытие 17:34, успевает", "18:10, прибытие 18:34, опаздывает на 14 мин"} {
		if !strings.Contains(text, want) {
			t.Fatalf("alert = %q, want %q", text, want)
		}
	}

	f.calendar.setDown(true)
	f.restart()
	f.run(followTuesday, "08:00", "08:20")
	languageWatchWantRussian(t, f.wantSent(1)[0].text, "календар", "поезд")
}

func TestJobConditionTakesNoArriveMinutesBefore(t *testing.T) {
	e := newWeatherEngine(t)
	if _, _, err := e.service.PrepareCondition(e.ctx, "alice", json.RawMessage(`{"kind":"weather","name":"Exampletown","arrive_minutes_before":40}`), false); err == nil || !strings.Contains(err.Error(), "arrive_minutes_before") {
		t.Fatalf("a condition with arrive_minutes_before = %v", err)
	}
	prepared, _, err := e.service.PrepareCondition(e.ctx, "alice", json.RawMessage(`{"kind":"weather","name":"Exampletown"}`), false)
	if err != nil {
		t.Fatal(err)
	}
	var spec watch.Spec
	if err := json.Unmarshal(prepared, &spec); err != nil {
		t.Fatal(err)
	}
	spec.ArriveBefore = 40
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.service.ValidateCondition(raw, false); err == nil {
		t.Fatal("a stored condition with arrive_minutes_before was accepted")
	}
}

func TestFollowedEventTitlesAreNeitherStoredNorLogged(t *testing.T) {
	t.Parallel()
	f := newFollowEngine(t)
	f.calendar.putEvents("alice", followMonday, timed(t, "Weekly class with Robin", followMonday+" 19:00"), timed(t, "Private appointment", followMonday+" 12:00"))
	f.follow("")
	f.trains.serve(map[string][]train{followMonday: evening(cancelling("17:40"))})
	f.run(followMonday, "11:00", "16:15")
	f.wantSent(1)
	kept := f.logs.String()
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(f.path + suffix)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		kept += string(data)
	}
	if !strings.Contains(kept, "Weekly class") {
		t.Fatal("the watch's own words were not found where it is stored")
	}
	for _, title := range []string{"with Robin", "Private appointment"} {
		if strings.Contains(kept, title) {
			t.Errorf("the event title %q was stored or logged", title)
		}
	}
}
