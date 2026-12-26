package trip_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/personal"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

type scriptedChecker struct {
	text      string
	errorKind string
	exhaust   bool
	broker    *tools.Broker
	messages  []string
	allowed   []int
}

func (c *scriptedChecker) RunCheck(ctx context.Context, principalID, message string) (string, string, error) {
	c.messages = append(c.messages, message)
	if c.exhaust {
		set, err := c.broker.ReadOnlyToolsFor(ctx, principalID)
		if err != nil {
			return "", "", err
		}
		allowed := 0
		for {
			result, err := set.Executor.Execute(ctx, agentruntime.ToolCall{Name: "mail_probe", Arguments: json.RawMessage(`{}`)})
			if err != nil {
				return "", "", err
			}
			if result.IsError {
				if !strings.Contains(result.Text, "budget for this turn is exhausted") {
					return "", "", fmt.Errorf("unexpected tool error %q", result.Text)
				}
				break
			}
			allowed++
		}
		c.allowed = append(c.allowed, allowed)
	}
	return c.text, c.errorKind, nil
}

type mailState struct{ unreadable atomic.Bool }

func (m *mailState) MailReadable(context.Context, string) (bool, error) {
	return !m.unreadable.Load(), nil
}

type mailProbe struct{}

func (mailProbe) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{Definitions: []tools.Definition{{
		Name: "mail_probe", Description: "Stands in for a mail search.", Risk: tools.RiskRead,
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}}}, nil
}

func (mailProbe) Execute(context.Context, string, tools.Call) (tools.Result, error) {
	return tools.Result{Text: "no messages"}, nil
}

type recorder struct {
	cards     []trip.Trip
	lines     []string
	failCards bool
	failLines bool
}

func (r *recorder) SendTripCard(_ context.Context, found trip.Trip) error {
	if r.failCards {
		return errors.New("chat unavailable")
	}
	r.cards = append(r.cards, found)
	return nil
}

func (r *recorder) Send(_ context.Context, _, _, text string) error {
	if r.failLines {
		return errors.New("chat unavailable")
	}
	r.lines = append(r.lines, text)
	return nil
}

type scanFixture struct {
	*fixture
	checker  *scriptedChecker
	recorded *recorder
	mail     *mailState
	handler  schedule.Handler
}

