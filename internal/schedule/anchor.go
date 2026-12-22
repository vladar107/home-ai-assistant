package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

// calendar_event and trip fire once, so their job has an instant the resolver moves; calendar_match
// and place repeat, so their job has neither a cron expression nor an instant.
const (
	AnchorCalendarEvent = "calendar_event"
	AnchorCalendarMatch = "calendar_match"
	AnchorTrip          = "trip"
	AnchorPlace         = "place"

	EdgeStart  = "start"
	EdgeEnd    = "end"
	EdgeArrive = "arrive"
	EdgeLeave  = "leave"

	AnchorResolveInterval = 15 * time.Minute
	AnchorMatchHorizon    = 14 * 24 * time.Hour

	anchorTick = time.Minute
	// An occurrence this close to its run is read once more, so a run never fires for an event
	// cancelled since the last full pass.
	anchorConfirmWithin     = 30 * time.Minute
	anchorCallTimeout       = 10 * time.Second
	maximumAnchorPrincipals = 4
	anchorFailureNotice     = 3

	minimumEventOffset = -2880
	maximumEventOffset = 1440
	maximumPlaceOffset = 240
	maximumAnchorID    = 1024
	maximumCalendarID  = 256
	maximumStoredKey   = 512
	maximumAnchorTitle = 100
	maximumAnchorLabel = 200

	errorAnchorGone   = "anchor_gone"
	errorAnchorFailed = "anchor_failed"
	conditionUnmet    = "condition_unmet"
)

var ErrAnchorGone = errors.New("the anchored event no longer exists")

// A negative OffsetMinutes is before the event.
type Anchor struct {
	Kind          string `json:"kind"`
	Account       string `json:"account,omitempty"`
	CalendarID    string `json:"calendar_id,omitempty"`
	EventID       string `json:"event_id,omitempty"`
	Title         string `json:"title,omitempty"`
	TripID        string `json:"trip_id,omitempty"`
	PlaceID       string `json:"place_id,omitempty"`
	Edge          string `json:"edge,omitempty"`
	Once          bool   `json:"once,omitempty"`
	OffsetMinutes int    `json:"offset_minutes"`
	Label         string `json:"label,omitempty"`
}

func (a Anchor) Repeats() bool { return a.Kind == AnchorCalendarMatch || a.Kind == AnchorPlace }

func (a Anchor) offset() time.Duration { return time.Duration(a.OffsetMinutes) * time.Minute }

type Condition struct {
	Spec        json.RawMessage `json:"spec"`
	Description string          `json:"description"`
}

// A zero Key means no occurrence is known. Note is a line for the user, told when the job is saved.
type AnchorOccurrence struct {
	Key   string
	At    time.Time
	Label string
	Note  string
}

// ErrAnchorGone means a single-occurrence event was cancelled. A repeating anchor returns the first
// occurrence whose run, its instant plus the offset, is after the given instant, and never the one
// keyed exclude, which it last ran for.
type AnchorResolver interface {
	ResolveAnchor(ctx context.Context, principalID string, anchor Anchor, after time.Time, exclude string) (AnchorOccurrence, error)
}

// Keeps what an anchor names from being deleted while a job naming it is stored, such as a saved
// place deleted between a job's proposal and its confirmation.
type AnchorGuard interface {
	GuardAnchor(ctx context.Context, principalID string, anchor Anchor, store func() error) error
}

func (s *Service) guardAnchor(ctx context.Context, job Job, store func() error) error {
	anchor := JobAnchor(job)
	if anchor == nil {
		return store()
	}
	guard, ok := s.anchors[anchor.Kind].(AnchorGuard)
	if !ok {
		return store()
	}
	err := guard.GuardAnchor(ctx, job.PrincipalID, *anchor, store)
	if errors.Is(err, ErrAnchorGone) {
		return &approval.ActionError{Reason: errorAnchorGone, Text: "What this job follows no longer exists, so it was not saved.", UserText: anchorGoneNotSaved.Format(ctx)}
	}
	return err
}

// light refuses a condition that needs a model turn.
type Conditions interface {
	PrepareCondition(ctx context.Context, principalID string, raw json.RawMessage, light bool) (json.RawMessage, string, error)
	// Looks nothing up, and returns the canonical form a restore stores.
	ValidateCondition(spec json.RawMessage, light bool) (json.RawMessage, error)
	CheckCondition(ctx context.Context, principalID string, spec json.RawMessage, at time.Time) (ConditionResult, error)
}

