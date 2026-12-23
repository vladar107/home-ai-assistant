package schedule_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/store/sqlite"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
)

const (
	catchUpJob     = "0000000000000001"
	catchUpFailure = "The check failed."
)

type failingHandler struct{}

func (failingHandler) Validate(json.RawMessage) error { return nil }
func (failingHandler) Run(context.Context, schedule.Occurrence) (schedule.Result, error) {
	return schedule.Result{Text: catchUpFailure, ErrorKind: "timeout", NextRunCatchesUp: true}, nil
}

type unreliableDeliverer struct {
	discardingDeliverer
	mu   sync.Mutex
	down bool
	sent []string
}

func (d *unreliableDeliverer) SendTrackedReply(_ context.Context, _, _ int64, text string) (int64, int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		return 0, 0, errors.New("connection reset")
	}
	d.sent = append(d.sent, text)
	return int64(len(d.sent)), 0, nil
}

func (d *unreliableDeliverer) setDown(down bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
}

func (d *unreliableDeliverer) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.sent)
}

type catchUpFixture struct {
	t         *testing.T
	store     *sqlite.Store
	deliverer *unreliableDeliverer
	service   *schedule.Service
	mu        sync.Mutex
	now       time.Time
	due       time.Time
}

func newCatchUpFixture(t *testing.T) *catchUpFixture {
	t.Helper()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "state", "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(t.Context(), []identity.ConfiguredPrincipal{{ID: "alice", DisplayName: "Alice", TelegramUserID: 101}}); err != nil {
		t.Fatal(err)
	}
	f := &catchUpFixture{t: t, store: store, deliverer: &unreliableDeliverer{}, now: utc(5, 8, 0), due: utc(5, 8, 0)}
	f.startService()
	prepared, err := f.service.Prepare("alice", "Hourly check", schedule.TypeModelTurn, schedule.Timing{Cron: "0 * * * *"}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if created, err := f.service.Create(t.Context(), catchUpJob, prepared); err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	return f
}

func (f *catchUpFixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *catchUpFixture) startService() {
	f.t.Helper()
	service, err := schedule.NewService(schedule.Config{Zone: "UTC", TickInterval: time.Hour, Now: f.clock},
		f.store, f.store, f.deliverer, &recordingProposer{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.t.Fatal(err)
	}
	if err := service.Register(schedule.JobType{Name: schedule.TypeModelTurn, Handler: failingHandler{}, CatchUp: time.Hour, MinimumInterval: time.Hour}); err != nil {
		f.t.Fatal(err)
	}
	if err := service.Start(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	f.service = service
}

func (f *catchUpFixture) runHour(want string) {
	f.t.Helper()
	f.mu.Lock()
	f.due = f.due.Add(time.Hour)
	f.now = f.due.Add(time.Second)
	f.mu.Unlock()
	f.wait(want)
}

// Waits for the run of the current hour, waking the service because a slot frees after its run is
// stored and the tick of the test never comes.
func (f *catchUpFixture) wait(want string) {
	f.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		f.service.Wake()
		runs, err := f.store.ScheduledRuns(f.t.Context(), want)
		if err != nil {
			f.t.Fatal(err)
		}
		if slices.ContainsFunc(runs, func(run schedule.Run) bool { return run.ScheduledFor.Equal(f.due) }) {
			return
		}
	}
	f.t.Fatalf("the run due at %s never became %s", f.due, want)
}

func TestFailuresTheNextRunMakesUpForAreCountedAcrossARestart(t *testing.T) {
	f := newCatchUpFixture(t)
	f.runHour(schedule.StatusSkipped)
	f.runHour(schedule.StatusSkipped)
	if err := f.service.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.startService()
	f.runHour(schedule.StatusDelivered)
	if sent := f.deliverer.count(); sent != 1 {
		t.Fatalf("messages = %d, want one for the third failure", sent)
	}
}

func TestAFailureReportStillWaitingToBeDeliveredCountsAsTold(t *testing.T) {
	f := newCatchUpFixture(t)
	f.runHour(schedule.StatusSkipped)
	f.runHour(schedule.StatusSkipped)
	f.deliverer.setDown(true)
	f.runHour(schedule.StatusReady)
	waiting := f.due
	f.runHour(schedule.StatusSkipped)
	f.deliverer.setDown(false)
	f.due = waiting
	f.wait(schedule.StatusDelivered)
	if sent := f.deliverer.count(); sent != 1 {
		t.Fatalf("messages = %d, want one for the whole row", sent)
	}
}