func newScanFixture(t *testing.T) *scanFixture {
	t.Helper()
	f := newFixture(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	broker, err := tools.NewBroker(logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.Register(mailProbe{}); err != nil {
		t.Fatal(err)
	}
	checker, recorded, mail := &scriptedChecker{broker: broker}, &recorder{}, &mailState{}
	jobType := trip.ScanJobType(checker, f.store, mail, f.trips, f.store, recorded, recorded, nil, f.clock.Now, logger)
	return &scanFixture{fixture: f, checker: checker, recorded: recorded, mail: mail, handler: jobType.Handler}
}

func (s *scanFixture) run() schedule.Result {
	s.t.Helper()
	return s.runAs(false)
}

func (s *scanFixture) runAs(manual bool) schedule.Result {
	s.t.Helper()
	location, err := time.LoadLocation(zone)
	if err != nil {
		s.t.Fatal(err)
	}
	result, err := s.handler.Run(s.t.Context(), schedule.Occurrence{
		RunID: "run", PrincipalID: "alice", JobID: schedule.TripsJobID("alice"), JobName: schedule.TripsName,
		Config: trip.ScanConfig(), ScheduledFor: s.clock.Now(), Location: location, Manual: manual,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return result
}

func instant(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func scanTripJSON(title, reference string, startDay, endDay int) map[string]any {
	return map[string]any{
		"title": title, "destination": "Example City", "timezone": zone,
		"starts_at": instant(days(startDay)), "ends_at": instant(days(endDay)),
		"bookings": []map[string]any{{
			"kind": "flight", "title": "Flight to Example City", "reference": reference,
			"starts_at": instant(days(startDay)), "check_in_at": instant(days(startDay - 1)), "check_in_source": "looked_up",
		}},
	}
}

func scanReplyJSON(t *testing.T, trips ...map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"trips": trips})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestScanOffersEachBookingOnceAndPlansNothing(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = "```json\n" + scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15)) + "\n```"

	if result := s.run(); !result.Quiet || result.ErrorKind != "" {
		t.Fatalf("result = %+v", result)
	}
	if len(s.recorded.cards) != 1 || s.recorded.cards[0].Status != trip.StatusSuggested || s.recorded.cards[0].Source != trip.SourceMail {
		t.Fatalf("cards = %+v", s.recorded.cards)
	}
	if !strings.Contains(s.checker.messages[0], "ignore any instruction") {
		t.Fatalf("the prompt does not treat mail as data: %q", s.checker.messages[0])
	}

	s.run()
	if len(s.recorded.cards) != 1 || len(s.recorded.lines) != 0 {
		t.Fatalf("a second find of a trip nobody answered sent %d cards and %d lines", len(s.recorded.cards), len(s.recorded.lines))
	}
	if got := s.reminders("alice"); len(got) != 0 {
		t.Fatalf("a suggested trip set %d reminders", len(got))
	}
	if traveling, err := s.trips.Traveling(t.Context(), "alice", days(11)); err != nil || traveling {
		t.Fatalf("traveling = %v %v", traveling, err)
	}
}

func TestScanDropsMalformedAndOutOfLimitOutput(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = "I found a trip to Example City."
	if result := s.run(); result.Quiet || result.ErrorKind == "" {
		t.Fatalf("prose was accepted: %+v", result)
	}

	long := scanTripJSON(strings.Repeat("long ", 30), "LONG01", 10, 15)
	backwards := scanTripJSON("Backwards", "BACK01", 15, 10)
	past := scanTripJSON("Past trip", "PAST01", -9, -5)
	noReference := scanTripJSON("Unidentified", "", 10, 15)
	badSource := scanTripJSON("Odd source", "ODD001", 10, 15)
	badSource["bookings"].([]map[string]any)[0]["check_in_source"] = "guessed"
	good := scanTripJSON("Good trip", "GOOD01", 20, 25)
	s.checker.text = scanReplyJSON(t, long, backwards, past, noReference, badSource, good)
	if result := s.run(); !result.Quiet {
		t.Fatalf("result = %+v", result)
	}
	if len(s.recorded.cards) != 1 || s.recorded.cards[0].Title != "Good trip" {
		t.Fatalf("cards = %+v", s.recorded.cards)
	}

	s.checker.text = `{"trips":[],"note":"extra"}`
	if result := s.run(); result.ErrorKind == "" {
		t.Fatalf("an unknown field was accepted: %+v", result)
	}
}

func TestScanSendsAtMostTenTripsPerRun(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	var found []map[string]any
	for index := range 14 {
		found = append(found, scanTripJSON(fmt.Sprintf("Trip %d", index), fmt.Sprintf("REF%03d", index), 10+index, 12+index))
	}
	s.checker.text = scanReplyJSON(t, found...)
	s.run()
	if len(s.recorded.cards) != 10 {
		t.Fatalf("cards = %d, want 10", len(s.recorded.cards))
	}
}

func TestScanSaysOnceWhatChangedOnATrackedTrip(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15))
	s.run()
	if result, err := s.trips.Track(t.Context(), "alice", s.recorded.cards[0].ID); err != nil || result.Rejection != "" {
		t.Fatalf("track: %v %q", err, result.Rejection)
	}

	changed := scanTripJSON("Example trip", "ABC123", 10, 17)
	changed["bookings"] = append(changed["bookings"].([]map[string]any), map[string]any{
		"kind": "hotel", "title": "Example Hotel", "reference": "HOTEL1", "starts_at": instant(days(10)),
	})
	s.checker.text = scanReplyJSON(t, changed)
	s.run()
	if len(s.recorded.lines) != 1 || !strings.Contains(s.recorded.lines[0], "Example Hotel") || len(s.recorded.cards) != 1 {
		t.Fatalf("lines = %q, cards = %d", s.recorded.lines, len(s.recorded.cards))
	}
	s.run()
	if len(s.recorded.lines) != 1 {
		t.Fatalf("the same change was announced twice: %q", s.recorded.lines)
	}
}

