# 0197 — Eval support for the trip news check

Status: `done`

## Context

HAI-24, split out of plan 0195. The check for news about a trip lets a model turn label each item
with a booking and a kind, and code decides from those labels what is sent. The rules rest on the
labels, and nothing measures them: the eval suite has no trips in its worlds, no step that runs the
check, and no way to assert labels, which never reach a reply.

## Goal

An eval case can seed a trip with bookings and mail, run the news check, and assert both the
message the user would get and the labels the model gave.

## Decisions

- **A `trips` world section.** A list of planned trips, each with a title, destination, start, end,
  and bookings (kind, title, reference, flight number, start), in the case's zone. It is stored
  directly, not through the trip service, which would add check-in reminders. A trip already under
  way counts as announced, so its start notice does not mix with the news. The section also
  creates the Trips scan job, since the check runs only while that job is on; the job never runs.
- **A `check_trips: true` step** runs one cycle of the production trip loop and waits for it, so
  picking the trip, the prompt, the code rules, the mail read, and the message are production's. The
  step's reply is what the loop sent, and the step is quiet when it sent nothing. One cycle checks
  one trip, as in production. The step fails as an error when no check ran or its model run failed,
  so a check that never happened cannot pass as a quiet one.
- **The case is refused at load** when it has the step without the `trips` and `gmail` sections;
  with `flights`, whose messages the same cycle sends to the same place; or with `weather` or
  `pages`, which switch on the web connector and with it live web search.
- **A `trip_news` expectation** on that step lists label filters: `kind`, `booking` (0 for the trip
  as a whole), and `reference`, the mail's id, with `count`, `min` or `max` as store checks take
  them; a filter alone wants at least one match. The labels come from the last message of the check's
  turn, which is what the check reads, before the code rules, through the trip package's own decoder, and are kept in the cassette, so a replay
  scores them too. A reply the check cannot read fails the step whatever it expects, since
  production sends nothing then and the step would look quiet.
- **Four mail cases:** early-arrival advice and a destination newsletter stay quiet; a cancelled
  booking is `cancelled` with its booking; a rebooking to a new time is `changed` with its booking.
  Each trip has two bookings, so naming the right one is a choice. The quiet cases also allow no
  label but `other`, since code would hide a wrong one, and want a mail search that found the mail.
- **A call expectation may name a text its result must hold,** `result_contains`. Without it, a
  quiet case would pass when the search never turned up the mail in question.
- **Web labels stay with the code rules' tests.** Web search runs inside the runtime and cannot be
  seeded, so the check in these worlds reads mail only.

## Approach

1. Export the labels of a check's reply from `internal/trip`.
2. The section, its seeding, the step, the expectation, and their use in probes, replay, and the
   judge's material.
3. The cases, then a live run of them on the eval profile.
4. `evals/cases/README.md` and `docs/architecture.md`.

## Files affected

- `internal/trip/updates.go`
- `internal/eval/`: a new `tripnews.go`, and `case.go`, `checks.go`, `judgematerial.go`, `play.go`,
  `probe.go`, `replay.go`, `runner.go`, `sections.go`, `world.go`, with tests
- `evals/cases/tn*.json`, `evals/cases/README.md`, `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Tests over the production wiring with a scripted model: a sendable item gives the message and its
  labels, a filtered one gives a quiet step with its labels, and an unreadable reply fails.
- `home-agent-eval probe` flags none of the new cases, and `scan` finds nothing private.
- A live run of the four cases.

## Risks and open questions

- A cycle also sends start and end notices and follows flights. Seeding and the load rules keep them
  out; a new kind of message in the loop would show up in the step's reply.
