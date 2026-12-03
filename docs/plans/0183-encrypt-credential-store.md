# 0183 — Encrypt the integration credential store at rest

Status: `abandoned`

Abandoned before implementation: the operator decided the integration credential store does not
need encryption at rest.

## Context

Integration credentials sit as plaintext JSON files under `data/integrations/<principal>/`:
one `<integration>.json` per connection, mode 0600 inside 0700 directories
(`internal/integration/credentials.go`). They hold OAuth grants (refresh and access tokens)
for MCP servers since plan 0156, MCP keys, the Google account grants and the Notion token.
Backups and filesystem snapshots of the data folder keep them after a disconnect, so
revoking at the service is the only real removal today (`docs/operations.md`, MCP
disconnecting). Plan 0156 left encryption at rest as a follow-up for every integration
(Kaneo HAI-12).

Three places open the store from the same directory: the Google connector, the Notion
connector, and the MCP wiring. The Google connector also lists the principal directories
to remove legacy grants. The Notion token script and operator-placed MCP keys write
plaintext records that the store adopts.

The model subscription's `auth.json` lives in each principal's Pi agent directory. Pi
reads it, refreshes it and rewrites it itself under its own file lock. Concurrent turns of
one principal coordinate only through that lock (`internal/connection/access.go`,
`internal/runtime/pi/runtime.go`).

## Goal

A copied data volume, backup or snapshot taken after this change exposes no integration
token. Every record in the integration store is sealed with a key that never lives in the
data folder. Existing plaintext records are sealed on the first start, with no reconnects.

The model subscription's `auth.json` stays plaintext in this plan (see Decisions). The
operations doc says so, and it says that `sessions/` holds plaintext conversation content,
so nobody reads this as "the volume is encrypted".

## Decisions

- **Scope: the whole integration store, not `auth.json`.** Consult (advisor): is the
  model subscription's `auth.json` in scope? Decided: out of scope, with a follow-up card.
  Pi owns that file's read, refresh and rewrite cycle and its locking. A decrypted copy
  with a sync-back would lose rotated refresh tokens across concurrent turns or a restart,
  and the user would be logged out. A lead for the follow-up: a local Pi 1.6.0 install has
  an `--api-key` flag and a pluggable auth storage backend. If the pinned Pi version can
  take a per-turn access token that way, Go could own an encrypted `auth.json` and the
  follow-up would be small. This was not checked at the pinned 1.1.0.
- **Cipher: AES-256-GCM from the Go standard library.** No new dependency. A random
  96-bit nonce per write. Records are rewritten rarely (connect, token refresh), so random
  nonces stay far below GCM's limit.
- **Envelope: versioned JSON.** `{"v":1,"key":"<fingerprint>","nonce":"…","data":"…"}`.
  The fingerprint is the first 8 bytes of SHA-256 over the key, in hex. It lets a wrong key
  be reported as a wrong key and leaves room for rotation later. Ciphertext and nonce are
  base64.
- **Binding: the record's place is authenticated data.** The associated data is a fixed
  label, the envelope version, the principal directory name and the integration name, each
  length-prefixed. A sealed record cannot be moved to another principal's or integration's
  slot: it fails to open there. This does not stop someone with write access to the folder
  from planting a plaintext record, which the store adopts; that risk is unchanged from
  today and accepted.
- **Failure reads as an error, never as "not connected".** A record that fails to open
  (wrong key, moved file, truncated envelope, bad base64, unknown `v`) is reported as an
  error for that integration and left in place. The read path never deletes or rewrites
  it. The user recovers the usual way: Disconnect removes the record, and Connect
  overwrites it.
- **Writes are serialized per record.** With one shared store, a per-record lock covers
  both a write and the rewrite that adopts a plaintext record on read. An adopting reader
  therefore cannot overwrite a grant that a concurrent refresh just sealed. Every write
  stays temporary file, fsync, rename.
