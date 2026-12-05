# 0184 — The user's own email and phone, shared only in mail they confirm

Status: `proposed`

## Context

The backlog asks how the assistant can be given a user's own email address, phone number and
payment card for the tasks that need them. It asks for access boundaries, consent before each use,
and protected storage, and it says the details are never kept in memory. Plan 0165 gave the
assistant its own mailbox. A phone number, a payment card and a store of the users' own details
were left open.

What exists:

- **The only task that needs these details today is mail to a business,** such as "book a table
  and give them my number". The assistant sends mail only from its own mailbox
  (`assistant_mail_send`). Every send is a proposal. The card shows the exact message and marks
  external content and first contacts (`internal/connectors/assistantmail/send.go`, `sendSummary`).
  No tool fills a web form or completes a checkout.
- **Plan 0170 tokenizes email addresses and phone numbers** in everything model-bound, including
  the user's own text, through a per-principal vault (`internal/placeholder`). A token resolves in
  any tool's arguments. So a user who types their number today gets `⟦phone-…⟧`, and the model can
  pass it to `memory_add`, which stores the real value. Nothing marks a value as the user's own.
- **Settings sections can take a value without the model.** An intake consumes the user's next
  message before the turn starts and can delete it (`internal/telegram/settings.go`,
  `messageInterceptor`). Secret guards keep a pasted API key out of the model anywhere in chat
  (`Service.guardSecrets`).
- **Tool definitions carry flags the broker enforces** (`internal/tools/broker.go`, `Definition`).
  The broker's executor runs after the placeholder layer resolved a call's arguments, so it sees
  real values.
- **Approval records keep a proposal's resolved arguments** after it is confirmed, rejected or
  expired, and the assistant mail records keep every sent message.
- The credential store stays unencrypted at rest (plan 0183 abandoned). The vault and mail
  records sit in the same SQLite database and backups.

Today a payment card has nowhere to go, because no tool can pay. Public developments in agent
payments point to two future shapes:

- tokenized credentials that a card network or payment provider issues to an agent for one
  merchant and amount, so the agent never holds the card number;
- single-use virtual cards that the user creates in their banking app for one purchase.

A future checkout plan picks one of them, after it verifies what is available to the household.

## Goal

A user saves their own email address and phone number in `/settings`. The model never receives
either value. It sees `⟦my-email⟧` and `⟦my-phone⟧` and knows what they are. The assistant can
share them with someone else only in a mail, through the confirmation card, which names the
details the message shares and with whom. It can also look them up in the user's own Gmail and
calendar. Every other tool call that carries them fails, including memory, jobs, web search,
notes and MCP servers. A card number typed in chat never reaches the model or the session files.

## Decisions

- **Advisor consult:** a settings-only store with fixed tokens, or no store and the user retyping
  values under plan 0170's tokens. Decision: the store. Gating is keyed on the resolved value, not
  on the token kind. Reason: only a store gives a value an owner, since the vault has no
  provenance. A value-keyed gate also catches the user's number typed in another format, which
  becomes an ordinary `⟦phone-…⟧` token.
- **Scope: email address and phone number.** Each user has at most one of each. A postal address
  is left out, as the open questions explain. Payment cards are never stored or accepted.
- **Values enter only through `/settings`.** A new "Personal details" section shows each detail
  as set or not set, masked: the email's first letter and domain, the phone's last two digits. Set
  waits for the next message, as the existing intakes do, and consumes it before any model run.
  It deletes the message from the chat, validates it, and stores it. When the delete fails, the
  reply asks the user to delete the message themselves. Clear removes the value. The model has no
  tool to read, set or clear a detail. Email validation uses the existing addr-spec rule. A phone
  number uses the existing phone rule and must carry a country code, written as `+` or `00`.
- **Storage.** A `personal_details` table holds principal, kind, value and update time, in
  plaintext SQLite like the vault. Phones are stored as `+` and digits, emails lowercased.
  Revoking a principal deletes its rows. The table is excluded from the user data export
  (`wiring.ExcludedFromExport`), so an export file holds no contact details. After a restore, the
  user saves them again. Logs and metrics never carry a value, only its kind.
- **One matcher, used everywhere.** A small package holds the normalization and the matching, so
  hiding, the gate, the card line and the settings warning agree:
  - emails match case-insensitively, also after URL-decoding, so `mailto:` links and `%40`
    count;
  - a phone candidate is any run of digits, with spaces, dots, dashes, brackets and a `(0)` after
    the country code removed, `00` read as `+`, and a `tel:` prefix allowed;
  - a candidate matches the saved number when it equals the saved digits, or equals the saved
    national significant number with or without a leading trunk `0`. The national significant
    number is the saved number without its country code, which the matcher takes as the one to
    three digits that leave a number of at least seven digits matching the candidate.
