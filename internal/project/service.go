package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/collection"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

type Repository interface {
	CreateProject(ctx context.Context, project Project, limit int) (bool, error)
	ListProjects(ctx context.Context, principalID string) ([]Project, error)
	CountProjects(ctx context.Context, principalID string) (total, open int, err error)
	LoadProject(ctx context.Context, principalID, projectID string) (Project, bool, error)
	// Saves only while the project was last changed at expectedUpdatedAt; limit applies only to a
	// project that opens again.
	SaveProject(ctx context.Context, project Project, expectedUpdatedAt time.Time, limit int) (bool, error)
	// A zero messageID forgets the message.
	SetProjectSummary(ctx context.Context, principalID, projectID string, messageID int64) error
}

type Proposer interface {
	Propose(context.Context, string, approval.Proposal) (approval.Record, error)
	Act(context.Context, string, approval.Proposal) (string, error)
}

// Logs its own failures.
type Tabs interface {
	ProjectChanged(ctx context.Context, project Project)
}

type Jobs interface {
	ListScheduledJobs(ctx context.Context, principalID string) ([]schedule.Job, error)
}

type Collections interface {
	ListCollections(ctx context.Context, principalID string) ([]collection.Collection, error)
}

type Config struct {
	Now func() time.Time
	// Nil leaves projects without tabs.
	Tabs Tabs
	// Nil leaves the jobs out.
	Jobs Jobs
	// Nil refuses collection links.
	Collections Collections
}

type Service struct {
	repository  Repository
	proposer    Proposer
	tabs        Tabs
	jobs        Jobs
	collections Collections
	now         func() time.Time
	logger      *slog.Logger
	// A lock per principal and project, so writes to one project at once, such as items checked off
	// in one batch of tool calls, apply one after another.
	writes sync.Map
}

// A nil proposer leaves out the tools that change projects.
func NewService(cfg Config, repository Repository, proposer Proposer, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("project repository is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("project logger is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		repository: repository, proposer: proposer, tabs: cfg.Tabs, jobs: cfg.Jobs, collections: cfg.Collections,
		now: now, logger: logger,
	}, nil
}

func (s *Service) Projects(ctx context.Context, principalID string) ([]Project, error) {
	return s.repository.ListProjects(ctx, principalID)
}

var errStale = errors.New("the project changed while it was being saved")

func (s *Service) change(ctx context.Context, principalID, projectID string, apply func(*Project) error) (before, after Project, found bool, err error) {
	lock, _ := s.writes.LoadOrStore(principalID+"\x00"+projectID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		current, found, err := s.repository.LoadProject(ctx, principalID, projectID)
		if err != nil || !found {
			return Project{}, Project{}, false, err
		}
		next := current.clone()
		if err := apply(&next); err != nil {
			return Project{}, Project{}, true, err
		}
		next.UpdatedAt = s.stampAfter(current.UpdatedAt)
		saved, err := s.repository.SaveProject(ctx, next, current.UpdatedAt, MaximumOpenProjects)
		if err != nil {
			return Project{}, Project{}, true, err
		}
		if saved {
			return current, next, true, nil
		}
	}
	return Project{}, Project{}, true, errStale
}

// Truncated as the store keeps it, so a time read back compares equal to the one written.
func (s *Service) stamp() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

// Always later than the time it replaces, so two changes in one millisecond still tell apart.
func (s *Service) stampAfter(previous time.Time) time.Time {
	stamp := s.stamp()
	if !stamp.After(previous) {
		stamp = previous.Add(time.Millisecond)
	}
	return stamp
}

func (s *Service) changed(ctx context.Context, project Project) {
	if s.tabs != nil {
		s.tabs.ProjectChanged(ctx, project)
	}
}

func (s *Service) pendingJobs(ctx context.Context, principalID, projectID string) ([]schedule.Job, error) {
	if s.jobs == nil {
		return nil, nil
	}
	jobs, err := s.jobs.ListScheduledJobs(ctx, principalID)
	if err != nil {
		return nil, err
	}
	destination := thread.ProjectDestination(projectID)
	var routed []schedule.Job
	for _, job := range jobs {
		if job.Destination == destination && job.FinishedAt.IsZero() {
			routed = append(routed, job)
		}
	}
	return routed, nil
}
