# 0199 — Pi's model list at startup

Status: `done`

## Context

Since plan 0192 `/model` and the model checks read `home-agent-models.json`, which each run saves
from Pi's own answer. After a deploy that brings a new Pi release, the file still holds the old
release's list, or does not exist, until the principal's next turn, so models built into the new
release are missing from the picker until then.

## Goal

Right after a start, with no turn, each connected principal's picker offers what the running Pi
offers them.

## Decisions

- **Ask Pi, as a turn does.** The Pi runtime gets `RefreshModels`, which starts Pi in RPC mode
  with a turn's lockdown flags, provider and default model, sends only `get_available_models`,
  saves the answer the same way, and stops Pi. No prompt is sent, so no model is called.
- **No session.** The process runs with `--no-session` and without tools or extensions, so it
  leaves no session file and needs no session lock.
- **In the background, one principal at a time.** It is a step of the assembly's lifecycle: its
  start returns at once, its shutdown stops a running Pi and waits for it. Each process takes a
  background slot, so chat turns keep theirs, and has a minute to answer once it has the slot.
- **Only connected principals.** The connection service's readiness check decides; without a
  credential Pi offers nothing.
- **Failures are logged and change nothing.** The saved list stays, the next principal is still
  asked, and the next turn saves the list as before. There is no retry.
- **Optional for other callers.** The evaluation harness passes no refresher, so an eval starts no
  extra Pi processes.

## Approach

1. Share the process start and the reading of the answer between a turn and `RefreshModels`.
2. Add the background step to the wiring and pass the runtime from the application.
3. Let the Pi stand-in answer the command when no prompt follows, and test the refresh with it.

## Files affected

- `internal/runtime/pi/runtime.go`, `internal/runtime/pi/models.go`
- `internal/wiring/modellists.go`, `internal/wiring/wiring.go`, `internal/app/app.go`
- `internal/modelcatalog/modelcatalog.go` (comments)
- `internal/testutil/pifixture/fixture.go`, and tests in the Pi runtime and Telegram packages
- `docs/plans/README.md`

## Validation

- Tests against the stand-in: the list is replaced at startup with no turn; a failure keeps the old
  list and does not stop the others; an unconnected principal starts no process; shutdown stops a
  Pi that does not answer.
- `RefreshModels` against the real Pi 1.10.0 with a throwaway profile.
- Formatting, vet, build, the full test suite with and without the race detector, and
  `scripts/check-plans`.
- By the operator after the next deploy: `/model` before any message.

## Risks and open questions

- **A `/model` in the first seconds** after a start can still show the old list.
- **Models pi.dev publishes later** still appear only with a later run or start.
