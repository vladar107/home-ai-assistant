package trip_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connectors/gmail"
	"github.com/vladar107/home-ai-assistant/internal/notify"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

// watchNight is 00:30 at home and at the trips' destination, more than eight hours after the
// fixture's first check, when no regular check runs before 08:00.
var watchNight = time.Date(2026, 10, 15, 23, 30, 0, 0, time.UTC)

var (
	quotedPhrase = regexp.MustCompile(`"[^"]*"`)
	afterFilter  = regexp.MustCompile(` after:(\d+)`)
)

// watchedMailbox is updateAccess with a search: it returns the messages received since the query's
// after: that hold one of its quoted phrases, oldest first. A query holding failing fails.
type watchedMailbox struct {
	*updateAccess
	searchMu sync.Mutex
	arrived  []gmail.Mail
	queries  []string
	failing  string
}

func (m *watchedMailbox) SearchMail(_ context.Context, _, query string, limit int) ([]gmail.MailRef, error) {
	m.searchMu.Lock()
	defer m.searchMu.Unlock()
	m.queries = append(m.queries, query)
	if m.failing != "" && strings.Contains(query, m.failing) {
		return nil, errors.New("the mailbox is unavailable")
	}
	after := searchedAfter(query)
	var found []gmail.MailRef
	for _, mail := range m.arrived {
		if !mail.Received.Before(after) && slices.ContainsFunc(phrases(query), func(phrase string) bool {
			return strings.Contains(mail.Subject+" "+mail.Text, phrase)
		}) {
			found = append(found, mail.MailRef)
		}
	}
	slices.SortStableFunc(found, func(a, b gmail.MailRef) int { return a.Received.Compare(b.Received) })
	return found[max(0, len(found)-limit):], nil
}

func (m *watchedMailbox) fails(queriesHolding string) {
	m.searchMu.Lock()
	defer m.searchMu.Unlock()
	m.failing = queriesHolding
}

func (m *watchedMailbox) searches() []string {
	m.searchMu.Lock()
	defer m.searchMu.Unlock()
	return slices.Clone(m.queries)
}

// deliver puts the message in the mailbox under the ID, received at the instant.
func (m *watchedMailbox) deliver(id string, received time.Time, mail gmail.Mail) {
	mail.MailRef = gmail.MailRef{Account: aliceMailbox, ID: id, Received: received}
	m.searchMu.Lock()
	m.arrived = append(m.arrived, mail)
	m.searchMu.Unlock()
	m.hold(id, mail)
}

func phrases(query string) []string {
	found := quotedPhrase.FindAllString(query, -1)
	for index := range found {
		found[index] = strings.Trim(found[index], `"`)
	}
	return found
}

func searchedAfter(query string) time.Time {
	match := afterFilter.FindStringSubmatch(quotedPhrase.ReplaceAllString(query, ""))
	if match == nil {
		return time.Time{}
	}
	seconds, _ := strconv.ParseInt(match[1], 10, 64)
	return time.Unix(seconds, 0)
}

// airlineMail is a provider's message naming the booking, whose text tells it from others.
func airlineMail(reference, text string) gmail.Mail {
	return gmail.Mail{From: "Example Air <desk@example.test>", Subject: "Your booking " + reference, Text: text}
}

// arrivedReader answers every turn on arrived mail with the same reply.
type arrivedReader struct {
	mu       sync.Mutex
	reply    string
	kind     string
	err      error
	messages []string
}

func (r *arrivedReader) RunExtract(_ context.Context, _, message string) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, message)
	return r.reply, r.kind, r.err
}

func (r *arrivedReader) answer(reply, kind string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reply, r.kind, r.err = reply, kind, err
}

func (r *arrivedReader) turns() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.messages)
}

// soundSender records each delivered message's trip and urgency beside its text.
type soundSender struct {
	*recordingSender
	soundMu sync.Mutex
	trips   []string
	sounds  []notify.Urgency
}

func (s *soundSender) Send(ctx context.Context, principalID, tripID, text string) error {
	if err := s.recordingSender.Send(ctx, principalID, tripID, text); err != nil {
		return err
	}
	s.soundMu.Lock()
	defer s.soundMu.Unlock()
	s.trips, s.sounds = append(s.trips, tripID), append(s.sounds, notify.From(ctx))
	return nil
}

