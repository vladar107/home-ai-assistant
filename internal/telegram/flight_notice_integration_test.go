package telegram

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

// scheduleOnlyGateway stands in for AeroDataBox with a flight it has no live data for, which the
// first lookup of the leg tells the trip's tab about.
func scheduleOnlyGateway(t *testing.T) string {
	t.Helper()
	fixture, err := os.ReadFile("../connectors/flights/testdata/delayed.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture = regexp.MustCompile(`,\s*"Live"`).ReplaceAll(fixture, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// A flight message is written by code from the provider's data, so the next chat turn is told of
// it without counting as having read outside content.
func TestFlightMessageReachesTheNextTurnAsAHouseholdNotice(t *testing.T) {
	t.Parallel()
	departs := time.Date(2026, 11, 9, 13, 40, 0, 0, time.UTC)
	runtime := newControlledRuntime()
	clock := newTestClock(t, departs.Add(-40*time.Hour).Format(time.RFC3339))
	base := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, topics: true, flights: scheduleOnlyGateway(t)})
	base.tabs.icons = append(slices.Clone(testTopicIcons), TopicIcon{Emoji: "✈️", CustomEmojiID: tripIconID})
	base.provision("alice", "account-alice")
	base.start()
	receive(t, base.ctx, base.registrations)
	receive(t, base.ctx, base.registrations)
	h := &tripTabHarness{conversationHarness: base, runtime: runtime, clock: clock, trips: base.trips, notifier: base.tripNotifier}
	planned := h.addTripFrom(trip.Draft{
		Title: "Example trip", Destination: "Other City", Zone: "Europe/Athens",
		StartsAt: departs.Add(-2 * time.Hour), EndsAt: departs.Add(96 * time.Hour),
		Bookings: []trip.Booking{{Kind: trip.KindFlight, Title: "Flight to Other City", FlightNumber: "EX123", StartsAt: departs}},
	})
	tab := h.wantTripTab("Example trip", planned.ID)
	prepared, err := h.scheduler.Prepare("alice", schedule.TripsName, schedule.TripScanType, schedule.Timing{Cron: schedule.TripsCron}, trip.ScanConfig())
	if err != nil {
		t.Fatal(err)
	}
	if created, err := h.scheduler.Create(h.ctx, schedule.TripsJobID("alice"), prepared); err != nil || !created {
		t.Fatalf("create the Trips job: %v %v", created, err)
	}

	// Checks for news and scans the walk starts find nothing.
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case call := <-runtime.calls:
				call.answer <- agentruntime.RunResult{Response: `{"updates":[]}`, Final: `{"updates":[]}`}
			case <-stop:
				return
			}
		}
	}()
	told := false
	for at := departs.Add(-40 * time.Hour); !told && at.Before(departs); at = at.Add(10 * time.Minute) {
		clock.Set(t, at.Format(time.RFC3339))
		for range 2 {
			h.assembly.TripLoop.Cycle(h.ctx)
			h.assembly.TripLoop.Wait()
		}
		for drained := false; !drained; {
			select {
			case message := <-h.messages:
				told = told || message.threadID == tab && strings.Contains(message.text, "EX123")
			default:
				drained = true
			}
		}
	}
	close(stop)
	<-stopped
	if !told {
		t.Fatal("no flight message reached the trip's tab")
	}

	h.push(textUpdate(1, 101, "is my flight on time?"))
	chat := receive(t, h.ctx, runtime.calls)
	if !strings.Contains(chat.request.Message, `flight status about their trip "Example trip"`) || !strings.Contains(chat.request.Message, "EX123") {
		t.Fatalf("chat turn message = %q", chat.request.Message)
	}
	chat.answer <- agentruntime.RunResult{Response: "Check the airline's app."}
	h.wantReply(101, 1, "Check the airline's app.")
	h.waitState(1, "delivered")
	if count := h.countRows(`SELECT count(*) FROM conversation_sessions WHERE principal_id = 'alice' AND external_at IS NOT NULL`); count != 0 {
		t.Fatalf("external sessions after a flight message = %d, want 0", count)
	}
}
