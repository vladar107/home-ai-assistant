package watch

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/localtime"
	"github.com/vladar107/home-ai-assistant/internal/weekday"
)

const (
	KindDeparture   = "departure"
	KindDisruptions = "disruptions"
	KindRoute       = "route"
	KindHome        = "home"
	KindAgent       = "agent"
	KindWeather     = "weather"
	// Alerts on the user's live location updates rather than on the check loop.
	KindPlace = "place"

	ModeTrain = "train"
	ModeBus   = "bus"

	TriggerCancelled       = "cancelled"
	TriggerPartlyCancelled = "partly_cancelled"
	TriggerDelay           = "delay"
	TriggerPlatform        = "platform"
	TriggerLeg             = "leg"
	TriggerArrival         = "arrival"
	TriggerNew             = "new"
	TriggerChanged         = "changed"
	TriggerEnter           = "enter"
	TriggerClear           = "clear"
	TriggerChange          = "change"
	TriggerArrive          = "arrive"
	TriggerLeave           = "leave"

	MaximumWatchesPerPrincipal = 20
	// Each agent watch costs a model turn per check.
	MaximumAgentWatchesPerPrincipal = 5
	MaximumMessages                 = 5
	MaximumHomeMessages             = 10
	FailureNoticeAfter              = 3

	DefaultLead         = 90 * time.Minute
	DefaultDelayMinutes = 5
	CheckInterval       = 5 * time.Minute
	FinalCheckInterval  = 2 * time.Minute
	FinalStretch        = 30 * time.Minute
	HomeCheckInterval   = time.Minute
	// The window of a home watch may end at midnight, so its alerts get a lifetime of their own.
	HomeAlertLifetime = 30 * time.Minute
	// Only how often the evaluator is asked; the watch's own interval_minutes sets how often a
	// check actually runs.
	AgentPollInterval           = time.Minute
	DefaultAgentIntervalMinutes = 60
	// Also how long one forecast is reused.
	WeatherCheckInterval = 10 * time.Minute
	DefaultWithinMinutes = 60
	DefaultThresholdMM   = 0.2

	minimumLead          = 10 * time.Minute
	maximumLead          = 4 * time.Hour
	minimumFixedWindow   = 15 * time.Minute
	maximumFixedWindow   = 12 * time.Hour
	maximumDelayMinutes  = 120
	maximumNameRunes     = 80
	maximumLanguageRunes = 40
	maximumStations      = 10
	maximumStates        = 10
	maximumForMinutes    = 240
	maximumInstruction   = 600
	maximumCheckClause   = 300
	minimumAgentInterval = 1
	maximumAgentInterval = 1440
	minimumWithin        = 15
	maximumWithin        = 360
	maximumThresholdMM   = 50
	endOfDay             = "24:00"
	startOfDay           = "00:00"
	dateLayout           = "2006-01-02"
	clockLayout          = "15:04"
	alertTypeAlert       = "alert"
	alertTypeRecovered   = "recovered"
	alertTypeFailure     = "failure"
	statusReady          = "ready"
	statusDelivered      = "delivered"
	statusDropped        = "dropped"
	statusFailed         = "failed"
	defaultCheckDeadline = 30 * time.Second
)

var ErrTooManyWatches = errors.New("the principal already has the maximum number of watches")

// The service then skips the check: it counts no failure and changes no state.
var ErrSkip = errors.New("the check is skipped")

var kindTriggers = map[string][]string{
	KindDeparture:   {TriggerCancelled, TriggerPartlyCancelled, TriggerDelay, TriggerPlatform},
	KindRoute:       {TriggerLeg, TriggerArrival},
	KindDisruptions: {TriggerNew, TriggerChanged},
	KindHome:        {TriggerEnter, TriggerClear},
	KindAgent:       {TriggerEnter, TriggerChange, TriggerClear},
	KindWeather:     {TriggerEnter, TriggerClear},
	KindPlace:       {TriggerArrive, TriggerLeave},
}

var (
	triggerCancelled       = locale.T("a cancellation", "отмена")
	triggerPartlyCancelled = locale.T("a partial cancellation", "частичная отмена")
	triggerDelay           = locale.T("a delay of %d minutes or more", "задержка от %d мин")
	triggerPlatform        = locale.T("a platform change", "смена платформы")
	triggerLeg             = locale.T("a leg cancelled, %d or more minutes late, or moved to another platform", "отмена участка, опоздание от %d мин или смена платформы")
	triggerArrival         = locale.T("the arrival target no longer being met", "срыв времени прибытия")
	triggerNew             = locale.T("a new disruption or engineering work", "новый сбой или ремонтные работы")
	triggerChanged         = locale.T("a change to one already known", "изменение уже известного")
	triggerEnter           = locale.T("the condition starting to hold", "условие начало выполняться")
	triggerClear           = locale.T("the condition ending", "условие перестало выполняться")
	triggerChange          = locale.T("the value changing while it holds", "изменение значения, пока условие выполняется")
	triggerArrive          = locale.T("arriving", "прибытие")
	triggerLeave           = locale.T("leaving", "уход")
)