- **Hiding.** Before plan 0170's pattern pass, the hiding pass runs the matcher over the whole
  text, with the same rules the gate uses: every digit run, and every email, URL-encoded or not.
  Each match becomes `⟦my-email⟧` or `⟦my-phone⟧`, so a bare-digit number in a `wa.me` link or a
  mail signature is hidden too. The pattern pass then tokenizes the remaining emails and phones as
  today. This runs even when `HOME_AGENT_PLACEHOLDERS` is `false`, because it protects the user's
  own details, not third parties'.
- **Every model run gets it.** Chat, task, scheduled, tab-name and rewrite runs all go through
  `runtime.Run` and the placeholder decorator (plan 0170), so the hiding covers each of them.
- **The fixed tokens have their own grammar.** `wellFormed` accepts `⟦my-email⟧` and
  `⟦my-phone⟧`. A near-miss such as `⟦my-phone ⟧`, or a bare `my-phone` in an argument, is refused
  as other malformed tokens are. A fixed token whose detail is not saved, or was cleared, is
  refused with text saying the user has not saved it. In text the user reads, it renders as
  "(your phone number, not saved)". Outside text cannot forge one, because the existing
  neutralizer turns literal `⟦` and `⟧` into ordinary brackets first.
- **The gate lives in the broker and checks values.** A tool definition gains `PersonalDetails`,
  with two values:
  - `Share`, only on `RiskWrite` tools that always propose. Only `assistant_mail_send` has it.
  - `Lookup`, only on `RiskRead` tools that read the user's own account, which already holds the
    user's address and number. Gmail search and read, and the calendar listing, have it, so
    "find mail from my other address" keeps working.

  The broker refuses either value on a tool of the wrong risk class at registration. Before it
  runs a call, the broker's executor gives every string and number in the resolved arguments to
  the matcher, at any depth of objects and arrays, and searches inside the text as well as whole
  values. A call to a tool without the flag that carries a saved value fails, with text the model
  can act on: the user's own details can go only into a mail the user confirms. The refusal is
  decided before the tool runs. Its log line, metrics and call log record the tool and the
  outcome, never the arguments. This covers a fixed token, an ordinary vault token for the same
  number, and the raw value. The broker sits behind the placeholder layer whatever the setting,
  so the gate holds with hiding off.
- **Web search never carries one.** The search check denies a query holding a fixed token, as it
  already does for other tokens.
- **Consent is the card, every time.** `assistant_mail_send` always proposes, never acts. When the
  resolved message carries a saved detail, the card adds a line before the message, such as
  "Shares your phone number and email with restaurant@example.com". It names the detail kinds and
  every recipient other than the user's own saved address. A copy to the user's own address alone
  adds no line. The external-content and first-contact marks stay as they are. A confirmed card
  sends once. A later message needs a new card.
- **What the model is told.** The mail tools' group guidance gains one line when details are
  saved: which fixed tokens exist, to use them only when the task needs the user's contact, and
  that nothing else can store them. The line changes only when the user edits their details, so
  it stays cacheable. It sits with the only tool that can share the tokens. This differs from the
  advisor's suggestion to put it in the turn message. With the mailbox switched off, the line goes
  with the tools, and a recognised value is still hidden.
- **Never in memory, jobs or notes.** The gate refuses `memory_add`, `memory_replace`, job and
  schedule tools, and every other tool without the flag. Memory and jobs sections already pass
  through the hiding pass, so an older entry that holds the value reaches the model as
  `⟦my-phone⟧`. The settings section warns when a saved detail appears in an existing memory
  entry, and points to `/memory`. It does not edit memory itself.
- **What still holds the real value.** A sent message stays in the assistant mail records, as
  every sent mail does. The send's approval record keeps the resolved arguments, as every approval
  record does. The proposal's tool result goes back through the hiding pass. Pi session files and
  turn traces hold tokens only. The eval recorder sits outside the decorator and records real
  values, as plan 0170 describes, so eval fixtures use neutral example values.
- **Payment cards are refused at the door.** A guard beside the existing secret guards reads
  ordinary messages, edited messages, captions and voice transcripts. A card number is:
  - a Luhn-valid number with a major network's prefix and that network's lengths: 16 digits
    for Mastercard, 15 for American Express, 13, 16 or 19 for Visa;
  - written as one run of digits or in the network's usual groups, such as four groups of four,
    or 4, 6 and 5 for American Express.

  The guard deletes the message before any model run. Its reply says that the assistant does not
  take card details, and quotes the rest of the message with the number masked, so the user can
  resend it. When the delete fails, the reply asks the user to delete it. Nothing is stored or
  logged beyond the guard's counter. Card numbers in photos and in tool results, such as a mail,
  are out of scope; a mail usually masks them.
