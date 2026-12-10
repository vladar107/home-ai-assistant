package schedule_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/tools"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

type recordingProposer struct{ proposals []approval.Proposal }

func (p *recordingProposer) Propose(_ context.Context, principalID string, proposal approval.Proposal) (approval.Record, error) {
	p.proposals = append(p.proposals, proposal)
	return approval.Record{PrincipalID: principalID, Tool: proposal.Tool, Arguments: proposal.Arguments}, nil
}

func (p *recordingProposer) Act(ctx context.Context, principalID string, proposal approval.Proposal) (string, error) {
	_, err := p.Propose(ctx, principalID, proposal)
	return approval.ProposedText, err
}

// outsideProposer stands in for the approval service at its boundary. In a clean turn it makes each
// change at once through the scheduler's executor. After outside content it makes a change that
// opted in at once with the outside origin, as one the intent gate judged requested, and proposes
// the rest.
type outsideProposer struct {
	service   *schedule.Service
	external  bool
	proposals []approval.Proposal
	acted     []approval.Record
	outcomes  []approval.Outcome
}

func (p *outsideProposer) Propose(_ context.Context, principalID string, proposal approval.Proposal) (approval.Record, error) {
	p.proposals = append(p.proposals, proposal)
	return approval.Record{PrincipalID: principalID, Tool: proposal.Tool, Arguments: proposal.Arguments}, nil
}

func (p *outsideProposer) Act(ctx context.Context, principalID string, proposal approval.Proposal) (string, error) {
	if p.external {
		if !proposal.ActAfterOutside {
			_, err := p.Propose(ctx, principalID, proposal)
			return approval.ProposedText, err
		}
		ctx = approval.WithOutsideOrigin(ctx)
	}
	record := approval.Record{ID: fmt.Sprintf("%016x", len(p.acted)+1), PrincipalID: principalID, Tool: proposal.Tool, Arguments: proposal.Arguments}
	outcome, err := p.service.ExecuteApproved(ctx, record)
	if err != nil {
		return "", err
	}
	p.acted = append(p.acted, record)
	p.outcomes = append(p.outcomes, outcome)
	return outcome.Text, nil
}

// probeRunner is the turn engine of a scheduled run: it records whether each run's turn was told
// that its instructions are untrusted, by the job name the turn's message carries.
type probeRunner struct {
	mu        sync.Mutex
	untrusted map[string]bool
}

func (r *probeRunner) RunScheduled(ctx context.Context, _, _, message string, _ agentruntime.ModelEffort) (turn.ScheduledReply, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range []string{"Fare check", "Plain digest"} {
		if strings.Contains(message, name) {
			r.untrusted[name] = turn.UntrustedInstruction(ctx)
		}
	}
	return turn.ScheduledReply{Text: "Fares checked."}, nil
}

func (r *probeRunner) told(name string) (bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	untrusted, ran := r.untrusted[name]
	return untrusted, ran
}

// textDeliverer keeps the text of every report it sends.
type textDeliverer struct {
	mu   sync.Mutex
	sent []string
}

func (d *textDeliverer) SendReply(context.Context, int64, int64, string) error { return nil }
func (d *textDeliverer) SendTrackedReply(_ context.Context, _, _ int64, text string) (int64, int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, text)
	return int64(len(d.sent)), 0, nil
}
func (d *textDeliverer) SendTyping(context.Context, int64) error { return nil }
func (d *textDeliverer) SendMessageDraft(context.Context, int64, int64, string, bool) error {
	return nil
}

func (d *textDeliverer) texts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.sent...)
}

type outsideFixture struct {
	t         *testing.T
	service   *schedule.Service
	store     *sqlite.Store
	path      string
	proposer  *outsideProposer
	runner    *probeRunner
	deliverer *textDeliverer
	mu        sync.Mutex
	now       time.Time
}

func newOutsideFixture(t *testing.T) *outsideFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "assistant.sqlite")
	store := testutil.OpenStore(t, path)
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	f := &outsideFixture{
		t: t, store: store, path: path, proposer: &outsideProposer{}, runner: &probeRunner{untrusted: map[string]bool{}},
		deliverer: &textDeliverer{}, now: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC),
	}
	service, err := schedule.NewService(
		schedule.Config{Zone: "Europe/Amsterdam", TickInterval: time.Hour, Now: f.clock},
		store, store, f.deliverer, f.proposer, slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, jobType := range []schedule.JobType{schedule.Reminder(f.clock), service.ModelTurn(f.runner)} {
		if err := service.Register(jobType); err != nil {
			t.Fatal(err)
		}
	}
	f.proposer.service = service
	f.service = service
	return f
}

func (f *outsideFixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *outsideFixture) set(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = at
}

func (f *outsideFixture) call(name, arguments string) tools.Result {
	f.t.Helper()
	result, err := f.service.Execute(f.t.Context(), "alice", tools.Call{Name: name, Arguments: json.RawMessage(arguments)})
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *outsideFixture) pending() int {
	f.t.Helper()
	jobs, err := f.store.ListScheduledJobs(f.t.Context(), "alice")
	if err != nil {
		f.t.Fatal(err)
	}
	return len(jobs)
}

func (f *outsideFixture) job(id string) (schedule.Job, bool) {
	f.t.Helper()
	job, found, err := f.store.LoadScheduledJob(f.t.Context(), "alice", id)
	if err != nil {
		f.t.Fatal(err)
	}
	return job, found
}

// undoLast undoes the change the proposer made last.
func (f *outsideFixture) undoLast() (approval.Outcome, error) {
	f.t.Helper()
	last := len(f.proposer.acted) - 1
	return f.service.Undo(f.t.Context(), f.proposer.acted[last], f.proposer.outcomes[last].Undo)
}

