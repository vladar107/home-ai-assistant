package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/approval/approvaltool"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/localtime"
	"github.com/vladar107/home-ai-assistant/internal/tools"
)

const (
	toolList    = "watch_list"
	toolPropose = "watch_propose"
	toolUpdate  = "watch_update"
	toolRemove  = "watch_remove"

	writeGroup = "watch_writes"

	// actTimeout lets a change made at once run as long as one made after Confirm.
	actTimeout = 45 * time.Second
)

var (
	proposeWatchDefault = locale.T("Watch %s\n%s\nYou get a message only when something changes, and once more when it is back to normal.", "Наблюдение: %[1]s\n%[2]s\nТебе придёт сообщение только при изменении и ещё одно, когда всё вернётся в норму.")
	proposeWatchHome    = locale.T("Watch %s\n%s\nYou get a message only when this changes.", "Наблюдение: %[1]s\n%[2]s\nТебе придёт сообщение только при изменении.")
	proposeWatchAgent   = locale.T("Watch %s\n%s\nYou get a message only when the answer changes.", "Наблюдение: %[1]s\n%[2]s\nТебе придёт сообщение только при изменении ответа.")
	proposeWatchRain    = locale.T("Watch %s\n%s\nYou get a message when rain becomes expected, by the forecast.", "Наблюдение: %[1]s\n%[2]s\nТебе придёт сообщение, когда по прогнозу ожидается дождь.")
	proposeWatchRainEnd = locale.T("Watch %s\n%s\nYou get a message when rain becomes expected and when it no longer is, by the forecast.", "Наблюдение: %[1]s\n%[2]s\nТебе придёт сообщение, когда по прогнозу ожидается дождь и когда его больше не ожидается.")
	proposeWatchPlace   = locale.T("Watch %s\n%s\nYou get a message each time, by your live location.", "Наблюдение: %[1]s\n%[2]s\nТебе придёт сообщение каждый раз, по твоей геопозиции.")
	silentWhileTravel   = locale.T("It stays silent while you are traveling.", "В поездках оно молчит.")
	changeWatch         = locale.T("Change the watch %s to:\n%s\n%s", "Изменить наблюдение %[1]s на:\n%[2]s\n%[3]s")
	silentWhileTravelTo = locale.T("It will stay silent while you are traveling.", "В поездках оно будет молчать.")
	noLongerPauses      = locale.T("It will no longer pause while you are traveling.", "В поездках оно больше не будет приостанавливаться.")
	staysPaused         = locale.T("It stays paused until you resume it in /jobs.", "Оно остаётся приостановленным, пока ты не возобновишь его в /jobs.")
	stopWatching        = locale.T("Stop watching %s (%s, %s).", "Остановить наблюдение %[1]s (%[2]s, %[3]s).")

	watchingNow         = locale.T("Watching. %s", "Наблюдение включено. %s")
	changedPaused       = locale.T("Changed. It stays paused until you resume it in /jobs.", "Изменено. Оно остаётся приостановленным, пока ты не возобновишь его в /jobs.")
	changedNext         = locale.T("Changed. %s", "Изменено. %s")
	deletedWatch        = locale.T("Deleted.", "Удалено.")
	checkingAllDay      = locale.T("Checking all day, %s, %s.", "Проверка весь день: %[1]s, %[2]s.")
	checkingUntilMid    = locale.T("Checking now until midnight.", "Проверка идёт до полуночи.")
	checkingUntil       = locale.T("Checking now until %s.", "Проверка идёт до %s.")
	firstCheck          = locale.T("First check: %s.", "Первая проверка: %s.")
	tooManyAgentMessage = locale.N("You already have %d agent watches, which is the most allowed; delete one in /jobs first.", "You already have %d agent watches, which is the most allowed; delete one in /jobs first.", "Наблюдений с проверкой моделью уже максимум: %d. Сначала удали одно в /jobs.", "Наблюдений с проверкой моделью уже максимум: %d. Сначала удали одно в /jobs.", "Наблюдений с проверкой моделью уже максимум: %d. Сначала удали одно в /jobs.")
	tooManyMessage      = locale.N("You already have %d watches, which is the most allowed; delete one in /jobs first.", "You already have %d watches, which is the most allowed; delete one in /jobs first.", "Наблюдений уже максимум: %d. Сначала удали одно в /jobs.", "Наблюдений уже максимум: %d. Сначала удали одно в /jobs.", "Наблюдений уже максимум: %d. Сначала удали одно в /jobs.")
	nothingSetUp        = locale.T("%s Nothing was set up.", "%s Ничего не создано.")
	nothingChanged      = locale.T("%s Nothing was changed.", "%s Ничего не изменено.")
	unreadWatch         = locale.T("The confirmed watch could not be read; nothing was set up.", "Подтверждённое наблюдение не удалось прочитать, ничего не создано.")
	unreadRemoval       = locale.T("The confirmed action could not be read; nothing was deleted.", "Подтверждённое действие не удалось прочитать, ничего не удалено.")
	unreadChange        = locale.T("The confirmed change could not be read; nothing was changed.", "Подтверждённое изменение не удалось прочитать, ничего не изменено.")
	invalidWatch        = locale.T("That watch is no longer valid; nothing was set up.", "Это наблюдение больше недействительно, ничего не создано.")
	invalidChange       = locale.T("That watch is no longer valid; nothing was changed.", "Это наблюдение больше недействительно, ничего не изменено.")
	watchGone           = locale.T("That watch no longer exists.", "Этого наблюдения больше нет.")
	watchGoneUnchanged  = locale.T("That watch no longer exists; nothing was changed.", "Этого наблюдения больше нет, ничего не изменено.")
	watchChangedSince   = locale.T("That watch changed after this was proposed; nothing was changed. Ask again to change it.", "Наблюдение изменилось после предложения, ничего не изменено. Попроси изменить его снова.")
	actionUnavailable   = locale.T("That action is no longer available.", "Это действие больше недоступно.")
)

const listGuidance = "Watches: watch_list shows the user's watches with their ids. A watch checks a train or bus departure, a saved route, NS disruptions at some stations, the state of a device or sensor at home, or the rain forecast at a place during a daily window, in code and without a model, and messages the user only when something changes. The user manages watches with /jobs as well, and each alert has Mute today and Pause buttons."

const agentListGuidance = " An agent watch instead runs one read-only model turn per check, on the user's own subscription, to check anything the tools can look at, such as a price, a mail, or a page."

