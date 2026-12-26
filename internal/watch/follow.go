package watch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/localtime"
	"github.com/vladar107/home-ai-assistant/internal/transit"
)

const (
	minimumArriveBefore = 1
	maximumArriveBefore = 180

	chooseAhead = 8 * time.Hour
	// A failed choice counts from this long, plus the lead, before the arrival wanted, and an
	// unreadable calendar, which leaves the event's time unknown, from this hour, so neither wakes
	// the user.
	choiceMargin        = time.Hour
	calendarNoticeHour  = 8
	calendarReuseBefore = 15 * time.Minute
)

var errNoTrain = errors.New("no train arrives in time for the event")

var (
	labelFollow    = locale.T("Train %s → %s in time for %q", "Поезд %s → %s к событию %q")
	windowFollow   = locale.T("arriving %d min before the event", "прибытие за %d мин до события")
	describeFollow = locale.T("Train: the latest that arrives %d min before the event starts, checked from %d min before it leaves (%s), %s",
		"Поезд: последний, который прибывает за %d мин до начала события; проверка за %d мин до отправления (%s), %s")
	followNext    = locale.T("On days with the event it picks the train by itself, up to %d hours ahead.", "В дни с событием поезд выбирается автоматически, не раньше чем за %d ч до начала.")
	followToday   = locale.T("%s, today's train at %s", "%s, сегодня поезд в %s")
	noEventTime   = locale.T("I can't read your calendar, so I don't know which train to watch today. I'll keep trying.", "Не могу прочитать календарь и не знаю, за каким поездом сегодня следить. Буду пробовать дальше.")
	noTrainChosen = locale.T("I can't find a train for today's event, so I'm not watching one yet. I'll keep trying.", "Не могу найти поезд к сегодняшнему событию, поэтому пока ни за каким не слежу. Буду пробовать дальше.")
	earlierTrain  = locale.T("Earlier train: %s, arrives %s, %s.", "Поезд раньше: %s, прибытие %s, %s.")
	laterTrain    = locale.T("Next train: %s, arrives %s, %s.", "Следующий поезд: %s, прибытие %s, %s.")
	trainInTime   = locale.T("in time", "успевает")
	trainLate     = locale.T("%d min too late", "опаздывает на %d мин")
	othersUnknown = locale.T("I could not look up all the other trains.", "Не удалось проверить все другие поезда.")
)

type Chooser interface {
	// The planned departure of the last train that arrives by the given time, cancelled or not.
	ChooseTrain(ctx context.Context, principalID string, watch Watch, by time.Time) (time.Time, error)
}

func (s Spec) followsEvent() bool { return s.ArriveBefore != 0 }

func (s Spec) lead() time.Duration { return time.Duration(s.LeadMinutes) * time.Minute }

func (s Spec) arriveBy(event time.Time) time.Time {
	return event.Add(-time.Duration(s.ArriveBefore) * time.Minute)
}

func normalizeFollow(spec Spec) (Spec, error) {
	if !spec.followsEvent() {
		spec.LeadMinutes = 0
		return spec, nil
	}
	switch {
	case spec.Kind != KindDeparture || spec.Target.Mode != ModeTrain:
		return Spec{}, fmt.Errorf("only a train departure watch takes arrive_minutes_before")
	case spec.CalendarTitle == "":
		return Spec{}, fmt.Errorf("arrive_minutes_before needs calendar_title, the event to arrive for; to watch one fixed train, give its departure instead")
	case spec.ArriveBefore < minimumArriveBefore || spec.ArriveBefore > maximumArriveBefore:
		return Spec{}, fmt.Errorf("arrive_minutes_before must be between %d and %d", minimumArriveBefore, maximumArriveBefore)
	case spec.lead() < minimumLead || spec.lead() > maximumLead:
		return Spec{}, fmt.Errorf("checking must start between %d and %d minutes before the departure", int(minimumLead.Minutes()), int(maximumLead.Minutes()))
	}
	spec.Start, spec.End = startOfDay, endOfDay
	return spec, nil
}

