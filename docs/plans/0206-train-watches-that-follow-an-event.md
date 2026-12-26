# 0206 — Train watches that follow a calendar event's time

Status: `done`

## Context

Since plan 0205 a watch can run only on days with a calendar event, but it still watches one fixed
departure. A user takes a train to a weekly training that starts at a different hour on different
days, and whose hour changes with the season. Each change means editing the watch, and until then it
reports on a train nobody takes. A scheduled job can already follow the event, but it reports once
and says nothing about a cancellation after that.

## Goal

- A train watch can be told to arrive a number of minutes before a calendar event. Each day it finds
  the train itself and alerts on a cancellation, a delay, or a platform change.
- When the event moves, the watch moves to the right train without being edited.
- A cancelled train is never quietly replaced by another one.

## Decisions

- **One new field, `arrive_minutes_before` (1 to 180),** for train departure watches with a
  `calendar_title`. It replaces `departure`, and giving `departure` in an update goes back to a
  fixed train. It counts from the arrival at the destination station to the start of the event, so
  the walk from the station is part of it. Buses are left out, since the bus service plans no
  journeys.
- **The train is the last one to leave that is planned to arrive in time.** Planned times decide,
  and cancelled trains count, so a train that is already cancelled is chosen and reported. One the
  planner has dropped is looked for on the station's departure board: it counts when it serves the
  destination or the first change of the last planned trip and would be in time if the journey took
  as long.
- **The choice is stored for the day.** It is made once, at the first check from eight hours before
  the event, and kept in the watch's state. A cancelled train that leaves the journey planner's
  answer is therefore still the one checked. A new choice is made only when the event's start or the
  watch itself changes; an alert already sent for the old train is not repeated or called off.
- **Checks run from `minutes_before` the train's planned departure until it leaves,** 90 minutes by
  default and at most four hours, every five minutes and every two in the last thirty, as now.
- **A cancellation names what still runs:** the nearest earlier and later trains that are not
  cancelled, each with its arrival, and whether it is still in time.
- **The event is the first timed one of the day that matches and has not started.** An all-day event
  gives no time and is skipped. The calendar is read every fifteen minutes, and every five from
  shortly before the checks start.
- **When the calendar cannot be read,** a train already chosen is still watched. With none chosen,
  the usual notice after three failed checks says that no train could be chosen. Such a failure
  counts only from 08:00, and a failed journey search only from an hour plus `minutes_before` ahead
  of the arrival wanted, so neither wakes the user at night.
- **The chosen train is visible:** `watch_list` and `/jobs` show today's train, so a job that
  reports on the same journey can name the same one.

## Approach

1. A journey query in `internal/transit` that returns planned trains by arrival time, cancelled ones
   included, and its implementation in the NS connector.
2. The field in `Spec`: validation, description in both languages, tool arguments, and guidance.
3. `Calendar` returns the events' start times along with their titles.
4. A migration that adds the chosen departure and the event's start to `watch_states`.
5. The choice in the check loop, before the window is tested, and the nearby trains in the alert.
6. Tests, `README.md`, and `docs/architecture.md`.
7. After the deploy, change the existing watch through the bot.

## Files affected

- `internal/transit/services.go`, `internal/connectors/ns`
- `internal/watch/{watch,service,tools,departure,calendar,undo}.go`
- `internal/store/sqlite/watches.go` and a new migration
- `internal/wiring/watchcalendar.go`
- The integration tests beside them, `README.md`, `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Integration tests on a real SQLite database, with the calendar and transit services faked at their
  HTTP boundaries:
  - two days with events at different hours watch two different trains;
  - a chosen train that is cancelled and then missing from the planner still alerts, also after a
    restart;
  - a train cancelled before the choice is chosen and reported, with the nearby trains;
  - moving the event chooses again, and removing it silences the watch;
  - an unreadable calendar keeps the chosen train, and with none chosen gives one notice;
  - a watch with a fixed departure behaves as before, and Undo restores either form.
- Live, by the operator: on the next day with an event, `watch_list` names the expected train.

## Risks and open questions

- The timetable may change between the choice and the departure. The chosen train is then reported as
  no longer in the timetable, with the nearby trains.
- With the largest settings and a journey of over an hour, checks start only once the train is
  chosen, eight hours before the event.
- An event just after midnight is not served by a train that leaves the evening before, since a watch
  works within one day.
- The watch looks only at the train, not at the walk to the station; a route watch still needs fixed
  departures.