type Target struct {
	Mode      string   `json:"mode,omitempty"`
	From      string   `json:"from,omitempty"`
	To        string   `json:"to,omitempty"`
	Via       string   `json:"via,omitempty"`
	Stop      string   `json:"stop,omitempty"`
	Line      string   `json:"line,omitempty"`
	Stations  []string `json:"stations,omitempty"`
	Route     string   `json:"route,omitempty"`
	Entity    string   `json:"entity,omitempty"`
	Name      string   `json:"name,omitempty"`
	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
	Current   bool     `json:"current,omitempty"`
	Place     string   `json:"place,omitempty"`
}

type Weather struct {
	WithinMinutes int     `json:"within_minutes"`
	ThresholdMM   float64 `json:"threshold_mm"`
}

// Exactly one of State, Above, and Below is set.
type Condition struct {
	State      []string `json:"state,omitempty"`
	Above      *float64 `json:"above,omitempty"`
	Below      *float64 `json:"below,omitempty"`
	ForMinutes int      `json:"for_minutes,omitempty"`
}

func (c Condition) numeric() bool { return c.Above != nil || c.Below != nil }

var (
	conditionOr    = locale.T(" or ", " или ")
	conditionAbove = locale.T("above %s", "выше %s")
	conditionBelow = locale.T("below %s", "ниже %s")
	conditionFor   = locale.T(" for %d min", " в течение %d мин")
)

func (c Condition) Describe() string { return c.DescribeIn(locale.English) }

func (c Condition) DescribeIn(language locale.Language) string {
	var text string
	switch {
	case len(c.State) > 0:
		text = strings.Join(c.State, conditionOr.In(language))
	case c.Above != nil:
		text = conditionAbove.FormatIn(language, strconv.FormatFloat(*c.Above, 'f', -1, 64))
	case c.Below != nil:
		text = conditionBelow.FormatIn(language, strconv.FormatFloat(*c.Below, 'f', -1, 64))
	}
	if c.ForMinutes > 0 {
		text += conditionFor.FormatIn(language, c.ForMinutes)
	}
	return text
}

type Check struct {
	Instruction     string `json:"instruction"`
	Condition       string `json:"condition"`
	IntervalMinutes int    `json:"interval_minutes"`
	Until           string `json:"until,omitempty"`
}

func (c Check) interval() time.Duration { return time.Duration(c.IntervalMinutes) * time.Minute }

// For a departure or a route End is the planned departure, and a home or agent watch may end at
// "24:00". An empty Language sends the English text as is.
type Spec struct {
	Kind         string     `json:"kind"`
	Target       Target     `json:"target"`
	Condition    *Condition `json:"condition,omitempty"`
	Check        *Check     `json:"check,omitempty"`
	Weather      *Weather   `json:"weather,omitempty"`
	Triggers     []string   `json:"triggers"`
	DelayMinutes int        `json:"delay_minutes,omitempty"`
	Days         []string   `json:"days,omitempty"`
	Date         string     `json:"date,omitempty"`
	Start        string     `json:"start"`
	End          string     `json:"end"`
	Zone         string     `json:"zone"`
	Language     string     `json:"language,omitempty"`
	// The watch runs only on days with an event whose title contains it.
	CalendarTitle string `json:"calendar_title,omitempty"`
	// Set, the watch finds each day's train by its arrival this many minutes before that event, and
	// checks it from LeadMinutes before it leaves; Start and End then span the whole day.
	ArriveBefore int `json:"arrive_minutes_before,omitempty"`
	LeadMinutes  int `json:"lead_minutes,omitempty"`
}

// MutedOn is the local date that "Mute today" silenced.
type Watch struct {
	ID          string
	PrincipalID string
	Spec
	Enabled     bool
	MutedOn     string
	TravelPause bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// Means something only in the chat it was sent to, so an Undo's record of a watch leaves it
	// out.
	SummaryMessageID int64 `json:"-"`
	// Set when the watch was set up or changed after its conversation read outside content; its
	// checks then start external, with no trusted instruction.
	OutsideAt time.Time
}

type Occurrence struct {
	Date  string
	Start time.Time
	// For a departure or a route it is the planned departure.
	End   time.Time
	Cache *Cache
	// A home watch whose window directly follows the previous day's starts from that day's last
	// State; any other window starts empty.
	Previous string
	// Carried across midnight like Previous.
	Since time.Time
	// An agent watch's window starts from the previous window's Previous, Since, and Checked
	// whatever the gap, since what it watches changes over days rather than within one.
	Checked time.Time
	// Only for a watch that follows an event.
	ArriveBy time.Time
	Now      time.Time
}

// Route upstream queries through Cached with the occurrence's cache.
type Evaluator interface {
	Evaluate(ctx context.Context, principalID string, watch Watch, occurrence Occurrence) (Observation, error)
}

type Resolver interface {
	Resolve(ctx context.Context, principalID string, spec Spec) (Spec, error)
}

