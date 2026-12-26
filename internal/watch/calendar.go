package watch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/localtime"
)

const (
	calendarReuse        = 5 * time.Minute
	calendarRetry        = 2 * time.Minute
	calendarKept         = 48 * time.Hour
	minimumCalendarTitle = 2

	calendarUnavailable = "The user's calendar cannot be read now, so a watch cannot depend on it. Calendar must be connected and switched on in /settings; if it is, try again later."
)

var ErrCalendarUnreadable = errors.New("the calendar could not be read in full")

type Calendar interface {
	// The events that start on day, given as its noon in the watch's zone since some days have no
	// midnight, and the all-day events that cover it. An incomplete read is an error.
	EventsOn(ctx context.Context, principalID string, day time.Time) ([]CalendarEvent, error)
}

// Start is zero for an all-day event.
type CalendarEvent struct {
	Title string
	Start time.Time
}

var (
	describeEvent   = locale.T("Only on days with a calendar event titled: %s", "Только в дни, когда в календаре есть событие с названием: %s")
	stateEvent      = locale.T("%s, only with the calendar event %q", "%s, только при событии %q в календаре")
	onlyWithEvent   = locale.T("It checks only if the calendar has the event that day.", "Проверка идёт, только если в этот день есть событие в календаре.")
	calendarNotRead = locale.T("Your calendar could not be read, so I checked anyway.", "Календарь прочитать не удалось, поэтому проверка всё равно прошла.")
)

type calendarDay struct {
	events []CalendarEvent
	// Zero until a read succeeds.
	readAt  time.Time
	triedAt time.Time
}

func (d calendarDay) fresh(at time.Time, reuse time.Duration) bool {
	return !d.readAt.IsZero() && at.Sub(d.readAt) < reuse
}

func (s Spec) titled(event CalendarEvent) bool {
	return strings.Contains(strings.ToLower(strings.Join(strings.Fields(event.Title), " ")), strings.ToLower(s.CalendarTitle))
}

func normalizeCalendarTitle(kind, title string) (string, error) {
	title, err := cleanName(title, "calendar_title", false)
	switch {
	case err != nil || title == "":
		return "", err
	case kind == KindPlace:
		return "", fmt.Errorf("a place watch cannot depend on a calendar event")
	case utf8.RuneCountInString(title) < minimumCalendarTitle:
		return "", fmt.Errorf("calendar_title must be at least %d characters", minimumCalendarTitle)
	}
	return title, nil
}

// Reads at once, so a calendar the user has just switched on is not refused for an earlier failure.
func (s *Service) calendarReadable(ctx context.Context, principalID string, spec Spec) bool {
	now := s.now()
	day := s.dayEvents(ctx, principalID, "", spec, now, calendarReuse, true)
	return day.fresh(now, calendarReuse)
}

// The first result is whether the day has the event, the second whether the calendar was ever read
// for that day. The last answer outlives a failed read.
func (s *Service) eventOn(ctx context.Context, principalID, watchID string, spec Spec, at time.Time) (bool, bool) {
	day := s.dayEvents(ctx, principalID, watchID, spec, at, calendarReuse, false)
	if slices.ContainsFunc(day.events, spec.titled) {
		return true, true
	}
	return false, !day.readAt.IsZero()
}

func (s *Service) dayEvents(ctx context.Context, principalID, watchID string, spec Spec, at time.Time, reuse time.Duration, retryNow bool) calendarDay {
	location, err := localtime.LoadZone(spec.Zone)
	if err != nil || s.calendar == nil {
		return calendarDay{}
	}
	local := at.In(location)
	day := time.Date(local.Year(), local.Month(), local.Day(), 12, 0, 0, 0, location)
	key := principalID + "|" + spec.Zone + "|" + day.Format(dateLayout)
	s.mu.Lock()
	known := s.eventDays[key]
	s.mu.Unlock()
	if known.fresh(at, reuse) || !retryNow && at.Sub(known.triedAt) < calendarRetry {
		return known
	}
	readCtx, cancel := context.WithTimeout(ctx, s.timeout)
	events, err := s.calendar.EventsOn(readCtx, principalID, day)
	cancel()
	if ctx.Err() != nil {
		return known
	}
	known.triedAt = at
	if err != nil {
		s.logger.WarnContext(ctx, "watch.calendar.failed", "principal_id", principalID, "watch_id", watchID, "error", err)
	} else {
		known.events, known.readAt = events, at
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for other, kept := range s.eventDays {
		if at.Sub(kept.triedAt) > calendarKept {
			delete(s.eventDays, other)
		}
	}
	s.eventDays[key] = known
	return known
}
