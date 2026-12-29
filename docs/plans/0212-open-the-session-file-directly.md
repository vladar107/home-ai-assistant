# 0212 — Open the session file directly

Status: `done`

## Context

About five times a day a model turn produces nothing for 45 s, is stopped, and runs again. Plan 0055
added that watchdog and left the cause open: the provider, or Pi's own retries. It is neither. Pi
has not started yet:

- Stalled calls last 45.00 to 45.07 s. Any event resets the timer, and Pi answers the model list
  request as soon as it reads its input, so a stalled Pi has not even read its input.
- The application starts Pi with `--session-id`. Pi 1.10.0 then opens every file in the user's
  session directory, one at a time, to compare the ID in its header, before it reads any input. A
  new session matches none, so every file is read. Most runs start a new session.
- The busiest user has about 1,300 session files: some 36 new ones a day, kept for 30 days. Reading
  their headers on the production disk took 47 s the first time, 24 s after dropping only their
  contents from the cache, and 0.01 s when cached. That is why the retry usually works.
- All 59 stalls in 14 days belong to that user. 33 of them fell in the first two minutes after the
  hour, when scheduled runs start together.
- With a session file that blocks its reader in the directory, the real Pi 1.10.0 emits nothing with
  `--session-id`. Given the session's path with `--session`, its first event comes after 0.3 s.

The scan also delays turns that do not stall, by anything up to 45 s.

## Goal

Pi's start no longer depends on how many sessions a user has. Stalls that remain say whether Pi had
started, so they can be told apart from a silent provider.

## Decisions

- The application passes `--session <path>` instead of `--session-id`. It already finds a session's
  file by name, which reads only the directory.
- For a new session the application writes the file's header line itself: type, version 3, the
  session ID, the time, and the working directory. If Pi created the file, it would pick its own ID,
  and the history reader and Pi's prompt cache key both use ours. Pi upgrades older header versions
  itself, so a later Pi still reads the file.
- A file is resumed only when its header names the current working directory, as Pi does today.
  Otherwise the session gets a new file. Without this check Pi exits when that directory is gone.
- The watchdog and its 45 s stay: they still cover a provider that goes silent.
- `pi.turn.stalled` gains `kind` (chat, task, background) and `pi_started` (whether any event
  arrived). The metric keeps its labels.
- Not chosen: a shorter retention, which only delays the problem and loses history; one directory
  per session, which needs a migration; and a longer timeout, which makes the user wait longer.

## Approach

1. `internal/runtime/pi`: find or create the session file under the session lock and before the
   snapshot, so undoing a stalled turn cuts a new file back to its header. Pass its path.
2. The same package: note the first event of an attempt, and log the two new fields.
3. `internal/testutil/pifixture`: read the session ID and directory from `--session`.
4. `docs/operations.md` and `docs/architecture.md`: the new log fields and how a session is opened.
5. A fresh test-writer covers the behavior below.

## Files affected

- `internal/runtime/pi/runtime.go`
- `internal/testutil/pifixture/fixture.go`, and tests in `internal/runtime/pi`
- `docs/operations.md`, `docs/architecture.md`

## Validation

- Integration tests: a new session gets one file with our ID; a second turn resumes it; a file from
  another working directory is not resumed; a stalled first turn is retried without repeating the
  user's message; the log fields for a Pi that never started and for one that went silent later.
- With the real Pi: a session file that blocks its reader does not delay the start. This fails
  without the change.
- The configured formatting, module, vet, test, build and plan checks.
- For a week after deploy: `home_agent_model_stalls` close to zero, and any `pi.turn.stalled` left
  has `pi_started` true.

## Risks and open questions

- The application now writes one line of Pi's session format. The real-Pi test covers it, and
  is run by hand on each Pi upgrade because CI has no Pi.
- A turn that fails before Pi records a message leaves a file with only its header. The hourly
  cleanup removes it after 30 days, and the history reader sees it as empty.
- A slow disk can still delay loading Pi itself. `pi_started` will show it.
