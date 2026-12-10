package telegram

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/research"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

// Monday 7 December 2026, after the day's Research run time, in Amsterdam, so moving the clock
// within the next day's early hours makes no run due.
const researchMorning = "2026-12-07T10:30:00+01:00"

func newResearchHarness(t *testing.T, clock *testClock) (*conversationHarness, *controlledRuntime) {
	t.Helper()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{schedules: clock})
	h.provision("alice", "account-alice")
	h.start()
	return h, runtime
}

func (h *conversationHarness) research() *research.Service {
	h.t.Helper()
	if h.assembly.Research == nil {
		h.t.Fatal("the assembly has no Research service")
	}
	return h.assembly.Research
}

// logResearchFind records a find of the principal's, as a run that sent it does.
func (h *conversationHarness) logResearchFind(principalID, id string, sentAt time.Time) {
	h.t.Helper()
	if err := h.research().LogFind(h.ctx, principalID, research.Find{ID: id, Text: "A refund you can still claim", SentAt: sentAt}); err != nil {
		h.t.Fatal(err)
	}
}

// The switch is the job: On creates it enabled, Off pauses it and forgets the notes and the finds,
// and On again resumes it with nothing remembered.
func TestResearchSwitchManagesItsJobAndOffForgets(t *testing.T) {
	t.Parallel()
	clock := newTestClock(t, researchMorning)
	h, _ := newResearchHarness(t, clock)
	jobID := schedule.ResearchJobID("alice")

	h.requestSettings(1, 101)
	page := h.openSettingsPage(2, 101, settingsMessageID(1), "tools")
	if !strings.Contains(page.text, localetest.English(ResearchOffLine)) || !slices.Contains(buttonData(page.keyboard), "research:on") {
		t.Fatalf("page while off = %+v", page)
	}
	if h.countRows(`SELECT count(*) FROM scheduled_jobs WHERE id = ?`, jobID) != 0 {
		t.Fatal("a job exists before the switch is on")
	}

	page = h.press(3, 101, settingsMessageID(1), "research:on")
	if !strings.Contains(page.text, localetest.English(ResearchOnLine)) ||
		!slices.Contains(buttonData(page.keyboard), "research:check") || !slices.Contains(buttonData(page.keyboard), "research:off") {
		t.Fatalf("page after on = %+v", page)
	}
	jobs, err := h.scheduler.Jobs(h.ctx, "alice")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %+v %v", jobs, err)
	}
	if job := jobs[0]; job.ID != jobID || job.Type != schedule.ResearchType || job.Cron != schedule.ResearchCron || job.Name != schedule.ResearchName ||
		!job.Enabled || job.Zone != "Europe/Amsterdam" || schedule.Notes(job.Config) != "" {
		t.Fatalf("job = %+v", job)
	}
	if runs := h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ?`, jobID); runs != 0 {
		t.Fatalf("turning Research on queued %d runs", runs)
	}

	if err := h.research().SaveNotes(h.ctx, "alice", "Looked at the rail refund mail.", true, false); err != nil {
		t.Fatal(err)
	}
	h.logResearchFind("alice", "0123456789abcdef", clock.Now().Add(-time.Hour))

	if page = h.press(4, 101, settingsMessageID(1), "research:off"); !strings.Contains(page.text, localetest.English(ResearchOffLine)) {
		t.Fatalf("page after off = %+v", page)
	}
	if h.countRows(`SELECT count(*) FROM scheduled_jobs WHERE id = ? AND enabled = 0`, jobID) != 1 ||
		h.countRows(`SELECT count(*) FROM research_notes`) != 0 || h.countRows(`SELECT count(*) FROM research_finds`) != 0 {
		t.Fatal("turning Research off left the job enabled, the notes, or the finds")
	}

	if page = h.press(5, 101, settingsMessageID(1), "research:on"); !strings.Contains(page.text, localetest.English(ResearchOnLine)) {
		t.Fatalf("page after on again = %+v", page)
	}
	if h.countRows(`SELECT count(*) FROM scheduled_jobs WHERE id = ? AND enabled = 1`, jobID) != 1 || h.countRows(`SELECT count(*) FROM scheduled_jobs`) != 1 {
		t.Fatal("turning Research on again left the job paused or made a second one")
	}
	if notes, err := h.research().Notes(h.ctx, "alice"); err != nil || notes.Text != "" || notes.Outside {
		t.Fatalf("notes after off and on = %+v %v", notes, err)
	}
}

// Check now runs nothing once a find was sent that day, says so, and queues the job again on a
// later day that is under the cap.
func TestResearchCheckNowObeysTheCap(t *testing.T) {
	t.Parallel()
	clock := newTestClock(t, researchMorning)
	h, _ := newResearchHarness(t, clock)
	jobID := schedule.ResearchJobID("alice")

	h.requestSettings(1, 101)
	h.openSettingsPage(2, 101, settingsMessageID(1), "tools")
	h.press(3, 101, settingsMessageID(1), "research:on")
	h.logResearchFind("alice", "0123456789abcdef", clock.Now().Add(-15*time.Minute))

	if page := h.press(4, 101, settingsMessageID(1), "research:check"); !strings.Contains(page.text, localetest.English(ResearchCapNote)) {
		t.Fatalf("page after Check now at the cap = %+v", page)
	}
	if runs := h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ?`, jobID); runs != 0 {
		t.Fatalf("Check now at the cap queued %d runs", runs)
	}

	// Past midnight the day's find no longer counts, and one in the week is under the cap.
	clock.Set(t, "2026-12-08T00:30:00+01:00")
	if page := h.press(5, 101, settingsMessageID(1), "research:check"); !strings.Contains(page.text, localetest.English(ResearchCheckingNote)) {
		t.Fatalf("page after Check now under the cap = %+v", page)
	}
	if runs := h.countRows(`SELECT count(*) FROM schedule_runs WHERE job_id = ?`, jobID); runs != 1 {
		t.Fatalf("Check now under the cap queued %d runs, want 1", runs)
	}
}

