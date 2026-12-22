package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

func (h *conversationHarness) createReminder(principalID, id, text, at string) {
	h.t.Helper()
	config, err := schedule.ReminderConfig(text)
	if err != nil {
		h.t.Fatal(err)
	}
	prepared, err := h.scheduler.Prepare(principalID, schedule.ReminderName(text), schedule.TypeReminder, schedule.Timing{At: at}, config)
	if err != nil {
		h.t.Fatal(err)
	}
	if created, err := h.scheduler.Create(h.ctx, id, prepared); err != nil || !created {
		h.t.Fatalf("create reminder: created=%v err=%v", created, err)
	}
}

func (h *conversationHarness) expectNoMessage(wait time.Duration) {
	h.t.Helper()
	select {
	case message := <-h.messages:
		h.t.Fatalf("unexpected message %+v", message)
	case <-time.After(wait):
	}
}

// Bob's reminder falls due at now or in the minute before it, so its arrival shows that a pass at
// that time has claimed every job then due.
func (h *conversationHarness) passSchedulerAt(clock *testClock, now string) {
	h.t.Helper()
	at, err := time.Parse(time.RFC3339, now)
	if err != nil {
		h.t.Fatal(err)
	}
	due := at.Truncate(time.Minute)
	text := "Pass at " + now
	h.createReminder("bob", fmt.Sprintf("%016x", due.Unix()), text, due.Format("2006-01-02 15:04"))
	clock.Set(h.t, now)
	h.scheduler.Wake()
	if message := h.nextMessage(); message.chatID != 202 || !strings.Contains(message.text, text) {
		h.t.Fatalf("message at %s = %+v, want only bob's reminder", now, message)
	}
}

func (h *conversationHarness) nextRunTime(jobID string) string {
	h.t.Helper()
	var next string
	if err := h.db.QueryRowContext(h.ctx, `SELECT next_run_at FROM scheduled_jobs WHERE id = ?`, jobID).Scan(&next); err != nil {
		h.t.Fatal(err)
	}
	return next
}

func TestReminderSetInConversationNeedsNoConfirmation(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.provision("alice", "account-alice")
	h.start()

	h.push(textUpdate(1, 101, "remind me at 5pm to call mom"))
	chat := receive(t, h.ctx, runtime.calls)
	names := toolNames(chat.request.Tools)
	if !slices.Contains(names, "reminder_set") || !slices.Contains(names, "reminder_cancel") {
		t.Fatalf("chat tools = %v", names)
	}
	result, err := chat.request.Tools.Executor.Execute(chat.ctx, agentruntime.ToolCall{
		Name: "reminder_set", Arguments: json.RawMessage(`{"text":"Call mom","at":"2026-09-28 17:00"}`),
	})
	if err != nil || result.IsError || !strings.Contains(result.Text, "Reminder set for Mon 28 Sep 17:00 CEST") {
		t.Fatalf("reminder_set = %+v %v", result, err)
	}
	chat.answer <- agentruntime.RunResult{Response: "Reminder set."}
	h.wantReply(101, 1, "Reminder set.")
	if done := h.nextMessage(); !strings.Contains(done.text, "Call mom") {
		t.Fatalf("done message = %+v", done)
	}

	if count := h.countRows(`SELECT count(*) FROM scheduled_jobs WHERE principal_id = 'alice' AND job_type = ? AND run_at = '2026-09-28T15:00:00.000Z'`, schedule.TypeReminder); count != 1 {
		t.Fatalf("reminders = %d, want 1", count)
	}
	if count := h.countRows(`SELECT count(*) FROM approvals WHERE mode = 'direct' AND status = 'done'`); count != 1 {
		t.Fatalf("a reminder made %d direct actions, want 1", count)
	}
	h.expectNoMessage(50 * time.Millisecond)

	list := h.requestJobs(2)
	if !strings.Contains(list.text, "1. ⏰ Call mom\nonce, Mon 28 Sep 17:00 CEST") {
		t.Fatalf("jobs = %q", list.text)
	}
	if data := buttonData(list.keyboard); len(data) != 2 || strings.HasPrefix(data[0], "jobs:pause:") || strings.HasPrefix(data[0], "jobs:resume:") {
		t.Fatalf("a one-time job has a pause button: %v", data)
	}

	h.push(textUpdate(3, 101, "never mind, cancel it"))
	second := receive(t, h.ctx, runtime.calls)
	cancel, err := second.request.Tools.Executor.Execute(second.ctx, agentruntime.ToolCall{
		Name: "reminder_cancel", Arguments: json.RawMessage(fmt.Sprintf(`{"job_id":%q}`, h.jobID("alice"))),
	})
	if err != nil || cancel.IsError || !strings.Contains(cancel.Text, "Call mom") {
		t.Fatalf("reminder_cancel = %+v %v", cancel, err)
	}
	second.answer <- agentruntime.RunResult{Response: "Cancelled."}
	h.wantReply(101, 3, "Cancelled.")
	if count := h.countRows(`SELECT count(*) FROM scheduled_jobs`); count != 0 {
		t.Fatalf("jobs after cancelling = %d", count)
	}
}