type Observation struct {
	// Identical upstream data must give an identical State, and what should not alert on its own,
	// such as a delay growing by a minute, must be normalized away. It must not be empty.
	State     string
	Triggered bool
	Headline  string
	Details   []string
	Links     []string
	// For a change the watch's triggers leave out, such as one of several disruptions ending, while
	// what was alerted on still holds.
	Silent bool
	Since  time.Time
	// A turn that is told about the alert becomes private too.
	Private bool
	Trace   string
}

type UpstreamError struct {
	Service string
	Err     error
}

func (e *UpstreamError) Error() string { return e.Service + ": " + e.Err.Error() }
func (e *UpstreamError) Unwrap() error { return e.Err }

type State struct {
	WatchID        string
	PrincipalID    string
	Occurrence     string
	Key            string
	Alerted        bool
	Messages       int
	Failures       int
	FailureNoticed bool
	Since          time.Time
	CheckedAt      time.Time
	// The planned departure chosen for the event that starts at EventStart, which is zero while the
	// day has no such event ahead.
	Departure  time.Time
	EventStart time.Time
	// The watch's UpdatedAt when the check started. When set, a check of a watch edited since is not
	// saved, because an edit forgets the states.
	WatchVersion time.Time
}

// Kind, Enabled, MutedOn, TravelPause, and Language are read from the watch along with the alert.
type Alert struct {
	ID          string
	WatchID     string
	PrincipalID string
	Occurrence  string
	Sequence    int
	Type        string
	Text        string
	ExpiresAt   time.Time
	Kind        string
	Enabled     bool
	MutedOn     string
	TravelPause bool
	Language    string
	Private     bool
	Label       string
	Rules       string
	Trace       string
	Outside     bool
}

type AlertMessage struct {
	PrincipalID string
	MessageID   int64
	ThreadID    int64
	WatchID     string
	WatchLabel  string
	Text        string
	// Private means the text may retell private content; External that a model wrote it from what
	// it read outside the household.
	Private  bool
	External bool
	SentAt   time.Time
}

type Repository interface {
	// A watch whose ID exists is left alone and reported as not created.
	CreateWatch(ctx context.Context, watch Watch, limit int) (bool, error)
	ListWatches(ctx context.Context, principalID string) ([]Watch, error)
	LoadWatch(ctx context.Context, principalID, watchID string) (Watch, bool, error)
	AllWatches(ctx context.Context) ([]Watch, error)
	// Forgets the window states but keeps the pause and mute. A watch changed since
	// expectedUpdatedAt is left alone and reported as not updated.
	UpdateWatch(ctx context.Context, watch Watch, expectedUpdatedAt time.Time) (bool, error)
	SetWatchEnabled(ctx context.Context, principalID, watchID string, enabled bool, now time.Time) (bool, error)
	MuteWatch(ctx context.Context, principalID, watchID, date string) (bool, error)
	SetWatchTravelPause(ctx context.Context, principalID, watchID string, on bool) (bool, error)
	// Zero forgets the message.
	SetWatchSummary(ctx context.Context, principalID, watchID string, messageID int64) error
	DeleteWatch(ctx context.Context, principalID, watchID string) (bool, error)
	DeleteUnchangedWatch(ctx context.Context, principalID, watchID string, updatedAt time.Time) (bool, error)
	LoadWatchState(ctx context.Context, watchID, occurrence string) (State, bool, error)
	// Lets a window whose state was reset by an edit continue numbering after the alerts it already
	// sent.
	LastWatchAlertSequence(ctx context.Context, watchID, occurrence string) (int, error)
	LatestWatchStateBefore(ctx context.Context, watchID, occurrence string) (State, bool, error)
	// An alert already queued under the same sequence is not queued again.
	SaveWatchCheck(ctx context.Context, state State, alert *Alert, now time.Time) error
	ReadyWatchAlerts(ctx context.Context) ([]Alert, error)
	// Forgets the alert's text.
	FinishWatchAlert(ctx context.Context, alertID, status, reason string, now time.Time) (bool, error)
	PruneWatchHistory(ctx context.Context, before time.Time) error
	SaveWatchAlertMessage(ctx context.Context, message AlertMessage, keep int) error
	WatchAlertByMessage(ctx context.Context, principalID string, messageID int64) (AlertMessage, bool, error)
}

var (
	labelBus         = locale.T("%s bus %s from %s", "Автобус %[2]s от остановки %[3]s, отправление %[1]s")
	labelTrain       = locale.T("%s train %s → %s", "Поезд %[2]s → %[3]s, отправление %[1]s")
	labelVia         = locale.T("%s via %s", "%s через %s")
	labelDisruptions = locale.T("Disruptions at %s", "Сбои на станциях: %s")
	labelRoute       = locale.T("Route %q, leaving %s", "Маршрут %q, выезд в %s")
	labelRain        = locale.T("Rain at %s", "Дождь: %s")
	labelArriving    = locale.T("Arriving at %s", "Приход в %s")
	labelLeaving     = locale.T("Leaving %s", "Уход из %s")
	labelBoth        = locale.T("Arriving at or leaving %s", "Приход и уход: %s")
	yourLocation     = locale.T("your location", "твоя геопозиция")
)

