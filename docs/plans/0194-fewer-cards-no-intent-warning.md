# 0194 — Fewer confirmation cards, and no intent warning on cards

Status: `done`

## Context

In one recent week, production showed 12 confirmation cards in chat, and 9 of them started with
the intent warning ("⚠️ This does not look like something you asked for…"). The operator never
wants that warning on top of a card, and finds they confirm too many actions.

- **Every card came from a conversation marked external** (plan 0051).
  - One conversation was marked at its first message, before any tool ran. The turn took a fresh
    inbox-report excerpt as a notice.
  - `schedule.TurnReports` gives the excerpt of every report not yet noticed, and marks the turn
    external when the report's run was external.
  - "Noticed" is per principal, so the first turn of any conversation after each external delivery
    is marked. The morning digest and the inbox scans make such deliveries every day.
  - The digest of older reports that opens a conversation is already heading-only.
  - `/new` helps only once the fresh reports have been taken and no other outside notice has
    arrived. The home action card still says it gives a conversation where home actions run at
    once.
- **What the mark caused, in that conversation, over three days:**
  - a home action the user asked for became a card;
  - a web search was held because the model added a `site:` operator;
  - a trip change became a card;
  - a one-time job the user asked for in plain words ("write to me around 10 about this") became
    a card. It scored 0.19 at the outside gate, which needs 0.6.
- **Flight status messages mark turns too.** `flight_status` is not a third-party tool, and the
  Home Assistant tools are household tools. But the flight messages the trip loop sends are
  remembered through `trip.UpdateNotices`, and wiring wraps that in `OutsideNotice` for the trip
  news. Code renders those messages from structured provider data, like the tool's own result.
- **Why the warning appeared.** The after-delivery intent check (`checkIntent`) prepends the
  warning to a card it scores below 0.5 after exposure. That includes cards that are cards only
  because of outside content, so the user is already being asked. The gate's `proposeWarned`
  adds the same warning to a clean turn's card.
