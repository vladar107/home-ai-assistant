package schedule

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

var (
	undoUnreadable   = locale.T("what to undo could not be read.", "не удалось прочитать, что нужно отменить.")
	undoImpossible   = locale.T("this action cannot be undone.", "это действие нельзя отменить.")
	undoJobGone      = locale.T("the job no longer exists.", "задания больше нет.")
	undoJobRan       = locale.T("the job has already run.", "задание уже выполнялось.")
	undoJobChanged   = locale.T("the job was changed since; change it in /jobs instead.", "задание с тех пор изменили; измени его в /jobs.")
	undoJobMoved     = locale.T("the job was moved since; change it in /jobs instead.", "задание с тех пор перенесли; измени его в /jobs.")
	undoJobForeign   = locale.T("the job belongs to someone else.", "задание принадлежит другому пользователю.")
	undoJobBack      = locale.T("the job is already back.", "задание уже вернулось.")
	undoZoneUnknown  = locale.T("its time zone is no longer known.", "его часовой пояс больше не известен.")
	undoTimePassed   = locale.T("its time, %s, has passed, so it cannot be restored; schedule it again instead.", "его время, %s, уже прошло, поэтому восстановить нельзя; запланируй заново.")
	undoNotSchedule  = locale.T("it can no longer be scheduled (%s).", "его больше нельзя запланировать (%s).")
	undoDeleted      = locale.T("Deleted the scheduled job %s.", "Задание %s удалено.")
	undoRestored     = locale.T("Restored the scheduled job %s as it was.", "Задание %s возвращено как было.")
	undoRestoredGone = locale.T("Restored the scheduled job %s; its earlier runs are not.", "Задание %s восстановлено; прошлые запуски не вернутся.")
)

// undoRefusal refuses an Undo with the reason in English for the model and the logs and in the
// context's language for the user.
func undoRefusal(ctx context.Context, reason locale.Text, args ...any) *approval.UndoRefusal {
	return &approval.UndoRefusal{Reason: reason.FormatIn(locale.English, args...), UserReason: reason.Format(ctx, args...)}
}

// jobUndo reverses a direct job action: After is the job as a create or an update left it, Before
// the job an update replaced, and Removed the whole job a removal deleted.
type jobUndo struct {
	JobID   string         `json:"job_id"`
	After   *jobDefinition `json:"after,omitempty"`
	Before  *Job           `json:"before,omitempty"`
	Removed *Job           `json:"removed,omitempty"`
	// TravelChanged is true when the update changed the travel flag, which is then the only case an
	// Undo restores it; an older payload lacks it and leaves the flag as it is.
	TravelChanged bool `json:"travel_changed,omitempty"`
	// DestinationChanged is true when the update moved the job to or off a project, which is then
	// the only case an Undo restores the destination, and only while it is still Destination, the
	// one the update left; an older payload lacks it and leaves the destination as it is.
	DestinationChanged bool   `json:"destination_changed,omitempty"`
	Destination        string `json:"destination,omitempty"`
}

// jobDefinition is what the user can change about a job. Every run moves a job's UpdatedAt, so an
// Undo compares this instead, and only a change the user made refuses it.
type jobDefinition struct {
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	Cron    string          `json:"cron,omitempty"`
	RunAt   time.Time       `json:"run_at,omitzero"`
	Zone    string          `json:"zone"`
	Config  json.RawMessage `json:"config"`
	Enabled bool            `json:"enabled"`
}

func definitionOf(job Job) jobDefinition {
	return jobDefinition{Name: job.Name, Type: job.Type, Cron: job.Cron, RunAt: job.RunAt, Zone: job.Zone, Config: job.Config, Enabled: job.Enabled}
}

func (d jobDefinition) same(other jobDefinition) bool {
	var config, otherConfig bytes.Buffer
	if json.Compact(&config, d.Config) != nil || json.Compact(&otherConfig, other.Config) != nil {
		return false
	}
	return d.Name == other.Name && d.Type == other.Type && d.Cron == other.Cron && d.RunAt.Equal(other.RunAt) &&
		d.Zone == other.Zone && d.Enabled == other.Enabled && bytes.Equal(config.Bytes(), otherConfig.Bytes())
}

