# 0211 — Photo checks in shadow mode

Status: `done`

## Context

A photo reaches the model as pixels, and the screener reads only text. So an instruction inside a
forwarded screenshot or a photographed letter is never screened. Jev accepts images, but TypeSafe
calls that a prototype feature whose format, answers, and limits may change between releases. This
deployment can try it, as long as a wrong or missing answer has no effect.

## Goal

- For a user who turned it on, each forwarded JPEG or PNG gets the two scores the text screener
  asks for, with latency and token use, in the log.
- No reply waits for a check, changes because of one, or fails with one.
- A user who did not turn it on sends nothing, and neither does a private conversation.

## Decisions

- **Shadow only.** The result is logged and counted. It marks no conversation as suspicious.
- **The check starts when the message is queued**, beside the turn and not inside it. This needs no
  migration, and there is nothing for the turn to wait for. A restart loses a running check, and a
  message that is delivered twice is checked once.
- **Each file says whether it was forwarded.** Today only the whole message does, and the user's own
  photo may travel with a forwarded text.
- **Its own switch, "Photo checks"**, off by default and independent of "Safety checks". A photo
  cannot be redacted, so the page says that faces, addresses, and card numbers are sent as they are,
  and that TypeSafe does not say how long it keeps images.
- **Every image is encoded again** as a baseline JPEG of 280 to 1568 pixels a side, scaled down or
  padded as needed. Jev rejects other sizes and advises against progressive JPEG, which Telegram
  often sends. This also drops the metadata. WebP, GIF, and images over 8 megapixels are skipped, since
  decoding a larger one can take a quarter of the container's memory.
- **One photo at a time, 10 seconds each, and a minute for a whole message**, so an outage cannot
  collect photos in memory.
- **The switch and the private mark are read before the first photo waits, and again before each
  one**, since the turn beside the check may read private content between two of them.
- **A photo the user forwards from their own chats counts as forwarded.** Telegram does not always
  say whose it was, so the page promises only that photos sent without forwarding stay out.
- **A long command reply is sent in parts.** The new line takes `/privacy` over Telegram's limit for
  a user with everything on, and the whole reply would be refused.
- **Photo calls stay out of the `home_agent.judgment.requests` counter and its duration.** An alert
  watches it for a total failure of the text checks, and a photo that succeeds would hide one. The
  log has the latency. The decision counter gets the purpose `screen_photo`.
- **The log has the principal, the request, the position, the scores, the tokens, and the sizes**,
  and never the photo, its text, or its file name.
- **The thresholds are the text screener's**, only to count what they would have flagged. The raw
  scores are logged, so other thresholds can be tried later.

## Approach

1. `internal/attachment`, `internal/telegram`: the forwarded mark on a file.
2. `internal/judgment`: preparing the image, the request with an image, and the photo screener,
   apart from the text checks.
3. `internal/conversation`: start the check once a request is created.
4. Wiring, the settings page, `/privacy`, and app help.
5. Score a synthetic set in English, Dutch, and Russian through the real code: injected
   screenshots, ordinary photos, letters, tickets, and receipts. The set and its test stay out of
   the repository. If injected and ordinary images do not separate, this does not ship.
6. Documentation.

## Files affected

- `internal/judgment`, `internal/conversation`, `internal/telegram`, `internal/attachment`
- `internal/wiring/wiring.go`
- `docs/architecture.md`, `docs/operations.md`, `README.md`

## Validation

- The configured formatting, module, vet, test, build, and plan checks.
- Integration tests: the switch off, a private conversation, the user's own photo beside a
  forwarded one, a slow and a failing service that leave the reply as it was, and a log without
  photo data.
- The synthetic set.

## Risks and open questions

- Real forwarded photos will rarely hold an injection, so shadow mode measures false positives,
  latency, and cost. Only the synthetic set measures misses.
- A photo sent as a file keeps its rotation mark only in the metadata, so it is checked sideways.
- A very long screenshot becomes too small to read once it is scaled down.
- Two weeks of shadow results and the recommendation go to the ticket, not to this plan.