func (s *soundSender) last() (tripID string, sound notify.Urgency) {
	s.soundMu.Lock()
	defer s.soundMu.Unlock()
	if len(s.trips) == 0 {
		return "", 0
	}
	return s.trips[len(s.trips)-1], s.sounds[len(s.sounds)-1]
}

type scanRequests struct {
	mu    sync.Mutex
	asked []string
}

func (s *scanRequests) RequestScan(_ context.Context, principalID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, principalID)
	return nil
}

func (s *scanRequests) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

type watchFixture struct {
	*updateFixture
	mailbox *watchedMailbox
	reader  *arrivedReader
	sounds  *soundSender
	scans   *scanRequests
}

// newWatchFixture is newUpdateFixture with the watch for booking mail on.
func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	u := newUpdateFixture(t)
	w := &watchFixture{updateFixture: u, mailbox: &watchedMailbox{updateAccess: u.access}, reader: &arrivedReader{reply: `{"updates":[]}`},
		sounds: &soundSender{recordingSender: u.sender}, scans: &scanRequests{}}
	w.restart()
	return w
}

// restart replaces the check and the loop with new ones on the same store, as a new process has.
func (w *watchFixture) restart() {
	w.t.Helper()
	home, err := time.LoadLocation(zone)
	if err != nil {
		w.t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if w.updates, err = trip.NewUpdates(trip.UpdatesConfig{Zone: home, Now: w.clock.Now, Scans: w.scans, Arrived: w.reader},
		w.store, w.store, w.checker, w.mailbox, w.sounds, w.notices, logger); err != nil {
		w.t.Fatal(err)
	}
	if w.loop, err = trip.NewLoop(trip.LoopConfig{Interval: time.Hour, Now: w.clock.Now, Updates: w.updates}, w.trips, nil, w.sounds, logger); err != nil {
		w.t.Fatal(err)
	}
}

// addChecked adds the trip and runs its first regular check, then moves the clock to watchNight.
func (w *watchFixture) addChecked(d trip.Draft) trip.Trip {
	w.t.Helper()
	planned := w.add(d)
	before := len(w.checker.turns())
	w.cycle()
	if got := len(w.checker.turns()); got != before+1 {
		w.t.Fatalf("regular checks = %d, want %d", got, before+1)
	}
	w.clock.Set(watchNight)
	return planned
}

// ago is an instant before the clock's.
func (w *watchFixture) ago(by time.Duration) time.Time { return w.clock.Now().Add(-by) }

func (w *watchFixture) sendFails(fail bool) {
	w.sender.mu.Lock()
	defer w.sender.mu.Unlock()
	w.sender.fail = fail
}

func (w *watchFixture) wantTurns(want int, when string) []string {
	w.t.Helper()
	got := w.reader.turns()
	if len(got) != want {
		w.t.Fatalf("%s: %d turns on arrived mail, want %d", when, len(got), want)
	}
	return got
}

// arrivedNews is an item of a reply on arrived mail, which has no account.
func arrivedNews(reference string, booking any, kind, text string) map[string]any {
	return map[string]any{"source": "mail", "origin": "Example Air", "reference": reference, "booking": booking, "kind": kind, "text": text}
}

func TestBookingMailAtNightReachesItsTripOnly(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	other := draft(2, 5, booking(trip.KindFlight, "Flight to Other City", "XYZ789", days(2), time.Time{}))
	other.Title = "Other trip"
	w.add(other)
	w.cycle()
	flight := booking(trip.KindFlight, "Flight to Example City", "ABC123", days(1), time.Time{})
	flight.FlightNumber = "EX123"
	planned := w.addChecked(draft(1, 8, flight, booking(trip.KindHotel, "Example Hotel", "HTL88231", days(1), time.Time{})))
	before := w.state(planned.ID)
	if before.LastAttemptAt.IsZero() || before.MailReadAt.IsZero() {
		t.Fatalf("state after the regular check = %+v", before)
	}

	w.mailbox.deliver("gm-1", w.ago(2*time.Minute), airlineMail("ABC123", "We rebooked you.\nYou now leave at 18:40."))
	w.reader.answer(updatesJSON(t, []map[string]any{arrivedNews("m1", 1, "changed", "The flight now leaves at 18:40.")}), "", nil)
	w.cycle()
	w.cycle()

	prompt := w.wantTurns(1, "one mail about one of two trips")[0]
	for _, part := range []string{"Example trip", "Message m1", "> We rebooked you.", "> You now leave at 18:40.", "Your booking ABC123", "Example Air"} {
		if !strings.Contains(prompt, part) {
			t.Errorf("the prompt lacks %q: %s", part, prompt)
		}
	}
	for _, part := range []string{"Other trip", "XYZ789", "gmail_", `"account"`, "newer_than", "gm-1"} {
		if strings.Contains(prompt, part) {
			t.Errorf("the prompt holds %q: %s", part, prompt)
		}
	}
	regular := w.checker.turns()
	if len(regular) != 2 {
		t.Fatalf("regular checks = %d, want the first two only", len(regular))
	}
	for name, text := range map[string]string{"arrived": prompt, "regular": regular[1]} {
		if !strings.Contains(text, `> Booking 1: flight "Flight to Example City", reference ABC123, flight EX123, starts `) ||
			!strings.Contains(text, `> Booking 2: hotel "Example Hotel", reference HTL88231, starts `) {
			t.Errorf("the %s prompt's booking lines: %s", name, text)
		}
	}
	want := "Example trip: news, not verified" + bullet + "Example Air (mail): The flight now leaves at 18:40."
	if got := w.news(); len(got) != 1 || got[0] != want {
		t.Fatalf("messages = %q, want [%q]", got, want)
	}
	if id, _ := w.sounds.last(); id != planned.ID {
		t.Fatalf("the news went to trip %q, want %q", id, planned.ID)
	}
	if sent, err := w.store.ListSentUpdates(t.Context(), "alice", planned.ID, 10); err != nil || len(sent) != 1 || sent[0].Reference != "gm-1" {
		t.Fatalf("sent = %+v %v, want the message's own ID", sent, err)
	}
	after := w.state(planned.ID)
	if !after.LastAttemptAt.Equal(before.LastAttemptAt) || !after.LastSuccessAt.Equal(before.LastSuccessAt) || !after.MailReadAt.Equal(before.MailReadAt) {
		t.Fatalf("the regular check's state moved from %+v to %+v", before, after)
	}
}

func TestMailIsSearchedEveryFifteenMinutesAfterAnOwedCheck(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.add(booked(1, 8))
	step := func(by time.Duration, checks, searches int) {
		t.Helper()
		w.later(by)
		w.cycle()
		if gotChecks, got := len(w.checker.turns()), len(w.mailbox.searches()); gotChecks != checks || got != searches {
			t.Fatalf("at %v: %d checks and %d searches, want %d and %d", w.clock.Now(), gotChecks, got, checks, searches)
		}
	}
	step(0, 1, 0)
	step(0, 1, 1)
	step(15*time.Minute-time.Second, 1, 1)
	step(time.Second, 1, 2)
	w.clock.Set(watchNight)
	step(0, 1, 3)
	step(15*time.Minute, 1, 4)
	w.clock.Set(time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)) // 09:00, when both are due
	step(0, 2, 4)
	step(0, 2, 5)
	w.wantTurns(0, "without mail")
}

