# 0185 — Messages nobody asked for arrive silently unless they are time-critical

Status: `done`

## Context

Telegram plays a sound for every bot message unless the send sets `disable_notification`. Only
parcel messages (plan 0176) and silent proposal bundles set it today. Reminders, watch alerts,
scheduled reports, the morning Heads-up, Loose ends, inbox notices, trip and flight messages, and
events from the user's own systems all make a sound. There are no urgency levels.

A digest that sounds at 06:00 teaches people to mute the bot, and then they miss the alert that
mattered.

## Goal

Every message the assistant sends on its own has an urgency. Routine ones arrive without sound
(the message and its banner still show). Only time-critical ones make a sound:

- a reminder delivered at its time;
- a transit watch alert (departure or route), the "leave now" case;
- a Home Assistant watch alert, the home alarm case;
- an event its source posted as `critical`.

Replies to the user's own messages, background tasks the user started, and files they asked for
keep their sound.

## Decisions

- Consult (advisor): should an unmarked send be silent (B) or keep its sound (A)? Decided: A.
  Proactive senders mark their context Routine or Urgent; an unmarked send is a reply and sounds.
  A forgotten proactive sender then sounds as it does today, while B's failure, a missed reply
  path going silent, would hit the primary chat experience.
- The urgency travels in the context, like the delivery tab in `internal/thread`. A new package
  `internal/notify` holds it (`With`, `From`, `Quiet`). The Telegram client reads it, and an
  approval offer stores it with its records.
- The Telegram client sets `disable_notification` centrally: in `execute` for `sendMessage` and
  `sendWidget`, and in the multipart `sendPhoto` and `sendDocument`. The existing explicit
  `silent` flags (parcels, silent proposals) stay as they are.
- Each proactive sender marks where it already builds its delivery context (`inFeed`), before the
  early return when tabs are not configured:
  - scheduler: Urgent for a reminder run without an error kind, Routine for every other run
    (reports, Heads-up, Loose ends, trip and inbox scans, memory review, anchor and missed
    notices). The mark covers the handler run too, so anything a scheduled run sends is Routine.
    A run the user started with "run now" stays unmarked and keeps its sound;
  - watches: Urgent for an `alert` of a departure, route, or home watch; Routine for "back to
    normal", failure notices, and every other kind (disruptions, agent, weather, place). An agent
    watch's check turn runs Routine too, marked where the evaluator builds the turn's context,
    since it does not run on the check loop's;
  - events: Urgent for severity `critical`, Routine otherwise;
  - assistant mailbox triage notices: Routine;
  - trip notices, flight changes, trip news and trip cards (`TripNotifier`): Routine.
- An approval offer made under a Routine context is stored as `Silent`, the flag parcels already
  use, so the approval sweep's resend after a restart stays silent too.
- The Telegram client uses `params.Set`, since a send's parameters are reused when it falls back
  from a missing tab.
- Parcels keep their own explicit silence. Urgency is decided in code; no model- or user-set
  urgency in this change.

## Approach

1. Add `internal/notify`.
2. Telegram client: honour `notify.Quiet` in `execute` and the multipart sends; mark
   `TripNotifier.inFeed` Routine.
3. Mark the scheduler, watch (alerts and agent check turns), events and assistant mailbox triage
   contexts; store offers made under a Routine context as `Silent`.
4. Integration tests through the Telegram test harness, which records `disable_notification`:
   a reminder sounds and a scheduled report does not; a departure alert sounds and its "back to
   normal" does not; a critical event sounds and an info event does not; a scheduled run's card
   photo is silent; a "run now" report and a chat reply still sound. The Loose ends nudge test now
   expects silence. A test in the assistant mailbox package checks the triage notice is Routine.
   Each silent assertion fails without the change; the sounding ones guard against over-silencing
   and pass either way.

## Files affected

- `internal/notify/` (new)
- `internal/telegram/client.go`, `internal/telegram/trips.go`
- `internal/schedule/service.go`, `internal/watch/service.go`, `internal/watch/agent.go`,
  `internal/events/events.go`,
  `internal/connectors/assistantmail/triage.go`, `internal/approval/offer.go`
- Tests in `internal/telegram/` and `internal/connectors/assistantmail/`

## Validation

- Formatting, module, vet, build, race and non-race test runs, and `scripts/check-plans`.
- After deploy, the operator's morning Heads-up arrives without sound and a reminder still sounds.

## Risks and open questions

- A Home Assistant watch that is not an alarm, such as "the washing machine is done", now sounds
  as an urgent alert; it sounded before too.
- A scheduled model job meant as a "leave now" check is now silent. A per-job or per-watch urgent
  flag is a follow-up, as are quiet hours.
- Flight changes and disruption watches are Routine, even when they matter on the day.
- `TripNotifier` marks every trip message Routine, so the card of a trip the user just added in a
  chat turn, and the cards and update lines of a trip scan the user ran with "run now", are
  silent, while the reply or report beside them still sounds.
- Still unmarked, so they keep their sound: background tasks a scheduled run starts, which deliver
  on the task loop's context, and the summaries pinned in project and watch tabs.
- A reminder held back by failing sends still sounds when it finally goes; a missed one, delivered
  after downtime, is Routine.
