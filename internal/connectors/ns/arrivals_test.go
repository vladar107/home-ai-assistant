package ns_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/connectors/ns"
	"github.com/vladar107/home-ai-assistant/internal/transit"
)

type ride struct {
	from, to, leaves, arrives string
	walk, cancelled           bool
	late                      int
}

type boardRow struct {
	leaves, direction string
	stops             []string
	runs              bool
}

func onFixtureDay(t *testing.T, clock string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04 -0700", "2026-10-05 "+clock+" +0200")
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func encoded(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const nsLayout = "2006-01-02T15:04:05-0700"

func plannedTrips(t *testing.T, trips ...[]ride) []byte {
	t.Helper()
	codes := map[string]string{"Amersfoort Schothorst": "AMFS", "Amersfoort Centraal": "AMF", "Utrecht Centraal": "UT"}
	items := []any{}
	for _, rides := range trips {
		status, legs := "NORMAL", []any{}
		for _, item := range rides {
			if item.cancelled {
				status = "CANCELLED"
			}
			kind, name := "PUBLIC_TRANSIT", "SPR "+strings.ReplaceAll(item.leaves, ":", "")
			if item.walk {
				kind, name = "WALK", ""
			}
			stop := func(station, clock string) map[string]any {
				planned := onFixtureDay(t, clock)
				return map[string]any{"name": station, "stationCode": codes[station], "plannedDateTime": planned.Format(nsLayout),
					"actualDateTime": planned.Add(time.Duration(item.late) * time.Minute).Format(nsLayout)}
			}
			legs = append(legs, map[string]any{"name": name, "travelType": kind, "cancelled": item.cancelled, "origin": stop(item.from, item.leaves), "destination": stop(item.to, item.arrives)})
		}
		items = append(items, map[string]any{"status": status, "legs": legs})
	}
	return encoded(t, map[string]any{"trips": items})
}

func departureBoard(t *testing.T, rows ...boardRow) []byte {
	t.Helper()
	items := []any{}
	for _, row := range rows {
		stops := []any{}
		for _, stop := range row.stops {
			stops = append(stops, map[string]any{"mediumName": stop})
		}
		items = append(items, map[string]any{"name": "NS 1", "direction": row.direction, "cancelled": !row.runs,
			"plannedDateTime": onFixtureDay(t, row.leaves).Format(nsLayout), "routeStations": stops})
	}
	return encoded(t, map[string]any{"payload": map[string]any{"departures": items}})
}

func direct(leaves, arrives string) []ride {
	return []ride{{from: "Amersfoort Schothorst", to: "Utrecht Centraal", leaves: leaves, arrives: arrives}}
}

func (f *fixture) arrivingBy(clock string) string {
	f.t.Helper()
	found, err := f.service.ArrivingBy(f.t.Context(), "alice", transit.ArrivalQuery{From: "AMFS", To: "Utrecht", By: onFixtureDay(f.t, clock)})
	if err != nil {
		f.t.Fatal(err)
	}
	var parts []string
	for _, departure := range found {
		if departure.From != "Amersfoort Schothorst" || departure.To != "Utrecht Centraal" {
			f.t.Fatalf("departure = %+v", departure)
		}
		parts = append(parts, departure.Planned.In(time.FixedZone("CEST", 2*60*60)).Format("15:04")+" "+departure.StatusText())
	}
	return strings.Join(parts, ", ")
}

func TestArrivingByListsTheTripsPlannedToArriveInTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cancelled, late, slow := direct("08:12", "08:39"), direct("08:26", "08:53"), direct("08:05", "08:52")
	cancelled[0].cancelled, late[0].late = true, 20
	f.server.serve("v3/trips", plannedTrips(t, late, direct("08:34", "08:54"), slow, cancelled))
	f.server.serve("v2/departures", departureBoard(t))
	if got := f.arrivingBy("08:53"); got != "08:05 on time, 08:12 cancelled, 08:26 delayed +20 min" {
		t.Fatalf("trips = %s", got)
	}
	query := f.server.seen("v3/trips")[0]
	if query.Get("searchForArrival") != "true" || query.Get("dateTime") != "2026-10-05T08:53:00+02:00" {
		t.Fatalf("query = %v", query)
	}

	f.clock.advance(time.Minute)
	f.server.serve("v3/trips", plannedTrips(t, direct("08:34", "08:54")))
	if got := f.arrivingBy("08:53"); got != "" {
		t.Fatalf("trips = %s, want none that arrive too late", got)
	}
}

func TestArrivingByFindsCancelledTrainsThePlannerDropped(t *testing.T) {
	t.Parallel()
	changing := []ride{
		{from: "Amersfoort Schothorst", to: "Amersfoort Centraal", leaves: "08:04", arrives: "08:08"},
		{from: "Amersfoort Centraal", to: "Utrecht Centraal", leaves: "08:10", arrives: "08:24"},
	}
	walking := append([]ride{{from: "Example Square", to: "Amersfoort Schothorst", leaves: "08:00", arrives: "08:04", walk: true}}, changing...)
	for _, test := range []struct {
		name  string
		last  []ride
		board boardRow
		want  string
	}{
		{"to the destination", direct("08:04", "08:24"), boardRow{leaves: "08:20", direction: "Utrecht Centraal"}, "08:20"},
		{"in time to the minute", direct("08:04", "08:24"), boardRow{leaves: "08:40", direction: "Utrecht Centraal"}, "08:40"},
		{"a minute too late", direct("08:04", "08:24"), boardRow{leaves: "08:41", direction: "Utrecht Centraal"}, ""},
		{"through the destination", direct("08:04", "08:24"), boardRow{leaves: "08:20", direction: "Den Haag Centraal", stops: []string{"Utrecht Centraal"}}, "08:20"},
		{"elsewhere", direct("08:04", "08:24"), boardRow{leaves: "08:20", direction: "Zwolle"}, ""},
		{"to where a direct trip only starts", direct("08:04", "08:24"), boardRow{leaves: "08:20", direction: "Amersfoort Centraal"}, ""},
		{"not cancelled", direct("08:04", "08:24"), boardRow{leaves: "08:20", direction: "Utrecht Centraal", runs: true}, ""},
		{"before the last planned trip", direct("08:04", "08:24"), boardRow{leaves: "07:56", direction: "Utrecht Centraal"}, ""},
		{"to the first change", changing, boardRow{leaves: "08:20", direction: "Amersfoort Centraal"}, "08:20"},
		{"through the first change", changing, boardRow{leaves: "08:20", direction: "Zwolle", stops: []string{"Amersfoort Centraal"}}, "08:20"},
		{"to the first change after a walk", walking, boardRow{leaves: "08:20", direction: "Amersfoort Centraal"}, "08:20"},
		{"to the first change, too late", changing, boardRow{leaves: "08:41", direction: "Amersfoort Centraal"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.server.serve("v3/trips", plannedTrips(t, test.last))
			f.server.serve("v2/departures", departureBoard(t, test.board))
			want := "08:04 on time"
			if test.want != "" {
				want += ", " + test.want + " cancelled"
			}
			if got := f.arrivingBy("09:00"); got != want {
				t.Fatalf("trips = %s, want %s", got, want)
			}
		})
	}
}

func TestArrivingByKeepsThePlannedTripsWhenTheBoardFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.server.serve("v3/trips", plannedTrips(t, direct("08:04", "08:24"), direct("08:12", "08:39")))
	f.server.fail("v2/departures", http.StatusBadRequest, "{}")
	if got := f.arrivingBy("09:00"); got != "08:04 on time, 08:12 on time" {
		t.Fatalf("trips = %s", got)
	}
	if len(f.server.seen("v2/departures")) == 0 {
		t.Fatal("the departure board was not asked")
	}
}

func TestArrivingByRefusesWhatItCannotPlan(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	refusal := func(to, fragment string, unavailable, disabled bool) {
		t.Helper()
		_, err := f.service.ArrivingBy(t.Context(), "alice", transit.ArrivalQuery{From: "AMFS", To: to, By: onFixtureDay(t, "09:00")})
		var refused *transit.RefusalError
		if !errors.As(err, &refused) || !strings.Contains(refused.Text, fragment) || refused.Unavailable != unavailable || refused.Disabled != disabled {
			t.Fatalf("error = %+v, want a refusal containing %q", err, fragment)
		}
	}
	refusal("Atlantis", `No NS station matches to "Atlantis"`, false, false)
	f.server.serve("v3/trips", []byte("unreadable"))
	refusal("Utrecht", "", true, false)
	if err := f.switches.SetEnabled(t.Context(), "alice", ns.Switch, false); err != nil {
		t.Fatal(err)
	}
	refusal("Utrecht", ns.Switch.OffText(), true, true)
}