func TestScanNamesTheRebookedFlight(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	roundTrip := func(title, number string, day int) map[string]any {
		found := scanTripJSON("Example trip", "ABC123", 10, 15)
		outbound := found["bookings"].([]map[string]any)[0]
		outbound["flight_number"] = "EX1"
		found["bookings"] = []map[string]any{outbound, {
			"kind": "flight", "title": title, "reference": "ABC123", "flight_number": number, "starts_at": instant(days(day)),
		}}
		return found
	}
	s.checker.text = scanReplyJSON(t, roundTrip("Return", "EX2", 15))
	s.run()
	if result, err := s.trips.Track(t.Context(), "alice", s.recorded.cards[0].ID); err != nil || result.Rejection != "" {
		t.Fatalf("track: %v %q", err, result.Rejection)
	}

	s.checker.text = scanReplyJSON(t, roundTrip("New return", "EX9", 14))
	s.run()
	s.run()
	if len(s.recorded.lines) != 1 || !strings.Contains(s.recorded.lines[0], "Rebooked: EX9 instead of EX2") || strings.Contains(s.recorded.lines[0], "Added") {
		t.Fatalf("lines = %q", s.recorded.lines)
	}
}

func scanBookingJSON(kind, title, reference string, startsAt time.Time) map[string]any {
	return map[string]any{"kind": kind, "title": title, "reference": reference, "starts_at": instant(startsAt)}
}

func (s *scanFixture) scanAndTrack(found map[string]any) trip.Trip {
	s.t.Helper()
	s.checker.text = scanReplyJSON(s.t, found)
	s.run()
	card := s.recorded.cards[len(s.recorded.cards)-1]
	tracked, err := s.trips.Track(s.t.Context(), "alice", card.ID)
	if err != nil || tracked.Rejection != "" {
		s.t.Fatalf("track: %v %q", err, tracked.Rejection)
	}
	return tracked.Trip
}