const reminderArguments = `{"text":"Call mom","at":"2026-10-04 17:00"}`

// In a clean turn a reminder is set at once with an Undo that deletes it while it has not gone off.
func TestReminderIsSetAtOnceAndUndone(t *testing.T) {
	f := newOutsideFixture(t)

	result := f.call("reminder_set", reminderArguments)
	if result.IsError || !strings.HasPrefix(result.Text, "Reminder set for Sun 4 Oct 17:00") || !strings.Contains(result.Text, "(id 0000000000000001)") {
		t.Fatalf("result = %+v", result)
	}
	if f.pending() != 1 || len(f.proposer.proposals) != 0 || len(f.proposer.outcomes[0].Undo) == 0 {
		t.Fatalf("jobs = %d, proposals = %d, undo = %s", f.pending(), len(f.proposer.proposals), f.proposer.outcomes[0].Undo)
	}
	if undone, err := f.undoLast(); err != nil || !strings.HasPrefix(undone.Text, "Deleted the scheduled job") {
		t.Fatalf("undo = %+v %v", undone, err)
	}
	if f.pending() != 0 {
		t.Fatalf("jobs after undo = %d", f.pending())
	}
}

// A reminder that already went off is not deleted by an Undo.
func TestReminderUndoIsRefusedOnceItWentOff(t *testing.T) {
	f := newOutsideFixture(t)
	f.call("reminder_set", reminderArguments)
	job, _ := f.job(f.proposer.acted[0].ID)
	if advanced, err := f.store.AdvanceScheduledJob(t.Context(), job.ID, job.NextRunAt, time.Time{}, nil); err != nil || !advanced {
		t.Fatalf("finish = %v %v", advanced, err)
	}

	var refusal *approval.UndoRefusal
	if _, err := f.undoLast(); !errors.As(err, &refusal) || refusal.Reason != "the job has already run." {
		t.Fatalf("undo = %v", err)
	}
	if _, found := f.job(job.ID); !found {
		t.Fatal("the reminder that went off was deleted")
	}
}

// After outside content a reminder never acts at once, so its text waits for the user's Confirm.
func TestReminderAfterOutsideContentIsProposedAndConfirmedLater(t *testing.T) {
	f := newOutsideFixture(t)
	f.proposer.external = true

	result := f.call("reminder_set", reminderArguments)
	if result.IsError || result.Text != approval.ProposedText {
		t.Fatalf("result = %+v", result)
	}
	if f.pending() != 0 || len(f.proposer.proposals) != 1 {
		t.Fatalf("jobs = %d, proposals = %d", f.pending(), len(f.proposer.proposals))
	}
	proposal := f.proposer.proposals[0]
	if proposal.Tool != "reminder_set" || proposal.ActAfterOutside || string(proposal.Arguments) != `{"text":"Call mom","at":"2026-10-04 17:00","zone":"Europe/Amsterdam"}` {
		t.Fatalf("proposal = %s %s %v", proposal.Tool, proposal.Arguments, proposal.ActAfterOutside)
	}
	if proposal.Summary != "Set a reminder for Sun 4 Oct 17:00 CEST:\nCall mom" {
		t.Fatalf("summary = %q", proposal.Summary)
	}

	outcome, err := f.service.ExecuteApproved(t.Context(), approval.Record{ID: "0123456789abcdef", PrincipalID: "alice", Tool: proposal.Tool, Arguments: proposal.Arguments})
	if err != nil || !strings.HasPrefix(outcome.Text, "Reminder set for ") {
		t.Fatalf("outcome = %+v %v", outcome, err)
	}
	if job, found := f.job("0123456789abcdef"); !found || !job.OutsideAt.IsZero() {
		t.Fatalf("confirmed reminder = %+v %v, want it stored unmarked", job, found)
	}
}

func TestReminderConfirmationFailsWhenTheTimeHasPassed(t *testing.T) {
	f := newOutsideFixture(t)
	f.proposer.external = true
	f.call("reminder_set", reminderArguments)
	proposal := f.proposer.proposals[0]

	f.set(time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC))
	_, err := f.service.ExecuteApproved(t.Context(), approval.Record{ID: "0123456789abcdef", PrincipalID: "alice", Tool: proposal.Tool, Arguments: proposal.Arguments})
	var actionErr *approval.ActionError
	if !errors.As(err, &actionErr) || !strings.Contains(actionErr.Text, "already passed") || f.pending() != 0 {
		t.Fatalf("err = %v, jobs = %d", err, f.pending())
	}
}

func TestReminderConfirmationFailsWhenTheQueueIsFull(t *testing.T) {
	f := newOutsideFixture(t)
	for index := range schedule.MaximumOneTimeJobsPerPrincipal {
		at := time.Date(2026, 10, 4, 8, index, 0, 0, time.UTC).Format("2006-01-02 15:04")
		if result := f.call("reminder_set", `{"text":"Filler","at":"`+at+`","timezone":"UTC"}`); result.IsError {
			t.Fatalf("filler %d = %+v", index, result)
		}
	}
	if result := f.call("reminder_set", reminderArguments); !result.IsError || !strings.Contains(result.Text, "pending reminders") {
		t.Fatalf("one reminder too many = %+v", result)
	}

	arguments := json.RawMessage(`{"text":"Call mom","at":"2026-10-04 17:00","zone":"Europe/Amsterdam"}`)
	_, err := f.service.ExecuteApproved(t.Context(), approval.Record{ID: "fedcba9876543210", PrincipalID: "alice", Tool: "reminder_set", Arguments: arguments})
	var actionErr *approval.ActionError
	if !errors.As(err, &actionErr) || actionErr.Reason != "too_many" {
		t.Fatalf("err = %v", err)
	}
}