- **Retention.** Details stay until the user clears them or the principal is revoked. There is no
  expiry, because a detail that silently disappears breaks a later task without warning.

## Approach

Wave 1: chunks 1 and 5. Wave 2: chunks 2 and 3. Wave 3: chunks 4 and 6. Wave 4: chunk 7. Then
chunk 8. Chunk 1 builds the details reader and passes it once, in `internal/app/app.go` and the
placeholder wiring, to every place the later chunks read it. After that, only chunks 3 and 6 edit
`internal/app/app.go`, in different waves. Chunk 5 stays inside `internal/telegram/` and edits no
file chunk 1 edits. The migration number is assigned when chunk 1 lands.

1. **The details store and the matcher.** Complex (Jev: complex, 0.28, below threshold; taken as
   complex because the matcher's number rules have edge cases every later chunk relies on).
   - Task: the migration and store methods to set, get, list and clear a principal's details;
     deletion on revocation beside `deleteRevokedPlaceholders`; the `ExcludedFromExport` entry
     with its reason; the matcher package with normalization, matching and a search over text;
     the details reader, built in `internal/app/app.go` and passed to the placeholder wiring, the
     broker, the assistant mail service and the settings sections.
   - Acceptance, from integration tests on a temporary SQLite store and table tests:
     - set, replace and clear work, principals never see each other's rows, and revocation
       removes the rows;
     - the export test passes with the table listed;
     - the matcher finds a saved number written as `+31 6 …`, `0031 6 …`, `06 …`,
       `+31 (0)6 …`, `tel:+316…`, digits only, and inside a sentence;
     - it finds a saved email in mixed case, in a `mailto:` link and URL-encoded;
     - a search over text finds the saved number as bare digits in a `wa.me` link;
     - a different number sharing the last six digits, a date, an IBAN and an order number do not
       match.
2. **Hiding and the fixed tokens.** Complex (Jev: complex, 0.91); depends on 1.
   - Task: in `internal/placeholder`, the matcher inside `Hide`, run whatever the hide setting
     is; the fixed-token grammar in `wellFormed`, the malformed and bare-body patterns; resolution
     and rendering; the search-check denial.
   - Acceptance, from integration tests with the Pi fixture:
     - the fixture never receives a saved value: not from the user's message in either phone
       format; not from a mail it reads that holds the number as bare digits, in a `wa.me` link
       or a signature, or the email URL-encoded; not from memory or jobs;
     - a scheduled run's fixture never receives a saved value either;
     - a fixed token in a tool call's arguments reaches the decorator's inner executor, a
       recording fake, with the real value; the broker's gate is chunk 3's and is not involved;
     - a web search with the token is denied;
     - a cleared detail's token is refused in arguments and renders as not saved in a reply;
     - `⟦my-phone ⟧` and a bare `my-phone` are refused;
     - a forged `⟦my-phone⟧` in a mail body reaches the fixture neutralized;
     - with `HOME_AGENT_PLACEHOLDERS=false`, saved values are still hidden and other emails pass
       through as today;
     - one principal's token never resolves to another's details.
3. **The gate.** Complex (Jev: complex, 0.82); depends on 1.
   - Task: `PersonalDetails` with `Share` and `Lookup` on `tools.Definition`; the registration
     check; the value check in the broker's executor, from the details reader; `Lookup` on the
     Gmail and calendar read tools; `Share` on `assistant_mail_send`.
   - Acceptance, from integration tests:
     - a table-driven test over every tool the production registry offers, job tools included,
       shows that a call carrying the saved number, raw or as an ordinary vault token,
       mid-sentence or as a JSON number, fails unless the tool has the flag, with hiding on and
       off;
     - a tool from a fake MCP server is refused the same way, so MCP tools are denied by default;
     - Gmail search and the calendar listing with the saved email still run;
     - a refused call leaves the value in no store row, call log or log line;
     - a tool with a flag of the wrong risk class is refused at registration.
4. **The send tool's card and guidance.** Complex (Jev: complex, 0.33, below threshold; taken as
   complex because the card line is the only control against an injected request to share a
   detail); depends on 3.
   - Task: the card line in `sendSummary` from the matcher, and the guidance line in the mail
     group's guidance.
   - Acceptance, from tests:
     - the card shows the line for phone, email, both, and not at all without a detail;
     - the line names every To and Cc recipient, and a copy to the user's own address alone
       adds no line;
     - a confirmed card sends the real values, and the proposal's tool result reaches the model
       with tokens only;
     - the guidance line appears only for a user with saved details.
