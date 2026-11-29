package telegram

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const languageTool = "conversation_language"

// wantLaneLanguage checks the tag and the fixed language of alice's conversation in the main view.
func (h *conversationHarness) wantLaneLanguage(tag string, fixed locale.Language) {
	h.t.Helper()
	if held := h.laneLanguage(); held.Tag != tag || !held.HasFixed || held.Fixed != fixed {
		h.t.Fatalf("conversation language = %+v, want %s over %v", held, tag, fixed)
	}
}

// wantStaged checks, while the turn of an update runs, whether a card follows its reply.
func (h *conversationHarness) wantStaged(updateID int64, want bool) {
	h.t.Helper()
	staged, err := h.approvals.Staged(h.ctx, "alice", h.requestID(updateID))
	if err != nil || staged != want {
		h.t.Fatalf("staged after update %d = %v %v, want %v", updateID, staged, err, want)
	}
}

// echo sends alice's message to the Pi fixture, which answers with the message it received, and
// returns that answer.
func (h *conversationHarness) echo(updateID int64, text string) string {
	h.t.Helper()
	h.push(textUpdate(updateID, 101, text))
	reply := h.nextMessage()
	h.waitState(updateID, "delivered")
	return reply.text
}

func echoed(tag, text string) string {
	return "reply: " + prompt.Prepend(prompt.ConversationLanguage(tag), text)
}

// Through the real runtime and bridge, every chat turn names its conversation's language. A
// plainly Cyrillic message of the user's switches the conversation to Russian before its turn; a
// Latin one, or an English one that quotes a short Russian phrase, changes nothing, and only
// conversation_language moves it to another language. A tag that is not BCP-47 is refused and
// changes nothing, and the tool sends the user nothing.
func TestTheConversationLanguageLineFollowsTheUserAndTheTool(t *testing.T) {
	t.Parallel()
	profiles := filepath.Join(t.TempDir(), "profiles")
	h := newConversationHarnessWithOptions(t, newFixtureRuntime(t, profiles), harnessOptions{profilesDir: profiles, languages: true, conversationLanguage: true})
	h.provision("alice", "acct-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}

	if reply := h.echo(1, "hello"); reply != echoed("ru", "hello") {
		t.Fatalf("first turn = %q, want the Russian choice named", reply)
	}
	latin := "Could you check the trains to the station tomorrow morning?"
	if reply := h.echo(2, latin); reply != echoed("ru", latin) {
		t.Fatalf("a Latin message over ru = %q, want ru kept", reply)
	}
	h.wantLaneLanguage("ru", locale.Russian)

	refused := h.echo(3, `fixture:relay conversation_language {"language":"Dutch"}`)
	if !strings.Contains(refused, "error: ") || !strings.Contains(refused, "nothing was changed") {
		t.Fatalf("a bad tag = %q, want it refused", refused)
	}
	h.wantLaneLanguage("ru", locale.Russian)

	switched := h.echo(4, `fixture:relay conversation_language {"language":"en"}`)
	if strings.Contains(switched, "error: ") || !strings.Contains(switched, "The conversation language is now en") {
		t.Fatalf("a switch to en = %q", switched)
	}
	h.expectNoMessage(settle)
	h.wantLaneLanguage("en", locale.English)

	quote := `What does "Доброе утро" mean in my grandmother's letter?`
	if reply := h.echo(5, quote); reply != echoed("en", quote) {
		t.Fatalf("an English message quoting Russian = %q, want en kept", reply)
	}
	h.wantLaneLanguage("en", locale.English)

	cyrillic := "Проверь, пожалуйста, поезда до вокзала на завтрашнее утро"
	if reply := h.echo(6, cyrillic); reply != echoed("ru", cyrillic) {
		t.Fatalf("a Cyrillic message over en = %q, want the turn told ru", reply)
	}
	h.wantLaneLanguage("ru", locale.Russian)
}

// A chat turn offers conversation_language among the tools it always declares and names the
// conversation's language; a scheduled turn of the same user keeps the line of the language they
// chose, is offered no conversation_language, and cannot call it.
func TestOnlyChatTurnsCarryTheConversationLanguage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, languages: true, conversationLanguage: true})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}

	h.push(textUpdate(1, 101, "hello"))
	chat := receive(t, h.ctx, runtime.calls)
	if want := prompt.Prepend(prompt.ConversationLanguage("ru"), "hello"); chat.request.Message != want {
		t.Fatalf("chat turn = %q, want %q", chat.request.Message, want)
	}
	if strings.Contains(chat.request.Message, "Interface language") {
		t.Fatalf("a chat turn was told the interface language: %q", chat.request.Message)
	}
	offered := slices.IndexFunc(chat.request.Tools.Definitions, func(definition agentruntime.ToolDefinition) bool { return definition.Name == languageTool })
	if offered < 0 || chat.request.Tools.Definitions[offered].Group != "" {
		t.Fatalf("chat tools = %v, want %s always loaded", toolNames(chat.request.Tools), languageTool)
	}
	h.finishTurn(chat, 1, "hi")

	job := h.createJob("alice", "a1b2c3d4e5f60718", "Commute", "0 9 * * *", "Check my trains.")
	clock.Set(t, "2026-09-28T09:00:20+02:00")
	h.scheduler.Wake()
	run := receive(t, h.ctx, runtime.calls)
	if strings.Contains(run.request.Message, "Conversation language") || !strings.Contains(run.request.Message, unattendedRussianLine) {
		t.Fatalf("scheduled turn = %q, want the chosen language's line alone", run.request.Message)
	}
	if slices.Contains(toolNames(run.request.Tools), languageTool) {
		t.Fatalf("scheduled tools = %v, want no %s", toolNames(run.request.Tools), languageTool)
	}
	if result := executeTool(t, run.ctx, run.request.Tools, languageTool, `{"language":"en"}`); !result.IsError {
		t.Fatalf("%s in a scheduled turn = %+v, want it refused", languageTool, result)
	}
	run.answer <- agentruntime.RunResult{Response: "All trains run.", Final: "All trains run."}
	h.nextMessage()
	h.waitRun(job.ID, schedule.StatusDelivered)
	h.wantLaneLanguage("ru", locale.Russian)
}