// Stays direct while the write tools are deferred, so the model offers a watch it has not loaded
// yet.
func triggerGuidance(kinds []string) string {
	guidance := "Suggest a watch instead of a scheduled report when the user wants to hear only when something goes wrong, such as tell me if my 07:42 is cancelled or more than 5 minutes late, or warn me about disruptions before I leave: a watch stays silent while all is fine, costs no model turn, and alerts within minutes, while a scheduled report runs the model at a fixed time and always sends a message. A report remains right for a summary the user wants every time."
	if slices.Contains(kinds, KindHome) {
		guidance += " When the user asks to be told when something at home starts, finishes, opens, or changes, propose a home watch at once rather than reading a schedule or the current state."
	}
	if slices.Contains(kinds, KindAgent) {
		guidance += " When a site or service the user asks about is down, offer in one line to watch it and tell them when it is back; call watch_propose only after the user agrees."
	}
	return guidance
}

func proposeGuidance(zone string, kinds []string) string {
	transit := slices.ContainsFunc(kinds, func(kind string) bool { return !allDay(kind) })
	guidance := "The kinds available now are: " + strings.Join(kinds, ", ") + ". " +
		"A watch runs on days, such as mon to fri, or once on a date (YYYY-MM-DD) and then ends; times are local HH:MM in " + zone + " unless the user names another time zone. " +
		"Set language to the language the user writes to you in, such as Russian, so the watch's messages are written in it; leave it out for English, and pass English to switch a watch back. " +
		"When the user clearly asked for it, watch_propose, watch_update, and watch_remove make the change at once, and the user sees it in a \"Done\" message under your reply with an Undo button, so never restate it. Otherwise they only propose it with Confirm and Reject buttons, so never claim it is set. " +
		"Set pause_while_traveling on a watch that only matters while the user is home, such as a commute departure or a home device, so it stays silent during a trip and resumes by itself afterwards; leave it out for anything that should still alert while away. " +
		"Set calendar_title on a watch that only matters on days with a certain calendar event, such as the train to a weekly class, so it stays silent when the event is missing that day: read the event first when you can, and give a short part of its title as written there. It narrows the days, so give those too. watch_update's any_calendar_day drops it. " +
		"watch_update changes a watch by its id from watch_list, given only the fields that change; pause_while_traveling there turns the pause on or off, and it and other omitted fields keep their current values. watch_remove deletes one. Each user may have " + fmt.Sprint(MaximumWatchesPerPrincipal) + " watches."
	if transit {
		guidance += " A departure watch is one train (mode train, from, to, optional via) or bus (mode bus, stop, line) with its planned departure time; checking starts minutes_before the departure, 90 by default, and ends at it. Its triggers are cancelled, partly_cancelled, delay (delay_minutes or more, 5 by default), and platform. " +
			"When the event a train serves changes its time, or is at different times on different days, give the train watch calendar_title and arrive_minutes_before instead of departure: each day it finds the last train that arrives that many minutes before the event starts, and its alert on a cancellation names the nearest trains still running. " +
			"Count the walk from the arrival station and how early the user wants to be there, and ask when you know neither. watch_list shows today's train once it is chosen; departure in watch_update goes back to a fixed train. " +
			"A route watch names a saved route and, in departure, the time the user leaves, with minutes_before as for a departure; its triggers are leg and arrival. A disruptions watch takes one or more stations and a fixed window, window_from to window_until; its triggers are new and changed. Omitting triggers means all of the kind's triggers. " +
			"Never invent a departure time, station, stop, or line: ask the user for one they did not give. Transit watches are checked every 5 minutes in the window and every 2 in its last 30, so tell the user it may take that long to notice a change."
	}
	if slices.Contains(kinds, KindHome) {
		guidance += " A home watch tells the user when a device or sensor at home enters a condition, such as the washing machine being done, the balcony door being open for more than 10 minutes, or the freezer going above -15. " +
			"Prefer the device's own entity, such as the vacuum itself with Home Assistant's standard states like cleaning, docked, or returning, over a vendor status sensor. " +
			"Give the device's name as the user says it in name (or its entity id in entity) and a condition with exactly one of state (the states that count, such as on, off, or idle; a door, window, motion, or leak sensor reports on when open, moving, or wet, and open or detected are mapped to on), above, or below (a number), and optionally for_minutes (1 to 240) for how long it must hold first. " +
			"Its triggers are enter, when the condition starts to hold, and clear, when it ends after an alert; a numeric condition uses both by default and a state condition only enter, so ask for clear only when the user wants to hear it ends. " +
			"A home watch runs every day unless the user names days or one date, and checks all day by default, every minute, so a message can come up to a minute late; give window_from and window_until, which may be 24:00 for the end of the day, only to keep it quiet outside certain hours. " +
			"Do not ask for a departure for it, and never guess a device: if the name is unknown or matches several devices, tell the user what the tool reports."
	}
	if slices.Contains(kinds, KindAgent) {
		guidance += " An agent watch tells the user when something no other kind can check changes or happens, such as a ticket price dropping below a number, a mail from a sender arriving, a product coming back in stock, or a page announcing a date. Prefer a transit or home watch whenever one fits, because those cost no model turn. " +
			"Each check is one read-only model turn on the user's own subscription with the tools the user has switched on, run without this conversation, so write check.instruction (up to 600 characters) so that a fresh turn can do it alone: what to look at and how, with any URL, search, or mail query to use. Put when to tell the user in check.condition (up to 300 characters), such as the cheapest price is below 150 euros. " +
			"Give it a short name, such as Lisbon flight price. Pick the longest check.interval_minutes (1 to 1440, 60 by default) that still serves the request and say the interval in your proposal; set check.until (YYYY-MM-DD), the last day before the watch is deleted, when it stops mattering after a date. " +
			"Its triggers are enter, when the condition starts to hold (the default), change, when the value it reports changes while the condition holds, and clear, when it stops holding after an alert; ask for change or clear only when the user wants to hear them. " +
			"An agent watch runs every day and all day unless the user narrows it. With tabs on it gets its own tab with a pinned summary, where its messages go and where the user can talk about it. Each user may have " + fmt.Sprint(MaximumAgentWatchesPerPrincipal) + " agent watches."
	}
	if slices.Contains(kinds, KindWeather) {
		guidance += " A weather watch tells the user when rain is coming at a place, such as tell me when rain is coming at home, from the 15-minute forecast: give the place in name, as the user says it, such as a town or a saved place, or current_location true for wherever the user's shared location is at each check. " +
			"within_minutes (15 to 360, 60 by default) is how far ahead it looks and threshold_mm (0.2 by default) the precipitation in one 15-minute slot that counts. Its triggers are enter, when rain becomes expected, and clear, when it no longer is; both by default. " +
			"It checks every 10 minutes, all day unless the user narrows it, and its alerts say they are a forecast."
	}
	if slices.Contains(kinds, KindPlace) {
		guidance += " A place watch tells the user when they arrive at or leave one of their saved places, such as tell me when I leave Office: give the place's name as place_list shows it in name, and triggers arrive or leave as the user asks; both by default. " +
			"It works only while the user shares their live location in this chat, all day unless the user narrows it, and may notice an arrival late when the phone pauses its updates, so tell the user that. " +
			"To run a job or a reminder on arriving or leaving instead of only alerting, anchor it to the place."
	}
	return guidance
}

