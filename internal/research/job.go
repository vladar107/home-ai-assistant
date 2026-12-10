package research

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
)

const (
	jobCatchUp         = 12 * time.Hour
	jobMinimumInterval = time.Hour
	// maximumReplyBytes bounds the reply read as JSON: the notes and the message at their limits,
	// with room for escaping.
	maximumReplyBytes = 64 << 10
)

// Reply is what the run's turn produced: the model's reply, and a short failure word when the text
// explains a failure instead. Private and External say what the turn read, as a scheduled reply's
// do.
type Reply struct {
	Text      string
	ErrorKind string
	Private   bool
	External  bool
}

// Researcher runs the run's turn: one unattended turn with read-only tools, memory, and web search
// on the principal's own subscription, under no turn key, so nothing its tools stage goes out.
// external starts the turn as one that already read outside content, because its message carries
// some, so its web searches are checked from the start.
type Researcher interface {
	RunResearch(ctx context.Context, principalID, message string, external bool) (Reply, error)
}

// Reports lists the principal's job reports delivered at or after since, newest first; it is the
// store.
type Reports interface {
	RecentJobReports(ctx context.Context, principalID string, since time.Time) ([]schedule.Report, error)
}

// Switch reports whether the principal's Research job is on; it is the scheduler's job list.
type Switch interface {
	Enabled(ctx context.Context, principalID string) (bool, error)
}

// DailyNotes lists the principal's daily notes and says whether memory is on; it is the store. A run
// reads no notes while memory is off.
type DailyNotes interface {
	ListDailyNotes(ctx context.Context, principalID, from, until string) ([]memory.DailyNote, error)
	MemoryEnabled(ctx context.Context, principalID string) (bool, error)
}

// JobConfig is what the daily Research run needs besides the service.
type JobConfig struct {
	Researcher Researcher
	Reports    Reports
	Switch     Switch
	// Notes may be nil, which leaves the daily notes out of the run's message.
	Notes DailyNotes
	Now   func() time.Time
}

