package telegram

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/notify"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/trip"
	"github.com/vladar107/home-ai-assistant/internal/watch"
)

// stubEvaluator answers every check with the observation currently set.
type stubEvaluator struct {
	mu          sync.Mutex
	observation watch.Observation
}

func (s *stubEvaluator) set(observation watch.Observation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observation = observation
}

func (s *stubEvaluator) Evaluate(context.Context, string, watch.Watch, watch.Occurrence) (watch.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observation, nil
}

// trainWatch is a weekday departure whose window contains mondayMorning.
func trainWatch() watch.Spec {
	return watch.Spec{
		Kind:         watch.KindDeparture,
		Target:       watch.Target{Mode: watch.ModeTrain, From: "Utrecht Centraal", To: "Amsterdam Centraal"},
		Triggers:     []string{watch.TriggerCancelled, watch.TriggerPartlyCancelled, watch.TriggerDelay, watch.TriggerPlatform},
		DelayMinutes: 5,
		Days:         []string{"mon", "tue", "wed", "thu", "fri"},
		Start:        "07:00",
		End:          "08:30",
		Zone:         "Europe/Amsterdam",
	}
}

func (h *conversationHarness) createWatch(principalID, id string, spec watch.Spec) {
	h.t.Helper()
	now := h.scheduler.Now()
	created, err := h.store.CreateWatch(h.ctx, watch.Watch{ID: id, PrincipalID: principalID, Spec: spec, Enabled: true, CreatedAt: now, UpdatedAt: now}, watch.MaximumWatchesPerPrincipal)
	if err != nil || !created {
		h.t.Fatalf("create watch: %v %v", created, err)
	}
}

func (h *conversationHarness) watchState(id string) (bool, string) {
	h.t.Helper()
	var enabled bool
	var muted sql.NullString
	if err := h.db.QueryRowContext(h.ctx, `SELECT enabled, muted_on FROM watches WHERE id = ?`, id).Scan(&enabled, &muted); err != nil {
		h.t.Fatal(err)
	}
	return enabled, muted.String
}

// An alert reaches its owner with Mute today and Pause buttons; another user's press changes
// nothing, a press mutes or pauses the owner's watch, and a repeated press is harmless.
func TestWatchAlertButtonsMuteAndPause(t *testing.T) {
	t.Parallel()
	clock := newTestClock(t, mondayMorning)
	evaluator := &stubEvaluator{}
	evaluator.set(watch.Observation{State: "cancelled", Triggered: true, Headline: "It is cancelled."})
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{schedules: clock, watches: evaluator})
	h.start()
	const id = "00000000000000a1"
	h.createWatch("alice", id, trainWatch())

	h.watches.Cycle(h.ctx)
	alert := h.nextMessage()
	want := []string{"watch:mute:" + id, "watch:pause:" + id}
	if alert.chatID != 101 || !strings.Contains(alert.text, "08:30 train Utrecht Centraal → Amsterdam Centraal") ||
		!strings.Contains(alert.text, "It is cancelled.") || !slices.Equal(buttonData(alert.keyboard), want) {
		t.Fatalf("alert = %+v", alert)
	}

	h.push(callbackUpdate(1, 202, alert.messageID, "watch:mute:"+id))
	h.wantAnswer(1)
	if edit := h.nextEdit(); !strings.Contains(edit.text, localetest.English(WatchGoneReply)) {
		t.Fatalf("bob's press = %+v", edit)
	}
	if enabled, muted := h.watchState(id); !enabled || muted != "" {
		t.Fatalf("bob's press changed alice's watch: enabled=%v muted=%q", enabled, muted)
	}

	for update := int64(2); update <= 3; update++ {
		h.push(callbackUpdate(update, 101, alert.messageID, "watch:mute:"+id))
		h.wantAnswer(update)
		if edit := h.nextEdit(); !strings.Contains(edit.text, localetest.English(WatchMutedReply)) || len(buttonData(edit.keyboard)) != 0 {
			t.Fatalf("mute press %d = %+v", update, edit)
		}
	}
	if _, muted := h.watchState(id); muted != "2026-09-28" {
		t.Fatalf("muted on %q", muted)
	}

	h.push(callbackUpdate(4, 101, alert.messageID, "watch:pause:"+id))
	h.wantAnswer(4)
	if edit := h.nextEdit(); !strings.Contains(edit.text, localetest.English(WatchPausedReply)) {
		t.Fatalf("pause press = %+v", edit)
	}
	if enabled, _ := h.watchState(id); enabled {
		t.Fatal("the watch was not paused")
	}
}

