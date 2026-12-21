package wiring

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connectors/flights"
	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/notify"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

// departs is when the made-up flight EX123 is scheduled to leave Example City (XAA, Lisbon time,
// UTC in November) for Other City (XBB, Athens time, UTC+2); it lands at 17:55 UTC.
var (
	departs = time.Date(2026, 11, 9, 13, 40, 0, 0, time.UTC)
	arrives = time.Date(2026, 11, 9, 17, 55, 0, 0, time.UTC)
)

// fakeLeg is what the fake AeroDataBox reports for EX123 right now.
type fakeLeg struct {
	status   string
	revised  time.Time
	arrival  time.Time
	runway   time.Time
	gate     string
	terminal string
	live     bool
	divertTo bool
	// departureScheduled and arrivalScheduled replace the leg's schedule when set.
	departureScheduled time.Time
	arrivalScheduled   time.Time
	arrivalRunway      time.Time
}

// flightProvider stands in for AeroDataBox at its HTTP boundary: it answers lookups of EX123 for
// its origin-local day, or for its arrival's day when asked for either end, from the current
// fakeLeg, can fail or hang, and counts what it was asked.
type flightProvider struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	leg    fakeLeg
	// others are more legs under the number on the day, answered before leg.
	others []fakeLeg
	fail   bool
	hang   bool
	asked  []string
	// now is the fixture's clock, which times each request.
	now   func() time.Time
	times []time.Time
	// arrived hears of each request as it arrives, when set.
	arrived chan struct{}
}

func newFlightProvider(t *testing.T) *flightProvider {
	p := &flightProvider{t: t, leg: fakeLeg{status: "Expected", live: true, gate: "", terminal: "1"}}
	p.server = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.server.Close)
	return p
}

func (p *flightProvider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.asked = append(p.asked, r.URL.Path+"?"+r.URL.Query().Get("dateLocalRole"))
	if p.now != nil {
		p.times = append(p.times, p.now())
	}
	leg, others, fail, hang, arrived := p.leg, p.others, p.fail, p.hang, p.arrived
	p.mu.Unlock()
	if arrived != nil {
		arrived <- struct{}{}
	}
	if hang {
		<-r.Context().Done()
		return
	}
	if fail {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	parts := strings.Split(r.URL.Path, "/")
	designator, day := parts[len(parts)-2], parts[len(parts)-1]
	onDay := departs.Format(time.DateOnly) == day ||
		r.URL.Query().Get("dateLocalRole") == "Both" && arrives.In(athens(p.t)).Format(time.DateOnly) == day
	if designator != "EX123" || !onDay {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var answer []any
	for _, other := range others {
		answer = append(answer, other.json())
	}
	_ = json.NewEncoder(w).Encode(append(answer, leg.json()))
}

func (p *flightProvider) set(change func(*fakeLeg)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(&p.leg)
}

func (p *flightProvider) failing(fail bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail = fail
}

func (p *flightProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked)
}

func (p *flightProvider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// offsets are when each request came, as minutes from the departure.
func (p *flightProvider) offsets() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	offsets := make([]int, 0, len(p.times))
	for _, at := range p.times {
		offsets = append(offsets, int(at.Sub(departs).Minutes()))
	}
	return offsets
}

func athens(t *testing.T) *time.Location {
	location, err := time.LoadLocation("Europe/Athens")
	if err != nil {
		t.Fatal(err)
	}
	return location
}

func (l fakeLeg) json() map[string]any {
	at := func(instant time.Time) map[string]string {
		return map[string]string{"utc": instant.UTC().Format("2006-01-02 15:04Z"), "local": instant.Format("2006-01-02 15:04Z07:00")}
	}
	quality := []string{"Basic"}
	if l.live {
		quality = append(quality, "Live")
	}
	scheduled := departs
	if !l.departureScheduled.IsZero() {
		scheduled = l.departureScheduled
	}
	departure := map[string]any{
		"airport":       map[string]string{"iata": "XAA", "name": "Example City International", "municipalityName": "Example City", "timeZone": "Europe/Lisbon"},
		"scheduledTime": at(scheduled), "terminal": l.terminal, "quality": quality,
	}
	if l.gate != "" {
		departure["gate"] = l.gate
	}
	if !l.revised.IsZero() {
		departure["revisedTime"] = at(l.revised)
	}
	if !l.runway.IsZero() {
		departure["runwayTime"] = at(l.runway)
	}
	destination := map[string]string{"iata": "XBB", "name": "Other City Airport", "municipalityName": "Other City", "timeZone": "Europe/Athens"}
	if l.divertTo {
		destination = map[string]string{"iata": "XCC", "name": "Third City Airport", "municipalityName": "Third City", "timeZone": "Europe/Athens"}
	}
	arrival := map[string]any{"airport": destination, "scheduledTime": at(arrives), "quality": quality}
	if !l.arrival.IsZero() {
		arrival["predictedTime"] = at(l.arrival)
	}
	if !l.arrivalScheduled.IsZero() {
		arrival["scheduledTime"] = at(l.arrivalScheduled)
	}
	if !l.arrivalRunway.IsZero() {
		arrival["runwayTime"] = at(l.arrivalRunway)
	}
	return map[string]any{"number": "EX 123", "status": l.status, "codeshareStatus": "IsOperator", "airline": map[string]string{"name": "Example Air"},
		"departure": departure, "arrival": arrival}
}

type flightClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *flightClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *flightClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

type scanSwitch struct {
	mu  sync.Mutex
	off map[string]bool
}

func (s *scanSwitch) ScanEnabled(_ context.Context, principalID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.off[principalID], nil
}

type tabMessage struct {
	principalID, tripID, text string
	urgent                    bool
}

// tabSender records what reaches each trip's tab.
type tabSender struct {
	mu   sync.Mutex
	sent []tabMessage
}

func (s *tabSender) Send(ctx context.Context, principalID, tripID, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, tabMessage{principalID, tripID, text, notify.From(ctx) == notify.Urgent})
	return nil
}

