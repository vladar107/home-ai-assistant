# 0195 — Trip news only when it changes the trip

Status: `done`

## Context

HAI-21 asks that a trip's tab get only news that changes the trip. Plan 0139 checks a planned trip
for news every eight hours in daytime, from three days before it starts until it ends. A model
turn reads mail and the web; code reads the calendar and compares it with the last list (plan
0146). A check that finds something sends one message to the trip's tab, at most five items.

On a recent trip, six items reached the tab besides the flight messages, and none was of use:

- web: crowding on rail routes the user was not taking;
- web: wind gusts, which the morning Heads-up already covers;
- web: general advice to arrive at the airport two hours early, two days before the flight;
- calendar: an online event on the return day moved by half an hour;
- calendar: an event the user had removed from their own calendar, reported as removed;
- mail: a rebooking a household member had forwarded, sent about an hour after the user had
  talked it through in chat.

The prompt asks for "important news" and names severe weather among its examples, and code sends
whatever valid item the turn returns. The calendar comparison reports every addition, move, and
removal within the trip's dates, whoever made it; Google already tells the user of changes others
make to events they are invited to.

Plan 0194 stopped flight messages from marking the next turn as external and left trip news to
this card. Today a trip news notice marks the user's next turn in any tab.

## Goal

- On the recent trip's items, nothing would have been sent.
- A cancellation, a rebooking, a new time, or a disruption of a booked service still reaches the
  trip's tab.
- Trip news marks only the next turn in the trip's own tab as external.

## Decisions

- **The turn labels each item, and code decides what is sent.** The reply gains three fields:
  - `booking`, the number of the booking the item affects, from the prompt's now numbered list,
    or 0 for the trip as a whole; a number or a numeric string is accepted, since the decoder is
    strict and models write either;
  - `kind`: `cancelled`, `changed` (a new time, venue, gate, platform, rule, or fee), `disrupted`
    (a strike, closure, or outage), or `other`;
  - `account`, the mailbox a mail item is in, as the Gmail tools show it.

  Code sends:
  - a web item only with a booking and a kind of `cancelled` or `disrupted`;
  - a mail item of kind `changed` or `disrupted` only with a booking, so a newsletter about a
    closure somewhere does not pass, and one of kind `cancelled` with or without one;
  - never an item of kind `other` or with no kind.

  A booking number past the trip's list, or a value that is neither a number nor a numeric
  string, counts as no booking rather than refusing the reply. Items stopped by these rules are counted as `filtered` in the `trip.updates.done` log line,
  apart from `dropped`, which stays the count of invalid items.
- **Mail the user already has is never news.** Code reads each mail item with `gmail.ReadMail`,
  by the reply's `account` and message ID; an account that is not one of the user's mailboxes, or
  a message that cannot be read, drops the item. It is dropped too when:
  - it is a forward: its subject starts with a forward prefix (`Fwd:`, `Fw:`, `WG:`, `TR:`,
    `RV:`, `Doorst:`, `Пересл:`, and the like, without case), or its text holds a
    forwarded-message block;
  - the user sent it: it carries the `SENT` label, which `Mail` gains, or its sender is the
    mailbox's own address.

  A forward means someone in the conversation already knew. The trip scan still reads such mail
  for bookings. Mail is read only for items that pass the label rules and were not sent before.
  A forward and mail the user sent count as `filtered`; mail that cannot be read or is in no
  mailbox of theirs counts as `dropped`. The prompt asks for the message's id and account as
  `gmail_search` shows them, since code now reads the message by both.
- **The calendar leaves the news check.** Google notifies the user of changes others make to
  their events, and the user makes their own; two of the six items were calendar noise. Code
  stops reading the calendar in the check:
  - the snapshot, the comparison, the "calendar changes" header, `UpdatesConfig.Calendar`, and
    the adapter's `CalendarEvents` go; a check runs only when mail or the web can be read;
  - `UpdateState` loses `CalendarSnapshot` and `Missing`, and the store stops reading and writing
    `calendar_snapshot` and `missing`. A migration empties both columns, so no copy of calendar
    titles stays behind, and keeps them, since rebuilding the table to drop two columns buys
    nothing;
  - calendar items already in `trip_updates_sent` stay, and the prompt still lists them as sent.
- **The prompt changes only as far as the labels need.** It numbers the bookings, asks for the
  three fields, drops severe weather from its examples, and adds weather and general travel
  advice to what it leaves out. The code rules carry the guarantees.
- **Trip news is a notice for the trip's tab.** `UpdateNotices` keeps each message for the tab the
  trip's messages go to, by `Destinations.TripTab`, and implements the lane-scoped `LaneNotice`
  that approvals already use. Wiring still wraps it in `OutsideNotice`, so the next turn in that
  tab is told of the news and marked external, and turns in other tabs are neither. Without tabs,
  the trip's messages go to the main view, and so does its notice; a tab that cannot be found
  keeps the notice for the main view too. Flight notices keep their per-principal scope.
- **One message per check stays the digest.** A check already sends its items together; with the
  filter most checks send nothing, and a daily digest would delay the rare item that matters.
