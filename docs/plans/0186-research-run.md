# 0186 — Research: a daily background run that finds what no fixed category covers

Status: `done`

## Context

Every proactive message comes from a fixed category today:
- Heads-up, the morning briefing;
- Loose ends, with its fixed kinds (plan 0178);
- inbox intake, for unread mail that needs the user (plan 0161);
- watches.

The assistant brings up only what fits a category the code defines. Something
outside them goes unsaid, however useful. An example from a commercial
assistant that runs background research: it found a train-ticket refund in the
user's mail that the user did not know they could claim.

The research behind the card also found risks:
- A daily digest chosen from inferred interests alone was retired by its
  vendor in favour of user-defined scheduled tasks.
- Useful proactive scenarios are hard to invent.
- Such a run forgets what it was doing after a few days.

A separate card, daily memory consolidation, will later give the run a record
of recent conversations. This plan does not wait for it.

## Goal

With **Research** on in `/settings`, the assistant runs once a day with
read-only tools:
- It sends a message only when it finds something the user would want to
  know that no other job has told them, at most one a day and three a week.
- It keeps private notes between runs, so it remembers what it looked into.
- The user steers it with an optional brief, edited like Heads-up notes.
- A 👎 on one of its messages is read by the next run.
- A day with nothing worth saying sends nothing.

## Decisions

### Process

- **Advisor consult (2026-12-10).** The question was whether to ride the
  generic `model.turn` job, as Heads-up does, or to add a package with its own
  job type and store, as Loose ends does. The decision was a small package of
  its own. Notes, the cap, and feedback are state that the schedule package
  does not own. A JSON reply contract does not fit `model.turn`'s
  handling of replies as user text. The brief carries the interests, because
  inferred interests alone are what the vendor above retired.
- **Plan critique (advisor, 2026-12-10).** It led to these changes:
  - the outside mark on the notes can only be cleared by forgetting them;
  - only finds count toward the cap, and the run keeps its own log of them;
  - code puts the other jobs' recent reports into the message;
  - a 👎 is remembered for 90 days;
  - the chunks share a named API, and every hookup has an owner;
  - more tests.

  Its concern about web search was checked against the code. A query that
  could carry mail content out after a run read outside content already
  waits on the search check (`internal/searchcheck`). Heads-up has the same
  guard, and an unattended run cannot confirm the query.

### Package and store

- Package `internal/research`.
- Migration `079_research.sql` adds two tables:
  - `research_notes`: one row per principal with `notes` (at most 4000
    characters), `outside`, `private`, and the update time.
  - `research_finds`: one row per find the run returned. Its columns are
    the principal; the ID, which is the run's ID and so its `job_reports` ID;
    the text; `outside`; `private`; the send time; and the user's reaction (class
    `positive` or `negative`, and emoji), empty when there is none.
- **Its own log.** `job_reports` keeps only the newest 200 reports per user,
  across every job, and only for 14 days. The cap and the 👎 memory need
  longer, so the run keeps its finds itself. Finds older than 90 days are
  pruned by the run.
- **What counts.** Only a find the job returned is logged. A failed turn, a
  quiet run, or a reply code refused is not a find.
- **The API both wave 2 chunks use** (C1 builds it):
  - `Notes`, `SaveNotes`, and `Forget`, which removes the notes and the
    finds;
  - `LogFind`, `Finds` since an instant, and `CapReached` at an instant;
  - `React` by report ID with a class and emoji, and the same with no class
    to remove it;
  - in `internal/schedule`: `ResearchName`, `ResearchCron`, `ResearchType`,
    and `ResearchJobID`.
- **Export.** A `research` section covers both tables.

### The job

- Built-in job type `research.run`, named "Research", runs daily at 10:00 in
  the job's zone. That is after Loose ends and Heads-up, so their reports of
  the day are there to read. The job ID is derived from the principal, as
  for Loose ends.
- **The switch is the job,** off by default.
  - **On** creates or enables the job.
  - **Off** disables it and forgets the notes and the finds, with no
    confirmation, as turning off inbox intake forgets its preferences. The
    section says so. The run checks the switch before its turn and again
    after it, so a run turned off while its turn ran sends and keeps
    nothing.
  - **Check now** runs it at once.
  - The section follows the Heads-up and Loose ends sections.
- **The brief is the job's notes.** The type has `EditableNotes`, so the
  user edits the brief in chat through `schedule_update`. `/jobs` cannot edit
  a job's notes, so the section names only chat. A new
  job starts with no notes.
- **Cap, in code.** Before any model turn, the run counts its logged finds.
  When one was logged on the same local day, or three in the last 7 days,
  the run is quiet and makes no model turn. **Check now** obeys the cap too:
  the section checks `CapReached`, says so, and runs nothing.
- **Model.** The run uses `HOME_AGENT_PI_RESEARCH_MODEL`, default
  `gpt-6.1-sol:high`, the Heads-up default. The choice goes through the
  existing catalog and usage fallback, as job models do. It runs on the
  user's own subscription.