// A departure alert, the "leave now" case, sounds; its "back to normal" arrives without sound.
func TestADepartureAlertSoundsAndItsEndIsSilent(t *testing.T) {
	t.Parallel()
	clock := newTestClock(t, mondayMorning)
	evaluator := &stubEvaluator{}
	evaluator.set(watch.Observation{State: "cancelled", Triggered: true, Headline: "It is cancelled."})
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{schedules: clock, watches: evaluator})
	h.start()
	h.createWatch("alice", "00000000000000a2", trainWatch())

	h.watches.Cycle(h.ctx)
	if alert := h.nextMessage(); !strings.Contains(alert.text, "It is cancelled.") || alert.silent {
		t.Fatalf("alert = %+v, want it with a notification", alert)
	}

	evaluator.set(watch.Observation{State: "on time", Headline: "It runs on time."})
	clock.Set(t, "2026-09-28T08:10:00+02:00")
	h.watches.Cycle(h.ctx)
	if recovered := h.nextMessage(); !strings.Contains(recovered.text, "Back to normal. It runs on time.") || !recovered.silent {
		t.Fatalf("back to normal = %+v, want it silent", recovered)
	}
}

// runTool runs one tool in a chat turn of the given user and answers the turn.
func (h *conversationHarness) runTool(runtime *controlledRuntime, updateID, userID int64, name, arguments string) agentruntime.ToolResult {
	h.t.Helper()
	h.push(textUpdate(updateID, userID, "about my watches"))
	call := receive(h.t, h.ctx, runtime.calls)
	result, err := call.request.Tools.Executor.Execute(call.ctx, agentruntime.ToolCall{Name: name, Arguments: json.RawMessage(arguments)})
	if err != nil {
		h.t.Fatal(err)
	}
	call.answer <- agentruntime.RunResult{Response: "done"}
	h.wantReply(userID, updateID, "done")
	h.waitState(updateID, "delivered")
	return result
}

