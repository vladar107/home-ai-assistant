# 0170 — Placeholders for email addresses, phone numbers and addresses

Status: `done`

## Context

Every model run sends the model provider what the turn holds: the user's message, the memory and
jobs sections of the system prompt, and every tool result. Tool results carry other people's
personal values: senders and recipients in mail, attendees and locations in calendar events,
phone numbers in pages and messages. The provider needs none of them to reason about the turn. A
tool needs them only when the model passes one back, to reply to a sender or to plan a trip to a
location.

An agent platform described at the Podlodka AI Engineers Club ("Агентская платформа в Авито")
replaces personal values in tool results with placeholders, and maps them back on the server.
The model works with the placeholders. This plan applies that to the assistant.

What exists:

- Every model run, chat, task, scheduled, tab name and rewrite, goes through `runtime.Run` from
  `internal/turn`. `RunRequest` carries the message, the memory and jobs sections and the tool
  set, and `RunResult` carries `Response` and `Final`.
- Every tool call goes through the broker's executor, which is passed to the runtime in the tool
  set. The broker records outside content (`Run.MarkExternal` scans raw text for URLs) and has
  the TypeSafe screener read third-party results.
- Write tools create their proposals inside the provider's `Execute`, from the call's arguments,
  so a card shows whatever arguments the provider received.
- Pi sessions persist on disk and resume. Closed conversations are kept 90 days (plan 0102).
  Principals can be revoked (plan 0168), and a user's data can be exported and restored (plan
  0129).
- The parcel connector already keeps addresses out of its results. Calendar events carry a
  structured `location`.

## Goal

The model provider never receives an email address or phone number that appears in model-bound
text. It receives a placeholder instead. Calendar street addresses were hidden too until the
revision below; they now reach the provider as written. Users see real
values everywhere: replies, cards and saved records. Tools receive real values when the model
passes a placeholder back. Nothing a user can do works worse, apart from reasoning that needs a
hidden part of a value.

## Decisions

- **Revision, 2026-11-28: calendar addresses stay visible.** In the first production week,
  hiding event locations broke the assistant's core travel work. The model could not tell
  whether an event was at a place a job named, could not pick the event's town for a weather
  check, and could not rewrite an address the journey planner rejected, because it saw only a
  token. Event locations are mostly venues and offices, the same kind of public place the plan
  already left visible in map results and saved places. Decision: stop hiding addresses, keep
  emails and phones. The declared-values mechanism (`Result.Sensitive`, the calendar and trip
  scan declaring places, the address shape rule, exact-match replacement of known addresses)
  served only addresses and is removed. Address tokens already in sessions keep resolving, so
  resumed sessions still reach tools and users with real values; their vault rows expire by the
  existing 120-day prune. The bullets below that describe address hiding record the first
  version and are superseded by this one.
- **Revision, 2026-11-28: the journey planner reads "Street 15 Town, Country".** The bus
  connector's geocoder keeps only matches in a town that one of the query's comma-separated parts
  names. A calendar location written with the town glued to the street and the country after the
  comma names no town, so every match is dropped. Before the revision the model could rewrite
  such an address; a lookup must not depend on that. The rule applies only when the query's last
  comma part, normalized, is the home country: "netherlands", "the netherlands", "nederland" or
  "nl". Other countries are never dropped. Then the part before it is read with any postcode
  removed. The town is the run of digit-free words after that part's last token holding a
  digit, so "15A", "15-2", a numbered street name and a two-word town all split correctly. When
  there is such a town, the query sent to the geocoder becomes the earlier parts, the street
  part up to its house number, and the town, joined by commas, without the country. "Street 15,
  Town" ranks the right street first where the glued form can rank a similar street first.
  When there is no town, as in "Street 15, Netherlands" or "Venue, Netherlands", or the part
  starts with its number, as a town named "2e Town" does, the query is left as it is and the
  town rule judges it as today. Every other shape is untouched.
