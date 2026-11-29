# 0180 — A thumbs-down on a "Done" message or a proposal card reconsiders it

Status: `in-progress`

## Context

Plan 0179 made a change made at once quiet. The user sees a "Done" message listing the change,
and the model replies with only the sentinel, so the turn sends no reply of its own.

A reaction finds its conversation through `conversation_reply_messages`, which records only the
reply chunks the conversation service delivers. The "Done" message is sent by the approval
service after delivery and is recorded only on the approval rows. A thumbs-down on it is
therefore ignored as an unknown message, and the change cannot be reconsidered. Replying to it
does not return to its conversation either.

The full eval run after plan 0179 showed this:

- `r1-reconsider-rating` errors on every trial, because its thumbs-down step finds no reply to
  react to.
- `tg2-route-change-loads-its-group` and `tg5-dentist-project-loads-projects` fail on every
  trial. They make the right call, but their reply-language check now meets an empty reply.

Extended when C3's live run of `r1` came in at 3 of 5. In the two failing trials the model
first read the film table, so the score came back as a proposal card rather than a direct
action, and the reply was quiet. A proposal card is recorded only on the approval rows too, so
a thumbs-down on it is ignored in the same way. This predates plan 0179: `r1` already errored
this way in earlier runs. The review of C1 and C2 also found that the judge cannot see a "Done"
message, so the reworded `tg2` and `tg5` rubric questions cannot be answered.

## Goal

A "Done" message or a proposal card belongs to the conversation whose request made the change
or the proposal, as that request's reply chunks do. A thumbs-down on it starts a reconsider
turn, and a reply to it returns to that conversation. The eval world reacts to it as a user
would, the judge sees it, and the three cases pass again.

## Decisions

- **Record the "Done" message as a reply of its chat request.**
  - After `SendDirectActions` the approval service records the message in one store call, which
    replaces `SetApprovalMessage` there. In one transaction it sets the records' message and
    inserts a `conversation_reply_messages` row for the chat request of the newest record shown.
    A message recorded on the rows but not as a reply, or the reverse, would let a resend credit
    the same change to a second request.
  - The store resolves the session from `conversation_requests`, so the approval package needs
    no session knowledge. A request it does not know inserts no reply row.
  - The call runs under `context.WithoutCancel`, as today, because a newer turn cancels this
    delivery. A failure is logged and does not fail the send.
  - Only chat turns act at once (`exposure.go`), and a reconsider turn never does, so every
    record shown has a chat request.
  - The alternative, a fallback in `ReplyOrigin` that looks at approval rows, was rejected:
    `reply_feedback` references `conversation_reply_messages` by foreign key, so the feedback
    could not be stored, and the reply-to switch and the negative-feedback review would still
    miss the message.
- **Everything that reads recorded replies sees the "Done" message and, with C1b, proposal
  cards.** This covers the
  thumbs-down reconsider, the switch to the replied conversation, the messages forwarded when a
  conversation is resumed in a new tab, the negative-feedback review, the reply-feedback
  metrics, and `ReplySession`, which finds the user's message a reply answers. Each of these
  treats the message as part of its conversation, which is correct.
  - The reconsider key is the request, so a 👎 on a turn's text reply and then on its "Done"
    message reports the second as already reconsidered.
  - The "Done" message is not linked to its turn's trace with `turn.RecordMessage`; only reply
    chunks are.
- **The reconsider prompt stays as it is.** It names the reply's send time, and at that time the
  session holds the turn with its tool call, which the model can find. `r1` live is the gate. If
  it fails, the fallback is a variant of the reconsider message for a "Done" message or a card,
  which `ReplyOrigin` can tell from approval rows with that message ID.