func (s *tabSender) TripTab(context.Context, string, string) (int64, error) { return 0, nil }

// flightTexts are the flight messages sent so far, without trip notices.
func (s *tabSender) flightTexts(principalID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var texts []string
	for _, message := range s.sent {
		if message.principalID == principalID && strings.HasSuffix(message.text, flights.Attribution) {
			texts = append(texts, message.text)
		}
	}
	return texts
}

// urgent says which of the principal's flight messages were sent with sound.
func (s *tabSender) urgent(principalID string) []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var urgent []bool
	for _, message := range s.sent {
		if message.principalID == principalID && strings.HasSuffix(message.text, flights.Attribution) {
			urgent = append(urgent, message.urgent)
		}
	}
	return urgent
}

// tripLanguage writes every message in the user's language as the 0146 rewrite would: each line
// marked, its numbers kept. While hold is set it waits until released or the rewrite gives up.
type tripLanguage struct {
	mu      sync.Mutex
	hold    chan struct{}
	waiting chan struct{}
	once    sync.Once
	// sample is the user's latest message, none when empty.
	sample string
	calls  int
}

func (l *tripLanguage) LatestMessage(context.Context, string, int64, bool) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sample, l.sample != "", nil
}

func (l *tripLanguage) setSample(sample string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sample = sample
}

