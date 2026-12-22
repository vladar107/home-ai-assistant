package telegram

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

type stopRecorder struct {
	*conversation.Service
	mu      sync.Mutex
	stops   []string
	matches bool
}

func (r *stopRecorder) StopDraft(_ context.Context, lane conversation.Lane, draftID int64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stops = append(r.stops, lane.PrincipalID+":"+strconv.FormatInt(draftID, 10))
	return r.matches, nil
}

func (r *stopRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.stops)
}

func stopUpdate(id int64, chat Chat, draftID int64) Update {
	return Update{UpdateID: id, StoppedMessageGeneration: &MessageGenerationStopped{Chat: chat, DraftID: draftID}}
}

func TestSendMessageDraftSendsTheDraftParameters(t *testing.T) {
	t.Parallel()
	h := newConversationHarness(t, newControlledRuntime())
	h.start()
	receive(t, h.ctx, h.registrations)

	if err := h.client.SendMessageDraft(h.ctx, 101, 7, "", true); err != nil {
		t.Fatal(err)
	}
	if err := h.client.SendMessageDraft(h.ctx, 101, 8, "Searching the web", false); err != nil {
		t.Fatal(err)
	}
	want := []draftRequest{
		{chatID: 101, draftID: 7, canStop: true},
		{chatID: 101, draftID: 8, text: "Searching the web"},
	}
	if got := h.draftRequests(); !slices.Equal(got, want) {
		t.Fatalf("draft requests = %+v, want %+v", got, want)
	}
}

func TestStoppedDraftReachesTheConversationOnlyFromAnAuthorizedPrivateChat(t *testing.T) {
	t.Parallel()
	h := newConversationHarness(t, newControlledRuntime())
	h.provision("alice", "account-alice")
	recorder := &stopRecorder{Service: h.conversation, matches: true}
	h.service.conversation = recorder
	h.start()
	receive(t, h.ctx, h.registrations)

	h.push(
		stopUpdate(1, Chat{ID: 101, Type: "supergroup"}, 5),
		stopUpdate(2, Chat{ID: -101, Type: ChatTypePrivate}, 5),
		stopUpdate(3, Chat{ID: 303, Type: ChatTypePrivate}, 5),
		stopUpdate(4, Chat{ID: 101, Type: ChatTypePrivate}, 0),
		textUpdate(5, 101, "/status"),
	)
	h.nextMessage()
	if got := recorder.recorded(); len(got) != 0 {
		t.Fatalf("stops from foreign or non-private chats reached the conversation: %v", got)
	}

	h.push(stopUpdate(6, Chat{ID: 101, Type: ChatTypePrivate}, 42))
	if message := h.nextMessage(); message.chatID != 101 || message.replyTo != 0 || message.text != localetest.English(CancelledReply) {
		t.Fatalf("message = %+v, want %q to chat 101", message, localetest.English(CancelledReply))
	}
	if got, want := recorder.recorded(), []string{"alice:42"}; !slices.Equal(got, want) {
		t.Fatalf("stops = %v, want %v", got, want)
	}

	recorder.mu.Lock()
	recorder.matches = false
	recorder.mu.Unlock()
	h.push(stopUpdate(7, Chat{ID: 101, Type: ChatTypePrivate}, 43), textUpdate(8, 101, "/status"))
	if message := h.nextMessage(); message.text == localetest.English(CancelledReply) {
		t.Fatalf("stale stop was confirmed: %+v", message)
	}
	if got, want := recorder.recorded(), []string{"alice:42", "alice:43"}; !slices.Equal(got, want) {
		t.Fatalf("stops = %v, want %v", got, want)
	}
}

const (
	indicatorTyping = 40 * time.Millisecond
	indicatorDelay  = 200 * time.Millisecond
)

var draftText = regexp.MustCompile(`^(.+) · [0-9]+s$`)

type mailProvider struct{}

func (mailProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{Definitions: []tools.Definition{{
		Name: "mail_lookup", Description: "Look up mail.", Risk: tools.RiskRead, Activity: tools.ActivityMail,
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}}}, nil
}

func (mailProvider) Execute(context.Context, string, tools.Call) (tools.Result, error) {
	return tools.Result{Text: "a message"}, nil
}

