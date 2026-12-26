# 0204 — Trip updates only for a real change, and with its details

Status: `done`

## Context

The daily Trips scan told the user twice that a planned trip was updated, naming a return train as
added. Nothing had changed: the train had been in the trip since the user tracked it.

Trains on one ticket share a booking reference, and only the first keeps the fingerprint. The others
are recognised by kind, exact title, and start. The model words a title differently from day to day,
so a known return train becomes a new booking, with a check-in reminder of its own. Plan 0202 fixed
this for flights and left other bookings as they were. A scan that reports only the return can also
overwrite the outbound train, as it once could a flight.

The message names the booking without its date. When only a check-in time or a flight number changed,
it says that the trip was updated and nothing more.

## Goal

- A booking the trip already holds is never added again because its title is worded differently.
- A trip message from the scan always says what changed and when it is; without such a change the
  scan sends nothing.

## Decisions

- **Trains are paired as flights are.** `pairFlights` takes trains with a reference too, with the
  rules of plan 0202. A train has no number field, so the same start identifies it, and otherwise the
  nearest start does. Kinds are never paired with each other.
- **A paired train keeps its title** unless its start changed; then it takes the found title, since
  the old one may name the train it replaced.
- **Any other booking with a reference** is first matched by kind, reference, and start, before its
  fingerprint: which of two stays on one reference holds it depends on the order of the scan's reply.
  Only a booking without a reference is still matched by title and start.
- **A train without a reference,** in the trip or in the find, is the same train when the start is the
  same, since nobody takes two at once.
- **The message gives details.** An added booking has its weekday, date, and local time in the trip's
  zone. A booking whose start moved is listed with its new and old times, and a flight with another
  number as now, with its new time. New trip dates stay as they are.
- **Nothing to tell means no message.** A changed check-in time or a flight number filled in is
  saved, and the reminder and the pinned summary follow, without a message. Such a trip does not count
  as updated in the reply to *Scan now*.
- **No automatic merge of duplicates already stored.** Two bookings alike may be what the user
  entered. The known duplicates are removed by hand after the deploy.

## Approach

1. Pairing and matching in `mergeTrip`.
2. `updateLine` with times and moved bookings, empty when there is nothing to tell, and the scan's
   handling of an empty line.
3. Tests, and the paragraph on pairing in `docs/architecture.md`.
4. After the deploy, remove the duplicates through the bot, which removes their reminders, and check
   that the next scan sends nothing.

## Files affected

- `internal/trip/service.go`, `internal/trip/scan.go`, with integration tests
- `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Tests that fail without the fix, through the trip service and the scan on a real SQLite database:
  - a return train reported under another title adds nothing and sends nothing;
  - a return train reported alone leaves the outbound one unchanged;
  - a train moved to another time replaces the old one, and the message has both times;
  - a second booking under one reference, worded differently, adds nothing;
  - an added booking's message has its date and time;
  - a changed check-in time alone sends nothing and moves the reminder.
- The flight tests of plan 0202 pass unchanged.

## Risks and open questions

- Two tickets for the same train under one reference count as one booking, which is right for a
  reminder.
- A return train of the same day found alone still replaces a lone outbound one, as for flights under
  plan 0202: within a day it cannot be told from a rebooking.
- A model that misreads a train's time sends a message about a move. The message now shows both
  times, so the user can tell.