func (l *tripLanguage) rewrites() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func (l *tripLanguage) RewriteAlertLike(ctx context.Context, _, _, text string) (string, error) {
	l.mu.Lock()
	l.calls++
	hold, waiting := l.hold, l.waiting
	l.mu.Unlock()
	if hold != nil {
		l.once.Do(func() { close(waiting) })
		select {
		case <-hold:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = "NL " + line
	}
	return strings.Join(lines, "\n"), nil
}

type flightFixture struct {
	t        *testing.T
	ctx      context.Context
	clock    *flightClock
	provider *flightProvider
	store    *sqlite.Store
	path     string
	sender   *tabSender
	scan     *scanSwitch
	language *tripLanguage
	// tripLanguage puts the flight messages in the user's language.
	tripLanguage *trip.Language
	switches     *integration.Switches
	service      *flights.Service
	loop         *trip.Loop
}

func newFlightFixture(t *testing.T, monthly, resetDay int) *flightFixture {
	t.Helper()
	f := &flightFixture{t: t, ctx: t.Context(), clock: &flightClock{now: departs.Add(-48 * time.Hour)}, provider: newFlightProvider(t),
		path: filepath.Join(t.TempDir(), "home-agent.db"), sender: &tabSender{}, scan: &scanSwitch{off: map[string]bool{}}, language: &tripLanguage{sample: "Hoe laat vertrekt mijn vlucht?"}}
	f.provider.now = f.clock.Now
	f.store = testutil.OpenStore(t, f.path)
	t.Cleanup(func() { _ = f.store.Close() })
	if err := f.store.BootstrapConfiguredPrincipals(f.ctx, []identity.ConfiguredPrincipal{
		{ID: "alice", DisplayName: "Alice", TelegramUserID: 101},
		{ID: "bob", DisplayName: "Bob", TelegramUserID: 102},
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var err error
	if f.switches, err = integration.NewSwitches(f.store, logger); err != nil {
		t.Fatal(err)
	}
	f.service, err = flights.NewService(flights.Config{
		APIKey: "test-key", MonthlyUnits: monthly, QuotaResetDay: resetDay, Zone: time.UTC, BaseURL: f.provider.server.URL,
		Now: f.clock.Now, Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}, f.store, f.switches, logger)
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := schedule.NewService(schedule.Config{Zone: "Europe/Lisbon", Now: f.clock.Now}, f.store, f.store, struct{ conversation.Deliverer }{}, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	trips, err := trip.NewService(trip.Config{Now: f.clock.Now}, f.store, trip.NewScheduleReminders(scheduler), logger)
	if err != nil {
		t.Fatal(err)
	}
	if f.tripLanguage, err = trip.NewLanguage(f.sender, f.language, f.language, f.store, logger); err != nil {
		t.Fatal(err)
	}
	f.tripLanguage.SetLanguages(f.store)
	tracking, err := trip.NewFlights(trip.FlightsConfig{Now: f.clock.Now, Language: f.tripLanguage, Attribution: flights.Attribution},
		f.store, f.store, f.store, tripFlights{service: f.service}, f.scan, f.sender, trip.NewFlightNotices(), logger)
	if err != nil {
		t.Fatal(err)
	}
	if f.loop, err = trip.NewLoop(trip.LoopConfig{Now: f.clock.Now, Flights: tracking}, trips, nil, f.sender, logger); err != nil {
		t.Fatal(err)
	}
	return f
}

// addTrip plans a trip to Other City for the principal with one flight booking of EX123 at the
// stored instant, in the trip's zone.
func (f *flightFixture) addTrip(principalID, id string, booked time.Time) {
	f.t.Helper()
	created := f.clock.Now()
	if err := f.store.AddTrip(f.ctx, trip.Trip{
		ID: id, PrincipalID: principalID, Title: "Other City", Destination: "Other City",
		StartsAt: departs.Add(-2 * time.Hour), EndsAt: departs.Add(96 * time.Hour), Zone: "Europe/Athens",
		Status: trip.StatusPlanned, Source: trip.SourceChat, CreatedAt: created, UpdatedAt: created,
		Bookings: []trip.Booking{{ID: id[:4] + "b001", Kind: trip.KindFlight, Title: "Flight to Other City", FlightNumber: "EX123", StartsAt: booked}},
	}); err != nil {
		f.t.Fatal(err)
	}
}

// at runs one loop cycle at the instant and waits for its lookup and messages.
func (f *flightFixture) at(instant time.Time) {
	f.t.Helper()
	f.clock.Set(instant)
	// A cycle starts at most one lookup, so one runs per trip at each instant: every leg due then
	// is served, as the minute-long cycles of the real loop would within the cache's lifetime.
	for range 2 {
		f.loop.Cycle(f.ctx)
		f.loop.Wait()
	}
}

// walk runs the cycles every five minutes from one instant to another, both included, calling
// step first at each.
func (f *flightFixture) walk(from, to time.Time, step func(time.Time)) {
	f.t.Helper()
	for at := from; !at.After(to); at = at.Add(5 * time.Minute) {
		if step != nil {
			step(at)
		}
		f.at(at)
	}
}

func stripped(texts []string) []string {
	out := make([]string, 0, len(texts))
	for _, text := range texts {
		lines := strings.Split(strings.TrimSuffix(text, "\n"+flights.Attribution), "\n")
		for index, line := range lines {
			lines[index] = strings.TrimPrefix(line, "NL ")
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

// A leg is looked up thirteen times from its match to twenty minutes after it lands, never outside
// its window: the match, D−6h (D−12h falls at night at the origin), D−3h, every quarter hour from
// D−2h to D−15, D+30, and A+20; the baseline of an on-time flight is silent, and a 45-minute delay is told once, in
// the tab's language with the source line untranslated after it.
func TestFlightTrackingFollowsALegOnItsSlotsAndTellsADelayOnce(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-48*time.Hour), departs.Add(-38*time.Hour-5*time.Minute), nil)
	if f.provider.count() != 0 {
		t.Fatalf("looked up before the window: %v", f.provider.requests())
	}
	f.walk(departs.Add(-38*time.Hour), arrives.Add(3*time.Hour), func(at time.Time) {
		if at.Equal(departs.Add(-4 * time.Hour)) {
			f.provider.set(func(leg *fakeLeg) { leg.revised = departs.Add(45 * time.Minute) })
		}
		if at.Equal(departs.Add(-100 * time.Minute)) {
			// A wobble of ten minutes around the reported delay says nothing.
			f.provider.set(func(leg *fakeLeg) { leg.revised = departs.Add(55 * time.Minute) })
		}
		if at.Equal(departs.Add(50 * time.Minute)) {
			f.provider.set(func(leg *fakeLeg) { leg.status, leg.runway = "EnRoute", departs.Add(56*time.Minute) })
		}
		if at.Equal(arrives.Add(10 * time.Minute)) {
			f.provider.set(func(leg *fakeLeg) { leg.status = "Arrived" })
		}
	})
	requests := f.provider.requests()
	if len(requests) != 13 || requests[0] != "/flights/number/EX123/2026-11-09?Both" || requests[1] != "/flights/number/EX123/2026-11-09?Departure" {
		t.Fatalf("lookups = %v", requests)
	}
	texts := f.sender.flightTexts("alice")
	if want := []string{"EX123 Example City → Other City: departure delayed 45 min, now 14:25 (was 13:40)."}; !slices.Equal(stripped(texts), want) {
		t.Fatalf("messages = %q", texts)
	}
	if !strings.HasPrefix(texts[0], "NL ") || !strings.HasSuffix(texts[0], "\n"+flights.Attribution) {
		t.Fatalf("message not in the tab's language with the source after: %q", texts[0])
	}
	sent, err := f.store.ListSentUpdates(f.ctx, "alice", "aaaa0001", 10)
	if err != nil || len(sent) != 1 || sent[0].Source != trip.UpdateSourceFlight || !strings.HasPrefix(sent[0].Reference, "EX123|2026-11-09|departure|") {
		t.Fatalf("sent log = %+v %v", sent, err)
	}

	// A week after the leg ended, its lookup and its messages' text are gone; the identifiers stay.
	f.at(arrives.Add(8 * 24 * time.Hour))
	state, found, err := f.store.LoadFlightState(f.ctx, "alice", "aaaa0001", "aaaab001")
	if err != nil || !found || string(state.Lookup) != "{}" || state.Day != "2026-11-09" || state.Origin != "XAA" {
		t.Fatalf("state after a week = %+v %v %v", state, found, err)
	}
	if sent, _ := f.store.ListSentUpdates(f.ctx, "alice", "aaaa0001", 10); len(sent) != 1 || sent[0].Text != "" {
		t.Fatalf("sent log after a week = %+v", sent)
	}
}

// Each change is told once on the slot that finds it: a gate going B7, B12, B7, B12 gives three
// lines, then a possible cancellation, a return to on time, and a diversion, which alone arrives
// with sound.
func TestFlightTrackingTellsEachChangeOnce(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	steps := []struct {
		at     time.Time
		change func(*fakeLeg)
	}{
		{departs.Add(-38 * time.Hour), func(leg *fakeLeg) { leg.gate = "B7" }},
		{departs.Add(-6 * time.Hour), func(leg *fakeLeg) { leg.gate = "B12" }},
		{departs.Add(-3 * time.Hour), func(leg *fakeLeg) { leg.gate, leg.revised = "B7", departs.Add(30*time.Minute) }},
		{departs.Add(-90 * time.Minute), func(leg *fakeLeg) { leg.gate, leg.status = "B12", "CanceledUncertain" }},
		{departs.Add(-45 * time.Minute), func(leg *fakeLeg) { leg.revised, leg.status = departs.Add(5*time.Minute), "Boarding" }},
		{departs.Add(-15 * time.Minute), nil},
		{departs.Add(30 * time.Minute), func(leg *fakeLeg) {
			leg.status, leg.runway, leg.divertTo = "Diverted", departs.Add(10*time.Minute), true
		}},
	}
	for _, step := range steps {
		if step.change != nil {
			f.provider.set(step.change)
		}
		f.at(step.at)
	}
	want := []string{
		"EX123: gate B12 (was B7), terminal 1.",
		"EX123 Example City → Other City: departure delayed 30 min, now 14:10 (was 13:40).\nEX123: gate B7 (was B12), terminal 1.",
		"EX123 may be cancelled. Check the airline's app.\nEX123: gate B12 (was B7), terminal 1.",
		"EX123 is back on time: departs 13:45.",
		"EX123 is diverted to Third City (XCC).",
	}
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, want) {
		t.Fatalf("messages =\n%q\nwant\n%q", got, want)
	}
	// Only the diversion sounds.
	if urgent := f.sender.urgent("alice"); !slices.Equal(urgent, []bool{false, false, false, false, true}) {
		t.Fatalf("urgent = %v", urgent)
	}
}

// A cancellation is told at once and ends the tracking of the leg.
func TestFlightTrackingStopsAfterACancellation(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.at(departs.Add(-38 * time.Hour))
	f.provider.set(func(leg *fakeLeg) { leg.status = "Canceled" })
	f.walk(departs.Add(-6*time.Hour), arrives.Add(time.Hour), nil)
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, []string{"EX123 is cancelled. Check the airline's app for rebooking."}) || f.provider.count() != 2 {
		t.Fatalf("messages %q, lookups %d", got, f.provider.count())
	}
}

// An outbound booking typed as its local time in the trip's zone, the destination's, is two hours
// off as an instant, and still matches its leg on the first lookup; one stored as a true instant
// matches too. Two users on one flight, stepped to the same slot, cost one lookup.
func TestFlightTrackingMatchesBookingsInEitherZoneAndSharesLookups(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	typed := time.Date(2026, 11, 9, 13, 40, 0, 0, athens(t))
	f.addTrip("alice", "aaaa0001", typed)
	f.addTrip("bob", "bbbb0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(-6*time.Hour), nil)
	for _, owner := range []struct{ principal, trip, booking string }{{"alice", "aaaa0001", "aaaab001"}, {"bob", "bbbb0001", "bbbbb001"}} {
		state, found, err := f.store.LoadFlightState(f.ctx, owner.principal, owner.trip, owner.booking)
		if err != nil || !found || state.Day != "2026-11-09" || state.Origin != "XAA" || state.Destination != "XBB" {
			t.Fatalf("%s's state = %+v %v %v", owner.principal, state, found, err)
		}
	}
	// One match and one D−6h lookup, each shared by both trips.
	if requests := f.provider.requests(); len(requests) != 2 || requests[1] != "/flights/number/EX123/2026-11-09?Departure" {
		t.Fatalf("lookups = %v", requests)
	}
}

// Nothing is looked up for an owner whose Trips scan is off or who turned Flight status off.
func TestFlightTrackingNeedsTheScanAndTheSwitch(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.addTrip("bob", "bbbb0001", departs)
	f.scan.off["alice"] = true
	if err := f.switches.SetEnabled(f.ctx, "bob", flights.Switch, false); err != nil {
		t.Fatal(err)
	}
	f.walk(departs.Add(-38*time.Hour), departs.Add(-37*time.Hour), nil)
	if f.provider.count() != 0 {
		t.Fatalf("lookups = %v", f.provider.requests())
	}
}

// A leg the provider has no live data for is looked up a day and three hours ahead only, and says
// so once.
func TestFlightTrackingLooksAScheduleOnlyLegUpTwice(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.provider.set(func(leg *fakeLeg) { leg.live = false })
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), arrives.Add(time.Hour), nil)
	if got := stripped(f.sender.flightTexts("alice")); f.provider.count() != 2 || !slices.Equal(got, []string{"EX123: no live status for this flight; check the airline's app."}) {
		t.Fatalf("lookups %d, messages %q", f.provider.count(), got)
	}
}

// A failed lookup from three hours before departure, with the last successful one 45 minutes or
// more old, gives one line, and failures after it none.
func TestFlightTrackingSaysOnceWhenItCannotCheck(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.at(departs.Add(-38 * time.Hour))
	f.provider.failing(true)
	f.walk(departs.Add(-6*time.Hour), departs.Add(45*time.Minute), nil)
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, []string{"Flight status for EX123 could not be checked; check the airline's app."}) {
		t.Fatalf("messages = %q", got)
	}
}

// A spent allowance pauses every lookup until the period turns, tells each user with a flight in
// the window once, and the tracking resumes once it has turned.
func TestFlightTrackingPausesWhenTheAllowanceIsSpent(t *testing.T) {
	// The period turns at 00:00 UTC on the 9th, the day the flight leaves.
	f := newFlightFixture(t, 340, 9)
	start, _ := flights.NewBudget(340, 9).Period(departs.Add(-38 * time.Hour))
	if refused, err := f.store.ReserveFlightUnits(f.ctx, start.Format(time.DateOnly), 340, []flights.UnitLimit{{Scope: flights.ScopeAll, Limit: 340}}); err != nil || refused != "" {
		t.Fatal(refused, err)
	}
	f.addTrip("alice", "aaaa0001", departs)
	f.addTrip("bob", "bbbb0001", departs)
	turns := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	f.walk(departs.Add(-38*time.Hour), turns.Add(-5*time.Minute), nil)
	paused := "Flight tracking is paused until Mon 9 Nov: the household's free flight-status allowance for this month is used up. Check the airline's app."
	for _, principal := range []string{"alice", "bob"} {
		if got := stripped(f.sender.flightTexts(principal)); !slices.Equal(got, []string{paused}) {
			t.Fatalf("%s's messages = %q", principal, got)
		}
	}
	if f.provider.count() != 0 {
		t.Fatalf("lookups while paused = %v", f.provider.requests())
	}
	f.walk(turns, departs.Add(-3*time.Hour), nil)
	// The match, shared by both trips, then D−6h and D−3h.
	if f.provider.count() != 3 {
		t.Fatalf("lookups after the period turned = %v", f.provider.requests())
	}
	if got := f.sender.flightTexts("alice"); len(got) != 1 {
		t.Fatalf("alice's messages after the period turned = %q", got)
	}
}

// When the budget left cannot cover the slots still ahead, the quarter hours D−105, D−75, and D−45
// go first, then D−12h, D−6h, D+30, D−2h, D−90, and D−30; the match, D−3h, D−60, D−15, and A+20
// are kept.
func TestFlightTrackingDropsSlotsWhenTheBudgetIsShort(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	start, _ := flights.NewBudget(340, 1).Period(departs)
	// 330 units are already spent, so 10 are left: five lookups for the thirteen slots.
	if refused, err := f.store.ReserveFlightUnits(f.ctx, start.Format(time.DateOnly), 330, []flights.UnitLimit{{Scope: flights.ScopeAll, Limit: 340}}); err != nil || refused != "" {
		t.Fatal(refused, err)
	}
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), arrives.Add(time.Hour), nil)
	if f.provider.count() != 5 {
		t.Fatalf("lookups = %d, want the match, D-3h, D-60, D-15, and A+20", f.provider.count())
	}
}