func TestMailWithoutNewsForTheUserStartsNoTurn(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.add(booked(1, 8))
	w.mailbox.deliver("told", w.ago(time.Minute), airlineMail("ABC123", "Told by the regular check."))
	w.checker.set(updatesJSON(t, []map[string]any{news("mail", "Example Air", "told", "The gate changed.")}))
	w.cycle()
	if got := w.news(); len(got) != 1 {
		t.Fatalf("messages of the regular check = %q", got)
	}
	w.mailbox.deliver("other", w.ago(0), gmail.Mail{From: "shop@example.test", Subject: "Unrelated", Text: "Nothing about a booking."})
	sent := airlineMail("ABC123", "I asked them.")
	sent.Sent = true
	w.mailbox.deliver("sent", w.ago(0), sent)
	own := airlineMail("ABC123", "Note to self.")
	own.From = "Alice <" + aliceMailbox + ">"
	w.mailbox.deliver("own", w.ago(0), own)
	forward := airlineMail("ABC123", "See below.")
	forward.From, forward.Subject = "partner@example.test", "Fwd: Your booking ABC123"
	w.mailbox.deliver("forward", w.ago(0), forward)
	w.cycle()
	if got := w.mailbox.searches(); len(got) != 1 {
		t.Fatalf("searches = %d, want 1", len(got))
	}
	w.wantTurns(0, "mail the user already has")

	w.later(15 * time.Minute)
	w.mailbox.deliver("fresh", w.ago(time.Minute), airlineMail("ABC123", "Fresh text."))
	w.cycle()
	prompt := w.wantTurns(1, "fresh mail")[0]
	if !strings.Contains(prompt, "> Fresh text.") || strings.Contains(prompt, "Message m2") {
		t.Fatalf("the turn read more than the fresh mail: %s", prompt)
	}
	for range 3 {
		w.later(15 * time.Minute)
		w.cycle()
	}
	w.wantTurns(1, "mail that was read and held no news")
	if got := w.news(); len(got) != 1 {
		t.Fatalf("messages = %q", got)
	}
}

