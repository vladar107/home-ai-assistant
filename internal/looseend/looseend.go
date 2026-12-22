package looseend

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/integration"
	"github.com/vladar107/home-ai-assistant/internal/placeholder"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

const Integration = "loose-ends"

var Switch = integration.Switch{Integration: Integration, Name: "Loose ends"}

type Kind string

const (
	KindCancelWindow Kind = "cancel_window"
	KindReturnWindow Kind = "return_window"
	KindRenewal      Kind = "renewal"
	KindTrialEnd     Kind = "trial_end"
	KindExpiry       Kind = "expiry"
	KindPromise      Kind = "promise"
)

var Kinds = []Kind{KindCancelWindow, KindReturnWindow, KindRenewal, KindTrialEnd, KindExpiry, KindPromise}

func (k Kind) Valid() bool {
	switch k {
	case KindCancelWindow, KindReturnWindow, KindRenewal, KindTrialEnd, KindExpiry, KindPromise:
		return true
	}
	return false
}

func (k Kind) leadDays() int {
	switch k {
	case KindCancelWindow:
		return 2
	case KindReturnWindow, KindRenewal, KindTrialEnd:
		return 3
	case KindExpiry:
		return 30
	}
	return 0
}

const expirySecondLeadDays = 7

type Source string

const (
	SourceMail     Source = "mail"
	SourceSent     Source = "sent"
	SourceCalendar Source = "calendar"
	SourceChat     Source = "chat"
)

func (s Source) Valid() bool {
	switch s {
	case SourceMail, SourceSent, SourceCalendar, SourceChat:
		return true
	}
	return false
}

// Every status but open is final; done, dropped, and closed items are tombstones that keep the same
// deadline from being tracked again.
type Status string

const (
	StatusOpen    Status = "open"
	StatusDone    Status = "done"
	StatusDropped Status = "dropped"
	StatusExpired Status = "expired"
	StatusClosed  Status = "closed"
)

func (s Status) Valid() bool {
	switch s {
	case StatusOpen, StatusDone, StatusDropped, StatusExpired, StatusClosed:
		return true
	}
	return false
}

func (s Status) Tombstone() bool {
	return s == StatusDone || s == StatusDropped || s == StatusClosed
}

const (
	MaximumTitleRunes       = 120
	MaximumCounterpartRunes = 120
	MaximumNewPerScan       = 10
	MaximumNewPerSender     = 2
	MaximumOpen             = 100
	MaximumAhead            = 400 * 24 * time.Hour
	Retention               = 90 * 24 * time.Hour
	BackfillWindow          = 30 * 24 * time.Hour

	maximumAccountRunes = 320
	maximumRefRunes     = 300
)

const DateLayout = "2006-01-02"

