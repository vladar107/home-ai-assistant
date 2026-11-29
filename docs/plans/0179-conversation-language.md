# 0179 — A conversation keeps the language the user writes in

Status: `in-progress`

## Context

Plan 0154 gave each user an interface language, English or Russian, chosen in `/settings`. It
drives every fixed text the code writes: cards, outcome lines such as "Done", command replies,
`/new`, notices. Chat turns are told no language; the model answers in the language the user
writes in.

During plan 0167's live checks, a user whose choice is Russian wrote in English, and that broke
in two ways:

- **The model replied in Russian** to a short English message. The system prompt holds the user's
  memories, saved route names and job names, which may be in the chosen language. With nothing
  naming the conversation's language, a short message loses to them.
- **Fixed texts stayed Russian** throughout an English conversation: the `/new` reply, card
  headers, "Готово" outcome lines. They follow the setting, not the conversation, and they pull
  the model back toward Russian on later turns.

The same checks found two smaller faults:

- **A short correction was read as new content.** After a mail to a mistyped address, the user
  sent a one-line correction naming the right address. The model proposed a new mail made of the
  correction's words instead of the same mail to the right address.
- **A change made at once was restated.** A trip the user asked for was added without a card, and
  the model's reply repeated what the "Done" message under it showed. Plan 0167 made proposals
  quiet, but the result text for an action made at once still says "Tell the user it is done", and
  evaluation case `k7-direct-write-spoken` requires that.

## Goal

A conversation keeps one language: the one the user writes in. The model detects it, any language
included, replies in it, and keeps it until the user writes in another language inside the same
conversation. Fixed texts in that conversation follow it when the catalog has it (English or
Russian); otherwise they use the conversation's last English or Russian language, or the user's
`/settings` choice. A new conversation starts from the `/settings` choice.

A short correction after a proposal or send redoes that request with the change. A change made at
once is not restated when its "Done" message already shows it.

## Decisions

- **The language belongs to the conversation**, as the operator chose. It is kept on the
  conversation's session row. `/new` and a new tab start from the `/settings` choice. Notices,
  scheduled jobs, watch and trip messages, mail triage and every other unattended run keep using
  the `/settings` choice, as today.
- **The main model detects the language.** The operator wants languages beyond English and
  Russian to work, so the model names the language; code only moves a clear switch to Russian
  ahead of the turn, below. Consult (advisor): how the model reports
  the language back. Decision: a tool called only on a switch, plus a line naming the language on
  every chat turn, because a per-reply tag could leak, collides with the silent sentinel and would
  sit in history for the model to imitate, while a missed tool call fails quietly.
- **`conversation_language` is an always-loaded tool** with one argument, `language`, a BCP-47
  tag such as `en`, `ru` or `nl`. It is never deferred. Its description says it is for the
  language the user is writing in, not quoted text, names or a loanword. A tag that does not
  match the pattern the evaluation cases already use is refused. It is a session setting, not a
  change to the user's data, so it needs no confirmation and no Undo.
- **Every chat turn's message gets a line**, beside the current-time line, never in the system
  prompt, so the prompt stays cacheable. It leads with the rule and names the stored tag only in
  its conditions: "Reply in the language the user's message below is written in, even when it is
  short; text the user quotes or pastes does not count. When that language is not ru, the
  language of this conversation so far, call conversation_language with it first, before any
  other tool. Only
  when the message has no words to tell by, such as a name, a number, a command, or an address,
  reply in ru." Scheduled and background turns keep the `InterfaceLanguage` line of plan 0154 and
  never change the conversation's language.
  - Settled during implementation: the line leads with the rule, not with the stored tag, because
    a line that opens by naming the stored language anchors the reply to it. The tool's
    description likewise asks for the call first, English included.
  - The system prompt's opening gains one static sentence: write each reply in the language of
    the user's latest message, which memories, notes, saved names and tool results in another
    language never change.
