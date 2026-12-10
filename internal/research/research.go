// Package research keeps the state of the daily Research run, which looks for something the user
// would want to know that no fixed job covers: the run's private notes, kept between runs, and the
// log of the finds it sent, with the user's reaction to each, which the cap counts and the next
// runs read.
package research

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
)

// Caps, the cap on finds, and lifetimes.
const (
	// MaximumNotesRunes is how long the run's notes may be.
	MaximumNotesRunes = 4000
	// MaximumMessageRunes is how long a find's message may be.
	MaximumMessageRunes = 1500
	// MaximumPerDay is how many finds may be sent on one local day.
	MaximumPerDay = 1
	// MaximumPerWeek is how many finds may be sent in any Week.
	MaximumPerWeek = 3
	// Week is the rolling window MaximumPerWeek counts in.
	Week = 7 * 24 * time.Hour
	// FindRetention is how long a find is kept, and so how long the user's reaction to it is
	// remembered.
	FindRetention = 90 * 24 * time.Hour

	maximumEmojiRunes = 8
	findIDLength      = 16
)

// Reaction classes of a find, the classes the conversation package gives a reaction to a reply.
const (
	ReactionPositive = "positive"
	ReactionNegative = "negative"
)

// Notes are the run's private notes. Outside marks notes written after the run read text someone
// else wrote, and Private notes written after it read private content, or rewritten from notes so
// marked.
type Notes struct {
	Text      string
	Outside   bool
	Private   bool
	UpdatedAt time.Time
}

// Find is one message the run sent. ID is the run's, and so its job report's. Outside and Private
// say what the run that sent it read, as the notes' marks do. Reaction is the user's reaction
// class, empty when there is none, with its Emoji and when it was given.
type Find struct {
	ID        string
	Text      string
	Outside   bool
	Private   bool
	SentAt    time.Time
	Reaction  string
	Emoji     string
	ReactedAt time.Time
}

// Repository stores the notes and finds, always scoped to their principal.
type Repository interface {
	// LoadResearchNotes returns the principal's notes, and false when there are none.
	LoadResearchNotes(ctx context.Context, principalID string) (Notes, bool, error)
	// SaveResearchNotes replaces the principal's notes. The stored outside and private marks are
	// kept when set, whatever notes.Outside and notes.Private say.
	SaveResearchNotes(ctx context.Context, principalID string, notes Notes) error
	DeleteResearchNotes(ctx context.Context, principalID string) error
	// CreateResearchFind stores a find, leaving one with the same ID as it is.
	CreateResearchFind(ctx context.Context, principalID string, find Find) error
	// ListResearchFinds returns the principal's finds sent at or after since, newest first.
	ListResearchFinds(ctx context.Context, principalID string, since time.Time) ([]Find, error)
	// CountResearchFinds counts the principal's finds sent at or after from and before until.
	CountResearchFinds(ctx context.Context, principalID string, from, until time.Time) (int, error)
	// ReactResearchFind sets the reaction on a find, or clears it when class is empty, reporting
	// whether the find exists.
	ReactResearchFind(ctx context.Context, principalID, id, class, emoji string, at time.Time) (bool, error)
	// PruneResearchFinds deletes every principal's finds sent before before.
	PruneResearchFinds(ctx context.Context, before time.Time) (int, error)
	// ForgetResearch deletes the principal's notes and finds.
	ForgetResearch(ctx context.Context, principalID string) error
}

// Service keeps the principals' Research notes and finds and applies their rules: the notes' size
// and marks, the cap on finds, reactions, and pruning.
type Service struct {
	repository Repository
	location   *time.Location
	now        func() time.Time
	logger     *slog.Logger

	// forgotten counts each principal's Forget calls, so a run can tell that its notes were
	// forgotten while its turn ran. It lives in memory: the app is one process, and a restart also
	// ends the turn.
	mu        sync.Mutex
	forgotten map[string]uint64
}

// NewService builds the service. location is the Research job's zone, which local days are
// reckoned in.
func NewService(repository Repository, location *time.Location, now func() time.Time, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("research repository is required")
	}
	if logger == nil {
		return nil, fmt.Errorf("research logger is required")
	}
	if location == nil {
		location = time.UTC
	}
	if now == nil {
		now = time.Now
	}
	return &Service{repository: repository, location: location, now: now, logger: logger, forgotten: make(map[string]uint64)}, nil
}

// Location is the zone local days are reckoned in.
func (s *Service) Location() *time.Location { return s.location }

// stamp is at as the store keeps it, so a time read back compares equal to the one written.
func stamp(at time.Time) time.Time { return at.UTC().Truncate(time.Millisecond) }

// Notes returns the principal's notes, empty when there are none.
func (s *Service) Notes(ctx context.Context, principalID string) (Notes, error) {
	notes, _, err := s.repository.LoadResearchNotes(ctx, principalID)
	return notes, err
}

