package telegram

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/intake"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const (
	stalledEnglish = "The model did not respond. Please try again later."
	stalledRussian = "Модель не ответила. Попробуй ещё раз позже."
)

type outageProvider struct{ down atomic.Bool }

func (p *outageProvider) Contribute(context.Context, string) (tools.Contribution, error) {
	if p.down.Load() {
		return tools.Contribution{}, errors.New("connection refused")
	}
	return tools.Contribution{}, nil
}

func (*outageProvider) Execute(context.Context, string, tools.Call) (tools.Result, error) {
	return tools.Result{}, errors.New("no tools")
}

func stall(call runtimeCall) { call.fail <- agentruntime.ErrStalled }

func breakRuntime(call runtimeCall) { call.answer <- agentruntime.RunResult{} }

func answerWith(t *testing.T, reply string) func(runtimeCall) {
	return func(call runtimeCall) {
		openReported(t, call, reply)
		call.answer <- agentruntime.RunResult{Final: reply}
	}
}

// Turns the inbox check on with a run that finds nothing, so the scheduled runs start a new row.
func newFailingInboxHarness(t *testing.T, options harnessOptions) *inboxHarness {
	t.Helper()
	h := newInboxHarness(t, options)
	h.check("on", noMail)
	if report := h.nextMessage(); !strings.HasSuffix(report.text, schedule.QuietManualText) {
		t.Fatalf("first report = %q", report.text)
	}
	h.waitRuns(schedule.InboxJobID("alice"), schedule.StatusDelivered, 1)
	return h
}

// Runs the next hourly check and returns how it is stored and where it read from. A nil turn is a
// check that never reaches the model.
func (h *inboxHarness) hourlyCheck(turn func(runtimeCall)) (status, errorKind string, after time.Time) {
	h.t.Helper()
	id := schedule.InboxJobID("alice")
	var due string
	if err := h.db.QueryRowContext(h.ctx, `SELECT next_run_at FROM scheduled_jobs WHERE id = ?`, id).Scan(&due); err != nil {
		h.t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, due)
	if err != nil {
		h.t.Fatal(err)
	}
	h.clock.Set(h.t, at.Add(10*time.Second).Format(time.RFC3339))
	h.scheduler.Wake()
	if turn != nil {
		call := receive(h.t, h.ctx, h.runtime.calls)
		after = readsAfter(h.t, call.request.Message)
		turn(call)
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var kind sql.NullString
		if err := h.db.QueryRowContext(h.ctx, `SELECT status, error_kind FROM schedule_runs WHERE job_id = ? AND scheduled_for = ?`, id, due).Scan(&status, &kind); err != nil && !errors.Is(err, sql.ErrNoRows) {
			h.t.Fatal(err)
		}
		if status == schedule.StatusDelivered || status == schedule.StatusSkipped || status == schedule.StatusFailed {
			return status, kind.String, after
		}
		select {
		case <-ticker.C:
		case <-h.ctx.Done():
			h.t.Fatalf("the check due at %s is still %s", due, status)
		}
	}
}

func (h *inboxHarness) wantSilent(errorKind string, turn func(runtimeCall)) time.Time {
	h.t.Helper()
	status, kind, after := h.hourlyCheck(turn)
	if status != schedule.StatusSkipped || kind != errorKind || len(h.messages) != 0 {
		h.t.Fatalf("check ended %s with error kind %q and %d messages, want it skipped with %q and none", status, kind, len(h.messages), errorKind)
	}
	return after
}

func (h *inboxHarness) wantTold(errorKind, text string, turn func(runtimeCall)) {
	h.t.Helper()
	status, kind, _ := h.hourlyCheck(turn)
	if status != schedule.StatusDelivered || kind != errorKind || len(h.messages) != 1 {
		h.t.Fatalf("check ended %s with error kind %q and %d messages, want it delivered with %q and one", status, kind, len(h.messages), errorKind)
	}
	if report := h.nextMessage(); report.chatID != 101 || !strings.Contains(report.text, text) {
		h.t.Fatalf("report = %+v, want %q", report, text)
	}
}