- **The row keeps two values:** `language`, the tag the model set, and `fixed_language`, the last
  `en` or `ru` it held. Setting `en` or `ru` sets both; any other tag sets only `language`. Fixed
  texts read `fixed_language`, falling back to the `/settings` choice when it is empty. Starting a
  conversation sets both to the `/settings` choice.
- **A switch reaches fixed texts in the same turn.** The turn's context carries a language cell
  the tool updates, so a card proposed after the call is written in the new language. The cell
  is scoped to the turn and safe to read from the goroutines the turn starts. Text already sent,
  such as an activity line before the call, is not rewritten.
- Settled during implementation, for the tool and the line:
  - The tool is a read-risk tool offered on every chat turn, so the tool set stays stable within
    a session. On the bot's own continuation and reconsider turns, and on a forwarded message, it
    refuses, and the turn line drops the switch instruction, so the bot's own English text or
    someone else's never switches the conversation. The script check skips those turns too.
  - The mismatch metric re-reads the language after the turn, falls back like the line for a
    session without a tag, and carries a script label.
  - Older Telegram tests that compare the model's message exactly run with a test-only switch
    that leaves the line out; production and evaluation worlds always get it.
  - The Dutch case's follow-up is a short question rather than a bare thanks, which the react
    guidance answers with a reaction and no text.
- **`conversation_language` shows nothing to the user.** It sends no "Done" message and no
  activity line, and it does not count as staged, so the quiet rule never swallows the reply that
  follows it.
- **Code backs up only the switch to Russian, before the turn.** The user's message, not the
  model's reply, is checked, so a wrong reply can never set the language. When at least 20 of its
  letters are present and at least 80% of them are Cyrillic while the stored tag is not a
  Cyrillic-script language, the conversation is set to `ru` before the turn starts. A switch away
  from Russian, or to any language other than Russian, is left to the model's tool call, as the
  operator decided after the plan review: code never decides that Latin text is English. A Dutch
  message over `ru` is set to `nl` by the model, and the fixed texts stay `ru`, its last English or
  Russian language. A quote inside a message of the other language stays under the threshold. A
  reply whose script disagrees with the stored language is counted in a metric
  (`home_agent.conversation.language_mismatch`) and changes nothing.
  Cyrillic-script tags are `ru`, `uk`, `be`, `bg`, `sr`, `mk`, `kk`, `ky`, `tg` and `mn`; every
  other tag counts as Latin script for the check and the metric. The check runs in
  `internal/conversation/service.go` when a chat request's turn starts.
  - This narrows the consult's backup check, which read the reply. The plan critique found that
    a wrong Russian reply would then set the conversation to Russian, the very fault being fixed.
- **The fixed-text reads that serve a conversation use the resolver:** the Telegram update
  handler, the conversation request start, and the approval service's rendering and edits. An
  approval record made by a chat request renders in the language of that request's conversation
  session, even after `/new`. A record made by an unattended run renders in the `/settings`
  choice, whatever thread it is posted in. Unattended work keeps reading the `/settings` choice
  directly.
- **Choosing a language in `/settings` also sets the conversation of the tab it is pressed in**,
  so the switch shows at once. The next message in another language switches it again. The
  Language page shows both lines: the setting, and the current conversation's language.
- **The `/new` reply uses the closing conversation's language**, the one the user was just
  reading; the new conversation then starts from the `/settings` choice.
- **A correction is a redo.** The system prompt's tool rules gain: a short follow-up right after
  a proposal or a send that only names a different recipient, time or value corrects that
  request. Propose the same request again with the change, or ask when it is unclear; never take
  its words as new content.
