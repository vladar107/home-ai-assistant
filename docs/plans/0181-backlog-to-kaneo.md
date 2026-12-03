# 0181 — The backlog moves to the household's task board

Status: `done`

Approved by the operator on 2026-12-01. On 2026-12-02 the operator asked to work alongside plan
0156, so landing 1 is built on plan 0156's branch and lands right after it.

## Context

Plan 0073 gave each principal a backlog of ideas for developing the assistant: the
`backlog_add`, `backlog_list` and `backlog_update` tools, `/backlog` and `/backlog export`,
and the `backlog_items` table. Plan 0076 added `/api/backlog` so development sessions could
read the list and close items. The weekly review proposes up to two backlog items a week
(plan 0101's review in `internal/memory/review.go`).

The household now tracks the assistant's development on its self-hosted Kaneo board, and
development sessions read their work from it. The two open in-app items are already copied
there. Keeping a second list inside the bot splits the work in two places.

Kaneo publishes a Streamable HTTP MCP server that accepts OAuth only: an unauthenticated call
gets a 401 whose `WWW-Authenticate` names its Protected Resource Metadata. Catalog MCP servers
(plan 0136) support `none` and `key`. Plan 0156 adds `oauth` but keeps reads only and leaves
"writes over OAuth … and confirmed tools" to a later plan. This is that plan, for the writes
Kaneo needs.

## Goal

- A user who connected their own Kaneo account in `/settings` can say "add to the board: …"
  or "idea for later: …", and the assistant creates a task in that user's Kaneo, with the
  context that explains it. The assistant can also find and read that user's tasks, and
  comment on them.
- The built-in backlog is gone: no backlog tools, no `/backlog`, no `/api/backlog`, no
  `backlog_items` table.
- Every row of the table, done ones included, is exported to an ignored local file before the
  drop. The open in-app items are marked done first, because they already live on the board.

Success: two users each connect their own Kaneo account and each creates and reads only their
own tasks. Every task the assistant creates waits for that user's Confirm. A user who may use
Kaneo but has not connected it is told to connect it in `/settings` instead of the idea being
dropped silently.

## Decisions

- **Order: plan 0156 lands first.** Landing 1 is built on plan 0156's branch while that plan is
  finished, and lands after it. Its `/settings` rows wait for plan 0156's own settings rows.
  Kaneo is then declared as an `oauth` catalog entry in the operator's ignored catalog file. The
  repository's example catalog shows a generic `oauth` entry with a write tool, never a
  household host name.
- **Two landings, two deploys.** Landing 1 adds catalog write tools and the Kaneo entry, and
  is deployed and checked live: a task created from the chat appears on the board. Only then
  does landing 2 remove the backlog and drop its table. A rollback after landing 1 is a plain
  image rollback. The drop in landing 2 is the only irreversible step, and the export comes
  right before it.
- **Per-user, through the catalog's switch.** Kaneo is an ordinary catalog integration
  (`mcp-kaneo`). Each user connects their own Kaneo account through OAuth. There is no
  household or fallback account, and the principal list may restrict it.
- **A narrow tool set.** The entry allowlists reads (list workspaces, search, list projects,
  list tasks, get task) and two writes, create task and comment on a task. Deletes, moves,
  labels, relations, time entries and project changes are not offered. List workspaces was
  added at the live check: Kaneo's search and project list need a workspace ID, which the
  model has no other way to learn, and the entry's guidance says so.
- **Writes are catalog tools the operator marks, and every call is confirmed.**
  - A catalog tool entry may carry `"write": true`. That tool is `RiskWrite`. It counts
    against the 16-tool cap. It is neither `ThirdParty` nor `Screen`, as the other
    connectors' write tools: its result is only the connector's own proposal text. The live
    check found that screening that text flagged it as instructions to an AI, and every card
    carried a false warning.
  - A write call never runs at once. It becomes an approval proposal that names the server
    and the tool, and renders the arguments as readable lines rather than raw JSON.
  - Only the principal who made the proposal can confirm it, as with every proposal. Confirm
    replays the stored arguments against the server with that principal's own token.
  - The proposal stores a hash of the tool's input schema. If the schema changed before
    Confirm, the call fails closed and tells the user to ask again. It also fails with a
    clear line when the user's connection expired or was disconnected in between.
  - The catalog refuses `write` on a tool whose remote name starts with `delete` or
    `remove`, or whose annotations say `destructiveHint: true`. This is a floor, not the
    policy: annotations are untrusted hints and the allowlist stays the operator's choice.
  - Zero-tap capture goes away, as the operator agreed. Today an idea is added at once
    unless the conversation read outside content. With Kaneo every create is one Confirm
    tap. Any Kaneo read exposes the conversation anyway, so an immediate path would rarely
    fire.
- **Writes never reach unattended turns.** Scheduled runs, background tasks and agent watches
  keep reads only through `ReadOnlyToolsFor`, which filters on the risk class.
- **A server the user may use but has not connected is named.** The catalog provider adds
  one guidance line listing such servers by title and what they are for, with "say it can be
  connected in /settings". This is how a user without Kaneo is told to connect it.
- **The weekly review suggests tasks for the user's board.** The operator wants the review's
  development suggestions kept, as Kaneo task proposals.
  - A catalog entry may declare `suggestions`. It names one tool already marked `write` on
    that server, the arguments that take the title, the details and the project, and constant
    arguments for the rest the tool requires (Kaneo's create task also requires a priority and
    a status).
  - The mapping is checked against the live schema when the tool list loads: the named
    arguments exist and are strings, and every other required argument has a constant. A
    mapping that fails disables suggestions for that server, with an operator log line.
  - Each user keeps a target project per server, stored with their connection to it. The user
    sets it in chat ("put the assistant's ideas in project X"): the model finds the project
    with the server's read tools and calls a built-in tool that stores it. That tool is
    offered only when the server declares `suggestions` and the user connected it. The
    server's `/settings` row shows the project and can clear it.
  - The review turn stays tool-less. Its reply keeps the title-and-details shape, renamed
    from `backlog` to `tasks`, and code fills the arguments from the mapping, the constants
    and the stored project. The result is the same catalog write proposal a chat write makes:
    readable argument lines, the schema hash, and a replay with the user's own token on
    Confirm. The card shows the full title and details.
  - Without a connection, or without a target project, the review proposes no tasks and logs
    why. When the project no longer exists, Confirm fails cleanly and tells the user to pick
    the project again.
  - Settled while building W2:
    - The project tool is `mcp_<server>_set_suggestion_project`. Config refuses an allowlisted
      tool that would collide with it.
    - It acts like `place_save`: stored at once in a clean chat turn, proposed after outside
      content, so a project chosen from board content is confirmed once by its name.
    - The project is cleared when the user removes their key or disconnects. It is exported
      with the user's data and deleted with the principal.
    - Constants are strings, numbers or booleans only, and the live check requires each to be
      in the schema with a matching type.
    - Suggestion cards carry no intent, as backlog proposals did, and end with the project's
      name.
    - `TaskProposal` builds the proposal, so the review can put it in its offer bundle.
      `SuggestTask` records it.
  - At most two task suggestions a week, as for backlog items today. A stored review reply
    that still has a `backlog` part decodes, and the part is ignored.
- **Kaneo results stay outside content.** Catalog results keep `ThirdParty` and `Screen`,
  with no catalog `household` flag. Cards are also written by coding agents and can quote
  outside text, and with every write confirmed such a flag would buy nothing.
- **Removal leaves no dangling proposals.** A `backlog_add` or `backlog_update` approval
  still pending at deploy fails on Confirm through the approval service's existing
  no-executor path, so the migration only drops the table.
- **Export right before the drop, outside the repository.** Right before landing 2 is
  deployed, the operator's session checks through `/api/backlog` that no principal has an
  open item left. It then copies every `backlog_items` row from the production database,
  read-only over SSH as other session reads are, into an ignored local file under
  `~/Backups/`, and checks the file's row count against the table's. Nothing of it is
  committed.
- **The operator's notes and route.** The ignored `CLAUDE.local.md` note on `/api/backlog` is
  replaced by one that points development sessions at the Kaneo board. The operator removes
  the external route to `/api/backlog` outside this repository.
  At landing the edge turned out to proxy all of `/api/*` for the events API, so no route was
  removed; the application itself no longer serves `/api/backlog`.
- **Migration numbers are assigned when the code is written,** after plan 0156's own
  migrations, if it has any.
- Settled while building landing 2:
  - The WeeklyReview prompt always allows the `tasks` part. Whether a user qualifies depends
    on the server's live tool list, which is not cheap to know when the prompt is built, so
    tasks are dropped at proposal time instead.
  - The table is dropped by migration 077. Exports never held a backlog section, and the
    importer refuses any section it does not know without failing the rest of the file.
  - Both retargeted cases get new IDs, since what they check changed completely:
    `d1-backlog-claim` becomes `d1-reminder-claim`, and `m2-delete-both-duplicates` becomes
    `m2-remove-both-duplicate-memories`.

Consult (advisor): generic catalog write tools vs a typed Kaneo connector vs a hybrid. Decided:
generic catalog writes, always confirmed, because a typed connector over MCP binds to upstream
tool names without a stable contract, and the per-tool allowlist plus Confirm stays least
privilege.

Consult (advisor): where weekly-review suggestions go. Options were a catalog `suggestions`
mapping with a per-user project, a card that hands off to a chat turn, and a Kaneo-specific
setting in core. Decided: the catalog mapping, with the project captured from chat. It keeps
the review tool-less and needs one tap, core names no product, and the model does not guess
the project every week.

## Approach

Landing 1, catalog writes (built on plan 0156's branch, landed after it). Chunks, one commit
each, run one at a time:

- **W1 Write tools** (Jev: complex 0.48, below the threshold; taken as complex because it copies
  the connectors that propose through the approval service). Steps 1 and 2. Acceptance: the
  write tests under Validation, the destructive floor and the cap.
- **W2 Suggestions** (Jev: complex 0.98; after W1). Step 4. Acceptance: the suggestion tests
  under Validation.
- **W3 Settings, guidance and docs** (Jev: simple 0.70; after W2 and plan 0156's settings rows).
  Steps 3 and 5.


1. Add `write` to the catalog tool entry, with validation for the destructive floor and the
   cap.
2. Map write tools as `RiskWrite`. Register the MCP service as the approval executor for them:
   Propose on the call, replay on Confirm. Add the readable argument rendering and the
   schema-hash check.
3. `/settings` lists a server's write tools apart from its reads. The provider's write
   guidance tells the model to put what the user said and why into the task description, as
   backlog details did. Add the guidance line for servers the user may use but has not
   connected.
4. The `suggestions` mapping in the catalog with its schema check, the per-user target
   project with its built-in tool and its `/settings` line, and code that turns a title and
   details into a write proposal. Nothing calls this until landing 2.
5. Update the example catalog, README and `docs/architecture.md` for write tools and
   suggestions.
6. Operator: add the Kaneo entry to the production catalog, deploy, connect Kaneo, and create
   one task from the chat.

Landing 2, removal (built on its own branch while landing 1 waits for its deploy, and landed
only after landing 1 is checked live). Chunks, one commit each, run one at a time:

- **R1 Review tasks** (Jev: complex 0.73). Step 2, with the review's proposer pointed at
  `TaskProposal` while the backlog still exists. Acceptance: the review tests under Validation.
- **R2 Removal** (Jev: complex 0.64, below the threshold; taken as complex because it removes a
  feature across packages and retargets evals in the same commit; after R1). Steps 1, 3 and 4.
  Acceptance: the landing 2 tests under Validation and the full suite.

1. Delete `internal/backlog`, `internal/telegram/backlog.go`,
   `internal/store/sqlite/backlog.go` and their tests. Unwire it in
   `internal/wiring/wiring.go`, `internal/app/app.go` and `internal/app/http.go`; the HTTP
   listener keeps health and events. Drop `/backlog` from the command list, help and
   `app_help`, and `backlog_items` from `internal/wiring/export.go`. Add a migration that
   drops the table.
2. Weekly review: rename the reply's `backlog` part to `tasks`. Point the review's proposer at
   landing 1's suggestion code instead of the backlog service. Reword the prompt in
   `internal/prompt/unattended.go`, its golden file and the `/memory` review lines from
   backlog items to tasks for the user's board, and offer tasks only when the user has a
   server with suggestions and a target project.
3. Evals, in the same commit so the suite stays green. Retarget `d1-backlog-claim` to
   `reminder_set` with the `jobs` store check. Retarget `m2-delete-both-duplicates` to
   duplicate memory entries removed with `memory_remove` and the `memory` store check.
   Retarget the `confirm` probe to a confirmed write with a store check. Remove the `backlog`
   world section and store check.
4. Docs: README, `docs/architecture.md`, `docs/operations.md`.
5. Operator, in order: check no open items remain, export and count, deploy, update
   `CLAUDE.local.md`, remove the external route.

## Files affected

- `internal/connectors/mcp`, `internal/config`, the `/settings` services section
  (catalog write tools)
- `internal/backlog`, `internal/telegram/backlog.go`, `internal/telegram/service.go`,
  `internal/store/sqlite/backlog.go`, a new migration
- `internal/wiring/wiring.go`, `internal/wiring/export.go`, `internal/app/app.go`,
  `internal/app/http.go`
- `internal/memory/review.go`, `internal/prompt/unattended.go` and its golden file
- the store for the per-user target project (a column or table, with its migration)
- `internal/eval` (sections, world, store checks), `evals/cases`, eval probes
- `deploy/mcp-servers.example.json`, README, `docs/architecture.md`, `docs/operations.md`

## Validation

- Integration tests against a fake MCP server at its HTTP boundary:
  - a write tool is offered only to a principal who may use the server and connected it;
  - a write call becomes a proposal, and Confirm replays it with that principal's own token;
  - two principals each write with their own token only;
  - Confirm fails cleanly when the schema hash changed, and when the connection expired or
    was disconnected;
  - no write tool reaches a scheduled run, background task or agent watch;
  - the guidance line names a server the user may use but has not connected, and drops it
    once connected;
  - the target-project tool stores a project per principal and server, and `/settings`
    clears it;
  - a review suggestion becomes a write proposal with the mapped arguments, the constants
    and the user's project; none is made without a connection or project; Confirm on a
    project that no longer exists fails cleanly.
- Catalog validation tests for the `suggestions` mapping: an unknown or non-string argument,
  or a required argument without a constant, disables suggestions.
- Catalog validation tests: the destructive floor, and the cap with write tools counted.
- Landing 2: a migration test that the table is gone. An approval test that a pending
  proposal for a removed tool fails cleanly on Confirm. A review test that a stored reply
  with a `backlog` part still decodes.
- The full suite, vet, build and `scripts/check-plans` for each landing.
- Live after landing 1: add an idea in the operator's chat, confirm it, find it on the
  board, and comment on it.

## Risks and open questions

- Kaneo's MCP tool names and schemas are upstream's and may change. An allowlisted tool that
  disappears is dropped as today and shows in `/settings`. A changed schema fails pending
  proposals closed.
- Kaneo's OAuth may not publish what plan 0156 requires (CIMD, PKCE `S256`). If it does not,
  the entry uses `registered` or `dynamic`. That is checked when plan 0156 lands.
- Kaneo's create task requires a project ID and a status. In chat the model looks the
  project up first. If it cannot do that reliably, the stored target project can become the
  default for chat creates too.
- Replacing a key, or reconnecting as another account, keeps the stored target project. A
  suggestion into a project the new account lacks fails cleanly on Confirm and asks the user to
  pick the project again, so this is accepted.
- The status constant names a column slug. A project without that column refuses the call,
  so the operator chooses a slug every project has.