func TestReminderIsDeliveredOnceWithoutModelOrSubscription(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.start()
	h.createReminder("alice", "0000000000000001", "Call mom", "2026-09-28 17:00")

	h.passSchedulerAt(clock, "2026-09-28T16:59:59+02:00")
	clock.Set(t, "2026-09-28T17:00:10+02:00")
	h.scheduler.Wake()
	message := h.nextMessage()
	if message.chatID != 101 || message.replyTo != 0 || !strings.Contains(message.text, "⏰ Call mom") || strings.Contains(message.text, "This was due") || message.silent {
		t.Fatalf("reminder = %+v, want it with a notification", message)
	}
	want := []string{"remind:10m:0000000000000001", "remind:1h:0000000000000001", "remind:tomorrow:0000000000000001"}
	if data := buttonData(message.keyboard); !slices.Equal(data, want) {
		t.Fatalf("snooze buttons = %v", data)
	}
	h.waitRun("0000000000000001", schedule.StatusDelivered)

	h.passSchedulerAt(clock, "2026-09-28T17:01:10+02:00")
	if len(runtime.calls) != 0 {
		t.Fatal("a reminder asked the model")
	}
	if all, due := h.countRows(`SELECT count(*) FROM schedule_runs WHERE principal_id = 'alice'`), h.countRows(`SELECT count(*) FROM schedule_runs WHERE principal_id = 'alice' AND created_at = '2026-09-28T15:00:10.000Z'`); all != 1 || due != 1 {
		t.Fatalf("runs = %d with %d made when it was due, want 1 and 1", all, due)
	}
}