// Call before the scheduler starts.
func (s *Service) RegisterAnchor(kind string, resolver AnchorResolver) error {
	switch kind {
	case AnchorCalendarEvent, AnchorCalendarMatch, AnchorTrip, AnchorPlace:
	default:
		return fmt.Errorf("register anchor resolver: unknown kind %q", kind)
	}
	if resolver == nil {
		return fmt.Errorf("register anchor resolver: %q has no resolver", kind)
	}
	if _, exists := s.anchors[kind]; exists {
		return fmt.Errorf("register anchor resolver: %q is already registered", kind)
	}
	s.anchors[kind] = resolver
	return nil
}

// Call before the scheduler starts; without it a stored condition is reported as not checked.
func (s *Service) SetConditions(conditions Conditions) {
	s.conditions = conditions
}

func SplitConfig(config json.RawMessage) (json.RawMessage, *Anchor, *Condition, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(config, &fields); err != nil {
		return config, nil, nil, nil
	}
	rawAnchor, hasAnchor := fields["anchor"]
	rawCondition, hasCondition := fields["condition"]
	if !hasAnchor && !hasCondition {
		return config, nil, nil, nil
	}
	delete(fields, "anchor")
	delete(fields, "condition")
	handler, err := json.Marshal(fields)
	if err != nil {
		return nil, nil, nil, err
	}
	var anchor *Anchor
	if hasAnchor {
		anchor = &Anchor{}
		if err := json.Unmarshal(rawAnchor, anchor); err != nil {
			return nil, nil, nil, fmt.Errorf("the job's anchor could not be read")
		}
	}
	var condition *Condition
	if hasCondition {
		condition = &Condition{}
		if err := json.Unmarshal(rawCondition, condition); err != nil || len(condition.Spec) == 0 || strings.TrimSpace(condition.Description) == "" {
			return nil, nil, nil, fmt.Errorf("the job's condition could not be read")
		}
	}
	return handler, anchor, condition, nil
}