func TestATurnReadsFiveMessagesAndTheNextSearchTheSixth(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.addChecked(booked(1, 8))
	for index := range 6 {
		w.mailbox.deliver(fmt.Sprintf("gm-%d", index+1), w.ago(time.Duration(6-index)*time.Minute), airlineMail("ABC123", fmt.Sprintf("Text number %d.", index+1)))
	}
	w.cycle()
	first := w.wantTurns(1, "six messages at once")[0]
	for index := range 5 {
		if !strings.Contains(first, fmt.Sprintf("Message m%d\n", index+1)) || !strings.Contains(first, fmt.Sprintf("> Text number %d.", index+1)) {
			t.Fatalf("the turn lacks message %d: %s", index+1, first)
		}
	}
	if strings.Contains(first, "Text number 6.") {
		t.Fatalf("the turn holds a sixth message: %s", first)
	}
	w.later(15 * time.Minute)
	w.cycle()
	second := w.wantTurns(2, "the next search")[1]
	if !strings.Contains(second, "> Text number 6.") || strings.Contains(second, "Text number 5.") {
		t.Fatalf("the next turn = %s", second)
	}
	w.later(15 * time.Minute)
	w.cycle()
	w.wantTurns(2, "nothing left")
}

// Every answered turn counts, whether or not its mail was sent as news, across a restart too.
func TestATripGetsSixTurnsOnArrivedMailInADay(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]string{
		"no news":   `{"updates":[]}`,
		"news sent": updatesJSON(t, []map[string]any{arrivedNews("m1", 1, "changed", "The gate changed.")}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWatchFixture(t)
			w.addChecked(booked(1, 8))
			w.reader.answer(reply, "", nil)
			for index := range 8 {
				w.mailbox.deliver(fmt.Sprintf("gm-%d", index), w.ago(time.Minute), airlineMail("ABC123", "Gate change."))
				w.cycle()
				w.wantTurns(min(index+1, 6), fmt.Sprintf("message %d", index+1))
				if index == 3 {
					w.restart()
				}
				w.later(15 * time.Minute)
			}
			wantNews := 0
			if name == "news sent" {
				wantNews = 6
			}
			if got := w.news(); len(got) != wantNews {
				t.Fatalf("messages = %d, want %d", len(got), wantNews)
			}
			w.clock.Set(watchNight.Add(24*time.Hour + time.Minute))
			w.mailbox.deliver("next-day", w.ago(time.Minute), airlineMail("ABC123", "A new day."))
			w.cycle()
			if got := w.wantTurns(7, "a day after the first")[6]; !strings.Contains(got, "> A new day.") {
				t.Fatalf("turn = %s", got)
			}
		})
	}
}