func (s Spec) Label() string { return s.LabelIn(locale.English) }

func (s Spec) LabelIn(language locale.Language) string {
	target := s.Target
	switch s.Kind {
	case KindDeparture:
		if target.Mode == ModeBus {
			return labelBus.FormatIn(language, s.End, target.Line, target.Stop)
		}
		label := labelTrain.FormatIn(language, s.End, target.From, target.To)
		if s.followsEvent() {
			label = labelFollow.FormatIn(language, target.From, target.To, s.CalendarTitle)
		}
		if target.Via != "" {
			label = labelVia.FormatIn(language, label, target.Via)
		}
		return label
	case KindDisruptions:
		return labelDisruptions.FormatIn(language, strings.Join(target.Stations, ", "))
	case KindRoute:
		return labelRoute.FormatIn(language, target.Route, s.End)
	case KindHome:
		name := target.Name
		if name == "" {
			name = target.Entity
		}
		if s.Condition == nil {
			return name
		}
		return name + ": " + s.Condition.DescribeIn(language)
	case KindAgent:
		return target.Name
	case KindWeather:
		return labelRain.FormatIn(language, s.placeNameIn(language))
	case KindPlace:
		switch {
		case len(s.Triggers) == 1 && s.Triggers[0] == TriggerArrive:
			return labelArriving.FormatIn(language, target.Name)
		case len(s.Triggers) == 1 && s.Triggers[0] == TriggerLeave:
			return labelLeaving.FormatIn(language, target.Name)
		}
		return labelBoth.FormatIn(language, target.Name)
	default:
		return s.Kind
	}
}

func (s Spec) placeName() string { return s.placeNameIn(locale.English) }

func (s Spec) placeNameIn(language locale.Language) string {
	if s.Target.Current {
		return yourLocation.In(language)
	}
	return s.Target.Name
}

var (
	describeUntil = locale.T(", until %s", ", до %s")
	describeOnce  = locale.T("once, %s", "один раз, %s")
	allDayWindow  = locale.T("all day", "весь день")
)

func (s Spec) DescribeDays() string { return s.DescribeDaysIn(locale.English) }

func (s Spec) DescribeDaysIn(language locale.Language) string {
	days := s.describeDays(language)
	if s.Check != nil && s.Check.Until != "" {
		until, err := time.Parse(dateLayout, s.Check.Until)
		if err != nil {
			return days + describeUntil.FormatIn(language, s.Check.Until)
		}
		return days + describeUntil.FormatIn(language, locale.Date(language, until, locale.Day))
	}
	return days
}

func (s Spec) describeDays(language locale.Language) string {
	if s.Date != "" {
		day, err := time.Parse(dateLayout, s.Date)
		if err != nil {
			return describeOnce.FormatIn(language, s.Date)
		}
		return describeOnce.FormatIn(language, locale.Date(language, day, locale.Day))
	}
	return weekday.DescribeFor(locale.With(context.Background(), language), s.Days)
}

func (s Spec) DescribeTriggers() string { return s.DescribeTriggersIn(locale.English) }

func (s Spec) DescribeTriggersIn(language locale.Language) string {
	described := make([]string, 0, len(s.Triggers))
	for _, trigger := range s.Triggers {
		var text string
		switch trigger {
		case TriggerCancelled:
			text = triggerCancelled.In(language)
		case TriggerPartlyCancelled:
			text = triggerPartlyCancelled.In(language)
		case TriggerDelay:
			text = triggerDelay.FormatIn(language, s.DelayMinutes)
		case TriggerPlatform:
			text = triggerPlatform.In(language)
		case TriggerLeg:
			text = triggerLeg.FormatIn(language, s.DelayMinutes)
		case TriggerArrival:
			text = triggerArrival.In(language)
		case TriggerNew:
			text = triggerNew.In(language)
		case TriggerChanged:
			text = triggerChanged.In(language)
		case TriggerEnter:
			text = triggerEnter.In(language)
		case TriggerClear:
			text = triggerClear.In(language)
		case TriggerChange:
			text = triggerChange.In(language)
		case TriggerArrive:
			text = triggerArrive.In(language)
		case TriggerLeave:
			text = triggerLeave.In(language)
		}
		described = append(described, text)
	}
	return strings.Join(described, ", ")
}

func (s Spec) DescribeWindow() string { return s.DescribeWindowIn(locale.English) }

func (s Spec) DescribeWindowIn(language locale.Language) string {
	if s.followsEvent() {
		return windowFollow.FormatIn(language, s.ArriveBefore)
	}
	if s.Start == startOfDay && s.End == endOfDay {
		return allDayWindow.In(language)
	}
	return s.Start + "–" + s.End
}