func JoinConfig(handler json.RawMessage, anchor *Anchor, condition *Condition) (json.RawMessage, error) {
	if anchor == nil && condition == nil {
		return handler, nil
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(handler, &fields); err != nil {
		return nil, fmt.Errorf("the job's configuration could not be read")
	}
	if anchor != nil {
		encoded, err := json.Marshal(anchor)
		if err != nil {
			return nil, err
		}
		fields["anchor"] = encoded
	}
	if condition != nil {
		encoded, err := json.Marshal(condition)
		if err != nil {
			return nil, err
		}
		fields["condition"] = encoded
	}
	return json.Marshal(fields)
}

func JobAnchor(job Job) *Anchor {
	_, anchor, _, err := SplitConfig(job.Config)
	if err != nil {
		return nil
	}
	return anchor
}

func JobCondition(job Job) *Condition {
	_, _, condition, err := SplitConfig(job.Config)
	if err != nil {
		return nil
	}
	return condition
}

// The result has no label, which only the resolver sets.
func normalizeAnchor(anchor Anchor) (Anchor, error) {
	normalized := Anchor{Kind: strings.TrimSpace(anchor.Kind), OffsetMinutes: anchor.OffsetMinutes}
	var err error
	field := func(value, name string, limit int, required bool) string {
		if err != nil {
			return ""
		}
		value = strings.TrimSpace(value)
		switch {
		case value == "" && required:
			err = fmt.Errorf("a %s anchor needs %s", normalized.Kind, name)
		case !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit || strings.IndexFunc(value, unicode.IsControl) >= 0:
			err = fmt.Errorf("the anchor's %s must be a single line of at most %d characters", name, limit)
		}
		return value
	}
	unused := func(values ...string) bool {
		for _, value := range values {
			if strings.TrimSpace(value) != "" {
				return false
			}
		}
		return true
	}
	switch normalized.Kind {
	case AnchorCalendarEvent:
		normalized.Account = field(anchor.Account, "account", maximumAnchorTitle, true)
		normalized.CalendarID = field(anchor.CalendarID, "calendar_id", maximumCalendarID, true)
		normalized.EventID = field(anchor.EventID, "event_id", maximumAnchorID, true)
		if !unused(anchor.Title, anchor.TripID, anchor.PlaceID, anchor.Edge) || anchor.Once {
			return Anchor{}, fmt.Errorf("a calendar_event anchor takes account, calendar_id, event_id, and offset_minutes only")
		}
	case AnchorCalendarMatch:
		normalized.Account = field(anchor.Account, "account", maximumAnchorTitle, false)
		normalized.CalendarID = field(anchor.CalendarID, "calendar_id", maximumCalendarID, false)
		normalized.Title = field(anchor.Title, "title", maximumAnchorTitle, true)
		if !unused(anchor.EventID, anchor.TripID, anchor.PlaceID, anchor.Edge) || anchor.Once {
			return Anchor{}, fmt.Errorf("a calendar_match anchor takes title, optionally account and calendar_id, and offset_minutes only")
		}
	case AnchorTrip:
		normalized.TripID = field(anchor.TripID, "trip_id", maximumAnchorTitle, true)
		normalized.Edge = strings.TrimSpace(anchor.Edge)
		if normalized.Edge != EdgeStart && normalized.Edge != EdgeEnd {
			return Anchor{}, fmt.Errorf("a trip anchor's edge must be start or end")
		}
		if !unused(anchor.Account, anchor.CalendarID, anchor.EventID, anchor.Title, anchor.PlaceID) || anchor.Once {
			return Anchor{}, fmt.Errorf("a trip anchor takes trip_id, edge, and offset_minutes only")
		}
	case AnchorPlace:
		normalized.PlaceID = field(anchor.PlaceID, "place_id", maximumAnchorTitle, true)
		normalized.Edge = strings.TrimSpace(anchor.Edge)
		normalized.Once = anchor.Once
		if err == nil && normalized.Edge != EdgeArrive && normalized.Edge != EdgeLeave {
			return Anchor{}, fmt.Errorf("a place anchor's edge must be arrive or leave")
		}
		if !unused(anchor.Account, anchor.CalendarID, anchor.EventID, anchor.Title, anchor.TripID) {
			return Anchor{}, fmt.Errorf("a place anchor takes place_id, edge, optionally once, and offset_minutes only")
		}
		if err == nil && (normalized.OffsetMinutes < 0 || normalized.OffsetMinutes > maximumPlaceOffset) {
			return Anchor{}, fmt.Errorf("a place anchor's offset_minutes must be between 0 and %d, since it runs on or after arriving or leaving", maximumPlaceOffset)
		}
		return normalized, err
	default:
		return Anchor{}, fmt.Errorf("the anchor's kind must be calendar_event, calendar_match, trip, or place")
	}
	if err != nil {
		return Anchor{}, err
	}
	if normalized.OffsetMinutes < minimumEventOffset || normalized.OffsetMinutes > maximumEventOffset {
		return Anchor{}, fmt.Errorf("offset_minutes must be between %d (two days before) and %d (a day after)", minimumEventOffset, maximumEventOffset)
	}
	return normalized, nil
}

func checkStoredAnchor(anchor Anchor) error {
	label := anchor.Label
	normalized, err := normalizeAnchor(anchor)
	if err != nil {
		return err
	}
	normalized.Label = label
	if normalized != anchor {
		return fmt.Errorf("the job's anchor is not in its stored form")
	}
	return nil
}

func (a Anchor) Describe() string { return a.DescribeIn(locale.English) }

var (
	anchorEvent        = locale.T("the event", "события")
	anchorAtStart      = locale.T("at the start of %s", "в начале %s")
	anchorBefore       = locale.T("%[1]s before %[2]s", "за %[1]s до %[2]s")
	anchorAfter        = locale.T("%[1]s after %[2]s", "через %[1]s после %[2]s")
	anchorEachEvent    = locale.T("each event titled %s", "каждого события %s")
	anchorTrip         = locale.T("the trip", "поездки")
	anchorTripNamed    = locale.T("the trip %s", "поездки %s")
	anchorTripAt       = locale.T("at the %[1]s of %[2]s", "в %[1]s %[2]s")
	anchorTripBefore   = locale.T("%[1]s before the %[2]s of %[3]s", "за %[1]s до %[2]s %[3]s")
	anchorTripAfter    = locale.T("%[1]s after the %[2]s of %[3]s", "через %[1]s после %[2]s %[3]s")
	anchorEdgeStartAt  = locale.T("start", "начале")
	anchorEdgeEndAt    = locale.T("end", "конце")
	anchorEdgeStartOf  = locale.T("start", "начала")
	anchorEdgeEndOf    = locale.T("end", "конца")
	anchorPlaceFallout = locale.T("the place", "этого места")
	anchorPlaceFallin  = locale.T("the place", "это место")
	anchorArrive       = locale.T("on arriving at %s", "при прибытии в %s")
	anchorLeave        = locale.T("on leaving %s", "при выходе из %s")
	anchorArriveAfter  = locale.T("%[1]s after arriving at %[2]s", "через %[1]s после прибытия в %[2]s")
	anchorLeaveAfter   = locale.T("%[1]s after leaving %[2]s", "через %[1]s после выхода из %[2]s")
	anchorOnce         = locale.T("%s, once", "%s, один раз")

	anchorGoneNotSaved = locale.T("What this job follows no longer exists, so it was not saved.", "То, за чем следит это задание, больше не существует, поэтому оно не сохранено.")

	offsetDays    = locale.N("%d day", "%d days", "%d день", "%d дня", "%d дней")
	offsetHours   = locale.T("%d h", "%d ч")
	offsetMinutes = locale.T("%d min", "%d мин")

	nextNever        = locale.T("never", "никогда")
	nextWaitsLeaving = locale.T("waits for leaving", "ждёт ухода")
	nextWaitsArrival = locale.T("waits for arrival", "ждёт прибытия")
	nextNoEvent      = locale.T("no matching event in the next 14 days", "нет подходящих событий в ближайшие 14 дней")
)

func quotedIn(language locale.Language, text string) string {
	if language == locale.Russian {
		return "«" + text + "»"
	}
	return strconv.Quote(text)
}

func labelIn(language locale.Language, label, fallback string) string {
	switch {
	case label == "":
		return fallback
	case language == locale.Russian:
		return quotedIn(language, label)
	}
	return label
}

func (a Anchor) DescribeIn(language locale.Language) string {
	offset := ""
	switch {
	case a.OffsetMinutes < 0:
		offset = describeOffsetIn(language, -a.OffsetMinutes)
	case a.OffsetMinutes > 0:
		offset = describeOffsetIn(language, a.OffsetMinutes)
	}
	switch a.Kind {
	case AnchorCalendarEvent:
		return a.relative(language, offset, labelIn(language, a.Label, anchorEvent.In(language)))
	case AnchorCalendarMatch:
		return a.relative(language, offset, anchorEachEvent.FormatIn(language, quotedIn(language, a.Title)))
	case AnchorTrip:
		name := anchorTrip.In(language)
		if a.Label != "" {
			name = anchorTripNamed.FormatIn(language, quotedIn(language, a.Label))
		}
		start := a.Edge == EdgeStart
		switch {
		case a.OffsetMinutes < 0:
			return anchorTripBefore.FormatIn(language, offset, tripEdge(language, start, false), name)
		case a.OffsetMinutes > 0:
			return anchorTripAfter.FormatIn(language, offset, tripEdge(language, start, false), name)
		}
		return anchorTripAt.FormatIn(language, tripEdge(language, start, true), name)
	case AnchorPlace:
		leaving := a.Edge == EdgeLeave
		fallback := anchorPlaceFallin.In(language)
		if leaving {
			fallback = anchorPlaceFallout.In(language)
		}
		name := labelIn(language, a.Label, fallback)
		var text string
		switch {
		case a.OffsetMinutes > 0 && leaving:
			text = anchorLeaveAfter.FormatIn(language, offset, name)
		case a.OffsetMinutes > 0:
			text = anchorArriveAfter.FormatIn(language, offset, name)
		case leaving:
			text = anchorLeave.FormatIn(language, name)
		default:
			text = anchorArrive.FormatIn(language, name)
		}
		if a.Once {
			text = anchorOnce.FormatIn(language, text)
		}
		return text
	}
	return a.Kind
}

func (a Anchor) relative(language locale.Language, offset, name string) string {
	switch {
	case a.OffsetMinutes < 0:
		return anchorBefore.FormatIn(language, offset, name)
	case a.OffsetMinutes > 0:
		return anchorAfter.FormatIn(language, offset, name)
	}
	return anchorAtStart.FormatIn(language, name)
}

func tripEdge(language locale.Language, start, at bool) string {
	switch {
	case start && at:
		return anchorEdgeStartAt.In(language)
	case start:
		return anchorEdgeStartOf.In(language)
	case at:
		return anchorEdgeEndAt.In(language)
	}
	return anchorEdgeEndOf.In(language)
}

func describeOffsetIn(language locale.Language, minutes int) string {
	days, hours, rest := minutes/1440, minutes%1440/60, minutes%60
	var parts []string
	if days > 0 {
		parts = append(parts, offsetDays.FormatIn(language, days))
	}
	if hours > 0 {
		parts = append(parts, offsetHours.FormatIn(language, hours))
	}
	if rest > 0 {
		parts = append(parts, offsetMinutes.FormatIn(language, rest))
	}
	return strings.Join(parts, " ")
}

// waitingFrom tells the next run of a job with no next occurrence, which is set 100 years ahead,
// from any real one, which is at most a year ahead.
var waitingFrom = time.Date(2100, time.January, 1, 0, 0, 0, 0, time.UTC)

func waiting(job Job) bool { return !job.NextRunAt.Before(waitingFrom) }

func NextRunText(job Job, zone string) string { return NextRunTextIn(locale.English, job, zone) }

func NextRunTextIn(language locale.Language, job Job, zone string) string {
	if !waiting(job) {
		location, err := LoadZone(job.Zone)
		if err != nil {
			location, _ = LoadZone(zone)
		}
		return FormatOccurrenceIn(language, job.NextRunAt, location)
	}
	anchor := JobAnchor(job)
	switch {
	case anchor == nil:
		return nextNever.In(language)
	case anchor.Kind == AnchorPlace && anchor.Edge == EdgeLeave:
		return nextWaitsLeaving.In(language)
	case anchor.Kind == AnchorPlace:
		return nextWaitsArrival.In(language)
	default:
		return nextNoEvent.In(language)
	}
}

func (s *Service) resolvePrepared(ctx context.Context, prepared *Prepared) error {
	anchor := prepared.Anchor
	if anchor == nil {
		return nil
	}
	resolver, known := s.anchors[anchor.Kind]
	if !known {
		return fmt.Errorf("%s anchors are not available", anchor.Kind)
	}
	now := s.now()
	callCtx, cancel := context.WithTimeout(ctx, anchorCallTimeout)
	occurrence, err := resolver.ResolveAnchor(callCtx, prepared.Job.PrincipalID, *anchor, now, "")
	cancel()
	if errors.Is(err, ErrAnchorGone) {
		return fmt.Errorf("that event no longer exists or was cancelled")
	}
	if err != nil {
		return err
	}
	job := &prepared.Job
	if label := strings.TrimSpace(occurrence.Label); label != "" && anchor.Kind != AnchorCalendarMatch {
		anchor.Label = clipLabel(label)
	}
	prepared.note = clipLabel(occurrence.Note)
	if anchor.Repeats() {
		job.NextRunAt, job.OccurrenceKey = now.AddDate(100, 0, 0), ""
		if occurrence.Key != "" {
			job.NextRunAt, job.OccurrenceKey = occurrence.At.Add(anchor.offset()).UTC(), StoredKey(occurrence.Key)
		}
	} else {
		if occurrence.Key == "" {
			return fmt.Errorf("that event could not be found")
		}
		at := occurrence.At.Add(anchor.offset()).UTC()
		if !at.After(now) {
			return fmt.Errorf("%s is already past", anchor.Describe())
		}
		if at.Sub(now) > maximumLeadTime {
			return fmt.Errorf("a one-time job can be set at most a year ahead")
		}
		job.RunAt, job.NextRunAt, job.OccurrenceKey = at, at, StoredKey(occurrence.Key)
		prepared.Schedule.Once = at
	}
	handler, _, condition, err := SplitConfig(job.Config)
	if err != nil {
		return err
	}
	if job.Config, err = JoinConfig(handler, anchor, condition); err != nil {
		return err
	}
	prepared.resolved = true
	return nil
}

func clipLabel(label string) string {
	label = strings.Join(strings.FieldsFunc(label, unicode.IsControl), " ")
	label = strings.Join(strings.Fields(label), " ")
	if runes := []rune(label); len(runes) > maximumAnchorLabel {
		label = string(runes[:maximumAnchorLabel])
	}
	return label
}

func (s *Service) prepareJob(ctx context.Context, principalID, name, jobType string, timing Timing, config json.RawMessage) (Prepared, error) {
	prepared, err := s.Prepare(principalID, name, jobType, timing, config)
	if err != nil {
		return Prepared{}, err
	}
	if err := s.resolvePrepared(ctx, &prepared); err != nil {
		return Prepared{}, err
	}
	return prepared, nil
}

// raw "null" removes the job's condition.
func (s *Service) prepareCondition(ctx context.Context, principalID string, raw json.RawMessage, light bool) (*Condition, error) {
	if s.conditions == nil {
		return nil, fmt.Errorf("conditions are not available, because watches are off")
	}
	spec, description, err := s.conditions.PrepareCondition(ctx, principalID, raw, light)
	if err != nil {
		return nil, err
	}
	return &Condition{Spec: spec, Description: description}, nil
}

type anchorState struct {
	resolvedAt time.Time
	confirmed  time.Time
	failures   int
	noticed    bool
}

// The claim loop does not look up a repeating anchor's next occurrence after a run, so the resolver
// pass is asked to.
func (s *Service) wakeAnchors(jobID string) {
	s.mu.Lock()
	s.anchorForced[jobID] = true
	s.mu.Unlock()
	s.WakeAnchors()
}

func (s *Service) WakeAnchors() {
	select {
	case s.anchorWake <- struct{}{}:
	default:
	}
}

func (s *Service) anchorLoop(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	defer s.anchorWorkers.Wait()
	ticker := time.NewTicker(anchorTick)
	defer ticker.Stop()
	for {
		s.resolveAnchors(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.anchorWake:
		}
	}
}

type anchorWork struct {
	job    Job
	anchor Anchor
	state  *anchorState
	now    time.Time
}

// A job already due is the claim loop's, and a snoozed reminder keeps the time it was snoozed to.
// Each principal's jobs are read in a worker of their own, so one owner's slow calendar holds up
// only that owner's jobs.
func (s *Service) resolveAnchors(ctx context.Context) {
	// The forced jobs are taken before the jobs are read, so a wake that comes in between is
	// either in this pass's list or kept for the next.
	s.mu.Lock()
	forced := s.anchorForced
	s.anchorForced = make(map[string]bool)
	s.mu.Unlock()
	jobs, err := s.repository.AnchoredScheduledJobs(ctx)
	if err != nil {
		s.keepForced(forced)
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "schedule.anchor.failed", "stage", "load_jobs", "error", err)
		}
		return
	}
	s.mu.Lock()
	busy := make(map[string]bool, len(s.anchorBusy))
	for principal := range s.anchorBusy {
		busy[principal] = true
	}
	s.mu.Unlock()
	seen := make(map[string]bool, len(jobs))
	work := make(map[string][]anchorWork)
	var principals []string
	var deferred []string
	for _, job := range jobs {
		seen[job.ID] = true
		anchor := JobAnchor(job)
		now := s.now()
		if anchor == nil || !job.Enabled || !job.NextRunAt.After(now) || anchor.Kind == AnchorPlace || (!anchor.Repeats() && job.OccurrenceKey == "") {
			continue
		}
		if busy[job.PrincipalID] {
			if forced[job.ID] {
				deferred = append(deferred, job.ID)
			}
			continue
		}
		state := s.anchorStates[job.ID]
		if state == nil {
			state = &anchorState{}
			s.anchorStates[job.ID] = state
		}
		confirm := !waiting(job) && job.NextRunAt.Sub(now) <= anchorConfirmWithin && !state.confirmed.Equal(job.NextRunAt)
		if !forced[job.ID] && !confirm && now.Sub(state.resolvedAt) < AnchorResolveInterval {
			continue
		}
		if len(work[job.PrincipalID]) == 0 {
			principals = append(principals, job.PrincipalID)
		}
		work[job.PrincipalID] = append(work[job.PrincipalID], anchorWork{job: job, anchor: *anchor, state: state, now: now})
	}
	for id := range s.anchorStates {
		if !seen[id] {
			delete(s.anchorStates, id)
		}
	}
	for _, principal := range principals {
		s.mu.Lock()
		started := len(s.anchorBusy) < maximumAnchorPrincipals
		if started {
			s.anchorBusy[principal] = true
		}
		s.mu.Unlock()
		if !started {
			for _, item := range work[principal] {
				if forced[item.job.ID] {
					deferred = append(deferred, item.job.ID)
				}
			}
			continue
		}
		s.anchorWorkers.Add(1)
		go s.resolvePrincipal(ctx, principal, work[principal])
	}
	if len(deferred) > 0 {
		forcedLater := make(map[string]bool, len(deferred))
		for _, id := range deferred {
			forcedLater[id] = true
		}
		s.keepForced(forcedLater)
	}
}