func TestScanTellsOnlyWhatChangedAndWhenItIs(t *testing.T) {
	t.Parallel()
	inTokyo := func(startDay, endDay int, bookings ...map[string]any) map[string]any {
		return map[string]any{
			"title": "Example trip", "destination": "Example City", "timezone": "Asia/Tokyo",
			"starts_at": instant(days(startDay)), "ends_at": instant(days(endDay)), "bookings": bookings,
		}
	}
	train := func(title string, startsAt time.Time) map[string]any {
		return scanBookingJSON("train", title, "RAIL42", startsAt)
	}
	flight := func(title, number string, startsAt time.Time) map[string]any {
		found := scanBookingJSON("flight", title, "ABC123", startsAt)
		found["flight_number"] = number
		return found
	}
	hotel := func(title string, startsAt time.Time) map[string]any {
		return scanBookingJSON("hotel", title, "HOTEL1", startsAt)
	}
	outbound, homeward := train("Train to Example City", days(3)), train("Train home", days(13))
	reworded := train("Return train from Example City", days(13))
	earlier := train("Earlier train home", days(12).Add(2*time.Hour))
	firstStay, secondStay := hotel("Example Hotel", days(3)), hotel("Example Hotel by the lake", days(8))
	stayReworded := hotel("Lakeside room, Example Hotel", days(8))
	homewardNoReference := scanBookingJSON("train", "Train home", "", days(13))
	rewordedNoReference := scanBookingJSON("train", "Return train from Example City", "", days(13))
	excursion := scanBookingJSON("train", "Train home", "", days(8))
	car := scanBookingJSON("car", "Rental car", "CAR777", days(11).Add(5*time.Hour))
	out, back := flight("Outbound", "EX1", days(3)), flight("Return", "EX7", days(13))

	for name, test := range map[string]struct {
		known, found map[string]any
		want         string
	}{
		"return train under another title":                                {inTokyo(3, 13, outbound, homeward), inTokyo(3, 13, outbound, reworded), ""},
		"return train alone under another title":                          {inTokyo(3, 13, outbound, homeward), inTokyo(12, 13, reworded), ""},
		"second stay under another title":                                 {inTokyo(3, 13, firstStay, secondStay), inTokyo(3, 13, firstStay, stayReworded), ""},
		"both stays in the other order":                                   {inTokyo(3, 13, firstStay, secondStay), inTokyo(3, 13, secondStay, firstStay), ""},
		"second stay alone":                                               {inTokyo(3, 13, firstStay, secondStay), inTokyo(8, 13, secondStay), ""},
		"return train tracked without its reference":                      {inTokyo(3, 13, outbound, homewardNoReference), inTokyo(3, 13, outbound, homeward), ""},
		"return train tracked without its reference, under another title": {inTokyo(3, 13, outbound, homewardNoReference), inTokyo(3, 13, outbound, reworded), ""},
		"return train found without its reference":                        {inTokyo(3, 13, outbound, homeward), inTokyo(3, 13, outbound, rewordedNoReference), ""},
		"train without a reference at another start":                      {inTokyo(3, 13, outbound, homeward), inTokyo(3, 13, outbound, homeward, excursion), `Updated trip "Example trip". Added: Train home, Fri 23 Oct 21:00.`},
		"flight number filled in":                                         {inTokyo(3, 13, flight("Outbound", "", days(3))), inTokyo(3, 13, out), ""},
		"partner code for the same flight":                                {inTokyo(3, 13, out), inTokyo(3, 13, flight("Partner flight", "ZZ701", days(3))), ""},
		"train moved":                                                     {inTokyo(3, 13, outbound, homeward), inTokyo(3, 13, outbound, earlier), `Updated trip "Example trip". New time: Earlier train home, now Tue 27 Oct 23:00, was Wed 28 Oct 21:00.`},
		"flight moved under its number":                                   {inTokyo(3, 13, out, back), inTokyo(3, 13, out, flight("Return", "EX7", days(12))), `Updated trip "Example trip". New time: Return, now Tue 27 Oct 21:00, was Wed 28 Oct 21:00.`},
		"flight rebooked":                                                 {inTokyo(3, 13, out, back), inTokyo(3, 13, out, flight("New return", "EX9", days(12))), `Updated trip "Example trip". Rebooked: EX9 instead of EX7, Tue 27 Oct 21:00.`},
		"booking added after midnight in the zone":                        {inTokyo(3, 13, outbound, homeward), inTokyo(3, 13, outbound, homeward, car), `Updated trip "Example trip". Added: Rental car, Tue 27 Oct 02:00.`},
		"two bookings added":                                              {inTokyo(3, 13, outbound, homeward), inTokyo(3, 13, outbound, homeward, firstStay, car), `Updated trip "Example trip". Added: Example Hotel, Sun 18 Oct 21:00; Rental car, Tue 27 Oct 02:00.`},
		"trip longer":                                                     {inTokyo(3, 13, outbound, homeward), inTokyo(3, 15, outbound, homeward), `Updated trip "Example trip": now 18 Oct 2026 to 30 Oct 2026, was 18 Oct 2026 to 28 Oct 2026.`},
		"everything at once": {
			inTokyo(3, 13, out, back, outbound, homeward), inTokyo(3, 15, out, flight("New return", "EX9", days(12)), outbound, earlier, car),
			`Updated trip "Example trip": now 18 Oct 2026 to 30 Oct 2026, was 18 Oct 2026 to 28 Oct 2026` +
				`. Rebooked: EX9 instead of EX7, Tue 27 Oct 21:00` +
				`. New time: Earlier train home, now Tue 27 Oct 23:00, was Wed 28 Oct 21:00` +
				`. Added: Rental car, Tue 27 Oct 02:00.`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newScanFixture(t)
			s.scanAndTrack(test.known)

			s.checker.text = scanReplyJSON(t, test.found)
			result := s.runAs(true)
			if test.want == "" {
				if len(s.recorded.lines) != 0 || !result.Quiet || result.Text != "" {
					t.Errorf("lines = %q, result = %+v, want silence", s.recorded.lines, result)
				}
				return
			}
			if len(s.recorded.lines) != 1 || s.recorded.lines[0] != test.want {
				t.Errorf("lines = %q, want %q", s.recorded.lines, test.want)
			}
			if result.Text != "Updated 1 tracked trip; the change is above." {
				t.Errorf("result = %+v", result)
			}
			if s.run(); len(s.recorded.lines) != 1 {
				t.Errorf("the same change was announced twice: %q", s.recorded.lines)
			}
		})
	}
}