// SaveNotes replaces the principal's notes with text a run wrote, cut to MaximumNotesRunes.
// runOutside marks a run that read text someone else wrote, and runPrivate one that read private
// content. Notes already marked stay so, since a run that rewrites them may carry their text over;
// only empty text, which deletes the notes, or Forget clears the marks.
func (s *Service) SaveNotes(ctx context.Context, principalID, text string, runOutside, runPrivate bool) error {
	text = clean(text, MaximumNotesRunes)
	if text == "" {
		return s.repository.DeleteResearchNotes(ctx, principalID)
	}
	return s.repository.SaveResearchNotes(ctx, principalID, Notes{Text: text, Outside: runOutside, Private: runPrivate, UpdatedAt: stamp(s.now())})
}

// clean makes text valid UTF-8 without surrounding space, cut to limit runes.
func clean(text string, limit int) string {
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	return clip.Runes(strings.TrimSpace(text), limit)
}

// Forget removes the principal's notes and finds, as turning Research off does.
func (s *Service) Forget(ctx context.Context, principalID string) error {
	err := s.repository.ForgetResearch(ctx, principalID)
	// Counted after the delete, so a run that reads the new count reads no forgotten notes.
	s.mu.Lock()
	s.forgotten[principalID]++
	s.mu.Unlock()
	return err
}

// generation counts the principal's Forget calls; a run that reads a different count after its
// turn than before it was forgotten meanwhile.
func (s *Service) generation(principalID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forgotten[principalID]
}

// LogFind records a find the run sent. Its ID is the run's, and its text is cut to
// MaximumMessageRunes.
func (s *Service) LogFind(ctx context.Context, principalID string, find Find) error {
	if !validFindID(find.ID) {
		return fmt.Errorf("log research find: the ID must be %d lowercase hex characters", findIDLength)
	}
	find.Text = clean(find.Text, MaximumMessageRunes)
	if find.Text == "" {
		return fmt.Errorf("log research find: the text is empty")
	}
	if find.SentAt.IsZero() {
		find.SentAt = s.now()
	}
	find.SentAt = stamp(find.SentAt)
	find.Reaction, find.Emoji, find.ReactedAt = "", "", time.Time{}
	return s.repository.CreateResearchFind(ctx, principalID, find)
}

// Finds returns the principal's finds sent at or after since, newest first, each with the user's
// reaction.
func (s *Service) Finds(ctx context.Context, principalID string, since time.Time) ([]Find, error) {
	return s.repository.ListResearchFinds(ctx, principalID, since)
}

// CapReached reports whether a run at at must stay quiet: a find was already sent on its local
// day, or MaximumPerWeek in the Week before it.
func (s *Service) CapReached(ctx context.Context, principalID string, at time.Time) (bool, error) {
	start, end := dayBounds(at, s.location)
	today, err := s.repository.CountResearchFinds(ctx, principalID, start, end)
	if err != nil {
		return false, err
	}
	if today >= MaximumPerDay {
		return true, nil
	}
	// The week ends with the local day rather than at at, which changes nothing: a find later that
	// day is already counted above.
	week, err := s.repository.CountResearchFinds(ctx, principalID, at.Add(-Week), end)
	if err != nil {
		return false, err
	}
	return week >= MaximumPerWeek, nil
}

// dayBounds is the local day that at falls on, as the instants it starts and ends, which are 23 or
// 25 hours apart on a daylight-saving change.
func dayBounds(at time.Time, location *time.Location) (time.Time, time.Time) {
	local := at.In(location)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
	return start, time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
}

// React records the user's reaction to a find: a class, ReactionPositive or ReactionNegative, and
// its emoji, or an empty class to remove it. It reports false when the principal has no such
// find.
func (s *Service) React(ctx context.Context, principalID, findID, class, emoji string) (bool, error) {
	switch class {
	case "":
		emoji = ""
	case ReactionPositive, ReactionNegative:
		if runes := []rune(strings.TrimSpace(emoji)); len(runes) > maximumEmojiRunes {
			emoji = string(runes[:maximumEmojiRunes])
		} else {
			emoji = string(runes)
		}
	default:
		return false, fmt.Errorf("react to research find: class %q is not positive or negative", class)
	}
	return s.repository.ReactResearchFind(ctx, principalID, findID, class, emoji, stamp(s.now()))
}

// Prune deletes every principal's finds sent more than FindRetention before now.
func (s *Service) Prune(ctx context.Context, now time.Time) error {
	pruned, err := s.repository.PruneResearchFinds(ctx, now.Add(-FindRetention))
	if err != nil {
		return err
	}
	if pruned > 0 {
		s.logger.InfoContext(ctx, "research.finds.pruned", "count", pruned)
	}
	return nil
}

// validFindID reports whether id has the form of a scheduler run ID, which a find takes as its own.
func validFindID(id string) bool {
	if len(id) != findIDLength {
		return false
	}
	for _, r := range id {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
			return false
		}
	}
	return true
}
