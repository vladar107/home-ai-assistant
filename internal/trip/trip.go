package trip

import (
	"context"
	"errors"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/localtime"
)

const (
	StatusSuggested = "suggested"
	StatusPlanned   = "planned"
	StatusDismissed = "dismissed"
	StatusCancelled = "cancelled"

	SourceChat     = "chat"
	SourceMail     = "mail"
	SourceCalendar = "calendar"

	KindFlight = "flight"
	KindHotel  = "hotel"
	KindTrain  = "train"
	KindCar    = "car"
	KindOther  = "other"

	CheckInStated   = "stated"
	CheckInLookedUp = "looked_up"
	CheckInDefault  = "default"

	OutcomeNew     = "new"
	OutcomeUpdated = "updated"
	OutcomeKnown   = "known"

	NoticeStart = "start"
	NoticeEnd   = "end"

	UnsetPast     = "past"
	UnsetCap      = "cap"
	UnsetFar      = "far"
	UnsetAfterEnd = "after_end"
	UnsetInvalid  = "invalid"

	MaximumTitleRunes     = 80
	MaximumReferenceRunes = 40
	MaximumUnfinished     = 30
	MaximumSuggested      = 20
	MaximumBookings       = 20
)

var ErrReminderRefused = errors.New("the reminder was refused")

type Trip struct {
	ID                string
	PrincipalID       string
	Title             string
	Destination       string
	StartsAt          time.Time
	EndsAt            time.Time
	Zone              string
	Status            string
	Source            string
	StartedNotifiedAt time.Time
	EndedNotifiedAt   time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
	SummaryMessageID  int64
	Bookings          []Booking
}

func (t Trip) Active(now time.Time) bool {
	return t.Status == StatusPlanned && !now.Before(t.StartsAt) && now.Before(t.EndsAt)
}

func (t Trip) Ended(now time.Time) bool {
	return !now.Before(t.EndsAt)
}

// An end at local midnight is the start of the next day, so it reads as the previous day.
func (t Trip) EndLabel(layout, dateLayout string) string {
	return endLabel(t.StartsAt, t.EndsAt, localtime.SavedZone(t.Zone), layout, dateLayout)
}

func endLabel(start, end time.Time, location *time.Location, layout, dateLayout string) string {
	local := end.In(location)
	if local.Hour() == 0 && local.Minute() == 0 && local.Second() == 0 && end.After(start) {
		return local.AddDate(0, 0, -1).Format(dateLayout)
	}
	return local.Format(layout)
}

type Booking struct {
	ID            string
	Kind          string
	Title         string
	Reference     string
	FlightNumber  string
	StartsAt      time.Time
	CheckInAt     time.Time
	CheckInSource string
	Fingerprint   string
	// Stands in for the reference when the booking comes from a calendar; it is not stored.
	SourceKey string
}

type Repository interface {
	ListTrips(ctx context.Context, principalID, status string) ([]Trip, error)
	LoadTrip(ctx context.Context, principalID, id string) (Trip, bool, error)
	FindTripsByFingerprints(ctx context.Context, principalID string, fingerprints []string) ([]Trip, error)
	// Returned without their bookings.
	ListActiveTrips(ctx context.Context, principalID string, at time.Time) ([]Trip, error)
	ListPlannedTrips(ctx context.Context, after time.Time) ([]Trip, error)
	AddTrip(context.Context, Trip) error
	// Leaves the trip's owner, source, notice times, and summary as stored.
	UpdateTrip(context.Context, Trip) (bool, error)
	// Zero forgets the message.
	SetTripSummary(ctx context.Context, principalID, id string, messageID int64) error
	ListNoticeTrips(ctx context.Context, now time.Time) ([]Trip, error)
	// False means it was already recorded.
	MarkTripStarted(ctx context.Context, principalID, id string, at time.Time) (bool, error)
	// False means it was already recorded.
	MarkTripEnded(ctx context.Context, principalID, id string, at time.Time) (bool, error)
	ResetTripNotices(ctx context.Context, principalID, id string, started, ended bool) error
	DeleteTrip(ctx context.Context, principalID, id string) error
	PruneTrips(ctx context.Context, before time.Time) (int, error)
}

// Reference is a mail message ID, a page address, or a calendar event ID with what changed.
type SentUpdate struct {
	Source    string
	Reference string
	Origin    string
	Title     string
	Text      string
	SentAt    time.Time
}

type UpdateState struct {
	LastAttemptAt time.Time
	LastSuccessAt time.Time
	MailReadAt    time.Time
	MailWatchedAt time.Time
	WatchedMail   []WatchedMail
}

// Turn is zero for a message that started no model turn.
type WatchedMail struct {
	ID       string    `json:"id"`
	Received time.Time `json:"received"`
	Turn     time.Time `json:"turn,omitzero"`
	Failures int       `json:"failures,omitempty"`
	Done     bool      `json:"done,omitempty"`
}

// Every method is scoped to the trip's owner and never reads or writes another principal's data.
type UpdateLog interface {
	// An item already recorded for the trip is ignored.
	RecordSentUpdates(ctx context.Context, principalID, tripID string, items []SentUpdate) error
	ListSentUpdates(ctx context.Context, principalID, tripID string, limit int) ([]SentUpdate, error)
	LoadUpdateState(ctx context.Context, principalID, tripID string) (UpdateState, bool, error)
	// Leaves what the watch for booking mail keeps.
	SaveUpdateState(ctx context.Context, principalID, tripID string, state UpdateState) error
	// Replaces only what the watch for booking mail keeps.
	SaveMailWatch(ctx context.Context, principalID, tripID string, watchedAt time.Time, watched []WatchedMail) error
	MarkUpdateAttempt(ctx context.Context, principalID, tripID string, at time.Time) error
}

type Reminders interface {
	// Returns schedule.ErrTooManyJobs for lack of room, and ErrReminderRefused when the scheduler
	// refuses the time or text.
	SetReminder(ctx context.Context, principalID, id string, at time.Time, zone, text, destination string) error
	// A reminder that does not exist is not an error.
	RemoveReminder(ctx context.Context, principalID, id string) error
	// A reminder that already has a destination keeps it.
	SetReminderDestination(ctx context.Context, principalID, id, destination string) error
}

type Paused interface {
	TravelPausedNames(ctx context.Context, principalID string) ([]string, error)
}

type Sender interface {
	Send(ctx context.Context, principalID, tripID, text string) error
}

type CardSender interface {
	SendTripCard(ctx context.Context, trip Trip) error
}

type Tabs interface {
	TripChanged(ctx context.Context, trip Trip)
	CheckTab(ctx context.Context, principalID, tripID string, threadID int64, named bool) (TabMove, error)
	TakeTab(ctx context.Context, trip Trip, threadID int64, named bool) (TabMove, error)
}

const TabsOffRefusal = "Tabs are off, so a trip cannot use a tab."

// Refusal is written for the model.
type TabMove struct {
	Refusal string
	Already bool
	Left    bool
}

type TabClaim struct {
	ThreadID int64
	Named    bool
}
