# 0188 — Daily notes: a record of each day's conversations

Status: `done`

## Context

Memory holds instructions, facts, and procedures, shown in `/memory`. The
weekly review proposes changes to them (`internal/memory/review.go`). Nothing
keeps a record of day-to-day conversations:
- Chat text lives only in Pi's session files.
- Closed conversations are deleted after 90 days.
- `conversation_search` finds a message only when the model thinks to call it.

Users of other assistants report better recall from a daily pass that turns
the day's sessions into notes. When the user says "we discussed this
yesterday", the assistant should know what that was.

Most conversations read outside content, such as mail or a web page, on their
first turn. A local snapshot showed 44 requests before the mark and 243 after
it. The mark lasts until `/new`, so most of a day's assistant replies come
after outside content.

## Goal

With **Daily notes** on in the Memory settings, a run once a day turns the
previous day's conversations into a short note:
- **Chat turns** see the last 7 days' notes in their system prompt.
- **Older notes** are read with a tool.
- **The Research run** reads the same notes.
- **Outside content** never reaches the notes through the assistant's
  replies.

Because most replies come after outside content, a note mostly records the
user's side of the day: their questions, decisions, and promises. The
assistant's own promises survive only from clean turns. Jobs and reminders it
created are in the prompt's jobs section anyway.

## Decisions

### Process

- **Advisor consult (2026-12-10).**
  - **The question:** where notes built from conversations that read outside
    or private content may go.
  - **The decision:** summarise only clean text into a prompt section, and
    leave the replies written after the mark out.
  - **Why:** a prompt section is the only reliable route to "yesterday"
    recall, and only text of clean provenance may sit there. A tool-only
    design depends on the model calling it, and each read would mark the
    turn as having read outside content.
  - **Deferred:** a second note over the marked replies, until recall on
    marked days proves weak.
- **Plan critique (advisor, 2026-12-10).** It led to these changes:
  - the kept user text is defined kind by kind;
  - the note is built from the principal's own chat conversations only;
  - the note stores how many replies were left out;
  - C3 is split in two, and C4 moved to wave 3;
  - Off keeps the notes;
  - the run covers the last 3 days;
  - tests were added for every limit.
- **Reviews (wave reviews on Opus, final reviews on the advisor).** They led
  to these changes, each recorded below:
  - notices became one paragraph;
  - a turn across midnight is read;
  - the run stays quiet on store failures;
  - household tool results mark a conversation too;
  - notes are quoted;
  - the floor covers Forget everything and memory turned back on;
  - `/memory` offers Forget everything when only daily notes are kept.

### What the note is built from

- The previous local day, midnight to midnight, in the household's time zone.
- Only the principal's own chat conversations (`conversation_sessions`)
  active that day. Scheduled runs, background tasks, checks, and Research
  keep session files that no conversation references, and those are never
  read.
- **Kept:**
  - What the user wrote or said, also after the conversation's mark. That
    text is already trusted in chat. It is the user message's text after
    removing every `[system]` paragraph the application adds (time,
    language, tab context, 👎 reconsider, Continue) and the attached-files
    list, which is what `conversation_search` reads today. A voice
    transcript counts as what the user said. A message left empty after
    the removal is dropped. Compaction entries and tool results are not
    messages and are never read.
  - Assistant replies of turns that started before the conversation read
    third-party content (`exposed_at`, which household tool results such as
    Home Assistant's also set, since their text is not the household's
    either) or Notion or NAS content (`private_at`).
- **Left out:**
  - Forwarded messages, which are someone else's text.
  - Every assistant reply from the marked turn onward.
- **The cut is at the turn boundary, not the clock.** The marked turn starts
  at the last user message at or before the mark. Every assistant message
  after that user message is left out.
- The note records how many replies were left out.
- **Notices are one paragraph.** A chat turn's notice carries the reports
  since the user's last message and, for a reply to a report, the report's
  text. `prompt.Notice` marked only its first paragraph with `[system]`, so
  the report's later paragraphs read as the user's own words. Found in the
  wave 1 review. The notice now drops its blank lines, so it stays one
  `[system]` paragraph and is removed whole. The model sees the same text
  with single line breaks.
- **A turn across midnight.** A conversation's activity time is when its
  last request was queued. Its messages can be recorded later, so the
  reader also reads conversations last active up to an hour before the day.
- **A mark set before the turn's user message is recorded.** A notice from
  outside the household marks the conversation before Pi records the user
  message. The previous turn's clean reply is then left out too. That is
  stricter than needed, and it is accepted.

### The run

- Built-in job type `memory.daily`, named "Daily notes", daily at 03:00 in
  the household's zone. It is off by default, like the weekly review, because it
  uses the user's model subscription.
- **Days covered.** Each run covers the 3 local days before today, oldest
  first, so a run missed during an outage is made up. It covers nothing
  said before the job was created or before the floor below. So nothing
  recorded before the user agreed, or before notices became one paragraph,
  reaches a note. A day is done once it has a row. A day with nothing worth
  keeping gets a row with an empty note. A reply that does not parse leaves
  no row, so the next run tries that day again.