// A rewrite that hangs holds up no lookup, and shutdown during a lookup returns promptly.
func TestFlightTrackingIsNotHeldUpByARewriteOrAShutdown(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.at(departs.Add(-38 * time.Hour))
	release := make(chan struct{})
	waiting := make(chan struct{})
	f.language.mu.Lock()
	f.language.hold, f.language.waiting = release, waiting
	f.language.mu.Unlock()
	f.provider.set(func(leg *fakeLeg) { leg.revised = departs.Add(45 * time.Minute) })
	arrived := make(chan struct{}, 10)
	f.provider.mu.Lock()
	f.provider.arrived = arrived
	f.provider.mu.Unlock()
	stopping, stop := context.WithCancel(f.ctx)
	f.clock.Set(departs.Add(-6 * time.Hour))
	f.loop.Cycle(stopping)
	<-arrived
	<-waiting
	// The message about the delay is stuck in its rewrite, its lookup stored, when the loop that
	// ran it is told to stop: it is still sent.
	stop()
	// The next slot's lookup runs all the same, and its own message waits behind the first.
	f.provider.set(func(leg *fakeLeg) { leg.revised = departs.Add(90 * time.Minute) })
	f.clock.Set(departs.Add(-3 * time.Hour))
	f.loop.Cycle(f.ctx)
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("no lookup ran while a rewrite hung")
	}
	close(release)
	f.loop.Wait()
	want := []string{
		"EX123 Example City \u2192 Other City: departure delayed 45 min, now 14:25 (was 13:40).",
		"EX123 Example City \u2192 Other City: departure delayed 90 min, now 15:10 (was 14:25).",
	}
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, want) {
		t.Fatalf("messages after the rewrite was released = %q", got)
	}

	f.provider.mu.Lock()
	f.provider.hang = true
	f.provider.mu.Unlock()
	ctx, cancel := context.WithCancel(f.ctx)
	f.clock.Set(departs.Add(-90 * time.Minute))
	f.loop.Cycle(ctx)
	<-arrived
	cancel()
	done := make(chan struct{})
	go func() {
		f.loop.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waited for the lookup")
	}
}