- **Revision, 2026-11-29: an address beats a stop in its own town.** The first live trip after
  the revision found the event's address but planned to a stop elsewhere in the same town:
  geocoding takes any Dutch stop in a named town first, so an exact address loses to whichever
  stop the geocoder also returned. For a public address the geocoder ranked the address first
  and a stop second, and the connector still took the stop. Decision: when the town rule applies, an `ADDRESS`
  match in the home country, in a named town, comes first if its house number, lowercased, is a
  word of one of the query's parts and the words before that number in the same part start its
  street, so "Some 15" takes "Somestraat 15" and "Van Astraat 15" never takes "Van Bstraat 15".
  An address whose street the part names in full wins over one it only starts; otherwise the
  geocoder's order decides. Without such a match the existing order runs unchanged, so stop
  names and queries without a comma behave as before.
- **Advisor consult:** where the mapping lives and how far it reaches. Decision: a per-principal
  persistent vault with bracketed tokens, applied to everything model-bound, with tokens treated
  as capabilities. The deciding reason: a per-turn map leaves dangling tokens in resumed
  sessions, and values saved through a write tool would come back raw. Fake look-alike values
  could collide with real ones and reach a recipient.
- **Token format.** A token is `⟦` + kind + `-` + a random six-character base32 suffix, plus,
  for an email, a space and the domain, + `⟧`. Examples: `⟦email-k3f7qa bank.example⟧`,
  `⟦phone-7hm2xe⟧`, `⟦address-p4tq6n⟧`. The suffix is random and stored, so a token cannot be
  guessed or enumerated. The email body is not an addr-spec, so a token whose brackets the model
  dropped can never pass as a real address. The domain stays visible, because the routine-reply
  checks (plan 0167) and ordinary reasoning about a sender's organisation need it. This is a
  deliberate partial hide: a personal domain still names its owner. The operator confirms it at
  plan approval.
- **One vault per principal, in SQLite.** A row holds principal, kind, value, suffix, and first
  and last seen. Unique indexes cover (principal, kind, value) and (principal, suffix).
  Allocation runs in a transaction and retries on a suffix clash, so concurrent turns agree. The
  same value always gets the same token, so persisted sessions stay coherent and the prompt
  prefix stays cache-stable. Rows unseen for 120 days, past the 90-day conversation retention,
  are deleted, following the store's existing prune methods. A token whose row is gone renders as
  "(hidden address)", "(hidden number)" or "(hidden place)" and never resolves. Revoking a
  principal deletes its rows. Export and restore leave the vault out, on
  `wiring.ExcludedFromExport` with its reason. The exported sections hold no tokens: plan 0129
  already excludes conversation sessions, and every record a tool writes is stored with
  resolved, real values. Restored records are re-tokenized on their next read.
- **The vault is a new store of third-party contacts in plaintext.** It sits in the same SQLite
  database and backups as the mail-derived data the assistant already keeps, under the same
  protection. It holds no more than turns already handled, but in one place.