- **Not in this plan:**
  - **A mail watch for booking mail,** Kaneo card HAI-23 ("Trip news: booking mail reaches the
    trip within minutes"). From the review: a per-trip trigger
    that makes the trip due, run in the check's goroutine slot and not the loop's cycle; Gmail
    `after:<epoch>` with a five-minute overlap, as `internal/parcel/mail.go` does; airline
    marketing mail that holds a booking reference would cost a model turn each; a rebooking
    should also ask for a Trips scan, so flight tracking follows the new flight; and whether a
    cancellation at night should sound.
  - **Eval support for the news check,** Kaneo card HAI-24 ("Eval support for the trip news
    check"): a `trips` world section and a step that runs the check, with mail cases for the
    labels.
  - Reading the user's chat into the check, and a tool to read sent trip news.

## Approach

1. Labels, the decoder, the code rules, the `filtered` count, and the prompt.
2. The mail read: `account` checked against the user's mailboxes, `Mail.Sent`, and the forward and
   sent-by-user rules.
3. The calendar out of the check, with the migration.
4. Lane-scoped trip news notices.
5. `README.md` and `docs/architecture.md` on what trip news holds.

## Implementation chunks

1. **Labels and rules.** Moderate (the prompt wording). No dependencies. Files:
   `internal/trip/updates.go`, `internal/trip/updates_integration_test.go`. Accepted when, with
   the fake checker:
   - a web item with no booking, or of kind `other`, is not sent, and one with a booking and
     `disrupted` is;
   - a mail item of kind `changed` with booking 0 is not sent, one with a booking is, and a
     `cancelled` one with booking 0 is;
   - `booking` given as `"2"` is read as 2;
   - a reply without the new fields sends nothing and counts as filtered;
   - the existing tests' replies carry the new fields.
2. **Mail read.** Simple. Depends on 1. Files: `internal/trip/updates.go`,
   `internal/connectors/gmail/mail.go`, `internal/wiring/trips.go`, `internal/wiring/wiring.go`,
   the update tests with a fake mail reader, and a `gmail` test for `Sent`. Accepted when a mail
   item is not sent when its subject has a forward prefix in any of the listed languages, its text
   has a forwarded-message block, it carries `SENT`, it comes from the mailbox's own address, its
   account is not the user's, or it cannot be read; and is sent otherwise.
3. **Calendar out.** Simple, mechanical. No dependencies. Files: `internal/trip/updates.go`,
   `internal/trip/trip.go`, `internal/store/sqlite/trips.go`, migration
   `082_trip_update_calendar_cleared.sql`, `internal/wiring/trips.go`, `internal/wiring/wiring.go`.
   Accepted when a calendar change between two checks sends nothing, a principal who can read only
   the calendar gets no check, and the migration empties both columns of an existing row. These
   tests go:
   - `TestTripUpdatesReportCalendarChanges`, `TestACalendarChangeLineSaysOnlyWhatChanged`;
   - `TestIncompleteOrFailedListsLeaveTheCalendarAlone`;
   - `TestASnapshotTakenTheOldWayGivesOnlyABaseline`;
   - `TestAnUnchangedCalendarReportsNothingAcrossTheTripsStart`, `TestACalendarOnlyCheckRunsNoTurn`;
   - `TestAllDayEventsAreComparedByDate`, `TestARestoredEventRemovedAgainIsReportedAgain`;
   - `TestACalendarChangeThatDidNotFitArrivesOnce`;
   - `TestChangingTheTripsDatesTakesANewCalendarBaseline`.

   `TestAFailedTurnStillComparesTheCalendar` becomes a failed turn that sends nothing. Through the
   whole wiring, `TestAnUnchangedCalendarReportsNothingAcrossATripsStartInAnotherZone` and
   `TestATripsOldCalendarSnapshotGivesABaseline` give way to a test that a calendar change sends
   nothing, with and without the web, and the language tests send web items in place of calendar
   changes.
4. **Lane-scoped notices.** Simple. No dependencies. Files: `internal/trip/updates.go`,
   `internal/wiring/wiring.go`, `internal/trip/updates_integration_test.go`,
   `internal/telegram/watch_integration_test.go`. Accepted when, through the whole wiring, a turn
   in the trip's tab after trip news is told of it and marked external, and a turn in another tab
   or the main view is told nothing and stays clean; `TestTheNextTurnIsToldOfTheTripUpdate` takes
   the notice by lane.
5. **Documentation.** Simple. Depends on 1–4. Files: `README.md`, `docs/architecture.md`.

## Files affected

- `internal/trip/updates.go`, `internal/trip/trip.go`
- `internal/connectors/gmail/mail.go`
- `internal/store/sqlite/trips.go`,
  `internal/store/sqlite/migrations/082_trip_update_calendar_cleared.sql`
- `internal/wiring/trips.go`, `internal/wiring/wiring.go`
- `internal/trip/updates_integration_test.go`, `internal/telegram/watch_integration_test.go`,
  `internal/telegram/tripupdates_integration_test.go`, `internal/store/sqlite/trips_test.go`,
  `internal/connectors/gmail/mail_test.go`
- `README.md`, `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- The tests named in the chunks, on a real temporary SQLite database with the model turn and the
  mailbox faked at their boundaries.
- Live, by the operator on the next trip: what reaches the trip's tab.

## Risks and open questions

- **The rules rest on the turn's labels.** A strike on a route the user does not take can still be
  labelled as hitting a booking. Code stops only items that name no booking or call themselves
  `other`, and the prompt changes are kept small; the eval follow-up measures the labels.
- **A forward from someone outside the household,** such as a travel agent passing on the
  airline's notice, is dropped too. The flight tracking still reports a cancellation or a delay
  of a flight.
- **Calendar clashes are no longer reported.** An in-person meeting someone moves into the trip
  reaches the user only through Google's own notice. The operator chose this over keeping a
  narrower calendar comparison.
