// SQLite holds when each job is next due and every occurrence it produced, so an occurrence runs at
// most once across ticks, restarts, and retries.
package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusReady     = "ready"
	StatusDelivered = "delivered"
	StatusSkipped   = "skipped"
	StatusFailed    = "failed"

	// Each kind is counted on its own, and finished jobs count toward neither.
	MaximumJobsPerPrincipal        = 50
	MaximumOneTimeJobsPerPrincipal = 50
)

var ErrTooManyJobs = errors.New("the principal already has the maximum number of scheduled jobs")

// A finished one-time job is kept only until it is pruned or snoozed. A job anchored to one event
// is a one-time job whose RunAt the resolver moves with the event.
type Job struct {
	ID          string
	PrincipalID string
	Name        string
	Type        string
	Cron        string
	RunAt       time.Time
	Zone        string
	Config      json.RawMessage
	Enabled     bool
	TravelPause bool
	// "" is the feed of the job's kind.
	Destination string
	NextRunAt   time.Time
	FinishedAt  time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// Such a job has neither Cron nor RunAt.
	AnchorRepeats bool
	// "" for a job on a clock time, and for an anchored reminder a snooze pinned.
	OccurrenceKey string
	// A repeating anchor never runs for this occurrence again, however the event moves after.
	LastOccurrenceKey string
	// Set when the job was created or changed at once after its conversation read outside content;
	// its runs then start external, with no trusted instruction.
	OutsideAt time.Time
}

func (j Job) OneTime() bool { return !j.RunAt.IsZero() }

func (j Job) Limit() int {
	if j.OneTime() {
		return MaximumOneTimeJobsPerPrincipal
	}
	return MaximumJobsPerPrincipal
}

// The job's name, type, and configuration are read with the run, so it executes what the job said
// when it ran rather than when it was queued.
type Run struct {
	ID           string
	JobID        string
	PrincipalID  string
	ScheduledFor time.Time
	Manual       bool
	Status       string
	ErrorKind    string
	Reply        string
	JobName      string
	JobType      string
	JobZone      string
	JobOneTime   bool
	Config       json.RawMessage
	Destination  string
	JobOutside   bool
	// Known only to the process that executed the run.
	Private bool
	// Known only to the process that executed the run.
	External bool
	// What an earlier delivery attempt already sent.
	DeliveredChunks int
	Delivered       []Sent
}

