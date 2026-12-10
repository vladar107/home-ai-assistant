// Package schedule is the durable scheduler. Jobs belong to one principal and carry a cron
// expression, a single instant, or an anchor to an event, a time zone, a typed configuration,
// and optionally a condition checked when they are due; SQLite holds when each job is next due and
// every occurrence it produced, so an occurrence runs at most once across ticks, restarts, and
// retries. What an occurrence does is decided by its job type, registered in code.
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

	// MaximumJobsPerPrincipal bounds recurring jobs and MaximumOneTimeJobsPerPrincipal pending
	// one-time ones; each kind is counted on its own, and finished jobs count toward neither.
	MaximumJobsPerPrincipal        = 50
	MaximumOneTimeJobsPerPrincipal = 50
)

// ErrTooManyJobs reports that the principal already holds the maximum number of jobs of the kind.
var ErrTooManyJobs = errors.New("the principal already has the maximum number of scheduled jobs")

// Job runs on its cron expression, once at RunAt, or, when AnchorRepeats is set, at an offset from
// each event its anchor matches. A one-time job is finished once its run is queued and is then kept
// only until it is pruned or snoozed. A job anchored to one event is a one-time job whose RunAt the
// anchor resolver moves with the event.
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
	// TravelPause keeps a recurring job silent for occurrences that fall inside a trip.
	TravelPause bool
	// Destination is where the job's runs go instead of the feed of their kind, such as a trip's
	// tab; "" is the feed.
	Destination string
	NextRunAt   time.Time
	FinishedAt  time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// AnchorRepeats marks a job anchored to an event that repeats, which has neither Cron nor RunAt.
	AnchorRepeats bool
	// OccurrenceKey names the anchored event occurrence NextRunAt points at, such as a calendar
	// event's ID; "" for a job on a clock time, and for an anchored reminder a snooze pinned.
	OccurrenceKey string
	// LastOccurrenceKey is the occurrence a repeating anchor last ran for, which it never runs for
	// again, however the event moves after.
	LastOccurrenceKey string
	// OutsideAt is when the job was created or changed at once after its conversation read outside
	// content; zero when it never was. Its runs then start external, with no trusted instruction.
	OutsideAt time.Time
}

func (j Job) OneTime() bool { return !j.RunAt.IsZero() }

// Limit is how many unfinished jobs of this job's kind a principal may hold.
func (j Job) Limit() int {
	if j.OneTime() {
		return MaximumOneTimeJobsPerPrincipal
	}
	return MaximumJobsPerPrincipal
}

// Run is one occurrence of a job. The job's name, type, and configuration are read with it, so a
// run executes what the job said when it ran rather than when it was queued.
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
	// Destination is the job's, read with the run like its name.
	Destination string
	// JobOutside is true when the job carries the outside-origin mark, read with the run like its
	// name.
	JobOutside bool
	// Private is true when the reply may retell Notion page content or NAS file contents. It is
	// known only to the process that executed the run.
	Private bool
	// External is true when the run read outside content such as web pages or third-party tool
	// results. Like Private, it is known only to the process that executed the run.
	External bool
	// DeliveredChunks is how many of the report's chunks an earlier delivery attempt already sent,
	// and Delivered the messages of those it sent as text.
	DeliveredChunks int
	Delivered       []Sent
}