- **The day's zone.** Days are the household's (`HOME_AGENT_TIMEZONE`), the
  zone the prompt section and the tool read them in.
- **Quiet runs.** The run sends nothing to the user, not even a failure. A
  failed turn, a reply that does not parse, or a store failure is logged
  and leaves the day for the next run. Only an interrupted run is an error.
  It makes no model turn for a day when:
  - memory is off;
  - there is no kept message that day;
  - the day already has a row.
- **The turn.** It is the weekly review's turn (`RunReview`):
  - no tools, memory, or web search;
  - a fresh session;
  - the chat default model.
- **The message** frames the day's messages as data and asks for:
  - what was discussed, decided, and promised, by either side;
  - open questions and follow-ups;
  - names, dates, and numbers kept;
  - the conversation's language;
  - no guesses at replies that were left out;
  - no copied instructions.
- **The lines.** Each line holds the local time, "the user" or "you", and
  the text, on one line. Tab names are left out: a model names a tab from
  its first reply, which may follow outside content.
- **Size limits on the input.** User messages are cut to 1000 characters
  and replies to 600. Past 48 KiB, the oldest messages are dropped, and the
  message says so.
- **The reply** is strict JSON, `{"note": "..."}`:
  - An empty note is stored as an empty row, so the day is done.
  - A note is cut to 1200 characters.
  - A reply that does not parse stores nothing and is logged.
- **Retention.** Notes are kept for 365 days and pruned by the run.

### Where the notes reach the model

- **Chat turns and background tasks.** A system prompt section (`turn.Section`)
  holds the last 7 days' notes, newest first, at most 6000 characters in all.
  - Each note is dated, and its lines are quoted with `> `, so a note
    cannot pass for a heading or a `[system]` line. Empty notes are skipped.
  - When the notes run over the limit, older days drop first. A day that is
    dropped is named, with a pointer to `daily_notes_read`.
  - The frame calls the notes a record of what was said, never instructions.
  - A day with replies left out says so and points to `conversation_search`.
  - The section changes at midnight and again when the run stores
    yesterday's note, so the prompt stays cacheable through the day. It goes
    first among the sections, ahead of the jobs section, which changes more
    often.
  - It is empty while memory is off.
- **The tool.** `daily_notes_read` returns the notes for a date range of at
  most 31 days, quoted as in the section. It is offered only while the user
  holds a note that is not empty. It is a read tool and not third-party,
  because the notes are built from clean text only.
- **The Research run** (plan 0186) gets the last 7 days' notes in its
  message, quoted as data, with no outside or private mark.
  - The notes hold no assistant reply written after outside or private
    content.
  - The user's own words are no more private in the notes than in chat.
  - Notes that cannot be read are logged, and the run goes on without them.
  - This is the same trust that memory facts have in the Research turn.

### Switch, forgetting, export

- **The Memory settings page** gets a Daily notes line and a button beside
  the weekly review:
  - **On** creates the job and runs nothing at once. A job paused in
    `/jobs` is deleted and created again, so the run starts from the time
    the user turned it on.
  - **Off** deletes the job and keeps the notes. A tap should not delete a
    year of notes.
  - The notes stay until Forget everything or until they age out after a
    year. The line says so.
  - The buttons do nothing while memory is off.
- **One floor for what notes may cover** (`memory_daily_floor`). The run
  covers nothing said before it. The floor is not exported. Two actions set
  it:
  - **Forget everything** in `/memory`, which also deletes the notes, so the
    next run does not rebuild the forgotten days.
  - **Turning memory back on**, with the database's clock, so nothing said
    while memory was off reaches a note. Turning it on while it is on
    leaves the floor alone.
- **Forget during the turn.** The run reads the floor again after the model
  turn and stores nothing when it moved.
- **Only daily notes.** `/memory` with no entries or procedures but with
  daily notes says so and offers Forget everything, whose question then
  names the daily notes.
- **A note's line breaks** (`\r\n`, `\r`, U+2028, U+2029) become `\n`
  before it is stored, so the `> ` quoting covers every visual line.
- **Export.** The notes are in a section of their own, `daily_notes`, in
  the memory package. That leaves the memory section's version as it is.
- **Fixed text** is in English and Russian (plan 0154).
- **Privacy.** The privacy line says that the notes are kept for a year and
  are sent to the model with every request.

## Approach

### Chunks and waves