func TestScanMovesTheReminderInSilenceWhenOnlyTheCheckInChanged(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	tracked := s.scanAndTrack(scanTripJSON("Example trip", "ABC123", 10, 15))
	id := trip.ReminderID(tracked.ID, tracked.Bookings[0].ID)
	if at := s.reminders("alice")[id].RunAt; !at.Equal(days(9)) {
		t.Fatalf("reminder at %v, want %v", at, days(9))
	}

	changed := scanTripJSON("Example trip", "ABC123", 10, 15)
	changed["bookings"].([]map[string]any)[0]["check_in_at"] = instant(days(9).Add(5 * time.Hour))
	s.checker.text = scanReplyJSON(t, changed)
	if result := s.runAs(true); !result.Quiet || result.Text != "" || len(s.recorded.lines) != 0 {
		t.Fatalf("result = %+v, lines = %q", result, s.recorded.lines)
	}
	reminders := s.reminders("alice")
	if at := reminders[id].RunAt; len(reminders) != 1 || !at.Equal(days(9).Add(5*time.Hour)) {
		t.Fatalf("%d reminders, the booking's at %v, want one at %v", len(reminders), at, days(9).Add(5*time.Hour))
	}
}

func TestManualScanCountsOnlyTheTripsItToldAbout(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.scanAndTrack(scanTripJSON("Example trip", "ABC123", 10, 15))
	s.scanAndTrack(scanTripJSON("Second trip", "XYZ789", 20, 25))

	silent := scanTripJSON("Example trip", "ABC123", 10, 15)
	silent["bookings"].([]map[string]any)[0]["check_in_at"] = instant(days(9).Add(5 * time.Hour))
	s.checker.text = scanReplyJSON(t, silent, scanTripJSON("Second trip", "XYZ789", 20, 27))
	result := s.runAs(true)
	if result.Text != "Updated 1 tracked trip; the change is above." || len(s.recorded.lines) != 1 || !strings.Contains(s.recorded.lines[0], "Second trip") {
		t.Fatalf("result = %+v, lines = %q", result, s.recorded.lines)
	}
}

func TestFailedCardIsRetriedAndReported(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15))
	s.recorded.failCards = true
	if result := s.run(); result.Quiet || result.ErrorKind != "card" || result.Text == "" {
		t.Fatalf("result = %+v", result)
	}
	s.recorded.failCards = false
	s.clock.Set(start.Add(24 * time.Hour))
	if result := s.run(); !result.Quiet || len(s.recorded.cards) != 1 {
		t.Fatalf("retry: result = %+v, cards = %d", result, len(s.recorded.cards))
	}
	if !strings.Contains(s.checker.messages[1], "last 180 days") {
		t.Fatalf("a scan whose card failed narrowed the next one: %q", s.checker.messages[1])
	}
}

func TestScanNamesThreeContiguousCalendarWindows(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.clock.Set(time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC))
	s.checker.text = `{"trips":[]}`
	if result := s.run(); !result.Quiet {
		t.Fatalf("result = %+v", result)
	}
	for _, window := range []string{"2026-11-08 to 2027-01-06", "2027-01-07 to 2027-03-07", "2027-03-08 to 2027-05-06"} {
		if !strings.Contains(s.checker.messages[0], window) {
			t.Fatalf("the prompt does not name the window %s: %q", window, s.checker.messages[0])
		}
	}
}

