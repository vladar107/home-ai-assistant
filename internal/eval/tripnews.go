package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vladar107/home-ai-assistant/internal/schedule"
	"github.com/vladar107/home-ai-assistant/internal/trip"
)

// tripSeed is one planned trip of the user's; times are in the case's zone.
type tripSeed struct {
	Title       string        `json:"title"`
	Destination string        `json:"destination"`
	Start       string        `json:"start"`
	End         string        `json:"end"`
	Bookings    []bookingSeed `json:"bookings,omitempty"`
}

type bookingSeed struct {
	Kind         string `json:"kind"`
	Title        string `json:"title"`
	Reference    string `json:"reference,omitempty"`
	FlightNumber string `json:"flight_number,omitempty"`
	Start        string `json:"start"`
}

var bookingKinds = []string{trip.KindFlight, trip.KindHotel, trip.KindTrain, trip.KindCar, trip.KindOther}

func validateTrips(raw json.RawMessage) error {
	var trips []tripSeed
	if err := decodeStrict(raw, &trips); err != nil {
		return err
	}
	if len(trips) == 0 {
		return errors.New("at least one trip is required")
	}
	for i, seed := range trips {
		if strings.TrimSpace(seed.Title) == "" || strings.TrimSpace(seed.Destination) == "" {
			return fmt.Errorf("trips[%d]: title and destination are required", i)
		}
		if err := validateTime(fmt.Sprintf("trips[%d].start", i), seed.Start); err != nil {
			return err
		}
		if err := validateTime(fmt.Sprintf("trips[%d].end", i), seed.End); err != nil {
			return err
		}
		if seed.End <= seed.Start {
			return fmt.Errorf("trips[%d]: end must be after start", i)
		}
		for j, booking := range seed.Bookings {
			if !slices.Contains(bookingKinds, booking.Kind) {
				return fmt.Errorf("trips[%d].bookings[%d].kind %q: want one of %s", i, j, booking.Kind, strings.Join(bookingKinds, ", "))
			}
			if strings.TrimSpace(booking.Title) == "" {
				return fmt.Errorf("trips[%d].bookings[%d]: title is required", i, j)
			}
			if err := validateTime(fmt.Sprintf("trips[%d].bookings[%d].start", i, j), booking.Start); err != nil {
				return err
			}
		}
	}
	return nil
}

// seedTrips stores the section's trips as planned, without the check-in reminders the trip service
// would add, and switches on the Trips job, without which no trip is checked for news. A trip under
// way counts as announced, so a check_trips step sends no start notice for it.
func (w *World) seedTrips(ctx context.Context) error {
	var trips []tripSeed
	has, err := w.section(SectionTrips, &trips)
	if err != nil || !has {
		return err
	}
	now := w.Clock.Now()
	for i, seed := range trips {
		start, err := w.parseLocal(seed.Start)
		if err != nil {
			return fmt.Errorf("trips[%d].start: %w", i, err)
		}
		end, err := w.parseLocal(seed.End)
		if err != nil {
			return fmt.Errorf("trips[%d].end: %w", i, err)
		}
		if !end.After(now) {
			return fmt.Errorf("trips[%d]: end %s is not after the case's clock", i, seed.End)
		}
		planned := trip.Trip{
			ID: seedID("trip", fmt.Sprint(i)), PrincipalID: PrincipalID, Title: seed.Title, Destination: seed.Destination,
			StartsAt: start, EndsAt: end, Zone: w.Case.Clock.Zone, Status: trip.StatusPlanned, Source: trip.SourceChat,
			CreatedAt: now, UpdatedAt: now,
		}
		if !start.After(now) {
			planned.StartedNotifiedAt = now
		}
		for j, booking := range seed.Bookings {
			starts, err := w.parseLocal(booking.Start)
			if err != nil {
				return fmt.Errorf("trips[%d].bookings[%d].start: %w", i, j, err)
			}
			planned.Bookings = append(planned.Bookings, trip.Booking{
				ID: seedID("booking", fmt.Sprint(i), fmt.Sprint(j)), Kind: booking.Kind, Title: booking.Title,
				Reference: booking.Reference, FlightNumber: booking.FlightNumber, StartsAt: starts,
			})
		}
		if err := w.Store.AddTrip(ctx, planned); err != nil {
			return fmt.Errorf("trips[%d]: %w", i, err)
		}
	}
	scheduler := w.Assembly.Scheduler
	prepared, err := scheduler.Prepare(PrincipalID, schedule.TripsName, schedule.TripScanType,
		schedule.Timing{Cron: schedule.TripsCron, Zone: w.Case.Clock.Zone}, trip.ScanConfig())
	if err != nil {
		return fmt.Errorf("trips: %w", err)
	}
	created, err := scheduler.Create(ctx, schedule.TripsJobID(PrincipalID), prepared)
	if err != nil || !created {
		return fmt.Errorf("trips: create the Trips job: created=%v: %w", created, err)
	}
	return nil
}

// TripNews is what the turn of a trip news check answered, before code decides what is sent.
type TripNews struct {
	// Unreadable marks an answer that is not the JSON the check asks for, which production drops.
	Unreadable bool            `json:"unreadable,omitempty"`
	Items      []TripNewsLabel `json:"items,omitempty"`
}