func TestReminderSnoozeEditsMessageAndRedelivers(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.start()
	h.createReminder("alice", "0000000000000001", "Call mom", "2026-09-28 17:00")

	clock.Set(t, "2026-09-28T17:00:10+02:00")
	h.scheduler.Wake()
	first := h.nextMessage()
	h.waitRun("0000000000000001", schedule.StatusDelivered)

	edit := h.pressJob(1, first.messageID, "remind:10m:0000000000000001")
	if edit.messageID != first.messageID || !strings.Contains(edit.text, "Snoozed until Mon 28 Sep 17:10 CEST.") || len(buttonData(edit.keyboard)) != 0 {
		t.Fatalf("snoozed message = %+v", edit)
	}
	if next := h.nextRunTime("0000000000000001"); next != "2026-09-28T15:10:10.000Z" {
		t.Fatalf("next run after snooze = %s", next)
	}
	if jobs := h.requestJobs(2); !strings.Contains(jobs.text, "once, Mon 28 Sep 17:10 CEST") {
		t.Fatalf("jobs after snooze = %q", jobs.text)
	}

	gone := h.pressJob(3, first.messageID, "remind:1h:0000000000000001")
	if !strings.Contains(gone.text, localetest.English(ReminderGoneReply)) || len(buttonData(gone.keyboard)) != 0 {
		t.Fatalf("second press = %+v", gone)
	}
	if next := h.nextRunTime("0000000000000001"); next != "2026-09-28T15:10:10.000Z" {
		t.Fatalf("a second press moved the reminder to %s", next)
	}

	h.scheduler.Wake()
	h.expectNoMessage(50 * time.Millisecond)
	clock.Set(t, "2026-09-28T17:10:20+02:00")
	h.scheduler.Wake()
	again := h.nextMessage()
	if !strings.Contains(again.text, "⏰ Call mom") || strings.Contains(again.text, "This was due") || len(buttonData(again.keyboard)) != 3 {
		t.Fatalf("redelivered reminder = %+v", again)
	}
	if count := h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = '0000000000000001'`); count != 2 {
		t.Fatalf("runs after snooze = %d, want 2", count)
	}
}

func TestReminderSnoozedForAnHourOrUntilTomorrowArrivesAgain(t *testing.T) {
	t.Parallel()
	const id = "0000000000000001"
	for _, test := range []struct {
		snooze, shown, due, before, at, after string
	}{
		{"1h", "Mon 28 Sep 18:30 CEST", "2026-09-28T16:30:00.000Z", "2026-09-28T18:29:59+02:00", "2026-09-28T18:30:00+02:00", "2026-09-28T18:31:00+02:00"},
		{"tomorrow", "Tue 29 Sep 17:00 CEST", "2026-09-29T15:00:00.000Z", "2026-09-29T16:59:59+02:00", "2026-09-29T17:00:00+02:00", "2026-09-29T17:01:00+02:00"},
	} {
		t.Run(test.snooze, func(t *testing.T) {
			t.Parallel()
			clock := newTestClock(t, mondayMorning)
			h := newConversationHarnessWithOptions(t, newControlledRuntime(), harnessOptions{schedules: clock})
			h.start()
			h.createReminder("alice", id, "Call mom", "2026-09-28 17:00")
			clock.Set(t, "2026-09-28T17:00:10+02:00")
			h.scheduler.Wake()
			first := h.nextMessage()
			h.waitRun(id, schedule.StatusDelivered)

			clock.Set(t, "2026-09-28T17:30:00+02:00")
			edit := h.pressJob(1, first.messageID, "remind:"+test.snooze+":"+id)
			if edit.messageID != first.messageID || !strings.Contains(edit.text, "Snoozed until "+test.shown+".") || len(buttonData(edit.keyboard)) != 0 {
				t.Fatalf("snoozed message = %+v", edit)
			}
			if next := h.nextRunTime(id); next != test.due {
				t.Fatalf("next run after the snooze = %s, want %s", next, test.due)
			}

			h.passSchedulerAt(clock, test.before)
			clock.Set(t, test.at)
			h.scheduler.Wake()
			again := h.nextMessage()
			if again.chatID != 101 || !strings.Contains(again.text, "⏰ Call mom") || strings.Contains(again.text, "This was due") || len(buttonData(again.keyboard)) != 3 || again.silent {
				t.Fatalf("reminder after the snooze = %+v", again)
			}
			h.waitRuns(id, schedule.StatusDelivered, 2)
			h.passSchedulerAt(clock, test.after)
			if all, due := h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ?`, id), h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ? AND created_at = ?`, id, test.due); all != 2 || due != 1 {
				t.Fatalf("runs = %d with %d made when the snooze ended, want 2 and 1", all, due)
			}
		})
	}
}

func TestReminderSnoozeIsOwnerOnly(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.start()
	h.createReminder("alice", "0000000000000001", "Call mom", "2026-09-28 17:00")
	clock.Set(t, "2026-09-28T17:00:10+02:00")
	h.scheduler.Wake()
	message := h.nextMessage()
	h.waitRun("0000000000000001", schedule.StatusDelivered)

	h.push(callbackUpdate(1, 202, message.messageID, "remind:10m:0000000000000001"))
	h.wantAnswer(1)
	if edit := h.nextEdit(); !strings.Contains(edit.text, localetest.English(ReminderGoneReply)) {
		t.Fatalf("bob's press = %+v", edit)
	}
	if count := h.countRows(`SELECT count(*) FROM scheduled_jobs WHERE id = '0000000000000001' AND finished_at IS NOT NULL`); count != 1 {
		t.Fatal("bob snoozed alice's reminder")
	}
}

func TestReminderDeliveredLateSaysWhenItWasDue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		now  string
	}{
		{"six hours", "2026-09-28T23:00:00+02:00"},
		{"twenty-five hours", "2026-09-29T18:00:00+02:00"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			clock := newTestClock(t, mondayMorning)
			h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
			h.start()
			h.createReminder("alice", "0000000000000001", "Call mom", "2026-09-28 17:00")

			clock.Set(t, test.now)
			h.scheduler.Wake()
			message := h.nextMessage()
			if !strings.Contains(message.text, "⏰ Call mom") || !strings.Contains(message.text, "(This was due Mon 28 Sep 17:00 CEST.)") {
				t.Fatalf("late reminder = %q", message.text)
			}
			if len(buttonData(message.keyboard)) != 3 {
				t.Fatalf("late reminder buttons = %v", buttonData(message.keyboard))
			}
			expectNoRuntimeCall(t, runtime, 20*time.Millisecond)
		})
	}
}

func TestOneTimeJobIsProposedConfirmedRunOnceAndLeavesJobs(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, providers: []tools.Provider{outsideProvider{}}})
	h.provision("alice", "account-alice")
	h.start()

	h.push(textUpdate(1, 101, "at 9 check whether my train is delayed"))
	chat := receive(t, h.ctx, runtime.calls)
	readOutside(t, chat)
	result, err := chat.request.Tools.Executor.Execute(chat.ctx, agentruntime.ToolCall{
		Name:      "schedule_propose",
		Arguments: json.RawMessage(`{"name":"Train check","at":"2026-09-28 09:00","prompt":"Is my 9:30 train delayed?"}`),
	})
	if err != nil || result.IsError || !strings.Contains(result.Text, "awaiting the user's confirmation") {
		t.Fatalf("proposal = %+v %v", result, err)
	}
	chat.answer <- agentruntime.RunResult{Response: "proposed"}
	h.wantReply(101, 1, "proposed")
	h.waitState(1, "delivered")
	proposal := h.nextMessage()
	for _, want := range []string{"Runs once: Mon 28 Sep 09:00 CEST", "Is my 9:30 train delayed?"} {
		if !strings.Contains(proposal.text, want) {
			t.Fatalf("proposal lacks %q: %s", want, proposal.text)
		}
	}
	if count := h.countRows(`SELECT count(*) FROM scheduled_jobs`); count != 0 {
		t.Fatalf("a proposal created %d jobs before confirmation", count)
	}

	confirm, _ := approvalButtons(t, proposal.keyboard)
	h.push(callbackUpdate(2, 101, proposal.messageID, confirm))
	h.wantAnswer(2)
	if edit := h.nextEdit(); !strings.Contains(edit.text, "Scheduled for Mon 28 Sep 09:00 CEST.") {
		t.Fatalf("proposal after confirm = %+v", edit)
	}
	h.continueTurn(runtime, 2)
	if list := h.requestJobs(3); !strings.Contains(list.text, "Train check\nonce, Mon 28 Sep 09:00 CEST") {
		t.Fatalf("jobs before the run = %q", list.text)
	}

	clock.Set(t, "2026-09-28T09:00:20+02:00")
	h.scheduler.Wake()
	run := receive(t, h.ctx, runtime.calls)
	if !strings.HasSuffix(run.request.Message, "Is my 9:30 train delayed?") {
		t.Fatalf("scheduled message = %q", run.request.Message)
	}
	run.answer <- agentruntime.RunResult{Response: "No delay.", Final: "No delay."}
	h.wantMessage(101, "<b>Scheduled: Train check</b>\n\nNo delay.")
	h.waitRun(h.jobID("alice"), schedule.StatusDelivered)

	h.scheduler.Wake()
	expectNoRuntimeCall(t, runtime, 100*time.Millisecond)
	if count := h.countRows(`SELECT count(*) FROM schedule_runs`); count != 1 {
		t.Fatalf("runs = %d, want 1", count)
	}
	if list := h.requestJobs(4); list.text != localetest.English(NoJobsReply) {
		t.Fatalf("jobs after the run = %q", list.text)
	}
}

func TestOneTimeJobMissedForTooLongIsReportedNotRun(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.provision("alice", "account-alice")
	h.start()
	config, err := schedule.ModelTurnConfig("Is my train delayed?")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := h.scheduler.Prepare("alice", "Train check", schedule.TypeModelTurn, schedule.Timing{At: "2026-09-28 09:00"}, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.scheduler.Create(h.ctx, "0000000000000001", prepared); err != nil {
		t.Fatal(err)
	}

	clock.Set(t, "2026-09-28T15:30:00+02:00")
	h.scheduler.Wake()
	message := h.nextMessage()
	if message.chatID != 101 || !strings.Contains(message.text, "Scheduled: Train check") || !strings.Contains(message.text, schedule.MissedText) {
		t.Fatalf("missed notice = %+v", message)
	}
	h.waitRun("0000000000000001", schedule.StatusDelivered)
	expectNoRuntimeCall(t, runtime, 50*time.Millisecond)
	if list := h.requestJobs(1); list.text != localetest.English(NoJobsReply) {
		t.Fatalf("jobs after the missed run = %q", list.text)
	}
}

func TestJobsPagingStaysWithinTelegramLimitsAndKeepsPage(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.start()
	longPrompt := strings.Repeat("Summarise everything. ", 40)
	ids := make([]string, 0, 19)
	for n := 1; n <= 19; n++ {
		id := fmt.Sprintf("%016d", n)
		ids = append(ids, id)
		h.createJob("alice", id, fmt.Sprintf("Job number %02d %s", n, strings.Repeat("x", 40)), "30 7 * * *", longPrompt)
	}
	h.createReminder("alice", "0000000000000099", strings.Repeat("Call mom ", 50), "2026-09-28 17:00")

	list := h.requestJobs(1)
	if !strings.Contains(list.text, "Scheduled jobs (page 1 of 3)") || !strings.Contains(list.text, "1. Job number 01") || !strings.Contains(list.text, "8. Job number 08") || strings.Contains(list.text, "9. Job number 09") {
		t.Fatalf("page 1 = %q", list.text)
	}
	assertWithinLimits := func(page string, text string, keyboard InlineKeyboard) {
		t.Helper()
		buttons := 0
		for _, row := range keyboard {
			buttons += len(row)
		}
		if buttons > 100 || utf8.RuneCountInString(text) > 4096 {
			t.Fatalf("%s has %d buttons and %d characters", page, buttons, utf8.RuneCountInString(text))
		}
	}
	assertWithinLimits("page 1", list.text, list.keyboard)
	if data := buttonData(list.keyboard); !slices.Contains(data, "jobs:page:2") || slices.Contains(data, "jobs:page:1") {
		t.Fatalf("page 1 navigation = %v", data)
	}

	second := h.pressJob(2, list.messageID, "jobs:page:2")
	if !strings.Contains(second.text, "(page 2 of 3)") || !strings.Contains(second.text, "9. Job number 09") || !strings.Contains(second.text, "16. Job number 16") || strings.Contains(second.text, "8. Job number 08") {
		t.Fatalf("page 2 = %q", second.text)
	}
	assertWithinLimits("page 2", second.text, second.keyboard)
	if data := buttonData(second.keyboard); !slices.Contains(data, "jobs:page:1") || !slices.Contains(data, "jobs:page:3") {
		t.Fatalf("page 2 navigation = %v", data)
	}

	paused := h.pressJob(3, list.messageID, "jobs:pause:"+ids[8]+":2")
	if !strings.Contains(paused.text, "(page 2 of 3)") || !strings.Contains(paused.text, "9. Job number 09") || !strings.Contains(paused.text, ", paused") {
		t.Fatalf("page 2 after pausing = %q", paused.text)
	}
	if !slices.Contains(buttonData(paused.keyboard), "jobs:resume:"+ids[8]+":2") {
		t.Fatalf("page 2 buttons after pausing = %v", buttonData(paused.keyboard))
	}

	third := h.pressJob(4, list.messageID, "jobs:page:3")
	if !strings.Contains(third.text, "(page 3 of 3)") || !strings.Contains(third.text, "20. ⏰ Call mom") {
		t.Fatalf("page 3 = %q", third.text)
	}
	assertWithinLimits("page 3", third.text, third.keyboard)
	reminderRow := third.keyboard[len(third.keyboard)-2]
	if data := buttonData(InlineKeyboard{reminderRow}); len(data) != 2 || data[0] != "jobs:run:0000000000000099:3" || data[1] != "jobs:delete:0000000000000099:3" {
		t.Fatalf("reminder row = %v", data)
	}

	deleted := h.pressJob(5, list.messageID, "jobs:delete:0000000000000099:3")
	if !strings.Contains(deleted.text, "(page 3 of 3)") || strings.Contains(deleted.text, "Call mom") {
		t.Fatalf("page 3 after deleting the reminder = %q", deleted.text)
	}
}

type homeProvider struct{}

func (homeProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	return tools.Contribution{Definitions: []tools.Definition{{
		Name: "read_home", Description: "Read the home's devices.", Risk: tools.RiskRead, ThirdParty: true, Household: true,
		InputSchema: json.RawMessage(`{"type":"object"}`),
	}}}, nil
}

func (homeProvider) Execute(context.Context, string, tools.Call) (tools.Result, error) {
	return tools.Result{Text: "lamp off"}, nil
}

func TestReminderAfterOutsideContentNeedsConfirmation(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	clock := newTestClock(t, mondayMorning)
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, providers: []tools.Provider{homeProvider{}, outsideProvider{}}})
	h.provision("alice", "account-alice")
	h.start()

	turn := func(updateID int64, read string) agentruntime.ToolResult {
		t.Helper()
		h.push(textUpdate(updateID, 101, "remind me at 5pm to call mom"))
		chat := receive(t, h.ctx, runtime.calls)
		if read != "" {
			if result, err := chat.request.Tools.Executor.Execute(chat.ctx, agentruntime.ToolCall{Name: read, Arguments: json.RawMessage(`{}`)}); err != nil || result.IsError {
				t.Fatalf("%s = %+v %v", read, result, err)
			}
		}
		result, err := chat.request.Tools.Executor.Execute(chat.ctx, agentruntime.ToolCall{
			Name: "reminder_set", Arguments: json.RawMessage(`{"text":"Call mom","at":"2026-09-28 17:00"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		chat.answer <- agentruntime.RunResult{Response: "ok"}
		h.wantReply(101, updateID, "ok")
		h.waitState(updateID, "delivered")
		return result
	}
	jobs := func() int {
		return h.countRows(`SELECT count(*) FROM scheduled_jobs WHERE principal_id = 'alice' AND job_type = ?`, schedule.TypeReminder)
	}

	if result := turn(1, "read_home"); result.IsError || !strings.Contains(result.Text, "Reminder set") || jobs() != 1 {
		t.Fatalf("reminder after household content = %+v, jobs %d", result, jobs())
	}
	if done := h.nextMessage(); !strings.Contains(done.text, "Call mom") {
		t.Fatalf("done message = %+v", done)
	}
	if result := turn(2, "read_outside"); result.IsError || strings.Contains(result.Text, "Reminder set") || jobs() != 1 {
		t.Fatalf("reminder after outside content = %+v, jobs %d", result, jobs())
	}
	if proposal := h.nextMessage(); !strings.Contains(proposal.text, "Call mom") || !slices.ContainsFunc(buttonData(proposal.keyboard), func(data string) bool { return strings.HasPrefix(data, "approval:") }) {
		t.Fatalf("proposal = %+v", proposal)
	}
	if result := turn(3, ""); result.IsError || strings.Contains(result.Text, "Reminder set") || jobs() != 1 {
		t.Fatalf("reminder in a later turn of the same conversation = %+v, jobs %d", result, jobs())
	}
	if count := h.countRows(`SELECT count(*) FROM approvals WHERE principal_id = 'alice' AND tool = 'reminder_set' AND mode = 'proposed'`); count != 2 {
		t.Fatalf("reminder proposals = %d, want 2", count)
	}
}
