# 0200 — Code cleanup

Status: `done`

## Context

The Go code holds about 18,600 comment lines, most of which restate the code under them. Static
analysis finds a few unreachable functions, helpers in production files that only tests call, unused
results and parameters, and blocks copied between packages.

## Goal

Comments give only a short reason for a non-obvious constraint, no unreachable code remains, and
exact copies that must change together exist once. Behaviour, stored data, prompts, and user-facing
texts stay the same.

## Decisions

- The comment rule is added to the project instructions, so new code follows it.
- Every comment is judged on its own: deleted, kept, or cut down to its reason. A tool applies the
  verdicts and refuses a file whose code, without comments, changed.
- The package comments of the simulators that show a seed's shape stay, since the guide to the eval
  cases sends readers there, and so do the tables of one-letter keys of the Telegram widgets.
- Comments in scripts, Compose files, and environment examples already give reasons or operator
  instructions, so they stay.
- Applied SQL migrations and terminal plans are not touched.
- Helpers that only tests call move into test files; the ones nothing calls are deleted. Simulators
  under `internal/testutil` stay, since tests are their only callers by design.
- Only copies with the same meaning are merged. Code that merely looks alike, such as the Settings
  sections and the row loops of the store, stays separate, and no new dependency is added.

## Approach

1. Remove dead code, unused results and parameters.
2. Merge the exact copies: the strict decoding of a model's JSON reply (`internal/modelreply`), the
   private directory check (`internal/privatedir`), the tool answer to a proposed change
   (`internal/approval/approvaltool`), the secret file reader of the configuration, the HTTP client
   without proxy or redirects, the move of built-in jobs off a legacy schedule, and the button that
   queues a job's run.
3. Add the rule and apply the comment verdicts.

## Files affected

- `CLAUDE.md`, Go files under `cmd` and `internal`, and the Pi bridge extension.

## Validation

- The code is identical without its comments after the comment change.
- Formatting, module, vet, build, plan, race, and full test checks.
- `deadcode`, `staticcheck`, and `unparam` report no unexplained finding.

## Risks and open questions

- A deleted comment may have held a reason; doubtful ones are kept.