// A cancellation the match finds is told and kept in the sent log, as one a later slot finds is.
func TestFlightTrackingRecordsACancellationFoundAtTheMatch(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.provider.set(func(leg *fakeLeg) { leg.status = "Canceled" })
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(-37*time.Hour), nil)
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, []string{"EX123 is cancelled. Check the airline's app for rebooking."}) {
		t.Fatalf("messages = %q", got)
	}
	sent, err := f.store.ListSentUpdates(f.ctx, "alice", "aaaa0001", 10)
	if err != nil || len(sent) != 1 || !strings.HasPrefix(sent[0].Reference, "EX123|2026-11-09|status|") {
		t.Fatalf("sent log = %+v %v", sent, err)
	}
}

// A lookup without a gate between two with one compares the gate with the one last told: the same
// gate says nothing, another one names the gate last told.
func TestFlightTrackingComparesAReturningGateWithTheLastOneTold(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.at(departs.Add(-38 * time.Hour))
	for _, step := range []struct {
		at   time.Time
		gate string
	}{
		{departs.Add(-3 * time.Hour), "B7"},
		{departs.Add(-90 * time.Minute), ""},
		{departs.Add(-45 * time.Minute), "B7"},
		{departs.Add(-15 * time.Minute), "B9"},
	} {
		f.provider.set(func(leg *fakeLeg) { leg.gate = step.gate })
		f.at(step.at)
	}
	want := []string{"EX123: gate B7, terminal 1.", "EX123: gate B9 (was B7), terminal 1."}
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, want) {
		t.Fatalf("messages = %q", got)
	}
}