- **Everything model-bound gets the same pass,** with no exceptions by source. This covers the
  composed message (the user's own text included), the memory and jobs sections, the tools'
  guidance, and every tool result, error text included. Emails and phones are found by pattern. Values already in the
  vault are replaced by exact match on word boundaries, longest first. Declared values are added
  to the vault, then replaced. One rule everywhere means a value the user typed, saved through a
  tool, or read in mail is the same token in every place.
- **Addresses come only from declared values.** A provider's `Result` gains `Sensitive`, a list
  of values to hide. The calendar provider declares every event location, and the placeholder
  package keeps only those that look like a street address. A street address has at least
  eight characters, a digit, a letter and a space. It is not a URL, date or time, and has a
  comma or two words besides its numbers. "Home", "Zoom", "Platform 12" and meeting links stay
  readable. When an address has a comma, the part before it is registered too, as long as it
  holds a number, because trip updates quote only that part. The trip scan, which reads the
  calendar without the calendar tool, registers event places the same way. Free-text address
  detection is not attempted, so an address inside a mail body or a web page reaches the
  provider as text.
- **Saved places and map results are not declared.** Map and place search results are public
  business addresses. Saved places are the household's own records, which the model needs for
  distance and routing. Both reach the provider as they do today. This narrows "addresses from
  structured fields" to calendar locations, and the operator confirms it at plan approval,
  together with the visible email domain.
- **Strict patterns.** An email is a standard addr-spec with a dotted domain. A phone starts
  with `+` or `0`, has 9 to 15 digits with optional spaces, dashes, dots or one bracketed group,
  and is bounded by non-alphanumerics. Times, dates and number ranges are excluded. Tracking
  codes, IBANs and order numbers contain letters or exceed the length, so they do not match.
  Tests pin each false-positive class.
- **Tokens are capabilities.** Literal `⟦` and `⟧` in incoming text are replaced with ordinary
  brackets before tokenizing, so outside text cannot forge a token. A tool call's arguments are
  resolved against the principal's own vault, and an email token resolves only when its domain
  matches the stored value. A call fails, with an error the model can act on, when its
  arguments hold any of the following, which are never passed through:
  - an unknown token;
  - a malformed token;
  - a token body without brackets (`email-k3f7qa`);
  - a token in a JSON object key, or anything after the first JSON value;
  - an address rebuilt from a token, a known email suffix joined to its own domain
    (`k3f7qa@example.com`). A live eval run caught a model doing exactly that. The tool
    guidance therefore tells the model, whenever hiding is on, to pass placeholders exactly as
    written. It also says the user sees the real value wherever the model writes one, because
    in the first production week the model refused to tell the user an event's address,
    calling it hidden (eval case ph3 reproduces it).

  Arguments that are not one JSON value come back to the model as a tool error; they never fail
  the run. Text from one principal's run never resolves against another principal's vault.
- **Web searches never carry a token.** The provider runs web search itself, so the decorator
  also wraps the search check. A query holding a token, a malformed token or a bare body is
  denied with text telling the model to search without hidden values. No card is shown and no
  search runs.
- **Earlier conversations read back real values.** Pi session files hold tokens. The history
  service resolves session text before it searches, returns or shows it, so search by a real
  value works and titles show real values. The decorator then hides the text again, with the
  same tokens, when the model reads it.
- **One runtime decorator, nearest Pi.** It wraps the production runtime, and the eval
  harness's, as the layer Pi calls into. On the way in it tokenizes the message, memory, jobs
  and tool guidance, and wraps the tool executor. The wrapped executor resolves arguments
  before the inner executor runs, then tokenizes the result and error text it returns. On the
  way out it resolves `Response`, `Final`, every streamed text event, and the arguments of
  `tool_call` events. It buffers from `⟦` to `⟧`, up to the length of the longest well-formed
  token, so a token split across chunks is resolved whole and a stray bracket cannot hold back
  the stream.
- **Fail closed.** If the vault cannot be read or written, the turn fails with the ordinary
  failure reply and logs `placeholder.vault.failed` with its stage, never the value. Raw text
  is never sent instead.
- **Ordering with the broker and the eval recorder.** The broker's own checks run inside the
  wrapped executor, on resolved arguments and raw results. `MarkExternal` and the TypeSafe
  screener therefore see raw text, as today, and approval cards show real values. The eval
  recorder wraps the runtime and the executor outside the decorator. It records real values,
  so a case's argument and reply checks keep comparing real values. What the model received
  is seen in the Pi session files and the fixture's input.
- **The approval and card path needs no change.** Proposals are built inside `Execute` from
  resolved arguments.
- **Always on, with an operator escape.** `HOME_AGENT_PLACEHOLDERS` defaults to `true` and is
  mirrored into `.env` and `deploy/.env.nas`. `false` stops tokenizing for every principal but
  keeps resolving, so tokens already in resumed sessions still reach tools and users as real
  values. There is no per-user switch.
- **No backfill.** Session history written before rollout keeps the raw values it had. New turns
  in those sessions tokenize only what they send.
- **Eval baselines move.** The decorator changes what every case sends to the model, so the
  eval baseline is re-recorded after this lands, and earlier runs compare across the change
  only with that caveat.

## Approach

Wave 1: chunks 1, 2 and 3 run in parallel. Wave 2: chunk 4. Wave 3: chunk 5. Then chunk 6. The
migration number is assigned when chunk 1 lands, after whatever migrations landed before it.

1. **The vault** — Complex (Jev: complex, 0.98).
   - Task: the migration and the store methods. They allocate or reuse a token for (kind,
     value), resolve a token, list known values for exact matching, touch last seen, prune by
     age, and delete a principal's rows. Prune is wired where the other prune methods run, the
     delete is wired into principal revocation, and the table goes on
     `wiring.ExcludedFromExport`.
   - Acceptance, from integration tests on a temporary SQLite store:
     - the same value returns the same token;
     - concurrent allocations of different values get distinct suffixes, and of one value the
       same one;
     - a forced suffix clash retries;
     - principals never share rows;
     - prune removes only rows unseen past the cutoff, and a removed token resolves to "gone";
     - revoking a principal removes its rows.
2. **The placeholder package** — Complex (Jev: complex, 1.0).
   - Task: `internal/placeholder` with pattern detection, the address shape rule for declared
     values, bracket neutralisation, tokenize over a vault interface, resolve (strict for
     arguments, rendering markers for text), and a streaming resolver with its cap.
   - Acceptance, from table tests:
     - emails, and phones with and without a country code;
     - each false-positive class: dates, times, ranges, tracking codes, IBANs, order numbers;
     - declared "Home", "Zoom" and a meeting URL left alone, and a street address replaced;
     - longest-first, word-boundary replacement;
     - a forged token neutralised;
     - in strict mode, rejection of an unknown token, a bare token body, and an email token
       whose domain differs; in text mode, markers instead;
     - a token split across two and three chunks resolved whole;
     - a stray `⟦` released after the cap.
3. **Declared values from providers** — Complex (Jev: complex, 0.97).
   - Task: `Result.Sensitive` on the broker's provider result and a matching field on the
     runtime's tool result, passed through by the broker, with the calendar provider declaring
     event locations.
   - Acceptance: a broker integration test shows a calendar result's location carried as a
     declared value. Results from providers that declare nothing are unchanged.
4. **The runtime decorator, wiring and documentation** — Complex (Jev: complex, 0.82); depends
   on 1, 2, 3.
   - Task: the decorator, its setting, its place in the production wiring and in the eval world
     as the layer nearest Pi, a section in `docs/architecture.md` (scope, every limit below,
     the setting), and a line in `SECURITY.md`.
   - Acceptance: an integration test with the Pi fixture and a seeded mail fake, covering:
     - the fixture sees a token where the mail had an address, and sees memory and jobs
       tokenized;
     - a fixture reply echoing the token reaches the recording sender with the real value, and
       so does a streamed draft;
     - a fixture write call with the token creates a proposal whose card shows the real value;
     - a tool error naming an address reaches the fixture tokenized;
     - a forged token in the mail does not resolve, and a call with an unknown token or a bare
       token body fails;
     - a vault failure fails the turn and sends nothing raw;
     - with the setting off, the fixture sees exactly what it sees today, and a token from an
       earlier turn still resolves.
5. **End-to-end and eval coverage** — Complex (Jev: complex, 0.61, below threshold; taken as
   complex because it spans the conversation path and the harness); depends on 4.
   - Task: a Telegram-level integration test for a chat turn over mail and calendar, a
     scheduled run whose report later enters a chat turn, and a resumed session reusing a
     token. Two eval cases with seeded emails and a calendar street address, checked by real
     value.
   - Acceptance: the full suite passes with and without the race detector. Both eval cases'
     checks pass on a replay of fixture runs.
6. **Live check** — Orchestrator; depends on 5.
   - Task: run the two eval cases and a fresh baseline on the eval profile. After deploy, run
     one chat turn over the operator's own mail and calendar in Telegram, and read the session
     file for tokens.
   - Acceptance: the eval cases pass live. The session file shows tokens, and the reply and
     cards show real values.

The revision adds chunks 7 and 8, which share no files and run in parallel, then chunk 9. Chunk
6's open steps (the operator's confirmation and the full baseline) are folded into chunk 9. The
second revision adds chunk 10, which chunk 9 also waits for.