var (
	checkedHome     = locale.T("checked every minute", "проверяется каждую минуту")
	checkedWeather  = locale.T("checked every %d minutes against the forecast", "проверяется раз в %d мин по прогнозу")
	checkedPlace    = locale.T("noticed on your live location's updates, only while you share it", "замечается по обновлениям твоей геопозиции, только пока ты ею делишься")
	checkedAgent    = locale.T("checked every %d minutes, each check a model turn on your own subscription", "проверяется раз в %d мин, каждая проверка — запрос к модели по твоей подписке")
	checkedTransit  = locale.T("checked every %d minutes and every %d in the last %d", "проверяется раз в %[1]d мин, а в последние %[3]d мин — раз в %[2]d мин")
	describeChecks  = locale.T("Checks: %s", "Что проверяется: %s")
	describeIf      = locale.T("Condition: %s", "Условие: %s")
	describeRain    = locale.T("Rain: %s", "Дождь: %s")
	describeDaysRow = locale.T("Days: %s", "Дни: %s")
	describeWindow  = locale.T("Window: %s (%s), %s", "Время: %[1]s (%[2]s), %[3]s")
	describeAbout   = locale.T("Tells you about: %s", "Сообщает о: %s")
	describeMessage = locale.T("Messages in: %s", "Сообщения на языке: %s")
)

func (s Spec) checkEveryIn(language locale.Language) string {
	switch s.Kind {
	case KindHome:
		return checkedHome.In(language)
	case KindWeather:
		return checkedWeather.FormatIn(language, int(WeatherCheckInterval.Minutes()))
	case KindPlace:
		return checkedPlace.In(language)
	case KindAgent:
		if s.Check != nil {
			return checkedAgent.FormatIn(language, s.Check.IntervalMinutes)
		}
	}
	return checkedTransit.FormatIn(language, int(CheckInterval.Minutes()), int(FinalCheckInterval.Minutes()), int(FinalStretch.Minutes()))
}

func (s Spec) Describe() string { return s.DescribeIn(locale.English) }

func (s Spec) DescribeIn(language locale.Language) string {
	var lines []string
	if s.Kind == KindAgent && s.Check != nil {
		lines = append(lines, describeChecks.FormatIn(language, s.Check.Instruction), describeIf.FormatIn(language, s.Check.Condition))
	}
	if s.Kind == KindWeather && s.Weather != nil {
		lines = append(lines, describeRain.FormatIn(language, s.Weather.DescribeIn(language)))
	}
	lines = append(lines, describeDaysRow.FormatIn(language, s.DescribeDaysIn(language)))
	if s.CalendarTitle != "" {
		lines = append(lines, describeEvent.FormatIn(language, s.CalendarTitle))
	}
	window := describeWindow.FormatIn(language, s.DescribeWindowIn(language), s.Zone, s.checkEveryIn(language))
	if s.followsEvent() {
		window = describeFollow.FormatIn(language, s.ArriveBefore, s.LeadMinutes, s.Zone, s.checkEveryIn(language))
	}
	lines = append(lines,
		window,
		describeAbout.FormatIn(language, s.DescribeTriggersIn(language)),
	)
	if s.Language != "" {
		lines = append(lines, describeMessage.FormatIn(language, s.Language))
	}
	return strings.Join(lines, "\n")
}

func (s Spec) OccurrenceAt(now time.Time) (Occurrence, bool) {
	location, err := localtime.LoadZone(s.Zone)
	if err != nil {
		return Occurrence{}, false
	}
	local := now.In(location)
	date := local.Format(dateLayout)
	if s.Date != "" {
		if s.Date != date {
			return Occurrence{}, false
		}
	} else if !slices.Contains(s.Days, weekday.Name(local.Weekday())) {
		return Occurrence{}, false
	}
	if s.Check != nil && s.Check.Until != "" && date > s.Check.Until {
		return Occurrence{}, false
	}
	start, startErr := clockOn(local, s.Start)
	end, endErr := clockOn(local, s.End)
	if startErr != nil || endErr != nil {
		return Occurrence{}, false
	}
	return Occurrence{Date: date, Start: start, End: end}, true
}

func (s Spec) Expired(now time.Time) bool {
	last := s.Date
	if s.Check != nil && s.Check.Until != "" {
		last = s.Check.Until
	}
	if last == "" {
		return false
	}
	location, err := localtime.LoadZone(s.Zone)
	if err != nil {
		return false
	}
	day, err := time.ParseInLocation(dateLayout, last, location)
	if err != nil {
		return false
	}
	end, err := clockOn(day, s.End)
	return err == nil && now.After(end)
}

var weatherThreshold = locale.T("%s mm or more in 15 minutes within the next %d minutes", "от %s мм за 15 минут в ближайшие %d мин")

func (w Weather) Describe() string { return w.DescribeIn(locale.English) }

func (w Weather) DescribeIn(language locale.Language) string {
	return weatherThreshold.FormatIn(language, strconv.FormatFloat(w.ThresholdMM, 'f', -1, 64), w.WithinMinutes)
}

func allDay(kind string) bool {
	return kind == KindHome || kind == KindAgent || kind == KindWeather || kind == KindPlace
}

func normalize(spec Spec, now time.Time) (Spec, error) {
	spec, err := normalizeWhat(spec)
	if err != nil {
		return Spec{}, err
	}
	return normalizeWhen(spec, now)
}