- **Proposal cards are recorded the same way** (added with C1b).
  - Each message of a bundle, its text parts and its last message with the buttons, and the
    single message of a change set, is recorded with the same one-transaction store call. All
    of them are credited to the chat request of the bundle's newest record, so one bundle has
    one reconsider key.
  - `SetDirectMessage` is generalized for this and renamed `SetShownMessage`, taking the widget
    kind; the direct, bundle and change-set paths use it. `undeliverable`, which clears a
    message to 0, keeps `SetApprovalMessage`, since a reply row needs a real message ID.
  - The proposal paths record under `context.WithoutCancel`, as the direct path does, because a
    newer turn cancels the delivery and an unrecorded card would be resent as a duplicate.
  - A recording failure keeps the proposal path's existing behaviour: `send` returns the error
    and the records stay unrecorded.
  - A proposal of an unattended run (`unattended:` request) or an offered proposal with no
    request has no chat request and records no reply row.
  - A 👎 on a pending card starts a reconsider like any reply. When the reconsider proposes
    again, its new bundle replaces the pending card, as any new bundle does today; when it
    proposes nothing, the card stays confirmable.
  - A card from a continuation or reconsider turn has a chat request too, so a 👎 on a
    reconsider's own card starts another reconsider of that turn, once.
- **No migration.** The row shape is the one reply chunks use, with `request_id` set.
- **The eval world reacts to the newest message a turn sent.** That is its last reply chunk or
  its last "Done" message, whichever came later, as the user would see them. The "Done" message
  IDs are kept outside the serialized capture, so stored results stay comparable.
- **Quiet direct actions in cases follow `k10`.**
  - `tg2` and `tg5` keep their inability guard and drop the reply-language check, which cannot
    judge an empty reply.
  - Their rubric asks about the reply and the "Done" message together.
  - `r1` is unchanged: once the eval world can react to the "Done" message, its steps hold.

## Approach

C1, C2 and the first live run are done. C1b and C2b were added when the live run and the final
review came in.

1. **C1 Record the "Done" message** (Jev: complex 0.80).
   - Task: the repository method and its SQLite implementation, as decided. Call it from
     `sendDirect` after each "Done" message, in place of `SetApprovalMessage`, with the newest
     record's request.
   - Files: `internal/approval/approval.go` (the repository interface), `internal/approval/direct.go`,
     `internal/store/sqlite/approvals.go`, and their tests.
   - Acceptance, as integration tests over real SQLite and the conversation service:
     - after a quiet direct action, a thumbs-down on its "Done" message starts a reconsider turn
       on the same conversation;
     - a reply to the "Done" message returns to that conversation;
     - a second thumbs-down on the same "Done" message reports the reconsider as already done;
     - a request the store does not know still records the message on the records and inserts
       no reply row;
     - when the recording fails, the "Done" message is still sent and the failure is logged.
2. **C2 Eval world and cases** (Jev: simple 0.51, below the threshold; taken as simple because it
   copies `k10`'s quiet-reply pattern and the capture's existing message IDs; after C1, whose
   reply row its eval test needs).
   - Task: the eval chat records the message ID of each "Done" message, and the last-reply ID
     takes the newest of reply chunks and "Done" messages. Update `tg2` and `tg5` as decided.
   - Files: `internal/eval/chat.go`, `internal/eval/play.go`, the two case files, and a test
     beside the existing eval world tests.
   - Acceptance: the case shape tests pass. An eval test with the Pi fixture shows that a
     `thumbs_down` step after a quiet direct action reacts to the "Done" message and starts a
     reconsider.
3. **C1b Proposal cards** (Jev: simple 0.50, below the threshold; taken as complex because it
   changes two send paths with different error handling and needs Telegram-level tests).
   - Task: the generalized, renamed store call, used by `sendDirect`, `send` and `sendChanges`
     for every message they record, under `context.WithoutCancel`, credited to the bundle's
     newest record's request, as decided.
   - Files: `internal/approval/approval.go`, `internal/approval/direct.go`,
     `internal/store/sqlite/approvals.go`, `internal/telegram/act_integration_test.go`, and
     their tests.
   - Acceptance, as integration tests over real SQLite and the fake Telegram server:
     - after a quiet turn whose change came back as a proposal, a thumbs-down on its card starts
       a reconsider turn on the same conversation;
     - a reply to a card returns to that conversation;
     - a proposal of a scheduled run, and an offered proposal with no request, record no reply
       row;
     - a bundle split over several messages records each of them against one request, and a 👎
       on a second part of the same bundle reports it already reconsidered;
     - the change-set path records its message;
     - a recording failure returns the error and leaves the records unrecorded;
     - a reconsider that proposes again replaces the pending card, and one that proposes nothing
       leaves it confirmable.