7. **Calendar addresses stay visible** — Complex (Jev: complex, 0.94).
   - Task: remove address hiding and everything left without a caller. In
     `internal/placeholder`: the `declared` parameter of `Hide`, `Declare`, `IsAddress`, the
     address replacement and its helpers (word boundaries, overlaps, the street shape rule,
     word counting, the URL and date patterns), `Vault.Entries`, and the package comment's
     scope. Elsewhere: the store's `PlaceholderEntries`, the trip scan's `placeholderPlaces`,
     `Sensitive` on the broker's and the runtime's results, and the calendar connector's
     place listing. Resolution is unchanged, so address tokens still resolve in arguments,
     replies, streams and conversation history. The tool guidance names emails and phones, and
     says earlier turns may still hold `⟦address-…⟧` placeholders to pass on as written. The
     Telegram integration tests that asserted address tokens assert the address reaching the
     model as written instead. Case ph3 is pointed at a phone number in an event's description,
     so it still guards the guidance that the user sees the real value. The architecture
     section and `SECURITY.md` describe the narrower scope. Chunk 7 owns ph3; chunk 8 owns ph2.
   - Acceptance, from integration tests:
     - a calendar listing, an event read and a trip update reach the model with the street
       address as written and no address token;
     - an email or phone number inside an event's location or description is still a token;
     - an address token allocated before the change, passed in a tool call, reaches the tool and
       the user as the real address; a tool result can no longer carry one, so its rendering in
       replies and streams stays covered by the resolver's own tests;
     - an earlier conversation holding an address token reads back with the real address, to
       the user and to the model;
     - the existing email and phone tests pass with only the address assertions changed;
     - no Go code names `Sensitive` on a tool result, `IsAddress`, `Declare`,
       `placeholderPlaces` or `PlaceholderEntries`;
     - the full suite passes with and without the race detector.