func (s *Service) resolvePrincipal(ctx context.Context, principalID string, work []anchorWork) {
	defer s.anchorWorkers.Done()
	for _, item := range work {
		if ctx.Err() != nil {
			break
		}
		s.resolveJob(ctx, item.job, item.anchor, item.state, item.now)
	}
	s.mu.Lock()
	delete(s.anchorBusy, principalID)
	pending := len(s.anchorForced) > 0
	s.mu.Unlock()
	if pending && ctx.Err() == nil {
		s.WakeAnchors()
	}
}

func (s *Service) keepForced(forced map[string]bool) {
	s.mu.Lock()
	for id := range forced {
		s.anchorForced[id] = true
	}
	s.mu.Unlock()
}

func (s *Service) resolveJob(ctx context.Context, job Job, anchor Anchor, state *anchorState, now time.Time) {
	resolver, known := s.anchors[anchor.Kind]
	if !known {
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, anchorCallTimeout)
	occurrence, err := resolver.ResolveAnchor(callCtx, job.PrincipalID, anchor, now, job.LastOccurrenceKey)
	cancel()
	if ctx.Err() != nil {
		return
	}
	state.resolvedAt = now
	if errors.Is(err, ErrAnchorGone) && !anchor.Repeats() {
		s.anchorNotice(ctx, job, anchorGoneText(job, anchor), errorAnchorGone, true)
		return
	}
	if err != nil {
		state.failures++
		s.logger.WarnContext(ctx, "schedule.anchor.failed", "principal_id", job.PrincipalID, "job_id", job.ID, "kind", anchor.Kind, "failures", state.failures, "error", err)
		if state.failures >= anchorFailureNotice && !state.noticed {
			state.noticed = true
			s.anchorNotice(ctx, job, anchorFailedText(anchor), errorAnchorFailed, false)
		}
		return
	}
	state.failures, state.noticed = 0, false
	// A run that fell due while the anchor was read belongs to the claim loop, which runs it and
	// then moves the job on; moving the job here would skip it.
	if !job.NextRunAt.After(s.now()) {
		return
	}
	runAt, key := job.RunAt, StoredKey(occurrence.Key)
	var next time.Time
	switch {
	case anchor.Repeats() && occurrence.Key == "":
		if waiting(job) {
			return
		}
		next = now.AddDate(100, 0, 0)
	case anchor.Repeats():
		next = occurrence.At.Add(anchor.offset()).UTC()
	default:
		runAt = occurrence.At.Add(anchor.offset()).UTC()
		next = runAt
	}
	if next.Sub(now) <= anchorConfirmWithin {
		state.confirmed = next
	}
	if next.Equal(job.NextRunAt) && key == job.OccurrenceKey {
		return
	}
	moved, err := s.repository.MoveScheduledJobOccurrence(ctx, job.ID, job.NextRunAt, runAt, next, key)
	if err != nil {
		s.logger.WarnContext(ctx, "schedule.anchor.failed", "principal_id", job.PrincipalID, "job_id", job.ID, "stage", "move", "error", err)
		return
	}
	if moved {
		s.logger.InfoContext(ctx, "schedule.anchor.moved", "principal_id", job.PrincipalID, "job_id", job.ID, "kind", anchor.Kind)
		if !next.After(s.now()) {
			s.Wake()
		}
	}
}