4. **C2b Eval world and judge** (Jev: complex 0.40, below the threshold; taken as complex
   because it changes the judge's fenced material and the eval world's wait; after C1b).
   - Task:
     - `waitIdle` waits through the store's `UnsentDirectApprovals`, with the case clock's
       current time and thread 0, instead of its own copy of that query, so a record that will
       never be sent cannot hold a trial. Its existing wait for a pending proposal's card stays
       as it is.
     - The last message a `thumbs_down` reacts to also counts proposal cards (`Offers` already
       carry their message IDs).
     - Each cassette step carries its "Done" message texts, and the judge's material shows them
       in both scopes, fenced like the rest. A reply-scoped question grades the last step with a
       reply, a "Done" message or a card. An older cassette has no "Done" texts; its quiet
       step with only a card is now graded as well, as in a new one.
     - The judge's instructions do not change, so its prompt SHA-256, and the labels the
       operator has given, stay valid.
     - Rename `lastReplyID`/`lastReply` to `lastMessageID`/`lastMessage`, and update the stale
       comments and the error text in `waitIdle` and `react`.
   - Files: `internal/eval/chat.go`, `play.go`, `runner.go`, `judgematerial.go`, and their
     tests.
   - Acceptance:
     - a `thumbs_down` after a quiet turn with a proposal card reacts to the card and starts a
       reconsider;
     - the world test asserts the reacted message has a reply origin;
     - the judge's material for a step with a "Done" message shows its text, in reply and in
       session scope, and a reply-scoped question reaches a last step that has only a "Done"
       message;
     - the judge prompt's SHA-256 is unchanged.
5. **C3 Live checks, documentation and landing** (orchestrator; after C1b and C2b).
   - Task: run `r1`, `tg2`, `tg5` and `k10` live, five trials each; each passes at four of five
     or better. Judge that run and read the verdicts on the
     `tg2` and `tg5` rubric questions. Update `docs/architecture.md` where reactions,
     reply-feedback metrics and direct-action replies are described. Land, wait for green CI,
     and deploy with the operator.

Waves: C1, then C2, then C1b, then C2b, then C3.

## Files affected

- `internal/approval`: the repository interface, `sendDirect`, `send` and `sendChanges`.
- `internal/telegram`: the integration tests.
- `internal/store/sqlite`: the new insert.
- `internal/eval`: the chat capture, the last message a reaction lands on, `waitIdle`, the
  cassette step and the judge's material.
- `evals/cases`: `tg2`, `tg5`.
- `docs/architecture.md`.

## Validation

- Formatting, vet, build, module tidiness, the full test suite with and without the race
  detector, and `scripts/check-plans`.
- The live eval cases of C3.
- In Telegram, by the operator: a thumbs-down on the "Done" message of a change made at once,
  and on a proposal card after a quiet reply, starts a reconsider.

## Risks and open questions

- A "Done" message that shows records of more than one request is credited to the newest one.
  This happens only when an earlier turn's message was not sent and a newer turn sends it.
  The reply row's time is the send time, so a reconsider of such a message points the model at
  the newer turn.
- Resuming a conversation in a new tab forwards its messages there, so its "Done" messages and
  cards are now forwarded too. A forwarded copy has no buttons and does not follow a later
  Confirm or Undo; the original keeps them. A widget message may not forward; a failed forward
  is already reported as history unavailable.
- A card resent by the sweep after a failed delivery gets the later send time, so its
  reconsider points the model at that time.