// While no turn answers, or its news cannot be sent, the mail waits for a search after 30 minutes,
// an hour, and then every two hours, however often that is, and none of it counts towards the six
// turns of a day.
func TestAnOutageKeepsTheMailAndBacksOff(t *testing.T) {
	t.Parallel()
	reply := updatesJSON(t, []map[string]any{arrivedNews("m1", 1, "changed", "The flight now leaves at 18:40.")})
	for name, set := range map[string]func(w *watchFixture, down bool){
		"error kind": func(w *watchFixture, down bool) {
			kind := ""
			if down {
				kind = "runtime"
			}
			w.reader.answer(reply, kind, nil)
		},
		"error": func(w *watchFixture, down bool) {
			var err error
			if down {
				err = errors.New("no turn")
			}
			w.reader.answer(reply, "", err)
		},
		"failed send": func(w *watchFixture, down bool) {
			w.reader.answer(reply, "", nil)
			w.sendFails(down)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWatchFixture(t)
			w.addChecked(booked(1, 8))
			w.mailbox.deliver("gm-1", w.ago(time.Minute), airlineMail("ABC123", "You were rebooked."))
			set(w, true)
			w.cycle()
			w.wantTurns(1, "first attempt")
			for index, wait := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 2 * time.Hour} {
				w.later(wait - time.Minute)
				w.cycle()
				w.wantTurns(index+1, fmt.Sprintf("a minute before %v", wait))
				if index == 3 {
					set(w, false)
				}
				w.later(time.Minute)
				w.cycle()
				w.wantTurns(index+2, fmt.Sprintf("after %v", wait))
			}
			if got := w.news(); len(got) != 1 || !strings.Contains(got[0], "18:40") {
				t.Fatalf("messages = %q", got)
			}
			// One turn was answered, so five more are left, at the usual interval again.
			for index := range 6 {
				w.later(15 * time.Minute)
				w.mailbox.deliver(fmt.Sprintf("later-%d", index), w.ago(time.Minute), airlineMail("ABC123", "Another change."))
				w.cycle()
				w.wantTurns(5+min(index+1, 5), fmt.Sprintf("message %d after the outage", index+1))
			}
		})
	}
}

func TestAnUnreadableReplyOnArrivedMailIsTriedTwice(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.addChecked(booked(1, 8))
	w.mailbox.deliver("gm-1", w.ago(time.Minute), airlineMail("ABC123", "You were rebooked."))
	w.reader.answer("I found news about the trip.", "", nil)
	for range 10 {
		w.cycle()
		w.later(15 * time.Minute)
	}
	w.wantTurns(2, "a reply that is no JSON")
	if got := w.news(); len(got) != 0 {
		t.Fatalf("messages = %q", got)
	}
}

func TestAMessageThatCannotBeReadIsTriedTwiceAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.addChecked(booked(1, 8))
	w.mailbox.deliver("broken", w.ago(3*time.Minute), airlineMail("ABC123", "Broken."))
	w.mailbox.fail("broken", errors.New("malformed message"))
	w.mailbox.deliver("gone", w.ago(2*time.Minute), airlineMail("ABC123", "Gone."))
	w.mailbox.fail("gone", gmail.ErrMessageGone)
	w.mailbox.deliver("fine", w.ago(time.Minute), airlineMail("ABC123", "Fine."))
	for range 10 {
		w.cycle()
		w.later(15 * time.Minute)
	}
	if turn := w.wantTurns(1, "one readable message")[0]; !strings.Contains(turn, "> Fine.") {
		t.Fatalf("turn = %s", turn)
	}
	reads := map[string]int{}
	for _, id := range w.access.read() {
		reads[id]++
	}
	if reads["broken"] != 2 || reads["gone"] != 1 || reads["fine"] != 1 {
		t.Fatalf("reads = %v", reads)
	}
}

func TestAFailedMailSearchLosesNoMail(t *testing.T) {
	t.Parallel()
	for name, searchedBefore := range map[string]bool{"after a search that worked": true, "from the first search": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWatchFixture(t)
			w.addChecked(booked(1, 8))
			if searchedBefore {
				w.cycle()
				w.later(15 * time.Minute)
			}
			w.mailbox.deliver("gm-1", w.ago(2*time.Minute), airlineMail("ABC123", "You were rebooked."))
			w.mailbox.fails("after:")
			for range 3 {
				w.cycle()
				w.later(15 * time.Minute)
			}
			w.wantTurns(0, "while the search fails")
			w.mailbox.fails("")
			w.cycle()
			w.wantTurns(1, "once the search works")
		})
	}
}