// A switch made before a proposal writes the proposal's card in the new language in the same
// turn. The tool shows the user nothing and stages nothing: a silent reply after it sends the card
// alone when there is one and nothing when there is none, and a failed write is still told. A tag
// that does not match the pattern is refused and changes nothing.
func TestConversationLanguageShowsNothingAndReachesTheCardOfItsTurn(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, conversationLanguage: true, schedules: clock, providers: []tools.Provider{outsideProvider{}}})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	h.openConversation(runtime, 1)

	h.push(textUpdate(2, 101, "schedule my weekly tasks"))
	call := receive(t, h.ctx, runtime.calls)
	for _, tag := range []string{"", "EN", "english", "nl-", "en_GB", "en-" + strings.Repeat("x", 40)} {
		if refused := toolCaller(t, call)(languageTool, `{"language":"`+tag+`"}`); !refused.IsError {
			t.Fatalf("tag %q = %+v, want it refused", tag, refused)
		}
	}
	if refused := toolCaller(t, call)(languageTool, `{}`); !refused.IsError {
		t.Fatalf("no tag = %+v, want it refused", refused)
	}
	h.wantLaneLanguage("ru", locale.Russian)
	if language := locale.From(call.ctx); language != locale.Russian {
		t.Fatalf("the turn runs in %v after refusals, want Russian", language)
	}
	if switched := toolCaller(t, call)(languageTool, `{"language":"en"}`); switched.IsError {
		t.Fatalf("%s = %+v", languageTool, switched)
	}
	if language := locale.From(call.ctx); language != locale.English {
		t.Fatalf("the turn runs in %v after the switch, want English", language)
	}
	h.wantLaneLanguage("en", locale.English)
	h.wantStaged(2, false)
	readOutside(t, call)
	if refused := toolCaller(t, call)(languageTool, `{"language":"nl"}`); !refused.IsError {
		t.Fatalf("%s after outside content = %+v, want it refused", languageTool, refused)
	}
	h.wantLaneLanguage("en", locale.English)
	if proposed := toolCaller(t, call)("schedule_propose", weeklyJob); proposed.IsError {
		t.Fatalf("schedule_propose = %+v", proposed)
	}
	h.wantStaged(2, true)
	call.answer <- agentruntime.RunResult{Response: prompt.NothingToAdd}
	card := h.nextMessage()
	if labels := buttonLabels(card.keyboard); len(labels) < 2 || !slices.Equal(labels[:2], []string{"Confirm", "Reject"}) || !strings.Contains(card.text, `Schedule "Weekly tasks"`) || cyrillic.MatchString(card.text) {
		t.Fatalf("first message of the turn = %q with %v, want the English card alone", card.text, labels)
	}
	h.waitState(2, "delivered")
	h.expectNoMessage(settle)

	h.push(textUpdate(3, 101, "ik schrijf liever in het Nederlands"))
	quiet := receive(t, h.ctx, runtime.calls)
	if switched := toolCaller(t, quiet)(languageTool, `{"language":"nl"}`); switched.IsError {
		t.Fatalf("%s = %+v", languageTool, switched)
	}
	h.wantStaged(3, false)
	quiet.answer <- agentruntime.RunResult{Response: prompt.NothingToAdd}
	h.waitState(3, "delivered")
	h.expectNoMessage(settle)
	h.wantLaneLanguage("nl", locale.English)

	h.push(textUpdate(4, 101, "verplaats mijn taken naar dinsdag"))
	failing := receive(t, h.ctx, runtime.calls)
	if failed := toolCaller(t, failing)("schedule_update", `{"job_id":"ffffffffffffffff","cron":"0 9 * * 2"}`); !failed.IsError {
		t.Fatalf("schedule_update of an unknown job = %+v, want it failed", failed)
	}
	if switched := toolCaller(t, failing)(languageTool, `{"language":"nl"}`); switched.IsError {
		t.Fatalf("%s = %+v", languageTool, switched)
	}
	h.wantStaged(4, false)
	failing.answer <- agentruntime.RunResult{Response: prompt.NothingToAdd}
	h.wantReply(101, 4, localetest.English(conversation.ChangeFailedReply))
	h.waitState(4, "delivered")
}

