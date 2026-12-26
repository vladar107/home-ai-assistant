package trip

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/flightnumber"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

const (
	turnLineHorizon = 14 * 24 * time.Hour
	pruneAfter      = 30 * 24 * time.Hour
	// How far ahead the scheduler accepts a one-time reminder.
	reminderHorizon = 365 * 24 * time.Hour

	oneJourney = 24 * time.Hour
	// A missed or cancelled flight is rebooked soon after; later than this it was flown.
	flownRebooking = 48 * time.Hour
	// A flight moved by less keeps the check-in time from the stronger source.
	anotherDeparture = 12 * time.Hour

	turnDateLayout = "Mon 2006-01-02"
)

type Config struct {
	Now func() time.Time
	// Without it trips have no tabs.
	Tabs Tabs
}

type Service struct {
	repository Repository
	reminders  Reminders
	tabs       Tabs
	logger     *slog.Logger
	now        func() time.Time

	// Serialises writes so the caps hold when a turn's tool calls run in parallel. Reminders are
	// synced under it, and the scheduler never calls back into this service.
	mu sync.Mutex
}

func NewService(cfg Config, repository Repository, reminders Reminders, logger *slog.Logger) (*Service, error) {
	if repository == nil {
		return nil, fmt.Errorf("trip repository is required")
	}
	if reminders == nil {
		return nil, fmt.Errorf("trip reminders are required")
	}
	if logger == nil {
		return nil, fmt.Errorf("trip logger is required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{repository: repository, reminders: reminders, tabs: cfg.Tabs, logger: logger, now: now}, nil
}

func (s *Service) Now() time.Time { return s.now() }

func (s *Service) changed(ctx context.Context, trip Trip) {
	if s.tabs != nil {
		s.tabs.TripChanged(ctx, trip)
	}
}

// Writes defer it before taking the lock, so it runs once the lock is released and the Telegram
// round trips of one trip never hold up the writes of another.
func (s *Service) announce(ctx context.Context, result *Result) {
	s.announceInTab(ctx, result, TabClaim{})
}

// A tab that cannot be had leaves the trip to get its own; Move says what happened.
func (s *Service) announceInTab(ctx context.Context, result *Result, claim TabClaim) {
	if !result.written {
		return
	}
	if claim.ThreadID > 0 && s.tabs != nil {
		move, err := s.tabs.TakeTab(ctx, result.Trip, claim.ThreadID, claim.Named)
		if err != nil {
			s.logger.WarnContext(ctx, "trip.tab.take_failed", "principal_id", result.Trip.PrincipalID, "trip_id", result.Trip.ID, "error", err)
			move = TabMove{Refusal: "The tab could not be used just now."}
		}
		result.Move = &move
		if move.Refusal == "" {
			return
		}
	}
	s.changed(ctx, result.Trip)
}

// An empty tripID means a trip about to be added; with named, only a tab the user named will do.
func (s *Service) CheckTab(ctx context.Context, principalID, tripID string, threadID int64, named bool) (TabMove, error) {
	if s.tabs == nil {
		return TabMove{Refusal: TabsOffRefusal}, nil
	}
	return s.tabs.CheckTab(ctx, principalID, tripID, threadID, named)
}

// Reminders, notices, and news follow without a write, since they go to the trip and not to a tab.
func (s *Service) UseTab(ctx context.Context, principalID, id string, threadID int64) (Result, error) {
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return rejectedWith(unknownTrip), nil
	}
	if result := tabMoveRejection(existing, s.now()); result.Rejection != "" {
		return result, nil
	}
	if s.tabs == nil {
		return rejected(TabsOffRefusal), nil
	}
	move, err := s.tabs.TakeTab(ctx, existing, threadID, false)
	if err != nil {
		return Result{}, err
	}
	if move.Refusal != "" {
		return rejected(move.Refusal), nil
	}
	return Result{Trip: existing, Move: &move}, nil
}

func tabMoveRefusal(trip Trip, now time.Time) string {
	return tabMoveRejection(trip, now).Rejection
}

func tabMoveRejection(trip Trip, now time.Time) Result {
	switch {
	case trip.Status == StatusSuggested:
		return rejectedWith(notTrackedYet)
	case trip.Status != StatusPlanned:
		return rejectedWith(cannotChange, trip.Status)
	case trip.Ended(now):
		return rejectedWith(ended)
	}
	return Result{}
}

// Zero forgets the message.
func (s *Service) SetSummaryMessage(ctx context.Context, principalID, id string, messageID int64) error {
	return NewReader(s.repository, s.now).SetSummaryMessage(ctx, principalID, id, messageID)
}

// Gives a destination only to check-in reminders set before reminders had one. Nothing is created,
// so a reminder the user deleted or moved stays as they left it.
func (s *Service) Settle(ctx context.Context) error {
	planned, err := s.repository.ListPlannedTrips(ctx, s.now())
	if err != nil {
		return err
	}
	for _, listed := range planned {
		if err := ctx.Err(); err != nil {
			return err
		}
		failed := false
		for _, booking := range listed.Bookings {
			if err := s.reminders.SetReminderDestination(ctx, listed.PrincipalID, ReminderID(listed.ID, booking.ID), thread.TripDestination(listed.ID)); err != nil {
				s.logger.WarnContext(ctx, "trip.settle.failed", "principal_id", listed.PrincipalID, "trip_id", listed.ID, "error", err)
				failed = true
				break
			}
		}
		if !failed {
			s.changed(ctx, listed)
		}
	}
	return nil
}

// Bookings without an ID are new.
type Draft struct {
	Title       string
	Destination string
	StartsAt    time.Time
	EndsAt      time.Time
	Zone        string
	// chat, mail, or calendar; empty means chat.
	Source   string
	Bookings []Booking
}

type Unset struct {
	BookingID string
	Title     string
	Reason    string
}

type Notice struct {
	Trip Trip
	Kind string
}

// A non-empty Rejection says in words for the model why nothing was written. Outcome is set by
// Suggest only.
type Result struct {
	Trip      Trip
	Outcome   string
	Rejection string
	// Set only when the rejection is one of the fixed ones.
	userRejection func(locale.Language) string
	Unset         []Unset
	// Set only when a Suggest updated a known trip: the trip before it, and the IDs of the bookings
	// it brought in.
	Previous *Trip
	Added    []string
	// Nil when the trip was given no tab to use.
	Move    *TabMove
	written bool
}

var (
	unknownTrip       = locale.T("No trip has that id. Use trip_list to find it.", "Такой поездки нет.")
	staleTrip         = locale.T("The trip changed since this was proposed; propose the change again.", "Поездка изменилась с тех пор, как это предложили. Попроси изменить её заново.")
	cannotChange      = locale.T("That trip is %s and cannot be changed.", "Поездка %s, изменить её нельзя.")
	alreadyThatStatus = locale.T("That trip is already %s.", "Поездка уже %s.")
	notUnderWay       = locale.T("That trip is not under way. Cancel it instead if it is not going ahead.", "Эта поездка сейчас не идёт. Если она не состоится, отмени её.")
	notSuggested      = locale.T("That trip is %s, not suggested.", "Поездка %s, а не предложена.")
	notTrackedYet     = locale.T("That trip is not tracked yet, so it has no tab to move; the user decides on its card.", "Эту поездку ещё не отслеживают, поэтому переносить нечего. Реши это на её карточке.")
	ended             = locale.T("That trip has ended, so it does not move to another tab.", "Эта поездка закончилась, поэтому во вкладку её не перенести.")

	unknownTripText = unknownTrip.In(locale.English)
)

var statusWords = map[string]locale.Text{
	StatusSuggested: locale.T("suggested", "предложена"),
	StatusPlanned:   locale.T("planned", "запланирована"),
	StatusDismissed: locale.T("dismissed", "отклонена"),
	StatusCancelled: locale.T("cancelled", "отменена"),
}

func (r Result) RejectionIn(language locale.Language) string {
	if r.userRejection == nil {
		return r.Rejection
	}
	return r.userRejection(language)
}

func stale(trip Trip, expectedUpdatedAt time.Time) bool {
	return !expectedUpdatedAt.IsZero() && !trip.UpdatedAt.Equal(expectedUpdatedAt)
}

func rejected(text string) Result { return Result{Rejection: text} }

// English for the model, and the user's language for the user.
func rejectedWith(message locale.Text, statuses ...string) Result {
	english := make([]any, len(statuses))
	for index, status := range statuses {
		english[index] = status
	}
	return Result{Rejection: message.FormatIn(locale.English, english...), userRejection: func(language locale.Language) string {
		words := make([]any, len(statuses))
		for index, status := range statuses {
			words[index] = status
			if word, known := statusWords[status]; known {
				words[index] = word.In(language)
			}
		}
		return message.FormatIn(language, words...)
	}}
}

func (s *Service) Add(ctx context.Context, principalID string, draft Draft) (Result, error) {
	return s.AddInTab(ctx, principalID, draft, TabClaim{})
}

func (s *Service) AddInTab(ctx context.Context, principalID string, draft Draft, claim TabClaim) (result Result, err error) {
	defer s.announceInTab(ctx, &result, claim)
	s.mu.Lock()
	defer s.mu.Unlock()
	if draft.Source == "" {
		draft.Source = SourceChat
	}
	normalized, text := normalizeDraft(draft, nil, false)
	if text != "" {
		return rejected(text), nil
	}
	if text, err := s.checkCap(ctx, principalID); err != nil || text != "" {
		return rejected(text), err
	}
	return s.create(ctx, principalID, normalized, StatusPlanned)
}

// Nothing the user added is removed, and a trip the user dismissed is never changed or offered
// again.
func (s *Service) Suggest(ctx context.Context, principalID string, draft Draft) (result Result, err error) {
	defer s.announce(ctx, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	if draft.Source != SourceMail && draft.Source != SourceCalendar {
		return rejected("A suggested trip comes from mail or the calendar."), nil
	}
	normalized, text := normalizeDraft(draft, nil, false)
	if text != "" {
		return rejected(text), nil
	}
	dedupeFingerprints(normalized.Bookings)
	var fingerprints []string
	for _, booking := range normalized.Bookings {
		if booking.Fingerprint != "" {
			fingerprints = append(fingerprints, booking.Fingerprint)
		}
	}
	if len(fingerprints) == 0 {
		return rejected("A suggested trip needs a booking with a reference or a calendar event id, so it is recognised when found again."), nil
	}
	matches, err := s.repository.FindTripsByFingerprints(ctx, principalID, fingerprints)
	if err != nil {
		return Result{}, err
	}
	if len(matches) == 0 {
		if text, err := s.checkSuggestedCap(ctx, principalID); err != nil || text != "" {
			return rejected(text), err
		}
		result, err = s.create(ctx, principalID, normalized, StatusSuggested)
		result.Outcome = OutcomeNew
		return result, err
	}
	var target *Trip
	for index := range matches {
		switch matches[index].Status {
		case StatusDismissed:
			return Result{Trip: matches[index], Outcome: OutcomeKnown}, nil
		case StatusPlanned, StatusSuggested:
			if target == nil {
				target = &matches[index]
			}
		}
	}
	if target == nil {
		return Result{Trip: matches[0], Outcome: OutcomeKnown}, nil
	}
	foreign := map[string]bool{}
	for _, match := range matches {
		if match.ID == target.ID {
			continue
		}
		for _, booking := range match.Bookings {
			foreign[booking.Fingerprint] = true
			foreign[ticketKey(booking)] = true
		}
	}
	next, added, text := mergeTrip(*target, normalized, foreign, s.now())
	if text != "" {
		return rejected(text), nil
	}
	if added == nil && next.StartsAt.Equal(target.StartsAt) && next.EndsAt.Equal(target.EndsAt) && bookingSignature(next.Bookings) == bookingSignature(target.Bookings) {
		return Result{Trip: *target, Outcome: OutcomeKnown}, nil
	}
	result, err = s.commit(ctx, *target, next)
	result.Outcome, result.Previous = OutcomeUpdated, target
	for _, booking := range result.Trip.Bookings[len(target.Bookings):] {
		result.Added = append(result.Added, booking.ID)
	}
	return result, err
}

// Flights and trains with a reference are paired by pairTickets. Other bookings match by reference
// and start, by fingerprint, or by title and start; a matched one keeps its own check-in when none was found.
func mergeTrip(known Trip, found Draft, foreign map[string]bool, now time.Time) (Trip, []Booking, string) {
	next := known
	next.Bookings = append([]Booking(nil), known.Bookings...)
	pairs := pairTickets(known, found.Bookings, foreign, now)
	var added []Booking
	for foundIndex, booking := range found.Bookings {
		index, key := -1, ticketKey(booking)
		if position, paired := pairs[foundIndex]; paired {
			index = position
		}
		// Before the fingerprint, which a scan can give to another stay on the reference than before.
		if index < 0 {
			index = slices.IndexFunc(next.Bookings, func(existing Booking) bool { return sameReservation(existing, booking) })
		}
		for position, existing := range next.Bookings {
			if index >= 0 || key != "" {
				break
			}
			if booking.Fingerprint != "" && existing.Fingerprint == booking.Fingerprint ||
				booking.Fingerprint == "" && existing.Fingerprint == "" && existing.Kind == booking.Kind &&
					strings.EqualFold(existing.Title, booking.Title) && existing.StartsAt.Equal(booking.StartsAt) {
				index = position
			}
		}
		switch {
		case index >= 0:
			existing := &next.Bookings[index]
			if rebooked(*existing, booking) || booking.Kind == KindTrain && key != "" && !existing.StartsAt.Equal(booking.StartsAt) {
				existing.Title = booking.Title
			}
			if key != "" && (rebooked(*existing, booking) || apart(*existing, booking) >= anotherDeparture) {
				existing.CheckInAt, existing.CheckInSource = booking.CheckInAt, booking.CheckInSource
			}
			existing.StartsAt = booking.StartsAt
			if booking.FlightNumber != "" {
				existing.FlightNumber = booking.FlightNumber
			}
			if !booking.CheckInAt.IsZero() && (existing.CheckInAt.IsZero() || sourceRank(booking.CheckInSource) >= sourceRank(existing.CheckInSource)) {
				existing.CheckInAt, existing.CheckInSource = booking.CheckInAt, booking.CheckInSource
			}
		case booking.Fingerprint != "" && foreign[booking.Fingerprint], key != "" && foreign[key]:
		default:
			if len(next.Bookings) >= MaximumBookings {
				return Trip{}, nil, fmt.Sprintf("A trip holds at most %d bookings.", MaximumBookings)
			}
			booking.ID = ""
			next.Bookings = append(next.Bookings, booking)
			added = append(added, booking)
		}
	}
	dedupeFingerprints(next.Bookings)
	next.StartsAt, next.EndsAt = earliest(known.StartsAt, found.StartsAt), latest(known.EndsAt, found.EndsAt)
	for _, booking := range next.Bookings {
		next.StartsAt, next.EndsAt = earliest(next.StartsAt, booking.StartsAt), latest(next.EndsAt, booking.StartsAt)
	}
	return next, added, ""
}

type ticketPair struct {
	found, known int
	sameNumber   bool
	apart        time.Duration
}

func (p ticketPair) exact() bool { return p.sameNumber || p.apart == 0 }

// Maps found flights and trains to the known ones they update. Those of one ticket share a
// reference, so it alone does not tell them apart.
func pairTickets(known Trip, found []Booking, foreign map[string]bool, now time.Time) map[int]int {
	var candidates []ticketPair
	for foundIndex, booking := range found {
		key := ticketKey(booking)
		if key == "" {
			continue
		}
		// Already tracked without its reference, so it moves no other booking on the ticket.
		tracked := slices.ContainsFunc(known.Bookings, func(existing Booking) bool {
			return ticketKey(existing) == "" && sameReservation(existing, booking)
		})
		exactOnly := foreign[key] || tracked || fillsEmptyHalf(known, booking)
		for knownIndex, existing := range known.Bookings {
			if ticketKey(existing) != key {
				continue
			}
			candidate := ticketPair{
				found: foundIndex, known: knownIndex, apart: apart(booking, existing),
				sameNumber: booking.FlightNumber != "" && booking.FlightNumber == existing.FlightNumber,
			}
			flown := existing.StartsAt.Before(now) && candidate.apart > flownRebooking
			if candidate.exact() || !exactOnly && !flown {
				candidates = append(candidates, candidate)
			}
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].sameNumber != candidates[j].sameNumber {
			return candidates[i].sameNumber
		}
		return candidates[i].apart < candidates[j].apart
	})
	pairs, taken := map[int]int{}, map[int]bool{}
	var moved []ticketPair
	for _, candidate := range candidates {
		if _, paired := pairs[candidate.found]; paired || taken[candidate.known] {
			continue
		}
		if !candidate.exact() {
			if anotherLeg(known, found, pairs, candidate) {
				continue
			}
			moved = append(moved, candidate)
		}
		pairs[candidate.found], taken[candidate.known] = candidate.known, true
	}
	// The nearest start can cross an outbound flight with its return when both moved. Both sides hold
	// the same keys, so sorting by key first keeps each pair on its reference.
	inOrder := func(a, b Booking) int {
		return cmp.Or(strings.Compare(ticketKey(a), ticketKey(b)), a.StartsAt.Compare(b.StartsAt))
	}
	var foundOrder, knownOrder []int
	for _, pair := range moved {
		foundOrder, knownOrder = append(foundOrder, pair.found), append(knownOrder, pair.known)
	}
	slices.SortStableFunc(foundOrder, func(a, b int) int { return inOrder(found[a], found[b]) })
	slices.SortStableFunc(knownOrder, func(a, b int) int { return inOrder(known.Bookings[a], known.Bookings[b]) })
	for index, position := range foundOrder {
		pairs[position] = knownOrder[index]
	}
	return pairs
}

// A connection's second leg, whose nearest known flight went to the first, must not replace a
// flight of another day.
func anotherLeg(known Trip, found []Booking, pairs map[int]int, candidate ticketPair) bool {
	if candidate.apart <= oneJourney {
		return false
	}
	leg := found[candidate.found]
	for foundIndex, knownIndex := range pairs {
		if ticketKey(found[foundIndex]) == ticketKey(leg) && apart(found[foundIndex], leg) < oneJourney && apart(known.Bookings[knownIndex], leg) < candidate.apart {
			return true
		}
	}
	return false
}

// A return found on its own must not replace a lone outbound flight. A start well outside the known
// trip means the trip itself moved, so it fills nothing.
func fillsEmptyHalf(known Trip, found Booking) bool {
	at := found.StartsAt
	if at.Before(known.StartsAt.Add(-oneJourney)) || at.After(known.EndsAt.Add(oneJourney)) {
		return false
	}
	middle := known.StartsAt.Add(known.EndsAt.Sub(known.StartsAt) / 2)
	for _, booking := range known.Bookings {
		if ticketKey(booking) == ticketKey(found) && (apart(booking, found) <= oneJourney || booking.StartsAt.After(middle) == at.After(middle)) {
			return false
		}
	}
	return true
}

func apart(a, b Booking) time.Duration { return a.StartsAt.Sub(b.StartsAt).Abs() }

// Another number at the same start is the same flight under a partner's code.
func rebooked(before, after Booking) bool {
	return before.FlightNumber != "" && after.FlightNumber != "" && before.FlightNumber != after.FlightNumber && !before.StartsAt.Equal(after.StartsAt)
}

// The model words a title anew on every scan, so the title does not count. Two flights can leave at
// one time under different numbers, so pairTickets alone decides on those.
func sameReservation(a, b Booking) bool {
	if a.Kind != b.Kind || a.Kind == KindFlight || !a.StartsAt.Equal(b.StartsAt) {
		return false
	}
	first, second := fingerprint(SourceMail, a), fingerprint(SourceMail, b)
	// Nobody takes two trains at once, so a train tracked without its reference is still the same one.
	if a.Kind == KindTrain && (first == "" || second == "") {
		return true
	}
	return first != "" && first == second
}

// Empty for anything but a flight or a train with a reference. It stands in for the fingerprint,
// which only one booking on a reference keeps.
func ticketKey(booking Booking) string {
	if booking.Kind != KindFlight && booking.Kind != KindTrain || booking.Reference == "" {
		return ""
	}
	return fingerprint(SourceMail, booking)
}

// A weaker find must never replace a check-in time from a stronger source.
func sourceRank(source string) int {
	switch source {
	case CheckInStated:
		return 3
	case CheckInLookedUp:
		return 2
	}
	return 1
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// A non-zero expectedUpdatedAt must be the trip's last update time, so a change proposed earlier
// cannot overwrite a later one. Bookings that keep their ID keep their reminder.
func (s *Service) Update(ctx context.Context, principalID, id string, expectedUpdatedAt time.Time, draft Draft) (result Result, err error) {
	defer s.announce(ctx, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return rejectedWith(unknownTrip), nil
	}
	if existing.Status != StatusSuggested && existing.Status != StatusPlanned {
		return rejectedWith(cannotChange, existing.Status), nil
	}
	if stale(existing, expectedUpdatedAt) {
		return rejectedWith(staleTrip), nil
	}
	draft.Source = existing.Source
	normalized, text := normalizeDraft(draft, existing.Bookings, true)
	if text != "" {
		return rejected(text), nil
	}
	if err := s.resolveFingerprints(ctx, principalID, id, normalized.Bookings, existing.Bookings); err != nil {
		return Result{}, err
	}
	next := existing
	next.Title, next.Destination, next.StartsAt, next.EndsAt, next.Zone = normalized.Title, normalized.Destination, normalized.StartsAt, normalized.EndsAt, normalized.Zone
	next.Bookings = normalized.Bookings
	return s.commit(ctx, existing, next)
}

// A trip that has already started is left owing its end notice.
func (s *Service) Cancel(ctx context.Context, principalID, id string, expectedUpdatedAt time.Time) (result Result, err error) {
	defer s.announce(ctx, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil {
		return Result{}, err
	}
	switch {
	case !found:
		return rejectedWith(unknownTrip), nil
	case stale(existing, expectedUpdatedAt):
		return rejectedWith(staleTrip), nil
	case existing.Status == StatusSuggested:
		return s.setStatus(ctx, existing, StatusDismissed)
	case existing.Status != StatusPlanned:
		return rejectedWith(alreadyThatStatus, existing.Status), nil
	}
	return s.setStatus(ctx, existing, StatusCancelled)
}

func (s *Service) EndNow(ctx context.Context, principalID, id string, expectedUpdatedAt time.Time) (result Result, err error) {
	defer s.announce(ctx, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil {
		return Result{}, err
	}
	now := s.now()
	switch {
	case !found:
		return rejectedWith(unknownTrip), nil
	case stale(existing, expectedUpdatedAt):
		return rejectedWith(staleTrip), nil
	case !existing.Active(now):
		return rejectedWith(notUnderWay), nil
	}
	next := existing
	next.EndsAt = now
	return s.commit(ctx, existing, next)
}

func (s *Service) Track(ctx context.Context, principalID, id string) (result Result, err error) {
	defer s.announce(ctx, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil {
		return Result{}, err
	}
	switch {
	case !found:
		return rejectedWith(unknownTrip), nil
	case existing.Status != StatusSuggested:
		return rejectedWith(notSuggested, existing.Status), nil
	}
	if text, err := s.checkCap(ctx, principalID); err != nil || text != "" {
		return rejected(text), err
	}
	return s.setStatus(ctx, existing, StatusPlanned)
}

// A dismissed trip is never offered again.
func (s *Service) Dismiss(ctx context.Context, principalID, id string) (result Result, err error) {
	defer s.announce(ctx, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil {
		return Result{}, err
	}
	switch {
	case !found:
		return rejectedWith(unknownTrip), nil
	case existing.Status != StatusSuggested:
		return rejectedWith(notSuggested, existing.Status), nil
	}
	return s.setStatus(ctx, existing, StatusDismissed)
}

func (s *Service) Trips(ctx context.Context, principalID string) ([]Trip, error) {
	now := s.now()
	var trips []Trip
	for _, status := range []string{StatusSuggested, StatusPlanned} {
		listed, err := s.repository.ListTrips(ctx, principalID, status)
		if err != nil {
			return nil, err
		}
		for _, trip := range listed {
			if trip.EndsAt.After(now) {
				trips = append(trips, trip)
			}
		}
	}
	sort.SliceStable(trips, func(i, j int) bool { return trips[i].StartsAt.Before(trips[j].StartsAt) })
	return trips, nil
}

func (s *Service) Trip(ctx context.Context, principalID, id string) (Trip, bool, error) {
	return NewReader(s.repository, s.now).Trip(ctx, principalID, id)
}

func (s *Service) Traveling(ctx context.Context, principalID string, at time.Time) (bool, error) {
	return NewTravel(s.repository).Traveling(ctx, principalID, at)
}

// The trips come without bookings.
func (s *Service) ActiveTrips(ctx context.Context, principalID string, at time.Time) ([]Trip, error) {
	return s.repository.ListActiveTrips(ctx, principalID, at)
}

func (s *Service) TurnLine(ctx context.Context, principalID string) (string, error) {
	return NewReader(s.repository, s.now).TurnLine(ctx, principalID)
}

// A cancelled trip that had started still owes its end notice.
func (s *Service) DueNotices(ctx context.Context, now time.Time) ([]Notice, error) {
	candidates, err := s.repository.ListNoticeTrips(ctx, now)
	if err != nil {
		return nil, err
	}
	var notices []Notice
	for _, trip := range candidates {
		switch {
		case trip.StartedNotifiedAt.IsZero():
			if trip.Active(now) {
				notices = append(notices, Notice{Trip: trip, Kind: NoticeStart})
			}
		case trip.EndedNotifiedAt.IsZero():
			if trip.Status == StatusCancelled || !now.Before(trip.EndsAt) {
				notices = append(notices, Notice{Trip: trip, Kind: NoticeEnd})
			}
		}
	}
	return notices, nil
}

// False means the start notice was already marked sent.
func (s *Service) MarkStarted(ctx context.Context, principalID, id string, at time.Time) (bool, error) {
	return s.repository.MarkTripStarted(ctx, principalID, id, at)
}

// False means the end notice was already marked sent.
func (s *Service) MarkEnded(ctx context.Context, principalID, id string, at time.Time) (bool, error) {
	marked, err := s.repository.MarkTripEnded(ctx, principalID, id, at)
	if err != nil || !marked {
		return marked, err
	}
	if ended, found, err := s.repository.LoadTrip(ctx, principalID, id); err == nil && found {
		s.changed(ctx, ended)
	}
	return true, nil
}

func (s *Service) Prune(ctx context.Context, now time.Time) error {
	pruned, err := s.repository.PruneTrips(ctx, now.Add(-pruneAfter))
	if err != nil {
		return err
	}
	if pruned > 0 {
		s.logger.InfoContext(ctx, "trip.pruned", "count", pruned)
	}
	return nil
}

func (s *Service) checkCap(ctx context.Context, principalID string) (string, error) {
	count, err := s.countUnfinished(ctx, principalID, StatusPlanned)
	if err != nil {
		return "", err
	}
	if count >= MaximumUnfinished {
		return fmt.Sprintf("There are already %d unfinished trips. Cancel one first.", MaximumUnfinished), nil
	}
	return "", nil
}

// A flood of finds must not crowd out the trips the user plans.
func (s *Service) checkSuggestedCap(ctx context.Context, principalID string) (string, error) {
	count, err := s.countUnfinished(ctx, principalID, StatusSuggested)
	if err != nil {
		return "", err
	}
	if count >= MaximumSuggested {
		return fmt.Sprintf("There are already %d suggested trips waiting for an answer.", MaximumSuggested), nil
	}
	return "", nil
}

func (s *Service) countUnfinished(ctx context.Context, principalID, status string) (int, error) {
	listed, err := s.repository.ListTrips(ctx, principalID, status)
	if err != nil {
		return 0, err
	}
	now, count := s.now(), 0
	for _, trip := range listed {
		if trip.EndsAt.After(now) {
			count++
		}
	}
	return count, nil
}

// For a find whose card could not be sent, so the next scan finds it as new.
func (s *Service) Forget(ctx context.Context, principalID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, found, err := s.repository.LoadTrip(ctx, principalID, id)
	if err != nil || !found || existing.Status != StatusSuggested {
		return err
	}
	return s.repository.DeleteTrip(ctx, principalID, id)
}

func (s *Service) create(ctx context.Context, principalID string, draft Draft, status string) (Result, error) {
	id, err := newID()
	if err != nil {
		return Result{}, err
	}
	if err := s.resolveFingerprints(ctx, principalID, id, draft.Bookings, nil); err != nil {
		return Result{}, err
	}
	now := s.now()
	trip := Trip{
		ID: id, PrincipalID: principalID, Title: draft.Title, Destination: draft.Destination,
		StartsAt: draft.StartsAt, EndsAt: draft.EndsAt, Zone: draft.Zone,
		Status: status, Source: draft.Source, CreatedAt: now, UpdatedAt: now,
	}
	if trip.Bookings, err = withIDs(draft.Bookings); err != nil {
		return Result{}, err
	}
	if err := s.repository.AddTrip(ctx, trip); err != nil {
		return Result{}, err
	}
	s.logger.InfoContext(ctx, "trip.added", "principal_id", principalID, "trip_id", id, "status", status, "source", draft.Source)
	unset, err := s.sync(ctx, nil, trip)
	return Result{Trip: trip, Unset: unset, written: true}, err
}

func (s *Service) commit(ctx context.Context, existing, next Trip) (Result, error) {
	now := s.now()
	next.UpdatedAt = now
	var err error
	if next.Bookings, err = withIDs(next.Bookings); err != nil {
		return Result{}, err
	}
	if _, err := s.repository.UpdateTrip(ctx, next); err != nil {
		return Result{}, err
	}
	postponed := !existing.StartedNotifiedAt.IsZero() && next.StartsAt.After(now)
	extended := !existing.EndedNotifiedAt.IsZero() && next.EndsAt.After(now)
	if postponed || extended {
		if err := s.repository.ResetTripNotices(ctx, next.PrincipalID, next.ID, postponed, postponed || extended); err != nil {
			return Result{}, err
		}
		if postponed {
			next.StartedNotifiedAt = time.Time{}
		}
		next.EndedNotifiedAt = time.Time{}
	}
	s.logger.InfoContext(ctx, "trip.updated", "principal_id", next.PrincipalID, "trip_id", next.ID, "status", next.Status)
	unset, err := s.sync(ctx, &existing, next)
	return Result{Trip: next, Unset: unset, written: true}, err
}

func (s *Service) setStatus(ctx context.Context, existing Trip, status string) (Result, error) {
	next := existing
	next.Status = status
	return s.commit(ctx, existing, next)
}

// A fingerprint can identify only one booking, so one already held by another booking is cleared.
func (s *Service) resolveFingerprints(ctx context.Context, principalID, tripID string, bookings, existing []Booking) error {
	known := make(map[string]Booking, len(existing))
	for _, booking := range existing {
		known[booking.ID] = booking
	}
	for index, booking := range bookings {
		if old, found := known[booking.ID]; found && old.Kind == booking.Kind && old.Reference == booking.Reference {
			bookings[index].Fingerprint = old.Fingerprint
		}
	}
	dedupeFingerprints(bookings)
	var fingerprints []string
	for _, booking := range bookings {
		if booking.Fingerprint != "" {
			fingerprints = append(fingerprints, booking.Fingerprint)
		}
	}
	owners, err := s.repository.FindTripsByFingerprints(ctx, principalID, fingerprints)
	if err != nil {
		return err
	}
	taken := map[string]bool{}
	for _, owner := range owners {
		if owner.ID == tripID {
			continue
		}
		for _, booking := range owner.Bookings {
			taken[booking.Fingerprint] = true
		}
	}
	for index, booking := range bookings {
		if taken[booking.Fingerprint] {
			bookings[index].Fingerprint = ""
		}
	}
	return nil
}

// A round trip on one reservation shares a reference.
func dedupeFingerprints(bookings []Booking) {
	seen := map[string]bool{}
	for index, booking := range bookings {
		if booking.Fingerprint == "" {
			continue
		}
		if seen[booking.Fingerprint] {
			bookings[index].Fingerprint = ""
		}
		seen[booking.Fingerprint] = true
	}
}

// The trip is already saved, so a failure leaves it recorded and the next write syncs again.
func (s *Service) sync(ctx context.Context, previous *Trip, next Trip) ([]Unset, error) {
	keep := make(map[string]bool, len(next.Bookings))
	for _, booking := range next.Bookings {
		keep[booking.ID] = true
	}
	if previous != nil {
		for _, booking := range previous.Bookings {
			if keep[booking.ID] {
				continue
			}
			if err := s.reminders.RemoveReminder(ctx, next.PrincipalID, ReminderID(next.ID, booking.ID)); err != nil {
				return nil, err
			}
		}
	}
	now := s.now()
	was := map[string]time.Time{}
	if previous != nil {
		for _, booking := range previous.Bookings {
			was[booking.ID] = booking.CheckInAt.Truncate(time.Minute)
		}
	}
	var unset []Unset
	for _, booking := range next.Bookings {
		id := ReminderID(next.ID, booking.ID)
		// Reminders are set to the minute, so a check-in later in the current minute is past.
		at := booking.CheckInAt.Truncate(time.Minute)
		reason := ""
		switch {
		case next.Status != StatusPlanned || booking.CheckInAt.IsZero():
		case !at.After(now):
			reason = UnsetPast
		case !at.Before(next.EndsAt):
			reason = UnsetAfterEnd
		case at.Sub(now) > reminderHorizon:
			reason = UnsetFar
		default:
			err := s.reminders.SetReminder(ctx, next.PrincipalID, id, at, next.Zone, reminderText(booking), thread.TripDestination(next.ID))
			switch {
			case errors.Is(err, schedule.ErrTooManyJobs):
				reason = UnsetCap
			case errors.Is(err, ErrReminderRefused):
				reason = UnsetInvalid
			case err != nil:
				return unset, fmt.Errorf("set check-in reminder: %w", err)
			default:
				continue
			}
		}
		if reason != "" {
			unset = append(unset, Unset{BookingID: booking.ID, Title: booking.Title, Reason: reason})
		}
		// A reminder for a check-in that has just opened may be about to fire, so it is left to.
		pending := reason == UnsetPast && was[booking.ID].Equal(at)
		if reason != UnsetCap && !pending {
			if err := s.reminders.RemoveReminder(ctx, next.PrincipalID, id); err != nil {
				return unset, err
			}
		}
	}
	return unset, nil
}

func reminderText(booking Booking) string {
	text := "Check-in opens: " + booking.Title
	if booking.Reference != "" {
		text += " (" + booking.Reference + ")"
	}
	return text
}

func normalizeDraft(draft Draft, existing []Booking, keepIDs bool) (Draft, string) {
	var text string
	if draft.Title, text = cleanText("title", draft.Title, MaximumTitleRunes, true); text != "" {
		return Draft{}, text
	}
	if draft.Destination, text = cleanText("destination", draft.Destination, MaximumTitleRunes, true); text != "" {
		return Draft{}, text
	}
	if draft.StartsAt.IsZero() || draft.EndsAt.IsZero() || !draft.EndsAt.After(draft.StartsAt) {
		return Draft{}, "The trip must start before it ends."
	}
	switch draft.Source {
	case SourceChat, SourceMail, SourceCalendar:
	default:
		return Draft{}, "The source must be chat, mail, or calendar."
	}
	draft.Zone = strings.TrimSpace(draft.Zone)
	if _, err := schedule.LoadZone(draft.Zone); err != nil {
		return Draft{}, "The time zone must be an IANA name such as Europe/Lisbon."
	}
	if len(draft.Bookings) > MaximumBookings {
		return Draft{}, fmt.Sprintf("A trip holds at most %d bookings.", MaximumBookings)
	}
	known := make(map[string]bool, len(existing))
	for _, booking := range existing {
		known[booking.ID] = true
	}
	seen := make(map[string]bool, len(draft.Bookings))
	bookings := make([]Booking, 0, len(draft.Bookings))
	for _, booking := range draft.Bookings {
		if !keepIDs {
			booking.ID = ""
		} else if booking.ID != "" && (!known[booking.ID] || seen[booking.ID]) {
			return Draft{}, "A booking id is unknown or repeated. Use trip_list to find the ids."
		}
		seen[booking.ID] = true
		switch booking.Kind {
		case KindFlight, KindHotel, KindTrain, KindCar, KindOther:
		default:
			return Draft{}, "A booking kind must be flight, hotel, train, car, or other."
		}
		if booking.Title, text = cleanText("booking title", booking.Title, MaximumTitleRunes, true); text != "" {
			return Draft{}, text
		}
		if booking.Reference, text = cleanText("booking reference", booking.Reference, MaximumReferenceRunes, false); text != "" {
			return Draft{}, text
		}
		if booking.FlightNumber, text = checkFlightNumber(booking); text != "" {
			return Draft{}, text
		}
		if booking.StartsAt.IsZero() {
			return Draft{}, "A booking needs the time it starts."
		}
		switch booking.CheckInSource {
		case CheckInStated, CheckInLookedUp, CheckInDefault:
			if booking.CheckInAt.IsZero() {
				return Draft{}, "A check-in source needs a check-in time."
			}
		case "":
			if !booking.CheckInAt.IsZero() {
				return Draft{}, "A check-in time needs its source: stated, looked_up, or default."
			}
		default:
			return Draft{}, "A check-in source must be stated, looked_up, or default."
		}
		booking.SourceKey = strings.TrimSpace(booking.SourceKey)
		booking.Fingerprint = fingerprint(draft.Source, booking)
		booking.SourceKey = ""
		bookings = append(bookings, booking)
	}
	draft.Bookings = bookings
	return draft, ""
}

func checkFlightNumber(booking Booking) (string, string) {
	if strings.TrimSpace(booking.FlightNumber) == "" {
		return "", ""
	}
	if booking.Kind != KindFlight {
		return "", "Only a flight booking has a flight number."
	}
	number, ok := flightnumber.Normalize(booking.FlightNumber)
	if !ok {
		return "", "A flight number is an airline code and a number, such as EX123 or Z0 4567."
	}
	return number, ""
}

func plain(value string) string {
	value = strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r):
			return ' '
		}
		return r
	}, value)
	return strings.Join(strings.Fields(value), " ")
}

func WithoutAddresses(text string) string {
	var kept []string
	for _, word := range strings.Fields(plain(text)) {
		lower := dotLike.Replace(strings.ToLower(word))
		if domainPattern.MatchString(lower) || strings.Contains(lower, "://") || strings.Contains(lower, "www.") {
			continue
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, " ")
}

var domainPattern = regexp.MustCompile(`[\p{L}\p{N}-]+\.\p{L}{2,}`)

var dotLike = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".")

func cleanText(field, value string, limit int, required bool) (string, string) {
	if !utf8.ValidString(value) {
		return "", field + " must be valid UTF-8."
	}
	value = plain(value)
	lower := strings.ToLower(value)
	switch {
	case required && value == "":
		return "", field + " must not be empty."
	case utf8.RuneCountInString(value) > limit:
		return "", fmt.Sprintf("%s is %d characters; it holds at most %d.", field, utf8.RuneCountInString(value), limit)
	case strings.Contains(lower, "http://"), strings.Contains(lower, "https://"), strings.Contains(lower, "www."),
		domainPattern.MatchString(dotLike.Replace(lower)):
		return "", field + " must not contain a link or web address."
	}
	return value, ""
}

func fingerprint(source string, booking Booking) string {
	if source == SourceCalendar && booking.SourceKey != "" {
		sum := sha256.Sum256([]byte("calendar\x00" + booking.SourceKey))
		return hex.EncodeToString(sum[:])
	}
	var reference strings.Builder
	for _, r := range strings.ToUpper(booking.Reference) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			reference.WriteRune(r)
		}
	}
	if reference.Len() == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte("booking\x00" + booking.Kind + "\x00" + reference.String()))
	return hex.EncodeToString(sum[:])
}

func bookingSignature(bookings []Booking) string {
	lines := make([]string, 0, len(bookings))
	for _, booking := range bookings {
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s|%s|%d|%d|%s", booking.ID, booking.Kind, booking.Title, booking.Reference, booking.FlightNumber,
			booking.StartsAt.Unix(), booking.CheckInAt.Unix(), booking.CheckInSource))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func withIDs(bookings []Booking) ([]Booking, error) {
	assigned := make([]Booking, len(bookings))
	used := make(map[string]bool, len(bookings))
	for _, booking := range bookings {
		if booking.ID != "" {
			used[booking.ID] = true
		}
	}
	for index, booking := range bookings {
		for booking.ID == "" {
			id, err := newID()
			if err != nil {
				return nil, err
			}
			if !used[id] {
				booking.ID, used[id] = id, true
			}
		}
		assigned[index] = booking
	}
	return assigned, nil
}

func newID() (string, error) {
	var value [4]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate trip identifier: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}