func TestTheMailHorizonSurvivesARestart(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.addChecked(draft(1, 8, booking(trip.KindHotel, "Example Hotel", "ABC123", days(1), time.Time{})))
	w.mailbox.deliver("seen", w.ago(time.Minute), airlineMail("ABC123", "Seen text."))
	w.cycle()
	w.wantTurns(1, "before the restart")

	w.mailbox.deliver("while-down", w.clock.Now().Add(10*time.Minute), airlineMail("ABC123", "While down."))
	w.later(3 * time.Hour)
	w.restart()
	w.cycle()
	if turn := w.wantTurns(2, "after the restart")[1]; !strings.Contains(turn, "> While down.") || strings.Contains(turn, "Seen text.") {
		t.Fatalf("turn = %s", turn)
	}

	w.later(48 * time.Hour) // 03:30 at home again
	w.mailbox.deliver("two-days", w.ago(30*time.Hour), airlineMail("ABC123", "Too old."))
	w.mailbox.deliver("last-day", w.ago(23*time.Hour), airlineMail("ABC123", "Within a day."))
	w.restart()
	w.cycle()
	if turn := w.wantTurns(3, "after a long stop")[2]; !strings.Contains(turn, "> Within a day.") || strings.Contains(turn, "Too old.") {
		t.Fatalf("turn = %s", turn)
	}
}

func TestTheMailSearchNamesTheTripsBookings(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	flight := booking(trip.KindFlight, "Flight to Example City", "ABC123", days(1), time.Time{})
	flight.FlightNumber = "EX 123"
	long := booking(trip.KindFlight, "Onward flight", "", days(1), time.Time{})
	long.FlightNumber = "EXA4567"
	w.addChecked(draft(1, 8, flight, long,
		booking(trip.KindTrain, "Train", "TRN-5521", days(1), time.Time{}),
		booking(trip.KindHotel, "Example Hotel", "HTL88231", days(1), time.Time{}),
		booking(trip.KindHotel, "Small Hotel", "H-77", days(1), time.Time{})))
	w.cycle()
	got := w.mailbox.searches()
	if len(got) != 1 {
		t.Fatalf("searches = %q", got)
	}
	terms := phrases(got[0])
	slices.Sort(terms)
	want := []string{"ABC123", "EX123", "EX 123", "EX0123", "EX 0123", "EXA4567", "EXA 4567", "TRN-5521", "HTL88231"}
	slices.Sort(want)
	if !slices.Equal(terms, want) {
		t.Fatalf("terms = %q, want %q", terms, want)
	}
	for _, filter := range []string{"-category:promotions", "-in:sent"} {
		if !slices.Contains(strings.Fields(got[0]), filter) {
			t.Fatalf("the query lacks %q: %s", filter, got[0])
		}
	}
	if after := searchedAfter(got[0]); !after.Equal(watchNight.Add(-20 * time.Minute)) {
		t.Fatalf("the first search reaches back to %v, want 15 minutes and the overlap", after)
	}
	w.later(15 * time.Minute)
	w.cycle()
	if after := searchedAfter(w.mailbox.searches()[1]); !after.Equal(watchNight.Add(-5 * time.Minute)) {
		t.Fatalf("the second search reaches back to %v, want the first one's time less five minutes", after)
	}
}

func TestFlightsAndTrainsLeaveTheSearchADayAfterTheyStart(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.add(draft(1, 8,
		booking(trip.KindFlight, "Flight", "FLT111", days(1), time.Time{}),
		booking(trip.KindTrain, "Train", "TRN222", days(1), time.Time{}),
		booking(trip.KindFlight, "Return flight", "RET333", days(8).Add(-time.Hour), time.Time{}),
		booking(trip.KindHotel, "Hotel", "HTL444", days(1), time.Time{}),
		booking(trip.KindCar, "Car", "CAR555", days(1), time.Time{})))
	w.clock.Set(days(2).Add(-time.Minute))
	w.cycle()
	w.cycle()
	w.later(15 * time.Minute)
	w.cycle()
	got := w.mailbox.searches()
	if len(got) != 2 {
		t.Fatalf("searches = %q", got)
	}
	for index, want := range [][]string{{"CAR555", "FLT111", "HTL444", "RET333", "TRN222"}, {"CAR555", "HTL444", "RET333"}} {
		terms := phrases(got[index])
		slices.Sort(terms)
		if !slices.Equal(terms, want) {
			t.Fatalf("terms of search %d = %q, want %q", index+1, terms, want)
		}
	}
}

