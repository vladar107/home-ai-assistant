# 0208 — MCP tools by default, confirmation for changes

Status: `done`

## Context

Plan 0136 offers only the MCP tools the operator lists by hand, and plan 0181 lets
a listed tool write after a Confirm. Anything nobody listed ends in "I can't". On the
task board the assistant can create a task and comment on it, but cannot edit, move,
or close one, although the server has those tools.

Listing every tool by hand does not solve it. The board alone has 42 tools, over the
cap of 16, and each one adds to every turn's prompt. The next server would start
closed again.

Three things already exist that a default can use:

- MCP servers mark their reads with `readOnlyHint`. The board marks all of its own.
- Deferred tool groups (plan 0164) keep rare tools out of the prompt until needed.
- Every MCP write already becomes a Confirm card and is checked again when it runs.

One thing is missing. The card shows raw arguments, so "move this task" would ask the
user to confirm an opaque ID.

## Goal

A connected server's tools all work without being listed. Reads run at once. Anything
else asks for one Confirm on a card that names the item. The operator lists
exceptions, not permissions.

## Decisions

- **Calendar and Gmail stay read-only.** They are not MCP servers, and nothing here
  touches them.
- **Tools the catalog does not list are offered too.** A tool the server marks
  read-only is a read, unless its name says that it deletes. Any other tool, marked
  or not, is a write and always asks.
- **A listed tool keeps its meaning today**: a read, or a write with `"write": true`,
  whatever the server says. The operator uses this to vouch for a read the server
  does not mark, to pin a description, and to keep a tool in every prompt. The list
  may now be empty or absent.
- **Two ways to restrict.** `"hidden": true` on a tool removes it.
  `"only_listed": true` on a server brings back the strict list, for a server the
  operator does not trust to mark its tools.
- **Deletes ask instead of being refused.** This reverses plan 0181's rule for names
  starting with `delete` or `remove` and for tools marked destructive. Their card
  says that the change deletes something and may not be reversible.
- **Unlisted tools are loaded on demand.** They form one deferred group per server,
  so they cost a turn one line until the model loads them. At most 64 unlisted tools
  and 64 KiB of definitions per server; the rest are dropped and logged. Listed
  tools stay direct and keep the cap of 16.
- **Unlisted tools work in chat only.** Scheduled runs, background tasks, and agent
  watches keep getting listed reads only. There nobody is watching, and a server's
  own mark is not enough to trust a call that may follow outside content.
- **Cards name what they change.** The connector remembers, in memory, the names of
  items from the server's JSON answers: an object's `id` with its `title`, `name`, or
  the start of its `content`. IDs under 8 characters are left out, since row numbers
  repeat between kinds of items. An argument with a known ID shows the name in quotes
  beside it, clipped and stripped like other card text. For an unknown ID the call is
  returned once, asking the model to read the item first; after that the card says that
  the name is unknown. A list of several changes shows the names in its titles. Names are kept per user and
  server, at most 1000 for a day, and are forgotten on disconnect.
- **MCP writes still never act at once.** An MCP server offers no Undo, so the Undo
  path of plan 0079 cannot apply.

## Approach

1. **Catalog** (`internal/config/mcp.go`): optional `tools`, `hidden`, `only_listed`.
   A hidden tool takes no other field and cannot serve suggestions. Drop the refusal
   of delete names.
2. **Tool list** (`internal/connectors/mcp`): parse `readOnlyHint`; map listed tools
   first, then the rest into the server's group. Two tools that become one offered
   name are both dropped, unless one is listed, which then wins. Calls resolve
   through the current list instead of a fixed map.
3. **Risk changes between list and call.** A call uses the risk of the current
   list. A confirmed proposal still fails when the tool is gone, hidden, or its
   schema changed, or when it became destructive and its card did not say so. An
   unlisted tool seen once as a change keeps asking until a restart, even if the
   server marks it as a read later: the turn it was offered to would not treat its
   answer as outside content.
4. **Broker**: a `ChatOnly` flag on a definition, left out of read-only tool sets.
5. **Approvals**: an executor may own a name prefix, since the tools are not known at
   start. Exact names win over prefixes, and two owners of overlapping prefixes stop
   startup. Pending cards still expire on a restart, as before.
6. **Cards**: the name memory, the names on the card, and the delete line.
7. **`/settings`**: the server's page lists its direct tools and says how many more it
   has, split into reads and changes, and that every change asks.
8. **Task board**: list edit, change status, get by ticket ID, and list columns as
   direct tools; everything else comes through the group. Update its guidance. This
   is the operator's ignored catalog, deployed with the release.
9. **Documentation**: README, `docs/architecture.md`, `docs/operations.md`, and the
   example catalog, with advice to hide tools that fetch an address for the caller.

## Files affected

- `internal/config/mcp.go`, `internal/connectors/mcp/`, `internal/testutil/mcpsim`
- `internal/tools/broker.go`, `internal/approval/`, `internal/telegram/services.go`
- `deploy/mcp-servers.example.json`, README, architecture and operations docs
- eval cases for the task board

## Validation

- Integration tests against the MCP simulator: an unlisted marked read runs; an
  unlisted unmarked tool and a delete only propose; hidden and `only_listed` tools
  are neither offered nor callable; an existing catalog behaves as before.
- Unlisted tools never reach a scheduled run, background task, or agent watch.
- A card whose tool vanished or changed since the proposal does nothing on Confirm.
- Names on a card never cross users or servers and cannot fake another card line.
- Evals: editing a task, moving it to another project, deleting one, and existing
  board cases, compared with main.
- Offered bytes per turn before and after, for the board.
- Full, race, vet, format, module, and plan checks.

## Risks and open questions

- A server that marks a write as a read has it run unconfirmed in chat. The operator
  chooses the servers, and `only_listed` covers one they do not trust.
- A server that marks nothing has every unlisted tool ask, and a confirmed call does
  not return its answer to the model. Its reads must be listed to be useful.
- After outside content, a read could carry conversation text to its server, as with
  listed reads today. More reads widen that, within the servers the operator chose.
- Editing a task's description replaces it. The card shows only the new text.