// An expected arrival that keeps moving later costs at most one more lookup after A+20 min, and
// the leg ends by twelve hours after its scheduled arrival.
func TestFlightTrackingEndsALegWhoseArrivalKeepsMoving(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(time.Hour), nil)
	before := f.provider.count()
	f.provider.set(func(leg *fakeLeg) { leg.status, leg.runway = "EnRoute", departs })
	f.walk(departs.Add(time.Hour+5*time.Minute), arrives.Add(14*time.Hour), func(at time.Time) {
		f.provider.set(func(leg *fakeLeg) { leg.arrival = at.Add(30 * time.Minute) })
	})
	if extra := f.provider.count() - before; extra < 1 || extra > 2 {
		t.Fatalf("lookups after departure = %d, want A+20 and at most one more", extra)
	}
	state, _, err := f.store.LoadFlightState(f.ctx, "alice", "aaaa0001", "aaaab001")
	if err != nil || state.EndedAt.IsZero() || state.EndedAt.After(arrives.Add(12*time.Hour+5*time.Minute)) {
		t.Fatalf("state = %+v %v", state, err)
	}
}

// A gate the provider has at the match is not told then, a day ahead; it is told on the first
// lookup within twelve hours of departure, D−6h, since D−12h falls at night at the origin.
func TestFlightTrackingTellsAFirstGateWithinTwelveHours(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.provider.set(func(leg *fakeLeg) { leg.gate = "B7" })
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(-6*time.Hour-5*time.Minute), nil)
	if got := f.sender.flightTexts("alice"); len(got) != 0 {
		t.Fatalf("messages before D-6h = %q", got)
	}
	f.at(departs.Add(-6 * time.Hour))
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, []string{"EX123: gate B7, terminal 1."}) {
		t.Fatalf("messages at D-6h = %q", got)
	}
}

// A leg the provider reports as landed before it left, with a landing time from the day before, is
// still followed as one that has not left: its gate and its delay are told, it is looked up on
// every slot to D−15, and it ends only after A+20.
func TestFlightTrackingDoesNotTakeALandingBeforeDepartureAtItsWord(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.provider.set(func(leg *fakeLeg) {
		leg.status, leg.arrivalRunway, leg.gate, leg.revised = "Arrived", departs.Add(-40*time.Hour), "B7", departs.Add(30*time.Minute)
	})
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), arrives.Add(3*time.Hour), nil)
	want := []string{
		"EX123 Example City → Other City: departure delayed 30 min, now 14:10 (was 13:40).",
		"EX123: gate B7, terminal 1.",
	}
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, want) {
		t.Fatalf("messages = %q", got)
	}
	if f.provider.count() != 13 {
		t.Fatalf("lookups at %v, want 13", f.provider.offsets())
	}
	state, _, err := f.store.LoadFlightState(f.ctx, "alice", "aaaa0001", "aaaab001")
	if err != nil || state.EndedAt.Before(arrives.Add(20*time.Minute)) {
		t.Fatalf("state = %+v %v", state, err)
	}
}

// A runway departure time still ahead of the lookup is not a departure: the delay and the gate are
// told. Once the leg really leaves, it ends after A+20 as before.
func TestFlightTrackingIgnoresARunwayTimeAhead(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), arrives.Add(3*time.Hour), func(at time.Time) {
		switch {
		case at.Equal(departs.Add(-3 * time.Hour)):
			f.provider.set(func(leg *fakeLeg) {
				leg.runway, leg.revised, leg.gate = departs.Add(5*time.Minute), departs.Add(30*time.Minute), "B7"
			})
		case at.Equal(departs.Add(35 * time.Minute)):
			f.provider.set(func(leg *fakeLeg) { leg.status, leg.runway = "EnRoute", departs.Add(32*time.Minute) })
		}
	})
	want := []string{"EX123 Example City → Other City: departure delayed 30 min, now 14:10 (was 13:40).\nEX123: gate B7, terminal 1."}
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, want) {
		t.Fatalf("messages = %q", got)
	}
	state, _, err := f.store.LoadFlightState(f.ctx, "alice", "aaaa0001", "aaaab001")
	if err != nil || !state.EndedAt.Equal(arrives.Add(20*time.Minute)) || f.provider.count() != 13 {
		t.Fatalf("state = %+v %v, lookups at %v", state, err, f.provider.offsets())
	}
}