func TestATripIsNotWatchedWithoutTermsMailOrTheScan(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(w *watchFixture) trip.Draft{
		"no terms": func(*watchFixture) trip.Draft {
			return draft(1, 8, booking(trip.KindHotel, "Hotel", "H-77", days(1), time.Time{}))
		},
		"mail off": func(w *watchFixture) trip.Draft { w.access.mailOff.Store(true); return booked(1, 8) },
		"scan off": func(w *watchFixture) trip.Draft { w.access.scanOff.Store(true); return booked(1, 8) },
		"far off":  func(*watchFixture) trip.Draft { return booked(5, 8) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWatchFixture(t)
			w.add(prepare(w))
			for range 3 {
				w.cycle()
				w.later(15 * time.Minute)
			}
			if got := w.mailbox.searches(); len(got) != 0 {
				t.Fatalf("searches = %q", got)
			}
		})
	}
}

// Gmail's search takes at most 500 characters here, so many long references need several searches,
// and the horizon waits for all of them.
func TestManyReferencesAreSplitIntoSearches(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	var bookings []trip.Booking
	var want []string
	for index := range trip.MaximumBookings {
		reference := fmt.Sprintf("REF%02d", index) + strings.Repeat("X", trip.MaximumReferenceRunes-5)
		want = append(want, reference)
		bookings = append(bookings, booking(trip.KindHotel, fmt.Sprintf("Hotel %d", index), reference, days(1), time.Time{}))
	}
	w.addChecked(draft(1, 8, bookings...))
	w.cycle()
	queries := w.mailbox.searches()
	var got []string
	for _, query := range queries {
		if size := len([]rune(query)); size > 500 {
			t.Errorf("a query is %d characters: %s", size, query)
		}
		if !strings.Contains(query, "-category:promotions") || !strings.Contains(query, "-in:sent") || searchedAfter(query).IsZero() {
			t.Errorf("a query lacks a filter: %s", query)
		}
		got = append(got, phrases(query)...)
	}
	slices.Sort(got)
	if len(queries) < 2 || !slices.Equal(got, want) {
		t.Fatalf("%d queries name %q, want %q", len(queries), got, want)
	}

	w.later(15 * time.Minute)
	w.mailbox.deliver("first", w.ago(2*time.Minute), airlineMail(want[0], "About the first."))
	w.mailbox.deliver("last", w.ago(time.Minute), airlineMail(want[len(want)-1], "About the last."))
	w.mailbox.fails(want[len(want)-1])
	for range 3 {
		w.cycle()
		w.later(15 * time.Minute)
	}
	w.mailbox.fails("")
	w.cycle()
	turns := strings.Join(w.reader.turns(), "\n")
	if strings.Count(turns, "> About the first.") != 1 || strings.Count(turns, "> About the last.") != 1 {
		t.Fatalf("turns = %s", turns)
	}
}

func TestAReferenceCannotAddToTheMailSearch(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.addChecked(draft(1, 8,
		booking(trip.KindHotel, "Hotel", `AB12" } in:trash {"C34`, days(1), time.Time{}),
		booking(trip.KindHotel, "Other hotel", `HTL88231"`, days(1), time.Time{})))
	w.cycle()
	got := w.mailbox.searches()
	if len(got) != 1 || strings.Count(got[0], `"`) != 4 {
		t.Fatalf("searches = %q", got)
	}
	outside := strings.Join(strings.Fields(quotedPhrase.ReplaceAllString(got[0], " ")), " ")
	want := fmt.Sprintf("{ } after:%d -category:promotions -in:sent", watchNight.Add(-20*time.Minute).Unix())
	if outside != want {
		t.Fatalf("outside its phrases the query is %q, want %q", outside, want)
	}
	if !slices.Contains(phrases(got[0]), "HTL88231") {
		t.Fatalf("the reference is not searched for: %s", got[0])
	}
}