// undoCreate is the payload that deletes a job just created, read back as stored.
func (s *Service) undoCreate(ctx context.Context, principalID, jobID string) (json.RawMessage, error) {
	job, found, err := s.repository.LoadScheduledJob(ctx, principalID, jobID)
	if err != nil || !found {
		return nil, err
	}
	after := definitionOf(job)
	return json.Marshal(jobUndo{JobID: jobID, After: &after})
}

// undoUpdate is the payload that puts back the job an update replaced, with the job as it is now.
func (s *Service) undoUpdate(ctx context.Context, before Job, travelChanged bool) (json.RawMessage, error) {
	job, found, err := s.repository.LoadScheduledJob(ctx, before.PrincipalID, before.ID)
	if err != nil || !found {
		return nil, err
	}
	after := definitionOf(job)
	return json.Marshal(jobUndo{
		JobID: before.ID, After: &after, Before: &before, TravelChanged: travelChanged,
		DestinationChanged: job.Destination != before.Destination, Destination: job.Destination,
	})
}

// Undo reverses a direct job action: it deletes a created job, puts back the job an update
// replaced, or recreates a removed job under its own ID. A job the user changed since, one that is
// gone, and a one-time job whose time has passed are refused.
func (s *Service) Undo(ctx context.Context, record approval.Record, raw json.RawMessage) (approval.Outcome, error) {
	var undo jobUndo
	if err := json.Unmarshal(raw, &undo); err != nil || undo.JobID == "" {
		return approval.Outcome{}, undoRefusal(ctx, undoUnreadable)
	}
	switch {
	case (record.Tool == toolPropose || record.Tool == toolReminderSet) && undo.After != nil:
		return s.undoCreated(ctx, record.PrincipalID, undo)
	case (record.Tool == toolUpdate || record.Tool == toolUpdateNotes) && undo.After != nil && undo.Before != nil:
		return s.undoUpdated(ctx, record.PrincipalID, undo)
	case record.Tool == toolRemove && undo.Removed != nil:
		return s.undoRemoved(ctx, record.PrincipalID, *undo.Removed)
	default:
		return approval.Outcome{}, undoRefusal(ctx, undoImpossible)
	}
}

// current loads the job an Undo works on, refusing one that is gone, was changed since, or has
// already run.
func (s *Service) current(ctx context.Context, principalID string, undo jobUndo) (Job, error) {
	job, found, err := s.repository.LoadScheduledJob(ctx, principalID, undo.JobID)
	if err != nil {
		return Job{}, err
	}
	switch {
	case !found:
		return Job{}, undoRefusal(ctx, undoJobGone)
	case !job.FinishedAt.IsZero():
		return Job{}, undoRefusal(ctx, undoJobRan)
	case !definitionOf(job).same(*undo.After):
		return Job{}, undoRefusal(ctx, undoJobChanged)
	}
	return job, nil
}

func (s *Service) undoCreated(ctx context.Context, principalID string, undo jobUndo) (approval.Outcome, error) {
	job, err := s.current(ctx, principalID, undo)
	if err != nil {
		return approval.Outcome{}, err
	}
	deleted, err := s.repository.DeleteUnchangedScheduledJob(ctx, principalID, job.ID, job.UpdatedAt)
	if err != nil {
		return approval.Outcome{}, err
	}
	if !deleted {
		return approval.Outcome{}, fmt.Errorf("the job %s changed while it was being deleted", job.ID)
	}
	s.logger.InfoContext(ctx, "schedule.job.deleted", "principal_id", principalID, "job_id", job.ID)
	return approval.Outcome{Text: fmt.Sprintf("Deleted the scheduled job %q.", job.Name), UserText: undoDeleted.Format(ctx, quotedIn(locale.From(ctx), job.Name))}, nil
}