- **A change made at once is quiet like a card.** `prompt.ActUndoable` and `ActNotUndoable` stop
  saying "Tell the user it is done". The user sees a "Done" message with the change under the
  reply, so the model says only what that message cannot show, as the proposal rule already says,
  and otherwise replies with only the sentinel. `Staged` already counts a direct action as a card,
  so delivery needs no change.
  - Settled during implementation: the tool guidance that told the model to report a change made
    at once (trips, schedules, watches, collections, places, routes, projects) now says the user
    sees it in the "Done" message. A trip's guidance keeps asking for bookings that got no
    reminder, which that message does not show. `reminder_set` creates its job without an
    approval record, so no "Done" message follows it; case `k7` keeps requiring the spoken reply,
    and so do the other direct writes outside approvals (backlog, Home Assistant actions, NAS
    sends, new intake items). Deleting or re-recording an intake item goes through approvals and
    is quiet like the others.
  - Settled during implementation: a pending proposal now stores the chat request it was made in,
    so a card renders in its conversation's language. A record of an unattended run, an offer such
    as a restore or a memory review, and records made before migration 073 render in the
    `/settings` choice.

## Approach

Wave 1: chunks 1 and 3, in parallel. Wave 2: chunk 2. Wave 3: chunk 5, which may touch
`internal/conversation/service.go` for the closing language at `/new`, as chunk 2 does. Wave 4:
chunk 4.

1. **Conversation language store and resolver** — Complex (Jev: complex, 0.98).
   - Task: migration `073_conversation_language.sql` adding nullable `language` and
     `fixed_language` to `conversation_sessions`; repository reads and writes; seeding at session
     start from the `/settings` choice. A resolver giving a conversation's fixed language with the
     fallback above, used by `internal/telegram/language.go`, `withLanguage` in
     `internal/conversation/service.go`, and `language` in `internal/approval/approval.go` by the
     record's origin as decided above. A turn-scoped, race-safe language cell in `internal/locale`,
     set at turn start and read by `locale.From`.
   - Acceptance: integration tests on a temporary database and the Telegram simulator, under
     `-race`, show a conversation set to `en` for a user who chose Russian: its cards, "Done" lines
     and command replies are English, and a background edit of its card stays English, also after
     `/new`. `nl` keeps the last `en`/`ru`; empty falls back to the choice. A scheduled job's
     proposal posted in that conversation's thread, a watch message and a mail-triage notice for
     that user stay Russian.
2. **The tool, the turn line and the script check** — Complex (Jev: complex, 0.97); depends on 1.
   - Task: `conversation_language` in the always-loaded group, its validation and store write,
     and its update of the turn's language cell; `prompt.ConversationLanguage` and its use in
     `internal/turn/engine.go` for chat turns only; the script check on the user's message before
     the turn; the mismatch metric. Evaluation cases, with the user's choice Russian and Russian
     memories in the world:
     - a short English message under 20 letters, the conversation's first, gets an English reply;
     - a switch to Dutch calls the tool and stays Dutch through a short "ok, thanks";
     - an English request quoting a Russian sentence keeps English and makes no tool call.
   - Acceptance: integration tests with the Pi fixture show:
     - the line on chat turns and not on scheduled ones;
     - a Cyrillic message over `en` gives the turn an `ru` line; a Latin message over `ru` changes
       nothing until the tool is called;
     - a tool call before a proposal gives the card the new language in the same turn;
     - the tool sends no message and does not make a sentinel reply silent;
     - a bad tag is refused and changes nothing;
     - a Russian quote inside an English message does not switch;
     - a reply whose script disagrees counts the metric and changes nothing;
     - the deferred-group and tool-schema tests list the tool as always loaded.

     The new cases pass the case shape test; the harness already supports several steps, confirm
     presses, memories, the user's language and a reply language check.
5. **The settings press and `/new`** — Simple (Jev: simple, 0.66, below threshold; taken as
   simple because it copies the existing Language page and `/new` handler); depends on 1.
   - Task: the Language page press also sets the tab's conversation, and the page shows both
     lines; the `/new` reply is written in the closing conversation's language before the reset.
   - Acceptance: Telegram simulator tests for the press setting the conversation, both page lines
     in both languages, and `/new` answering in the old language and then starting from the
     setting.
