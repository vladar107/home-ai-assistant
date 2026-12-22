package schedule_test

import (
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

func (f *travelFixture) runSoon(principalID, jobID string) {
	f.t.Helper()
	if err := f.service.RunSoon(f.t.Context(), principalID, jobID); err != nil {
		f.t.Fatal(err)
	}
}

func (f *travelFixture) queued() []schedule.Run {
	f.t.Helper()
	runs, err := f.store.ScheduledRuns(f.t.Context(), schedule.StatusQueued)
	if err != nil {
		f.t.Fatal(err)
	}
	return runs
}

func TestRunSoonQueuesOneUnattendedRun(t *testing.T) {
	f := newTravelFixture(t)
	job := f.create("0000000000000001", "Example job", schedule.Timing{Cron: "0 9 * * *"}, false)
	other := f.create("0000000000000002", "Other job", schedule.Timing{Cron: "0 9 * * *"}, false)
	next := f.job(job.ID).NextRunAt
	f.runSoon("alice", other.ID)
	f.runSoon("alice", job.ID)
	var first schedule.Run
	for _, run := range f.queued() {
		if run.JobID == job.ID {
			first = run
		}
	}
	if first.ID == "" || first.Manual || !first.ScheduledFor.Equal(f.clock()) {
		t.Fatalf("run = %+v, want an unattended one for now", first)
	}
	f.set(f.clock().Add(time.Minute))
	f.runSoon("alice", job.ID)
	if runs := f.runs(job.ID); runs != 1 {
		t.Fatalf("runs = %d, want one while it is queued", runs)
	}

	// A run under way may have read its sources too early, so another one is queued behind it.
	if moved, err := f.store.TransitionScheduledRun(t.Context(), first.ID, schedule.StatusQueued, schedule.StatusRunning, "", "", f.clock()); err != nil || !moved {
		t.Fatalf("start the run: %v %v", moved, err)
	}
	f.runSoon("alice", job.ID)
	f.set(f.clock().Add(time.Minute))
	f.runSoon("alice", job.ID)
	if runs := f.runs(job.ID); runs != 2 {
		t.Fatalf("runs = %d, want one queued behind the running one", runs)
	}
	if got := f.job(job.ID).NextRunAt; !got.Equal(next) {
		t.Fatalf("the schedule moved to %v, was %v", got, next)
	}
}

func TestRunSoonLeavesOtherJobsAlone(t *testing.T) {
	f := newTravelFixture(t)
	off := f.create("0000000000000001", "Switched off", schedule.Timing{Cron: "0 9 * * *"}, false)
	if changed, err := f.service.SetEnabled(t.Context(), "alice", off.ID, false); err != nil || !changed {
		t.Fatalf("disable: %v %v", changed, err)
	}
	on := f.create("0000000000000002", "Alice's job", schedule.Timing{Cron: "0 9 * * *"}, false)
	f.runSoon("alice", off.ID)
	f.runSoon("alice", "0000000000000009")
	f.runSoon("bob", on.ID)
	if got := f.queued(); len(got) != 0 {
		t.Fatalf("runs = %+v, want none", got)
	}
}

// With nothing to report, a run code asked for ends without a message, unlike one the user did.
func TestRunSoonIsSilentWhenItFindsNothing(t *testing.T) {
	f := newTravelFixture(t)
	soon := f.create("0000000000000001", "Soon", schedule.Timing{Cron: "0 9 * * *"}, false)
	manual := f.create("0000000000000002", "By hand", schedule.Timing{Cron: "0 9 * * *"}, false)
	f.start()
	f.runSoon("alice", soon.ID)
	if queued, err := f.service.RunNow(t.Context(), "alice", manual.ID, ""); err != nil || !queued {
		t.Fatalf("run now: %v %v", queued, err)
	}
	for jobID, want := range map[string]string{soon.ID: schedule.StatusSkipped, manual.ID: schedule.StatusDelivered} {
		var got string
		for deadline := time.Now().Add(5 * time.Second); got != want && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			// A user's runs execute one at a time, and a quiet one leaves the next to a later tick.
			f.service.Wake()
			if err := f.db.QueryRowContext(t.Context(), `SELECT status FROM schedule_runs WHERE job_id = ?`, jobID).Scan(&got); err != nil {
				t.Fatal(err)
			}
		}
		if got != want {
			t.Fatalf("job %s ended %q, want %q", jobID, got, want)
		}
	}
}
