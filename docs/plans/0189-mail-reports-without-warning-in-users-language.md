# 0189 — Mail reports without the outside-content heading, in the user's language

Status: `done`

## Context

Every inbox intake report, every inbox card item, and every parcel-from-mail proposal starts with
"⚠️ I read this from mail, which is outside content. Check it against the message before
confirming." The user reads it on every report, before the content, and it tells them nothing new:
the heading already says the report is about mail. The screener's stronger warning, for text that
reads like instructions to the assistant, replaces it in the same slot when the screener flags.

Scheduled runs already open with an interface-language line ("Write anything meant for the user
in Russian"), but the inbox scan prompt then asks for its text "in the language of the user's
instructions", and those instructions are English. Reports therefore mix languages: a
mail in another language came through with its title and news copied in that language, and `kind`
labels such as "invoice" stay English. The loose-ends scan uses the same phrase for its titles.

## Goal

- Mail reports and proposals carry no warning unless the screener flags the text.
- The inbox and loose-ends scans write what the user reads in the user's language, as a summary
  in their own words, translating rather than copying the mail.

## Decisions

- Drop the plain mail warning in intake reports, intake card items, and parcel mail proposals.
  Confirm buttons and the screener stay as they are; only the always-on heading goes.
- Keep the flagged warning where it is, first: the approval card marks an item warned only when
  its summary starts with "⚠️ ", and later turns see a report clipped to its start, so a
  trailing warning would lose both. It is rare, unlike the plain heading.
- Replace "the language of the user's instructions" with the language named from the run's
  context language (`locale.From`, the principal's chosen language in scheduled runs), the same
  way the Dutch phrase prompt names it; no new setting.
- Sender names, company names, and quoted numbers, dates, and amounts stay as they are.
- Other outside-content notices (outgoing mail, memory and procedure proposals, home actions in
  chat) are out of scope: they warn about text the assistant wrote, not text it read.

## Approach

1. Intake: `warningFor` returns "" unless flagged; `summary` and the card proposal add the
   warning and its separator only when it is not empty, so nothing starts with a blank line.
2. Parcel: remove `mailWarning` from mail proposals.
3. Intake `ScanPrompt` takes the language and asks that `title`, `kind`, `action_required`,
   `update`, reminder texts, and watch names be written in it, summarising the mail in its own
   words; the call site passes `locale.From(ctx)`.
4. Loose-ends `ScanPrompt` names the language the same way for `title`.
5. Update the tests that expect the heading.

## Files affected

- `internal/intake/scan.go`
- `internal/parcel/mail.go`
- `internal/looseend/scan.go`
- Tests in `internal/intake` (scan, parcel, language), `internal/parcel` (mail, loop mail),
  `internal/looseend`, and `internal/telegram` (content intake)

## Validation

- Integration tests: an inbox report and card for a Russian user start with the content and
  carry no warning, and start with the flagged warning when the screener flags; a parcel mail
  proposal has no warning; the `ScanPrompt` texts themselves name Russian for a Russian user and
  English for an English one, and no longer say "the language of the user's instructions".
- Full test, vet, lint, build, and `scripts/check-plans` runs.
- In production, the next inbox report reads without the heading and in Russian.
