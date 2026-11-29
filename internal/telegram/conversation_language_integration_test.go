package telegram

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/outbox"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil/googlesim"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const weeklyJob = `{"name":"Weekly tasks","cron":"0 9 * * 1","prompt":"List my overdue tasks."}`

// laneLanguage is the language of alice's active conversation in the main view.
func (h *conversationHarness) laneLanguage() locale.ConversationLanguage {
	h.t.Helper()
	held, err := h.store.LaneLanguage(h.ctx, "alice", 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return held
}

// setLaneLanguage sets the language of alice's active conversation in the main view, as the model
// does when she writes in another language.
func (h *conversationHarness) setLaneLanguage(tag string) {
	h.t.Helper()
	held := h.laneLanguage()
	if held.SessionID == "" {
		h.t.Fatal("alice has no conversation in the main view")
	}
	if err := h.store.SetSessionLanguage(h.ctx, "alice", held.SessionID, tag); err != nil {
		h.t.Fatal(err)
	}
}

// openConversation runs one plain chat turn of alice's, which starts her conversation.
func (h *conversationHarness) openConversation(runtime *controlledRuntime, updateID int64) {
	h.t.Helper()
	h.push(textUpdate(updateID, 101, "hello"))
	h.finishTurn(receive(h.t, h.ctx, runtime.calls), updateID, "hi")
}

// wantHelp asks for /help and checks the language its heading is written in.
func (h *conversationHarness) wantHelp(updateID int64, language locale.Language) {
	h.t.Helper()
	h.push(textUpdate(updateID, 101, "/help"))
	if help := h.nextMessage(); !strings.HasPrefix(help.text, HelpHeading.In(language)+"\n") {
		h.t.Fatalf("/help = %q, want it in %v", help.text, language)
	}
}

// A conversation in English of a user who chose Russian writes its fixed texts in English: the
// "Done" message of a change made at once, a proposal and its buttons, and a command's reply. The
// sweep's later edit of that proposal stays English after /new, while the next conversation starts
// from the Russian choice.
func TestAnEnglishConversationOfARussianUserWritesItsFixedTextsInEnglish(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, schedules: clock, providers: []tools.Provider{outsideProvider{}}, approvalSweep: 100 * time.Millisecond})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}

	h.openConversation(runtime, 1)
	if started := h.laneLanguage(); started.Tag != "ru" || started.Fixed != locale.Russian || !started.HasFixed {
		t.Fatalf("a new conversation = %+v, want it to start in the Russian choice", started)
	}
	h.setLaneLanguage("en")

	h.push(textUpdate(2, 101, "schedule my weekly tasks"))
	direct := receive(t, h.ctx, runtime.calls)
	created := h.wantDirect(toolCaller(t, direct)("schedule_propose", weeklyJob), "schedule_propose")
	h.finishTurn(direct, 2, "ok")
	done := h.nextMessage()
	if !strings.HasPrefix(done.text, "Done:") || !strings.Contains(done.text, `Schedule "Weekly tasks"`) || !strings.Contains(done.text, "Undo works for 24 hours.") || cyrillic.MatchString(done.text) {
		t.Fatalf("done message = %q, want English", done.text)
	}
	h.waitMessageRecorded(done.messageID)
	if answer := h.undoDirect(created); answer != "Undone." {
		t.Fatalf("undo answer = %q", answer)
	}

	h.push(textUpdate(3, 101, "and a daily digest"))
	proposing := receive(t, h.ctx, runtime.calls)
	readOutside(t, proposing)
	if proposed := toolCaller(t, proposing)("schedule_propose", `{"name":"Daily digest","cron":"30 7 * * *","prompt":"Summarise my day."}`); proposed.IsError {
		t.Fatalf("schedule_propose = %+v", proposed)
	}
	h.finishTurn(proposing, 3, "proposed")
	card := h.nextMessage()
	if labels := buttonLabels(card.keyboard); len(labels) < 2 || !slices.Equal(labels[:2], []string{"Confirm", "Reject"}) || !strings.Contains(card.text, `Schedule "Daily digest"`) || cyrillic.MatchString(card.text) {
		t.Fatalf("proposal = %q with %v, want English", card.text, labels)
	}

	h.wantHelp(4, locale.English)
	h.push(textUpdate(5, 101, "/new"))
	h.wantReply(101, 5, localetest.English(NewSessionReply))

	h.expirePendingApprovals(card.messageID)
	if expired := h.nextEdit(); expired.messageID != card.messageID || !strings.Contains(expired.text, "Expired; nothing was written.") || cyrillic.MatchString(expired.text) {
		t.Fatalf("the sweep's edit after /new = %+v, want English", expired)
	}

	h.wantHelp(6, locale.Russian)
	h.openConversation(runtime, 7)
	if next := h.laneLanguage(); next.Tag != "ru" || next.Fixed != locale.Russian {
		t.Fatalf("the conversation after /new = %+v, want the Russian choice", next)
	}
}