// A watch is proposed in conversation with a summary built from the parsed watch, created once on
// Confirm, listed and managed in /jobs, and never visible or changeable for another user.
func TestWatchIsProposedConfirmedAndManagedByItsOwnerOnly(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, watches: &stubEvaluator{}, providers: []tools.Provider{outsideProvider{}}})
	h.provision("alice", "account-alice")
	h.provision("bob", "account-bob")
	h.start()

	h.push(textUpdate(1, 101, "tell me if my 08:30 to Amsterdam is cancelled or late on weekdays"))
	chat := receive(t, h.ctx, runtime.calls)
	readOutside(t, chat)
	names := toolNames(chat.request.Tools)
	for _, name := range []string{"watch_list", "watch_propose", "watch_update", "watch_remove"} {
		if !slices.Contains(names, name) {
			t.Fatalf("chat tools = %v", names)
		}
	}
	if guidance := chat.request.Tools.Flatten().Guidance; !strings.Contains(guidance, "instead of a scheduled report") {
		t.Fatalf("guidance = %q", guidance)
	}
	for _, invalid := range []string{
		`{"kind":"departure","mode":"train","from":"Utrecht Centraal","to":"Amsterdam Centraal","days":["mon"]}`,
		`{"kind":"route","route":"work","departure":"08:30","days":["mon"]}`,
		`{"kind":"departure","mode":"train","from":"Utrecht Centraal","to":"Amsterdam Centraal","departure":"08:30"}`,
	} {
		result, err := chat.request.Tools.Executor.Execute(chat.ctx, agentruntime.ToolCall{Name: "watch_propose", Arguments: json.RawMessage(invalid)})
		if err != nil || !result.IsError {
			t.Fatalf("invalid proposal %s = %+v %v", invalid, result, err)
		}
	}
	result, err := chat.request.Tools.Executor.Execute(chat.ctx, agentruntime.ToolCall{Name: "watch_propose", Arguments: json.RawMessage(
		`{"kind":"departure","mode":"train","from":"Utrecht Centraal","to":"Amsterdam Centraal","departure":"08:30","days":["fri","mon","tue","wed","thu"]}`)})
	if err != nil || result.IsError || !strings.Contains(result.Text, "awaiting the user's confirmation") {
		t.Fatalf("proposal = %+v %v", result, err)
	}
	chat.answer <- agentruntime.RunResult{Response: "proposed"}
	h.wantReply(101, 1, "proposed")
	h.waitState(1, "delivered")
	proposal := h.nextMessage()
	for _, want := range []string{
		"Watch 08:30 train Utrecht Centraal → Amsterdam Centraal",
		"Days: Mon–Fri",
		"Window: 07:00–08:30 (Europe/Amsterdam)",
		"Tells you about: a cancellation, a partial cancellation, a delay of 5 minutes or more, a platform change",
	} {
		if !strings.Contains(proposal.text, want) {
			t.Fatalf("proposal lacks %q: %s", want, proposal.text)
		}
	}
	if count := h.countRows(`SELECT count(*) FROM watches`); count != 0 {
		t.Fatalf("a proposal created %d watches", count)
	}
	confirm, _ := approvalButtons(t, proposal.keyboard)
	h.push(callbackUpdate(2, 101, proposal.messageID, confirm))
	h.wantAnswer(2)
	if edit := h.nextEdit(); !strings.Contains(edit.text, "Watching. Checking now until 08:30.") {
		t.Fatalf("proposal after confirm = %+v", edit)
	}
	h.continueTurn(runtime, 2)
	var id string
	if err := h.db.QueryRowContext(h.ctx, `SELECT id FROM watches WHERE principal_id = 'alice'`).Scan(&id); err != nil {
		t.Fatal(err)
	}

	if listed := h.runTool(runtime, 3, 202, "watch_list", `{}`); !strings.HasSuffix(listed.Text, "The user has no watches.") {
		t.Fatalf("bob's list = %+v", listed)
	}
	if result := h.runTool(runtime, 4, 202, "watch_remove", `{"watch_id":"`+id+`"}`); !result.IsError || !strings.Contains(result.Text, "No watch has that id") {
		t.Fatalf("bob's removal = %+v", result)
	}
	if result := h.runTool(runtime, 5, 202, "watch_update", `{"watch_id":"`+id+`","departure":"09:00"}`); !result.IsError || !strings.Contains(result.Text, "No watch has that id") {
		t.Fatalf("bob's change = %+v", result)
	}
	if listed := h.runTool(runtime, 6, 101, "watch_list", `{}`); !strings.Contains(listed.Text, "id "+id+": departure watch, 08:30 train Utrecht Centraal → Amsterdam Centraal") {
		t.Fatalf("alice's list = %+v", listed)
	}
	if result := h.runTool(runtime, 7, 101, "watch_update", `{"watch_id":"`+id+`","departure":"09:00","minutes_before":30,"triggers":["cancelled"]}`); result.IsError {
		t.Fatalf("alice's change = %+v", result)
	}
	if change := h.nextMessage(); !strings.Contains(change.text, "Change the watch 08:30 train Utrecht Centraal → Amsterdam Centraal to:\n09:00 train") ||
		!strings.Contains(change.text, "Window: 08:30–09:00") || !strings.Contains(change.text, "Tells you about: a cancellation\n") {
		t.Fatalf("change proposal = %q", change.text)
	}

	jobs := h.requestJobs(8)
	if !strings.Contains(jobs.text, "1. 👁 08:30 train Utrecht Centraal → Amsterdam Centraal\nMon–Fri, 07:00–08:30") {
		t.Fatalf("jobs = %q", jobs.text)
	}
	if data := buttonData(jobs.keyboard); !slices.Equal(data, []string{"jobs:wpause:" + id + ":1", "jobs:wtpause:" + id + ":1", "jobs:wdelete:" + id + ":1"}) {
		t.Fatalf("watch buttons = %v", data)
	}

	h.push(callbackUpdate(9, 202, jobs.messageID, "jobs:wdelete:"+id+":1"))
	h.wantAnswer(9)
	if edit := h.nextEdit(); edit.text != localetest.English(NoJobsReply) {
		t.Fatalf("bob's list after his press = %+v", edit)
	}
	h.wantMessage(202, localetest.English(WatchGoneReply))
	if count := h.countRows(`SELECT count(*) FROM watches`); count != 1 {
		t.Fatalf("bob's press deleted alice's watch: %d left", count)
	}

	flagged := h.pressJob(10, jobs.messageID, "jobs:wtpause:"+id+":1")
	if !strings.Contains(flagged.text, "Mon–Fri, 07:00–08:30, pauses while traveling") || !slices.Contains(buttonData(flagged.keyboard), "jobs:wtresume:"+id+":1") {
		t.Fatalf("after the travel pause = %+v", flagged)
	}
	if count := h.countRows(`SELECT count(*) FROM watches WHERE travel_pause = 1`); count != 1 {
		t.Fatalf("flagged watches = %d", count)
	}
	if unflagged := h.pressJob(11, jobs.messageID, "jobs:wtresume:"+id+":1"); strings.Contains(unflagged.text, "traveling") {
		t.Fatalf("after clearing the travel pause = %+v", unflagged)
	}

	paused := h.pressJob(12, jobs.messageID, "jobs:wpause:"+id+":1")
	if !strings.Contains(paused.text, "Mon–Fri, 07:00–08:30, paused") || buttonData(paused.keyboard)[0] != "jobs:wresume:"+id+":1" {
		t.Fatalf("after pause = %+v", paused)
	}
	if deleted := h.pressJob(13, jobs.messageID, "jobs:wdelete:"+id+":1"); deleted.text != localetest.English(NoJobsReply) {
		t.Fatalf("after delete = %+v", deleted)
	}
	if count := h.countRows(`SELECT count(*) FROM watches`); count != 0 {
		t.Fatalf("watches after delete = %d", count)
	}
}