- **Key source: a Docker secret, base64 text of 32 random bytes.** The setting is
  `HOME_AGENT_CREDENTIAL_KEY_FILE`. It is read like the other secret files in
  `internal/config` (small regular file, exact length after decoding). The source is the
  Keychain item `home-agent.credential-store-key`, materialized on the NAS by
  `scripts/nas-sync-secrets` like the other secrets. Config refuses a key file inside
  `HOME_AGENT_DATA_DIR`, since the key there would defeat the purpose.
- **The key is required whenever a store user is enabled.** If Google, Notion or MCP is
  enabled and no key is set, start fails with a message naming the setting. There is no
  plaintext mode.
- **A wrong key fails start; one bad record does not.** The start pass first reads every
  record and changes nothing. If sealed records exist and none carries the configured key's
  fingerprint, start stops with a message to restore the right key, so the store never ends
  up under two keys. A single foreign or corrupt record among good ones is logged and
  errors for that integration alone.
- **Conversion on start, plus adoption on read.** Once the check passes, the start pass
  seals every plaintext record, before connectors start. A plaintext record that appears later (the Notion token script,
  an operator-placed MCP key) still reads and is rewritten sealed on that read. The scripts
  keep writing plaintext, so they need no key.
- **Stray temporary files are removed.** The start pass deletes leftover temporary files
  from an interrupted write. It matches only the store's own temporary-name pattern and the
  Notion script's, since those can hold plaintext tokens, and skips files younger than ten
  minutes so a running script keeps its file. It deletes nothing else.
- **No rotation in this plan.** One key. Losing it means every user reconnects their
  integrations (no data is lost beyond the grants). The fingerprint field keeps rotation
  (a previous-key setting plus a reseal pass) a small follow-up.
- **One shared store.** Wiring builds one `*integration.Credentials` with the key and
  passes it to Google, Notion and MCP. Their configs stop taking a credentials directory.
  The store gets a method that lists principal directories for the Google legacy cleanup.

## Approach

1. **Sealed store** (`internal/integration`). `NewCredentials(root, key)`. `write` seals
   the JSON record into the envelope. `read` opens envelopes and accepts a legacy
   plaintext record, rewriting it sealed under the record's lock. Add `Seal(ctx)`, the
   start pass: read every record first and fail on a wrong key without writing anything,
   then seal plaintext records and remove stray temporary files. Add `Principals()`. Kinds
   still never cross: a key never reads as a grant, and a grant never reads as a key.
2. **Config and wiring.** Add `HOME_AGENT_CREDENTIAL_KEY_FILE` to `internal/config` with
   the required-when rule and the data-folder check. Wiring builds the one store, runs
   `Seal` before any connector starts, and hands the store to Google, Notion and MCP.
   Google's legacy-grant cleanup uses `Principals()`. Update the tests that build the store
   or set `CredentialsDir`. Add the key to the ignored local `.env` so the operator's
   GoLand server keeps starting.
3. **Deployment plumbing.** Add the `credential-store-key` secret to
   `deploy/compose.app.yaml`. Add the Keychain check and materialize step to
   `scripts/nas-sync-secrets`. Add the setting to `deploy/nas.env.example`, the ignored
   `deploy/.env.nas`, and the local run script's secret handling. This does not touch
   `scripts/deploy-app-nas`, which plan 0182 edits.
4. **Docs.** In `docs/architecture.md`, describe the sealed store. In
   `docs/operations.md`:
   - creating the key (`openssl rand -base64 32` into `scripts/keychain-set-secret`)
   - what losing the key means
   - the rollback rule: an image older than this plan cannot read sealed records, so
     going back means users reconnect
   - the residue rule: backups and snapshots taken before the first start still hold
     plaintext tokens, so prune them or have users reconnect to rotate the tokens
   - that `auth.json` and `sessions/` stay plaintext
   - replace the "not encrypted at rest" paragraph
   The `docs/operations.md` edits wait for plan 0182 (HAI-13), which edits the same file,
   and are rebased on top of it.