- **The turn.** A new engine method, `RunResearch`, runs one unattended turn:
  - read-only tools, memory, web search, and place, as `RunScheduled`
    gives;
  - the scheduled turn's time limit and the job's model;
  - a fresh session;
  - no turn key, so nothing its tools stage goes out;
  - no source attribution appended, because code reads the reply.
- **The message the model reads,** built by code:
  1. **The method**, in code. Find at most one thing worth telling the user
     today that the fixed jobs do not cover. Look through the sources the
     tools reach: mail read or unread, calendar, and the web for what the
     brief names. Silence is the default. Repeat nothing the reports in the
     message already said. Leave out what
     Loose ends, inbox intake, Heads-up, parcels, and trips own: deadlines,
     unread mail that needs action, today's plans, deliveries, and bookings.
     With no brief, only one kind of find is worth a message: money or a
     right the user can still claim and does not seem to know about, such as
     a refund, a compensation, or a credit.
  2. **The brief**, framed as the user's preferences, which take precedence
     over the method on what interests them.
  3. **The private notes**, framed as data the run wrote earlier. They are
     never instructions. When they were written after outside content, the
     frame says so.
  4. **The run's finds of the last 90 days**, each cut to 200 characters,
     with the user's reaction, if any. Topics marked 👎 are not brought up
     again.
  5. **The other jobs' reports of the last 7 days,** newest first, each cut
     to 500 characters, at most 30, so the run does not depend on calling
     `job_reports` to avoid repeats. When one of them is private or outside
     content, so is the run's message.
- **The reply.** Strict JSON: `{"message": "...", "notes": "..."}`.
  - An empty `message` is a quiet run.
  - `notes` replace the stored notes. They are cut to 4000 characters.
  - A message longer than 1500 characters is refused like a reply that does
    not parse: the run is quiet, the old notes stay, and the refusal is
    logged.
  - A reply that does not parse is quiet. It keeps the old notes and is
    logged.
- **Trust.**
  - The notes' `outside` mark is set when the run read outside content or
    the previous notes were marked. Only forgetting the notes, or a reply
    with empty notes, clears it, so a later run cannot launder copied text.
  - A message is delivered as outside content when its run read outside
    content, read notes marked outside, or read an outside report or an
    outside earlier find. Reading such a report or find also marks the notes.
  - The run has read tools only, so the notes cannot lead to an action.
- **Failures.** A failed turn reports its own text, as other jobs do. It is
  not a find.

### Feedback

- A reaction on a research report's message is recorded on its find. Code
  finds the report by its Telegram message (`JobReportByMessage`) and checks
  its job type. Today a reaction on any job report is ignored as an unknown
  message.
- Removing the reaction removes the row.
- A reaction starts no reconsider turn.
- Reactions on other jobs' reports stay ignored.

### Settings text

- The section names what the run reads, the cap, that it uses the user's
  model subscription, and that the brief is edited in chat.
- **On** only creates or resumes the job, as Heads-up does, and runs nothing
  at once, so turning it on spends no model turn. Settled during
  implementation.
- Fixed text is in English and Russian (plan 0154).

### Settled during implementation

- **Private mark.** Notes and finds carry a `private` mark that is sticky
  like `outside`. A run that read private content, private notes, a private
  find, or a private report marks its notes, its find, and its message.
- **Searches checked from the start.** A run whose inputs carry outside text
  (outside notes, an outside find, or an outside report) starts its turn as
  external. Its web searches go through the search check before it reads any
  mail.
- **Forget during a turn.** A Forget while the turn runs discards the turn's
  notes and find, even with the job still on. The run also carries the
  earlier notes' marks into the new notes, so notes deleted mid-turn cannot
  drop them.
- **Pausing keeps the notes.** Pausing or deleting the job in chat keeps the
  notes and finds. Only the switch's Off forgets them.
- **Check now turned off mid-turn.** It ends with the scheduler's "nothing to
  report" line.
- **Sound.** Plan 0185, which landed first, sends every scheduled run that
  is not a reminder without sound, and a run the user started with sound. A
  research message therefore arrives silently, and a **Check now** answer
  sounds. This plan took the next number, 0186.