func newIndicatorHarness(t *testing.T, runtime *controlledRuntime, draftDelay time.Duration) *conversationHarness {
	t.Helper()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{
		providers:      []tools.Provider{mailProvider{}},
		typingInterval: indicatorTyping,
		draftDelay:     draftDelay,
		draftInterval:  300 * time.Millisecond,
	})
	h.provision("alice", "acct-alice")
	h.provision("bob", "acct-bob")
	h.start()
	return h
}

func (h *conversationHarness) waitDraft(from int, label string) int {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		drafts := h.draftRequests()
		for index := from; index < len(drafts); index++ {
			if match := draftText.FindStringSubmatch(drafts[index].text); match != nil && match[1] == label {
				return index
			}
		}
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("no draft %q after request %d: %+v", label, from, drafts)
		}
	}
}

func (h *conversationHarness) waitAnyDraft(from int) int {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for len(h.draftRequests()) <= from {
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("no draft after request %d", from)
		}
	}
	return from
}

func (h *conversationHarness) waitIndicatorFailure(method string) {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		h.mu.Lock()
		failures := h.indicatorFailures[method]
		h.mu.Unlock()
		if failures > 0 {
			return
		}
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("no %s failure was counted", method)
		}
	}
}

func (h *conversationHarness) draftsIn(chatID int64) []draftRequest {
	return slices.DeleteFunc(h.draftRequests(), func(draft draftRequest) bool { return draft.chatID != chatID })
}

// Bob's turn types at the same interval, so alice's would have typed along with it had it not
// stopped. One request may still arrive that was on its way when her turn ended.
func (h *conversationHarness) wantIndicatorsQuiet(runtime *controlledRuntime, updateID int64) {
	h.t.Helper()
	actions, drafts := len(h.typingIn(101)), len(h.draftsIn(101))
	h.push(textUpdate(updateID, 202, "another user's request"))
	other := receive(h.t, h.ctx, runtime.calls)
	h.waitUntil("typing for another user", func() bool { return len(h.typingIn(202)) >= 6 })
	other.answer <- agentruntime.RunResult{Response: "another answer"}
	h.wantReply(202, updateID, "another answer")
	if got := len(h.typingIn(101)); got > actions+1 {
		h.t.Fatalf("%d typing actions after the turn ended", got-actions)
	}
	if got := h.draftsIn(101); len(got) > drafts+1 {
		h.t.Fatalf("drafts after the turn ended: %+v", got[drafts:])
	}
}

func (h *conversationHarness) wantSteadyTyping(minimum int) {
	h.t.Helper()
	actions := h.chatActionTimes()
	if len(actions) < minimum {
		h.t.Fatalf("%d typing actions, want at least %d", len(actions), minimum)
	}
	for index := 1; index < len(actions); index++ {
		if gap := actions[index].Sub(actions[index-1]); gap > 5*indicatorTyping {
			h.t.Fatalf("typing paused for %v", gap)
		}
	}
}

func (h *conversationHarness) waitTyping(minimum int, span time.Duration) {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		actions := h.chatActionTimes()
		if len(actions) >= minimum && actions[len(actions)-1].Sub(actions[0]) >= span {
			return
		}
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("%d typing actions, want at least %d over %v", len(actions), minimum, span)
		}
	}
}

func (h *conversationHarness) waitTurnOutcome(outcome string) {
	h.t.Helper()
	for {
		if got := receive(h.t, h.ctx, h.turns); got.outcome == outcome {
			return
		}
	}
}

