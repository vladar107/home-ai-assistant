# 0203 — One-off Inbox intake failures stay quiet

Status: `done`

## Context

Inbox intake runs hourly and a failed run leaves its read position alone, so the next run reads the
same mail. Every failure is still sent to the user, though a short connection loss needs nothing from
them. A model that sends no output, even after the retry, is reported with the text of a turn that
ran out of time, which advises a smaller request.

## Goal

The user hears about Inbox intake failing only when it keeps failing, and a silent model is reported
as such.

## Decisions

- A scheduled Inbox intake run that fails in a way the next run makes up for is skipped quietly. The
  third such failure in a row is reported, once; the next report needs a successful run in between.
- These failures are a timeout, a silent model, a runtime or storage error, and a first unreadable
  reply. The second unreadable reply skips mail, so it is always reported, under its own error kind,
  and that notice does not count as told.
- A failure after the check stored new mail or dropped a follow-up is reported at once, because the
  next run would not mention either.
- A usage limit and a missing or expired model subscription are reported at once, as now: the user
  may have to act.
- A run started by hand always reports its failure. That counts as told for the current row.
- The row is counted from the stored runs, so it survives a restart and needs no migration. A report
  still waiting to be delivered counts as told.
- A quiet failure keeps its error kind on the stored run, is logged, and counts as failed in the
  metrics.
- Other jobs are unchanged. The daily ones would hide a failure for days.
- A silent model gets its own text in chat, scheduled runs, and tasks: it did not respond, try again
  later. The error kind stays `timeout`, so metrics and stored rows keep their meaning.

## Approach

1. Add the text for a silent model and use it wherever a stall is turned into a reply, including the
   translation of stored English texts.
2. Let a job's result say that its next run makes up for the failure, and set it in the inbox check.
   Storage errors in the check become such a result and are logged.
3. In the schedule service, read the current row of failures and skip or report the run.
4. Update `docs/architecture.md`.

## Files affected

- `internal/turn`, `internal/conversation/service.go`, `internal/task/task.go`
- `internal/schedule`, `internal/store/sqlite/schedules.go`, `internal/intake/scan.go`
- `docs/architecture.md`, with tests beside the changed packages

## Validation

- Formatting, module, vet, build, race and non-race tests, and `scripts/check-plans`.
- Tests that fail without the change: one and two failures send nothing, the third sends one message,
  the fourth sends nothing, and a success starts the count again; a manual run and a usage limit
  report at once; the mail of a failed run is read by the next one; a silent model gets its own text
  in both languages.

## Risks and open questions

- Mail news can arrive up to three hours late without a word when the model stays unreachable.