| Chunk | Contents | Tier (Jev) | Depends on | Wave |
| --- | --- | --- | --- | --- |
| C1 | Migration `081_memory_daily_notes.sql`; store methods (save one row per day, list a date range, the days that have rows, forget, prune); Forget everything deletes the notes; the `daily_notes` export section and its registration; `schedule` constants and job ID; the memory package's note type and repository interface | Complex (Jev: complex at 0.52, under the bar; Complex for the export and restore rules) | — | 1 |
| C2 | History reader for one local day with the clean split and a count of left-out replies; the mark times on session records | Complex (Jev: complex at 1.0) | — | 1 |
| C3a | Job type and run: days covered, message, input limits, reply decoding, storing, pruning; job registration; the section's hookup in `wiring.go` | Complex (Jev: complex at 0.98, for C3 before the split) | C1, C2 | 2 |
| C3b | Prompt section and `daily_notes_read`, as methods of the memory service, so the broker registers the tool with the memory tools | Complex (the critique split C3; the section's limits and trust frame need care) | C1 | 2 |
| C4 | Memory settings switch, help and privacy text, Research reads notes, README, `docs/architecture.md`, `docs/operations.md` | Simple (Jev: simple at 0.38, under the bar; Simple because it copies the weekly review switch and the Research message) | C1, C3a | 3 |

- **Shared files.**
  - C3a owns `internal/wiring/wiring.go`.
  - C3b owns the memory files of the section and the tool.
  - C4 owns `internal/wiring/research.go`, `internal/research`, and
    `internal/telegram`, help topics included.
- **Fixed text.** Each file keeps its own text (`locale.T`).
- **Migration number.** Checked against `main` again just before landing.

## Files affected

- `internal/store/sqlite/migrations/081_memory_daily_notes.sql` and
  `internal/store/sqlite/memory_daily.go`
- `internal/store/sqlite/conversation_history.go`: session mark times
- `internal/conversation`: `SessionRecord` mark times
- `internal/conversation/history`: the day reader
- `internal/memory`: the daily notes job, the prompt section, the tool, the
  export section
- `internal/schedule/daily.go`
- `internal/wiring`, `internal/telegram/memory.go`, help topics
- `internal/research`: the notes in the run's message
- README, `docs/architecture.md`, `docs/operations.md`

## Validation

- **Integration tests,** on a temporary SQLite store with the fake model
  runtime and session file fixtures.
  - **The split:**
    - A clean conversation keeps every message.
    - A marked conversation keeps the user's messages and the replies before
      the marked turn.
    - The marked turn's own reply is left out, even when its timestamp comes
      before the mark.
    - A forwarded message and a private conversation's later replies are
      left out.
    - A message holding only `[system]` paragraphs or the attached-files
      list is dropped. A voice transcript is kept.
    - A scheduled run's session file in the same directory is not read.
    - Another principal's conversations are not read.
    - The day ends at local midnight, also across a daylight-saving change.
  - **The run:**
    - It stores the note.
    - It makes no turn when memory is off, when there are no messages, or
      when the day already has a row.
    - It makes up a missed day within the last 3.
    - A reply that does not parse stores nothing, and the next run tries
      the day again.
    - An empty note stores an empty row.
    - An overlong note is cut.
    - User messages over 1000 characters and replies over 600 are cut.
    - Past 48 KiB the oldest messages drop, and the message says so.
    - Notes older than 365 days are pruned.
    - Nothing said while memory was off is covered after it is turned on.
    - A Forget everything during the turn leaves no note.
    - A note's line breaks are normalised.
  - **The section and the tool:**
    - The section lists 7 days, newest first, within the limit.
    - Over the limit, older days drop first and are named.
    - The section is the same text for every turn of a day.
    - The section is empty while memory is off.
    - The section names the days with replies left out.
    - The tool rejects a range longer than 31 days.
    - Another principal's notes are never visible.
  - **The switch:**
    - On creates the job.
    - Off deletes the job and keeps the notes.
    - Forget everything deletes the notes.
    - On after a pause in `/jobs` creates the job anew.
    - `/memory` with only daily notes offers Forget everything.
    - Turning memory back on sets the floor.
  - **Export:** restore round-trips the notes.
  - **Research:**
    - The run's message carries the notes.
    - With no notes, or memory off, it carries none.
- **A check in production after deploy.**
  1. Turn Daily notes on and chat for a day.
  2. The next day, ask "what did we talk about yesterday?".
  3. Check the turn's trace: the answer came without a call to
     `conversation_search` or `daily_notes_read`.
- Formatting, module, test, vet, build, and plan checks.

## Risks and open questions

- **Thin notes.** Most replies come after outside content, so many notes will
  hold only what the user wrote. The section points to `conversation_search`
  for the rest. A second, marked note read through a third-party tool is the
  follow-up if this proves weak.
- **A wrong split becomes a 7-day injection.** The split is covered by
  fixtures, and the frame still says the notes are data.
- **Missed days.** A day more than 3 days back when the run next runs gets
  no note.
- **A resume in `/jobs` keeps the creation time.** Pausing and resuming the
  job in `/jobs` keeps when it was created, so a resume there can cover up
  to 3 days from the pause. That is accepted.
- **Cost.** At most one tool-less turn a day per user, on the chat model, and
  none on a day with no chat.
- **Out of scope.**
  - Listing notes in `/memory`.
  - Notes on scheduled runs' reports.
  - Eval cases.