// Serial: asserts typing and draft timing in real time.
func TestLongTurnKeepsTypingAndItsDraftFollowsTheTools(t *testing.T) {
	runtime := newControlledRuntime()
	h := newIndicatorHarness(t, runtime, indicatorDelay)
	h.push(textUpdate(1, 101, "long request"))
	call := receive(t, h.ctx, runtime.calls)
	if got := call.request.Tools.Activities["mail_lookup"]; got != tools.ActivityMail {
		t.Fatalf("mail_lookup activity = %q", got)
	}

	next := h.waitDraft(0, "Thinking…") + 1
	emit := func(event agentruntime.Event) {
		t.Helper()
		if err := call.sink.Emit(call.ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	emit(agentruntime.Event{Type: "tool_call", Text: "mail_lookup"})
	next = h.waitDraft(next, "Reading your mail…") + 1
	emit(agentruntime.Event{Type: "tool_result", Tool: "mail_lookup", Text: "secret result from the mailbox"})
	next = h.waitDraft(next, "Thinking…") + 1
	emit(agentruntime.Event{Type: "tool_call", Text: "web_search"})
	next = h.waitDraft(next, "Searching the web…") + 1
	// Loading a tool group is no step of its own, so the draft keeps showing the search.
	emit(agentruntime.Event{Type: "tool_call", Text: agentruntime.LoadToolsName, Tool: agentruntime.LoadToolsName})
	emit(agentruntime.Event{Type: "tool_result", Tool: agentruntime.LoadToolsName, Text: "Group guidance."})
	after := len(h.draftRequests())
	if index := h.waitAnyDraft(after); draftText.FindStringSubmatch(h.draftRequests()[index].text)[1] != "Searching the web…" {
		t.Fatalf("draft after a group load: %+v", h.draftRequests()[index])
	}
	next = after + 1
	emit(agentruntime.Event{Type: "tool_call", Text: "unmarked_tool"})
	h.waitDraft(next, "Thinking…")

	call.answer <- agentruntime.RunResult{Response: "done"}
	h.wantReply(101, 1, "done")
	h.wantIndicatorsQuiet(runtime, 2)
	h.wantSteadyTyping(int(indicatorDelay / indicatorTyping))
	drafts := h.draftsIn(101)
	for _, draft := range drafts {
		if draft.draftID != drafts[0].draftID || draft.draftID == 0 || !draft.canStop || strings.Contains(draft.text, "secret") {
			t.Fatalf("draft %+v, want one stoppable draft and no tool content", draft)
		}
	}
}

// Serial: asserts typing and draft timing in real time.
func TestQuickTurnTypesWithoutADraft(t *testing.T) {
	runtime := newControlledRuntime()
	h := newIndicatorHarness(t, runtime, time.Hour)
	h.push(textUpdate(1, 101, "quick request"))
	call := receive(t, h.ctx, runtime.calls)
	h.waitUntil("typing", func() bool { return len(h.chatActionTimes()) > 0 })
	call.answer <- agentruntime.RunResult{Response: "quick answer"}
	h.wantReply(101, 1, "quick answer")
	h.wantIndicatorsQuiet(runtime, 2)
	if drafts := h.draftRequests(); len(drafts) != 0 {
		t.Fatalf("a quick turn showed drafts: %+v", drafts)
	}
}

// Serial: asserts typing and draft timing in real time.
func TestTurnIndicatorsStopWithAFailedTurn(t *testing.T) {
	runtime := newControlledRuntime()
	h := newIndicatorHarness(t, runtime, indicatorDelay)
	h.push(textUpdate(1, 101, "failing request"))
	call := receive(t, h.ctx, runtime.calls)
	h.waitDraft(0, "Thinking…")
	call.answer <- agentruntime.RunResult{}
	h.wantReply(101, 1, localetest.English(conversation.UnavailableReply))
	h.wantIndicatorsQuiet(runtime, 2)
}

// Serial: asserts typing and draft timing in real time.
func TestDraftStopCancelsOnlyTheTurnItShows(t *testing.T) {
	runtime := newControlledRuntime()
	h := newIndicatorHarness(t, runtime, indicatorDelay)
	private := Chat{ID: 101, Type: ChatTypePrivate}
	h.push(textUpdate(1, 101, "long request"))
	call := receive(t, h.ctx, runtime.calls)
	shown := h.waitDraft(0, "Thinking…")
	draft := h.draftRequests()[shown].draftID

	h.push(stopUpdate(2, private, draft+1), textUpdate(3, 101, "/status"))
	h.wantStatusReply(101, 3)
	if call.ctx.Err() != nil {
		t.Fatal("a stale draft stopped the turn")
	}

	h.push(stopUpdate(4, private, draft))
	if message := h.nextMessage(); message.chatID != 101 || message.replyTo != 0 || message.text != localetest.English(CancelledReply) {
		t.Fatalf("message = %+v, want %q", message, localetest.English(CancelledReply))
	}
	receive(t, h.ctx, call.ctx.Done())
	h.waitState(1, "cancelled")
	h.waitTurnOutcome("cancelled")
	h.wantIndicatorsQuiet(runtime, 5)

	h.push(stopUpdate(6, private, draft), textUpdate(7, 101, "/status"))
	h.wantStatusReply(101, 7)
	h.push(textUpdate(8, 101, "next request"))
	next := receive(t, h.ctx, runtime.calls)
	next.answer <- agentruntime.RunResult{Response: "next answer"}
	h.wantReply(101, 8, "next answer")
	h.waitState(8, "delivered")
}

// Serial: asserts typing gaps in real time.
func TestTurnWaitingBehindAnotherKeepsTyping(t *testing.T) {
	runtime := newControlledRuntime()
	h := newIndicatorHarness(t, runtime, indicatorDelay)
	scheduled := make(chan error, 1)
	go func() {
		_, err := h.engine.RunScheduled(h.ctx, "alice", "schedule/aaaa", "scheduled check", agentruntime.ModelEffort{})
		scheduled <- err
	}()
	first := receive(t, h.ctx, runtime.calls)
	if len(h.chatActionTimes()) != 0 {
		t.Fatal("a scheduled run sent typing")
	}
	first.answer <- agentruntime.RunResult{Response: "scheduled answer", Final: "scheduled answer"}
	if err := receive(t, h.ctx, scheduled); err != nil {
		t.Fatal(err)
	}

	// Scheduled runs take no turn slot, so the test holds the main lane's slot itself.
	release, err := h.engine.Acquire(h.ctx, turn.Lane{PrincipalID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	h.push(textUpdate(1, 101, "chat request"))
	h.waitTyping(int(indicatorDelay/indicatorTyping), 2*indicatorDelay)
	h.wantSteadyTyping(int(indicatorDelay / indicatorTyping))
	if drafts := h.draftRequests(); len(drafts) != 0 {
		t.Fatalf("a waiting turn showed drafts: %+v", drafts)
	}
	select {
	case <-runtime.calls:
		t.Fatal("the waiting turn ran while another held its slot")
	default:
	}
	released := time.Now()
	release()
	chat := receive(t, h.ctx, runtime.calls)
	chat.answer <- agentruntime.RunResult{Response: "chat answer"}
	h.wantReply(101, 1, "chat answer")
	h.wantIndicatorsQuiet(runtime, 2)
	// A loaded runner sends fewer actions than the cadence allows, so the wait is checked by when
	// typing last ran rather than by a count.
	h.wantSteadyTyping(int(indicatorDelay / indicatorTyping))
	if actions := h.chatActionTimes(); actions[len(actions)-1].Before(released.Add(-5 * indicatorTyping)) {
		t.Fatalf("typing stopped %v before the waiting turn could run", released.Sub(actions[len(actions)-1]))
	}
}

// Serial: asserts typing and draft timing in real time.
func TestFailingTurnIndicatorsAreCountedAndLeaveTheReplyAlone(t *testing.T) {
	runtime := newControlledRuntime()
	h := newIndicatorHarness(t, runtime, indicatorDelay)
	h.mu.Lock()
	h.actionStatus, h.draftStatus = http.StatusTooManyRequests, http.StatusTooManyRequests
	h.mu.Unlock()
	started := time.Now()
	h.push(textUpdate(1, 101, "long request"))
	call := receive(t, h.ctx, runtime.calls)
	h.waitDraft(0, "Thinking…")
	// Answering before the refused draft comes back would cancel it, and a cancelled call is no
	// failure.
	h.waitIndicatorFailure("draft")
	call.answer <- agentruntime.RunResult{Response: "done"}
	h.wantReply(101, 1, "done")
	elapsed := time.Since(started)
	h.mu.Lock()
	h.actionStatus, h.draftStatus = 0, 0
	h.mu.Unlock()
	h.wantIndicatorsQuiet(runtime, 2)

	actions := len(h.chatActionTimes())
	if limit := int(elapsed/indicatorTyping) + 2; actions > limit {
		t.Fatalf("%d typing actions in %v, a failed one was retried", actions, elapsed)
	}
	h.mu.Lock()
	failures := maps.Clone(h.indicatorFailures)
	h.mu.Unlock()
	// A call in flight when the turn ends is cancelled after the server saw it, and is no failure.
	drafts := len(h.draftsIn(101))
	if !within(failures["typing"], actions-1, actions) || !within(failures["draft"], drafts-1, drafts) || failures["draft"] == 0 {
		t.Fatalf("failures = %v, want every one of %d typing actions and %d drafts", failures, actions, drafts)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "conversation.indicator.failed") || !strings.Contains(logs, "method=draft") || strings.Contains(logs, "Thinking") {
		t.Fatalf("indicator failures logged without the method or with the draft's text: %s", logs)
	}
}

func within(value, low, high int) bool {
	return value >= low && value <= high
}
