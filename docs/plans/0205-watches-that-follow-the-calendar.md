# 0205 — Watches that run only on days with a calendar event

Status: `done`

## Context

A departure watch runs on fixed weekdays. A user watches a bus and a train they take to a weekly
training. The training paused and its events left the calendar, but the watches kept checking and
alerted about departures nobody meant to take. They know nothing of the calendar, and the user has to
pause and resume them by hand.

## Goal

- A watch can be limited to days that have a calendar event with given words in its title.
- On a day without one the watch is silent and makes no transit request. When the events return, it
  works again by itself.
- A calendar that cannot be read never hides a cancellation.

## Decisions

- **One optional field, `calendar_title`.** It is matched as the `calendar_match` anchor matches: the
  event's title contains it, whatever the case, in any selected calendar of the user's connected
  accounts. It takes 2 to 80 characters and lives in the watch's JSON definition, so there is no
  migration.
- **It adds to the days, it does not replace them.** The watch runs on its weekdays or date, and only
  if that day has a match.
- **An event counts on the local day it starts,** in the watch's zone; an all-day event counts on each
  of its days. A cancelled event or one the user declined does not count. The event's time is not
  compared with the departure.
- **Every kind takes it except `place`,** which runs on location updates and not in the check loop. A
  job's condition does not take it either, since `calendar_match` covers that.
- **Code reads the calendar, never a model.** The check loop reads a day's events once per user, only
  when a watch with the field is due, and keeps the answer in memory for five minutes. An event
  removed during the window therefore silences the watch within five minutes. Titles are neither
  stored nor logged.
- **When the calendar cannot be read,** the last answer for that day is used. Without one the watch
  checks as usual, and an alert says that the calendar could not be read. A failed read is tried again
  after two minutes.
- **Setting it up needs a readable calendar,** read at that moment, otherwise the tool says so. A day with no match is no
  reason to refuse, since the events may be paused.
- **`watch_update` adds or changes it,** and `any_calendar_day` removes it, since models send empty
  strings for fields they mean to leave alone.
- **It is shown** in the confirmation, `watch_list`, `/jobs`, and the watches section of the prompt.
  The guidance tells the model to offer it when a trip watched every week serves an event, and to take
  the words from the event itself.
- **An alert already sent gets no "back to normal"** when the event is removed.

## Approach

1. The field in `Spec`: validation, description in both languages, tool arguments, and guidance.
2. A `Calendar` interface in `internal/watch` and the gate in `check`, after the due test and beside
   the travel pause.
3. The adapter in wiring over `calendar.EventsBetween`, whose events gain `Declined`.
4. Tests, `README.md`, and `docs/architecture.md`.
5. After the deploy, set the field on the two watches through the bot.

## Files affected

- `internal/watch/watch.go`, `internal/watch/service.go`, `internal/watch/tools.go`,
  `internal/watch/condition.go`, a new `internal/watch/calendar.go`
- `internal/connectors/calendar/between.go`
- `internal/wiring/wiring.go`, a new `internal/wiring/watchcalendar.go`
- The integration tests beside them, `README.md`, `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Integration tests on a real SQLite database, with the calendar and transit services faked at their
  HTTP boundaries:
  - a cancelled departure alerts on a day with a matching event and not on one without, where no
    transit request is made;
  - removing the event during the window silences the watch, and adding one starts it;
  - a declined, a cancelled, and the previous evening's event do not count, and an all-day one does;
  - an unreadable calendar alerts and says so, and after a good read the last answer holds;
  - a watch without the field never reads the calendar;
  - an update adds, keeps, and removes the field, and Undo restores it.
- Live, by the operator: the two watches stay silent on the next watched day without an event.

## Risks and open questions

- A renamed event no longer matches, and the watch goes silent without a word. The words are shown
  with the watch, and a short title fragment makes this unlikely.
- If the release is not deployed before the next watched day, the watches are paused by hand.
