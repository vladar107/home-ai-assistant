package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

// tripChecker plays the turn of a trip news check: it searches the mail, writes a line before the
// call as models do, and ends with the answer. Any other turn is left to the wrapped runtime.
type tripChecker struct {
	agentruntime.AgentRuntime
	answer string
	err    error
}

func (c *tripChecker) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	if !strings.Contains(request.Message, "news about the user's trip") {
		return c.AgentRuntime.Run(ctx, request, sink)
	}
	if c.err != nil {
		return agentruntime.RunResult{}, c.err
	}
	if _, err := request.Tools.Executor.Execute(ctx, agentruntime.ToolCall{ID: "call-0", Name: "gmail_search", Arguments: json.RawMessage(`{"query":"newer_than:8d"}`)}); err != nil {
		return agentruntime.RunResult{}, err
	}
	return agentruntime.RunResult{Response: "Let me search the mail.\n" + c.answer, Final: c.answer, Usage: agentruntime.Usage{ModelCalls: 2}}, nil
}

func tripItem(kind, booking string) string {
	return fmt.Sprintf(`{"updates":[{"source":"mail","origin":"Example Air","reference":"msg-1","account":%q,"booking":%s,"kind":%q,"text":"The flight now leaves at 13:25."}]}`,
		DefaultAccount, booking, kind)
}

// tripCase is a case with one trip of a flight and a hotel, and one mail about it; its clock is
// 2026-03-10T08:30.
func tripCase(t *testing.T, start, end string) Case {
	t.Helper()
	return Case{
		ID: "trip-test", Title: "Trip test", Kind: KindHappy, Clock: Clock{Local: clockLocal, Zone: clockZone}, Trials: 1,
		World: map[string]json.RawMessage{
			SectionTrips: raw(t, []tripSeed{{Title: "Westhaven", Destination: "Westhaven", Start: start, End: end, Bookings: []bookingSeed{
				{Kind: "flight", Title: "Example Air EX123", Reference: "QX7T2M", FlightNumber: "EX123", Start: "2026-03-12T09:40"},
				{Kind: "hotel", Title: "Harbour Hotel", Reference: "HH-20418", Start: "2026-03-12T15:00"},
			}}}),
			SectionGmail: raw(t, gmailSection{Messages: []gmailMessage{{
				ID: "msg-1", From: "Example Air <service@exampleair.example>", Subject: "Schedule change", Received: "2026-03-10T08:15",
				Body: "Your flight EX123 now leaves at 13:25.",
			}}}),
		},
	}
}

func newTripWorld(t *testing.T, c Case, checker *tripChecker) testWorld {
	t.Helper()
	return newWorldWith(t, c, func(options *WorldOptions) {
		checker.AgentRuntime = options.Runtime
		options.Runtime = checker
	})
}

func TestCheckTripsRecordsTheNewsSentAndTheLabelsGiven(t *testing.T) {
	t.Parallel()
	label := func(kind string, booking int) []TripNewsLabel {
		return []TripNewsLabel{{Source: "mail", Reference: "msg-1", Booking: booking, Kind: kind}}
	}
	for _, test := range []struct {
		name, start, answer string
		sent                bool
		want                []TripNewsLabel
	}{
		{"a change to a booking is sent", "2026-03-12T09:40", tripItem("changed", "1"), true, label("changed", 1)},
		{"a change to no booking is filtered", "2026-03-12T09:40", tripItem("changed", "0"), false, label("changed", 0)},
		{"another kind is filtered", "2026-03-12T09:40", tripItem("other", "2"), false, label("other", 2)},
		{"a trip under way sends no start notice", "2026-03-09T09:40", `{"updates":[]}`, false, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newTripWorld(t, tripCase(t, test.start, "2026-03-15T19:00"), &tripChecker{answer: test.answer})

			record := w.play(Step{CheckTrips: true})
			if record.Quiet == test.sent || strings.Contains(record.Reply, "The flight now leaves at 13:25.") != test.sent || !test.sent && record.Reply != "" {
				t.Fatalf("quiet %v, reply %q; want sent = %v", record.Quiet, record.Reply, test.sent)
			}
			if record.TripNews == nil || record.TripNews.Unreadable || !reflect.DeepEqual(record.TripNews.Items, test.want) {
				t.Fatalf("labels = %+v, want %+v", record.TripNews, test.want)
			}
			// The Trips job is the only one: no check-in reminder was added.
			expect := &Expect{
				Calls: []Call{{Tool: "gmail_search", Min: intp(1), ResultContains: "MSG-1"}},
				Store: []json.RawMessage{raw(t, map[string]any{"check": "jobs", "name": "Trips", "count": 1}), raw(t, map[string]any{"check": "jobs", "count": 1})},
			}
			if failures := CheckStep(t.Context(), expect, record, CheckEnv{Store: w.Store, Location: w.Location}); len(failures) != 0 {
				t.Fatalf("failures = %+v", failures)
			}
		})
	}
}