// Title and Counterpart may come from outside text and must be shown as plain text only.
type Item struct {
	ID          string
	PrincipalID string
	Kind        Kind
	Title       string
	Counterpart string
	DueAt       time.Time
	// DueAt then holds the end of that local day.
	DueAllDay bool
	NudgeOn   string
	NudgedOn  string
	Source    Source
	Account   string
	// The message or event ID, or the item's own ID for a chat item.
	SourceRef string
	ThreadRef string
	// Outside marks an item that holds text someone else wrote.
	Outside   bool
	Status    Status
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Draft struct {
	Kind        Kind
	Title       string
	Counterpart string
	// Due is YYYY-MM-DD, a local date and time, or a date and time with its offset.
	Due       string
	Source    Source
	Account   string
	SourceRef string
	ThreadRef string
	Outside   bool
	// The per-sender cap of a batch counts by this registrable domain; it is not stored, and an
	// empty one is not capped.
	Domain string
}

type Outcome string

const (
	OutcomeCreated      Outcome = "created"
	OutcomeDuplicate    Outcome = "duplicate"
	OutcomeMerged       Outcome = "merged"
	OutcomeTombstoned   Outcome = "tombstoned"
	OutcomeInvalid      Outcome = "invalid"
	OutcomeOpenCapped   Outcome = "open_capped"
	OutcomeScanCapped   Outcome = "scan_capped"
	OutcomeSenderCapped Outcome = "sender_capped"
)

type Insert struct {
	Item        Item
	DayStart    time.Time
	DayEnd      time.Time
	MaximumOpen int
}

type StatusChange struct {
	PrincipalID string
	ID          string
	From        []Status
	To          Status
	Expected    time.Time
	At          time.Time
}

// CalendarCursor is set while a changed calendar's events are offered over several scans, with
// CalendarDigest still the one before the change. CalendarDeclined holds a key for each event the
// model reported nothing for, so it is offered again only once it changes.
type ScanState struct {
	ReadUntil        time.Time
	BackfillUntil    time.Time
	BackfillBefore   time.Time
	Stalls           int
	BackfillStalls   int
	CalendarDigest   string
	CalendarCursor   string
	CalendarDeclined []string
}

type Ref struct {
	Account   string
	SourceRef string
}

type Repository interface {
	CreateLooseEnd(ctx context.Context, insert Insert) (Outcome, string, error)
	FindLooseEnd(ctx context.Context, insert Insert) (Outcome, string, error)
	LoadLooseEnd(ctx context.Context, principalID, id string) (Item, bool, error)
	ListLooseEnds(ctx context.Context, principalID string, status Status, kind Kind) ([]Item, error)
	LooseEndRefs(ctx context.Context, principalID string, source Source) ([]Ref, error)
	DueLooseEnds(ctx context.Context, principalID, today string, now time.Time) ([]Item, error)
	ChangeLooseEndStatus(ctx context.Context, change StatusChange) (bool, error)
	SnoozeLooseEnd(ctx context.Context, principalID, id, nudgeOn string, at time.Time) (bool, error)
	// Conditional on expectedNudgeOn, so a Tomorrow pressed meanwhile stands; updated_at is left
	// alone because it times the user's own changes.
	RecordLooseEndNudge(ctx context.Context, principalID, id, expectedNudgeOn, nudgedOn, nudgeOn string) (bool, error)
	DeleteLooseEnd(ctx context.Context, principalID, id string, expected time.Time) (bool, error)
	ExpireLooseEnds(ctx context.Context, principalID string, now time.Time) (int, error)
	PruneLooseEnds(ctx context.Context, before time.Time) (int, error)
	LoadLooseEndScan(ctx context.Context, principalID string) (ScanState, bool, error)
	CreateLooseEndScan(ctx context.Context, principalID string, state ScanState) error
	// Updates only an existing state, so a scan that ends after the switch was turned off does not
	// bring it back.
	SaveLooseEndScan(ctx context.Context, principalID string, state ScanState) error
	ResetLooseEndScan(ctx context.Context, principalID string) error
}

type Scanner interface {
	Scan(ctx context.Context, principalID string, now time.Time) error
}

type DueItem struct {
	Item
	// Zero also when the thread could not be read.
	WroteAgain time.Time
}

type Nudger interface {
	Nudge(ctx context.Context, principalID string, items []DueItem) (string, schedule.Sent, error)
}

func ParseDue(value string, location *time.Location) (at time.Time, allDay bool, ok bool) {
	value = strings.TrimSpace(value)
	if day, err := time.ParseInLocation(DateLayout, value, location); err == nil {
		return endOfDay(day, location), true, true
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00", "2006-01-02 15:04Z07:00", "2006-01-02 15:04:05Z07:00"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, false, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if parsed, err := time.ParseInLocation(layout, value, location); err == nil {
			return parsed, false, true
		}
	}
	return time.Time{}, false, false
}

func endOfDay(day time.Time, location *time.Location) time.Time {
	local := day.In(location)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location).Add(-time.Second)
}

// Midnight UTC, so whole days can be added without a daylight-saving change in the way.
func civil(at time.Time, location *time.Location) time.Time {
	local := at.In(location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}

func LocalDate(at time.Time, location *time.Location) string {
	return civil(at, location).Format(DateLayout)
}

func dayBounds(at time.Time, location *time.Location) (time.Time, time.Time) {
	local := at.In(location)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
	return start, time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
}

func runOn(day time.Time, location *time.Location, runTime time.Duration) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), 0, int(runTime/time.Minute), 0, 0, location)
}

