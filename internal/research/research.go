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

const (
	MaximumNotesRunes   = 4000
	MaximumMessageRunes = 1500
	MaximumPerDay       = 1
	MaximumPerWeek      = 3
	Week                = 7 * 24 * time.Hour
	FindRetention       = 90 * 24 * time.Hour

	maximumEmojiRunes = 8
	findIDLength      = 16
)

const (
	ReactionPositive = "positive"
	ReactionNegative = "negative"
)

// Outside marks notes written after the run read text someone else wrote, and Private after it read
// private content; notes rewritten from marked ones stay marked.
type Notes struct {
	Text      string
	Outside   bool
	Private   bool
	UpdatedAt time.Time
}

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

type Repository interface {
	LoadResearchNotes(ctx context.Context, principalID string) (Notes, bool, error)
	// The stored outside and private marks are kept when set, whatever notes says.
	SaveResearchNotes(ctx context.Context, principalID string, notes Notes) error
	DeleteResearchNotes(ctx context.Context, principalID string) error
	CreateResearchFind(ctx context.Context, principalID string, find Find) error
	ListResearchFinds(ctx context.Context, principalID string, since time.Time) ([]Find, error)
	CountResearchFinds(ctx context.Context, principalID string, from, until time.Time) (int, error)
	ReactResearchFind(ctx context.Context, principalID, id, class, emoji string, at time.Time) (bool, error)
	PruneResearchFinds(ctx context.Context, before time.Time) (int, error)
	ForgetResearch(ctx context.Context, principalID string) error
}

type Service struct {
	repository Repository
	location   *time.Location
	now        func() time.Time
	logger     *slog.Logger

	// Lets a run tell that its notes were forgotten while its turn ran. Memory is enough, since a
	// restart also ends the turn.
	mu        sync.Mutex
	forgotten map[string]uint64
}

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

func (s *Service) Location() *time.Location { return s.location }

// The store keeps milliseconds, so a time read back compares equal to the one written.
func stamp(at time.Time) time.Time { return at.UTC().Truncate(time.Millisecond) }

func (s *Service) Notes(ctx context.Context, principalID string) (Notes, error) {
	notes, _, err := s.repository.LoadResearchNotes(ctx, principalID)
	return notes, err
}

// Marked notes stay marked, since a run that rewrites them may carry their text over; only empty
// text or Forget clears the marks.
func (s *Service) SaveNotes(ctx context.Context, principalID, text string, runOutside, runPrivate bool) error {
	text = clean(text, MaximumNotesRunes)
	if text == "" {
		return s.repository.DeleteResearchNotes(ctx, principalID)
	}
	return s.repository.SaveResearchNotes(ctx, principalID, Notes{Text: text, Outside: runOutside, Private: runPrivate, UpdatedAt: stamp(s.now())})
}

func clean(text string, limit int) string {
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	return clip.Runes(strings.TrimSpace(text), limit)
}

func (s *Service) Forget(ctx context.Context, principalID string) error {
	err := s.repository.ForgetResearch(ctx, principalID)
	// Counted after the delete, so a run that reads the new count reads no forgotten notes.
	s.mu.Lock()
	s.forgotten[principalID]++
	s.mu.Unlock()
	return err
}

func (s *Service) generation(principalID string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forgotten[principalID]
}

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

func (s *Service) Finds(ctx context.Context, principalID string, since time.Time) ([]Find, error) {
	return s.repository.ListResearchFinds(ctx, principalID, since)
}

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

// A local day is 23 or 25 hours long on a daylight-saving change.
func dayBounds(at time.Time, location *time.Location) (time.Time, time.Time) {
	local := at.In(location)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
	return start, time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
}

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