5. Operator: store the key in Keychain, sync secrets, take a data backup, deploy, and check
   that the start pass sealed the records and that each integration still works. Then
   delete that backup, since it holds plaintext tokens.

Chunks, one commit each, run in order. C1 and C2 are pushed together, because after C1
alone `main` needs a key that the deployment does not yet supply:

- **C1 Sealed store, config and wiring** (Jev: complex 0.37 for the store and complex 0.79
  for the wiring, classified apart; merged so that the commit builds, since the constructor
  change and its callers must land together; Opus worker). Steps 1 and 2. Acceptance: the
  store, config and wiring tests under Validation, and the full and race suites.
- **C2 Deployment plumbing** (Jev: simple 0.66, below the threshold; taken as simple
  because it copies the existing secret pattern in compose and the sync script; Sonnet
  worker; after C1). Step 3. Acceptance: `docker compose config` renders with the secret,
  `shellcheck` and `bash -n` pass on the changed scripts, and the local run script starts
  the app with the key.
- **C3 Docs** (classified with C2 as simple; Sonnet worker; after C2 and plan 0182's
  commits). Step 4. Acceptance: the docs cover each point in step 4.

## Files affected

- `internal/integration/credentials.go`, a new sealing file beside it, and tests
- `internal/config` (new key setting and its tests)
- `internal/wiring/wiring.go`, `internal/connectors/google/service.go`,
  `internal/connectors/notion/service.go`, `internal/connectors/mcp` (store handed in), and
  the tests that build the store
- `deploy/compose.app.yaml`, `deploy/nas.env.example`, `scripts/nas-sync-secrets`, the
  local run script
- `docs/operations.md`, `docs/architecture.md` (the store's description)
- Ignored, not committed: `.env`, `deploy/.env.nas`

## Validation

- Store integration tests on a real temporary directory:
  - a sealed file contains no token bytes
  - the same principal and integration read it back
  - a sealed file copied to another principal or integration fails with an error, not
    "not found"
  - a wrong key fails with an error naming the key mismatch
  - a plaintext key or grant reads and is sealed on read
  - `Seal` converts every plaintext record, leaves sealed ones alone, and changes nothing on
    a second run
  - `Seal` removes only old files matching the two temporary-name patterns and leaves
    unrelated and recent files alone
  - `Seal` with the wrong key fails and changes nothing, including plaintext records; one
    foreign record among good ones does not fail it
  - a truncated envelope, bad base64 and an unknown `v` read as errors
  - Disconnect removes an unreadable record, and Connect overwrites it
  - concurrent adoption-on-read and grant writes never lose the newer grant (race suite)
  - key and grant kinds still never cross
- Config tests: missing key with a store user enabled fails; a bad length fails; a key file
  inside the data folder fails; no store user means no key needed.
- Wiring test: start with plaintext records seals them before connectors read them, and
  Google, Notion and MCP still read their credentials.
- Full suite, race suite, vet, build, `scripts/check-plans`.
- Live, by the operator after deploy: records on the NAS are envelopes, and Google, Notion
  and a Kaneo MCP call still work.

## Risks and open questions

- **Residue in old copies.** Sealing in place does not reach backups or snapshots taken
  before it, nor freed disk blocks. Only pruning them or rotating the tokens closes that.
- **Key loss and the backup boundary.** The key must stay out of the data backup. If the
  secrets folder is inside the backed-up path, both land in one copy and the protection is
  void. The operator should confirm the NAS secrets folder is outside the data backup set.
- **Rollback.** An image older than this plan reads sealed records as invalid. A rollback
  means reconnecting integrations.
- **`auth.json` follow-up.** The model subscription tokens remain the most valuable
  plaintext on the volume. File a follow-up card that starts by checking the pinned Pi for
  a per-turn credential source. A cheap interim is excluding `auth.json` from backups.
