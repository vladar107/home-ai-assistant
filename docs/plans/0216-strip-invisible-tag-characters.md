# 0216 — Strip invisible tag characters from outside text

Status: `done`

## Context

Unicode tag characters (U+E0000–U+E007F) are invisible to people, but a model can read them as
ordinary letters. Articles in an offline copy of an encyclopedia held instructions to an assistant
hidden this way. Nothing here removes them: pages, PDF text, plain-text mail, and tool errors pass
them on, and the filter for HTML mail covers six other characters.

## Goal

A page, a mail, and a tool error with hidden tag text reach the model without it. The flags of
England, Scotland, and Wales and zero-width joiners come through unchanged.

## Decisions

- One helper, `tagchars.Strip`, removes the block. It keeps a flag: U+1F3F4, three to six tag letters
  or digits, then U+E007F.
- The broker strips every result right after the provider returns it, trusted ones too: none needs the
  characters, and the size limit, the record of seen addresses, the screen, and the source label then
  all work on the text the model reads.
- The turn engine strips the message, the memory, and the prompt sections of every run. This covers
  what never passes through the broker: forwarded messages, watch findings, trip updates, events, and
  alert rewrites. It happens before placeholders replace addresses, because a hidden character inside
  an address would keep it from being recognized.
- Parcel mail is also stripped before each cut, in the mailbox reader and in the prompt, so hidden
  padding cannot push the real text out, and the check that a number is in the mail reads the same
  text.
- The record of links a turn has seen strips too, so a link followed by hidden text can still be
  opened.
- Venue names and monitoring labels are stripped before they are quoted, because quoting turns the
  characters into escapes a model can decode.
- A cut can split a flag and leave its letters, so MCP descriptions and text for TypeSafe are stripped
  again after it.
- Descriptions and schemas that MCP servers supply are stripped where they are mapped. A schema can
  spell the characters as JSON escapes, so it is checked decoded.
- `judgment.Redact` strips as well, so TypeSafe never reads the characters and they cannot hide an
  address from redaction.
- Other invisible characters stay. Persian, Hindi, and many emoji need the zero-width joiners.

## Approach

1. Add `internal/tagchars` and call it at the boundaries above.
2. Describe the boundary in `docs/architecture.md`.
3. A fresh test-writer covers the behavior; a fresh reviewer checks the change.

## Files affected

- `internal/tagchars`, `internal/tools/broker.go`, `internal/tools/run.go`, `internal/turn`,
  `internal/parcel/mail.go`, `internal/connectors` (`gmail`, `grafana`, `mcp`), `internal/location`,
  `internal/judgment/redact.go`, and tests
- `docs/architecture.md`, `README.md`

## Validation

- Tests for a page, a mail, and a tool error with hidden text, for the three flags, and for
  zero-width joiners; the Go checks and the plan check.

## Risks and open questions

- A chain of black flags can still carry up to six hidden letters each. Each flag is visible, and the
  untrusted marking and the screen still apply.
- The provider's own web search never passes through our code.
- Quoting still turns the letters of a valid flag into escapes in a venue name or a monitoring label,
  as it did before.
- Sessions stored before this change keep what they already hold.