type Repository interface {
	// CreateScheduledJob stores a new job unless the principal already holds limit unfinished jobs
	// of the same kind, recurring or one-time, which returns ErrTooManyJobs. A job whose ID already
	// exists is left alone and reported as not created, so executing the same confirmation twice
	// creates one job.
	CreateScheduledJob(ctx context.Context, job Job, limit int) (bool, error)
	// ListScheduledJobs returns the principal's unfinished jobs, recurring ones first and one-time
	// ones by when they are due.
	ListScheduledJobs(ctx context.Context, principalID string) ([]Job, error)
	LoadScheduledJob(ctx context.Context, principalID, jobID string) (Job, bool, error)
	SetScheduledJobEnabled(ctx context.Context, principalID, jobID string, enabled bool, nextRunAt, now time.Time) (bool, error)
	DeleteScheduledJob(ctx context.Context, principalID, jobID string) (bool, error)
	// DeleteUnchangedScheduledJob deletes the job only while it was last changed at updatedAt.
	DeleteUnchangedScheduledJob(ctx context.Context, principalID, jobID string, updatedAt time.Time) (bool, error)
	// SetScheduledJobDestination sets the destination of a job that has none.
	SetScheduledJobDestination(ctx context.Context, principalID, jobID, destination string) (bool, error)
	// SetScheduledJobTravelPause sets the travel flag of an unfinished recurring job.
	SetScheduledJobTravelPause(ctx context.Context, principalID, jobID string, on bool) (bool, error)
	// ScheduledJobsWithCron returns every principal's unfinished recurring jobs with the cron.
	ScheduledJobsWithCron(ctx context.Context, cron string) ([]Job, error)
	// ScheduledJobsOfType returns every principal's unfinished jobs of the type.
	ScheduledJobsOfType(ctx context.Context, jobType string) ([]Job, error)
	// UpdateScheduledJob replaces an unfinished job's name, schedule, zone, configuration, travel
	// flag, destination, and next run, keeping its type, owner, and pause state. A job changed since expectedUpdatedAt, including
	// by a tick advancing it, is left alone and reported as not updated.
	UpdateScheduledJob(ctx context.Context, job Job, expectedUpdatedAt time.Time) (bool, error)
	DueScheduledJobs(ctx context.Context, now time.Time) ([]Job, error)
	// AdvanceScheduledJob moves an enabled job from the occurrence it was due at to next, or
	// finishes a one-time job when next is zero, and, when run is set, queues that run in the same
	// transaction. A repeating anchored job's occurrence becomes its last one. A job changed since it was read is left alone, and an occurrence already queued
	// is not queued again.
	AdvanceScheduledJob(ctx context.Context, jobID string, due, next time.Time, run *Run) (bool, error)
	// ReviveScheduledJob moves a finished one-time job of the given type to a new instant and
	// makes it pending again, forgetting its anchored occurrence so the resolver leaves the new
	// instant alone. Any other job is left alone and reported as not revived.
	ReviveScheduledJob(ctx context.Context, principalID, jobID, jobType string, runAt, now time.Time) (bool, error)
	QueueScheduledRun(ctx context.Context, run Run) error
	// AnchoredScheduledJobs returns every principal's unfinished jobs with an anchor.
	AnchoredScheduledJobs(ctx context.Context) ([]Job, error)
	// MoveScheduledJobOccurrence moves an unfinished job from the next run it was read with to
	// another occurrence, and a one-time job's instant with it, leaving its last change alone. A job
	// moved or run since it was read is left alone and reported as not moved.
	MoveScheduledJobOccurrence(ctx context.Context, jobID string, expectedNext, runAt, next time.Time, key string) (bool, error)
	// QueueAnchorNotice stores a ready run that tells the job's owner about its anchor and, with
	// finish, finishes the job in the same transaction while it still has the next run it was read
	// with.
	QueueAnchorNotice(ctx context.Context, run Run, finish bool, expectedNext, now time.Time) (bool, error)
	// ScheduledRuns returns the runs in the given statuses together with their job's fields.
	ScheduledRuns(ctx context.Context, statuses ...string) ([]Run, error)
	// TransitionScheduledRun moves a run from one status to another. A terminal status clears the
	// stored reply; ready stores it.
	TransitionScheduledRun(ctx context.Context, runID, from, to, reply, errorKind string, now time.Time) (bool, error)
	// SaveScheduledRunProgress records how many of a ready run's chunks are in the chat and the
	// messages they were sent as.
	SaveScheduledRunProgress(ctx context.Context, runID string, chunks int, messages []Sent, now time.Time) error
	// RecoverScheduledRuns moves every run left running by a previous process to ready with the
	// given reply, returning how many there were.
	RecoverScheduledRuns(ctx context.Context, reply, errorKind string, now time.Time) (int, error)
	// PruneScheduledRuns removes runs and finished one-time jobs that finished before the given
	// instant, keeping a job while any of its runs is still open.
	PruneScheduledRuns(ctx context.Context, before time.Time) error
	// SaveJobReport keeps a delivered report and the messages it was sent as, then drops the
	// principal's oldest reports beyond keep. Saving a report again adds only its new messages.
	SaveJobReport(ctx context.Context, report Report, keep int) error
	// TakeJobReports returns the principal's reports no turn has been told of, oldest first, and
	// marks them told.
	TakeJobReports(ctx context.Context, principalID string) ([]Report, error)
	// RecentJobReports returns the principal's reports delivered at or after since, newest first.
	RecentJobReports(ctx context.Context, principalID string, since time.Time) ([]Report, error)
	LoadJobReport(ctx context.Context, principalID, reportID string) (Report, bool, error)
	// JobReportByMessage returns the principal's report that was sent as the given message.
	JobReportByMessage(ctx context.Context, principalID string, messageID int64) (Report, bool, error)
	HasJobReports(ctx context.Context, principalID string) (bool, error)
	// PruneJobReports removes reports delivered before the given instant, and the watch alert
	// messages sent before it.
	PruneJobReports(ctx context.Context, before time.Time) error
}

