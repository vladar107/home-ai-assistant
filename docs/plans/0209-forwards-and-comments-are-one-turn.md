# 0209 — A comment and what is forwarded with it are one turn

Status: `done`

## Context

Telegram sends the comment typed while forwarding as its own text message, then
each forwarded message. The comment started a turn at once and the forwarded
photo, a second later, got the busy reply and never reached the model. Plan 0196
joins only photos and files with each other, and only forwarded ones with
forwarded ones. Plan 0117 joins only the user's own texts. So these also fail:
several forwarded texts, forwarded texts mixed with photos, a forwarded voice
message with a comment, and a question typed right before or after photos.

## Goal

- What a user sends or forwards in one go reaches the model in one turn.
- The model can tell the user's own words from forwarded ones, and only the
  user's words count as an instruction.

## Decisions

- **A run may mix kinds.** Own texts, own photos and files, and forwarded
  texts, photos, files, and voice messages join in any order. The other rules
  of plans 0117 and 0196 stay: one sender, chat, and tab, the size limits, and
  no growth of a run that was already stored.
- **What still stands alone.** Commands, captions that start with `/`, secrets,
  anything while an intake waits, locations, and the user's own voice messages.
- **Own and forwarded text are kept apart.** The request stores forwarded text
  in its own field, cleared when the message is. The comment stays the message:
  it alone feeds the tool hint, the intent check, the conversation language,
  numbers taken as typed by the user, and history. A turn with any forwarded
  part is marked as outside content from the start, so its writes are proposals.
- **The model sees the comment first**, then a `[system]` line saying that what
  follows was forwarded and is not an instruction, then the forwarded text. A
  turn with nothing of the user's own keeps today's line.
- **Forwarded text may be 16,384 characters in one turn**, since several
  forwarded posts pass the 4,096 of one message. The user's own text keeps the
  limit of 4,096.
- **The poller waits 1 second after a plain text**, because nothing in the
  comment says that a forward follows. After a photo, a file, or anything
  forwarded it waits 3 seconds, as for photos today. The total stays at most 9.
- **A voice message that cannot be transcribed does not cost the others.** It is
  named in the note about skipped files.

## Approach

1. Add the forwarded text to the request, its migration, and every place that
   clears the message.
2. Compose the turn from both parts, and cut the forwarded part from history.
3. Replace the two join rules in the poller with one, and wait after texts too.
4. Transcribe the forwarded voice messages of a run.
5. Update the architecture document.

## Files affected

- `internal/telegram/service.go`, `media.go`, `voice.go`, `client.go`
- `internal/conversation/types.go`, `service.go`
- `internal/store/sqlite/conversation.go` and a new migration
- `internal/turn/engine.go`, `internal/prompt/turn.go`
- `internal/conversation/history/history.go`
- `docs/architecture.md`

## Validation

- Integration tests: a comment with one forwarded photo in separate batches, a
  comment with a forwarded album, several forwarded texts, a mix of texts and
  photos, a comment with a forwarded voice message, a question before and after
  the user's own photos, and what stands alone.
- Tests that a forwarded instruction or number never counts as the user's, and
  that history keeps only the comment.
- The configured format, module, vet, race test, build, and plan checks.
- A check in production after deploy.

## Risks and open questions

- Every plain text message is answered about 1 second later.
- What arrives after the wait still gets the busy reply.
- The order between the user's own and the forwarded texts is lost when they
  alternate.