8. **The journey planner reads "Street 15 Town, Country"** — Complex (Jev: complex, 0.74).
   - Task: the query rewrite in the bus connector's geocoding, next to `queryParts`, and case
     ph2's event location changed to that shape, so the live eval covers the production
     failure. ph2 is renamed `ph2-bus-to-event-address-with-glued-town` and stops describing a
     hidden address.
   - Acceptance, from integration tests against the fake geocoder in
     `internal/connectors/bus`, beside `TestGeocodedPlaceLiesInTheTownTheQueryNames`:
     - "Street 15 Town, Netherlands", "Street 15A Town, Nederland", "Street 15-2 Town, NL",
       "Street 15 1234 AB Town, Netherlands", "Laan 1945 12 Town, Netherlands", "Street 15 Den
       Example, Netherlands" and "Venue, Street 15 Town, Netherlands" each reach the geocoder as
       the comma-separated form and find the address in that town;
     - the town rule still rejects a match in another town for that shape;
     - "Street 15, Netherlands", "Venue, Netherlands" and "Street 15 Town, Belgium" are
       rejected as before, and "Street 15, 2e Town, Netherlands" is still found;
     - "Street 15, Town", "Street 15, 1234 AB Town", a query without a comma and a stop name
       behave as before;
     - ph2's checks still compare the real address.
9. **Live check after the revision** — Orchestrator; depends on 7, 8 and 10.
   - Task: run ph1, ph2 and ph3 live on the eval profile. The full baseline is left to the next
     full eval run, outside this plan, at the operator's call on quota. After deploy, read the next morning briefing's session
     file for an event with a street address and a job that names a venue.
   - Acceptance: the three cases pass live. The session file shows street addresses as written
     and emails as tokens, and the briefing routes to the event: the trip's destination is the
     event's street and house number, not a stop.
10. **An address beats a stop in its own town** — Complex (Jev: complex, 0.70).
    - Task: the address step in the bus connector's geocoding, before the existing preference
      order, reading the geocoder's `street` and `houseNumber` fields.
    - Acceptance, from rows in `TestGeocodedPlaceLiesInTheTownTheQueryNames`, each with a stop in
      the named town listed first unless stated:
      - "Street 15, Town" finds the address, and so do the glued-town, postcode and house-number
        letter forms; the first of these fails without the change;
      - a query naming the start of the street finds the address, and one naming a street in
        full takes that street over a longer street it only starts;
      - an address with another number, on another street, in another town, outside the home
        country, or on a street sharing only the first word stays behind the stop;
      - of two qualifying addresses the first wins, whether both name the street in full or both
        only start it;
      - "Town, Stop 2" with a numbered address listed first, and a stop name with an unnumbered
        address listed first, still find the stop;
      - existing rows pass unchanged, and the full suite passes with and without the race
        detector.