// TripNewsLabel is one item of the answer with the model's labels. Booking is its number in the
// trip's list, 0 for the trip as a whole.
type TripNewsLabel struct {
	Source    string `json:"source"`
	Reference string `json:"reference"`
	Booking   int    `json:"booking"`
	Kind      string `json:"kind"`
}

// checkTrips runs one cycle of the trip loop, which checks the trip that is due for news, and waits
// for the check.
func (w *World) checkTrips(ctx context.Context) error {
	w.Assembly.TripLoop.Cycle(ctx)
	w.Assembly.TripLoop.Wait()
	return ctx.Err()
}

// tripNews reads the labels from the step's first run, the check's own turn; a later run only
// rewrites the message into the user's language. The loop logs a failed check instead of returning
// it, so no run or a failed one is an error here, or the step would pass for a quiet one.
func tripNews(runs []RunRecord) (*TripNews, error) {
	if len(runs) == 0 {
		return nil, errors.New("no trip was checked: a check wants a trip that starts within three days or is under way, and a case clock between 08:00 and 21:00, and runs once per trip and case")
	}
	if runs[0].Err != nil {
		return nil, fmt.Errorf("the check's turn failed: %w", runs[0].Err)
	}
	// The check reads the turn's last message alone, not what the model wrote between tool calls.
	answer := runs[0].Result.Final
	if strings.TrimSpace(answer) == "" {
		return nil, errors.New("the check's turn ended without an answer")
	}
	labels, ok := trip.UpdateLabels(answer)
	if !ok {
		return &TripNews{Unreadable: true}, nil
	}
	news := &TripNews{}
	for _, label := range labels {
		news.Items = append(news.Items, TripNewsLabel(label))
	}
	return news, nil
}

// TripNewsExpect counts the items of a trip news check whose labels match every filter it sets;
// filters alone want at least one match.
type TripNewsExpect struct {
	Kind      string `json:"kind,omitempty"`
	Booking   *int   `json:"booking,omitempty"`
	Reference string `json:"reference,omitempty"`
	bounds
}

func (e TripNewsExpect) filtered() bool {
	return e.Kind != "" || e.Booking != nil || e.Reference != ""
}

func (e TripNewsExpect) matches(item TripNewsLabel) bool {
	return (e.Kind == "" || item.Kind == e.Kind) && (e.Booking == nil || item.Booking == *e.Booking) &&
		(e.Reference == "" || item.Reference == e.Reference)
}

func (e TripNewsExpect) validate() error {
	if !e.filtered() && !e.set() {
		return errors.New("want a filter (kind, booking, reference) or count, min or max")
	}
	if e.Kind != "" && !slices.Contains(trip.UpdateKinds, e.Kind) {
		return fmt.Errorf("kind %q: want one of %s", e.Kind, strings.Join(trip.UpdateKinds, ", "))
	}
	if e.Booking != nil && *e.Booking < 0 {
		return errors.New("booking: must not be negative")
	}
	return e.bounds.validate()
}

func (e TripNewsExpect) String() string {
	var parts []string
	if e.Kind != "" {
		parts = append(parts, "kind "+e.Kind)
	}
	if e.Booking != nil {
		parts = append(parts, fmt.Sprintf("booking %d", *e.Booking))
	}
	if e.Reference != "" {
		parts = append(parts, "reference "+e.Reference)
	}
	if len(parts) == 0 {
		return "item(s)"
	}
	return "item(s) with " + strings.Join(parts, ", ")
}

// checkTripNews fails an unreadable answer whatever the step expects, since nothing is sent for one
// and the step would look quiet.
func checkTripNews(expected []TripNewsExpect, news *TripNews, fail func(check, format string, args ...any)) {
	if news != nil && news.Unreadable {
		fail("trip_news", "the check's answer was not the JSON asked for")
		return
	}
	var items []TripNewsLabel
	if news != nil {
		items = news.Items
	}
	for i, want := range expected {
		n := 0
		for _, item := range items {
			if want.matches(item) {
				n++
			}
		}
		if err := want.verify(want.String(), n, want.filtered()); err != nil {
			fail("trip_news", "trip_news[%d]: %v; labels: %s", i, err, describeLabels(items))
		}
	}
}

func describeLabels(items []TripNewsLabel) string {
	if len(items) == 0 {
		return "none"
	}
	labels := make([]string, 0, len(items))
	for _, item := range items {
		labels = append(labels, fmt.Sprintf("%s booking %d (%s)", item.Kind, item.Booking, item.Reference))
	}
	return excerpt(strings.Join(labels, "; "))
}

// validateTripSteps refuses a check_trips step in a world where its check could not run, whose flight
// messages the same cycle would send beside the news, or whose web connector would let the check
// search the live web, which no case can seed.
func validateTripSteps(c *Case) error {
	for i, step := range c.Steps {
		if !step.CheckTrips {
			continue
		}
		for _, name := range []string{SectionTrips, SectionGmail} {
			if _, ok := c.World[name]; !ok {
				return fmt.Errorf("steps[%d]: check_trips needs the world section %s", i, name)
			}
		}
		for _, name := range []string{SectionFlights, SectionWeather, SectionPages} {
			if _, ok := c.World[name]; ok {
				return fmt.Errorf("steps[%d]: check_trips cannot be combined with the world section %s", i, name)
			}
		}
	}
	return nil
}
