package wiring

import (
	"context"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/watch"
)

const (
	watchCalendarEvents = 250
	// Longer than half a day, for the days the clocks change on.
	halfDay = 14 * time.Hour
)

// The connector is built after the watches, so it is looked up on each read.
type watchCalendar struct{ a *Assembly }

func (c watchCalendar) EventsOn(ctx context.Context, principalID string, day time.Time) ([]watch.CalendarEvent, error) {
	if c.a.tripState == nil || c.a.tripState.calendar == nil {
		return nil, watch.ErrCalendarUnreadable
	}
	events, whole, err := c.a.tripState.calendar.EventsBetween(ctx, principalID, day.Add(-halfDay), day.Add(halfDay), watchCalendarEvents)
	if err != nil {
		return nil, err
	}
	if !whole {
		return nil, watch.ErrCalendarUnreadable
	}
	date := day.Format(time.DateOnly)
	var found []watch.CalendarEvent
	for _, event := range events {
		starts := event.Start.In(day.Location()).Format(time.DateOnly) == date
		if event.AllDay {
			starts = event.Start.Format(time.DateOnly) <= date && date <= event.End.Format(time.DateOnly)
		}
		if !starts || event.Declined {
			continue
		}
		item := watch.CalendarEvent{Title: event.Title}
		if !event.AllDay {
			item.Start = event.Start
		}
		found = append(found, item)
	}
	return found, nil
}