// Makes the database refuse one kind of write, as a full disk would, until the trigger is dropped.
func (h *inboxHarness) refuseWrites(trigger string) (repair func()) {
	h.t.Helper()
	if _, err := h.db.ExecContext(h.ctx, `CREATE TRIGGER refuse_writes BEFORE `+trigger+` BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		h.t.Fatal(err)
	}
	return func() {
		h.t.Helper()
		if _, err := h.db.ExecContext(h.ctx, `DROP TRIGGER refuse_writes`); err != nil {
			h.t.Fatal(err)
		}
	}
}

func TestInboxChecksThatKeepFailingAreToldOnceUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	telemetry, reader := newMetricsTelemetry(t)
	provider := &outageProvider{}
	h := newFailingInboxHarness(t, harnessOptions{telemetry: telemetry, providers: []tools.Provider{provider}})
	failed := func(name string) int64 {
		return metricTotal(t, reader, name, map[string]string{"home_agent.principal": "alice", "home_agent.outcome": "failed"})
	}

	provider.down.Store(true)
	h.wantSilent("tool_provider", nil)
	provider.down.Store(false)
	h.wantSilent("runtime", breakRuntime)
	h.wantTold("timeout", stalledEnglish, stall)
	fourth := h.wantSilent("runtime", breakRuntime)
	if fifth := h.wantSilent("timeout", stall); !fifth.Equal(fourth) {
		t.Fatalf("the check after a failed one reads after %s, want %s", fifth, fourth)
	}

	h.wantSilent("quiet", answerWith(t, noMail))
	h.wantSilent("timeout", stall)
	h.wantSilent("runtime", breakRuntime)
	h.wantTold("runtime", localetest.English(conversation.UnavailableReply), breakRuntime)

	// The metrics follow the stored status.
	for deadline := time.After(5 * time.Second); failed("home_agent.schedule.runs") < 8 || failed("home_agent.reply.duration") < 2; {
		select {
		case <-deadline:
			t.Fatalf("failed runs = %d with %d replies, want 8 and 2", failed("home_agent.schedule.runs"), failed("home_agent.reply.duration"))
		case <-time.After(5 * time.Millisecond):
		}
	}
	if runs, replies := failed("home_agent.schedule.runs"), failed("home_agent.reply.duration"); runs != 8 || replies != 2 {
		t.Fatalf("failed runs = %d with %d replies, want 8 and 2", runs, replies)
	}
}

func TestAnInboxCheckStartedByHandTellsItsFailureForTheWholeRow(t *testing.T) {
	t.Parallel()
	h := newFailingInboxHarness(t, harnessOptions{})
	h.check("check", "")
	if report := h.nextMessage(); !strings.HasSuffix(report.text, localetest.English(conversation.UnavailableReply)) {
		t.Fatalf("report of a check started by hand = %q", report.text)
	}
	h.waitRuns(schedule.InboxJobID("alice"), schedule.StatusDelivered, 2)
	h.wantSilent("timeout", stall)
	h.wantSilent("runtime", breakRuntime)
}

func TestTheNoticeOfSkippedMailIsAlwaysSentAndLeavesTheRowUntold(t *testing.T) {
	t.Parallel()
	h := newFailingInboxHarness(t, harnessOptions{})
	refusal := answerWith(t, "Sorry, I cannot help with that.")
	h.wantSilent("unreadable", refusal)
	h.wantTold("mail_skipped", "so I skipped it", refusal)
	h.wantSilent("timeout", stall)
	h.wantTold("timeout", stalledEnglish, stall)
	h.wantSilent("timeout", stall)
	h.wantSilent("unreadable", refusal)
	h.wantTold("mail_skipped", "so I skipped it", refusal)
}

func TestInboxCheckTellsAtOnceWhatTheUserCanFix(t *testing.T) {
	t.Parallel()
	h := newFailingInboxHarness(t, harnessOptions{})
	for _, tc := range []struct {
		category agentruntime.FailureCategory
		kind     string
		text     string
	}{
		{agentruntime.FailureQuota, turn.ErrorKindProviderQuota, localetest.English(conversation.QuotaReply)},
		{agentruntime.FailureAuth, turn.ErrorKindProviderAuth, localetest.English(conversation.ReconnectReply)},
	} {
		h.wantTold(tc.kind, tc.text, func(call runtimeCall) { call.fail <- &agentruntime.ProviderError{Category: tc.category} })
	}
	if err := os.Remove(filepath.Join(h.profilesDir, "alice", "auth.json")); err != nil {
		t.Fatal(err)
	}
	h.wantTold("not_connected", localetest.English(conversation.NotConnectedReply), nil)
}

func (h *inboxHarness) keepFollowUp(offering bool) {
	h.t.Helper()
	at := h.clock.Now().UTC()
	record := intake.Record{
		ID: "00000000000000aa", PrincipalID: "alice", Source: intake.SourceMail, SourceRef: aliceMailbox + "/m5", Kind: "invoice", Title: "Water bill", Priority: intake.PriorityAction, ActionRequired: "Pay it.",
		Pending:   []intake.Action{{Type: "reminder", Text: "Pay the water bill", At: "2026-10-14 09:00", Offering: offering}},
		CreatedAt: at, UpdatedAt: at,
	}
	if stored, err := h.store.CreateIntakeRecord(h.ctx, record); err != nil || !stored {
		h.t.Fatalf("store the follow-up: %v %v", stored, err)
	}
}

func TestAStorageErrorThatLosesNoNewsStaysQuietAndTheNextCheckTellsIt(t *testing.T) {
	t.Parallel()
	bill := scanReplyOf(mail("m3", "invoice", "Bill A"))
	for name, tc := range map[string]struct {
		trigger, reply, next, want string
		followUp                   bool
	}{
		"storing the news":         {trigger: `INSERT ON intake_records`, reply: bill, next: bill, want: "Bill A"},
		"offering a follow-up":     {trigger: `UPDATE ON intake_records`, reply: noMail, next: noMail, want: "Pay the water bill", followUp: true},
		"saving the read position": {trigger: `INSERT ON intake_scans`, reply: noMail, next: bill, want: "Bill A"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFailingInboxHarness(t, harnessOptions{})
			if tc.followUp {
				h.keepFollowUp(false)
			}
			repair := h.refuseWrites(tc.trigger)
			failed := h.wantSilent("handler", answerWith(t, tc.reply))
			repair()
			status, kind, after := h.hourlyCheck(answerWith(t, tc.next))
			if status != schedule.StatusDelivered || kind != "" || !after.Equal(failed) {
				t.Fatalf("next check ended %s with %q and read after %s, want it delivered from %s", status, kind, after, failed)
			}
			if told := h.nextMessage(); !strings.Contains(told.text, tc.want) {
				t.Fatalf("next check told %q, want %q", told.text, tc.want)
			}
		})
	}
}

func TestAStorageErrorThatLosesNewsIsToldAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("mail already stored", func(t *testing.T) {
		t.Parallel()
		h := newFailingInboxHarness(t, harnessOptions{})
		h.refuseWrites(`INSERT ON intake_records WHEN NEW.source_ref LIKE '%/m4'`)
		h.wantTold("handler", schedule.FailedText, answerWith(t, scanReplyOf(mail("m3", "invoice", "Bill A"), mail("m4", "invoice", "Bill B"))))
		if stored := h.countRows(`SELECT count(*) FROM intake_records`); stored != 1 {
			t.Fatalf("records = %d, want the one stored before the failure", stored)
		}
	})
	t.Run("lost follow-up already dropped", func(t *testing.T) {
		t.Parallel()
		h := newFailingInboxHarness(t, harnessOptions{})
		h.keepFollowUp(true)
		h.refuseWrites(`INSERT ON intake_scans`)
		h.wantTold("handler", schedule.FailedText, answerWith(t, noMail))
		if h.countRows(`SELECT count(*) FROM intake_records WHERE pending_actions != '[]'`) != 0 {
			t.Fatal("the lost follow-up is still kept")
		}
	})
}

func TestAModelThatSaysNothingIsReportedAsSuch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		language locale.Language
		want     string
	}{
		"English": {locale.English, stalledEnglish},
		"Russian": {locale.Russian, stalledRussian},
	} {
		language, want := tc.language, tc.want
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			clock := newTestClock(t, mondayMorning)
			h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock, tasks: testTasks(), languages: true})
			h.provision("alice", "account-alice")
			h.start()
			if err := h.store.SaveLanguage(h.ctx, "alice", language); err != nil {
				t.Fatal(err)
			}

			chat, _, task := h.startTask(runtime, 1, "Mail", "Go through my mail and list what needs action.")
			run := receive(t, h.ctx, runtime.calls)
			stall(chat)
			h.wantReply(101, 1, want)
			h.waitState(1, "delivered")
			if ended := receive(t, h.ctx, h.turns); ended.errorKind != conversation.ErrorKindTimeout {
				t.Fatalf("chat turn ended %+v, want error kind timeout", ended)
			}

			stall(run)
			if report := h.nextMessage(); !strings.Contains(report.text, want) {
				t.Fatalf("task report = %q, want %q", report.text, want)
			}
			if stored := h.taskColumn(task, "result"); !strings.Contains(stored, stalledEnglish) {
				t.Fatalf("stored task result = %q, want English", stored)
			}
			if kind := h.taskColumn(task, "error_kind"); kind != "timeout" {
				t.Fatalf("task error kind = %q, want timeout", kind)
			}

			job := h.createJob("alice", "0000000000000001", "Morning", "0 9 * * *", "Anything new?")
			clock.Set(t, "2026-09-28T09:00:05+02:00")
			h.scheduler.Wake()
			stall(receive(t, h.ctx, runtime.calls))
			if report := h.nextMessage(); !strings.HasSuffix(report.text, want) {
				t.Fatalf("scheduled report = %q, want %q", report.text, want)
			}
			h.waitRun(job.ID, schedule.StatusDelivered)
			if h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ? AND error_kind = 'timeout'`, job.ID) != 1 {
				t.Fatal("the scheduled run is not stored as a timeout")
			}
		})
	}
}