// ResearchReactions passes the conversation package's reaction class to the Research service as it
// is, so the two packages must name the classes alike.
func TestResearchReactionClassesAreTheConversationClasses(t *testing.T) {
	t.Parallel()
	if research.ReactionPositive != conversation.FeedbackPositive || research.ReactionNegative != conversation.FeedbackNegative {
		t.Fatalf("research classes %q/%q, conversation classes %q/%q",
			research.ReactionPositive, research.ReactionNegative, conversation.FeedbackPositive, conversation.FeedbackNegative)
	}
}

// A reaction on a Research message is kept on its find, without a reconsider turn, and removing it
// clears it; a reaction on another job's report is still ignored.
func TestReactionsOnResearchMessagesAreKeptOnTheirFinds(t *testing.T) {
	t.Parallel()
	clock := newTestClock(t, researchMorning)
	h, runtime := newResearchHarness(t, clock)
	const findID, otherID = "0123456789abcdef", "fedcba9876543210"
	const findMessage, otherMessage = 7001, 7002
	for _, report := range []schedule.Report{
		{ID: findID, PrincipalID: "alice", JobID: schedule.ResearchJobID("alice"), JobName: schedule.ResearchName, JobType: schedule.ResearchType,
			Text: "A refund you can still claim", DeliveredAt: clock.Now(), Messages: []schedule.Sent{{MessageID: findMessage}}},
		{ID: otherID, PrincipalID: "alice", JobID: schedule.HeadsUpJobID("alice"), JobName: schedule.HeadsUpName, JobType: schedule.TypeModelTurn,
			Text: "Rain at five.", DeliveredAt: clock.Now(), Messages: []schedule.Sent{{MessageID: otherMessage}}},
	} {
		if err := h.store.SaveJobReport(h.ctx, report, 200); err != nil {
			t.Fatal(err)
		}
	}
	h.logResearchFind("alice", findID, clock.Now())

	reactionOf := func() (string, string) {
		t.Helper()
		finds, err := h.research().Finds(h.ctx, "alice", time.Time{})
		if err != nil || len(finds) != 1 {
			t.Fatalf("finds = %+v %v", finds, err)
		}
		return finds[0].Reaction, finds[0].Emoji
	}
	for _, step := range []struct {
		id           int64
		emojis       []string
		class, emoji string
	}{
		{1, []string{"👎"}, research.ReactionNegative, "👎"},
		{2, []string{"👍"}, research.ReactionPositive, "👍"},
		{3, []string{"🤔"}, "", ""},
		{4, []string{"😐", "👎"}, research.ReactionNegative, "👎"},
		{5, []string{"👎"}, research.ReactionNegative, "👎"},
		{6, nil, "", ""},
	} {
		h.push(reactionUpdate(step.id, 101, findMessage, step.emojis...))
		h.waitOffset(step.id + 1)
		if class, emoji := reactionOf(); class != step.class || emoji != step.emoji {
			t.Fatalf("after %v the find's reaction = %q %q, want %q %q", step.emojis, class, emoji, step.class, step.emoji)
		}
	}

	h.push(reactionUpdate(7, 101, otherMessage, "👎"))
	h.waitOffset(8)
	if class, _ := reactionOf(); class != "" {
		t.Fatalf("a reaction on another job's report reached the find: %q", class)
	}
	if feedback, requests := h.count(`SELECT count(*) FROM reply_feedback`), h.count(`SELECT count(*) FROM conversation_requests`); feedback != 0 || requests != 0 {
		t.Fatalf("reactions kept %d reply feedback rows and made %d requests", feedback, requests)
	}
	if len(runtime.calls) != 0 || len(h.messages) != 0 {
		t.Fatalf("reactions started %d turns and sent %d messages", len(runtime.calls), len(h.messages))
	}
}