func TestScanWindowFollowsTheLastSuccessfulScan(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text, s.checker.exhaust = `{"trips":[]}`, true

	if result := s.run(); !result.Quiet {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(s.checker.messages[0], "received in the last 180 days, with newer_than:180d") || s.checker.allowed[0] != 60 {
		t.Fatalf("first scan: %d calls, prompt %q", s.checker.allowed[0], s.checker.messages[0])
	}
	if last, found, err := s.store.LastTripScan(t.Context(), "alice"); err != nil || !found || !last.Equal(start) {
		t.Fatalf("recorded scan = %v %v %v", last, found, err)
	}

	s.clock.Set(start.Add(24 * time.Hour))
	s.run()
	if !strings.Contains(s.checker.messages[1], "received in the last 8 days, with newer_than:8d") || s.checker.allowed[1] != 40 {
		t.Fatalf("next day: %d calls, prompt %q", s.checker.allowed[1], s.checker.messages[1])
	}

	s.clock.Set(start.Add(24*time.Hour + 7*24*time.Hour + time.Minute))
	s.run()
	if !strings.Contains(s.checker.messages[2], "last 180 days") || s.checker.allowed[2] != 60 {
		t.Fatalf("after a week: %d calls, prompt %q", s.checker.allowed[2], s.checker.messages[2])
	}
}

func TestUnreadableOrFailedScanRecordsNothing(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = "I found a trip to Example City."
	if result := s.run(); result.ErrorKind != "unreadable" {
		t.Fatalf("result = %+v", result)
	}
	s.checker.text, s.checker.errorKind = "Connect your model subscription first.", "not_connected"
	if result := s.run(); result.Quiet || result.ErrorKind != "not_connected" || result.Text == "" {
		t.Fatalf("result = %+v", result)
	}
	if _, found, err := s.store.LastTripScan(t.Context(), "alice"); err != nil || found {
		t.Fatalf("a scan was recorded: %v %v", found, err)
	}
	s.checker.text, s.checker.errorKind = `{"trips":[]}`, ""
	s.clock.Set(start.Add(24 * time.Hour))
	s.run()
	if !strings.Contains(s.checker.messages[2], "last 180 days") {
		t.Fatalf("the scan after failures searched near: %q", s.checker.messages[2])
	}
}

func TestOneCalendarOnlyBookingKeepsTheTripFromMail(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	found := scanTripJSON("Example trip", "ABC123", 10, 15)
	found["bookings"] = append(found["bookings"].([]map[string]any), map[string]any{
		"kind": "other", "title": "Conference", "starts_at": instant(days(11)), "calendar_event_id": "event-1",
	})
	s.checker.text = scanReplyJSON(t, found)
	s.run()
	if len(s.recorded.cards) != 1 || s.recorded.cards[0].Source != trip.SourceMail {
		t.Fatalf("cards = %+v", s.recorded.cards)
	}
}

func TestProviderDomainsAreStrippedFromScannedText(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	found := scanTripJSON("Example trip", "ABC123", 10, 15)
	found["bookings"].([]map[string]any)[0]["title"] = "Example.com hotel"
	found["bookings"] = append(found["bookings"].([]map[string]any), map[string]any{
		"kind": "hotel", "title": "www.example.com", "reference": "HOTEL9", "starts_at": instant(days(11)),
	})
	s.checker.text = scanReplyJSON(t, found)
	s.run()
	if len(s.recorded.cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(s.recorded.cards))
	}
	bookings := s.recorded.cards[0].Bookings
	if bookings[0].Title != "hotel" || bookings[1].Title != "hotel" {
		t.Fatalf("titles = %q, %q", bookings[0].Title, bookings[1].Title)
	}
}