func (s *Service) undoUpdated(ctx context.Context, principalID string, undo jobUndo) (approval.Outcome, error) {
	job, err := s.current(ctx, principalID, undo)
	if err != nil {
		return approval.Outcome{}, err
	}
	if undo.DestinationChanged && job.Destination != undo.Destination {
		return approval.Outcome{}, undoRefusal(ctx, undoJobMoved)
	}
	previous := *undo.Before
	prepared, err := s.restorable(ctx, previous)
	if err != nil {
		return approval.Outcome{}, err
	}
	if !undo.TravelChanged {
		prepared.Job.TravelPause = job.TravelPause
	}
	if !undo.DestinationChanged {
		prepared.Job.Destination = job.Destination
	}
	updated, err := s.Update(ctx, job, job.UpdatedAt, prepared)
	if err != nil {
		return approval.Outcome{}, err
	}
	if !updated {
		return approval.Outcome{}, fmt.Errorf("the job %s changed while it was being restored", job.ID)
	}
	return approval.Outcome{Text: fmt.Sprintf("Restored the scheduled job %q as it was.", previous.Name), UserText: undoRestored.Format(ctx, quotedIn(locale.From(ctx), previous.Name))}, nil
}

func (s *Service) undoRemoved(ctx context.Context, principalID string, removed Job) (approval.Outcome, error) {
	if removed.PrincipalID != principalID {
		return approval.Outcome{}, undoRefusal(ctx, undoJobForeign)
	}
	prepared, err := s.restorable(ctx, removed)
	if err != nil {
		return approval.Outcome{}, err
	}
	prepared.Job.Enabled, prepared.Job.CreatedAt = removed.Enabled, removed.CreatedAt
	created, err := s.Create(ctx, removed.ID, prepared)
	if errors.Is(err, ErrTooManyJobs) {
		return approval.Outcome{}, &approval.UndoRefusal{Reason: tooManyText(removed.OneTime()), UserReason: tooManyUserText(ctx, removed.OneTime())}
	}
	if err != nil {
		return approval.Outcome{}, err
	}
	if !created {
		return approval.Outcome{}, undoRefusal(ctx, undoJobBack)
	}
	return approval.Outcome{Text: fmt.Sprintf("Restored the scheduled job %q; its earlier runs are not.", removed.Name), UserText: undoRestoredGone.Format(ctx, quotedIn(locale.From(ctx), removed.Name))}, nil
}

// restorable validates a job as it was, to store it again, with its next run worked out from now.
// A one-time job whose time has passed, or that has already run, cannot come back.
func (s *Service) restorable(ctx context.Context, job Job) (Prepared, error) {
	timing := Timing{Cron: job.Cron, Zone: job.Zone}
	anchored := JobAnchor(job) != nil
	if job.OneTime() {
		location, err := LoadZone(job.Zone)
		if err != nil {
			return Prepared{}, undoRefusal(ctx, undoZoneUnknown)
		}
		if !job.FinishedAt.IsZero() || !job.RunAt.After(s.now()) {
			return Prepared{}, &approval.UndoRefusal{
				Reason:     undoTimePassed.FormatIn(locale.English, FormatOccurrence(job.RunAt, location)),
				UserReason: undoTimePassed.Format(ctx, FormatOccurrenceIn(locale.From(ctx), job.RunAt, location)),
			}
		}
		if !anchored {
			timing.At = job.RunAt.In(location).Format(localTimeLayouts[0])
		}
	}
	prepared, err := s.prepareJob(ctx, job.PrincipalID, job.Name, job.Type, timing, job.Config)
	if err != nil {
		return Prepared{}, undoRefusal(ctx, undoNotSchedule, err.Error())
	}
	prepared.Job.TravelPause, prepared.Job.Destination, prepared.exactDestination = job.TravelPause, job.Destination, true
	prepared.Job.OutsideAt, prepared.exactOutside = job.OutsideAt, true
	if job.OneTime() && !anchored {
		// The stored instant may carry seconds, as a snoozed reminder's does, which the local
		// time above drops.
		prepared.Job.RunAt, prepared.Job.NextRunAt, prepared.Schedule.Once = job.RunAt, job.RunAt, job.RunAt
	}
	return prepared, nil
}