// Only a provider's mail that cancels a booking sounds, and only one that changes or cancels a
// flight asks for a scan, whichever check found it.
func TestWhatTripMailSoundsAndAsksForAScan(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		items                         []map[string]any
		wantSent, wantSound, wantScan bool
	}{
		"cancelled flight":       {items: []map[string]any{arrivedNews("m1", 1, "cancelled", "The flight is cancelled.")}, wantSent: true, wantSound: true, wantScan: true},
		"cancelled hotel":        {items: []map[string]any{arrivedNews("m1", 2, "cancelled", "The stay is cancelled.")}, wantSent: true, wantSound: true},
		"cancelled whole trip":   {items: []map[string]any{arrivedNews("m1", 0, "cancelled", "The event is cancelled.")}, wantSent: true},
		"cancelled past the end": {items: []map[string]any{arrivedNews("m1", 3, "cancelled", "Something is cancelled.")}, wantSent: true},
		"changed flight":         {items: []map[string]any{arrivedNews("m1", 1, "changed", "The flight leaves later.")}, wantSent: true, wantScan: true},
		"changed hotel":          {items: []map[string]any{arrivedNews("m1", 2, "changed", "The stay moved.")}, wantSent: true},
		"disrupted flight":       {items: []map[string]any{arrivedNews("m1", 1, "disrupted", "A strike hits the flight.")}, wantSent: true},
		"other":                  {items: []map[string]any{arrivedNews("m1", 1, "other", "Check in now.")}},
		"changed whole trip":     {items: []map[string]any{arrivedNews("m1", 0, "changed", "The venue moved.")}},
		"cancelled after another item of the message": {items: []map[string]any{
			arrivedNews("m1", 2, "changed", "The stay moved."), arrivedNews("m1", 1, "cancelled", "The flight is cancelled."),
		}, wantSent: true, wantSound: true, wantScan: true},
	} {
		for _, regular := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/regular=%v", name, regular), func(t *testing.T) {
				t.Parallel()
				w := newWatchFixture(t)
				planned := draft(1, 8,
					booking(trip.KindFlight, "Flight to Example City", "ABC123", days(1), time.Time{}),
					booking(trip.KindHotel, "Example Hotel", "HTL88231", days(1), time.Time{}))
				if regular {
					var items []map[string]any
					for _, item := range tc.items {
						items = append(items, map[string]any{"source": "mail", "origin": "Example Air", "reference": "gm-1", "account": aliceMailbox,
							"booking": item["booking"], "kind": item["kind"], "text": item["text"]})
					}
					w.checker.set(updatesJSON(t, items))
					w.add(planned)
				} else {
					w.addChecked(planned)
					w.mailbox.deliver("gm-1", w.ago(time.Minute), airlineMail("ABC123", "News."))
					w.reader.answer(updatesJSON(t, tc.items), "", nil)
				}
				w.cycle()
				if got := w.news(); (len(got) == 1) != tc.wantSent || len(got) > 1 {
					t.Fatalf("messages = %q, want one: %v", got, tc.wantSent)
				}
				if _, sound := w.sounds.last(); (sound == notify.Urgent) != tc.wantSound {
					t.Errorf("urgency = %v, want sound: %v", sound, tc.wantSound)
				}
				var want []string
				if tc.wantScan {
					want = []string{"alice"}
				}
				if got := w.scans.requests(); !slices.Equal(got, want) {
					t.Errorf("scans asked for = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestAWebPageOrUnsentNewsNeitherSoundsNorAsksForAScan(t *testing.T) {
	t.Parallel()
	w := newWatchFixture(t)
	w.checker.set(updatesJSON(t, []map[string]any{labelled("web", "page-1", 1, "cancelled")}))
	w.addChecked(booked(1, 8))
	if _, sound := w.sounds.last(); len(w.news()) != 1 || sound == notify.Urgent {
		t.Fatalf("messages = %q with urgency %v, want one silent", w.news(), sound)
	}
	w.mailbox.deliver("gm-1", w.ago(time.Minute), airlineMail("ABC123", "Rebooked."))
	w.reader.answer(updatesJSON(t, []map[string]any{arrivedNews("m1", 1, "changed", "The flight leaves later.")}), "", nil)
	w.sendFails(true)
	w.cycle()
	w.wantTurns(1, "a rebooking")
	if got := w.scans.requests(); len(got) != 0 {
		t.Fatalf("scans asked for = %q, want none", got)
	}
}
