# 0196 — Photos sent together are one turn, and no cap on files per conversation

Status: `done`

## Context

A conversation held at most 10 files and 50 MB. The cap was a fixed bound on
disk and memory, not a need of the model, and a user ran into it. Telegram also
delivers every photo as its own message, even inside an album. The first photo
started a turn, and the others were refused with the busy reply and never
reached the model, so they had to be sent again. Plan 0117 joined texts that
arrive together and left albums out of scope.

## Goal

- A conversation takes any number of photos and files.
- Photos and files sent together, as an album or one by one, reach the model in
  one turn.

## Decisions

- **Both conversation caps are removed.** The limits per file stay: 5 MB for an
  image, because of the model's input, and 20 MB for any other file, because of
  Telegram. Files are still deleted when the conversation closes.
- **Photos and files merge as texts do.** The run rules of plan 0117 hold: one
  sender, chat and tab, the message length limit for the joined captions, and
  no growth of a run that was already stored. A run holds only texts or only
  media.
- **The poller waits for the rest.** Telegram may split an album between two
  batches. While a batch ends in a photo or a file of an authorized user, the
  poller waits 3 seconds and fetches again from the same offset, which confirms
  nothing. It goes on when nothing new came, or after 9 seconds. Other updates
  wait too, which is accepted.
- **What stands alone.** A caption that starts with `/`, one a secret guard
  claims, and any caption while an intake waits for the user's message.
  Forwarded media joins only forwarded media, so a turn never mixes the user's
  own message with someone else's.
- **One bad file does not cost the others.** The rest get their turn, and a
  reply names each file that was left out and why. A video in an album is one of
  these. The note is best effort, since the turn is already stored.
- **One turn holds at most 200 MB of files**, ten of the largest size, since
  they stay in memory until the turn is stored. This bounds a turn, not the
  conversation. Files past it start another run, which gets the busy reply.
- **Reading earlier conversations skips photo bytes.** The history reader
  dropped entries over 4 MB and stopped after 32 MB of a file, so a message
  with many photos, or what follows many of them, would be missing from titles
  and search. Both limits now count everything but the photos.
- **The limit on one runtime event grows with the prompt's images**, because Pi
  repeats them in its events.

## Approach

1. Remove the caps and the reply about a full conversation.
2. Merge media runs in the poller and wait for the rest of an album.
3. Fetch every file of a run, collecting refusals.
4. Size the event limit by the prompt's images.
5. Leave photo bytes out of the history reader's limits.
6. Update the architecture document.

## Files affected

- `internal/attachment/attachment.go`
- `internal/telegram/service.go`, `media.go`, `client.go`, `commands.go`
- `internal/runtime/pi/runtime.go`
- `internal/conversation/history/history.go`
- `docs/architecture.md`

## Validation

- Integration tests: an album in one batch, an album split between batches,
  separate photos, more than 10 files, one unusable file among good ones, a
  retry that does not answer twice, and a large image repeated in an event.
- The configured format, module, vet, race test, build, and plan checks.

## Risks and open questions

- A photo that arrives after the wait still gets the busy reply.
- Every photo or file is answered about 3 seconds later.
- Photos stay in the model's context until the conversation closes or is
  compacted, so a long conversation with many of them uses more quota.