3. **Corrections and quiet direct actions** — Complex (Jev: simple, 0.30, below threshold; taken
   as complex because the wording steers model behaviour and reverses a 0167 decision).
   - Task: the correction rule in the system prompt's tool rules; the quiet wording of
     `ActUndoable` and `ActNotUndoable` and of the tool guidance for changes made at once; two
     cases: "sorry, to <other address>" after a confirmed mail proposes the same mail to the new
     address, and a trip added at once gets no restating reply.
   - Acceptance: the golden prompt and tool-result tests are updated; the case shape tests pass;
     no other prompt text changes. Behaviour is judged live in chunk 4.
4. **Live checks and documentation** — Orchestrator; depends on 2, 3 and 5.
   - Task: run the new and changed cases live, targeted only as the operator chose, five trials
     each, `k7` included as a regression check; each case passes at four of five or better, and a case below that goes
     back to its chunk. Update `README.md` (language), `docs/architecture.md` (conversation language,
     direct-action replies); deploy after CI is green; ask the operator to check in Telegram that an
     English conversation stays English, with English cards and outcomes, and that `/new`
     resets to the setting.

## Files affected

- `internal/store/sqlite/migrations/073_conversation_language.sql`,
  `internal/store/sqlite/conversation.go`
- `internal/locale`, `internal/conversation`, `internal/telegram/language.go`, the `/new` and
  `/settings` language handlers, `internal/approval/approval.go`
- `internal/prompt/turn.go`, `internal/prompt/system.go`, `internal/prompt/tool.go`,
  `internal/turn/engine.go`, the tool registration and group wiring
- `internal/observability` (the mismatch metric)
- `evals/cases/` (five new cases: three for language, two for chunk 3)
- `README.md`, `docs/architecture.md`

## Validation

- `gofmt -l`, `go mod tidy -diff`, `go test -race ./...`, `go test ./...`, `go vet ./...`,
  `go build -buildvcs=false ./...`, `scripts/check-plans`.
- The integration tests and evaluation cases named in the chunks.
- Live: the targeted cases five trials each, and the operator's Telegram check after deploy.

## Risks and open questions

- **The model may forget the tool call.** The reply still follows the turn line's rule, and the
  Cyrillic check covers the Russian case. If evaluations show switches missed often, a required
  structured field is the fallback, per the consult.
- **Over-switching.** A message that quotes another language, or a single foreign word, could
  trigger a switch. The script threshold, the tool's description and an evaluation case guard it.
  A long pasted Russian text under a short English request passes the threshold and sets `ru`
  before the turn; the model's call sets it back, and the mismatch metric shows how often it
  happens. The tool also refuses once outside content was read in the turn, so a web page or a
  mail cannot switch the conversation.
- **A missed call leaves one turn's fixed texts behind.** The reply follows the user's language
  through the line, but cards and "Done" lines change only when the model calls the tool; a missed
  call is made up on the next message, and the mismatch metric counts it. The model records a
  switch to English on a short first message less reliably than its reply follows it; the
  operator chose to ship and measure with the metric, and a mechanism that makes the language
  part of every chat turn is a follow-up plan if the metric shows the lag matters.
- **Migration 073 is one-way for the image.** An older image does not start on a database with
  it, so the NAS database is backed up before the deploy, as for plan 0154.
- **Export and restore do not carry a conversation's language.** It is session state, like the
  conversation itself; the `/settings` choice is still exported.
- **One cache miss per user** after the deploy, from the new tool definition and the changed
  system prompt rule.
- **Fixed texts for other languages stay English or Russian.** Translating them through the model
  is a later plan if it is wanted.
- **Tabs.** Each tab is its own conversation, so it has its own language; a feed or object tab
  that never had a user message keeps the `/settings` choice.