// Leaves out days and window, because a job's condition is checked at one instant and has neither.
func normalizeWhat(spec Spec) (Spec, error) {
	allowed, known := kindTriggers[spec.Kind]
	if !known {
		return Spec{}, fmt.Errorf("the kind must be departure, disruptions, route, home, agent, weather, or place")
	}
	target, err := normalizeTarget(spec.Kind, spec.Target)
	if err != nil {
		return Spec{}, err
	}
	spec.Target = target
	if spec.Language, err = normalizeLanguage(spec.Language); err != nil {
		return Spec{}, err
	}
	if spec.Condition, err = normalizeCondition(spec.Kind, spec.Condition); err != nil {
		return Spec{}, err
	}
	if spec.Check, err = normalizeCheck(spec.Kind, spec.Check); err != nil {
		return Spec{}, err
	}
	if spec.Weather, err = normalizeWeather(spec.Kind, spec.Weather); err != nil {
		return Spec{}, err
	}

	given := uniqueStrings(spec.Triggers)
	if len(given) == 0 {
		given = allowed
		if spec.Kind == KindAgent || spec.Kind == KindHome && !spec.Condition.numeric() {
			given = []string{TriggerEnter}
		}
	}
	triggers := make([]string, 0, len(allowed))
	for _, trigger := range allowed {
		if slices.Contains(given, trigger) {
			triggers = append(triggers, trigger)
		}
	}
	if len(triggers) != len(given) {
		return Spec{}, fmt.Errorf("a %s watch alerts only on: %s", spec.Kind, strings.Join(allowed, ", "))
	}
	spec.Triggers = triggers
	if slices.Contains(triggers, TriggerDelay) || slices.Contains(triggers, TriggerLeg) {
		if spec.DelayMinutes == 0 {
			spec.DelayMinutes = DefaultDelayMinutes
		}
		if spec.DelayMinutes < 1 || spec.DelayMinutes > maximumDelayMinutes {
			return Spec{}, fmt.Errorf("the delay threshold must be between 1 and %d minutes", maximumDelayMinutes)
		}
	} else {
		spec.DelayMinutes = 0
	}
	if _, err := localtime.LoadZone(spec.Zone); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

func normalizeWhen(spec Spec, now time.Time) (Spec, error) {
	location, err := localtime.LoadZone(spec.Zone)
	if err != nil {
		return Spec{}, err
	}
	if spec.CalendarTitle, err = normalizeCalendarTitle(spec.Kind, spec.CalendarTitle); err != nil {
		return Spec{}, err
	}
	if spec, err = normalizeFollow(spec); err != nil {
		return Spec{}, err
	}
	if allDay(spec.Kind) {
		if spec.Start == "" {
			spec.Start = startOfDay
		}
		if spec.End == "" {
			spec.End = endOfDay
		}
	}
	start, startErr := clockOffset(spec.Start, false)
	end, endErr := clockOffset(spec.End, allDay(spec.Kind) || spec.followsEvent())
	if startErr != nil || endErr != nil {
		return Spec{}, fmt.Errorf("times must be local HH:MM, such as 07:42")
	}
	spec.Start, spec.End = formatOffset(start), formatOffset(end)
	length := end - start
	switch spec.Kind {
	case KindDisruptions:
		if length < minimumFixedWindow || length > maximumFixedWindow {
			return Spec{}, fmt.Errorf("the window must run forward within one day, between %d minutes and %d hours long", int(minimumFixedWindow.Minutes()), int(maximumFixedWindow.Hours()))
		}
	case KindHome, KindAgent, KindWeather, KindPlace:
		if length < minimumFixedWindow {
			return Spec{}, fmt.Errorf("the window must run forward within one day, at least %d minutes long, and may end at 24:00", int(minimumFixedWindow.Minutes()))
		}
	default:
		if !spec.followsEvent() && (length < minimumLead || length > maximumLead) {
			return Spec{}, fmt.Errorf("checking must start between %d and %d minutes before the departure, on the same day", int(minimumLead.Minutes()), int(maximumLead.Minutes()))
		}
	}

	if allDay(spec.Kind) && len(spec.Days) == 0 && spec.Date == "" {
		spec.Days = weekday.All()
	}
	switch hasDays, hasDate := len(spec.Days) > 0, spec.Date != ""; {
	case hasDays == hasDate:
		return Spec{}, fmt.Errorf("give either the weekdays the watch runs on or one date for a one-off watch")
	case hasDate:
		day, err := time.ParseInLocation(dateLayout, strings.TrimSpace(spec.Date), location)
		if err != nil {
			return Spec{}, fmt.Errorf("the date must be YYYY-MM-DD")
		}
		spec.Date = day.Format(dateLayout)
		if windowEnd, _ := clockOn(day, spec.End); !windowEnd.After(now) {
			return Spec{}, fmt.Errorf("that window is already over")
		}
	default:
		days, err := weekday.Normalize(spec.Days)
		if err != nil {
			return Spec{}, err
		}
		spec.Days = days
	}
	if spec.Check != nil && spec.Check.Until != "" {
		if spec.Date != "" {
			return Spec{}, fmt.Errorf("give either one date for a one-off watch or the last day with until, not both")
		}
		day, err := time.ParseInLocation(dateLayout, spec.Check.Until, location)
		if err != nil {
			return Spec{}, fmt.Errorf("until must be YYYY-MM-DD")
		}
		spec.Check.Until = day.Format(dateLayout)
		if lastEnd, _ := clockOn(day, spec.End); !lastEnd.After(now) {
			return Spec{}, fmt.Errorf("that last day is already over")
		}
	}
	return spec, nil
}

func normalizeTarget(kind string, target Target) (Target, error) {
	var normalized Target
	var err error
	field := func(value, name string, required bool) string {
		if err != nil {
			return ""
		}
		var cleaned string
		cleaned, err = cleanName(value, name, required)
		return cleaned
	}
	switch kind {
	case KindDeparture:
		normalized.Mode = strings.ToLower(strings.TrimSpace(target.Mode))
		switch normalized.Mode {
		case ModeTrain:
			if target.Stop != "" || target.Line != "" {
				return Target{}, fmt.Errorf("a train watch takes from, to, and optionally via, not a stop or line")
			}
			normalized.From = field(target.From, "from", true)
			normalized.To = field(target.To, "to", true)
			normalized.Via = field(target.Via, "via", false)
		case ModeBus:
			if target.From != "" || target.To != "" || target.Via != "" {
				return Target{}, fmt.Errorf("a bus watch takes a stop and a line, not stations")
			}
			normalized.Stop = field(target.Stop, "stop", true)
			normalized.Line = field(target.Line, "line", true)
		default:
			return Target{}, fmt.Errorf("a departure watch's mode must be train or bus")
		}
	case KindDisruptions:
		if len(target.Stations) == 0 || len(target.Stations) > maximumStations {
			return Target{}, fmt.Errorf("a disruption watch takes between 1 and %d stations", maximumStations)
		}
		for _, station := range target.Stations {
			if cleaned := field(station, "station", true); err == nil && !slices.Contains(normalized.Stations, cleaned) {
				normalized.Stations = append(normalized.Stations, cleaned)
			}
		}
	case KindRoute:
		normalized.Route = field(target.Route, "route", true)
	case KindHome:
		normalized.Entity = field(target.Entity, "entity", false)
		normalized.Name = field(target.Name, "name", false)
		if err == nil && normalized.Entity == "" && normalized.Name == "" {
			return Target{}, fmt.Errorf("a home watch needs the name of the device or sensor to watch")
		}
	case KindAgent:
		normalized.Name = field(target.Name, "name", true)
	case KindWeather:
		normalized.Current = target.Current
		normalized.Name = field(target.Name, "name", !target.Current)
		if err == nil && target.Current && normalized.Name != "" {
			return Target{}, fmt.Errorf("give either the place's name or current_location, not both")
		}
		if (target.Latitude == nil) != (target.Longitude == nil) {
			return Target{}, fmt.Errorf("latitude and longitude go together")
		}
		if target.Latitude != nil && !target.Current {
			latitude, longitude := *target.Latitude, *target.Longitude
			if math.IsNaN(latitude) || math.IsNaN(longitude) || math.Abs(latitude) > 90 || math.Abs(longitude) > 180 {
				return Target{}, fmt.Errorf("the place's coordinates are out of range")
			}
			normalized.Latitude, normalized.Longitude = &latitude, &longitude
		}
	case KindPlace:
		normalized.Name = field(target.Name, "the place's name", true)
		normalized.Place = field(target.Place, "place", false)
	}
	return normalized, err
}

func normalizeWeather(kind string, weather *Weather) (*Weather, error) {
	if kind != KindWeather {
		if weather != nil {
			return nil, fmt.Errorf("only a weather watch takes within_minutes and threshold_mm")
		}
		return nil, nil
	}
	normalized := Weather{WithinMinutes: DefaultWithinMinutes, ThresholdMM: DefaultThresholdMM}
	if weather != nil {
		if weather.WithinMinutes != 0 {
			normalized.WithinMinutes = weather.WithinMinutes
		}
		if weather.ThresholdMM != 0 {
			normalized.ThresholdMM = weather.ThresholdMM
		}
	}
	if normalized.WithinMinutes < minimumWithin || normalized.WithinMinutes > maximumWithin {
		return nil, fmt.Errorf("within_minutes must be between %d and %d", minimumWithin, maximumWithin)
	}
	if math.IsNaN(normalized.ThresholdMM) || normalized.ThresholdMM <= 0 || normalized.ThresholdMM > maximumThresholdMM {
		return nil, fmt.Errorf("threshold_mm must be more than 0 and at most %d", maximumThresholdMM)
	}
	return &normalized, nil
}

func normalizeCondition(kind string, condition *Condition) (*Condition, error) {
	if kind != KindHome {
		if condition != nil {
			return nil, fmt.Errorf("only a home watch takes a condition")
		}
		return nil, nil
	}
	if condition == nil {
		return nil, fmt.Errorf("a home watch needs a condition: state, above, or below")
	}
	normalized := Condition{ForMinutes: condition.ForMinutes}
	set := 0
	if len(condition.State) > 0 {
		set++
	}
	if condition.Above != nil {
		set++
	}
	if condition.Below != nil {
		set++
	}
	if set != 1 {
		return nil, fmt.Errorf("give exactly one of state, above, or below in the condition")
	}
	for _, threshold := range []*float64{condition.Above, condition.Below} {
		if threshold != nil && (math.IsNaN(*threshold) || math.IsInf(*threshold, 0)) {
			return nil, fmt.Errorf("the threshold must be a number")
		}
	}
	if condition.Above != nil {
		above := *condition.Above
		normalized.Above = &above
	}
	if condition.Below != nil {
		below := *condition.Below
		normalized.Below = &below
	}
	if len(condition.State) > maximumStates {
		return nil, fmt.Errorf("the condition takes at most %d states", maximumStates)
	}
	for _, state := range condition.State {
		cleaned, err := cleanName(state, "state", true)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(normalized.State, cleaned) {
			normalized.State = append(normalized.State, cleaned)
		}
	}
	if normalized.ForMinutes < 0 || normalized.ForMinutes > maximumForMinutes {
		return nil, fmt.Errorf("for_minutes must be between 0 and %d", maximumForMinutes)
	}
	return &normalized, nil
}

func normalizeCheck(kind string, check *Check) (*Check, error) {
	if kind != KindAgent {
		if check != nil {
			return nil, fmt.Errorf("only an agent watch takes a check")
		}
		return nil, nil
	}
	if check == nil {
		return nil, fmt.Errorf("an agent watch needs a check: an instruction and a condition")
	}
	instruction, err := cleanText(check.Instruction, "the check's instruction", maximumInstruction)
	if err != nil {
		return nil, err
	}
	condition, err := cleanText(check.Condition, "the check's condition", maximumCheckClause)
	if err != nil {
		return nil, err
	}
	normalized := Check{Instruction: instruction, Condition: condition, IntervalMinutes: check.IntervalMinutes, Until: strings.TrimSpace(check.Until)}
	if normalized.IntervalMinutes == 0 {
		normalized.IntervalMinutes = DefaultAgentIntervalMinutes
	}
	if normalized.IntervalMinutes < minimumAgentInterval || normalized.IntervalMinutes > maximumAgentInterval {
		return nil, fmt.Errorf("interval_minutes must be between %d and %d", minimumAgentInterval, maximumAgentInterval)
	}
	return &normalized, nil
}

func cleanText(value, name string, limit int) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	invalid := func(r rune) bool { return unicode.IsControl(r) && r != '\n' }
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit || strings.IndexFunc(value, invalid) >= 0 {
		return "", fmt.Errorf("%s must be at most %d characters", name, limit)
	}
	return value, nil
}