func (s *Service) anchorNotice(ctx context.Context, job Job, text, errorKind string, finish bool) {
	id, err := newRunID()
	if err != nil {
		return
	}
	now := s.now()
	run := Run{ID: id, JobID: job.ID, PrincipalID: job.PrincipalID, ScheduledFor: now, Status: StatusReady, Reply: text, ErrorKind: errorKind}
	queued, err := s.repository.QueueAnchorNotice(ctx, run, finish, job.NextRunAt, now)
	if err != nil {
		s.logger.WarnContext(ctx, "schedule.anchor.failed", "principal_id", job.PrincipalID, "job_id", job.ID, "stage", "notice", "error", err)
		return
	}
	if queued {
		s.logger.InfoContext(ctx, "schedule.anchor.notice", "principal_id", job.PrincipalID, "job_id", job.ID, "error_kind", errorKind, "finished", finish)
		s.Wake()
	}
}

func anchorGoneText(job Job, anchor Anchor) string {
	thing := "the reminder"
	if job.Type != TypeReminder {
		thing = "the job"
	}
	what := "Event"
	if anchor.Kind == AnchorTrip {
		what = "Trip"
	}
	return what + " cancelled, so " + thing + " is gone."
}

func anchorFailedText(anchor Anchor) string {
	source := "the calendar"
	if anchor.Kind == AnchorTrip {
		source = "the trip"
	}
	return "I can't read " + source + " this job follows right now, such as because the calendar was switched off in /settings. It keeps the last time I found, and I'll keep trying."
}

