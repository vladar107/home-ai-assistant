package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/conversation/history"
	"github.com/vladar107/home-ai-assistant/internal/modelreply"
	"github.com/vladar107/home-ai-assistant/internal/prompt"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

const (
	// A run missed during an outage is made up by the next one.
	DailyNotesDays = 3

	// dailyNotesCatchUp lets a run missed at 03:00 still happen after a morning restart; a later
	// run makes up anything older.
	dailyNotesCatchUp = 12 * time.Hour
	// dailyNotesMinimumInterval is below a day, because two 03:00 runs are 23 hours apart when the
	// clocks go forward.
	dailyNotesMinimumInterval = time.Hour

	dailyUserRunes         = 1000
	dailyReplyRunes        = 600
	maximumDailyBytes      = 48 << 10
	maximumDailyReplyBytes = 64 << 10
)

type DayReader interface {
	Day(ctx context.Context, principalID string, day time.Time) (history.Day, error)
}

type JobLister interface {
	Jobs(ctx context.Context, principalID string) ([]schedule.Job, error)
}

// Days is nil for a runtime that keeps no session files, which makes every run quiet.
type DailyNotesConfig struct {
	Checker ReviewChecker
	Notes   DailyNotes
	Days    DayReader
	Jobs    JobLister
	Now     func() time.Time
}

func (s *Service) DailyNotesJobType(cfg DailyNotesConfig) (schedule.JobType, error) {
	if cfg.Checker == nil || cfg.Notes == nil || cfg.Jobs == nil {
		return schedule.JobType{}, fmt.Errorf("the daily notes need a checker, notes, and jobs")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return schedule.JobType{
		Name:            schedule.DailyNotesType,
		Handler:         dailyNotes{service: s, config: cfg},
		CatchUp:         dailyNotesCatchUp,
		MinimumInterval: dailyNotesMinimumInterval,
	}, nil
}

func DailyNotesConfigJSON() json.RawMessage { return json.RawMessage(`{}`) }

type dailyNotes struct {
	service *Service
	config  DailyNotesConfig
}

func (dailyNotes) Validate(config json.RawMessage) error {
	decoder := json.NewDecoder(bytes.NewReader(config))
	decoder.DisallowUnknownFields()
	var empty struct{}
	if err := decoder.Decode(&empty); err != nil {
		return fmt.Errorf("the daily notes take no settings")
	}
	return nil
}

// Sends nothing, not even a failure: a day left without a note is tried again by the next run.
func (d dailyNotes) Run(ctx context.Context, occurrence schedule.Occurrence) (schedule.Result, error) {
	if err := d.run(ctx, occurrence); err != nil {
		if ctx.Err() != nil {
			return schedule.Result{}, ctx.Err()
		}
		d.service.logger.WarnContext(ctx, "memory.daily.run_failed", "principal_id", occurrence.PrincipalID, "job_id", occurrence.JobID, "error", err)
	}
	return schedule.Result{Quiet: true}, nil
}

func (d dailyNotes) run(ctx context.Context, occurrence schedule.Occurrence) error {
	s, principalID := d.service, occurrence.PrincipalID
	enabled, err := s.repository.MemoryEnabled(ctx, principalID)
	if err != nil || !enabled {
		return err
	}
	// The days are the household's, as the prompt section and the tool read them.
	location := s.location
	now := d.config.Now().In(location)
	year, month, date := now.Date()
	// Noon is in the right day whatever the clocks do at midnight.
	day := func(offset int) time.Time { return time.Date(year, month, date+offset, 12, 0, 0, 0, location) }
	// Pruning tidies every principal's old notes, so its failure costs this run nothing.
	if _, err := d.config.Notes.PruneDailyNotes(ctx, day(-DailyNoteRetention).Format(DayLayout)); err != nil && ctx.Err() == nil {
		s.logger.WarnContext(ctx, "memory.daily.prune_failed", "principal_id", principalID, "job_id", occurrence.JobID, "error", err)
	}
	if d.config.Days == nil {
		return nil
	}
	since, found, err := d.since(ctx, principalID)
	if err != nil {
		return err
	}
	if !found {
		s.logger.InfoContext(ctx, "memory.daily.no_job", "principal_id", principalID, "job_id", occurrence.JobID)
		return nil
	}
	done, err := d.config.Notes.DailyNoteDays(ctx, principalID, day(-DailyNotesDays).Format(DayLayout), day(-1).Format(DayLayout))
	if err != nil {
		return err
	}
	for offset := -DailyNotesDays; offset < 0; offset++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		current := day(offset)
		name := current.Format(DayLayout)
		if name < since.In(location).Format(DayLayout) || done[name] {
			continue
		}
		if err := d.write(ctx, occurrence, current, since); err != nil {
			return err
		}
	}
	return nil
}