// A reply plainly written in another script than its conversation's language is counted and
// changes nothing; a reply in the conversation's script, or too short to tell, is not counted.
func TestAReplyInAnotherScriptIsCountedAndChangesNothing(t *testing.T) {
	t.Parallel()
	telemetry, reader := newMetricsTelemetry(t)
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, conversationLanguage: true, telemetry: telemetry})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}
	mismatches := func(script string) int64 {
		t.Helper()
		return metricTotal(t, reader, "home_agent.conversation.language_mismatch", map[string]string{"home_agent.principal": "alice", "home_agent.script": script})
	}

	for i, reply := range []string{
		"The trains to the station run on time tomorrow morning.",
		"Поезда до вокзала завтра утром идут по расписанию.",
		"ok",
	} {
		updateID := int64(i + 1)
		h.push(textUpdate(updateID, 101, "поезда"))
		h.finishTurn(receive(t, h.ctx, runtime.calls), updateID, reply)
	}
	if latin, cyrillic := mismatches("latin"), mismatches("cyrillic"); latin != 1 || cyrillic != 0 {
		t.Fatalf("mismatches = %d latin, %d cyrillic; want the English reply alone", latin, cyrillic)
	}
	h.wantLaneLanguage("ru", locale.Russian)

	// A conversation started before it held a language reads the Russian choice, as its line does.
	if _, err := h.db.ExecContext(h.ctx, `UPDATE conversation_sessions SET language = NULL, fixed_language = NULL WHERE principal_id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	h.push(textUpdate(4, 101, "поезда"))
	untagged := receive(t, h.ctx, runtime.calls)
	if want := prompt.Prepend(prompt.ConversationLanguage("ru"), "поезда"); untagged.request.Message != want {
		t.Fatalf("untagged conversation's turn = %q, want %q", untagged.request.Message, want)
	}
	h.finishTurn(untagged, 4, "The trains to the station run on time tomorrow morning.")
	if latin := mismatches("latin"); latin != 2 {
		t.Fatalf("latin mismatches = %d after an English reply in an untagged conversation, want 2", latin)
	}
	if held := h.laneLanguage(); held.Tag != "" || held.HasFixed {
		t.Fatalf("untagged conversation = %+v, want it left untagged", held)
	}
}

// A turn whose message is not the user's own words, a continuation after Confirm or a forwarded
// message, is told to keep the conversation's language, and conversation_language refuses to
// switch it there, while the tool stays offered.
func TestTheBotsOwnAndForwardedMessagesKeepTheConversationLanguage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{languages: true, conversationLanguage: true, schedules: clock, providers: []tools.Provider{outsideProvider{}}})
	h.provision("alice", "account-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}

	h.push(textUpdate(1, 101, "запланируй мои задачи на неделю"))
	proposing := receive(t, h.ctx, runtime.calls)
	readOutside(t, proposing)
	if proposed := toolCaller(t, proposing)("schedule_propose", weeklyJob); proposed.IsError {
		t.Fatalf("schedule_propose = %+v", proposed)
	}
	proposing.answer <- agentruntime.RunResult{Response: prompt.NothingToAdd}
	card := h.nextMessage()
	h.waitState(1, "delivered")
	confirm, _ := approvalButtons(t, card.keyboard)
	h.push(callbackUpdate(2, 101, card.messageID, confirm))
	h.wantAnswer(2)
	h.nextEdit()

	continued := receive(t, h.ctx, runtime.calls)
	if want := prompt.ConversationLanguageHeld("ru") + "\n\n"; !strings.HasPrefix(continued.request.Message, want) || !strings.HasSuffix(continued.request.Message, prompt.Continue) {
		t.Fatalf("continuation = %q, want it to start with %q", continued.request.Message, want)
	}
	if !slices.Contains(toolNames(continued.request.Tools), languageTool) {
		t.Fatalf("continuation tools = %v, want %s still offered", toolNames(continued.request.Tools), languageTool)
	}
	if refused := toolCaller(t, continued)(languageTool, `{"language":"en"}`); !refused.IsError {
		t.Fatalf("%s in a continuation = %+v, want it refused", languageTool, refused)
	}
	if language := locale.From(continued.ctx); language != locale.Russian {
		t.Fatalf("the continuation runs in %v, want Russian", language)
	}
	continued.answer <- agentruntime.RunResult{Response: prompt.NothingToAdd}
	h.waitState(2, "delivered")
	h.wantLaneLanguage("ru", locale.Russian)

	forward := textUpdate(3, 101, "Hi there, could you please send me the invoice for last month's order?")
	forward.Message.ForwardOrigin = &MessageOrigin{Type: "user"}
	h.push(forward)
	forwarded := receive(t, h.ctx, runtime.calls)
	if want := prompt.ConversationLanguageHeld("ru") + "\n\n" + prompt.Forwarded; !strings.HasPrefix(forwarded.request.Message, want) {
		t.Fatalf("forwarded turn = %q, want it to start with %q", forwarded.request.Message, want)
	}
	if refused := toolCaller(t, forwarded)(languageTool, `{"language":"en"}`); !refused.IsError {
		t.Fatalf("%s for a forwarded message = %+v, want it refused", languageTool, refused)
	}
	h.finishTurn(forwarded, 3, "Это пересланное письмо с просьбой прислать счёт.")
	h.wantLaneLanguage("ru", locale.Russian)
}

// With the time line on, a chat turn's message reads the time first, then the conversation language
// line, then the rest of the message.
func TestTheTimeComesBeforeTheConversationLanguageLine(t *testing.T) {
	t.Parallel()
	amsterdam, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	runtime := newControlledRuntime()
	clock := newTestClock(t, "2026-09-30T12:05:00Z")
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{location: amsterdam, clock: clock, languages: true, conversationLanguage: true})
	h.provision("alice", "acct-alice")
	h.start()
	if err := h.store.SaveLanguage(h.ctx, "alice", locale.Russian); err != nil {
		t.Fatal(err)
	}

	const timeLine = "[system] Current local time: Wednesday 30 September 2026, 14:05 CEST (Europe/Amsterdam)."
	h.push(textUpdate(1, 101, "hello"))
	chat := receive(t, h.ctx, runtime.calls)
	if want := timeLine + "\n\n" + prompt.Prepend(prompt.ConversationLanguage("ru"), "hello"); chat.request.Message != want {
		t.Fatalf("chat turn = %q, want %q", chat.request.Message, want)
	}
	h.finishTurn(chat, 1, "hi")

	forward := textUpdate(2, 101, "Hi there, could you please send me the invoice for last month's order?")
	forward.Message.ForwardOrigin = &MessageOrigin{Type: "user"}
	h.push(forward)
	forwarded := receive(t, h.ctx, runtime.calls)
	want := timeLine + "\n\n" + prompt.ConversationLanguageHeld("ru") + "\n\n" + prompt.Forwarded + "\n\n"
	if !strings.HasPrefix(forwarded.request.Message, want) {
		t.Fatalf("forwarded turn = %q, want it to start with %q", forwarded.request.Message, want)
	}
	h.finishTurn(forwarded, 2, "ok")
}
