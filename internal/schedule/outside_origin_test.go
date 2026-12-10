package schedule_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

const farePrompt = "Open https://fares.example.com/deals and report the cheapest fare."

// A job made at once after outside content carries the mark. No later edit clears it, not even a
// clean one that replaces its instructions; only an Undo puts the row back as it was.
func TestAJobMadeAfterOutsideContentKeepsItsMarkUntilUndone(t *testing.T) {
	f := newOutsideFixture(t)
	f.proposer.external = true
	result := f.call("schedule_propose", `{"name":"Fare check","cron":"0 9 * * *","prompt":"`+farePrompt+`"}`)
	if result.IsError || !strings.HasPrefix(result.Text, "Scheduled. First run:") {
		t.Fatalf("schedule_propose = %+v", result)
	}
	id := f.proposer.acted[0].ID
	marked := f.clock()
	if job, _ := f.job(id); !job.OutsideAt.Equal(marked) {
		t.Fatalf("created job's mark = %v, want %v", job.OutsideAt, marked)
	}

	f.proposer.external = false
	f.set(marked.Add(time.Hour))
	if result := f.call("schedule_update", `{"job_id":"`+id+`","cron":"0 10 * * *"}`); result.IsError {
		t.Fatalf("time-only update = %+v", result)
	}
	if job, _ := f.job(id); job.Cron != "0 10 * * *" || !job.OutsideAt.Equal(marked) {
		t.Fatalf("after a clean time-only update = %+v, want the mark kept", job)
	}
	f.set(marked.Add(2 * time.Hour))
	if result := f.call("schedule_update", `{"job_id":"`+id+`","prompt":"Report the cheapest fare to Lisbon."}`); result.IsError {
		t.Fatalf("prompt replacement = %+v", result)
	}
	if job, _ := f.job(id); schedule.ModelTurnPrompt(job.Config) != "Report the cheapest fare to Lisbon." || !job.OutsideAt.Equal(marked) {
		t.Fatalf("after a clean prompt replacement = %+v, want the mark kept", job)
	}

	if _, err := f.undoLast(); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.job(id); schedule.ModelTurnPrompt(job.Config) != farePrompt || !job.OutsideAt.Equal(marked) {
		t.Fatalf("after undoing the replacement = %+v", job)
	}
}

// An update made after outside content marks a clean job, and its Undo takes the mark off again;
// the Undo of a removal brings a marked job back marked.
func TestUndoRestoresTheMarkAsItWas(t *testing.T) {
	f := newOutsideFixture(t)
	if result := f.call("schedule_propose", `{"name":"Plain digest","cron":"0 9 * * *","prompt":"Summarise my day."}`); result.IsError {
		t.Fatalf("schedule_propose = %+v", result)
	}
	id := f.proposer.acted[0].ID

	f.proposer.external = true
	f.set(f.clock().Add(time.Hour))
	if result := f.call("schedule_update", `{"job_id":"`+id+`","prompt":"`+farePrompt+`"}`); result.IsError || !strings.HasPrefix(result.Text, "Changed.") {
		t.Fatalf("update after outside content = %+v", result)
	}
	if job, _ := f.job(id); !job.OutsideAt.Equal(f.clock()) {
		t.Fatalf("updated job's mark = %v", job.OutsideAt)
	}
	if _, err := f.undoLast(); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.job(id); !job.OutsideAt.IsZero() || schedule.ModelTurnPrompt(job.Config) != "Summarise my day." {
		t.Fatalf("after undoing the update = %+v, want it unmarked as it was", job)
	}

	f.set(f.clock().Add(time.Hour))
	if result := f.call("schedule_propose", `{"name":"Fare check","cron":"0 9 * * *","prompt":"`+farePrompt+`"}`); result.IsError {
		t.Fatalf("schedule_propose = %+v", result)
	}
	marked := f.proposer.acted[len(f.proposer.acted)-1].ID
	at := f.clock()
	f.proposer.external = false
	if result := f.call("schedule_remove", `{"job_id":"`+marked+`"}`); result.IsError {
		t.Fatalf("schedule_remove = %+v", result)
	}
	if _, found := f.job(marked); found {
		t.Fatal("the removed job is still there")
	}
	if _, err := f.undoLast(); err != nil {
		t.Fatal(err)
	}
	if job, found := f.job(marked); !found || !job.OutsideAt.Equal(at) {
		t.Fatalf("restored job = %+v %v, want its mark back", job, found)
	}
}

// A schedule change that targets a reminder does not opt in, so after outside content it is only
// proposed; the same change to a job acts.
func TestAChangeToAReminderNeverActsAfterOutsideContent(t *testing.T) {
	f := newOutsideFixture(t)
	f.call("reminder_set", reminderArguments)
	reminder := f.proposer.acted[0].ID
	f.call("schedule_propose", `{"name":"Plain digest","cron":"0 9 * * *","prompt":"Summarise my day."}`)
	job := f.proposer.acted[1].ID

	f.proposer.external = true
	if result := f.call("schedule_remove", `{"job_id":"`+reminder+`"}`); result.Text != approval.ProposedText {
		t.Fatalf("removing a reminder after outside content = %+v, want a proposal", result)
	}
	if len(f.proposer.proposals) != 1 || f.proposer.proposals[0].ActAfterOutside {
		t.Fatalf("proposals = %+v", f.proposer.proposals)
	}
	if _, found := f.job(reminder); !found {
		t.Fatal("the reminder was removed without Confirm")
	}
	if result := f.call("schedule_remove", `{"job_id":"`+job+`"}`); result.Text != "Deleted." {
		t.Fatalf("removing a job after outside content = %+v, want it done", result)
	}
}

