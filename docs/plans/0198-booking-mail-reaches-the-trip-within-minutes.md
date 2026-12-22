# 0198 — Booking mail reaches the trip within minutes

Status: `done`

## Context

HAI-23, split out of plan 0195. A planned trip is checked for news every eight hours in daytime,
so an airline's cancellation or rebooking mail can wait eight hours, or a night. The flight
tracking (plan 0193) covers only flights with a number on their day of travel.

## Goal

- A provider's mail that names a booking of a trip in its news window is read within about 15
  minutes of its arrival, day and night, and news in it reaches the trip's tab.
- Without such mail the watch costs no model turn.
- A rebooked flight asks for a Trips scan at once, so the flight tracking follows the new flight
  without waiting for the daily scan, where the booking's reference identifies one flight.

## Decisions

- **Code watches the mail.** Every 15 minutes, for each trip the news check covers (from three
  days before it starts until it ends, with the Trips scan on), code searches Gmail for the trip's
  terms: each booking's reference, and each flight's number with and without a space, and padded to
  four digits. A reference with fewer than five letters and digits is not searched, since it would
  match unrelated mail. A flight or train leaves the search 24 hours after its start; a stay or
  rental stays in until the trip ends, since a booking has no end. A trip with no terms is not
  watched. Long lists of terms are split into searches Gmail takes, and the horizon moves only
  after all of them.
- **The watch uses the news check's slot.** It runs in the check's goroutine, one watch or check
  at a time, never in the loop's cycle. An owed news check goes first. A hit starts the check of
  that one trip at once, in the same slot; no other trip of the user is checked.
- **The check a hit starts reads only the mail that arrived.** Code has already read the messages,
  so their text is quoted in the prompt and the turn has no tools: `RunExtract`, as the parcel mail
  job uses it. The turn names a message by its label, and code knows its ID. The rules of plan 0195
  decide what is sent. Both prompts now give a flight's number beside its booking, since mail may
  name only that. The eight-hourly check keeps its time and its mail horizon, so it still
  covers whatever the watch passes over.
- **What a hit must pass before it costs a turn:**
  - Gmail's own `-category:promotions` and `-in:sent` leave out marketing that carries the
    reference;
  - a message already sent as news, already looked at by the watch, sent by the user, or
    forwarded starts nothing;
  - messages that arrive together share one turn, at most five of them; the rest wait for the next
    search;
  - a trip gets at most six such turns in 24 hours; later mail waits for the regular check.
- **The search horizon is stored per trip.** The search is `after:<epoch>` with a five-minute
  overlap. The first search reaches back 15 minutes, since the regular check reads what came
  earlier, and a search after a long stop reaches back at most a day. The horizon and the messages
  looked at are two new columns of `trip_update_states`.
- **A failure keeps the mail.** When no turn answers, or the news cannot be sent, no message is to
  blame: the horizon stays, and the next searches come after 30 minutes, an hour, then every two
  hours, until one is answered. Such a turn does not count towards the six. A message that cannot be read, or whose reply cannot, is tried once
  more.
- **A rebooked flight asks for a Trips scan.** When a check sends a mail item of kind `changed`
  or `cancelled` for a flight booking, code queues one run of the user's Trips job, unless one is queued already. One
  under way may have read the mail too early, so it does not count. A cancellation counts
  because its mail often names the replacement flight. It is an unattended run, not a manual one: it is silent
  when it finds nothing, does not ask for a check of every trip as *Scan now* does, and reports a
  failure without sound, as the daily run does.
- **A cancelled booking sounds, day and night.** A message holding a mail item of kind `cancelled`
  that names a booking arrives with sound, as a cancellation from the flight tracking does. All
  other trip news stays silent. The quiet hours of the phone remain the user's.

## Approach

1. Migration, `UpdateState` fields, and store.
2. `SearchMail` in `UpdateAccess` and the wiring adapter.
3. The watch, the arrived-mail variant of the prompt and the check, the slot in the loop.
4. The sound and the scan request; `schedule.Service.RunSoon` for an unattended run.
5. `README.md` and `docs/architecture.md`.

## Files affected

- `internal/trip/mailwatch.go` (new), `internal/trip/updates.go`, `internal/trip/loop.go`,
  `internal/trip/trip.go`
- `internal/store/sqlite/trips.go`, `internal/store/sqlite/migrations/083_trip_mail_watch.sql`
- `internal/schedule/service.go`
- `internal/wiring/trips.go`, `internal/wiring/wiring.go`
- The integration tests beside them, `README.md`, `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Integration tests on a real temporary SQLite database, with the model turn and the mailbox faked
  at their boundaries: a hit checks only its trip, at night too; no hit, a repeat, a forward, and
  the seventh turn in a day run no turn; a failed turn is tried once more; the regular check keeps
  its time and horizon; a restart keeps the horizon; the sound; the scan request.
- Live, by the operator on the next trip.

## Risks and open questions

- **Airline service mail costs turns.** Check-in and boarding mail names the booking and is not
  marketing, so each batch costs one small turn, at most six a day for a trip.
- **A cancellation Gmail files under Promotions,** or one after the sixth turn of a day, waits for
  the regular check.
- **The Trips scan matches bookings by reference.** Two flights under one reference share it, so a
  rebooked return flight can be added beside the old one or merged into the outbound one. The daily
  scan already does this; here it only happens sooner. Kaneo card HAI-25.
- **One cancelled flight can sound twice,** once from mail and once from the flight tracking, which
  are separate sources. Accepted for so rare a message.
