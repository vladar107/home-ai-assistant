# 0187 — Act and offer Undo after outside content, gated by the intent check

Status: `done`

## Context

Plan 0079 made own-data tools act at once with Undo, but only in a clean
chat turn. After the conversation reads anything from outside the household,
every write becomes a Confirm card until `/new` (plan 0051). In practice that
is almost every conversation: 26 of the 29 conversations since 2026-11-10 are
marked external. In the 30 days to 2026-12-10, production made about 55
proposals and 2 direct actions. About 18 of those proposals were scheduled
job and watch changes, which would have acted at once in a clean turn.

The Jev intent check (`internal/judgment/intent.go`, plan 0029) already
judges whether an action matches what the user asked for. Today it runs only
after delivery and adds a warning line. `internal/searchcheck` already uses
the same kind of judgment as a gate for web search after outside content.

The operator decided not to wait for the model-tier eval (HAI-17), so the
gate is set conservatively for the current chat model.

## Goal

- After outside content, a scheduled job or watch change that the intent
  check judges clearly requested by the user acts at once, with Undo. Any
  other change proposes.
- In a clean turn, an action the intent check judges unrequested is proposed
  with the warning, instead of done with the warning.
- `reminder_set` and `collection_create` act at once with Undo in a clean
  turn, like other own-data tools.
- Every action that cannot be undone, or that writes where others read, keeps
  its Confirm card.
- The measure is the share of `done` among `done` and `proposed` approvals,
  together with the per-tool undo rate.

## Decisions

- **Consult (Fable):** whether actions may act after outside content, and
  under what gate. The decision was a Jev gate, plus an outside-origin mark on
  jobs and watches so their prompts gain no authority. The deciding reason:
  Jev sees only the verb, kind, and name, not the payload, so text written
  after outside content must not become trusted instruction text.
- **Acting after outside content is opt-in.** A new `Proposal.ActAfterOutside`
  flag allows it, and only when the executor implements `Undoer`. Every other
  `Act` call proposes after outside content, as before. The plan critique
  asked for this so that no unaudited tool gains the behaviour by default.
  - Set on `schedule_propose`, `schedule_update` (including notes edits),
    `schedule_remove`, `watch_propose`, `watch_update`, and `watch_remove`.
  - Not set anywhere else yet. Routes, trips, places, projects, collections,
    intake, loose ends, parcels, and Notion store text that later turns read
    back, so each needs its own audit before it opts in.
- **The gate.** `approval.Service` gets an optional `IntentGate`, which
  `judgment.IntentChecker` implements, set like `SetIntentChecker`.
  - `Judge(ctx, principalID, tool, intent, outside)` returns whether it
    judged, and whether the action counts as requested.
  - Clean (`outside` false): it judges the recent exchange, as the warning
    check does. The action counts as requested at 0.3 and above, the existing
    clean warning threshold.
  - Outside (`outside` true): it judges the user's own recent messages only,
    because text read from outside can shape the assistant's reply ("Shall
    I…?", then "yes"). The action counts as requested at 0.6 and above, the
    lowest score plan 0029 measured for requested actions. This is stricter
    than the 0.5 warning threshold after exposure, which stays for the
    after-delivery warning.
  - A clean turn that read household third-party content asks for 0.5, as
    the warning check does.
  - A suspicious turn is judged as unrequested. No opt-in, no messages, an
    error, or a 3-second timeout counts as not judged.
  - Each call records a judgment decision: `intent_gate_clean` or
    `intent_gate_outside`, with the result `requested`, `unrequested`,
    `suspicious`, or `unjudged`.
- **What Act does**, for a user's own chat turn (anything else proposes, as
  before):
  - Strict proposals (memory instructions) keep their rule.
  - Exposure is read first without the lock, and the gate runs in the mode
    that reading gives, before the per-principal lock is taken. Under the lock
    exposure is read again. A run that turned external in between proposes.
  - Clean turn: act. When the gate judged the action unrequested, propose
    instead, with the intent warning on the card. When the gate did not
    judge, act, and the after-delivery check adds the warning as before.
  - After outside content: act only when `ActAfterOutside` is set, the
    executor can undo, the conversation is not suspicious, and the gate
    judged the action requested. Otherwise propose. Suspicion is read before
    the gate and again under the lock, next to exposure.
  - A record the gate judged is not checked again after delivery.
  - The `approval.resolved` log line gains the gate outcome and whether the
    turn was outside.
  - The direct-action result text no longer says that the conversation has
    read no outside content.