// Another flight under the same number from the same origin later that day, answered first and
// cancelled, is not taken for the stored leg.
func TestFlightTrackingFollowsTheStoredLegAmongTwo(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.provider.mu.Lock()
	f.provider.others = []fakeLeg{{status: "Canceled", live: true, terminal: "1", departureScheduled: departs.Add(6 * time.Hour), arrivalScheduled: arrives.Add(6 * time.Hour)}}
	f.provider.mu.Unlock()
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(-3*time.Hour), func(at time.Time) {
		if at.Equal(departs.Add(-3 * time.Hour)) {
			f.provider.set(func(leg *fakeLeg) { leg.revised = departs.Add(45 * time.Minute) })
		}
	})
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, []string{"EX123 Example City → Other City: departure delayed 45 min, now 14:25 (was 13:40)."}) {
		t.Fatalf("messages = %q", got)
	}
}

// An evening flight's D−12h falls in the day at its origin and is looked up too.
func TestFlightTrackingLooksAnEveningFlightUpTwelveHoursAhead(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	evening := departs.Add(6 * time.Hour)
	f.provider.set(func(leg *fakeLeg) { leg.departureScheduled, leg.arrivalScheduled = evening, arrives.Add(6*time.Hour) })
	f.addTrip("alice", "aaaa0001", evening)
	f.walk(evening.Add(-38*time.Hour), evening.Add(-6*time.Hour-5*time.Minute), nil)
	if offsets := f.provider.offsets(); !slices.Equal(offsets, []int{(-38*60 + 6*60), (-12*60 + 6*60)}) {
		t.Fatalf("lookups at %v minutes from the morning departure", offsets)
	}
}

// From two hours before departure a lookup runs every quarter hour: a gate the provider has from
// D−80 is told at D−75, and a cancellation from D−40 at D−30, with sound, which the gate is not.
func TestFlightTrackingTellsAGateAndACancellationWithinAQuarterHour(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(-15*time.Minute), func(at time.Time) {
		switch {
		case at.Equal(departs.Add(-80 * time.Minute)):
			f.provider.set(func(leg *fakeLeg) { leg.gate = "B7" })
		case at.Equal(departs.Add(-40 * time.Minute)):
			f.provider.set(func(leg *fakeLeg) { leg.status = "Canceled" })
		case at.Equal(departs.Add(-75*time.Minute)) && len(f.sender.flightTexts("alice")) != 0:
			t.Fatalf("gate told before D-75: %q", f.sender.flightTexts("alice"))
		case at.Equal(departs.Add(-30*time.Minute)) && len(f.sender.flightTexts("alice")) != 1:
			t.Fatalf("messages before D-30 = %q", f.sender.flightTexts("alice"))
		}
	})
	want := []string{"EX123: gate B7, terminal 1.", "EX123 is cancelled. Check the airline's app for rebooking."}
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, want) {
		t.Fatalf("messages = %q", got)
	}
	if urgent := f.sender.urgent("alice"); !slices.Equal(urgent, []bool{false, true}) {
		t.Fatalf("urgent = %v", urgent)
	}
	if offsets := f.provider.offsets(); offsets[len(offsets)-1] != -30 {
		t.Fatalf("lookups at %v, want the last at D-30", offsets)
	}
}

// Lookups failing from D−100 after a success at D−105 say the flight could not be checked once
// the last success is 45 minutes old, at D−60, and once only.
func TestFlightTrackingSaysItCannotCheckByTime(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.addTrip("alice", "aaaa0001", departs)
	f.walk(departs.Add(-38*time.Hour), departs.Add(45*time.Minute), func(at time.Time) {
		switch {
		case at.Equal(departs.Add(-100 * time.Minute)):
			f.provider.failing(true)
		case at.Equal(departs.Add(-60*time.Minute)) && len(f.sender.flightTexts("alice")) != 0:
			t.Fatalf("told before D-60: %q", f.sender.flightTexts("alice"))
		}
	})
	if got := stripped(f.sender.flightTexts("alice")); !slices.Equal(got, []string{"Flight status for EX123 could not be checked; check the airline's app."}) {
		t.Fatalf("messages = %q", got)
	}
}

// A short budget drops the quarter hours D−105, D−75, and D−45 first, then D−12h, D−6h, D+30, D−2h,
// D−90, and D−30, and keeps the match, D−3h, D−60, D−15, and A+20.
func TestFlightTrackingDropsSlotsInOrder(t *testing.T) {
	landed := int(arrives.Add(20 * time.Minute).Sub(departs).Minutes())
	for _, tc := range []struct {
		left int
		want []int
	}{
		{20, []int{-38 * 60, -6 * 60, -180, -120, -90, -60, -30, -15, 30, landed}},
		{16, []int{-38 * 60, -180, -120, -90, -60, -30, -15, landed}},
		{12, []int{-38 * 60, -180, -60, -30, -15, landed}},
	} {
		f := newFlightFixture(t, 340, 1)
		start, _ := flights.NewBudget(340, 1).Period(departs)
		if refused, err := f.store.ReserveFlightUnits(f.ctx, start.Format(time.DateOnly), 340-tc.left, []flights.UnitLimit{{Scope: flights.ScopeAll, Limit: 340}}); err != nil || refused != "" {
			t.Fatal(refused, err)
		}
		f.addTrip("alice", "aaaa0001", departs)
		f.walk(departs.Add(-38*time.Hour), arrives.Add(time.Hour), nil)
		if got := f.provider.offsets(); !slices.Equal(got, tc.want) {
			t.Fatalf("with %d units left, lookups at %v, want %v", tc.left, got, tc.want)
		}
	}
}