const listDescription = "List the user's watches with their ids, targets, triggers, days, and windows."

// Used only while the write tools are offered; a chat turn declares them once their group is
// loaded.
const listWritesDescription = listDescription + " watch_propose, watch_update, and watch_remove, in the " + writeGroup + " group, set up, change, and delete a watch."

var listDefinition = tools.Definition{
	Name:        toolList,
	Description: listDescription,
	Risk:        tools.RiskRead,
	InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
}

const writeSummary = "Watches: set up, change, or stop a watch that tells the user when something changes or goes wrong: a train or bus, a route, disruptions, a device at home, rain, a place, a price, a site, or a mail."

const specProperties = `"mode":{"type":"string","enum":["train","bus"]},` +
	`"from":{"type":"string","description":"Train: departure station."},` +
	`"to":{"type":"string","description":"Train: destination station."},` +
	`"via":{"type":"string","description":"Train: optional station passed."},` +
	`"stop":{"type":"string","description":"Bus: boarding stop."},` +
	`"line":{"type":"string","description":"Bus: line number."},` +
	`"stations":{"type":"array","items":{"type":"string"},"maxItems":10,"description":"Disruptions: the stations."},` +
	`"route":{"type":"string","description":"Route: the saved route's name."},` +
	`"name":{"type":"string","description":"Home: the device. Agent: a short label. Weather or place: the place."},` +
	`"entity":{"type":"string","description":"Home: entity id, only when the user or a tool result gave it."},` +
	`"condition":{"type":"object","description":"Home: what to wait for.","properties":{` +
	`"state":{"type":"array","items":{"type":"string"},"maxItems":10},` +
	`"above":{"type":"number"},` +
	`"below":{"type":"number"},` +
	`"for_minutes":{"type":"integer","minimum":1,"maximum":240}},"additionalProperties":false},` +
	`"check":{"type":"object","description":"Agent: what each check does.","properties":{` +
	`"instruction":{"type":"string","maxLength":600},` +
	`"condition":{"type":"string","maxLength":300},` +
	`"interval_minutes":{"type":"integer","minimum":1,"maximum":1440},` +
	`"until":{"type":"string"}},"additionalProperties":false},` +
	`"departure":{"type":"string","description":"Departure or route: the planned departure, HH:MM."},` +
	`"minutes_before":{"type":"integer","minimum":10,"maximum":240,"description":"Departure or route."},` +
	`"window_from":{"type":"string","description":"Not for departure or route: when checking starts, HH:MM; 00:00 by default except for disruptions."},` +
	`"window_until":{"type":"string","description":"Not for departure or route: when checking ends, HH:MM; 24:00, the end of the day, by default except for disruptions."},` +
	`"days":{"type":"array","items":{"type":"string","enum":["mon","tue","wed","thu","fri","sat","sun"]}},` +
	`"date":{"type":"string","description":"Instead of days: one date, YYYY-MM-DD."},` +
	`"triggers":{"type":"array","items":{"type":"string","enum":["cancelled","partly_cancelled","delay","platform","leg","arrival","new","changed","enter","change","clear","arrive","leave"]}},` +
	`"delay_minutes":{"type":"integer","minimum":1,"maximum":120},` +
	`"timezone":{"type":"string","description":"IANA time zone; omit for the user's own."},` +
	`"language":{"type":"string"},` +
	`"calendar_title":{"type":"string","maxLength":80,"description":"Not for place: check only on days with a calendar event whose title contains this."},` +
	`"arrive_minutes_before":{"type":"integer","minimum":1,"maximum":180,"description":"Train with calendar_title, instead of departure: arrive this long before the event starts."},` +
	`"current_location":{"type":"boolean"},` +
	`"within_minutes":{"type":"integer","minimum":15,"maximum":360},` +
	`"threshold_mm":{"type":"number","exclusiveMinimum":0,"maximum":50},` +
	`"pause_while_traveling":{"type":"boolean"}`