func cleanName(value, name string, required bool) (string, error) {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" {
		if required {
			return "", fmt.Errorf("%s is required", name)
		}
		return "", nil
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > maximumNameRunes || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%s must be a single line of at most %d characters", name, maximumNameRunes)
	}
	return value, nil
}

// English means none, since the messages are written in it.
func normalizeLanguage(value string) (string, error) {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" || strings.EqualFold(value, "english") || strings.EqualFold(value, "en") {
		return "", nil
	}
	valid := func(r rune) bool { return unicode.IsLetter(r) || r == ' ' || r == '-' }
	if utf8.RuneCountInString(value) > maximumLanguageRunes || strings.IndexFunc(value, func(r rune) bool { return !valid(r) }) >= 0 {
		return "", fmt.Errorf("language must be a language's name, such as Russian")
	}
	first, size := utf8.DecodeRuneInString(value)
	return string(unicode.ToUpper(first)) + value[size:], nil
}

func uniqueStrings(values []string) []string {
	var unique []string
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if !slices.Contains(unique, value) {
			unique = append(unique, value)
		}
	}
	return unique
}

func clockOn(day time.Time, clock string) (time.Time, error) {
	if clock == endOfDay {
		return time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, day.Location()), nil
	}
	parsed, err := time.Parse(clockLayout, clock)
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(day.Year(), day.Month(), day.Day(), parsed.Hour(), parsed.Minute(), 0, 0, day.Location()), nil
}

func clockOffset(clock string, endOfDayAllowed bool) (time.Duration, error) {
	clock = strings.TrimSpace(clock)
	if endOfDayAllowed && clock == endOfDay {
		return 24 * time.Hour, nil
	}
	parsed, err := time.Parse(clockLayout, clock)
	if err != nil {
		return 0, err
	}
	return time.Duration(parsed.Hour())*time.Hour + time.Duration(parsed.Minute())*time.Minute, nil
}

func formatOffset(offset time.Duration) string {
	return fmt.Sprintf("%02d:%02d", int(offset.Hours()), int(offset.Minutes())%60)
}
