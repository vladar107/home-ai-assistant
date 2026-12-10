package wiring

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/vladar107/home-ai-assistant/internal/modelcatalog"
	"github.com/vladar107/home-ai-assistant/internal/research"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/turn"
)

// researchService is the Research service that the daily job, the settings section, and reactions
// share, built once, in the household's zone.
func (a *Assembly) researchService() (*research.Service, error) {
	if a.Research != nil {
		return a.Research, nil
	}
	service, err := research.NewService(a.in.Store, a.location, a.in.Core.Now, a.in.Logger)
	if err != nil {
		return nil, fmt.Errorf("initialize research: %w", err)
	}
	a.Research = service
	return service, nil
}

// buildResearch registers the daily Research job, whose turn runs on the Research model; tests may
// replace the turn through the inputs.
func (a *Assembly) buildResearch(scheduler *schedule.Service) error {
	service, err := a.researchService()
	if err != nil {
		return err
	}
	var researcher research.Researcher = a.in.Researcher
	if researcher == nil {
		researcher = researchTurns{engine: a.Turns, models: a.Models, usage: a.ChatGPT, research: a.in.Core.ResearchModel, chat: a.ChatModel, logger: a.in.Logger}
	}
	job, err := service.JobType(research.JobConfig{Researcher: researcher, Reports: a.in.Store, Switch: researchSwitch{jobs: scheduler}, Notes: a.in.Store, Now: scheduler.Now})
	if err != nil {
		return fmt.Errorf("initialize the Research job: %w", err)
	}
	return scheduler.Register(job)
}

// researchSwitch reads whether the principal's Research job is on from the scheduler.
type researchSwitch struct {
	jobs interface {
		Jobs(ctx context.Context, principalID string) ([]schedule.Job, error)
	}
}

func (r researchSwitch) Enabled(ctx context.Context, principalID string) (bool, error) {
	jobs, err := r.jobs.Jobs(ctx, principalID)
	if err != nil {
		return false, err
	}
	id := schedule.ResearchJobID(principalID)
	for _, job := range jobs {
		if job.ID == id {
			return job.Enabled, nil
		}
	}
	return false, nil
}

// researchEngine is the turn engine as the Research run sees it.
type researchEngine interface {
	RunResearch(ctx context.Context, principalID, message string, model agentruntime.ModelEffort, external bool) (turn.ScheduledReply, error)
}

// researchTurns runs the Research turn on the Research model, or on the chat default when the
// principal's subscription does not offer it, as a job's own model falls back.
type researchTurns struct {
	engine         researchEngine
	models         modelcatalog.Reader
	usage          modelcatalog.CachedUsage
	research, chat agentruntime.ModelEffort
	logger         *slog.Logger
}

func (r researchTurns) RunResearch(ctx context.Context, principalID, message string, external bool) (research.Reply, error) {
	model, fallback, err := modelcatalog.Effective(ctx, r.models, r.usage, principalID, r.research, r.chat)
	if err != nil {
		r.logger.WarnContext(ctx, "research.model_catalog.failed", "principal_id", principalID, "error", err)
	}
	if fallback != "" {
		r.logger.InfoContext(ctx, "research.model.fallback", "principal_id", principalID, "model", r.research.String(), "reason", fallback)
	}
	reply, err := r.engine.RunResearch(ctx, principalID, message, model, external)
	return research.Reply{Text: reply.Text, ErrorKind: reply.ErrorKind, Private: reply.Private, External: reply.External}, err
}