var writeDefinitions = []tools.Definition{
	{
		Name:        toolPropose,
		Description: "Set up a watch that messages the user only when something changes.",
		Risk:        tools.RiskWrite,
		DeferGroup:  writeGroup,
		Timeout:     actTimeout,
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"kind":{"type":"string","enum":["departure","disruptions","route","home","agent","weather","place"],"description":"What to watch."},` +
			specProperties + `},"required":["kind"],"additionalProperties":false}`),
	},
	{
		Name:        toolUpdate,
		Description: "Change one of the user's watches.",
		Risk:        tools.RiskWrite,
		DeferGroup:  writeGroup,
		Timeout:     actTimeout,
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"watch_id":{"type":"string","description":"The id from watch_list."},` +
			`"any_calendar_day":{"type":"boolean","description":"Stop depending on a calendar event."},` +
			specProperties + `},"required":["watch_id"],"additionalProperties":false}`),
	},
	{
		Name:        toolRemove,
		Description: "Delete one of the user's watches. Done at once with Undo when the user clearly asked, otherwise proposed for Confirm.",
		Risk:        tools.RiskWrite,
		DeferGroup:  writeGroup,
		Timeout:     actTimeout,
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"watch_id":{"type":"string","description":"The id from watch_list."}},` +
			`"required":["watch_id"],"additionalProperties":false}`),
	},
}

var _ tools.Provider = (*Service)(nil)
var _ approval.Executor = (*Service)(nil)
var _ approval.Undoer = (*Service)(nil)

// Offers nothing until an evaluator is registered, so watches are never promised before they can be
// checked.
func (s *Service) Contribute(context.Context, string) (tools.Contribution, error) {
	if !s.Available() {
		return tools.Contribution{}, nil
	}
	guidance := listGuidance
	if _, agent := s.evaluators[KindAgent]; agent {
		guidance += agentListGuidance
	}
	contribution := tools.Contribution{Guidance: guidance, Definitions: []tools.Definition{listDefinition}}
	if s.proposer != nil {
		list := listDefinition
		list.Description = listWritesDescription
		contribution.Definitions = append([]tools.Definition{list}, writeDefinitions...)
		contribution.WriteGuidance = triggerGuidance(s.kinds())
		contribution.Groups = []tools.Group{{Name: writeGroup, Summary: writeSummary, WriteGuidance: proposeGuidance(s.zone, s.kinds())}}
	}
	return contribution, nil
}

func (s *Service) kinds() []string {
	var kinds []string
	for _, kind := range []string{KindDeparture, KindRoute, KindDisruptions, KindHome, KindAgent, KindWeather, KindPlace} {
		if _, known := s.evaluators[kind]; known {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func (s *Service) Execute(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	switch call.Name {
	case toolList:
		watches, err := s.repository.ListWatches(ctx, principalID)
		if err != nil {
			return tools.Result{}, err
		}
		outside := slices.ContainsFunc(watches, func(watch Watch) bool { return !watch.OutsideAt.IsZero() })
		return tools.Result{Text: s.renderWatches(ctx, watches), External: outside}, nil
	case toolPropose:
		return s.proposeWatch(ctx, principalID, call)
	case toolUpdate:
		return s.proposeUpdate(ctx, principalID, call)
	case toolRemove:
		return s.proposeRemoval(ctx, principalID, call)
	default:
		return tools.Result{Text: "unknown watch tool", IsError: true}, nil
	}
}

type specArguments struct {
	Mode            string     `json:"mode"`
	From            string     `json:"from"`
	To              string     `json:"to"`
	Via             string     `json:"via"`
	Stop            string     `json:"stop"`
	Line            string     `json:"line"`
	Stations        []string   `json:"stations"`
	Route           string     `json:"route"`
	Name            string     `json:"name"`
	Entity          string     `json:"entity"`
	Condition       *Condition `json:"condition"`
	Check           *Check     `json:"check"`
	Departure       string     `json:"departure"`
	MinutesBefore   int        `json:"minutes_before"`
	WindowFrom      string     `json:"window_from"`
	WindowUntil     string     `json:"window_until"`
	Days            []string   `json:"days"`
	Date            string     `json:"date"`
	Triggers        []string   `json:"triggers"`
	DelayMinutes    int        `json:"delay_minutes"`
	Timezone        string     `json:"timezone"`
	Language        string     `json:"language"`
	CurrentLocation bool       `json:"current_location"`
	WithinMinutes   int        `json:"within_minutes"`
	ThresholdMM     *float64   `json:"threshold_mm"`
	// Nil when the model left the flag alone.
	PauseWhileTraveling *bool  `json:"pause_while_traveling"`
	CalendarTitle       string `json:"calendar_title"`
	ArriveBefore        int    `json:"arrive_minutes_before"`
}

type proposeArguments struct {
	Kind string `json:"kind"`
	specArguments
}

type updateArguments struct {
	WatchID        string `json:"watch_id"`
	AnyCalendarDay bool   `json:"any_calendar_day"`
	specArguments
}

type removeArguments struct {
	WatchID string `json:"watch_id"`
}

// The spec is flattened, so a proposal recorded before the travel flag existed, which is a bare
// spec, still decodes.
type confirmedWatch struct {
	Spec
	TravelPause bool `json:"pause_while_traveling,omitempty"`
}

// Holds the watch's last change as proposed, so a watch changed before the press is not
// overwritten. A nil TravelPause keeps the flag.
type confirmedUpdate struct {
	WatchID     string    `json:"watch_id"`
	UpdatedAt   time.Time `json:"updated_at"`
	Spec        Spec      `json:"spec"`
	TravelPause *bool     `json:"pause_while_traveling,omitempty"`
}

func (s *Service) prepare(ctx context.Context, principalID, kind string, arguments specArguments) (Spec, error) {
	spec, err := s.specOf(kind, arguments)
	if err != nil {
		return Spec{}, err
	}
	if resolver, ok := s.evaluators[kind].(Resolver); ok {
		resolved, err := resolver.Resolve(ctx, principalID, spec)
		if err != nil {
			return Spec{}, err
		}
		if spec, err = normalize(resolved, s.now()); err != nil {
			return Spec{}, err
		}
	}
	if kind == KindHome && spec.Target.Entity == "" {
		return Spec{}, fmt.Errorf("the device could not be matched to one entity")
	}
	if kind == KindPlace && spec.Target.Place == "" {
		return Spec{}, fmt.Errorf("the place could not be matched to one of the user's saved places")
	}
	return spec, nil
}

func (s *Service) specOf(kind string, arguments specArguments) (Spec, error) {
	if _, known := s.evaluators[kind]; !known {
		if _, exists := kindTriggers[kind]; exists {
			return Spec{}, fmt.Errorf("%s watches are not available yet", kind)
		}
		return Spec{}, fmt.Errorf("the kind must be one of: %s", strings.Join(s.kinds(), ", "))
	}
	spec := Spec{
		Kind: kind,
		Target: Target{
			Mode: arguments.Mode, From: arguments.From, To: arguments.To, Via: arguments.Via,
			Stop: arguments.Stop, Line: arguments.Line, Stations: arguments.Stations, Route: arguments.Route,
			Entity: arguments.Entity, Name: arguments.Name, Current: arguments.CurrentLocation,
		},
		Condition:     arguments.Condition,
		Check:         arguments.Check,
		Weather:       weatherOf(kind, arguments),
		Triggers:      arguments.Triggers,
		DelayMinutes:  arguments.DelayMinutes,
		Days:          arguments.Days,
		Date:          strings.TrimSpace(arguments.Date),
		Zone:          strings.TrimSpace(arguments.Timezone),
		Language:      arguments.Language,
		CalendarTitle: arguments.CalendarTitle,
		ArriveBefore:  arguments.ArriveBefore,
	}
	if spec.Zone == "" {
		spec.Zone = s.zone
	}
	if kind == KindDisruptions || allDay(kind) {
		if arguments.Departure != "" || arguments.MinutesBefore != 0 {
			return Spec{}, fmt.Errorf("a %s watch takes window_from and window_until, not a departure", kind)
		}
		spec.Start, spec.End = strings.TrimSpace(arguments.WindowFrom), strings.TrimSpace(arguments.WindowUntil)
	} else {
		if arguments.WindowFrom != "" || arguments.WindowUntil != "" {
			return Spec{}, fmt.Errorf("a %s watch takes a departure and minutes_before, not a fixed window", kind)
		}
		if spec.followsEvent() {
			if strings.TrimSpace(arguments.Departure) != "" {
				return Spec{}, fmt.Errorf("give either departure for a fixed train or arrive_minutes_before for one that follows the event, not both")
			}
			if spec.LeadMinutes = arguments.MinutesBefore; spec.LeadMinutes == 0 {
				spec.LeadMinutes = int(DefaultLead.Minutes())
			}
			return normalize(spec, s.now())
		}
		departure, err := time.Parse(clockLayout, strings.TrimSpace(arguments.Departure))
		if err != nil {
			return Spec{}, fmt.Errorf("departure must be a local time, HH:MM, such as 07:42")
		}
		lead := DefaultLead
		if arguments.MinutesBefore != 0 {
			lead = time.Duration(arguments.MinutesBefore) * time.Minute
		}
		start := departure.Add(-lead)
		if start.Day() != departure.Day() {
			return Spec{}, fmt.Errorf("checking must start on the same day as the departure")
		}
		spec.Start, spec.End = start.Format(clockLayout), departure.Format(clockLayout)
	}
	return normalize(spec, s.now())
}

func argumentsOf(spec Spec) specArguments {
	arguments := specArguments{
		Mode: spec.Target.Mode, From: spec.Target.From, To: spec.Target.To, Via: spec.Target.Via,
		Stop: spec.Target.Stop, Line: spec.Target.Line, Stations: spec.Target.Stations, Route: spec.Target.Route,
		Name: spec.Target.Name, Entity: spec.Target.Entity, Condition: spec.Condition, Check: spec.Check,
		Days: spec.Days, Date: spec.Date, Triggers: spec.Triggers, DelayMinutes: spec.DelayMinutes, Timezone: spec.Zone,
		Language: spec.Language, CurrentLocation: spec.Target.Current, CalendarTitle: spec.CalendarTitle,
	}
	if spec.Weather != nil {
		threshold := spec.Weather.ThresholdMM
		arguments.WithinMinutes, arguments.ThresholdMM = spec.Weather.WithinMinutes, &threshold
	}
	if spec.Kind == KindDisruptions || allDay(spec.Kind) {
		arguments.WindowFrom, arguments.WindowUntil = spec.Start, spec.End
		return arguments
	}
	if spec.followsEvent() {
		arguments.ArriveBefore, arguments.MinutesBefore = spec.ArriveBefore, spec.LeadMinutes
		return arguments
	}
	start, startErr := time.Parse(clockLayout, spec.Start)
	end, endErr := time.Parse(clockLayout, spec.End)
	if startErr == nil && endErr == nil {
		arguments.Departure, arguments.MinutesBefore = spec.End, int(end.Sub(start).Minutes())
	}
	return arguments
}

func overlay(current, change specArguments) specArguments {
	next := current
	if mode := strings.TrimSpace(change.Mode); mode != "" && !strings.EqualFold(mode, current.Mode) {
		next.Mode, next.From, next.To, next.Via, next.Stop, next.Line = mode, "", "", "", "", ""
		next.ArriveBefore = 0
	}
	set := func(field *string, value string) {
		if strings.TrimSpace(value) != "" {
			*field = value
		}
	}
	set(&next.From, change.From)
	set(&next.To, change.To)
	set(&next.Via, change.Via)
	set(&next.Stop, change.Stop)
	set(&next.Line, change.Line)
	set(&next.Route, change.Route)
	if strings.TrimSpace(change.Name) != "" || strings.TrimSpace(change.Entity) != "" {
		next.Name, next.Entity, next.CurrentLocation = change.Name, change.Entity, false
	}
	if change.CurrentLocation {
		next.Name, next.CurrentLocation = "", true
	}
	if change.WithinMinutes != 0 {
		next.WithinMinutes = change.WithinMinutes
	}
	if change.ThresholdMM != nil {
		next.ThresholdMM = change.ThresholdMM
	}
	if change.Condition != nil {
		numeric := func(c *Condition) bool { return c != nil && (c.Above != nil || c.Below != nil) }
		if len(change.Triggers) == 0 && numeric(current.Condition) != numeric(change.Condition) {
			next.Triggers = nil
		}
		next.Condition = change.Condition
	}
	if change.Check != nil {
		check := Check{}
		if current.Check != nil {
			check = *current.Check
		}
		set(&check.Instruction, change.Check.Instruction)
		set(&check.Condition, change.Check.Condition)
		set(&check.Until, change.Check.Until)
		if change.Check.IntervalMinutes != 0 {
			check.IntervalMinutes = change.Check.IntervalMinutes
		}
		next.Check = &check
	}
	switch fixed := strings.TrimSpace(change.Departure) != ""; {
	case fixed:
		next.Departure, next.ArriveBefore = change.Departure, change.ArriveBefore
	case change.ArriveBefore != 0:
		next.Departure, next.ArriveBefore = "", change.ArriveBefore
	}
	set(&next.WindowFrom, change.WindowFrom)
	set(&next.WindowUntil, change.WindowUntil)
	set(&next.Timezone, change.Timezone)
	set(&next.Language, change.Language)
	set(&next.CalendarTitle, change.CalendarTitle)
	if len(change.Stations) > 0 {
		next.Stations = change.Stations
	}
	if len(change.Triggers) > 0 {
		next.Triggers = change.Triggers
	}
	if change.MinutesBefore != 0 {
		next.MinutesBefore = change.MinutesBefore
	}
	if change.DelayMinutes != 0 {
		next.DelayMinutes = change.DelayMinutes
	}
	switch {
	case len(change.Days) > 0:
		next.Days, next.Date = change.Days, ""
	case strings.TrimSpace(change.Date) != "":
		next.Days, next.Date = nil, change.Date
	}
	return next
}

func (s *Service) proposeWatch(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	if s.proposer == nil {
		return tools.Result{Text: "Watches cannot be set up here.", IsError: true}, nil
	}
	var arguments proposeArguments
	if err := tools.DecodeArguments(call.Arguments, &arguments); err != nil {
		return tools.Result{Text: err.Error(), IsError: true}, nil
	}
	proposal, refusal, err := s.newWatchProposal(ctx, principalID, strings.TrimSpace(arguments.Kind), arguments.specArguments)
	if err != nil {
		return tools.Result{}, err
	}
	if refusal != "" {
		return tools.Result{Text: refusal, IsError: true}, nil
	}
	proposal.ActAfterOutside = true
	return s.act(ctx, principalID, proposal)
}

func (s *Service) AgentProposal(ctx context.Context, principalID, name string, check Check) (approval.Proposal, error) {
	proposal, refusal, err := s.newWatchProposal(ctx, principalID, KindAgent, specArguments{Name: name, Check: &check})
	if err != nil {
		return approval.Proposal{}, err
	}
	if refusal != "" {
		return approval.Proposal{}, errors.New(refusal)
	}
	return proposal, nil
}

func (s *Service) newWatchProposal(ctx context.Context, principalID, kind string, arguments specArguments) (approval.Proposal, string, error) {
	spec, err := s.prepare(ctx, principalID, kind, arguments)
	if err != nil {
		return approval.Proposal{}, err.Error(), nil
	}
	if spec.CalendarTitle != "" && !s.calendarReadable(ctx, principalID, spec) {
		return approval.Proposal{}, calendarUnavailable, nil
	}
	existing, err := s.repository.ListWatches(ctx, principalID)
	if err != nil {
		return approval.Proposal{}, "", err
	}
	if len(existing) >= MaximumWatchesPerPrincipal {
		return approval.Proposal{}, tooManyText(), nil
	}
	if spec.Kind == KindAgent && agentWatches(existing) >= MaximumAgentWatchesPerPrincipal {
		return approval.Proposal{}, tooManyAgentText(), nil
	}
	canonical, err := json.Marshal(confirmedWatch{Spec: spec, TravelPause: arguments.PauseWhileTraveling != nil && *arguments.PauseWhileTraveling})
	if err != nil {
		return approval.Proposal{}, "", err
	}
	language := locale.From(ctx)
	label, described := spec.LabelIn(language), spec.DescribeIn(language)
	summary := proposeWatchDefault.FormatIn(language, label, described)
	switch spec.Kind {
	case KindHome:
		summary = proposeWatchHome.FormatIn(language, label, described)
	case KindAgent:
		summary = proposeWatchAgent.FormatIn(language, label, described)
	case KindWeather:
		summary = proposeWatchRain.FormatIn(language, label, described)
		if slices.Contains(spec.Triggers, TriggerClear) {
			summary = proposeWatchRainEnd.FormatIn(language, label, described)
		}
	case KindPlace:
		summary = proposeWatchPlace.FormatIn(language, label, described)
		if note := s.placeNote(ctx, principalID, language); note != "" {
			summary += "\n" + note
		}
	}
	if arguments.PauseWhileTraveling != nil && *arguments.PauseWhileTraveling {
		summary += "\n" + silentWhileTravel.FormatIn(language)
	}
	return approval.Proposal{Tool: toolPropose, Arguments: canonical, Summary: summary, Intent: approval.Intent{Verb: "watch", TargetKind: spec.Kind + " watch", TargetName: intentName(spec)}}, "", nil
}

func (s *Service) proposeUpdate(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	if s.proposer == nil {
		return tools.Result{Text: "Watches cannot be changed here.", IsError: true}, nil
	}
	var arguments updateArguments
	if err := tools.DecodeArguments(call.Arguments, &arguments); err != nil {
		return tools.Result{Text: err.Error(), IsError: true}, nil
	}
	watch, found, err := s.repository.LoadWatch(ctx, principalID, strings.TrimSpace(arguments.WatchID))
	if err != nil {
		return tools.Result{}, err
	}
	if !found {
		return tools.Result{Text: "No watch has that id. Use watch_list to see the user's watches.", IsError: true}, nil
	}
	current := argumentsOf(watch.Spec)
	if arguments.AnyCalendarDay {
		current.CalendarTitle = ""
	}
	spec, err := s.prepare(ctx, principalID, watch.Kind, overlay(current, arguments.specArguments))
	if err != nil {
		return tools.Result{Text: err.Error(), IsError: true}, nil
	}
	if spec.CalendarTitle != "" && spec.CalendarTitle != watch.CalendarTitle && !s.calendarReadable(ctx, principalID, spec) {
		return tools.Result{Text: calendarUnavailable, IsError: true}, nil
	}
	flagChanged := arguments.PauseWhileTraveling != nil && *arguments.PauseWhileTraveling != watch.TravelPause
	if sameSpec(spec, watch.Spec) && !flagChanged {
		return tools.Result{Text: "That changes nothing; the watch already reads exactly like this.", IsError: true}, nil
	}
	canonical, err := json.Marshal(confirmedUpdate{WatchID: watch.ID, UpdatedAt: watch.UpdatedAt, Spec: spec, TravelPause: arguments.PauseWhileTraveling})
	if err != nil {
		return tools.Result{}, err
	}
	language := locale.From(ctx)
	summary := changeWatch.FormatIn(language, watch.LabelIn(language), spec.LabelIn(language), spec.DescribeIn(language))
	if flagChanged {
		if *arguments.PauseWhileTraveling {
			summary += "\n" + silentWhileTravelTo.FormatIn(language)
		} else {
			summary += "\n" + noLongerPauses.FormatIn(language)
		}
	}
	if !watch.Enabled {
		summary += "\n" + staysPaused.FormatIn(language)
	}
	return s.act(ctx, principalID, approval.Proposal{Tool: toolUpdate, Arguments: canonical, Summary: summary, Intent: approval.Intent{Verb: "change", TargetKind: watch.Kind + " watch", TargetName: intentName(watch.Spec), NewName: intentName(spec)}, ActAfterOutside: true})
}

func (s *Service) proposeRemoval(ctx context.Context, principalID string, call tools.Call) (tools.Result, error) {
	if s.proposer == nil {
		return tools.Result{Text: "Watches cannot be removed here.", IsError: true}, nil
	}
	var arguments removeArguments
	if err := tools.DecodeArguments(call.Arguments, &arguments); err != nil {
		return tools.Result{Text: err.Error(), IsError: true}, nil
	}
	watch, found, err := s.repository.LoadWatch(ctx, principalID, strings.TrimSpace(arguments.WatchID))
	if err != nil {
		return tools.Result{}, err
	}
	if !found {
		return tools.Result{Text: "No watch has that id. Use watch_list to see the user's watches.", IsError: true}, nil
	}
	canonical, err := json.Marshal(removeArguments{WatchID: watch.ID})
	if err != nil {
		return tools.Result{}, err
	}
	language := locale.From(ctx)
	summary := stopWatching.FormatIn(language, watch.LabelIn(language), watch.DescribeDaysIn(language), watch.DescribeWindowIn(language))
	return s.act(ctx, principalID, approval.Proposal{Tool: toolRemove, Arguments: canonical, Summary: summary, Intent: approval.Intent{Verb: "remove", TargetKind: watch.Kind + " watch", TargetName: watch.Label()}, ActAfterOutside: true})
}

func (s *Service) act(ctx context.Context, principalID string, proposal approval.Proposal) (tools.Result, error) {
	return approvaltool.Act(ctx, s.proposer, s.logger, "watch.proposal.failed", principalID, proposal), nil
}

func (s *Service) ActionTools() []string {
	return []string{toolPropose, toolUpdate, toolRemove}
}

// Validated again because a one-off window can pass and the principal's count can change before the
// press. The approval's ID becomes the watch ID so a second execution cannot create a second watch.
func (s *Service) ExecuteApproved(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	language := locale.From(ctx)
	switch record.Tool {
	case toolPropose:
		var confirmed confirmedWatch
		if err := json.Unmarshal(record.Arguments, &confirmed); err != nil {
			return approval.Outcome{}, &approval.ActionError{Reason: "malformed", Text: "The confirmed watch could not be read; nothing was set up.", UserText: unreadWatch.FormatIn(language)}
		}
		spec, err := normalize(confirmed.Spec, s.now())
		if err != nil {
			return approval.Outcome{}, &approval.ActionError{Reason: "invalid", Text: "That watch is no longer valid (" + err.Error() + "); nothing was set up.", UserText: invalidWatch.FormatIn(language)}
		}
		if spec.Kind == KindAgent {
			existing, err := s.repository.ListWatches(ctx, record.PrincipalID)
			if err != nil {
				return approval.Outcome{}, err
			}
			if agentWatches(existing) >= MaximumAgentWatchesPerPrincipal && !slices.ContainsFunc(existing, func(w Watch) bool { return w.ID == record.ID }) {
				return approval.Outcome{}, &approval.ActionError{Reason: "too_many", Text: tooManyAgentText() + " Nothing was set up.", UserText: nothingSetUp.FormatIn(language, tooManyAgentMessage.FormatIn(language, MaximumAgentWatchesPerPrincipal))}
			}
		}
		now := s.now()
		watch := Watch{ID: record.ID, PrincipalID: record.PrincipalID, Spec: spec, Enabled: true, TravelPause: confirmed.TravelPause, CreatedAt: now, UpdatedAt: now}
		if approval.OutsideOrigin(ctx) {
			watch.OutsideAt = now
		}
		var created bool
		err = s.guardPlace(ctx, watch, func() (err error) {
			created, err = s.repository.CreateWatch(ctx, watch, MaximumWatchesPerPrincipal)
			return err
		})
		if err != nil {
			if errors.Is(err, ErrTooManyWatches) {
				return approval.Outcome{}, &approval.ActionError{Reason: "too_many", Text: tooManyText() + " Nothing was set up.", UserText: nothingSetUp.FormatIn(language, tooManyMessage.FormatIn(language, MaximumWatchesPerPrincipal))}
			}
			if errors.Is(err, ErrPlaceGone) {
				return approval.Outcome{}, &approval.ActionError{Reason: "place_gone", Text: placeGoneText(spec) + " Nothing was set up.", UserText: nothingSetUp.FormatIn(language, placeGoneIn(ctx, spec))}
			}
			return approval.Outcome{}, err
		}
		if created {
			s.logger.InfoContext(ctx, "watch.created", "principal_id", record.PrincipalID, "watch_id", record.ID, "kind", spec.Kind)
			s.changed(ctx, record.PrincipalID, record.ID)
		}
		undo, err := s.undoPayload(ctx, record.PrincipalID, record.ID, nil, false)
		if err != nil {
			return approval.Outcome{}, err
		}
		text, userText := "Watching. "+s.nextWindow(spec, locale.English), watchingNow.FormatIn(language, s.nextWindow(spec, language))
		if spec.Kind == KindPlace {
			if note := s.placeNote(ctx, record.PrincipalID, locale.English); note != "" {
				text += " " + note
				userText += " " + notSharingMessage.FormatIn(language)
			}
		}
		return approval.Outcome{Text: text, UserText: userText, Undo: undo}, nil
	case toolUpdate:
		return s.executeUpdate(ctx, record)
	case toolRemove:
		var confirmed removeArguments
		if err := json.Unmarshal(record.Arguments, &confirmed); err != nil {
			return approval.Outcome{}, &approval.ActionError{Reason: "malformed", Text: "The confirmed action could not be read; nothing was deleted.", UserText: unreadRemoval.FormatIn(language)}
		}
		// The whole watch is read before it goes, so an Undo can put it back.
		watch, found, err := s.repository.LoadWatch(ctx, record.PrincipalID, confirmed.WatchID)
		if err != nil {
			return approval.Outcome{}, err
		}
		deleted := false
		if found {
			if deleted, err = s.Delete(ctx, record.PrincipalID, confirmed.WatchID); err != nil {
				return approval.Outcome{}, err
			}
		}
		if !deleted {
			return approval.Outcome{}, &approval.ActionError{Reason: "not_found", Text: "That watch no longer exists.", UserText: watchGone.FormatIn(language)}
		}
		undo, err := json.Marshal(watchUndo{WatchID: watch.ID, Removed: &watch})
		if err != nil {
			return approval.Outcome{}, err
		}
		return approval.Outcome{Text: "Deleted.", UserText: deletedWatch.FormatIn(language), Undo: undo}, nil
	default:
		return approval.Outcome{}, &approval.ActionError{Reason: "unavailable", Text: "That action is no longer available.", UserText: actionUnavailable.FormatIn(language)}
	}
}

func (s *Service) executeUpdate(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	language := locale.From(ctx)
	var confirmed confirmedUpdate
	if err := json.Unmarshal(record.Arguments, &confirmed); err != nil {
		return approval.Outcome{}, &approval.ActionError{Reason: "malformed", Text: "The confirmed change could not be read; nothing was changed.", UserText: unreadChange.FormatIn(language)}
	}
	current, found, err := s.repository.LoadWatch(ctx, record.PrincipalID, confirmed.WatchID)
	if err != nil {
		return approval.Outcome{}, err
	}
	if !found || current.Kind != confirmed.Spec.Kind {
		return approval.Outcome{}, &approval.ActionError{Reason: "not_found", Text: "That watch no longer exists; nothing was changed.", UserText: watchGoneUnchanged.FormatIn(language)}
	}
	stale := &approval.ActionError{Reason: "stale", Text: "That watch changed after this was proposed; nothing was changed. Ask again to change it.", UserText: watchChangedSince.FormatIn(language)}
	if !current.UpdatedAt.Equal(confirmed.UpdatedAt) {
		return approval.Outcome{}, stale
	}
	spec, err := normalize(confirmed.Spec, s.now())
	if err != nil {
		return approval.Outcome{}, &approval.ActionError{Reason: "invalid", Text: "That watch is no longer valid (" + err.Error() + "); nothing was changed.", UserText: invalidChange.FormatIn(language)}
	}
	travelChanged := confirmed.TravelPause != nil && *confirmed.TravelPause != current.TravelPause
	if sameSpec(spec, current.Spec) {
		// Only the flag changes, which must not reset the window states an edit forgets.
		if travelChanged {
			if _, err := s.repository.SetWatchTravelPause(ctx, record.PrincipalID, current.ID, *confirmed.TravelPause); err != nil {
				return approval.Outcome{}, err
			}
		}
	} else {
		next := current
		next.Spec, next.UpdatedAt = spec, s.now()
		if travelChanged {
			next.TravelPause = *confirmed.TravelPause
		}
		if approval.OutsideOrigin(ctx) {
			next.OutsideAt = next.UpdatedAt
		}
		var updated bool
		err := s.guardPlace(ctx, next, func() (err error) {
			updated, err = s.repository.UpdateWatch(ctx, next, confirmed.UpdatedAt)
			return err
		})
		if errors.Is(err, ErrPlaceGone) {
			return approval.Outcome{}, &approval.ActionError{Reason: "place_gone", Text: placeGoneText(spec) + " Nothing was changed.", UserText: nothingChanged.FormatIn(language, placeGoneIn(ctx, spec))}
		}
		if err != nil {
			return approval.Outcome{}, err
		}
		if !updated {
			return approval.Outcome{}, stale
		}
	}
	s.logger.InfoContext(ctx, "watch.updated", "principal_id", record.PrincipalID, "watch_id", current.ID, "kind", spec.Kind)
	s.changed(ctx, record.PrincipalID, current.ID)
	undo, err := s.undoPayload(ctx, record.PrincipalID, current.ID, &current, travelChanged)
	if err != nil {
		return approval.Outcome{}, err
	}
	if !current.Enabled {
		return approval.Outcome{Text: "Changed. It stays paused until you resume it in /jobs.", UserText: changedPaused.FormatIn(language), Undo: undo}, nil
	}
	return approval.Outcome{Text: "Changed. " + s.nextWindow(spec, locale.English), UserText: changedNext.FormatIn(language, s.nextWindow(spec, language)), Undo: undo}, nil
}

func (s *Service) nextWindow(spec Spec, language locale.Language) string {
	if spec.followsEvent() {
		return followNext.FormatIn(language, int(chooseAhead.Hours()))
	}
	text := s.nextCheck(spec, language)
	if spec.CalendarTitle != "" {
		text = strings.TrimSpace(text + " " + onlyWithEvent.In(language))
	}
	return text
}

func (s *Service) nextCheck(spec Spec, language locale.Language) string {
	if allDay(spec.Kind) && spec.Start == startOfDay && spec.End == endOfDay {
		return checkingAllDay.FormatIn(language, spec.DescribeDaysIn(language), spec.checkEveryIn(language))
	}
	location, err := localtime.LoadZone(spec.Zone)
	if err != nil {
		return ""
	}
	// Days are stepped in the watch's zone: stepped in another, a day can be skipped where a
	// change of clocks moves midnight.
	now := s.now().In(location)
	for days := 0; days < 8; days++ {
		occurrence, active := spec.OccurrenceAt(now.AddDate(0, 0, days))
		if active && occurrence.End.After(now) {
			start := occurrence.Start
			if start.Before(now) {
				if spec.End == endOfDay {
					return checkingUntilMid.In(language)
				}
				return checkingUntil.FormatIn(language, occurrence.End.Format("15:04"))
			}
			return firstCheck.FormatIn(language, locale.Date(language, start, locale.DayTimeZone))
		}
	}
	return ""
}

// Includes the language and the calendar event, so a request to change only one of them still reads
// as requested.
func intentName(spec Spec) string {
	name := spec.Label()
	if spec.Kind == KindAgent && spec.Check != nil {
		name += ": " + spec.Check.Condition
	}
	if spec.followsEvent() {
		name += fmt.Sprintf(", arriving %d minutes before it", spec.ArriveBefore)
	} else if spec.CalendarTitle != "" {
		name += ", only on days with the calendar event " + spec.CalendarTitle
	}
	if spec.Language == "" {
		return name
	}
	return name + ", messages in " + spec.Language
}

func sameSpec(a, b Spec) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(encodedA, encodedB)
}

func agentWatches(watches []Watch) int {
	count := 0
	for _, watch := range watches {
		if watch.Kind == KindAgent {
			count++
		}
	}
	return count
}

func tooManyAgentText() string {
	return fmt.Sprintf("You already have %d agent watches, which is the most allowed; delete one in /jobs first.", MaximumAgentWatchesPerPrincipal)
}

func tooManyText() string {
	return fmt.Sprintf("You already have %d watches, which is the most allowed; delete one in /jobs first.", MaximumWatchesPerPrincipal)
}

func (s *Service) renderWatches(ctx context.Context, watches []Watch) string {
	if len(watches) == 0 {
		return "The user has no watches."
	}
	now := s.now()
	rendered := make([]string, 0, len(watches))
	for _, watch := range watches {
		var states []string
		if !watch.Enabled {
			states = append(states, "paused")
		}
		if occurrence, active := watch.OccurrenceAt(now); active && watch.MutedOn == occurrence.Date {
			states = append(states, "muted today")
		}
		if watch.TravelPause {
			states = append(states, "pauses while traveling")
		}
		if _, known := s.evaluators[watch.Kind]; !known {
			states = append(states, "not checked: this kind is not available")
		}
		heading := fmt.Sprintf("id %s: %s watch, %s", watch.ID, watch.Kind, watch.Label())
		if len(states) > 0 {
			heading += " (" + strings.Join(states, ", ") + ")"
		}
		text := heading + "\n" + watch.Describe()
		if train := s.chosenTrain(ctx, watch); !train.IsZero() {
			text += "\nToday's train: the one planned to leave at " + train.Format(clockLayout)
		}
		rendered = append(rendered, text)
	}
	return strings.Join(rendered, "\n\n")
}