// Occurrence is what a job type's handler receives: one run of one principal's job.
type Occurrence struct {
	RunID        string
	PrincipalID  string
	JobID        string
	JobName      string
	Config       json.RawMessage
	ScheduledFor time.Time
	Location     *time.Location
	// Manual is true for a run the user asked for outside the schedule.
	Manual bool
	// Condition is what the job's condition found when it was checked for this run; nil for a job
	// without one and for a manual run.
	Condition *ConditionFinding
	// Destination is the job's, such as the project its runs go to, or "".
	Destination string
}

// ConditionFinding is what a run's condition check found: the value it holds at, or that it
// failed and the run went ahead anyway. Private and External say what the value may retell, as a
// run's own result does.
type ConditionFinding struct {
	Description string
	Value       string
	Failed      bool
	Private     bool
	External    bool
}

// ConditionResult is one check of a job's condition.
type ConditionResult struct {
	Met   bool
	Value string
	// Private and External are set when the value may retell private content or content from
	// outside the household, such as a train service's notice or an agent check's reading.
	Private  bool
	External bool
}

// Result is the text to deliver to the job's owner. ErrorKind is empty for success and a short
// word for logs otherwise; a failed run still delivers its text, so the owner learns of it.
type Result struct {
	Text      string
	ErrorKind string
	// Private is true when the text may retell Notion page content or NAS file contents the run
	// read.
	Private bool
	// External is true when the run read outside content such as web pages or third-party tool
	// results.
	External bool
	// Quiet is true when the run has nothing to report; the scheduler then sends nothing.
	Quiet bool
}

type Handler interface {
	// Validate checks a job's configuration before it is proposed or stored.
	Validate(config json.RawMessage) error
	// Run performs one occurrence. An error means the run was interrupted, such as by shutdown,
	// and is left for startup recovery rather than delivered.
	Run(ctx context.Context, occurrence Occurrence) (Result, error)
}

// JobType is a registered kind of job and the rules every job of that kind follows.
type JobType struct {
	Name    string
	Handler Handler
	// CatchUp is how old a missed occurrence may be and still run once after downtime.
	CatchUp time.Duration
	// MinimumInterval is the least time allowed between two occurrences of one job.
	MinimumInterval time.Duration
	// Once refuses cron schedules, for a type whose jobs only make sense a single time.
	Once bool
	// Light marks a type whose runs never ask the model, such as a reminder. Its runs skip the
	// bounds on concurrent runs, so they never wait behind model turns.
	Light bool
	// EditableNotes marks a built-in type whose jobs hold the user's notes in their configuration,
	// which schedule_update changes while everything else about the job stays fixed.
	EditableNotes bool
}