// Nothing said earlier is covered: the user had not agreed, had it forgotten, or had memory off.
// Messages recorded before notices became one paragraph may also hold outside text after the
// [system] one.
func (d dailyNotes) since(ctx context.Context, principalID string) (time.Time, bool, error) {
	jobs, err := d.config.Jobs.Jobs(ctx, principalID)
	if err != nil {
		return time.Time{}, false, err
	}
	id := schedule.DailyNotesJobID(principalID)
	index := slices.IndexFunc(jobs, func(job schedule.Job) bool { return job.ID == id })
	if index < 0 {
		return time.Time{}, false, nil
	}
	floor, err := d.config.Notes.DailyNotesFloor(ctx, principalID)
	if err != nil {
		return time.Time{}, false, err
	}
	if floor.After(jobs[index].CreatedAt) {
		return floor, true, nil
	}
	return jobs[index].CreatedAt, true, nil
}

func (d dailyNotes) write(ctx context.Context, occurrence schedule.Occurrence, day, since time.Time) error {
	s, principalID, name := d.service, occurrence.PrincipalID, day.Format(DayLayout)
	read, err := d.config.Days.Day(ctx, principalID, day)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.logger.WarnContext(ctx, "memory.daily.day_unreadable", "principal_id", principalID, "job_id", occurrence.JobID, "day", name, "error", err)
		return nil
	}
	read.Messages = slices.DeleteFunc(read.Messages, func(message history.DayMessage) bool { return message.At.Before(since) })
	if len(read.Messages) == 0 {
		return nil
	}
	leftOut := 0
	for _, at := range read.LeftOut {
		if !at.Before(since) {
			leftOut++
		}
	}
	lines, dropped := dailyLines(read.Messages)
	message := prompt.DailyNotes(day, MaximumDailyNoteRunes, leftOut, dropped, lines)
	text, errorKind, err := d.config.Checker.RunReview(ctx, principalID, message)
	if err != nil {
		return err
	}
	if errorKind != "" {
		s.logger.WarnContext(ctx, "memory.daily.failed", "principal_id", principalID, "job_id", occurrence.JobID, "day", name, "error_kind", errorKind)
		return nil
	}
	note, ok := decodeDailyNote(text)
	if !ok {
		s.logger.WarnContext(ctx, "memory.daily.unreadable", "principal_id", principalID, "job_id", occurrence.JobID, "day", name, "reply_bytes", len(text))
		return nil
	}
	note = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n").Replace(note)
	note = strings.TrimSpace(clip.Runes(strings.TrimSpace(note), MaximumDailyNoteRunes))
	// A Forget everything or a memory switch during the turn may have raised the floor past this day's
	// messages, which the note must not keep.
	floor, err := d.config.Notes.DailyNotesFloor(ctx, principalID)
	if err != nil {
		return err
	}
	if floor.After(since) {
		s.logger.InfoContext(ctx, "memory.daily.forgotten", "principal_id", principalID, "job_id", occurrence.JobID, "day", name)
		return nil
	}
	saved, err := d.config.Notes.SaveDailyNote(ctx, principalID, DailyNote{Day: name, Note: note, LeftOut: leftOut, CreatedAt: d.config.Now()})
	if err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "memory.daily.done", "principal_id", principalID, "job_id", occurrence.JobID, "day", name,
		"messages", len(read.Messages), "left_out", leftOut, "dropped", dropped, "empty", note == "", "saved", saved)
	return nil
}

// Line breaks and the application's marker are flattened, so pasted text cannot pass for a line of
// its own.
func dailyLines(messages []history.DayMessage) (string, int) {
	lines := make([]string, len(messages))
	for index, message := range messages {
		speaker, limit := "you", dailyReplyRunes
		if message.User {
			speaker, limit = "the user", dailyUserRunes
		}
		text := strings.Join(strings.Fields(strings.ReplaceAll(message.Text, prompt.Marker, " ")), " ")
		lines[index] = message.At.Format("15:04") + " " + speaker + ": " + clip.Runes(text, limit)
	}
	first, size := len(lines), 0
	for first > 0 && size+len(lines[first-1])+1 <= maximumDailyBytes {
		first--
		size += len(lines[first]) + 1
	}
	return strings.Join(lines[first:], "\n"), first
}

type dailyReply struct {
	Note *string `json:"note"`
}

func decodeDailyNote(text string) (string, bool) {
	decoded, ok := modelreply.Decode[dailyReply](text, maximumDailyReplyBytes)
	if !ok || decoded.Note == nil {
		return "", false
	}
	return *decoded.Note, true
}