func (s *Service) enabledOccurrence(ctx context.Context, job Job, anchor Anchor, now time.Time) (time.Time, time.Time, string, error) {
	if anchor.Kind == AnchorPlace {
		return job.RunAt, now.AddDate(100, 0, 0), "", nil
	}
	resolver, known := s.anchors[anchor.Kind]
	if !known {
		return time.Time{}, time.Time{}, "", fmt.Errorf("%s anchors are not available", anchor.Kind)
	}
	callCtx, cancel := context.WithTimeout(ctx, anchorCallTimeout)
	occurrence, err := resolver.ResolveAnchor(callCtx, job.PrincipalID, anchor, now, job.LastOccurrenceKey)
	cancel()
	if errors.Is(err, ErrAnchorGone) {
		return time.Time{}, time.Time{}, "", fmt.Errorf("the event this job follows no longer exists")
	}
	if err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	if anchor.Repeats() {
		if occurrence.Key == "" {
			return job.RunAt, now.AddDate(100, 0, 0), "", nil
		}
		return job.RunAt, occurrence.At.Add(anchor.offset()).UTC(), StoredKey(occurrence.Key), nil
	}
	at := occurrence.At.Add(anchor.offset()).UTC()
	if !at.After(now) {
		return time.Time{}, time.Time{}, "", fmt.Errorf("the schedule never runs again")
	}
	return at, at, StoredKey(occurrence.Key), nil
}