type Repository interface {
	// A job whose ID already exists is left alone, so executing the same confirmation twice creates
	// one job.
	CreateScheduledJob(ctx context.Context, job Job, limit int) (bool, error)
	ListScheduledJobs(ctx context.Context, principalID string) ([]Job, error)
	LoadScheduledJob(ctx context.Context, principalID, jobID string) (Job, bool, error)
	SetScheduledJobEnabled(ctx context.Context, principalID, jobID string, enabled bool, nextRunAt, now time.Time) (bool, error)
	DeleteScheduledJob(ctx context.Context, principalID, jobID string) (bool, error)
	DeleteUnchangedScheduledJob(ctx context.Context, principalID, jobID string, updatedAt time.Time) (bool, error)
	SetScheduledJobDestination(ctx context.Context, principalID, jobID, destination string) (bool, error)
	SetScheduledJobTravelPause(ctx context.Context, principalID, jobID string, on bool) (bool, error)
	ScheduledJobsWithCron(ctx context.Context, cron string) ([]Job, error)
	ScheduledJobsOfType(ctx context.Context, jobType string) ([]Job, error)
	// A job changed since expectedUpdatedAt, including by a tick advancing it, is left alone.
	UpdateScheduledJob(ctx context.Context, job Job, expectedUpdatedAt time.Time) (bool, error)
	DueScheduledJobs(ctx context.Context, now time.Time) ([]Job, error)
	// Queues the run in the same transaction. A job changed since it was read is left alone, and an
	// occurrence already queued is not queued again.
	AdvanceScheduledJob(ctx context.Context, jobID string, due, next time.Time, run *Run) (bool, error)
	// Forgets the anchored occurrence, so the resolver leaves the new instant alone.
	ReviveScheduledJob(ctx context.Context, principalID, jobID, jobType string, runAt, now time.Time) (bool, error)
	QueueScheduledRun(ctx context.Context, run Run) error
	AnchoredScheduledJobs(ctx context.Context) ([]Job, error)
	// Leaves the job's last change alone, and does not move a job that was moved or run since it
	// was read.
	MoveScheduledJobOccurrence(ctx context.Context, jobID string, expectedNext, runAt, next time.Time, key string) (bool, error)
	// Finishing the job is in the same transaction, and only while it still has the next run it was
	// read with.
	QueueAnchorNotice(ctx context.Context, run Run, finish bool, expectedNext, now time.Time) (bool, error)
	ScheduledRuns(ctx context.Context, statuses ...string) ([]Run, error)
	// A terminal status clears the stored reply; ready stores it.
	TransitionScheduledRun(ctx context.Context, runID, from, to, reply, errorKind string, now time.Time) (bool, error)
	// Counts the job's runs that ended with one of these error kinds since its last run without an
	// error; told is set when one of them was reported or waits to be.
	ScheduledRunFailures(ctx context.Context, jobID string, errorKinds []string) (failures int, told bool, err error)
	SaveScheduledRunProgress(ctx context.Context, runID string, chunks int, messages []Sent, now time.Time) error
	RecoverScheduledRuns(ctx context.Context, reply, errorKind string, now time.Time) (int, error)
	// Keeps a job while any of its runs is still open.
	PruneScheduledRuns(ctx context.Context, before time.Time) error
	// Saving a report again adds only its new messages.
	SaveJobReport(ctx context.Context, report Report, keep int) error
	// Marks the reports it returns as told.
	TakeJobReports(ctx context.Context, principalID string) ([]Report, error)
	RecentJobReports(ctx context.Context, principalID string, since time.Time) ([]Report, error)
	LoadJobReport(ctx context.Context, principalID, reportID string) (Report, bool, error)
	JobReportByMessage(ctx context.Context, principalID string, messageID int64) (Report, bool, error)
	HasJobReports(ctx context.Context, principalID string) (bool, error)
	PruneJobReports(ctx context.Context, before time.Time) error
}

type Occurrence struct {
	RunID        string
	PrincipalID  string
	JobID        string
	JobName      string
	Config       json.RawMessage
	ScheduledFor time.Time
	Location     *time.Location
	Manual       bool
	// nil for a job without a condition and for a manual run.
	Condition   *ConditionFinding
	Destination string
}

// Failed means the check failed and the run went ahead anyway.
type ConditionFinding struct {
	Description string
	Value       string
	Failed      bool
	Private     bool
	External    bool
}

type ConditionResult struct {
	Met   bool
	Value string
	// Set when the value may retell private content or content from outside the household, such as
	// a train service's notice or an agent check's reading.
	Private  bool
	External bool
}

const (
	ErrorKindHandler    = "handler"
	ErrorKindUnreadable = "unreadable"
)

// A failed run still delivers its text, so the owner learns of it, unless NextRunCatchesUp holds it
// back. ErrorKind is a short word for logs, empty for success.
type Result struct {
	Text      string
	ErrorKind string
	// The text may retell Notion page content or NAS file contents the run read.
	Private bool
	// The run read outside content, such as web pages or third-party tool results.
	External bool
	Quiet    bool
	// The next run makes up for this failure, so the user hears of it only when it keeps happening.
	NextRunCatchesUp bool
}

type Handler interface {
	Validate(config json.RawMessage) error
	// An error means the run was interrupted, such as by shutdown, and is left for startup recovery
	// rather than delivered.
	Run(ctx context.Context, occurrence Occurrence) (Result, error)
}

type JobType struct {
	Name    string
	Handler Handler
	// CatchUp is how old a missed occurrence may be and still run once after downtime.
	CatchUp         time.Duration
	MinimumInterval time.Duration
	// Refuses cron schedules.
	Once bool
	// Such a type never asks the model, so its runs skip the bounds on concurrent runs and never
	// wait behind model turns.
	Light         bool
	EditableNotes bool
}