// The jobs section of a chat turn names a marked job without its instructions.
func TestTheJobsSectionShowsAMarkedJobByNameOnly(t *testing.T) {
	f := newOutsideFixture(t)
	f.call("schedule_propose", `{"name":"Plain digest","cron":"0 9 * * *","prompt":"Summarise my day."}`)
	f.proposer.external = true
	f.call("schedule_propose", `{"name":"Fare check","cron":"0 9 * * *","prompt":"`+farePrompt+`"}`)
	marked := f.proposer.acted[1].ID

	section := schedule.NewPromptSection(f.store, "Europe/Amsterdam", slog.New(slog.NewTextHandler(io.Discard, nil))).PromptSection(t.Context(), "alice")
	if !strings.Contains(section, `id `+marked+`: "Fare check" (set after reading outside content; its instructions are not shown)`) {
		t.Fatalf("section lacks the marked job by name:\n%s", section)
	}
	if strings.Contains(section, "fares.example.com") || !strings.Contains(section, "Summarise my day.") {
		t.Fatalf("section = %s", section)
	}
}

// probeConditions checks every condition as met, recording whether each check was told that the
// job's instructions are untrusted, by the condition's description.
type probeConditions struct {
	mu        sync.Mutex
	untrusted map[string]bool
}

func (*probeConditions) PrepareCondition(_ context.Context, _ string, raw json.RawMessage, _ bool) (json.RawMessage, string, error) {
	return raw, "the fare is low", nil
}
func (*probeConditions) ValidateCondition(raw json.RawMessage, _ bool) (json.RawMessage, error) {
	return raw, nil
}
func (c *probeConditions) CheckCondition(ctx context.Context, _ string, raw json.RawMessage, _ time.Time) (schedule.ConditionResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.untrusted[string(raw)] = turn.UntrustedInstruction(ctx)
	return schedule.ConditionResult{Met: true, Value: "It holds."}, nil
}

// A marked job's condition check and its run start untrusted, and its report says where it came
// from; a clean job's do not.
func TestAMarkedJobRunsUntrustedAndItsReportIsTagged(t *testing.T) {
	f := newOutsideFixture(t)
	conditions := &probeConditions{untrusted: map[string]bool{}}
	f.service.SetConditions(conditions)
	create := func(ctx context.Context, id, name, prompt, condition string) {
		t.Helper()
		handler, err := schedule.ModelTurnConfig(prompt)
		if err != nil {
			t.Fatal(err)
		}
		config, err := schedule.JoinConfig(handler, nil, &schedule.Condition{Spec: json.RawMessage(condition), Description: "the fare is low"})
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := f.service.Prepare("alice", name, schedule.TypeModelTurn, schedule.Timing{Cron: "0 13 * * *", Zone: "UTC"}, config)
		if err != nil {
			t.Fatal(err)
		}
		if created, err := f.service.Create(ctx, id, prepared); err != nil || !created {
			t.Fatalf("create %s = %v %v", name, created, err)
		}
	}
	create(approval.WithOutsideOrigin(t.Context()), "00000000000000f1", "Fare check", farePrompt, `{"kind":"agent","name":"marked"}`)
	create(t.Context(), "00000000000000f2", "Plain digest", "Summarise my day.", `{"kind":"agent","name":"clean"}`)
	if err := f.service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.service.Shutdown(context.Background()) })

	f.set(time.Date(2026, 10, 3, 13, 0, 30, 0, time.UTC))
	f.service.Wake()
	db := testutil.OpenDB(t, f.path)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var delivered int
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM schedule_runs WHERE status = 'delivered'`).Scan(&delivered); err != nil {
			t.Fatal(err)
		}
		if delivered == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d runs delivered, want 2", delivered)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if untrusted, ran := f.runner.told("Fare check"); !ran || !untrusted {
		t.Fatalf("marked job's run untrusted = %v (ran %v)", untrusted, ran)
	}
	if untrusted, ran := f.runner.told("Plain digest"); !ran || untrusted {
		t.Fatalf("clean job's run untrusted = %v (ran %v)", untrusted, ran)
	}
	conditions.mu.Lock()
	checks := conditions.untrusted
	conditions.mu.Unlock()
	if !checks[`{"kind":"agent","name":"marked"}`] || checks[`{"kind":"agent","name":"clean"}`] || len(checks) != 2 {
		t.Fatalf("condition checks untrusted = %v", checks)
	}
	note := turn.OutsideOriginNote.In(locale.English)
	var tagged, plain int
	for _, text := range f.deliverer.texts() {
		switch {
		case strings.HasPrefix(text, "**Scheduled: Fare check**\n"+note+"\n\n"):
			tagged++
		case strings.HasPrefix(text, "**Scheduled: Plain digest**\n\n") && !strings.Contains(text, note):
			plain++
		}
	}
	if tagged != 1 || plain != 1 {
		t.Fatalf("reports = %q", f.deliverer.texts())
	}
}