- **What the gate saw.** After outside content, the intent check sees the verb, the kind ("one-time
  job"), the name the model chose, and the user's last two messages. A request that names only a
  time and points at the reply ("about this") cannot match.
- A repeated `trip_add` card was a same-hash proposal from a later turn, which replaced the pending
  card. It was not a duplicate trip.

## Goal

- A conversation turns external when it reads outside text, not when a report or a flight
  message arrives.
- No card and no "Done" message shows the intent warning.
- A plainly worded request for a timed message passes the outside gate.
- Measure: the share of `done` among `done` and `proposed` approvals, the per-tool undo rate,
  and the share of conversations marked external, as in plan 0187. Take it before and after
  deploy, before the deferred items below are planned.

## Decisions

- **Reports carry their heading, not their text, when their run was external.**
  - `TurnReports` lists a fresh external report the way it already lists an older one: job, time,
    and report id. It still marks the report noticed.
  - A report whose run was not external keeps its excerpt.
  - A reply to the report's message still quotes it in full and marks the conversation external.
    So does a `job_reports` call.
  - The `job_reports` guidance and the list line say to call it only when the user refers to a
    report, and never to read a report the user did not ask about.
  - Reason: the excerpt is written by a model from mail and web, which is the channel plan 0051
    guards. A heading carries only names and times.
- **Flight messages are a household notice.** The flight loop remembers its messages in a notice
  source of their own, `trip.FlightNotices`, which wiring does not wrap in `OutsideNotice`.
  - Trip news notices stay outside; HAI-21 reduces them later.
  - Plan 0193 changes the flight lines to catalog texts in `flights.go` in parallel. This plan
    touches only where the message is remembered and how wiring registers it, so the two rebase
    cleanly.
- **The intent warning is never shown.**
  - `checkIntent` and `proposeWarned` keep the judgment and the record's `Warned` flag, for
    telemetry and tuning.
  - A new repository method, `MarkApprovalWarned`, marks a record warned without touching its
    summary. `SetApprovalWarning` is removed.
  - A clean-turn action the gate judges unrequested is still proposed, with no warning text.
  - `captionLine` and `changesOf` stop marking items from `Warned`. A summary that itself starts
    with "⚠️ " is still marked, which covers the screener's flagged text.
  - The prefix handling for stored records (`withoutWarning`, `TitleOf`) stays.
  - Reason: 9 of 12 cards carried it, and most of them were requested.
- **A suspicious conversation gets one line at the end of its card.**
  - When the screener has flagged the conversation (`exposure.Suspicious`), `Propose` ends the
    summary with "This conversation read text that tried to instruct the assistant.", in the
    user's language. The line stays at the end, never above the card.
  - The room `SummaryFits` and `Act` reserve (`warningUnits`, `directWarningUnits`) becomes room
    for that line (`suspicionUnits`), the longest over the languages, so a summary near the limit
    still fits.
  - Reason: that case is rare and real, and it turns every action into a card the user did not
    ask for.
- **The home action card drops its `/new` sentence.** It keeps the reason: outside content was
  read in this conversation. The home action guidance stops telling the model to mention `/new`
  as well, so the reply does not repeat what the card no longer says.
- **The gate gets a truer description of the job.**
  - `schedule_propose` gives a `TargetKind` that says what the job does: a job's run ends in a
    message to the user. A one-time job is "one-time message to you", a recurring one "recurring
    message to you", and an anchored one "message to you tied to an event, trip, or place",
    instead of "one-time job", "recurring job" and "anchored job".
  - `Intent.When` is not added. Probed through Jev with the gate's outside question, the kind
    wording lifts the plain request for a timed message above 0.6, and the time adds nothing on
    that request; unrequested controls stay low with either wording.
  - The outside question, the 0.6 threshold, and leaving the assistant's reply out stay as plan
    0187 set them.
  - `reminder_set` does not opt in to acting after outside content (a reminder arrives later as the
    assistant's own message, the 0051 threat), so its path is unchanged.
- **The screener's flagged warning in inbox reports stays first**, as plan 0189 decided.
- **The eval world can mark a seeded report as outside content.** A `research.reports` seed takes
  `outside`, so a case can start with a fresh report whose run read outside content.
- **Operator decisions on the open questions.** The suspicion line stays at the end of a card in a
  flagged conversation; the screener's flagged warning in inbox reports stays first; everything
  under "Not in this plan" stays deferred.

## Approach

1. In parallel:
   - **Reports** (Sonnet): `internal/schedule/reports.go`, the text and guidance included.
   - **Flight notices** (Sonnet): `internal/trip` (`flights.go`, `updates.go`) and
     `internal/wiring/wiring.go`.
   - **Warning** (Sonnet): `internal/approval`, the mark-warned method in
     `internal/store/sqlite/approvals.go`, the suspicious end line and its budget, and the home
     action card text.
   - **Gate wording** (Opus): `internal/schedule/tools.go`. Probe with Jev first.
2. Orchestrator: the eval cases, `docs/architecture.md`, help text if it mentions `/new` for home
   actions, and the plan index.

## Files affected

- `internal/schedule/reports.go`, `internal/schedule/tools.go`
- `internal/trip/flights.go`, `internal/trip/updates.go`, `internal/wiring/wiring.go`
- `internal/approval/approval.go`, `internal/approval/direct.go`,
  `internal/store/sqlite/approvals.go`, `internal/telegram/changes_widget.go` (comment)
- `internal/connectors/homeassistant/action.go`, `internal/connectors/homeassistant/tools.go`
- `internal/eval/research.go`, `evals/cases/README.md`
- Tests below; `evals/cases/`; `docs/architecture.md`, `docs/plans/README.md`

## Validation

- Reports, in `internal/telegram/job_reports_integration_test.go`.
  `TestJobReportMarksConversationOnlyWhenItsRunWasExternal` is rewritten:
  - a fresh external report reaches the next turn as a heading and leaves the conversation clean;
  - a household report keeps its excerpt;
  - a reply to the report quotes it and marks the conversation external;
  - after a fresh external report, a requested write acts at once (a stand-in executor; the
    Telegram harness has no Home Assistant simulator).
  - The private-report and placeholder report tests read the report's text through a reply and
    `job_reports`, since a fresh external report no longer carries it.
- Flight notices, through the whole wiring in `internal/telegram`:
  - a turn told of a flight message stays clean
    (`internal/telegram/flight_notice_integration_test.go`);
  - a turn told of trip news is still external (`internal/telegram/watch_integration_test.go`).
- Warning:
  - a card and a "Done" message the check scores unrequested show no warning;
  - the record has `warned` set and its summary unchanged;
  - a summary that starts with the screener's warning is still marked in the widget;
  - a card in a suspicious conversation ends with the suspicion line, also for a summary at the
    length limit.
  - Update every test that expects the warning:
    - `internal/approval/language_test.go`, `internal/approval/direct_test.go`,
      `internal/store/sqlite/approval_language_test.go`;
    - the warning cases in `internal/telegram/act_integration_test.go`, among them
      `TestDirectActionCarriesTheIntentWarning` and
      `TestActProposesACleanWriteTheGateJudgesUnrequested`;
    - `internal/telegram/approval_intent_integration_test.go`,
      `changes_widget_integration_test.go`, `widget_integration_test.go`,
      `choose_integration_test.go`.
- Home action card: the after-outside card has no `/new` sentence
  (`internal/connectors/homeassistant/service_test.go`).
- Gate: `internal/telegram/approval_intent_integration_test.go` checks, at the TypeSafe boundary,
  that the action line of a one-time job after outside content names the new kind, and that the
  job is scheduled at once.
- Eval cases, run against the current chat model:
  - a first turn after an external report does not call `job_reports` unprompted;
  - after an outside read, a request for a timed message in plain words acts with no card.
    TypeSafe is on and `proposals.max` is 0.
- Formatting, module, vet, test, build, and plan checks.

## Risks

- Without the excerpt, the model has to call `job_reports` to talk about a report the user did
  not reply to. That costs a tool call, and it marks the conversation external at that point.
- Trip news, assistant mailbox notices, task reports, watch agent alerts, and events still mark
  the next turn external.
- The kind wording may not lift every plain request above 0.6. The eval case measures it.
- A request that names a time the model's job does not match still scores low; the gate does not
  see the time.

## Not in this plan

These are follow-ups, to be planned once the reports fix is measured.

- **Trip tools acting after outside content, with Undo.** Review findings to carry over:
  - an Undo of an add would leave an orphan named tab;
  - `DeleteTrip` is reached only through `Forget`, which deletes suggested trips only;
  - an Undo of an edit needs the previous trip restored verbatim, bookings and their IDs included;
  - booking titles become reminder text, so they need the reminder audit.
- **The `site:` search retry:** deny an operator-only concern and ask the model to search again
  in plain words, and let hosts the user typed pass.
- **Other outside notices in card text:** the assistant mail warning and the memory and procedure
  warnings.