## Files affected

- New: `internal/placeholder/`, a store migration and its methods in `internal/store/sqlite/`
- `internal/tools/broker.go`, `internal/runtime/runtime.go`, `internal/connectors/calendar/`
- `internal/wiring/wiring.go`, `internal/eval/world.go`, `internal/config/`, the revocation path
- `.env`, `deploy/.env.nas` (local, not committed)
- `docs/architecture.md`, `SECURITY.md`, `docs/plans/README.md`
- Revision: `internal/placeholder/`, `internal/store/sqlite/placeholders.go`,
  `internal/tools/broker.go`, `internal/runtime/runtime.go`, `internal/connectors/calendar/`,
  `internal/wiring/placeholders.go`, `internal/wiring/trips.go`, `internal/telegram/placeholders_*`,
  `internal/store/sqlite/placeholders_test.go`, `internal/tools/telemetry_test.go`,
  `internal/wiring/wiring.go`, `internal/config/conversation.go`,
  `internal/connectors/bus/transitous.go` and its tests, `evals/cases/ph2-…`,
  `evals/cases/ph3-…`, `docs/architecture.md`, `SECURITY.md`, `docs/operations.md`,
  `.env.example`, `deploy/nas.env.example`

## Validation

- Formatting, vet, build, module tidiness, the full test suite with and without the race
  detector, and `scripts/check-plans`.
- Chunk 6's live checks.

## Risks and open questions

- **Revision: addresses reach the provider again.** A private address in a calendar event, such
  as a friend's home, is sent as written, as it was before this plan. The other limits below
  that concern addresses no longer apply.
- **Revision: old address tokens in long-lived sessions.** The model still meets them in turns
  written before the revision and still cannot read them. They resolve when passed on, and they
  leave as the conversation closes; there is no backfill. Their vault rows are refreshed only
  when a token is resolved, so a token nobody passes on or reads back for 120 days expires, and
  a conversation still holding it then sees "(hidden place)" and a tool call with it fails.
  That is accepted.
- **Revision: shapes the journey planner still misses.** A house-number suffix written apart
  ("Street 15 A Town"), a four-digit house number before a two-letter word, which reads as a
  postcode, and a postcode in its own part before the country are left as they are and
  rejected, as before the revision.
- **Second revision: what the address step leaves.** A street that only starts with the query's
  street can win, as "Somestraat 15" does for "Some 15" while a stop stands on a street named
  Some; it is still the right house number in the right town. A numbered stop name such as
  "Town, Station 2" can lose to "Stationsplein 2". A suffix written apart or with a hyphen
  ("15 A", "15-2") is read as the base number, so an address with the base number can win and
  the suffixed address itself is not matched. A number before the street and a query without a
  comma keep the stop-first order. Case ph2 has no stop in the event's own town; the connector
  test covers it.

- **Paths the layer cannot reach.** Images and photos are sent as pixels. The provider's own
  web search runs inside the provider. An address in free text is not detected. The
  documentation states each one.
- **The model loses what a token hides.** It cannot read a phone's country, an email's local
  part, or where an event is. Domain-level reasoning stays; a check that compared local parts,
  such as spotting `noreply@`, must compare tokens or move server-side. Chunk 5's eval cases
  watch for regressions in mail triage and trip planning.
- **Phone false positives** would hide a number the model needed to read, such as a tracking or
  order number. The pattern is strict and its tests pin each class; a new false positive
  becomes a test.
- **Reformatted addresses** (a location written differently elsewhere) are not matched by exact
  replacement. That residual leak is accepted.
- **TypeSafe still reads raw third-party text** for screening, as today. Tokenizing what the
  screener reads is a possible follow-up.
- **Plans 0164 and 0169 edit the Pi runtime and bridge.** The decorator wraps the runtime from
  outside and touches neither. Plan 0169 also edits `docs/architecture.md`; whichever lands
  second rebases its section.
