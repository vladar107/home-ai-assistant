# 0193 — Flight gates and cancellations as soon as the provider knows them

Status: `done`

## Context

Plan 0153 follows a tracked trip's flight on fixed slots counted from its scheduled departure D.
The match runs 38 hours before the booking's stored departure (`flightLead`) and stands in for the
D−24h slot. After it come D−6h (skipped at night at the origin), D−3h, D−90 min, D−45 min,
D−15 min, D+30 min, and A+20 min after the expected arrival, with one more A+20 when the arrival
moved later. A first gate is told only within four hours of departure (`flightGateLead`). Every
message goes through the plan 0146 rewrite into the language of the user's latest message, and
falls back to the English text.

A recent trip showed where this is too slow:

- The outbound flight's gate came at D−3h, although the D−6h lookup most likely already had it:
  the four-hour lead held it back.
- The return flight's gate came at D−45. The lookups ran on schedule; the provider had no gate at
  D−90, so the 45 minutes between two slots was the whole delay.
- The return flight was cancelled. The message came at D−15, after the airline had told the user,
  after they had rebooked, and minutes after they asked the assistant why it was silent. The
  provider showed the cancellation only between the D−45 and D−15 lookups.
- The provider's data contradicted itself: before departure it reported the leg as landed, and
  after the cancellation it reported both `cancelled` and an actual arrival. Code believes both:
  a landed leg counts as departed, so it gets no gate line and no departure delay, and an actual
  arrival moves the A+20 slot, which can serve it early and end the leg.
- The rebooked flight's gate came at D−90.
- One gate message went out in English to a tab whose user writes in another language: its
  rewrite hit the 30-second limit.
- The airline's rebooking mail reached the trip only through the eight-hourly news check, about an
  hour later.

The budget has room. The free plan gives 400 units a month, of which the code spends at most 340
(`HOME_AGENT_FLIGHTS_MONTHLY_UNITS`) and the tool at most 100. The period's count stood at 52
units after that trip's three legs and a few questions.

## Goal

- A gate is told on the first lookup within 12 hours of departure that has it.
- From two hours before departure, every live leg is looked up every 15 minutes, so a gate or a
  cancellation is told at most 15 minutes after the provider has it.
- A status or a runway time that contradicts the clock neither hides a gate or a delay nor ends a
  leg early.
- A flight message reaches a user who writes Russian, or who has not written yet, in their
  language with no model call. When a rewrite into another language fails, the message falls
  back to the chosen interface language, not always to English.
- Six legs a month still fit the default budget with the tool's full share.

Success: on the recent trip's timeline, the outbound gate would have come at D−6h, the return gate
and the cancellation each within 15 minutes of the provider having them, and every message in the
user's language.

## Decisions

- **A first gate is told from any lookup within 12 hours of departure.** `flightGateLead` becomes
  12 hours. The match, 38 hours ahead, still tells no gate: a gate that far ahead moves too often.
- **The cadence.** A live leg is looked up at:
  - the match, 38 hours before the stored departure, serving D−24h, as now;
  - D−12h and D−6h, each skipped when it falls between 23:00 and 07:00 at the origin; D−12h is
    new and catches an evening-before cancellation of a morning flight, and the operator kept it,
    night skip included, for its 2 units a leg;
  - D−3h;
  - every 15 minutes from D−2h to D−15: D−2h, D−105, D−90, D−75, D−60, D−45, D−30, D−15;
  - D+30, A+20, and one more A+20 when the arrival moved later, as now.

  A leg without live data keeps its two lookups. Slots stay counted from the scheduled departure,
  so legs followed by several trips still share one lookup through the five-minute cache.
- **The budget.** A live leg now costs up to 14 lookups, 15 with a second A+20 and 16 when the
  match needs a second day: 32 units, against 20 today. `httpretry` reserves two units for each
  attempt, so a retried lookup costs four or more. Six legs a month cost at most 192 units, 292
  with the tool's whole 100, leaving 48 of the 340 for retries. The default budget follows 7 legs
  a month while the tool spends its whole share and 10 when it spends nothing (12 and 17 today).
  The budget stays as it is; the Pro plan remains the upgrade path. The operator accepted up to
  32 units a leg on the 340 default.
