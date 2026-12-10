package wiring

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/conversation"
	"github.com/vladar107/home-ai-assistant/internal/identity"
	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/research"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/testutil"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

type listedModels []modelcatalog.Model

func (m listedModels) Models(context.Context, string) ([]modelcatalog.Model, error) { return m, nil }

type modelRecorder struct {
	models    []agentruntime.ModelEffort
	externals []bool
}

func (r *modelRecorder) RunResearch(_ context.Context, _, _ string, model agentruntime.ModelEffort, external bool) (turn.ScheduledReply, error) {
	r.models = append(r.models, model)
	r.externals = append(r.externals, external)
	return turn.ScheduledReply{Text: `{"message":"","notes":""}`, External: true}, nil
}

// The Research turn runs on the Research model while the principal's subscription offers it, and
// on the chat default when it does not, as a job's own model falls back; whether it starts external
// reaches the engine.
func TestResearchTurnsRunOnTheResearchModelOrFallBack(t *testing.T) {
	t.Parallel()
	want := agentruntime.ModelEffort{Model: "model-strong", Effort: "high"}
	chat := agentruntime.ModelEffort{Model: "model-chat", Effort: "medium"}
	engine := &modelRecorder{}
	turns := researchTurns{engine: engine, research: want, chat: chat, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	turns.models = listedModels{{ID: "model-strong", Efforts: []string{"medium", "high"}}, {ID: "model-chat", Efforts: []string{"medium"}}}
	reply, err := turns.RunResearch(t.Context(), "alice", "Look around.", true)
	if err != nil || !reply.External || reply.Text == "" {
		t.Fatalf("reply = %+v %v", reply, err)
	}
	turns.models = listedModels{{ID: "model-chat", Efforts: []string{"medium"}}}
	if _, err := turns.RunResearch(t.Context(), "alice", "Look around.", false); err != nil {
		t.Fatal(err)
	}
	if len(engine.models) != 2 || engine.models[0] != want || engine.models[1] != chat {
		t.Fatalf("models = %+v, want %+v then %+v", engine.models, want, chat)
	}
	if !slices.Equal(engine.externals, []bool{true, false}) {
		t.Fatalf("turns started external = %v", engine.externals)
	}
}

// The Research run reads its switch from the principal's own Research job: on while the job is
// enabled, off once it is paused, and off for a principal without one.
func TestResearchSwitchReadsThePrincipalsJob(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := testutil.OpenStore(t, filepath.Join(t.TempDir(), "state", "assistant.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	if err := store.BootstrapConfiguredPrincipals(ctx, []identity.ConfiguredPrincipal{
		{ID: "alice", DisplayName: "Alice", TelegramUserID: 101},
		{ID: "bob", DisplayName: "Bob", TelegramUserID: 102},
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	now := func() time.Time { return time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC) }
	scheduler, err := schedule.NewService(schedule.Config{Zone: "UTC", Now: now}, store, store, struct{ conversation.Deliverer }{}, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	service, err := research.NewService(store, time.UTC, now, logger)
	if err != nil {
		t.Fatal(err)
	}
	researchSwitch := researchSwitch{jobs: scheduler}
	job, err := service.JobType(research.JobConfig{Researcher: researchTurns{engine: &modelRecorder{}, logger: logger}, Reports: store, Switch: researchSwitch, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Register(job); err != nil {
		t.Fatal(err)
	}
	prepared, err := scheduler.Prepare("alice", schedule.ResearchName, schedule.ResearchType, schedule.Timing{Cron: schedule.ResearchCron}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	id := schedule.ResearchJobID("alice")
	if created, err := scheduler.Create(ctx, id, prepared); err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}

	if on, err := researchSwitch.Enabled(ctx, "alice"); err != nil || !on {
		t.Fatalf("switch of an enabled job = %v %v", on, err)
	}
	if on, err := researchSwitch.Enabled(ctx, "bob"); err != nil || on {
		t.Fatalf("switch of a principal without the job = %v %v", on, err)
	}
	if _, err := scheduler.SetEnabled(ctx, "alice", id, false); err != nil {
		t.Fatal(err)
	}
	if on, err := researchSwitch.Enabled(ctx, "alice"); err != nil || on {
		t.Fatalf("switch of a paused job = %v %v", on, err)
	}
}