func agentWatch() watch.Spec {
	return watch.Spec{
		Kind:   watch.KindAgent,
		Target: watch.Target{Name: "Release date"},
		Check: &watch.Check{
			Instruction:     "Read the release notes page of the example project and find the next release date.",
			Condition:       "a release date is announced",
			IntervalMinutes: 60,
		},
		Triggers: []string{watch.TriggerEnter},
		Days:     []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"},
		Start:    "00:00",
		End:      "24:00",
		Zone:     "Europe/Amsterdam",
	}
}

// An agent watch's check is a turn of the owner's own subscription, in a fresh session with read
// tools only. Its alert reaches the owner with the usual buttons, and the next chat turn is told
// about it as outside content. Another user never sees the watch.
func TestAgentWatchChecksInAReadOnlyTurnAndAlertsAsOutsideContent(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, watches: &stubEvaluator{}})
	h.provision("alice", "account-alice")
	h.provision("bob", "account-bob")
	h.start()
	const id = "00000000000000c1"
	h.createWatch("alice", id, agentWatch())

	// The watch loop checks the watch at once and, woken by the check's end, sends its alert.
	if err := h.watches.Start(h.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.watches.Shutdown(context.Background()) })
	check := receive(t, h.ctx, runtime.calls)
	if check.request.PrincipalID != "alice" || !strings.Contains(check.request.Message, `watch "Release date"`) ||
		!strings.Contains(check.request.Message, "Check: Read the release notes page of the example project") {
		t.Fatalf("check turn = %s %q", check.request.PrincipalID, check.request.Message)
	}
	names := toolNames(check.request.Tools)
	if !slices.Contains(names, "watch_list") || slices.Contains(names, "watch_propose") || slices.Contains(names, "watch_remove") {
		t.Fatalf("check tools = %v", names)
	}
	if urgency := notify.From(check.ctx); urgency != notify.Routine {
		t.Fatalf("check turn urgency = %v, want routine", urgency)
	}
	check.answer <- agentruntime.RunResult{Final: "The page names a date.\n" + `{"met": true, "value": "1 December", "headline": "The next release is on 1 December.", "details": "Found on the release notes page."}`}
	alert := h.nextMessage()
	if alert.chatID != 101 || !strings.Contains(alert.text, "Release date") || !strings.Contains(alert.text, "The next release is on 1 December.") ||
		!slices.Equal(buttonData(alert.keyboard), []string{"watch:mute:" + id, "watch:pause:" + id}) || !alert.silent {
		t.Fatalf("alert = %+v, want it silent", alert)
	}
	// The loop keeps the alert for the next turn just after sending it.
	h.waitAlertKept(id)

	h.push(textUpdate(1, 101, "which version is that?"))
	chat := receive(t, h.ctx, runtime.calls)
	if !strings.Contains(chat.request.Message, "just sent them this message") || !strings.Contains(chat.request.Message, "The next release is on 1 December.") {
		t.Fatalf("chat turn message = %q", chat.request.Message)
	}
	if chat.request.SessionID == check.request.SessionID {
		t.Fatal("the check ran in the chat's session")
	}
	chat.answer <- agentruntime.RunResult{Response: "the next one"}
	h.wantReply(101, 1, "the next one")
	h.waitState(1, "delivered")
	sessionID, _ := h.activeSession("alice")
	var exposed bool
	if err := h.db.QueryRowContext(h.ctx, `SELECT exposed_at IS NOT NULL FROM conversation_sessions WHERE id = ?`, sessionID).Scan(&exposed); err != nil || !exposed {
		t.Fatalf("the conversation told about the alert is not marked exposed: %v %v", exposed, err)
	}

	if listed := h.runTool(runtime, 2, 202, "watch_list", `{}`); !strings.HasSuffix(listed.Text, "The user has no watches.") {
		t.Fatalf("bob's list = %+v", listed)
	}
	if listed := h.runTool(runtime, 3, 101, "watch_list", `{}`); !strings.Contains(listed.Text, "id "+id+": agent watch, Release date") {
		t.Fatalf("alice's list = %+v", listed)
	}
}