- **Dropping slots when the budget runs short,** in this order: the quarter-hour slots D−105,
  D−75, and D−45, as one kind; then D−12h, D−6h, D+30, D−2h, D−90, and D−30. The match, D−3h,
  D−60, D−15, and A+20 are kept longest, five lookups.
- **Times and statuses must fit the clock.** Each lookup is cleaned before it is compared or
  stored:
  - a runway departure time counts only when it is not after the lookup and the lookup is no
    earlier than 10 minutes before the expected, else scheduled, departure;
  - an actual arrival counts only once the leg has departed by that rule, and only when it is
    not after the lookup and is after the leg's departure;
  - a departed or landed status counts only under the same rule, and is read as scheduled
    otherwise, so the gate and the departure delay are still compared;
  - a cancellation still wins over any times the same lookup carries.

  Ignored times are dropped from the stored leg, so they move no slot.
- **The stored leg is picked by its departure first.** A later lookup picks the leg whose
  scheduled departure is the stored one, and only when none has it, the leg from the same origin.
  Today either test may pick the first leg in the answer, which can be another flight under the
  same number.
- **"Could not be checked" goes by time, not by failures in a row.** With a lookup every 15
  minutes, two failures are only a quarter of an hour. The line is sent once per leg when a lookup
  from D−3h on fails and the last successful one is 45 minutes or more old.
- **Flight lines are written by code in English and Russian.** Every line a flight message holds
  becomes a `locale` catalog text: the delay, back on time, gate and terminal, cancelled, may be
  cancelled, diverted, late at D+30, not found, no live status, could not check, and the pause
  line. The trip package writes the pause line from the pause's end, which the adapter in
  `internal/wiring/trips.go` today fills from `flights.PausedText`; the tool's refusal stays
  English for the model. Times stay in each airport's local time; the day of the "not found" line
  uses `locale.Date`. The sent log and the next turn's notice keep the English text, as now; the
  attribution line stays English and last.
- **The language of a flight message is decided from the sample, as today, but by code where it
  can be.** `Language.Sample` stays: the user's latest message in the trip's tab, else anywhere.
  - A Cyrillic sample, at least 80% of its letters Cyrillic (plan 0179's ratio, without its
    20-letter minimum, since a sample is often one short question): the Russian text, no model
    call.
  - No sample: the chosen `/settings` language's text, no model call.
  - Any other sample: the English text through the 0146 rewrite, as now. On a timeout, a
    failure, or a rejected rewrite, the chosen language's text is sent.
  - Plan 0179 keeps trip messages on the `/settings` choice; this overrides it for flight
    messages only. Trip news, notices, and cards keep the 0146 rewrite until HAI-21.
  - Code never reads a Latin-script sample as English, as the operator confirmed: such a sample
    keeps the rewrite, so a user who writes English still waits for it.
  - The rewrite's limit becomes a `Language` field, `SetRewriteLimit`, thirty seconds unless
    changed, and the flight send bound is derived from it.
- **A cancellation or a diversion arrives with sound.** The operator decided it after the review,
  narrowing plan 0185 for these two messages: every other flight message stays silent.
  `Flights.send` marks a message holding a cancellation or a diversion `notify.Urgent`, and the
  Telegram trip notifier keeps an urgency its caller set instead of always making the send
  Routine. A possible cancellation stays silent.
- **An airline's mail stays with HAI-21.** Reading a rebooking or cancellation mail at once needs
  a judgment of which mail is news about which trip. That is the mail filtering HAI-21 redesigns
  in the news check, and a model turn, while this plan keeps flight tracking free of them. A
  booking the news check adds or changes is matched on the next loop cycle, so once HAI-21 reads
  such mail sooner, nothing here waits on it.
- **Not in this plan:** counting slots from a delayed departure, sounding any other flight
  message, and the news check's sources.

## Approach

1. The gate lead, cleaning each lookup against the clock, and the leg pick, in
   `internal/trip/flights.go`.
2. The cadence: new slot kinds, the drop order, the "could not be checked" rule, and the README
   and architecture text on the cadence and budget.
