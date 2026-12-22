package memory

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaximumDailyNoteRunes = 1200
	DailyNoteRetention    = 365
	// Days in this layout compare as text in date order.
	DayLayout = "2006-01-02"
)

// An empty Note marks a day that was processed and held nothing worth keeping. LeftOut counts the
// assistant replies left out because outside or private content came before them.
type DailyNote struct {
	Day       string
	Note      string
	LeftOut   int
	CreatedAt time.Time
}

func (n DailyNote) Valid() bool {
	if day, err := time.Parse(DayLayout, n.Day); err != nil || day.Format(DayLayout) != n.Day {
		return false
	}
	return utf8.ValidString(n.Note) && utf8.RuneCountInString(n.Note) <= MaximumDailyNoteRunes && strings.TrimSpace(n.Note) == n.Note && n.LeftOut >= 0
}

type DailyNotes interface {
	SaveDailyNote(ctx context.Context, principalID string, note DailyNote) (saved bool, err error)
	ListDailyNotes(ctx context.Context, principalID, from, until string) ([]DailyNote, error)
	DailyNoteDays(ctx context.Context, principalID, from, until string) (map[string]bool, error)
	HasDailyNotes(ctx context.Context, principalID string) (bool, error)
	// Zero when the principal never chose Forget everything or turned memory back on.
	DailyNotesFloor(ctx context.Context, principalID string) (time.Time, error)
	PruneDailyNotes(ctx context.Context, before string) (int, error)
}