// russianDelay is the delay and gate message of EX123 at D−3h in Russian.
const russianDelay = "EX123 Example City → Other City: вылет задерживается на 45 мин, теперь в 14:25 (было 13:40).\nEX123: выход B7, терминал 1."

// delayAndGate makes the provider report a 45-minute delay and gate B7 from D−3h, and walks the leg
// to D−3h.
func (f *flightFixture) delayAndGate() {
	f.t.Helper()
	f.walk(departs.Add(-38*time.Hour), departs.Add(-3*time.Hour), func(at time.Time) {
		if at.Equal(departs.Add(-3 * time.Hour)) {
			f.provider.set(func(leg *fakeLeg) { leg.revised, leg.gate = departs.Add(45*time.Minute), "B7" })
		}
	})
}

// A user whose latest message is mostly Cyrillic, however short, gets every line in Russian with no
// rewrite; the source line stays English and last, and the sent log keeps the English text.
func TestFlightMessagesFollowACyrillicSampleWithoutARewrite(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.language.setSample("Когда вылет?")
	f.addTrip("alice", "aaaa0001", departs)
	f.delayAndGate()
	if got := f.sender.flightTexts("alice"); !slices.Equal(got, []string{russianDelay + "\n" + flights.Attribution}) {
		t.Fatalf("messages = %q", got)
	}
	if calls := f.language.rewrites(); calls != 0 {
		t.Fatalf("rewrites = %d", calls)
	}
	sent, err := f.store.ListSentUpdates(f.ctx, "alice", "aaaa0001", 10)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	for _, update := range sent {
		logged = append(logged, update.Text)
	}
	slices.Sort(logged)
	if want := []string{"EX123 Example City → Other City: departure delayed 45 min, now 14:25 (was 13:40).", "EX123: gate B7, terminal 1."}; !slices.Equal(logged, want) {
		t.Fatalf("sent log = %q", logged)
	}
}

// A user who never wrote gets the language they chose, Russian or English, with no rewrite.
func TestFlightMessagesWithoutASampleFollowTheChosenLanguage(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	f.language.setSample("")
	if err := f.store.SaveLanguage(f.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	f.addTrip("alice", "aaaa0001", departs)
	f.addTrip("bob", "bbbb0001", departs)
	f.delayAndGate()
	if got := f.sender.flightTexts("alice"); !slices.Equal(got, []string{russianDelay + "\n" + flights.Attribution}) {
		t.Fatalf("alice's messages = %q", got)
	}
	english := "EX123 Example City → Other City: departure delayed 45 min, now 14:25 (was 13:40).\nEX123: gate B7, terminal 1."
	if got := f.sender.flightTexts("bob"); !slices.Equal(got, []string{english + "\n" + flights.Attribution}) {
		t.Fatalf("bob's messages = %q", got)
	}
	if calls := f.language.rewrites(); calls != 0 {
		t.Fatalf("rewrites = %d", calls)
	}
}

// A Latin-script sample gets the rewrite; one that hangs past its limit sends the chosen language's
// text instead of the English one.
func TestFlightMessagesFallBackToTheChosenLanguageWhenTheRewriteHangs(t *testing.T) {
	f := newFlightFixture(t, 340, 1)
	if err := f.store.SaveLanguage(f.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	f.tripLanguage.SetRewriteLimit(100 * time.Millisecond)
	f.language.mu.Lock()
	f.language.hold, f.language.waiting = make(chan struct{}), make(chan struct{})
	f.language.mu.Unlock()
	f.addTrip("alice", "aaaa0001", departs)
	f.delayAndGate()
	if got := f.sender.flightTexts("alice"); !slices.Equal(got, []string{russianDelay + "\n" + flights.Attribution}) {
		t.Fatalf("messages = %q", got)
	}
	if calls := f.language.rewrites(); calls != 1 {
		t.Fatalf("rewrites = %d", calls)
	}
}

// The pause line follows the same rule as the flight lines, while the flight tool's refusal stays
// English for the model.
func TestFlightPauseLineFollowsTheUsersLanguage(t *testing.T) {
	f := newFlightFixture(t, 340, 9)
	start, _ := flights.NewBudget(340, 9).Period(departs.Add(-38 * time.Hour))
	if refused, err := f.store.ReserveFlightUnits(f.ctx, start.Format(time.DateOnly), 340, []flights.UnitLimit{{Scope: flights.ScopeAll, Limit: 340}}); err != nil || refused != "" {
		t.Fatal(refused, err)
	}
	f.language.setSample("Когда вылет?")
	f.addTrip("alice", "aaaa0001", departs)
	f.at(departs.Add(-38 * time.Hour))
	want := "Отслеживание рейсов приостановлено до пн 9 ноя: бесплатный лимит проверок статуса рейсов на этот месяц исчерпан. Проверь в приложении авиакомпании.\n" + flights.Attribution
	if got := f.sender.flightTexts("alice"); !slices.Equal(got, []string{want}) {
		t.Fatalf("messages = %q", got)
	}
	_, err := f.service.Lookup(f.ctx, flights.Request{Designator: "EX123", Day: "2026-11-09", Role: flights.RoleDeparture, Purpose: flights.PurposeTool, PrincipalID: "alice"})
	if err == nil || !strings.HasPrefix(err.Error(), "Flight tracking is paused until Mon 9 Nov") {
		t.Fatalf("tool refusal = %v", err)
	}
}