3. Flight lines as catalog texts, the pause line in the trip package, the language choice in
   `Flights.send`, and the chosen-language fallback. The rewrite limit becomes a `Language` field
   so a test can time it out; the flight send bound is derived from it, not from the constant.
   A cancellation or a diversion is sent `notify.Urgent`, which the Telegram trip notifier keeps.

## Implementation chunks

1. **Gate lead, clock checks, leg pick.** Simple. No dependencies. Files:
   `internal/trip/flights.go` (`compare`, `gateLine`, `pickLeg`, `follow`, `match`),
   `internal/wiring/flights_integration_test.go`. Accepted when, on the existing fixture:
   - a gate first seen at D−6h is told at D−6h, and one present at the match is not told at the
     match;
   - a leg reported `Arrived` before it left, with an arrival runway time, keeps its slots to
     D−15, gets its gate and delay lines, and is not ended early;
   - a runway departure time in the future is ignored; a real departure still ends the leg after
     A+20 as now;
   - with two legs under one number from the same origin on the day, the stored one is followed
     whichever comes first in the answer.
2. **Cadence and budget.** Moderate. Depends on 1 only to rebase cleanly (other functions of the
   same file). Files: `internal/trip/flights.go` (`flightSlots`, `plannedSlots`, `droppedFirst`,
   `dropped`, `follow`), the flight integration test, `README.md`, `docs/architecture.md`. The
   fixture's leg departs 13:40 at its origin, so its D−12h falls at night and is skipped; the
   fixture gains a way to set an evening departure. Accepted when:
   - the fixture's leg is looked up 13 times from the match to A+20;
   - an evening departure is looked up at D−12h as well;
   - a gate appearing at D−80 is told at D−75;
   - a cancellation appearing at D−40 is told at D−30;
   - lookups failing from D−100 after a success at D−105 give the could-not-check line once, at
     D−60 and not at D−75;
   - a short budget drops the quarter-hour slots first, then the others in the order above, and
     keeps five lookups, the match included;
   - the existing tests' lookup counts follow the new cadence.
3. **Flight messages in the user's language.** Complex. Depends on 1 (`gateLine` text). Files:
   `internal/trip/flights.go` (lines and `send`), `internal/trip/language.go`,
   `internal/trip/loop.go` (the send bound), `internal/wiring/trips.go` (the pause line),
   `internal/telegram/trips.go` (the urgency), the flight integration test, and the Telegram trip
   test. The fixture's language fake gains a settable sample and counts its rewrites, and its
   `Language` gets the store's `SetLanguages`. Accepted when:
   - a Cyrillic sample gets every line in Russian and the rewriter is never called;
   - no sample gets the chosen language with no call, Russian and English each;
   - a Latin sample gets the rewrite, and when it hangs past its limit, the chosen language's
     text;
   - the pause line follows the same rule, and the tool's refusal stays English;
   - the attribution line stays English and last, and the sent log keeps English;
   - a cancellation and a diversion are sent with sound and every other flight message without,
     and the trip notifier keeps a caller's urgency;
   - the catalog test passes for every new text.

## Files affected

- `internal/trip/flights.go`, `internal/trip/language.go`, `internal/trip/loop.go`
- `internal/wiring/trips.go`, `internal/wiring/flights_integration_test.go`
- `internal/telegram/trips.go`, `internal/telegram/trips_integration_test.go`
- `README.md`, `docs/architecture.md`

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- The tests named in the chunks, on a real temporary SQLite database with AeroDataBox faked at its
  HTTP boundary.
- Live, by the operator on the next trip: when each gate and status line arrives against the
  airport's boards, the language of each message, and the period's units in Grafana.

## Risks

- **The provider is the floor.** Denser lookups cannot tell a cancellation before AeroDataBox has
  it; on the recent trip the airline knew first. Reading the airline's mail sooner is HAI-21's.
- **A delayed flight's dense window stays at its scheduled time.** A gate posted late for a
  two-hour delay is seen at D+30 at the earliest. Counting slots from the expected departure is a
  follow-up if it matters.
- **A user who writes English still waits for a rewrite,** as today: code cannot tell English from
  another Latin-script language, and plan 0179 left that to the model.
- **A sounding message can wake the user.** Only a cancellation or a diversion sounds, and a
  cancellation ends the leg's tracking, so each sounds at most once a leg.