// A language the catalog does not have keeps the conversation's last English or Russian for its
// fixed texts, and a conversation that holds none reads the choice.
func TestAConversationInAnotherLanguageKeepsItsLastFixedLanguage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	h.openConversation(runtime, 1)

	h.setLaneLanguage("en")
	h.setLaneLanguage("nl")
	if held := h.laneLanguage(); held.Tag != "nl" || held.Fixed != locale.English {
		t.Fatalf("after nl = %+v, want nl over English", held)
	}
	h.wantHelp(2, locale.English)
	h.setLaneLanguage("ru")
	h.setLaneLanguage("nl")
	h.wantHelp(3, locale.Russian)

	if _, err := h.db.ExecContext(h.ctx, `UPDATE conversation_sessions SET language = NULL, fixed_language = NULL WHERE principal_id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.English); err != nil {
		t.Fatal(err)
	}
	h.wantHelp(4, locale.English)
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	h.wantHelp(5, locale.Russian)
}

// A switch made during a turn reaches the fixed texts the rest of the turn writes, its goroutines
// included: a proposal made after it is written and shown in the new language.
func TestASwitchDuringATurnReachesTheRestOfTheTurn(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, schedules: clock, providers: []tools.Provider{outsideProvider{}}})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}

	h.push(textUpdate(1, 101, "schedule my weekly tasks"))
	call := receive(t, h.ctx, runtime.calls)
	if language := locale.From(call.ctx); language != locale.Russian {
		t.Fatalf("the turn starts in %v, want Russian", language)
	}
	readOutside(t, call)
	h.setLaneLanguage("en")
	if !locale.SetTurn(call.ctx, locale.English) {
		t.Fatal("the chat turn carries no language of its own")
	}
	read := make(chan locale.Language)
	go func() { read <- locale.From(call.ctx) }()
	if language := <-read; language != locale.English {
		t.Fatalf("a goroutine of the turn reads %v after the switch, want English", language)
	}
	if proposed := toolCaller(t, call)("schedule_propose", weeklyJob); proposed.IsError {
		t.Fatalf("schedule_propose = %+v", proposed)
	}
	h.finishTurn(call, 1, "proposed")
	card := h.nextMessage()
	if labels := buttonLabels(card.keyboard); len(labels) < 2 || labels[0] != "Confirm" || !strings.Contains(card.text, `Schedule "Weekly tasks"`) || cyrillic.MatchString(card.text) {
		t.Fatalf("proposal after the switch = %q with %v, want English", card.text, labels)
	}
}

// The unattended work of a user who chose Russian stays Russian while their conversation is in
// English: a scheduled review's proposal in that conversation's tab and a press on it, a watch's
// alert, and a notice of mail to the assistant's address.
func TestUnattendedWorkFollowsTheChoiceWhileTheConversationIsEnglish(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	evaluator := &stubEvaluator{}
	evaluator.set(watch.Observation{State: "cancelled", Triggered: true, Headline: "It is cancelled."})
	sim := googlesim.New(t)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{
		languages: true, schedules: clock, watches: evaluator,
		assistantMail: sim, assistantMailToken: authorizeAssistantMail(t, sim),
	})
	h.provision("alice", "account-alice")
	if err := h.approvals.RegisterExecutor(outcomeBook{}); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.pollAssistantMail()
	if err := h.assembly.AssistantMail.WaitTriage(h.ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	h.openConversation(runtime, 1)
	h.setLaneLanguage("en")

	if _, err := h.approvals.Offer(h.ctx, "alice", 101, 0, "Weekly review", 10*time.Minute, []approval.Proposal{outcomeProposal(t, "Save the note A", "Saved.", false)}); err != nil {
		t.Fatal(err)
	}
	review := h.nextMessage()
	if labels := buttonLabels(review.keyboard); !slices.Equal(labels, []string{"Подтвердить", "Отклонить"}) {
		t.Fatalf("the review's buttons = %v, want Russian", labels)
	}
	_, reject := approvalButtons(t, review.keyboard)
	h.push(callbackUpdate(2, 101, review.messageID, reject))
	h.wantAnswer(2)
	if rejected := h.nextEdit(); !strings.Contains(rejected.text, "Отклонено") {
		t.Fatalf("the review after Reject = %q, want Russian", rejected.text)
	}

	h.createWatch("alice", "00000000000000a1", trainWatch())
	cycled := make(chan struct{})
	go func() {
		defer close(cycled)
		h.watches.Cycle(h.ctx)
	}()
	rewrite := receive(t, h.ctx, runtime.calls)
	if !strings.HasPrefix(rewrite.request.Message, "[system] Rewrite the message below in Russian for the user.") {
		t.Fatalf("the watch's rewrite = %q, want it into Russian", rewrite.request.Message)
	}
	rewrite.answer <- agentruntime.RunResult{Response: "x", Final: "**⚠️ 08:30 поезд Utrecht Centraal → Amsterdam Centraal**\n\nПоезд отменён."}
	if alert := h.nextMessage(); !strings.Contains(alert.text, "Поезд отменён.") {
		t.Fatalf("alert = %q", alert.text)
	}
	<-cycled

	id := sim.DeliverTo("assistant+a1@example.com", googlesim.Message{From: "Shop <orders@shop.example.org>", Subject: "Your order", Received: time.Now().Add(time.Minute)})
	h.pollAssistantMail()
	h.triageAssistantMail(runtime, id, "Confirm the order.")
	if notice := h.nextMessage(); !strings.HasPrefix(notice.text, "📬 Тебе стоит посмотреть 1 письмо") {
		t.Fatalf("mail notice = %q, want Russian", notice.text)
	}
}

// A proposal a scheduled run makes in the main tab is shown in the language the user chose, while
// the conversation of that tab is in English.
func TestAScheduledRunsProposalFollowsTheChoiceWhileTheConversationIsEnglish(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true})
	h.provision("alice", "account-alice")
	if err := h.approvals.RegisterExecutor(outcomeBook{}); err != nil {
		t.Fatal(err)
	}
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	h.openConversation(runtime, 1)
	h.setLaneLanguage("en")

	scheduled := tools.WithTurn(h.ctx, outbox.ScheduledTurn("0123456789abcdef"))
	if _, err := h.approvals.Propose(scheduled, "alice", outcomeProposal(t, "Save the note A", "Saved.", false)); err != nil {
		t.Fatal(err)
	}
	if err := h.approvals.AfterDelivery(h.ctx, "alice", 101); err != nil {
		t.Fatal(err)
	}
	card := h.nextMessage()
	if labels := buttonLabels(card.keyboard); !slices.Equal(labels, []string{"Подтвердить", "Отклонить"}) {
		t.Fatalf("the proposal's buttons = %v, want Russian", labels)
	}
	if !strings.Contains(card.text, "Истекает через") {
		t.Fatalf("the proposal's text = %q, want Russian", card.text)
	}
}