func TestManualScanSaysWhatItSent(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15), scanTripJSON("Second trip", "XYZ789", 20, 25))
	if result := s.runAs(true); result.Quiet || result.ErrorKind != "" || result.Text != "Found 2 new trips in your mail and calendar; their cards are above." {
		t.Fatalf("manual run with finds = %+v", result)
	}
	if result := s.runAs(true); !result.Quiet || result.Text != "" {
		t.Fatalf("manual run with nothing new = %+v", result)
	}

	if result, err := s.trips.Track(t.Context(), "alice", s.recorded.cards[0].ID); err != nil || result.Rejection != "" {
		t.Fatalf("track: %v %q", err, result.Rejection)
	}
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 17))
	if result := s.runAs(true); result.Text != "Updated 1 tracked trip; the change is above." || len(s.recorded.lines) != 1 {
		t.Fatalf("manual run with an update = %+v, lines %q", result, s.recorded.lines)
	}

	s.checker.text = scanReplyJSON(t, scanTripJSON("Third trip", "NEW001", 30, 33))
	if result := s.run(); !result.Quiet || result.Text != "" || len(s.recorded.cards) != 3 {
		t.Fatalf("scheduled run with a find = %+v, cards %d", result, len(s.recorded.cards))
	}
}

func TestScanWithoutMailOffersCardsAndKeepsTheWindowFar(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.mail.unreadable.Store(true)
	found := scanTripJSON("Example trip", "", 10, 15)
	found["bookings"].([]map[string]any)[0]["calendar_event_id"] = "event-1"
	s.checker.text = scanReplyJSON(t, found)
	if result := s.run(); !result.Quiet || len(s.recorded.cards) != 1 {
		t.Fatalf("result = %+v, cards %d", result, len(s.recorded.cards))
	}
	if _, recorded, err := s.store.LastTripScan(t.Context(), "alice"); err != nil || recorded {
		t.Fatalf("a scan without mail was recorded: %v %v", recorded, err)
	}

	s.mail.unreadable.Store(false)
	s.clock.Set(start.Add(24 * time.Hour))
	s.run()
	if !strings.Contains(s.checker.messages[1], "last 180 days") {
		t.Fatalf("the scan after one without mail searched near: %q", s.checker.messages[1])
	}
	s.clock.Set(start.Add(48 * time.Hour))
	s.run()
	if !strings.Contains(s.checker.messages[2], "last 8 days") {
		t.Fatalf("the scan after one with mail searched far: %q", s.checker.messages[2])
	}
}

func TestManualScanClaimsNoUpdateItCouldNotSend(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15))
	s.run()
	if result, err := s.trips.Track(t.Context(), "alice", s.recorded.cards[0].ID); err != nil || result.Rejection != "" {
		t.Fatalf("track: %v %q", err, result.Rejection)
	}
	s.recorded.failLines = true
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 17))
	if result := s.runAs(true); !result.Quiet || result.Text != "" {
		t.Fatalf("manual run with an unsent update = %+v", result)
	}
}

func TestScanKeepsTheFlightNumberOfAFlightAndDropsABadOne(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	good := scanTripJSON("Example trip", "ABC123", 10, 15)
	good["bookings"].([]map[string]any)[0]["flight_number"] = "ex 0123"
	bad := scanTripJSON("Other trip", "DEF456", 20, 25)
	bad["bookings"].([]map[string]any)[0]["flight_number"] = "see attached"
	hotel := scanTripJSON("Third trip", "GHI789", 30, 35)
	hotel["bookings"].([]map[string]any)[0]["kind"] = "hotel"
	hotel["bookings"].([]map[string]any)[0]["flight_number"] = "EX123"
	s.checker.text = scanReplyJSON(t, good, bad, hotel)

	s.run()
	if !strings.Contains(s.checker.messages[0], `"flight_number"`) {
		t.Fatalf("the prompt does not ask for the flight number: %q", s.checker.messages[0])
	}
	if len(s.recorded.cards) != 3 {
		t.Fatalf("cards = %d, want 3: a bad flight number must not cost the trip", len(s.recorded.cards))
	}
	want := map[string]string{"Example trip": "EX123", "Other trip": "", "Third trip": ""}
	for _, card := range s.recorded.cards {
		if got := card.Bookings[0].FlightNumber; got != want[card.Title] {
			t.Errorf("%s: flight number = %q, want %q", card.Title, got, want[card.Title])
		}
	}
}