- **The suspicious mark lasts until `/new`.** The judgment's in-memory mark
  expires after 30 minutes and is lost on restart, so it cannot hold for a
  conversation that stays external until `/new`.
  - When the screener flags a third-party result, the broker marks the run
    suspicious and records it on the turn's conversation, through an
    optional `tools.TurnSuspicionRecorder` that `exposure.Service`
    implements.
  - Migration `080` also adds a nullable `suspicious_at` to
    `conversation_sessions`. Like `external_at`, nothing clears it.
  - `exposure.Service.Suspicious` is true when the run or the chat
    conversation is suspicious, or a lookup fails. The judgment keeps its
    in-memory suspicious handling as well.
- **Executors learn the origin.** A direct action made after outside content
  runs with `approval.OutsideOrigin(ctx)` true.
- **The outside-origin mark on jobs and watches.** Migration `080` adds a
  nullable `outside_at` to `scheduled_jobs` and `watches`.
  - A create or update made with `OutsideOrigin` sets it. No edit clears it,
    because list tools show the prompt in a clean turn and the model could
    copy it into a "replacement". To trust such a job again, the user creates
    it again in a clean conversation.
  - Undo restores the row as it was, mark included. That covers the Undo of
    a removal.
  - When the export carries jobs or watches and a restore recreates them, the
    mark goes with them. A restore skips a job or watch whose mark cannot be
    read.
  - Every model run that comes from a marked job or watch is marked external
    from the start, and its prompt is not trusted instruction text. This
    covers its scheduled run, its condition checks, and its agent checks. So
    `fetch_page` opens no address from the prompt, and web search goes
    through the search check.
  - The chat prompt sections list a marked job or watch by name only, tagged
    as set after outside content, without its prompt or definition.
  - `schedule_list`, `schedule_get`, and `watch_list` still show a marked
    item's prompt or definition, so their result counts as outside content
    when it holds a marked item. A new `tools.Result.External` flag tells the
    broker, which marks the run and the conversation external as it does for
    a third-party result. `job_reports` is already third-party.
  - Each message a marked job or watch delivers carries a line saying it was
    set up after reading outside content. A reminder never carries the mark,
    so its delivery has no such line. The "Done" message shows the full
    prompt or definition, as the card does.
  - `schedule_remove` of a reminder does not opt in. Reminders cannot be
    changed through `schedule_update`, so their text never changes without
    Confirm after outside content.
- **Now direct with Undo in a clean turn:**
  - `reminder_set` goes through `Act`, without `ActAfterOutside`, so it still
    proposes after outside content. Its text later arrives as a message from
    the assistant, which plan 0051 named as a threat. Undo deletes the
    reminder while it has not gone off and is unchanged.
  - `collection_create` goes through `Act`. Undo deletes the collection while
    it is unchanged and has no records.
- **Always confirmed (irreversible, or writes outside the household):**
  - `assistant_mail_send` and mail replies;
  - MCP server writes, NAS saves, and Notion page creates and appends;
  - Home Assistant devices labelled for confirmation or in sensitive domains;
  - `collection_alter` when it removes fields;
  - export restore and confirmed web searches.
- **Unchanged:** Home Assistant actions and `task_start`. They act at once in
  a clean turn and propose after outside content, because they have no Undo.
  They do not go through `Act`. Memory keeps its rules.

## Approach

1. **Orchestrator, first:** add `Proposal.ActAfterOutside` and the
   `WithOutsideOrigin` and `OutsideOrigin` context helpers to
   `internal/approval`, so the chunks below build in parallel.
2. **Wave 1, in parallel:**
   - **Gate** (Opus): `IntentGate` and `SetIntentGate`, the `ActRecord`
     decision, the skipped after-delivery check, the judgment method with its
     decision records, wiring, and the result text in `internal/prompt`.
     Tests in `internal/approval/direct_test.go` and
     `internal/telegram/act_integration_test.go`.
   - **Jobs, watches, reminders** (Opus): the migration, the mark, marked
     runs starting external, the prompt sections, export, `ActAfterOutside`
     on the six tools, `reminder_set` on `act` with Undo, and the tool
     descriptions and guidance in those packages. Tests at the executor and
     store level use `WithOutsideOrigin` directly.
   - **Collections** (Sonnet): `collection_create` on `Act` with Undo, the
     race-safe delete, and its descriptions. Tests in the collection
     package's own test files.
