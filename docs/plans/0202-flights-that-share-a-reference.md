# 0202 — Flights that share a booking reference

Status: `done`

## Context

Both flights of a return ticket usually have one booking reference. The Trips scan recognises a
booking by its kind and reference, and only the first flight of a trip keeps that fingerprint. A
rebooked return flight is therefore added beside the old one, or overwrites the outbound flight when
the scan reports only the return. Flight tracking then follows the wrong flight.

## Goal

A scan updates the flight that was rebooked and leaves the other flights on the reference alone.

## Decisions

- Within a trip, flights that share a reference are paired one to one: first those with the same
  flight number, then the rest by the nearest start. A found flight left without a pair is added.
  When several flights moved, those pairs follow the order of the flights on
  each reference.
- Where the times leave doubt, the found flight is added: a flight too many can be removed, while an
  overwritten one is lost. So a flight without a matching number is not paired
  - when it falls in a half of the known trip where the reference has no known flight, more than a day
    from every known one, since that is a return found on its own;
  - with a flight of another day when it is a leg of a journey whose first leg took its nearest
    flight, since a connection must not consume the return;
  - with a flight that left more than two days before it, since that one was flown.
- A flight that starts more than a day outside the known trip is a rebooking, since then the trip
  itself moved.
- A flight on a reference that another trip the scan recognised also holds is paired by flight number
  or same start only, and never added.
- A flight that changes its number and its start is another flight and takes the found title. That
  one, and one moved by 12 hours or more, also takes the found check-in time, even over a stronger
  source, since the old time belongs to the old departure. The booking keeps its ID, so its reminder
  moves with it.
- The message about an updated trip names the rebooked flight, which it used to report as added.
- The scan prompt asks for a rebooked or changed booking once, as the latest mail has it. Code cannot
  tell an old flight reported beside its replacement from a second flight.
- The stored fingerprint and its unique index stay as they are; they still find the trip.
- Other kinds of booking keep matching by reference alone.

## Approach

1. Pair the flights in `mergeTrip`, and clear a repeated fingerprint after the merge.
2. The rebooked flight in the update message, and the prompt sentence.
3. Tests through the trip service and the scan, and `docs/architecture.md`.

## Files affected

- `internal/trip/service.go`, `internal/trip/scan.go`, with tests
- `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Tests that fail without the fix: a rebooked return replaces the old one, alone or beside the
  outbound flight, and a connection or a flown flight never costs the other flight.

## Risks and open questions

- Without a matching number the nearest start can still pick wrongly, for example a return moved close
  to the outbound flight and reported alone.
- A return found alone, for a trip whose known end is the outbound flight's arrival, looks like a trip
  that moved and replaces the outbound flight.
- A connection rebooked to a direct flight leaves the dropped leg in the trip, since a scan never
  removes a booking.