// A check for news about a trip is a turn of the owner's own subscription. Its message lands in the
// trip's tab, and the next chat turn there is told about it as outside content; a turn in the main
// view or in another tab is told nothing and stays clean.
func TestTripUpdateReachesTheTripsTabAndTheNextTurnAsOutsideContent(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	base := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, topics: true, web: true})
	base.tabs.icons = append(slices.Clone(testTopicIcons), TopicIcon{Emoji: "✈️", CustomEmojiID: tripIconID})
	base.provision("alice", "account-alice")
	base.start()
	receive(t, base.ctx, base.registrations)
	receive(t, base.ctx, base.registrations)
	h := &tripTabHarness{conversationHarness: base, runtime: runtime, clock: clock, trips: base.trips, notifier: base.tripNotifier}
	planned := h.addTrip()
	tab := h.wantTripTab("Example trip", planned.ID)
	h.wantSummary(tab, planned.ID, h.summaryOf(planned.ID))
	prepared, err := h.scheduler.Prepare("alice", schedule.TripsName, schedule.TripScanType, schedule.Timing{Cron: schedule.TripsCron}, trip.ScanConfig())
	if err != nil {
		t.Fatal(err)
	}
	if created, err := h.scheduler.Create(h.ctx, schedule.TripsJobID("alice"), prepared); err != nil || !created {
		t.Fatalf("create the Trips job: %v %v", created, err)
	}

	h.assembly.TripLoop.Cycle(h.ctx)
	check := receive(t, h.ctx, runtime.calls)
	if check.request.PrincipalID != "alice" || !strings.Contains(check.request.Message, `news about the user's trip "Example trip"`) || !check.request.WebSearch {
		t.Fatalf("check turn = %s %v %q", check.request.PrincipalID, check.request.WebSearch, check.request.Message)
	}
	reply := `{"updates":[{"source":"web","origin":"Example Times","reference":"https://example.com/strike","booking":1,"kind":"disrupted","text":"Trains to Example City stop on Friday."}]}`
	check.answer <- agentruntime.RunResult{Response: reply, Final: reply}
	news := h.nextMessage()
	if news.threadID != tab || !strings.Contains(news.text, "\u2022 Example Times (web): Trains to Example City stop on Friday.") {
		t.Fatalf("update = %+v, want it in the trip's tab %d", news, tab)
	}
	h.assembly.TripLoop.Wait()

	other := tab + 100
	for index, threadID := range []int64{0, other} {
		updateID := int64(index + 1)
		if threadID == 0 {
			h.push(textUpdate(updateID, 101, "what is on today?"))
		} else {
			h.push(tabMessage(updateID, threadID, "what is on today?"))
		}
		elsewhere := receive(t, h.ctx, runtime.calls)
		if strings.Contains(elsewhere.request.Message, "news about their trip") || strings.Contains(elsewhere.request.Message, "Trains to Example City") {
			t.Fatalf("a turn in tab %d was told of the trip news: %q", threadID, elsewhere.request.Message)
		}
		elsewhere.answer <- agentruntime.RunResult{Response: "Nothing much."}
		if answer := h.nextMessage(); answer.threadID != threadID || answer.text != "Nothing much." {
			t.Fatalf("answer = %+v, want it in tab %d", answer, threadID)
		}
		h.waitState(updateID, "delivered")
	}
	if count := h.countRows(`SELECT count(*) FROM conversation_sessions WHERE principal_id = 'alice' AND external_at IS NOT NULL`); count != 0 {
		t.Fatalf("external sessions outside the trip's tab = %d, want 0", count)
	}

	h.push(tabMessage(3, tab, "will the strike affect me?"))
	chat := receive(t, h.ctx, runtime.calls)
	if !strings.Contains(chat.request.Message, `news about their trip "Example trip"`) || !strings.Contains(chat.request.Message, "Trains to Example City stop on Friday.") {
		t.Fatalf("chat turn message = %q", chat.request.Message)
	}
	if chat.request.SessionID == check.request.SessionID {
		t.Fatal("the check ran in the chat's session")
	}
	chat.answer <- agentruntime.RunResult{Response: "Possibly."}
	if answer := h.nextMessage(); answer.threadID != tab || answer.text != "Possibly." {
		t.Fatalf("answer = %+v", answer)
	}
	h.waitState(3, "delivered")
	sessionID, _ := h.requestSession(3)
	var exposed bool
	if err := h.db.QueryRowContext(h.ctx, `SELECT exposed_at IS NOT NULL AND external_at IS NOT NULL FROM conversation_sessions WHERE id = ?`, sessionID).Scan(&exposed); err != nil || !exposed {
		t.Fatalf("the conversation told about the update is not marked external: %v %v", exposed, err)
	}
	if count := h.countRows(`SELECT count(*) FROM conversation_sessions WHERE principal_id = 'alice' AND external_at IS NOT NULL`); count != 1 {
		t.Fatalf("external sessions = %d, want only the trip tab's", count)
	}
}

func (h *conversationHarness) waitAlertKept(watchID string) {
	h.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for h.countRows(`SELECT count(*) FROM watch_alert_messages WHERE watch_id = ?`, watchID) == 0 {
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("the alert of watch %s was never kept", watchID)
		}
	}
}
