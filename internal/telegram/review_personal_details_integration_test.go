package telegram

import (
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

// The weekly review builds its proposals from the review model's reply rather than through a tool
// call, so it drops a change or task that holds the user's saved details itself, and logs only
// that it did.
func TestWeeklyReviewDropsChangesThatHoldTheUsersOwnDetails(t *testing.T) {
	t.Parallel()
	h, _ := newTaskReviewHarness(t)
	for kind, text := range map[personal.Kind]string{
		personal.Email:   "pat.doe@example.com",
		personal.Phone:   "+31 6 12345678",
		personal.Address: "Exampleweg 12B\n1234 AB Sampleton",
	} {
		if err := h.store.SetPersonalDetail(h.ctx, "alice", kind, text); err != nil {
			t.Fatal(err)
		}
	}
	h.seedMemory("alice", "aaaaaaa1", memory.KindInstruction, "Answer briefly.")
	h.seedMemory("alice", "aaaaaaa2", memory.KindInstruction, "Use plain words.")
	h.turnOn(10)

	review := h.reviewNow(11)
	answer(t, review, []map[string]any{
		{"action": "add_instruction", "text": "Give restaurants my number 06-1234 5678."},
		{"action": "replace_instruction", "id": "aaaaaaa1", "text": "Answer briefly and sign with Pat.Doe@example.com."},
		{"action": "save_procedure", "title": "Order groceries", "steps": "1. Deliver to Exampleweg 12B.\n2. Pay on arrival."},
		{"action": "add_instruction", "text": "Use metric units."},
	}, []map[string]string{
		{"title": "Update the contact form", "details": "Use +31612345678."},
		{"title": "First idea", "details": "One."},
	})
	reports := h.wantFeedTab("Reports", thread.FeedReports)

	card := h.reviewCard(reports, "2 proposals")
	for _, want := range []string{"Use metric units.", "First idea"} {
		if !strings.Contains(card.text, want) {
			t.Fatalf("card lacks %q:\n%s", want, card.text)
		}
	}
	for _, dropped := range []string{"restaurants", "sign with", "Order groceries", "contact form"} {
		if strings.Contains(card.text, dropped) {
			t.Fatalf("card carries the dropped %q:\n%s", dropped, card.text)
		}
	}
	if rows := h.countRows(`SELECT count(*) FROM approvals WHERE arguments LIKE '%12345678%' OR arguments LIKE '%xample.com%' OR arguments LIKE '%Exampleweg%' OR summary LIKE '%12345678%' OR summary LIKE '%Exampleweg%'`); rows != 0 {
		t.Fatalf("%d approvals hold a saved detail", rows)
	}
	logs := h.logs.String()
	if strings.Count(logs, "reason=personal_details") != 4 {
		t.Fatalf("the log does not record the four drops:\n%s", logs)
	}
	for _, value := range []string{"1234 5678", "12345678", "example.com", "Exampleweg"} {
		if strings.Contains(logs, value) {
			t.Fatalf("the log holds %q:\n%s", value, logs)
		}
	}
}