// Turns the day's window into that of the train chosen for the day's event, choosing one first if
// none is. The choice is stored, so a cancelled train that the planner stops offering is still the
// one checked. The second result is whether the calendar could be read, the third whether the
// train is to be checked now.
func (s *Service) follow(ctx context.Context, watch Watch, occurrence Occurrence, state *State, now time.Time) (Occurrence, bool, bool) {
	event, read := s.nextEvent(ctx, watch, *state, now)
	if ctx.Err() != nil {
		return occurrence, read, false
	}
	switch {
	case read && (event.IsZero() || event.Sub(now) > chooseAhead):
		if !state.EventStart.IsZero() {
			state.EventStart = time.Time{}
			s.saveFollow(ctx, watch, *state, nil, now)
		}
		return occurrence, read, false
	case !read && state.EventStart.IsZero():
		if now.In(occurrence.Start.Location()).Hour() >= calendarNoticeHour {
			s.notChosen(ctx, watch, occurrence, state, now, ErrCalendarUnreadable, noEventTime, true)
		}
		return occurrence, read, false
	case read && !event.Equal(state.EventStart):
		if now.Sub(state.CheckedAt) < CheckInterval-checkSlack {
			return occurrence, read, false
		}
		by := watch.arriveBy(event)
		departure, err := s.chooseTrain(ctx, watch, by)
		if ctx.Err() != nil {
			return occurrence, read, false
		}
		if err != nil {
			s.notChosen(ctx, watch, occurrence, state, now, err, noTrainChosen, !now.Before(by.Add(-watch.lead()-choiceMargin)))
			return occurrence, read, false
		}
		if !departure.Equal(state.Departure) {
			state.Key, state.Alerted = "", false
		}
		state.Departure, state.EventStart, state.CheckedAt = departure, event, now
		state.Failures, state.FailureNoticed = 0, false
		if !s.saveFollow(ctx, watch, *state, nil, now) {
			return occurrence, read, false
		}
		s.logger.InfoContext(ctx, "watch.train.chosen", "principal_id", watch.PrincipalID, "watch_id", watch.ID)
		state.CheckedAt = time.Time{}
	}
	occurrence.End = state.Departure.In(occurrence.Start.Location())
	occurrence.Start = occurrence.End.Add(-watch.lead())
	occurrence.ArriveBy, occurrence.Now = watch.arriveBy(state.EventStart), now
	return occurrence, read, !now.Before(occurrence.Start) && !now.After(occurrence.End)
}

func (s *Service) chooseTrain(ctx context.Context, watch Watch, by time.Time) (time.Time, error) {
	chooser, ok := s.evaluators[watch.Kind].(Chooser)
	if !ok {
		return time.Time{}, fmt.Errorf("a %s watch cannot choose a train", watch.Kind)
	}
	chooseCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return chooser.ChooseTrain(chooseCtx, watch.PrincipalID, watch, by)
}

func (s *Service) notChosen(ctx context.Context, watch Watch, occurrence Occurrence, state *State, now time.Time, reason error, notice locale.Text, counts bool) {
	if now.Sub(state.CheckedAt) < CheckInterval-checkSlack {
		return
	}
	state.CheckedAt = now
	var alert *Alert
	if counts {
		state.Failures++
		if state.Failures >= FailureNoticeAfter && !state.FailureNoticed {
			state.FailureNoticed = true
			noticeCtx := s.withLanguage(ctx, watch.PrincipalID)
			alert = queue(state, watch, occurrence, now, alertTypeFailure, noticeText(noticeCtx, watch, notice))
		}
	}
	s.logger.WarnContext(ctx, "watch.train.not_chosen", "principal_id", watch.PrincipalID, "watch_id", watch.ID, "failures", state.Failures, "error", reason)
	if s.saveFollow(ctx, watch, *state, alert, now) && s.telemetry != nil {
		s.telemetry.RecordWatchCheck(ctx, watch.PrincipalID, watch.Kind, checkFailed)
	}
}

func (s *Service) saveFollow(ctx context.Context, watch Watch, state State, alert *Alert, now time.Time) bool {
	if err := s.repository.SaveWatchCheck(ctx, state, alert, now); err != nil {
		s.logWatchError(ctx, watch, "store_check", err)
		return false
	}
	return true
}