// A key too long for the store is kept as its digest, which still tells occurrences apart.
func StoredKey(key string) string {
	if len(key) <= maximumStoredKey {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// A job that already waits to run for an earlier event keeps that run.
func (s *Service) PlaceEvent(ctx context.Context, principalID, placeID, edge string, at time.Time) error {
	jobs, err := s.repository.ListScheduledJobs(ctx, principalID)
	if err != nil {
		return err
	}
	due := false
	for _, job := range jobs {
		anchor := JobAnchor(job)
		if !job.Enabled || !job.AnchorRepeats || anchor == nil || anchor.Kind != AnchorPlace || anchor.PlaceID != placeID || anchor.Edge != edge || !waiting(job) {
			continue
		}
		next := at.Add(anchor.offset()).UTC()
		key := StoredKey(placeID + ":" + edge + ":" + at.UTC().Format(time.RFC3339Nano))
		moved, err := s.repository.MoveScheduledJobOccurrence(ctx, job.ID, job.NextRunAt, job.RunAt, next, key)
		if err != nil {
			return err
		}
		if moved {
			s.logger.InfoContext(ctx, "schedule.anchor.moved", "principal_id", principalID, "job_id", job.ID, "kind", AnchorPlace)
			due = due || !next.After(s.now())
		}
	}
	if due {
		s.Wake()
	}
	return nil
}