// When that day's run would come at or after the due time, the nudge moves to the day before.
func firstNudge(kind Kind, due, now time.Time, location *time.Location, runTime time.Duration) string {
	day := civil(due, location).AddDate(0, 0, -kind.leadDays())
	if !runOn(day, location, runTime).Before(due) {
		day = day.AddDate(0, 0, -1)
	}
	if today := civil(now, location); day.Before(today) {
		day = today
	}
	return day.Format(DateLayout)
}

func nextNudge(item Item, nudgedOn string, location *time.Location) string {
	if item.Kind == KindExpiry {
		second := civil(item.DueAt, location).AddDate(0, 0, -expirySecondLeadDays).Format(DateLayout)
		if second > nudgedOn {
			return second
		}
	}
	return item.NudgeOn
}

// Every item found outside chat holds someone else's text, so it is outside whatever the draft
// says.
func validate(draft Draft, now time.Time, location *time.Location, runTime time.Duration) (Item, string) {
	item := Item{Kind: draft.Kind, Source: draft.Source, Outside: draft.Outside || draft.Source != SourceChat, Status: StatusOpen}
	if !item.Kind.Valid() {
		return Item{}, "kind must be cancel_window, return_window, renewal, trial_end, expiry, or promise."
	}
	if !item.Source.Valid() {
		return Item{}, "source must be mail, sent, calendar, or chat."
	}
	var reason string
	if item.Title, reason = cleanTitle(draft.Title); reason != "" {
		return Item{}, reason
	}
	item.Counterpart = cleanCounterpart(draft.Counterpart)
	item.Account = clip.Runes(oneLine(draft.Account), maximumAccountRunes)
	item.SourceRef = clip.Runes(oneLine(draft.SourceRef), maximumRefRunes)
	item.ThreadRef = clip.Runes(oneLine(draft.ThreadRef), maximumRefRunes)
	if item.Source != SourceChat && item.SourceRef == "" {
		return Item{}, "a mail, sent, or calendar item needs its message or event id."
	}
	due, allDay, ok := ParseDue(draft.Due, location)
	switch {
	case !ok:
		return Item{}, "due must be YYYY-MM-DD, or a date and time such as 2026-11-01T09:30."
	case !due.After(now):
		return Item{}, "due must be in the future."
	case due.Sub(now) > MaximumAhead:
		return Item{}, "due must be at most 400 days away."
	}
	item.DueAt, item.DueAllDay = due.UTC().Truncate(time.Millisecond), allDay
	item.NudgeOn = firstNudge(item.Kind, item.DueAt, now, location, runTime)
	return item, ""
}

// A word shaped like a domain, as in "Booking.com reservation", is stripped, while a real link
// refuses the title.
func cleanTitle(value string) (string, string) {
	value = oneLine(value)
	for _, word := range strings.Fields(value) {
		if isLink(word) {
			return "", "title must not contain a link."
		}
	}
	value = oneLine(placeholder.WithoutPhones(trip.WithoutAddresses(value)))
	if value == "" {
		return "", "title is required, without links, web addresses, or phone numbers."
	}
	return clip.Runes(value, MaximumTitleRunes), ""
}

func isLink(word string) bool {
	lower := strings.ToLower(word)
	if strings.Contains(lower, "://") {
		return true
	}
	return trip.WithoutAddresses(word) == "" && (strings.Contains(lower, "/") || strings.Contains(lower, "www"))
}

// A bare domain stays, since a sender's domain is what the counterpart often is.
func cleanCounterpart(value string) string {
	var kept []string
	for _, word := range strings.Fields(oneLine(placeholder.WithoutPhones(value))) {
		if !strings.Contains(word, "/") && !strings.HasPrefix(strings.ToLower(word), "www.") {
			kept = append(kept, word)
		}
	}
	return clip.Runes(strings.Join(kept, " "), MaximumCounterpartRunes)
}

func oneLine(value string) string {
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "")
	}
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, value)), " ")
}

func newID() (string, error) {
	var value [8]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate loose end identifier: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}