// The first timed event of the day that has the watch's title and has not started, zero if none.
func (s *Service) nextEvent(ctx context.Context, watch Watch, state State, now time.Time) (time.Time, bool) {
	reuse := calendarReuseBefore
	if !state.EventStart.IsZero() && !now.Before(state.Departure.Add(-watch.lead()-calendarReuseBefore)) {
		reuse = calendarReuse
	}
	day := s.dayEvents(ctx, watch.PrincipalID, watch.ID, watch.Spec, now, reuse, false)
	var next time.Time
	for _, event := range day.events {
		if event.Start.After(now) && watch.titled(event) && (next.IsZero() || event.Start.Before(next)) {
			next = event.Start
		}
	}
	return next, !day.readAt.IsZero()
}

// Today's chosen train, zero if none is chosen or it has left.
func (s *Service) chosenTrain(ctx context.Context, watch Watch) time.Time {
	if !watch.followsEvent() || !watch.Enabled {
		return time.Time{}
	}
	now := s.now()
	occurrence, active := watch.OccurrenceAt(now)
	if !active {
		return time.Time{}
	}
	state, found, err := s.repository.LoadWatchState(ctx, watch.ID, occurrence.Date)
	if err != nil {
		s.logWatchError(ctx, watch, "load_state", err)
	}
	if err != nil || !found || state.EventStart.IsZero() || state.Departure.Before(now) {
		return time.Time{}
	}
	location, err := localtime.LoadZone(watch.Zone)
	if err != nil {
		return time.Time{}
	}
	return state.Departure.In(location)
}

func (e *DepartureEvaluator) ChooseTrain(ctx context.Context, principalID string, watch Watch, by time.Time) (time.Time, error) {
	trains, err := e.arriving(ctx, principalID, watch.Target, by)
	if err != nil {
		return time.Time{}, err
	}
	if len(trains) == 0 {
		return time.Time{}, errNoTrain
	}
	return trains[len(trains)-1].Planned, nil
}

func (e *DepartureEvaluator) arriving(ctx context.Context, principalID string, target Target, by time.Time) ([]transit.Departure, error) {
	planner, ok := e.trains.(transit.ArrivalPlanner)
	if !ok {
		return nil, fmt.Errorf("trains cannot be chosen by their arrival here")
	}
	trains, err := planner.ArrivingBy(ctx, principalID, transit.ArrivalQuery{From: target.From, To: target.To, Via: target.Via, By: by})
	if err != nil {
		return nil, connectorError(serviceNS, err)
	}
	return trains, nil
}

// The nearest trains before and after the watched one that still run. A failed lookup never holds
// the alert back.
func (e *DepartureEvaluator) otherTrains(ctx context.Context, principalID string, target Target, watched transit.Departure, occurrence Occurrence) []string {
	var lines []string
	line := func(text locale.Text, train transit.Departure) {
		location := occurrence.End.Location()
		arrival := train.ActualArrival
		if arrival.IsZero() {
			arrival = train.PlannedArrival
		}
		verdict := trainInTime.Format(ctx)
		if late := transit.DelayMinutes(occurrence.ArriveBy, arrival); late > 0 {
			verdict = trainLate.Format(ctx, late)
		}
		lines = append(lines, text.Format(ctx, train.Planned.In(location).Format(clockLayout), arrival.In(location).Format(clockLayout), verdict))
	}
	failed := false
	earlier, err := e.arriving(ctx, principalID, target, occurrence.ArriveBy)
	failed = err != nil
	for _, train := range slices.Backward(earlier) {
		leaves := train.ActualDeparture
		if leaves.IsZero() {
			leaves = train.Planned
		}
		if running(train) && train.Planned.Before(watched.Planned) && leaves.After(occurrence.Now) {
			line(earlierTrain, train)
			break
		}
	}
	if planner, ok := e.trains.(transit.Alternatives); ok {
		later, err := planner.Alternatives(ctx, principalID, transit.AlternativeQuery{From: target.From, To: target.To, Via: target.Via, At: watched.Planned.Add(time.Minute), Limit: 1})
		failed = failed || err != nil
		for _, train := range later {
			line(laterTrain, train)
		}
	}
	if failed {
		lines = append(lines, othersUnknown.Format(ctx))
	}
	return lines
}

func running(train transit.Departure) bool {
	return train.Status != transit.StatusCancelled && train.Status != transit.StatusPartlyCancelled
}

func noticeText(ctx context.Context, watch Watch, notice locale.Text) string {
	return "**❔ " + watch.LabelIn(locale.From(ctx)) + "**\n\n" + strings.TrimSpace(notice.Format(ctx))
}
