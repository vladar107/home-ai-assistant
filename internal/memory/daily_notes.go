package memory

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaximumDailyNoteRunes = 1200
	// DailyNoteRetention is how many days a note is kept after its day.
	DailyNoteRetention = 365
	// DayLayout is how a daily note's local day is written and stored. Days in it compare as text in
	// date order.
	DayLayout = "2006-01-02"
)

// DailyNote is the record of one local day's conversations. An empty Note marks a day that was
// processed and held nothing worth keeping. LeftOut counts the assistant replies left out of the
// input because outside or private content came before them.
type DailyNote struct {
	Day       string
	Note      string
	LeftOut   int
	CreatedAt time.Time
}

// Valid reports whether the note is one the daily notes run could have stored: a real day, a note
// without surrounding space within the limit, and no negative count.
func (n DailyNote) Valid() bool {
	if day, err := time.Parse(DayLayout, n.Day); err != nil || day.Format(DayLayout) != n.Day {
		return false
	}
	return utf8.ValidString(n.Note) && utf8.RuneCountInString(n.Note) <= MaximumDailyNoteRunes && strings.TrimSpace(n.Note) == n.Note && n.LeftOut >= 0
}

// DailyNotes keeps each principal's daily notes; it is the SQLite store. Days are in DayLayout.
type DailyNotes interface {
	// SaveDailyNote stores the note unless the principal holds one for its day already; saved is
	// false then, and the existing note is kept.
	SaveDailyNote(ctx context.Context, principalID string, note DailyNote) (saved bool, err error)
	// ListDailyNotes returns the principal's notes of the days from from to until, both included,
	// newest first.
	ListDailyNotes(ctx context.Context, principalID, from, until string) ([]DailyNote, error)
	// DailyNoteDays reports which days from from to until, both included, have a note.
	DailyNoteDays(ctx context.Context, principalID, from, until string) (map[string]bool, error)
	// HasDailyNotes reports whether the principal holds a note that is not empty.
	HasDailyNotes(ctx context.Context, principalID string) (bool, error)
	// DailyNotesFloor is the earliest time the principal's notes may cover, set when they last chose
	// Forget everything or turned memory back on; zero when neither happened.
	DailyNotesFloor(ctx context.Context, principalID string) (time.Time, error)
	// PruneDailyNotes deletes every principal's notes of the days before before and returns how many
	// there were.
	PruneDailyNotes(ctx context.Context, before string) (int, error)
}