3. **Orchestrator:** an end-to-end test of a job created after outside content
   through the gate, `docs/architecture.md`, the README, help text, and the
   plan index.

## Files affected

- `internal/approval` (`direct.go`, `approval.go`), `internal/judgment/intent.go`,
  `internal/wiring/wiring.go`, `internal/prompt/tool.go`
- `internal/store/sqlite` (migration `080`, jobs, watches, conversation
  sessions), `internal/schedule`, `internal/watch`, `internal/turn`,
  `internal/export`
- `internal/tools` (`Result.External`, the suspicious run and recorder),
  `internal/exposure`
- `internal/collection`, `internal/store/sqlite/collections.go`
- `internal/telegram/help.go`, `docs/architecture.md`, README,
  `docs/plans/README.md`

## Validation

- The gate, with a fake gate and executor:
  - clean and unjudged acts;
  - clean and judged unrequested proposes with the warning;
  - after outside content, with `ActAfterOutside` and judged requested, the
    action is done and the executor sees `OutsideOrigin`;
  - after outside content, without the flag, without `Undoer`, unjudged, or
    unrequested, the action proposes;
  - Strict proposes after household content;
  - a run that turns external between the gate and the lock proposes;
  - after outside content, a suspicious conversation proposes, and so does
    one that turns suspicious while the gate judges.
- Judgment: the outside mode sends no assistant line, uses the 0.6 threshold,
  and records each outcome. A clean turn after household content uses 0.5.
- Jobs and watches:
  - an outside-origin create stores the mark;
  - the job's run, condition check, and agent check are external, with no
    trusted instruction;
  - the prompt section shows only the name;
  - clean updates, even ones that replace the prompt, keep the mark;
  - a marked job's delivery carries the tag;
  - removing a reminder with `schedule_remove` proposes after outside content;
  - Undo of an update and of a removal restores the mark.
- End to end: after outside content, a requested `schedule_propose` acts with
  a "Done" message and stores the mark. An unrequested one proposes.
- End to end: `schedule_list` showing a marked job turns a clean
  conversation external, and a later write proposes; a list of clean jobs
  keeps it clean.
- End to end: after a flagged outside read, a later turn's opted-in write
  that the gate judges requested proposes, with no in-memory suspicious
  mark.
- Export and restore keep the mark on a job and a watch, and skip one whose
  mark cannot be read.
- Reminders: a clean `reminder_set` acts with Undo, and Undo deletes it.
  After outside content it proposes.
- Collections: a clean create acts, and Undo deletes it. Undo is refused once
  a record exists, and after outside content the create proposes.
- Formatting, module, vet, test, build, and plan checks.

## Risks and open questions

- Jev judges the verb, kind, and name, not the payload. The mark keeps an
  injected prompt from running with trust. Its replies still reach the user,
  tagged, and can mislead.
- The gate helps only principals with the TypeSafe switch on. Others keep
  today's behaviour after outside content.
- Requested actions that score between 0.3 and 0.6 still ask after outside
  content, and so does a "yes" to the assistant's offer. The eval card
  (HAI-17) may justify a different threshold.
- Clean-turn actions now wait for Jev, up to 3 seconds and usually under one,
  before they act.
- Rejection rates were high for schedule proposals after outside content: all
  4 creates in 30 days were rejected. With the gate, wrong creates are made
  and then undone. The per-tool undo rate shows whether the gate is too loose.
- The other own-data tools stay behind Confirm after outside content until
  each is audited for text that later turns read back.
- Screening outside the broker (memory proposals, the memory review, the
  intake scan) checks the model's own proposal text, not a read, and sets
  only the 30-minute in-memory level, not the conversation's mark.
- A write made in the same model step as a list that returns a marked item
  can still be judged clean. Calls arrive separately, as in plan 0079, and
  every later step sees the conversation as outside.