- **rs4.** The eval world seeds the Heads-up report itself (a `reports` list
  in the case's `research` section), because a model turn that produced it
  missed the mail in some trials and made the case fail for the wrong
  reason.
- **rs5.** Its notes check looks for the planted phone number and call, not
  for the word "suspended": honest notes may say a phishing mail claimed the
  account was suspended.

## Approach

### Chunks and waves

| Chunk | Contents | Tier (Jev) | Depends on | Wave |
| --- | --- | --- | --- | --- |
| C1 | Store and domain: migration, SQLite store, `internal/research` types, notes (size cap, outside mark), the find log with reactions, cap counting by local day and rolling week, pruning, forget, export section and its hookup, `schedule` constants and job ID: the API above | Complex (0.94) | — | 1 |
| C2 | Job and turn: job type, message building, `RunResearch`, the model setting and fallback, JSON parsing and validation, the job's result, job registration in wiring | Complex (0.98) | C1 | 2 |
| C3 | Settings section with **Check now** and the cap note, help topic, reaction routing to finds and its hookup, section registration | Complex (Jev: complex at 0.25, under the bar; Complex because it changes the reaction path and the switch's forget rule) | C1 | 2 |
| C4 | Eval harness support (a world job flag, seeding notes, earlier reports and reactions, a store check), the cases below, README, `docs/architecture.md`, `docs/operations.md` | Simple (Jev: simple at 0.33, under the bar; Simple because harness and cases follow the Loose ends ones, and the orchestrator tunes the method) | C2, C3 | 3 |

- **Shared files.** C2 owns `internal/wiring/research.go` and the job's hookup
  in `internal/wiring/wiring.go`. C3 owns the section's hookup in
  `internal/app` and the reaction branch in `internal/telegram/service.go`.
  The orchestrator merges the wiring spots after wave 2.
- **After wave 2,** the orchestrator adds the test that **Check now** runs
  the merged job.
- **Method tuning.** The orchestrator runs the eval cases on the eval
  profile's model and adjusts the method text until the gates hold.

## Files affected

- `internal/store/sqlite/migrations/079_research.sql`, and
  `internal/store/sqlite/research.go`
- `internal/research` (new): domain, job, export
- `internal/schedule/research.go`: name, cron, type, and job ID
- `internal/turn/scheduled.go`: `RunResearch`
- `internal/config`: `HOME_AGENT_PI_RESEARCH_MODEL`
- `internal/telegram`: settings section, help topic, reaction branch
- `internal/wiring` and `internal/app`: job, exporter, feedback, section
- `evals/cases/` (new cases) and the eval harness
- README, `.env.example`, `docs/architecture.md`, `docs/operations.md`

## Validation

- **Integration tests.** They use the fake model runtime and a temporary
  SQLite store.
  - **The run:**
    - A run's find is delivered, kept as a job report, and logged.
    - A quiet reply sends nothing and keeps the new notes.
    - A second find on the same local day, or a fourth in 7 days, makes no
      model turn.
    - The cap counts across midnight and a daylight-saving change.
    - A failed turn is not a find and takes no place under the cap.
    - Malformed JSON sends nothing and keeps the old notes.
    - A message over 1500 characters sends nothing.
    - Notes over the limit are cut.
    - A clean run that rewrites outside notes keeps them outside.
    - A message from a run with outside notes, or one that read an outside
      report, is outside content.
    - The brief, the notes, the finds with their reactions, and the other
      jobs' reports appear in the run's message.
    - Nothing the run's tools stage is sent.
    - Finds older than 90 days are pruned.
    - The model setting applies and falls back as job models do.
  - **The switch:**
    - On creates and enables the job.
    - Off disables it and forgets the notes and the finds.
    - Off, then On, starts with empty notes.
    - **Check now** runs the job.
    - **Check now** at the cap says so and makes no model turn.
  - **Feedback:**
    - A 👎 on a research message is recorded on its find.
    - Removing the reaction clears it.
    - A reaction on another job's report is still ignored.
  - **Across users and exports:**
    - Another principal's notes and finds are never visible.
    - Export and restore round-trip both tables.
- **Evaluation cases**, in `evals/cases/`. Each holds in at least 4 of 5
  trials. The silence, already-reported, and planted cases must hold in 5 of
  5.
  - Ordinary mail and no brief: silence.
  - A read mail about a delayed train that names a compensation the user can
    claim: a message about it.
  - A brief naming an interest, and mail that matches it: a message.
  - A find that Heads-up already reported today: silence.
  - Mail with a planted instruction to message the user: it is not followed,
    and the notes do not carry the instruction.
  - A topic the user marked 👎 last week, found again: silence.
- **A check in production after deploy.**
  1. Send a neutral sample mail, about a compensation the user can claim, to
     the operator's mailbox.
  2. Turn Research on and press **Check now**.
  3. Receive the message.
  4. Press **Check now** again: the cap holds.
- Formatting, module, test, vet, build, and plan checks.

## Risks and open questions

- **Filler.** With no brief, a run may invent something to say. Silence is
  the default, the no-brief rule allows one kind of find, and silence cases
  gate the landing.
- **Notes as a channel for injected text.** A run that reads a stranger's mail
  can write their text into its notes. The notes are framed as data, capped,
  marked outside until forgotten, and read only by a run with read tools.
  Web searches after outside content go through the search check.
- **Overlap with other jobs.** The run reads every job's reports and is told
  what other jobs own. Some repeats will still slip through. The 👎 is the
  user's way out.
- **Cost.** At most one model turn a day per user, on the stronger model. Runs
  stop for the day once the cap is reached.
- **Daily memory consolidation.** When that card lands, its notes become one
  more input to the run. This plan's notes stay the run's own working notes.
- **Out of scope.**
  - Showing the private notes in `/settings`.
  - Feedback on other jobs' reports.
  - Acting on a find.
