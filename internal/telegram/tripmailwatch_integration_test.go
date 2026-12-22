package telegram

import (
	"strings"
	"testing"
	"time"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/testutil/googlesim"
)

// Mail naming a booking reaches the trip's tab at night through the application, from a turn
// without tools: a rebooking arrives without sound and a cancellation with it, and each queues an
// unattended Trips scan.
func TestBookingMailReachesTheTripsTabAtNight(t *testing.T) {
	t.Parallel()
	h := newTripUpdateHarness(t, false)
	link, err := h.google.BeginSignIn("alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.google.CompleteSignIn(h.ctx, "alice", h.mail.Consent(link, aliceMailbox, bothProducts)); err != nil {
		t.Fatal(err)
	}
	done := h.begin(mondayMorning)
	h.answerCheck("")
	receive(t, h.ctx, done)

	scans := func(condition string) int {
		return h.countRows(`SELECT count(*) FROM schedule_runs WHERE manual = 0 AND job_id = '` + schedule.TripsJobID("alice") + `'` + condition)
	}
	before := scans("")
	for index, mail := range []struct {
		at, id, body, kind, text string
		silent                   bool
	}{
		{"2026-09-29T01:00:00+02:00", "mail-1", "You now leave at 18:40.", "changed", "The flight now leaves at 18:40.", true},
		{"2026-09-29T01:15:00+02:00", "mail-2", "Your flight is cancelled.", "cancelled", "The flight is cancelled.", false},
	} {
		at, err := time.Parse(time.RFC3339, mail.at)
		if err != nil {
			t.Fatal(err)
		}
		h.mail.AddMailbox(aliceMailbox, googlesim.Message{ID: mail.id, ThreadID: mail.id, From: "Example Air <desk@air.example>", To: aliceMailbox,
			Subject: "Your booking ABC123", Snippet: mail.body, Labels: []string{"INBOX"}, Received: at.Add(-2 * time.Minute), PlainText: mail.body})
		done := h.begin(mail.at)
		call := receive(t, h.ctx, h.runtime.calls)
		if len(call.request.Tools.Definitions) != 0 || call.request.PrincipalID != "alice" || !strings.Contains(call.request.Message, "> "+mail.body) {
			t.Fatalf("turn on the mail = %q with %d tools", call.request.Message, len(call.request.Tools.Definitions))
		}
		reply := `{"updates":[{"source":"mail","origin":"Example Air","reference":"m1","booking":1,"kind":"` + mail.kind + `","text":"` + mail.text + `"}]}`
		call.answer <- agentruntime.RunResult{Response: reply, Final: reply}
		message := h.nextMessage()
		receive(t, h.ctx, done)
		if message.threadID != h.tab || message.text != "Conference: news, not verified"+updateBullet+"Example Air (mail): "+mail.text || message.silent != mail.silent {
			t.Fatalf("message = %+v, want it in tab %d with silent %v", message, h.tab, mail.silent)
		}
		if got := scans(""); got != before+index+1 {
			t.Fatalf("%s: %d scans queued, want %d", mail.kind, got-before, index+1)
		}
		for deadline := time.Now().Add(5 * time.Second); scans(` AND finished_at IS NULL`) != 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the scan did not finish")
			}
		}
	}
	h.wantNothingSent()
}