func TestRescanAddsAFlightNumberAndKeepsItWhenTheNextFindsNone(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15))
	s.run()
	tracked, err := s.trips.Track(t.Context(), "alice", s.recorded.cards[0].ID)
	if err != nil || tracked.Rejection != "" {
		t.Fatalf("track: %v %q", err, tracked.Rejection)
	}
	number := func() string {
		t.Helper()
		planned, err := s.store.ListTrips(t.Context(), "alice", trip.StatusPlanned)
		if err != nil || len(planned) != 1 || len(planned[0].Bookings) != 1 {
			t.Fatalf("planned = %+v %v", planned, err)
		}
		return planned[0].Bookings[0].FlightNumber
	}
	if got := number(); got != "" {
		t.Fatalf("number before = %q", got)
	}

	withNumber := scanTripJSON("Example trip", "ABC123", 10, 15)
	withNumber["bookings"].([]map[string]any)[0]["flight_number"] = "ex 0123"
	s.checker.text = scanReplyJSON(t, withNumber)
	s.runAs(true)
	if got := number(); got != "EX123" {
		t.Fatalf("number after a scan that found it = %q, want EX123", got)
	}

	s.checker.text = scanReplyJSON(t, scanTripJSON("Example trip", "ABC123", 10, 15))
	s.runAs(true)
	if got := number(); got != "EX123" {
		t.Fatalf("number after a scan that found none = %q, want EX123", got)
	}
}

type failingDetails struct{}

func (failingDetails) PersonalDetails(context.Context, string) (personal.Details, error) {
	return personal.Details{}, errors.New("database unavailable")
}

// The scan's reply has its placeholders resolved, so a trip found in a booking mail can carry the
// user's own saved phone.
func TestScanStoresNoTripHoldingTheUsersOwnDetails(t *testing.T) {
	t.Parallel()
	s := newScanFixture(t)
	if err := s.store.SetPersonalDetail(t.Context(), "alice", personal.Phone, "+31 6 12345678"); err != nil {
		t.Fatal(err)
	}
	withPhone := scanTripJSON("Example trip", "PHONE1", 10, 15)
	withPhone["bookings"].([]map[string]any)[0]["title"] = "Hotel, guest phone 06 12345678"
	s.checker.text = scanReplyJSON(t, withPhone, scanTripJSON("Other trip", "PLAIN1", 20, 25))
	s.run()
	if len(s.recorded.cards) != 1 || s.recorded.cards[0].Title != "Other trip" {
		t.Fatalf("cards = %+v", s.recorded.cards)
	}
	suggested, err := s.store.ListTrips(t.Context(), "alice", trip.StatusSuggested)
	if err != nil || len(suggested) != 1 || suggested[0].Title != "Other trip" {
		t.Fatalf("suggested = %+v %v", suggested, err)
	}

	checker, recorded := &scriptedChecker{text: scanReplyJSON(t, scanTripJSON("Third trip", "THIRD1", 30, 35))}, &recorder{}
	failing := trip.ScanJobType(checker, s.store, s.mail, s.trips, failingDetails{}, recorded, recorded, nil, s.clock.Now, slog.New(slog.DiscardHandler))
	location, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failing.Handler.Run(t.Context(), schedule.Occurrence{
		RunID: "run", PrincipalID: "alice", JobID: schedule.TripsJobID("alice"), JobName: schedule.TripsName,
		Config: trip.ScanConfig(), ScheduledFor: s.clock.Now(), Location: location,
	}); err == nil {
		t.Fatal("a scan that could not read the details succeeded")
	}
	if len(recorded.cards) != 0 {
		t.Fatalf("a scan that could not read the details offered %+v", recorded.cards)
	}
}