// JobType is the job type of the daily Research run. Its jobs hold the user's brief as their
// notes.
func (s *Service) JobType(cfg JobConfig) (schedule.JobType, error) {
	if cfg.Researcher == nil || cfg.Reports == nil || cfg.Switch == nil {
		return schedule.JobType{}, fmt.Errorf("the Research job needs a researcher, reports, and a switch")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return schedule.JobType{
		Name:            schedule.ResearchType,
		Handler:         job{service: s, config: cfg},
		CatchUp:         jobCatchUp,
		MinimumInterval: jobMinimumInterval,
		EditableNotes:   true,
	}, nil
}

type job struct {
	service *Service
	config  JobConfig
}

func (job) Validate(config json.RawMessage) error { return schedule.ValidateNotesConfig(config) }

// reply is the JSON the run's model answers with. Both fields must be present, so a reply that
// leaves out the notes never deletes them.
type reply struct {
	Message *string `json:"message"`
	Notes   *string `json:"notes"`
}

// Run makes one Research turn, unless the job is off or the cap is reached, and sends its find, if
// any. The cap is counted at the time the run happens, which is also when a find is logged as
// sent.
func (j job) Run(ctx context.Context, occurrence schedule.Occurrence) (schedule.Result, error) {
	s, principalID := j.service, occurrence.PrincipalID
	now := j.config.Now()
	if on, err := j.config.Switch.Enabled(ctx, principalID); err != nil || !on {
		return schedule.Result{Quiet: true}, err
	}
	generation := s.generation(principalID)
	// Pruning tidies every principal's old finds, so its failure costs this run nothing.
	if err := s.Prune(ctx, now); err != nil && ctx.Err() == nil {
		s.logger.WarnContext(ctx, "research.prune.failed", "principal_id", principalID, "job_id", occurrence.JobID, "error", err)
	}
	capped, err := s.CapReached(ctx, principalID, now)
	if err != nil {
		return schedule.Result{}, err
	}
	if capped {
		s.logger.InfoContext(ctx, "research.cap.reached", "principal_id", principalID, "job_id", occurrence.JobID, "manual", occurrence.Manual)
		return schedule.Result{Quiet: true}, nil
	}
	notes, err := s.Notes(ctx, principalID)
	if err != nil {
		return schedule.Result{}, err
	}
	finds, err := s.Finds(ctx, principalID, now.Add(-FindRetention))
	if err != nil {
		return schedule.Result{}, err
	}
	reports, err := j.config.Reports.RecentJobReports(ctx, principalID, now.Add(-Week))
	if err != nil {
		return schedule.Result{}, err
	}
	reports = slices.DeleteFunc(reports, func(report schedule.Report) bool { return report.JobType == schedule.ResearchType })
	reports = reports[:min(len(reports), maximumReports)]
	location := cmp.Or(occurrence.Location, s.Location())
	// The daily notes only add context, so the run goes on without them.
	dailyNotes, err := j.dailyNotes(ctx, principalID, now, location)
	if err != nil {
		if ctx.Err() != nil {
			return schedule.Result{}, ctx.Err()
		}
		s.logger.WarnContext(ctx, "research.notes.unread", "principal_id", principalID, "job_id", occurrence.JobID, "error", err)
		dailyNotes = nil
	}
	// Earlier finds and the reports reach the message as excerpts, so their marks carry over to
	// what the run writes, as the notes' do.
	readOutside := notes.Outside ||
		slices.ContainsFunc(reports, func(report schedule.Report) bool { return report.External }) ||
		slices.ContainsFunc(finds, func(find Find) bool { return find.Outside })
	readPrivate := notes.Private ||
		slices.ContainsFunc(reports, func(report schedule.Report) bool { return report.Private }) ||
		slices.ContainsFunc(finds, func(find Find) bool { return find.Private })

	message := runMessage(occurrence, location, schedule.Notes(occurrence.Config), notes, finds, dailyNotes, reports)
	turn, err := j.config.Researcher.RunResearch(ctx, principalID, message, readOutside)
	if err != nil {
		return schedule.Result{}, err
	}
	// Off forgets the notes and finds while the turn may still be running; what the turn wrote
	// must not bring them back.
	if on, err := j.config.Switch.Enabled(ctx, principalID); err != nil || !on {
		s.logger.InfoContext(ctx, "research.run.turned_off", "principal_id", principalID, "job_id", occurrence.JobID)
		return schedule.Result{Quiet: true}, err
	}
	if s.generation(principalID) != generation {
		s.logger.InfoContext(ctx, "research.run.forgotten", "principal_id", principalID, "job_id", occurrence.JobID)
		return schedule.Result{Quiet: true}, nil
	}
	if turn.ErrorKind != "" {
		return schedule.Result{Text: turn.Text, ErrorKind: turn.ErrorKind}, nil
	}
	decoded, ok := decodeReply(turn.Text)
	if !ok {
		s.logger.WarnContext(ctx, "research.reply.invalid", "principal_id", principalID, "job_id", occurrence.JobID, "reply_bytes", len(turn.Text))
		return schedule.Result{Quiet: true}, nil
	}
	text := strings.TrimSpace(*decoded.Message)
	if runes := utf8.RuneCountInString(text); runes > MaximumMessageRunes {
		s.logger.WarnContext(ctx, "research.message.too_long", "principal_id", principalID, "job_id", occurrence.JobID, "runes", runes)
		return schedule.Result{Quiet: true}, nil
	}
	outside, private := turn.External || readOutside, turn.Private || readPrivate
	if err := s.SaveNotes(ctx, principalID, *decoded.Notes, outside, private); err != nil {
		return schedule.Result{}, err
	}
	if text == "" {
		s.logger.InfoContext(ctx, "research.run.quiet", "principal_id", principalID, "job_id", occurrence.JobID)
		return schedule.Result{Quiet: true}, nil
	}
	if err := s.LogFind(ctx, principalID, Find{ID: occurrence.RunID, Text: text, Outside: outside, Private: private, SentAt: now}); err != nil {
		return schedule.Result{}, err
	}
	s.logger.InfoContext(ctx, "research.run.found", "principal_id", principalID, "job_id", occurrence.JobID, "outside", outside, "private", private)
	return schedule.Result{Text: text, External: outside, Private: private}, nil
}

// dailyNotes are the principal's notes of the last 7 local days before the run's day, newest first,
// or none while memory is off.
func (j job) dailyNotes(ctx context.Context, principalID string, now time.Time, location *time.Location) ([]memory.DailyNote, error) {
	if j.config.Notes == nil {
		return nil, nil
	}
	if on, err := j.config.Notes.MemoryEnabled(ctx, principalID); err != nil || !on {
		return nil, err
	}
	year, month, day := now.In(location).Date()
	today := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return j.config.Notes.ListDailyNotes(ctx, principalID, today.AddDate(0, 0, -dailyNoteDays).Format(memory.DayLayout), today.AddDate(0, 0, -1).Format(memory.DayLayout))
}

// decodeReply reads the model's reply, tolerating a code fence around it and nothing else.
func decodeReply(text string) (reply, bool) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```")
		text = strings.TrimPrefix(text, "json")
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "```"))
	}
	if text == "" || len(text) > maximumReplyBytes {
		return reply{}, false
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	var decoded reply
	if err := decoder.Decode(&decoded); err != nil || decoded.Message == nil || decoded.Notes == nil {
		return reply{}, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return reply{}, false
	}
	return decoded, true
}