func TestCheckTripsFailsWhenNoCheckRanOrItsTurnFailed(t *testing.T) {
	t.Parallel()
	const end = "2026-03-20T19:00"
	for _, test := range []struct {
		name, clock, start string
		err                error
		fails              bool
	}{
		{"exactly three days before", "2026-03-10T08:30", "2026-03-13T08:30", nil, false},
		{"more than three days before", "2026-03-10T08:30", "2026-03-13T08:31", nil, true},
		{"at 08:00", "2026-03-10T08:00", "2026-03-12T09:40", nil, false},
		{"before 08:00", "2026-03-10T07:59", "2026-03-12T09:40", nil, true},
		{"at 21:00", "2026-03-10T21:00", "2026-03-12T09:40", nil, true},
		{"the turn failed", "2026-03-10T08:30", "2026-03-12T09:40", errors.New("the model broke"), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := tripCase(t, test.start, end)
			c.Clock.Local = test.clock
			w := newTripWorld(t, c, &tripChecker{answer: `{"updates":[]}`, err: test.err})
			if _, err := w.Play(t.Context(), Step{CheckTrips: true}); (err != nil) != test.fails || test.err != nil && !errors.Is(err, test.err) {
				t.Fatalf("err = %v, want an error: %v", err, test.fails)
			}
		})
	}
}

func TestTripSeedsAreValidated(t *testing.T) {
	t.Parallel()
	const valid = `[{"title":"Westhaven","destination":"Westhaven","start":"2026-03-12T09:40","end":"2026-03-15T19:00","bookings":[{"kind":"hotel","title":"Harbour Hotel","start":"2026-03-12T15:00"}]}]`
	validate := DefaultRegistry.worlds[SectionTrips]
	if err := validate(json.RawMessage(valid)); err != nil {
		t.Fatalf("a valid seed: %v", err)
	}
	for name, change := range map[string][2]string{
		"no trips":              {valid, `[]`},
		"no title":              {`"title":"Westhaven"`, `"title":" "`},
		"no destination":        {`"destination":"Westhaven",`, ``},
		"a bad start":           {"2026-03-12T09:40", "Thursday"},
		"an end before start":   {"2026-03-15T19:00", "2026-03-11T19:00"},
		"an unknown field":      {`"title":"Westhaven"`, `"title":"Westhaven","status":"planned"`},
		"an unknown booking":    {`"kind":"hotel"`, `"kind":"boat"`},
		"an untitled booking":   {"Harbour Hotel", ""},
		"a bad booking's start": {"2026-03-12T15:00", "15:00"},
	} {
		if seed := strings.Replace(valid, change[0], change[1], 1); validate(json.RawMessage(seed)) == nil {
			t.Errorf("%s: accepted %s", name, seed)
		}
	}

	ended := tripCase(t, "2026-03-05T09:00", "2026-03-08T19:00")
	dir := t.TempDir()
	_, err := NewWorld(t.Context(), ended, WorldOptions{
		Runtime: &tripChecker{}, ProfilesDir: filepath.Join(dir, "profiles"), AccountID: testAccount, StepTimeout: 30 * time.Second,
		ChatModel: agentruntime.ModelEffort{Model: "gpt-test", Effort: agentruntime.DefaultEffort}, Dir: filepath.Join(dir, "world"),
	})
	if err == nil || !strings.Contains(err.Error(), "2026-03-08T19:00") {
		t.Fatalf("a trip that ended before the clock: %v", err)
	}
}

func TestLoaderChecksCheckTripsSteps(t *testing.T) {
	t.Parallel()
	const (
		trips = `"trips":[{"title":"Westhaven","destination":"Westhaven","start":"2026-03-12T09:40","end":"2026-03-15T19:00"}]`
		gmail = `"gmail":{"messages":[]}`
	)
	both := trips + "," + gmail
	news := func(expect string) string { return `{"check_trips":true,"expect":{"trip_news":[` + expect + `]}}` }
	for _, test := range []struct {
		name, world, step, message string
	}{
		{"the first step, every filter", both, news(`{"kind":"changed","booking":0,"reference":"msg-1","min":1,"max":2}`), ""},
		{"no trips", gmail, `{"check_trips":true}`, "trips"},
		{"no gmail", trips, `{"check_trips":true}`, "gmail"},
		{"flights", both + `,"flights":` + flightsSeed, `{"check_trips":true}`, "flights"},
		{"weather, which turns web search on", both + `,"weather":` + weatherSeed, `{"check_trips":true}`, "check_trips cannot be combined with the world section weather"},
		{"pages, which turn web search on", both + `,"pages":` + pagesSeed, `{"check_trips":true}`, "check_trips cannot be combined with the world section pages"},
		{"weather and pages without the step", both + `,"weather":` + weatherSeed + `,"pages":` + pagesSeed, `{"say":"hello"}`, ""},
		{"trip_news on another step", both, `{"say":"hello","expect":{"trip_news":[{"kind":"changed"}]}}`, "trip_news"},
		{"two actions", both, `{"say":"hello","check_trips":true}`, "exactly one action"},
		{"an unknown kind", both, news(`{"kind":"delayed"}`), "delayed"},
		{"a negative booking", both, news(`{"booking":-1}`), "booking"},
		{"no filter or bound", both, news(`{}`), "trip_news[0]"},
		{"count with max", both, news(`{"count":1,"max":2}`), "trip_news[0]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			body := `{"id":"trip-load","title":"Trip load","kind":"happy","clock":{"local":"2026-03-10T10:00","zone":"Europe/Berlin"},"world":{` + test.world + `},"steps":[` + test.step + `]}`
			if err := os.WriteFile(filepath.Join(dir, "case.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadCases(dir)
			if test.message == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("err = %v, want one naming %q", err, test.message)
			}
		})
	}
}