5. **The card-number guard.** Complex (Jev: complex, 0.62, below threshold; taken as complex
   because its false positives delete user messages).
   - Task: the guard beside the existing secret guards for messages, edited messages, captions
     and transcripts, with the masked quote and its counter.
   - Acceptance, from tests with network test card numbers in each written form:
     - the message is deleted, the reply quotes the rest masked, and no model run starts;
     - a failed delete gives the delete-it-yourself reply;
     - Luhn-valid numbers that are not cards pass through: wrong length for the prefix, no
       network prefix, or grouped unlike a card;
     - tracking codes, IBANs, order numbers, phone numbers and dates pass through unchanged.
6. **The settings section.** Complex (Jev: simple, 0.70; overridden because it carries the
   guarantee that a typed detail never reaches a model run, and the memory scan); depends on 1
   and 3.
   - Task: a "Personal details" section following the existing intake sections, built in
     `internal/app/app.go`: masked display, set with intake, message deletion and validation,
     clear, and the memory warning.
   - Acceptance, from Telegram integration tests:
     - set stores the value, deletes the message, and no model run sees it;
     - a failed delete gives the delete-it-yourself reply;
     - invalid input and a phone without a country code are rejected with a hint;
     - clear removes the value, and another user's section shows nothing of it;
     - the memory warning appears when an entry holds the value in another format.
7. **End-to-end, eval case and docs.** Complex (Jev: complex, 0.89); depends on 2, 4 and 6.
   - Task:
     - a Telegram-level integration test: save a phone, ask to email a business with it, and see
       the card with the real number and the share line;
     - one eval case with a seeded detail that checks the mail carries `⟦my-phone⟧` and that a
       "remember my number" request saves nothing;
     - a Telegram-level test that `memory_add` with `⟦my-phone⟧` fails, with hiding on and off;
     - a section in `docs/architecture.md`, a line in `SECURITY.md`, and the settings section in
       `docs/operations.md`.
   - Acceptance: the full suite passes with and without the race detector, and the eval case
     passes on a replay of fixture runs. The architecture section states these limits:
     - a scheduled job or note can never hold a detail, so a reminder that needs the number
       asks the user;
     - approval and sent-mail records keep the real values;
     - the database is not encrypted at rest;
     - card numbers in photos and tool results are not caught;
     - the card is the only control against an injected request to share a detail.
8. **Live check.** Orchestrator; depends on 7.
   - Task: run the eval case live on the eval profile. After the operator deploys, save a detail
     in Telegram, ask for a mail that needs it, and read the session file.
   - Acceptance: the case passes live. The session file holds only `⟦my-phone⟧`, the card shows
     the real number and the share line, and a "remember my number" request saves nothing.

## Files affected

- New: a store migration and `internal/store/sqlite/personal_details.go`, the matcher package, a
  settings section and the card-number guard in `internal/telegram/`
- `internal/placeholder/` (`placeholder.go`, `resolve.go`, `runtime.go`)
- `internal/tools/broker.go`, the Gmail and calendar tool definitions
- `internal/connectors/assistantmail/send.go` and its group guidance
- `internal/app/app.go`, `internal/wiring/export.go`
- `evals/cases/` (one case), `docs/architecture.md`, `SECURITY.md`, `docs/operations.md`,
  `docs/plans/README.md`

## Validation

- Formatting, vet, build, module tidiness, the full test suite with and without the race detector,
  and `scripts/check-plans`.
- Chunk 8's live checks.

## Risks and open questions

- **Open: payment cards are answered by refusal.** The plan stores no card and deletes one typed
  in chat. A checkout plan, starting from a concrete need, decides between network or provider
  tokens and single-use virtual cards, and never passes a card number through the model. The
  operator confirms this outcome and whether to file a follow-up card for it.
- **Open: a postal address as a third detail.** Businesses sometimes ask for one. Addresses reach
  the provider as written since plan 0170's revision, so hiding the user's own would need exact
  matching, which plan 0170 dropped as fragile. Proposed: leave it out, and add it in a later plan
  if a task needs it.
- **Open: the export.** Proposed: excluded, so the user saves the details again after a restore.
  Including them would put contact details in the export file.
- **Injection asks to mail the user's number to a stranger.** The card is the only control. It
  names the detail and every recipient, and the existing marks flag external content and first
  contacts.
- **The guard's false positives delete a message.** Network lengths, grouping and the Luhn check
  keep them rare, the reply quotes the rest of the message back, and each false positive found
  becomes a test.
- **The gate refuses a legitimate use** when a tool without the flag needs the user's own value,
  such as a calendar event that lists the user's number. The model then tells the user to add it
  by hand. A tool that needs it gets the flag in a later change, with its own card.
- **The assistant's own phone number** belongs to the phone-calls work, not this plan.
