# Operations

Production changes are explicit and operator-driven from the Mac. Never paste
tokens, passwords, or keys into repository files, command arguments, chat, issues,
or CI settings: the scripts read secrets from standard input or macOS Keychain.
Clear the clipboard after any manual paste.

Telegram allows one `getUpdates` poller per bot. Never run the local server while
the NAS is polling with the same token.

## 1. Telegram bots and users

Create two bots with `@BotFather` and disable group joins (`/setjoingroups`) on both:

- **Hearthkeeper**: the assistant. The application registers its command menu.
- **Hearthwatch**: send-only Grafana alerts, with its own token.

Each authorized user opens a private chat with Hearthkeeper and sends one message.
List their numeric IDs (the token is read from `.env`, and message text is never
printed):

```sh
scripts/telegram-list-users main
cp deploy/telegram-users.example.json deploy/telegram-users.json
chmod 600 deploy/telegram-users.json   # fill in IDs, principal IDs, display names
```

The users file is allowlist configuration, not a secret, and holds one or two users.

**The assistant's name.** `HOME_AGENT_ASSISTANT_NAME`, `HOME_AGENT_ASSISTANT_NAME_RU`
(defaults to the English one) and `HOME_AGENT_ASSISTANT_GENDER` (`feminine` or
`masculine`, required with a name) are the assistant's identity in mail to outsiders: the
mailbox's display name defaults to the name, every proposed mail is signed in code with the
name (the Russian one in Russian mail), and routine replies use the Russian gender. A name
is 1 to 32 characters. Chats never use it, and the bot never touches its Telegram profile:
set the bot's name, descriptions and avatar by hand in `@BotFather`.

For alerts:

```sh
scripts/keychain-set-secret grafana.telegram-alert-bot-token
scripts/telegram-list-users alerts
scripts/keychain-set-secret grafana.telegram-alert-chat-id
```

## 2. Local development

```sh
cp .env.example .env && chmod 600 .env
go run ./cmd/home-agent        # or run cmd/home-agent/main.go in GoLand from the repo root
curl --fail http://127.0.0.1:8080/healthz
curl --fail http://127.0.0.1:8080/readyz
```

`.env` is loaded from the working directory. Conversation needs the pinned Pi
version authenticated locally:

```sh
pi --version                                   # must match HOME_AGENT_PI_VERSION
pi auth check --provider openai-codex --json
```

If GoLand does not inherit the shell `PATH` (for example with `fnm`), set
`HOME_AGENT_PI_BINARY` and `HOME_AGENT_PI_NODE_BINARY` to absolute paths.

When upgrading Pi, change the version in the `Dockerfile`, the config default,
both env examples, the compose default, and the ignored `.env` and
`deploy/.env.nas` together, and upgrade the Mac's global install at the same
time; the app refuses to start on a mismatch.
Since 1.0, Pi ships codemode, `tool_search`, MCP, and llama.cpp as built-in
extensions. `--no-extensions` keeps them off, so check after each upgrade that
a turn only offers the app's own tools. Pi must never receive a TypeSafe key
(`TYPESAFE_API_KEY`): judgments go through the app, which redacts text and
sends a photo only for a user who turned photo checks on.

Tests need no credentials, Node, or Pi. They use temporary SQLite databases, a
loopback Telegram simulator, and a Go subprocess that speaks Pi's RPC protocol:

```sh
go test -race -gcflags='modernc.org/sqlite/lib=-race=false' -gcflags='modernc.org/libc/...=-race=false' ./...
```

The race detector skips the generated SQLite code, which would take most of the run's
time; races in this repository's code are still reported.

Live smoke check after conversation changes: `/status` and `/privacy` answer without
a model turn (`/status` reads the subscription usage); ordinary text gets a reply that remembers context; `/cancel` stops a slow
turn; `/new` forgets context; a second message during a turn gets a busy reply; an
unknown account and group chats are ignored; a restart mid-turn reports the
interruption without replaying it.

## 3. Prepare the NAS

Enable SSH on the NAS, verify its address, port, account, and host-key fingerprint
through a trusted interface, then install a dedicated encrypted key:

```sh
ssh-keygen -t ed25519 -a 64 -f ~/.ssh/home_nas_ed25519 -C "home-nas deployment"
ssh-copy-id -i ~/.ssh/home_nas_ed25519.pub <nas-user>@<nas-address>
```

```sshconfig
Host home-nas
    HostName <nas-address>
    User <nas-user>
    IdentityFile ~/.ssh/home_nas_ed25519
    IdentitiesOnly yes
    AddKeysToAgent yes
    UseKeychain yes
    HashKnownHosts yes
```

```sh
ssh-add --apple-use-keychain ~/.ssh/home_nas_ed25519
ssh -o BatchMode=yes home-nas true
scripts/nas-preflight home-nas     # x86_64, Docker, Compose, free space, runtime UID/GID
```

The NAS account has no Docker socket access. The scripts open one interactive
`ssh -tt` session and `sudo` prompts for the password. Stop if the host key ever
changes unexpectedly.

Create the project directories as the deployment account, not with `sudo`:

```sh
ssh home-nas 'umask 077; for d in deploy config data secrets; do install -d -m 700 /volume1/docker/home-ai-assistant/$d; done'
cp deploy/nas.env.example deploy/.env.nas && chmod 600 deploy/.env.nas
scripts/keychain-set-secret home-agent.telegram-bot-token
```

Set `NAS_RUNTIME_UID` and `NAS_RUNTIME_GID` in `deploy/.env.nas` to the values
`nas-preflight` printed. No secret value goes into that file.

## 4. Deploy

Deploy monitoring first, from the separate `home-monitoring` repository
(`scripts/deploy home-nas`). It creates the `home-observability` network the
application joins.

Once per NAS, log Docker in to GHCR with a `read:packages` token:

```sh
ssh -tt home-nas 'sudo docker login ghcr.io'
```

Once per Mac, let the GitHub CLI read packages, so the deployment can resolve a
tag to its digest:

```sh
gh auth refresh -h github.com -s read:packages
```

Push `main`, wait for the "Production image" workflow, stop the local poller, then
deploy:

```sh
scripts/image-tag
gh run list --workflow=image.yml --commit "$(git rev-parse HEAD)"
scripts/deploy-app-nas home-nas deploy/.env.nas
```

The script refuses uncommitted or unpushed state. Before it touches the NAS, it
resolves the commit's release tag to its digest in GHCR from the Mac and stops if
the tag is not published. It writes the Compose file and `runtime.env`, which pins
`HOME_AGENT_IMAGE_DIGEST`, copies the users, NAS roots, and MCP catalog files, and
syncs secrets from Keychain. It then pulls that digest, runs `docker compose up -d`,
and appends tag, digest, and commit to `deployments.log`. A tag that moves after the
resolution does not change what runs.

The application reads the users, NAS roots, and MCP catalog files only at startup,
and `up -d` keeps a running container whose image and Compose configuration are
unchanged. So when a copy changes one of those files, the script names it in
`deploy/restart-pending` on the NAS, prints `config files changed: <names> -
recreating home-agent`, and runs `up -d --force-recreate home-agent` instead. It
fails if the container is the same one afterwards, and clears the marker only once
the container was recreated, so a deploy that stopped earlier recreates it on the
next run.

```sh
ssh -tt home-nas 'cd /volume1/docker/home-ai-assistant/deploy && sudo docker compose --env-file runtime.env -f compose.app.yaml ps'
ssh home-nas 'tail -1 /volume1/docker/home-ai-assistant/deployments.log'
ssh home-nas 'curl --fail http://127.0.0.1:18080/readyz'
```

Each user then connects their own model subscription from `/settings`.

## 5. Integrations

Every integration is off for the deployment until enabled in `deploy/.env.nas`
(or `.env` locally). Each one then appears in each user's `/settings`, where
that user turns it on or off for themselves. Optional Compose overlays
(`deploy/compose.app.*.yaml`) are applied only while their integration is enabled.

| Integration | Enable | Secret | Notes |
| --- | --- | --- | --- |
| Notion | `HOME_AGENT_NOTION_ENABLED=true` | per user, via `scripts/notion-set-token <principal> [home-nas deploy/.env.nas]` | Internal connection with read, update, insert; share only the wanted pages. `HOME_AGENT_NOTION_CHAT_CONNECT=true` allows pasting the token in chat (deleted before verification). Writes off until the user enables them. |
| NAS files | `HOME_AGENT_NAS_ENABLED=true` | none | Set the mount paths in `runtime.env` and copy `deploy/nas-roots.example.json` to `deploy/nas-roots.json`. The shared folder is mounted read-only; homes and inboxes are writable, saves only add new files, and only roots marked `create_folders` get new folders. Mark every root granted to more than one user `shared`. The roots file is the access rule between users, so review it like one. |
| Google (Gmail, Calendar) | `HOME_AGENT_GOOGLE_ENABLED=true`, `HOME_AGENT_GOOGLE_CLIENT_ID` | `scripts/keychain-set-secret home-agent.google-client-secret` | Desktop-app OAuth client in a published Google project (no logo, so no verification) with the Gmail and Calendar APIs enabled and `gmail.readonly` and `calendar.readonly` on the consent screen. Each user connects any number of accounts by pasting the failed `localhost` redirect URL into the chat, then switches Mail and Calendar per account in `/settings`. |
| Assistant mailbox | `HOME_AGENT_ASSISTANT_MAIL_ENABLED=true`, `_ADDRESS`, `_CLIENT_ID`, `_TAGS`, optional `_DISPLAY_NAME` (the assistant's name), `_DAILY_SEND_LIMIT` (10) and `_POLL_INTERVAL` (5m) | `scripts/keychain-set-secret home-agent.assistant-mail-client-secret` and `home-agent.assistant-mail-refresh-token` | The household's one Gmail account for the assistant, with its own Google project and Desktop-app client, and a plus-tagged address per user. Authorized once from the Mac. New mail is triaged with one model run per thread on the user's subscription. See Assistant mailbox setup below. |
| Web | `HOME_AGENT_WEB_ENABLED=true`, optional `HOME_AGENT_WEATHER_HOME` | none | Search runs on the user's own subscription through the vendored `pi-web-search` extension; weather uses Open-Meteo. Locally set `HOME_AGENT_PI_WEB_SEARCH_EXTENSION=<repo>/third_party/pi-web-search/src/index.ts`. Re-check live search on every Pi upgrade. A search runs at `low` effort whatever the chat's effort is; its tokens are in `home_agent_model_tokens` with `home_agent_call="search"`, not in the turn's own token counts. Each query is checked by the application first (see the architecture's security model); `home_agent_search_checks` counts decisions by `verdict` (`allow`, `confirm`, `deny`) and `reason`. |
| NS trains | `HOME_AGENT_NS_ENABLED=true` | Keychain `ns.api-key` (Ns-App product at apiportal.ns.nl) | The same subscription must also include OV-fiets (the places API) for `ns_ovfiets`; without it, that tool answers that the subscription lacks OV-fiets while the other NS tools keep working. |
| Flight status | `HOME_AGENT_FLIGHTS_ENABLED=true`, optional `HOME_AGENT_FLIGHTS_MONTHLY_UNITS` (340) and `HOME_AGENT_FLIGHTS_QUOTA_RESET_DAY` (1); locally `HOME_AGENT_FLIGHTS_API_KEY` or `HOME_AGENT_FLIGHTS_API_KEY_FILE` | `scripts/keychain-set-secret aerodatabox.api-key`, synced as Docker secret `flights-api-key` | AeroDataBox on RapidAPI's free Basic plan; see the setup below. `flight_status` answers questions, and the trips loop follows the flights of tracked trips on their day of travel. Per-user "Flight status" switch, on by default. |
| Home Assistant | `HOME_AGENT_HA_ENABLED=true`; locally `HOME_AGENT_HA_TOKEN`, optional `HOME_AGENT_HA_URL` (default `https://ha.home`) | Keychain `home-assistant.token`, synced as Docker secret `ha-token` | One household long-lived token; see the setup below. The overlay `deploy/compose.app.homeassistant.yaml` reaches Home Assistant at `http://homeassistant:8123` through host-gateway, because it uses host networking and the NAS cannot reach the Caddy macvlan edge. Per-user "Home" switch in `/settings`, on by default. |
| Loose ends | none; uses each user's Google account when present | none | Per-user "Loose ends" switch (`loose-ends`), off by default. The job "Loose ends" runs daily at 07:20 in `HOME_AGENT_TIMEZONE`. The mail and calendar scan is a model turn on the user's own subscription and needs Gmail or Calendar; the chat tools work without them. See Loose ends below. |
| Parcels | `HOME_AGENT_PARCEL_SOURCES` (optional); uses the Home Assistant token and each user's Google account when present | none | Per-user "Parcels" switch, off by default. Home Assistant carrier integrations the operator assigns to a user are read every 10 minutes, and shipping mail is read by a model turn per run on the user's own subscription, capped at 10 messages a run and 40 a day. With no Home Assistant token, or no entries assigned, Parcels works on mail alone. See Parcels setup below. |
| Grafana | `HOME_AGENT_GRAFANA_ENABLED=true`, `HOME_AGENT_GRAFANA_PRINCIPALS`; locally `HOME_AGENT_GRAFANA_TOKEN`, `HOME_AGENT_GRAFANA_URL` (default `http://grafana:3000`), `HOME_AGENT_GRAFANA_PRINCIPALS` | Keychain `grafana.home-agent-token`, synced as Docker secret `grafana-token` | Read-only dashboards, PromQL, and LogQL for the named principals only; nobody else sees it in `/settings`. See the setup below. The overlay `deploy/compose.app.grafana.yaml` reaches Grafana by service name over `home-observability`. Per-user "Monitoring" switch, on by default. |
| Buses | `HOME_AGENT_BUS_ENABLED=true`, `HOME_AGENT_BUS_HOME_STOP`, optional `HOME_AGENT_BUS_CONTACT` | none | Live data from OVapi (plain HTTP, no key); the stop list is read daily from OVapi's GTFS archive by range requests. The home stop is any timing point code of the stop (`stop_code` in GTFS `stops.txt`). Planned trips and boards for stops OVapi has no live data for go to Transitous; set the contact, which its terms ask for, to label those requests. Its use is private and non-commercial. |
| Shared locations | `HOME_AGENT_LOCATION_ENABLED=true`, optional `HOME_AGENT_LOCATION_CONTACT`; retention `HOME_AGENT_LOCATION_PIN_TTL` (1h, 5m–24h), `HOME_AGENT_LOCATION_LIVE_SILENCE` (1h, 5m–24h), `HOME_AGENT_LOCATION_LIVE_GRACE` (15m, 0–2h), `HOME_AGENT_LOCATION_PRUNE_INTERVAL` (10m, 1m–1h) | none | A pin, venue, or live location a user shares is acknowledged without a model call and named through Transitous reverse geocoding; while fresh, its coordinates go into that user's turns, and `nearby_places` queries OpenStreetMap's public Overpass API. Only the latest position per user is kept; it is hidden once expired and deleted at the next prune, with SQLite `secure_delete` on. Changing a duration needs only a restart. Set the contact, which both services' terms ask for. Users forget their location in `/settings`. Places a user saves by name are kept until they delete them and 24 hours more for Undo, after which the prune removes them (see Saved places and arrivals). |
| Background tasks | `HOME_AGENT_TASKS_ENABLED=true`, optional `HOME_AGENT_TASK_TIMEOUT` (60m, 1m–6h) and `HOME_AGENT_PI_TASK_MODEL` (`<model>[:<effort>]`, default `gpt-6.1-sol:medium`) | none | The model hands a long request to a sub-agent: a second Pi process on the user's own profile and subscription, beside the chat and outside its turn slot, with read-only tools, 100 tool calls, 150 model calls, and the timeout. One runs per user and three wait behind it. Its report arrives as a reply to the request; `/tasks` lists and cancels them. A restart resumes a running task once; a second interruption fails it. Rows and reports are pruned 30 days after a task finishes. Watch `home_agent_task_runs_total` by outcome and the NAS memory of a long run before raising limits. |
| Watches | `HOME_AGENT_WATCHES_ENABLED=true` | none | Requires conversation. Departure watches are offered with the NS or bus connector, disruption watches with the NS connector; route watches with saved routes, home watches with the Home Assistant connector, weather watches with the web connector, and agent watches always. An agent watch runs one read-only model turn per check on its owner's subscription, every 30 to 1440 minutes (60 by default), at most one per user and two in all; five agent watches at hourly checks are about 120 turns a day, counted in the usual turn metrics. Each check runs under the owner's trains or buses switch, or Home switch for home watches, and a cycle asks NS or the bus services once per departure or station for all of a user's watches on it. Alerts reach only the owner's chat, with Mute today and Pause; `/jobs` pauses and deletes watches. Window states and finished alerts are pruned after 30 days, and an alert's text is cleared once it is sent or dropped. A watch with a language has each message rewritten by one tool-less model call on the owner's subscription, falling back to English after 30 seconds or when a number would change. Watch `home_agent_watch_checks_total` by kind and outcome, `home_agent_watch_alerts_total` by type and outcome, `home_agent_watch_rewrites_total` by outcome, and `home_agent_watch_upstream_errors_total`. |
| Saved routes | on with conversation and NS trains or buses | none | Migration 019 adds the `routes` table. Each user may save 20 routes, saved at once with Undo in a clean turn and confirmed after outside content, and deletes them in `/jobs`; station and stop names are looked up when a leg is proposed, so a renamed station or stop needs the route edited. A train or bus leg is checked only while the user's trains or buses switch is on; otherwise it is reported as a failed check. |
| Model and usage | on with conversation; `HOME_AGENT_PI_MODEL` (`<model>[:<effort>]`) is the chat default | none | `/model` lists the models in the user's own Pi catalog (`models-store.json`, refreshed by Pi) with their effort levels and changes the pair of one conversation until `/new`; background tasks use `HOME_AGENT_PI_TASK_MODEL`, not that choice; the Heads-up job runs on `HOME_AGENT_PI_HEADSUP_MODEL` (`<model>[:<effort>]`, default `gpt-6.1-sol:high`) unless it has its own model, the daily Research run on `HOME_AGENT_PI_RESEARCH_MODEL` (same form and default), and any model-turn job may have one; a model the user's catalog or usage does not offer falls back to the chat default. Scheduled model turns have their own limit, `HOME_AGENT_SCHEDULED_TURN_TIMEOUT` (5m, 5s–10m), and take no turn slot, so a chat message sent during a run is answered while it runs. `/status` reads the user's subscription usage live from an undocumented ChatGPT backend endpoint (`/backend-api/wham/usage`) with that user's own login, bounded to two seconds and cached for about a minute; the plan, the 5-hour and weekly percent used, and the reset times are shown, and account identifiers are never decoded, logged, or shown. When OpenAI changes the endpoint `/status` says usage is unavailable and nothing else stops. |
| Placeholders | on with conversation; `HOME_AGENT_PLACEHOLDERS=false` stops hiding | none | Email addresses and phone numbers reach the model as tokens such as `⟦email-k3f7qa example.com⟧`, kept per user in the `placeholder_values` table and pruned 120 days after last use; street addresses, calendar ones included, reach it as written (plan 0170; see "Personal values behind placeholders" in `docs/architecture.md`). `false` hides nothing for every user but still resolves tokens already in conversations; there is no per-user switch. A run whose vault cannot be read or written fails with the ordinary reply and logs `placeholder.vault.failed` with its `stage`. |
| Voice and pictures | on with conversation | none | Each user's own ChatGPT login, read from their Pi profile and refreshed under Pi's `auth.json` lock, reaches two undocumented ChatGPT backend endpoints: `/backend-api/transcribe` for voice notes and audio files (up to 20 MB; the transcript becomes the turn), and `/backend-api/codex/responses` with the hosted `image_generation` tool for `generate_image`, carried by `HOME_AGENT_PI_MODEL` without its thinking level. Pictures arrive as photos in the user's chat and spend that user's ChatGPT limits. There is no fallback: when OpenAI changes either endpoint, `telegram.voice.failed` or `imagegen.failed` logs show the status and the feature stops until the client in `internal/chatgpt` is updated. |
| TypeSafe checks | `HOME_AGENT_TYPESAFE_ENABLED=true` | `scripts/keychain-set-secret typesafe.api-key` | Each user opts in. Nothing is sent for users who have not. A failed check leaves the turn unchanged. The same key serves "Photo checks", a separate per-user switch, off by default, that sends forwarded photos unredacted in shadow mode; read its results in Loki from `judgment.photo.completed` and `judgment.photo.skipped`. |
| MCP servers | On the NAS `HOME_AGENT_MCP_SERVERS_FILE_PATH`, `HOME_AGENT_MCP_NETWORK`, optional `HOME_AGENT_MCP_SERVERS_SOURCE` (default `deploy/mcp-servers.json`); locally `HOME_AGENT_MCP_SERVERS_FILE`. With `oauth` entries also `HOME_AGENT_MCP_OAUTH_REDIRECT_URL`, `HOME_AGENT_MCP_OAUTH_CLIENT_ID` for a `metadata_document` entry, and on the NAS optionally `HOME_AGENT_MCP_OAUTH_FILES_PATH` | none for the deployment; a `key` server takes each user's own key and an `oauth` server each user's own sign-in, connected in `/settings` | The servers the operator lists in a catalog, each with a per-user switch that is off by default; all of a server's tools are offered in chat unless the entry hides them or is `only_listed`, every change asks for Confirm, and results count as outside content. The overlay `deploy/compose.app.mcp.yaml` mounts the catalog and joins the sidecar project's client network, which may hold only the application and the operator's relays; `deploy/compose.app.mcp-oauth.yaml` mounts the OAuth files directory. See MCP servers below. |

After changing a secret, run `scripts/nas-sync-secrets` and redeploy.

### Flight status setup

1. Create a RapidAPI account and subscribe to AeroDataBox's free Basic plan.
   It needs no card and cannot bill: past its 400 units a month RapidAPI
   refuses. Its terms allow no commercial use and ask for attribution, which the
   assistant adds wherever a user reads flight data.
2. Note the day of the month you subscribed: RapidAPI renews the units on that
   anniversary, not on the 1st. Set `HOME_AGENT_FLIGHTS_QUOTA_RESET_DAY` to it. The
   assistant's period starts at 00:00 UTC that day; RapidAPI's own remaining count
   stops lookups in the hours before the renewal's time.
3. Store the application key: `scripts/keychain-set-secret aerodatabox.api-key`.
4. Set `HOME_AGENT_FLIGHTS_ENABLED=true` in `deploy/.env.nas`, run
   `scripts/nas-sync-secrets`, and deploy as for NS. Locally, set
   `HOME_AGENT_FLIGHTS_API_KEY` in `.env`.
5. Check it: ask for a flight departing today, then compare the period's units
   in Grafana (`home_agent_flights_units`, used against budget) with RapidAPI's
   usage page.

One lookup costs two units. The default budget of 340 units leaves 60 of the
free plan's 400 for the operator's own checks and a count lost with the database;
questions may use 100 of them a month and one user 50, and tracking the rest. A
tracked leg costs eight or nine lookups. When the household budget or RapidAPI's
quota is spent, lookups stop until the next period and each user with a flight
in the tracking window is told once.

To rotate the key, regenerate it in RapidAPI, store it again with
`scripts/keychain-set-secret aerodatabox.api-key`, run `scripts/nas-sync-secrets`,
and restart the application. A refused key, or one not subscribed to AeroDataBox,
stops every lookup until a restart, logs `flights.request.failed` with
`error_class=unauthorized` or `not_subscribed`, and shows Flight status as
unavailable in `/settings`.

The upgrade path is AeroDataBox's Pro plan, about $8 for 5,000 units a month,
which also allows commercial use: raise `HOME_AGENT_FLIGHTS_MONTHLY_UNITS`, and the
tool's and each user's shares grow with it. Past that, FlightAware AeroAPI's
Personal tier would be a second implementation of the connector's provider.

### Home Assistant setup

1. Create a dedicated non-admin Home Assistant user ("Home Agent") and a
   long-lived access token for it.
2. Add the "Model Context Protocol Server" integration with the Assist API.
3. In Settings → Voice assistants → Expose, expose the main everyday devices.
   They appear in the live context and get Assist's own quick actions. Every
   other control works without it, through `ha_devices` and `ha_service_call`.
   Consider turning off "expose new entities" so nothing appears by accident.
4. Mark the exceptions with labels, created in Settings → Areas, labels & zones:
   - `assistant-hidden` keeps an entity from the assistant. The home is shared, so
     label anything that belongs to one person. Do not expose it to Assist too:
     Assist's live context would still show it.
   - `assistant-confirm` makes every action on an entity ask first. Keep it
     unexposed.
5. Label a script that only reads `assistant-read`. The assistant then treats it
   as a read: no confirmation, and available to scheduled runs. Only label scripts
   without side effects, since a read may be retried, and expose them to Assist. A
   script that also carries `assistant-confirm` stays confirmed. Without the
   label every script is a write, whatever its name; only the live context,
   to-do item, and calendar event reads are reads by name.
6. Store the token in Keychain; `scripts/keychain-set-secret` does not cover it:
   `security add-generic-password -a home-ai-assistant -s home-assistant.token -U -w`.
7. Set `HOME_AGENT_HA_ENABLED=true` in `deploy/.env.nas`, run
   `scripts/nas-sync-secrets`, and deploy as for NS.

Without a label, an action asks first when the entity is one of these:

- a lock, alarm panel, valve, siren, camera, or firmware update, or a garage, gate,
  or door cover;
- a setting, which is Home Assistant's `config` entity category, or an entity
  without a registry entry;
- an automation, script, scene, notification target, or restart button;
- a switch hidden in Home Assistant, which is how it keeps the switch behind a lock
  or door it shows instead;
- a group with a member that asks first.

A service from outside the entity's own domain, such as an integration's own
commands, asks first too, as do services that delete, remove, or clear, and services
that also act on another entity that asks first. Exposing a
setting, script, or similar entity makes its own services run at once, but not
those of the first group or of a group with such a member. Parcel integrations, the companion app, people, device
trackers, and zones are hidden unless they are exposed or labelled
`assistant-confirm`, and calendars unless they carry that label. A remote can replay
any code it has learned, so label one that opens a door or gate. A service that targets no entity, such as a restart of Home
Assistant, cannot be called.

If an entity of the first group is exposed, or a group with such a member, or an
exposed one shares a name with a labelled entity, Assist's own actions are withheld and `/settings` names the
conflicting devices. Tools, exposure, and labels are cached for 5 minutes. When the
registries cannot be read, nothing beyond reading the exposed devices works.

A new device works at once. Label it only when it is personal or needs more care
than the rules above give it. No code change is needed.

Home watches (when watches are enabled) read `/api/states` once a minute with the
household token, for any entity that is not hidden. An appliance without a clean "finished" state, such as a
washing machine that only reports power, may need a template sensor in Home
Assistant to watch.

### Parcels setup

Parcels reads carrier integrations installed in Home Assistant and each user's
shipping mail. Mail needs only a user's Google account with Mail on; the steps
below are for the Home Assistant side and are optional.

1. **Install the integrations.** The assistant reads only the carrier integrations
   whose Home Assistant domains it lists (`postnl`, `dhl_nl`, `dhl`, `gls`). They are
   community integrations, so install each through Home Assistant's marketplace or by
   hand, and read its code first: it runs inside Home Assistant with your carrier
   logins. Pin a version you have reviewed, and never take an update without reading
   its diff. The assistant's tests pin the attribute shapes it reads, so a changed
   shape shows as a stale source rather than wrong data. Keep the repositories and
   pinned versions in your own notes, not in this repository.
2. **Find the entry IDs.** Each account or postcode you add is one config entry. Find
   its ID in Settings → Devices & services, or ask the config entries API with the
   household token (`config_entries/get` over the WebSocket API, with a `domain`
   filter, returns `entry_id`, `domain`, `title`, and `state`; an account
   integration's title is the account's login).
3. **Assign them.** Set `HOME_AGENT_PARCEL_SOURCES` in `.env` or `deploy/.env.nas`:
   `alice=01EXAMPLEENTRY1,01EXAMPLEENTRY2;bob=01EXAMPLEENTRY3`, a principal, then
   `=`, then its entry IDs separated by commas, with `;` between principals. Empty
   means mail only. Startup stops with a message when an entry is named for two
   principals or twice, a principal is not on the Telegram allowlist, or sources are
   set without a Home Assistant token. Entries that are not assigned are never read,
   and changing the assignment needs a restart and runs a silent baseline for the
   user.
4. **Check it.** Turn Parcels on in `/settings` → Parcels. Each assigned entry is
   listed with its state: reading, not read yet since a restart, not reading and
   showing the last parcels, or not found in Home Assistant. Set the user's postcode there when an integration needs
   it to add a number.

Home Assistant has no per-entity permissions, so anyone with a Home Assistant login
can read the parcel sensors of every assigned account. Accept that as household
trust, and keep the exposure to that. Never expose parcel entities to Assist: the
generic Home Assistant tools would show every user's parcels to everyone, and the
assistant logs `homeassistant.parcels.exposed_to_assist` when its live context lists one. Do not
build a parcel dashboard for the same reason. Parcels found in mail never enter Home
Assistant.

When a carrier integration breaks, usually because the carrier changed its app or
site, the account shows as not reading in `/settings` with a short Parcels note, and
its cards keep their last state. Mail keeps those parcels moving meanwhile, since
every carrier sends shipping mail; for an account integration, whose parcels mail
would otherwise duplicate, mail takes over a day after its last good read. A parcel
not yet delivered that no source has updated for 30 days is no longer followed: its
card says so and its record is dropped, but news of it, or the user asking for it,
follows it again. Only a user's stop keeps a number away. Check the integration's logs in Home Assistant,
review the fix as you would an update, and the source recovers on its next read.
Remove an integration by clearing its entries from `HOME_AGENT_PARCEL_SOURCES` and
restarting.

### Assistant mailbox setup

The assistant has one Gmail account of its own, separate from every user's mail. Users get
a plus-tagged address on it, such as `assistant+tag@example.com`, and the assistant reads
and replies from it only with the user's confirmation. Use placeholders below; the real
address and names stay in `.env` and `deploy/.env.nas`.

1. **Create the account by hand.** In a phone's browser, create a Gmail account with a
   recovery phone and two-step verification. Use it lightly as a person would for a few
   days, before connecting anything: Google suspends new accounts that start heavy API
   traffic at once. Set its display name to the assistant's name alone.
2. **Create a separate Google Cloud project**, used for nothing else, so a suspension
   cannot revoke the users' Gmail and Calendar connections, which use the Google
   integration's client. Enable the Gmail API in it.
3. **Set up the OAuth consent screen** as External and publish it to production, because
   refresh tokens of a Testing project expire after seven days. Add the
   `gmail.readonly` and `gmail.send` scopes. Do not submit it for verification:
   `gmail.readonly` is a restricted scope, so Google's unverified-app screen and the
   100-user cap are expected and harmless here.
4. **Create a Desktop app OAuth client** and keep its client ID and secret. Store the
   secret in Keychain: `scripts/keychain-set-secret home-agent.assistant-mail-client-secret`.
5. **Authorize once, on the Mac.** With `HOME_AGENT_ASSISTANT_MAIL_ADDRESS` and
   `HOME_AGENT_ASSISTANT_MAIL_CLIENT_ID` in the environment:
   `HOME_AGENT_ASSISTANT_MAIL_CLIENT_SECRET="$(security find-generic-password -a home-ai-assistant -s home-agent.assistant-mail-client-secret -w)" go run ./cmd/assistant-mail-authorize`.
   Sign in as the assistant's account, accept the unverified-app screen, and allow both
   scopes; the command refuses a consent without the send scope. It prints the refresh
   token once. Store it: `scripts/keychain-set-secret home-agent.assistant-mail-refresh-token`.
6. **Configure and deploy.** In `deploy/.env.nas` (or `.env` locally) set
   `HOME_AGENT_ASSISTANT_MAIL_ENABLED=true`, `HOME_AGENT_ASSISTANT_MAIL_ADDRESS`,
   `HOME_AGENT_ASSISTANT_MAIL_CLIENT_ID` and `HOME_AGENT_ASSISTANT_MAIL_TAGS`, optionally
   `HOME_AGENT_ASSISTANT_MAIL_DISPLAY_NAME` (defaults to `HOME_AGENT_ASSISTANT_NAME`; one of
   them is required),
   `HOME_AGENT_ASSISTANT_MAIL_DAILY_SEND_LIMIT` (messages per user per day, default 10) and
   `HOME_AGENT_ASSISTANT_MAIL_POLL_INTERVAL` (default 5m). Then run
   `scripts/nas-sync-secrets` and deploy; the `compose.app.assistant-mail.yaml` overlay
   applies while the integration is enabled.
7. **Assign tags.** `HOME_AGENT_ASSISTANT_MAIL_TAGS` is
   `alice=tagone,oldtag;bob=tagtwo`: a principal, `=`, then lowercase letters and digits,
   with `;` between principals. Each tag is unique across the household and should not be
   a household name. The first tag is the user's current address, shown in `/settings` and
   used in `Reply-To`; a tag listed after it is retired and its mail keeps routing to the
   same user. Never drop a tag a business may still write to. A user's "Assistant mailbox"
   page in `/settings` appears only with a tag, and each user switches their own mailbox
   on and off.
8. **Check the headers.** Before relying on routing, send the account one message to a
   tagged address from another account, open it in Gmail's web interface, and use "Show
   original": the tag must appear in `Delivered-To` or `To`. If Gmail drops it from
   both, the tag cannot route mail and only replies to threads the assistant started reach a user.

Mail that reaches the plain address, or a tag nobody has, is recorded as unrouted and given
to no one, and a reply to a thread the assistant sent finds its user by the thread. Look for
other unrouted mail, and for mail the poller treats as spam, in Gmail's web interface signed
in as the assistant's account; spam is never triaged or mentioned in a notice. The daily
send limit refuses further sends for the day, and a send whose outcome is unknown is
reported as possibly sent and never retried; check the thread in Gmail.

**Triage.** The assistant tells a user only about mail that needs their decision or
action. After each poll it runs the model once per thread with new mail, on that user's own
model subscription, with tools that can read only that thread; a user's threads go one
after another, at most ten per poll, and polling never waits for them. Expect a notice
within about five minutes of a message that needs the user, or up to about ten when it
arrives while a triage is still running. Each thread with new mail costs one model run, so
a busy address costs more of the user's subscription; at most 30 runs per user in any 24
hours, after which new mail is listed untriaged. Spam never reaches the model. A message from
a sender Gmail could not verify (DMARC failed) is always listed, marked unverified. When a
run fails, answers something other than its JSON, or never read a message (a failed read, or
more new messages than its tool calls), those messages are listed in the full notice with
sender, subject, and date, so no mail is silently dropped. A reason carrying a link or a
domain is replaced by a generic one. A notice that cannot be delivered is retried at the
next polls without running the model again, and given up after three; so is a message
whose headers keep failing to load. A restart forgets what triage decided for a notice not
yet delivered, so that mail may be triaged once more. Mail of a user who switches the
mailbox off while it is triaged is settled without a notice.
`home_agent.assistant_mail.triage_runs` counts threads by outcome (`silent`, `notified`,
`fallback` for an unreadable answer, `failed` for a run that failed, `capped` past the
daily limit), beside `home_agent.assistant_mail.notices` (which adds `switched_off`). A rising `failed` usually means the user's model
connection needs attention (the warning `assistant_mail.triage.failed` names the error
kind); a rising `fallback`, logged as `assistant_mail.triage.unreadable`, means the model
stopped following the JSON shape.

**Routine replies.** Each user can turn on "Routine replies" on the mailbox page in
`/settings`; it is off by default. With it on, triage may answer a routine message (thanks,
an acknowledgement, something the thread already settled) without asking, but only in a
thread the assistant started for that user and wrote to one person only, only to that
person, whose mail passed Gmail's DMARC check, never to automated mail or a differing
`Reply-To`, at most once per thread ever and three times per user per day, and each reply
also counts toward `_DAILY_SEND_LIMIT`. Anything code refuses is listed in the notice with
the reason. Every reply sent is shown in full under "Replied for you" in the next notice
that is delivered, and so is one whose send timed out or was cut off by a restart, marked as
possibly not sent; check that thread in Gmail. For an audit, each reply is an approval record with tool
`assistant_mail_reply_routine`, mode `direct` and status `done` (or `failed` with its
reason), whose arguments hold the recipient, the answered message id, the subject and the
whole body; `mail_routine_replies` ties it to its thread, its day, and when a notice
reported it. `home_agent.assistant_mail.routine_replies` counts attempts by outcome
(`sent`, `not_ours`, `sender`, `automated`, `group`, `invalid`, `limited`,
`switched_off`, `failed`); logs (`assistant_mail.routine.sent`, `assistant_mail.routine.refused`) carry the
user and the outcome, never an address, subject or body. To stop them for a user, they turn
the switch off; no further reply is sent, even by a run already under way.

**Authorizing again.** A password change on the account, or six months without use, makes
Google reject the refresh token. The poller stops, the failure is counted in
`home_agent.assistant_mail.refresh_failures{reason="rejected"}` and logged as
`assistant_mail.refresh.rejected`, and each user's mailbox page says the operator must
authorize it again. A token authorized for another Google account than
`HOME_AGENT_ASSISTANT_MAIL_ADDRESS` stops the poller the same way at its first poll, counted
with `reason="wrong_account"` and logged as `assistant_mail.account.mismatch`. Add an alert on
any increase of either reason in the `home-monitoring` repository. Repeat step 5 with the
right account, store the new token with
`scripts/keychain-set-secret home-agent.assistant-mail-refresh-token`, run
`scripts/nas-sync-secrets`, and redeploy.

### Grafana setup

1. In Grafana, Administration → Users and access → Service accounts, add
   `home-agent` with the `Viewer` role and create a token for it.
2. Store the token in Keychain:
   `security add-generic-password -a home-ai-assistant -s grafana.home-agent-token -U -w`.
3. Set `HOME_AGENT_GRAFANA_ENABLED=true` and `HOME_AGENT_GRAFANA_PRINCIPALS`
   (comma-separated principal IDs) in `deploy/.env.nas`, run
   `scripts/nas-sync-secrets`, and deploy as for NS.

The tools query the provisioned `prometheus` and `loki` data sources by UID.
The same `Viewer` account also reads alert rules and alert annotations for
`grafana_alerts`; no further permission is needed.
To revoke access, delete the token in Grafana; the `claude-mcp` account is
separate.

### MCP servers

The assistant can use the tools of Model Context Protocol servers the operator
chose, and asks before every change. It reaches them over streamable HTTP only and never starts a
server process: a hosted server is called at its HTTPS address, and a server that
only speaks stdio runs as a sidecar in a Compose project of its own. The
[`mcp-servers`](../mcp-servers/README.md) folder holds such a project, with each
server isolated behind an egress proxy and a relay; it is deployed apart from the
application.

**The catalog.** Servers are listed in a JSON file, kept outside Git as
`deploy/mcp-servers.json` (ignored) and copied to the NAS on each deploy. Start
from the example:

```sh
cp deploy/mcp-servers.example.json deploy/mcp-servers.json
```

```json
{
  "servers": [
    {
      "name": "listings",
      "title": "Listings",
      "description": "Search classified listings and read a listing's details.",
      "url": "http://example-sidecar:8000/mcp",
      "auth": "none",
      "tools": [
        { "name": "search_listings" },
        { "name": "get_listing", "description": "Read one listing by its ID." }
      ],
      "only_listed": true,
      "guidance": "Use for second-hand items; prices are in the listing's currency."
    },
    {
      "name": "prices",
      "title": "Price tracker",
      "description": "Look up a product's current price and price history.",
      "url": "https://mcp.example.com/mcp",
      "auth": "key",
      "key_pattern": "[A-Za-z0-9_-]{32,64}",
      "tools": [{ "name": "lookup_price" }, { "name": "price_history" }],
      "principals": ["person-one", "person-two"]
    }
  ]
}
```

| Field | Rule |
| --- | --- |
| `name` | Required, unique, `^[a-z][a-z0-9]{0,15}$`. Names the tools (`mcp_<name>_<tool>`), the per-user switch, and the key files (`mcp-<name>`); never rename a server in use |
| `title`, `description` | Required single lines, at most 48 and 160 characters; shown in `/settings`, and the title prefixes each tool's description |
| `url` | Required absolute `http` or `https` URL without user info, query, or fragment; its origin (scheme, host, port) at most 128 characters |
| `auth` | `none` (shared, no credential), `key` (each user's own key), or `oauth` (each user's own sign-in, with an `oauth` object; see OAuth servers below). A `key` server must use `https` unless its host is `localhost` or a loopback address; an `oauth` server must always use `https` |
| `key_header`, `key_prefix` | Only with `key`; default `Authorization` and `Bearer `. An explicit `""` prefix sends the bare key. The header cannot be hop-by-hop, `Host`, `Content-*`, `Accept`, `Mcp-Session-Id`, or `Mcp-Protocol-Version`; the prefix is at most 32 characters without control characters |
| `key_pattern` | Only with `key`, optional; a Go regular expression of 1 to 256 characters that the whole key must match |
| `tools` | Optional: up to 16 listed and 64 hidden tools by remote name, unique, at most 128 characters without whitespace. `"write": true` makes a listed tool a change that asks; `"hidden": true`, alone beside the name, removes a tool. An optional `description` (at most 1024 characters) pins the text the model reads instead of the server's. See Which tools a server offers below |
| `only_listed` | Optional; `true` offers only the listed tools, of which there must be at least one |
| `guidance` | Optional single line of at most 300 characters, added to the prompt while the server's tools are offered |
| `principals` | Optional; omit it to offer the server to every user. When present it must list at least one principal ID, each once |

A file may list at most 12 servers; unknown fields, a missing field, or a broken
rule stop startup with a message that names the server and the field. The
catalog is read at startup, so a change takes effect when `home-agent` next
starts. `scripts/deploy-app-nas` recreates it whenever the copied catalog
changed, even when the image did not (see section 4). Locally, set
`HOME_AGENT_MCP_SERVERS_FILE` in `.env` to the catalog's path and restart the
server.

**Deployment.** In `deploy/.env.nas`, set `HOME_AGENT_MCP_SERVERS_FILE_PATH` to
a path below `HOME_AGENT_NAS_ROOT`, such as the config directory, and
`HOME_AGENT_MCP_NETWORK` to the client network the sidecar project creates. The
deploy script applies `deploy/compose.app.mcp.yaml` only while
`HOME_AGENT_MCP_SERVERS_FILE_PATH` is set: it checks both values, copies
`HOME_AGENT_MCP_SERVERS_SOURCE` (default `deploy/mcp-servers.json`) to that path
with mode 600, and stops before pulling the image when the network does not
exist. The overlay mounts the catalog read-only at
`/etc/home-agent/mcp-servers.json` and adds the client network to
`home-observability`. That network may hold only the application and relays the
operator controls, never a server's own code (see the hardened sidecar below).
Deploy the sidecar project first. The overlay needs the
network even when every server is hosted; then create an empty internal network
for it (`sudo docker network create --internal <name>`). The overlay also
forwards `HOME_AGENT_MCP_OAUTH_CLIENT_ID` and `HOME_AGENT_MCP_OAUTH_REDIRECT_URL`
for `oauth` entries, and `HOME_AGENT_MCP_OAUTH_FILES_PATH` adds
`deploy/compose.app.mcp-oauth.yaml` (see OAuth servers below).

**Turning a server on.** Each user sees the servers they may use in `/settings`
under Services. Every server is off until the user turns it on, because its tools
send what the user asks to a service outside the household. For a `key` server
the user connects their own key there: the next message is taken as the key when
it is a single token of 16 to 512 characters without whitespace that matches
`key_pattern` and is not a URL, within 10 minutes; any other message ends the
wait and reaches no server. Either way the message is deleted from the chat and
never reaches the model. Declare a `key_pattern` where the service's keys have a
recognisable shape: a message of that shape is then deleted and kept from the
model even when no wait is open, and another connector's secret pasted during
the wait is not sent to the server. The key is checked with `initialize` and `tools/list`; a 401 or 403
refuses it, another failure leaves it unverified, and in both cases nothing is
stored and the user can paste it again. Connecting a key turns the server on;
disconnecting removes the key and turns the server off. There is no household
key and no fallback to another user's.

**OAuth servers.** A hosted server that accepts only OAuth is declared with
`"auth": "oauth"` and an `oauth` object (plan 0156). Each user then signs in with
their own account at the service; there is no household or fallback grant. An
`oauth` entry has no `key_header`, `key_prefix`, or `key_pattern`, its `url` must
be `https`, and its token is always sent as `Authorization: Bearer`. A service
that offers both keys and OAuth is declared as one of them; prefer OAuth.

```json
{
  "name": "notes",
  "title": "Team notes",
  "description": "Search and read notes kept in a hosted workspace.",
  "url": "https://mcp.example.org/mcp",
  "auth": "oauth",
  "oauth": {
    "issuer": "https://auth.example.org",
    "scopes": ["notes.read"],
    "client": "dynamic"
  },
  "tools": [{ "name": "search_notes" }, { "name": "read_note" }]
}
```

| `oauth` field | Rule |
| --- | --- |
| `issuer` | Required `https` URL. The authorization server you expect, compared as an exact string with what the server's metadata names |
| `scopes` | Required, possibly empty: the most access any user may grant. At most 32 scope tokens |
| `resource` | Optional `https` URL on the `url`'s origin (scheme, host and port). The resource URI the server's Protected Resource Metadata must name; defaults to `url`. Set it only for a server that names its origin instead |
| `client` | `metadata_document` (default), `registered`, or `dynamic`: how the application identifies itself to the issuer |
| `client_id`, `client_secret_file` | Only with `registered`: the client you created at the service, and an optional file holding its secret. Without a secret file the client is public |
| `private_network` | Default `false`. Only when `true` may the `url`'s origin and the issuer's origin resolve to a private (RFC 1918 or unique local) address; loopback and link-local stay refused |
| `ca_file` | Only with `private_network`: a PEM file of extra roots trusted for this entry's requests alone |

*Pinning the issuer.* Read the server's Protected Resource Metadata, at
`/.well-known/oauth-protected-resource` followed by the MCP URL's path (or at
the root well-known URI), and copy the entry of `authorization_servers` you
expect, exactly, into `issuer`. Every Connect discovers afresh: when the server
names another issuer or a different `resource`, or the issuer's metadata lacks
PKCE `S256` or HTTPS endpoints, Connect is refused as "this service's sign-in
changed" and nobody is sent anywhere. A server that publishes no metadata is
used with the pinned issuer.

*Choosing the client.* `metadata_document` needs an issuer that advertises
`client_id_metadata_document_supported`; otherwise Connect fails with the class
`cimd_unsupported` and you switch the entry to `registered` or `dynamic`. Use
`registered` when the service lets you create an OAuth client yourself, with the
loopback redirect as its redirect URI. Use `dynamic` for an issuer that offers
only dynamic client registration: the application registers one public client
per issuer and redirect, kept in `mcp_oauth_clients` and shared by every user,
and registers again when the issuer or redirect changes or the issuer stops
knowing the client. A registration that assigns a secret or another
authentication method is refused as `dynamic_unsupported`.

*Publishing the client metadata document.* Only a `metadata_document` entry
needs it. The issuer fetches the client ID, which is a URL, so the document must
be at a public HTTPS address you control; the application does not serve it.
Copy `deploy/mcp-oauth-client.example.json`, set `client_id` to the exact URL it
will be served at and `redirect_uris` to the value of
`HOME_AGENT_MCP_OAUTH_REDIRECT_URL`, publish it as `application/json`, and set
`HOME_AGENT_MCP_OAUTH_CLIENT_ID` to the same URL. It holds no secret and must
name no household host. The first Connect after each start fetches it and
checks both fields; a mismatch fails Connect with the class `cimd_mismatch` and
logs `mcp.oauth.client_metadata.mismatch`.

*The redirect.* `HOME_AGENT_MCP_OAUTH_REDIRECT_URL` is required by any `oauth`
entry: a plain `http` loopback address with a port and a path, such as
`http://localhost:8081/mcp-oauth/callback`, with no query or fragment, that no
server answers. It must differ from `HOME_AGENT_GOOGLE_REDIRECT_URL`, and
neither may be a prefix of the other.

*Choosing scopes.* `scopes` is a ceiling, not a request. Connect asks for the
scope the server's challenge names, which must lie within the ceiling (otherwise
Connect is refused as asking for more than the household allows), or else the
server's `scopes_supported` cut down to the ceiling, or else the ceiling itself;
`offline_access` is added whenever the issuer lists it and needs no place in
`scopes`. A token response that grants anything beyond the ceiling, on the
first exchange or on a later refresh, is revoked and refused, so an empty
ceiling refuses any server that grants a scope at all. Set it to what the
service grants for reads, plus writes if the assistant may make changes there. When it is too narrow, Connect fails with the class
`scope_exceeded`, and its `mcp.oauth.connect.refused` or
`mcp.oauth.connect.failed` line names the scopes beyond the ceiling in
`excess`; scopes are not secret. Scopes are a second fence: with
only read scopes granted, a change the user confirms is still refused.

*A server at home.* An entry whose server or issuer runs on the household
network needs `private_network: true`; without it a public name that resolves to
a home address is refused, so nobody can re-point a hosted service at the home
network. When such a server presents a certificate from the household's own CA,
which the container does not trust, set `ca_file` to that CA's certificate; it
is trusted for that entry's requests alone. In the container the file is read
from the OAuth files directory: in `deploy/.env.nas` set
`HOME_AGENT_MCP_OAUTH_FILES_PATH` to a directory below `HOME_AGENT_NAS_ROOT`,
such as `<config>/mcp-oauth`, owned by the runtime user with mode 0700 and its
files 0600. The deploy script then applies `deploy/compose.app.mcp-oauth.yaml`,
which mounts it read-only at `/etc/home-agent/mcp-oauth`, and stops before
pulling the image when the directory is missing. The deploy does not copy these
files; place them there yourself, and name them in the catalog by their
container path, such as `/etc/home-agent/mcp-oauth/home-ca.pem`. A `registered`
client's `client_secret_file` goes in the same directory. Locally, name files on
the Mac directly.

*Connecting.* In `/settings` under Services, Connect on an `oauth` row sends the
sign-in link as a button; it expires in ten minutes. The browser ends on the
redirect address, which fails to load. The user copies it from the address bar
and pastes it into the chat as a message on its own: it is deleted at once,
never reaches the model, and completes only that user's own pending sign-in. The
reply names the service and the access granted, and the service turns on. An
address amid other text is deleted and answered with "paste only the address".
Connecting works the same from inside and outside the home.

*Stale grants and reconnecting.* A grant is bound to the resource, issuer and
client it was issued for. When the catalog's resource (the `url` unless
`resource` is set), `issuer`, or registered `client_id` changes, the grant is
stale: it is never sent, the row
asks for a reconnect, and the old grant is revoked only at its own recorded
endpoint. A grant whose refresh the issuer refused, or whose access token
expired without a refresh token, also asks for a reconnect. When a tool needs
more access than the grant holds, within the ceiling, the row asks for a
reconnect that requests both; a service that asks a third time within 24 hours
is refused until the user reconnects.

*Orphan rows.* A grant of a server that is no longer in the catalog, no longer
`oauth`, or no longer for that user is never used. `/settings` lists it as
"connected, no longer offered" with a Disconnect alone, which removes it and
revokes it at its recorded endpoint; Services stays available to that user while
they hold one, even when no catalog server is for them. With an empty catalog the
feature is off and the rows are not shown, so a grant left behind has no
Disconnect row: have users disconnect before removing the last server.

*Revoking stale and orphan grants.* A grant records the entry's `ca_file` path at
Connect, and revoking it after the entry changed or left the catalog trusts the
roots in that recorded file, not the current entry's. Keep the file in place
until such grants are disconnected: when it is gone, the revocation fails and
the grant is only removed here.

*Disconnecting.* Disconnect removes the credential file and the grant row, turns
the service off, and revokes the refresh token at the revocation endpoint the
issuer named at Connect. An issuer without one cannot be asked: the token lapses
at its expiry, and the reply tells the user that access may need removing in the
service itself. The credential store is not encrypted at rest. Backups and
filesystem snapshots keep a token after a disconnect, so revocation at the
service is the only real removal. An export never carries a grant: a restore
brings back the switch alone, and the user connects again.

**A hardened sidecar.** Third-party server code never joins the network named by
`HOME_AGENT_MCP_NETWORK`. `home-agent` listens on all its interfaces, and
anything on that network can reach its HTTP listener, so the network may hold
only the application and relays the operator controls. Each stdio-only server
therefore runs as three containers in a Compose project of its own, outside this
repository:

- **the server**, running the third-party code behind a stdio-to-HTTP proxy, in
  an image the operator builds from a pinned commit of the server and a pinned
  version of the proxy and deploys by digest. It sits only on an internal
  network of its own, with no route to the local network or the internet. On
  Docker Engine 28 or later, that network's gateway is isolated
  (`com.docker.network.bridge.gateway_mode_ipv4: isolated`), so the host gets no
  address on it; without that, the host's own listening ports stay reachable
  from the server through the bridge gateway.
- **an ingress relay**, a TCP relay attached to the server's network and to the
  client network, which forwards the one port clients use. The server never
  shares a network with a client, and the application's catalog URL names the
  relay (`http://example-sidecar:8000/mcp`). A server that checks the `Host`
  header must accept that name.
- **an egress proxy**, only when the server must reach its own service on the
  internet: a filtering forward proxy that allows only the hosts the server
  needs, attached to the server's network and to an outbound network. The server
  is pointed at it with `HTTPS_PROXY`.

The relay and the proxy are operator-built and minimal: non-root, read-only,
capabilities dropped, small limits, and pinned by digest like the server. A
sketch, where the relay and proxy settings stand for whatever the chosen images
take:

```yaml
name: example-sidecars

x-hardened: &hardened
  restart: unless-stopped
  init: true
  read_only: true
  user: "65534:65534"
  cap_drop:
    - ALL
  security_opt:
    - no-new-privileges:true
  logging:
    driver: local
    options:
      max-size: 10m
      max-file: "3"

services:
  example-sidecar-server:
    <<: *hardened
    image: registry.example.com/listings-mcp@sha256:<digest>
    environment:
      HTTPS_PROXY: http://example-sidecar-egress:3128
    tmpfs:
      - /tmp:size=16m,mode=1777
    mem_limit: 256m
    cpus: 0.5
    pids_limit: 64
    networks:
      - server

  example-sidecar:
    <<: *hardened
    image: registry.example.com/tcp-relay@sha256:<digest>
    environment:
      RELAY_LISTEN: 0.0.0.0:8000
      RELAY_TARGET: example-sidecar-server:8000
    mem_limit: 32m
    cpus: 0.25
    pids_limit: 16
    networks:
      - clients
      - server

  example-sidecar-egress:
    <<: *hardened
    image: registry.example.com/egress-proxy@sha256:<digest>
    environment:
      PROXY_LISTEN: 0.0.0.0:3128
      PROXY_ALLOWED_HOSTS: api.example.com
    mem_limit: 64m
    cpus: 0.25
    pids_limit: 32
    networks:
      - server
      - outbound

networks:
  clients:
    name: example-sidecars
    internal: true
  server:
    internal: true
    driver_opts:
      com.docker.network.bridge.gateway_mode_ipv4: isolated
  outbound: {}
```

Here `HOME_AGENT_MCP_NETWORK=example-sidecars`. Nothing publishes a port, and
nothing mounts anything: never the application's data, configuration, secrets,
or the Docker socket. The server has no network path to the application: its
only network holds the relay, which forwards to the server and nowhere else, and
the egress proxy. Drop the proxy and the outbound network for a server that needs
no outside service. The outbound network is an ordinary bridge, which routes to
the local network as well as the internet: container networking does not keep
outbound traffic off the household's devices, so the proxy's host list and the
operator's network configuration, outside both repositories, do. Since a plain
HTTP URL cannot carry a key, a sidecar is always a `none` server; a credential
the server needs for its own service is the sidecar project's to hold.

**Which tools a server offers.** By default all of them, in chat. A tool the
server marks read-only (`readOnlyHint`) runs at once, unless its name says that it
deletes; any other asks for Confirm, and its card shows only whether the call succeeded, not what the server answered.
The entry's `tools` list the exceptions:

- `{"name": "…"}` is a read, also when the server does not mark it. List a read to
  vouch for an unmarked one, to use it in scheduled runs, background tasks, and
  agent watches, which get listed reads only, or to keep it in every turn instead
  of loading it on demand. At most 16 tools are listed.
- `"write": true` makes a listed tool a change that asks.
- `"description": "…"` pins what the model reads about a tool. Descriptions come from
  the server and reach the model as trusted tool definitions, so pin them, and set
  `only_listed`, for a server you do not control.
- `"hidden": true` removes a tool. Hide any read that takes an address or fetches on
  the caller's behalf, since after outside content a call can carry conversation text
  to wherever the argument points.
- `"only_listed": true` on the entry itself leaves only the listed tools, for a server
  whose own marks you do not trust.

Before adding a server, read its tool list and check that nothing it marks read-only
changes data. Its tool titles and `instructions` are ignored, and every result is
outside content: a call marks the conversation exposed, and its result is screened
like a web page.

**Removing a server.** Delete its entry from the catalog and deploy. Its tools and its row in `/settings` are gone once `home-agent`
restarts, but each user's key and switch stay behind, and would apply again to
a server later added under the same name. With `home-agent` stopped and a data
backup taken, remove them for the server's `<name>`:

- the key files `<HOME_AGENT_DATA_PATH>/integrations/*/mcp-<name>.json`;
- the rows of `integration_connections` and `integration_switches` in
  `<HOME_AGENT_DATA_PATH>/home-agent.db` whose `integration` is `mcp-<name>`:

```sql
DELETE FROM integration_connections WHERE integration = 'mcp-<name>';
DELETE FROM integration_switches WHERE integration = 'mcp-<name>';
```

Until then a user's `/export` still carries the server's switch; restoring it
grants nothing while the server is not in the catalog.

For an `oauth` server, ask each user to disconnect its orphan row first, which
also revokes their grant at the service. A grant left behind is never used; to
remove it by hand, delete the same files and rows and also
`DELETE FROM mcp_oauth_grants WHERE server = '<name>';`, which revokes nothing.

**Troubleshooting.** `/settings` shows each server in one of these states for the
user:

| State | Meaning | Fix |
| --- | --- | --- |
| Off | The user's switch is off | Turn it on |
| On | Tools are offered while the server lists them | — |
| Needs a key | A `key` server is on without a key file and connection record | Connect a key |
| Needs reconnection | The catalog's URL moved to another origin since the key was connected, so the key is never sent there | Connect the key again, which binds it to the new origin |
| Problem | The server refused the connected key (401 or 403) on a call or a list refresh; its tools stay offered | Usually a revoked or expired key: connect a new one. It clears after a call succeeds, on reconnecting, or on restart |
| Needs connecting | An `oauth` server without a grant | Connect and sign in |
| Needs reconnection (`oauth`) | The grant is stale, its refresh was refused, its access token expired without a refresh token, or the server asks for more access than the grant holds | Reconnect, which runs discovery again and asks for any added access |
| Problem (`oauth`) | The server asked for more access a third time within 24 hours, so the grant is not used | Reconnect to review the access, or Disconnect |

A server that is down shows no state of its own. A list it served in the last
hour keeps being offered, so its tools stay in turns and calls to it fail with
"The service is unavailable right now." or a timeout; once no list from the
last hour is left, its tools are not offered until a refresh succeeds, retried
in the background from 30 seconds up to every five minutes. A turn waits only
for a server with no list it may serve whose last refresh did not fail, such as
one nobody used for over an hour; all such lists of the user are refreshed at
once, so the wait is about three seconds in total.

The logs never carry a key, an argument, or what the server sent. Every event
names the server; all but `mcp.tools.dropped`, and `mcp.refresh.failed` for a
`none` server, name the principal too:

| Event | Meaning |
| --- | --- |
| `mcp.refresh.failed` | A tool list refresh failed; `class` says why, and `stale` whether a list from the last hour still serves |
| `mcp.tools.dropped` | A tool the server listed was left out, with a `count`: past 64 unlisted tools or 64 KiB of their definitions, an empty description, a schema over 8 KiB or not describing an object, an offered name over 64 characters, two names that become the same offered name, an unlisted tool with the offered name of a listed or hidden one, or a tool the server listed twice |
| `mcp.call.failed` | A tool call failed, with its `class` |
| `mcp.key.refused` | The server refused a connected key (401 or 403) on a call or refresh; logged once until the problem clears |
| `mcp.connection.connected` | A key was verified and stored |
| `mcp.connection.rejected` | The server refused a key being connected (401 or 403); nothing was stored |
| `mcp.connection.verify_failed` | A key could not be checked because the server failed otherwise, with its `class`; nothing was stored |
| `mcp.connection.switch_failed` | A key was stored but the server could not be turned on |
| `mcp.connection.disconnected` | A key or its record was removed |
| `mcp.connection.unreadable` | The connection record could not be read while offering tools; the server offered nothing in that turn |
| `mcp.switch.changed` | A user turned a server on or off in `/settings`, with `enabled` |
| `mcp.intake.started` | A user pressed Connect and the wait for a key began |
| `mcp.intake.failed` | A key the server accepted could not be stored; the wait stays open |
| `mcp.intake.yielded` | A wait ended because the message was another connector's secret; nothing was sent to the server |
| `mcp.credentials.unreadable` | A key file could not be read, logged once per user and server; the key counts as missing |

The classes `not_found` (a wrong path), `redirect_refused` (redirects are never
followed: use the final URL), `unsupported_version` (a server that does not
speak a revision from `2024-11-05` to `2025-11-25`), `timeout`, and
`unavailable` point at the server or the URL; `protocol` is a request the server
rejected, `malformed` an answer the client could not read, and `too_large` an
answer over 4 MiB or a list over 20 pages or 1000 tools. Calls appear in the
usual tool metrics and `home_agent.tool.call` spans under their `mcp_` names, and
retried requests in `home_agent.http.retries` under service `mcp`.

`oauth` servers log under `mcp.oauth.*` with the principal, the server, the
`step`, and a `class`, never a token, code, verifier, `state`, or a URL with its
query. The ones to look for first are `mcp.oauth.connect.refused` (Connect
refused before any link), `mcp.oauth.connect.failed` (a pasted address that
completed nothing), `mcp.oauth.connect.succeeded`, `mcp.oauth.refresh.backoff`,
`mcp.oauth.grant.reconnect`, `mcp.oauth.step_up`, `mcp.oauth.disconnected`, and
`mcp.oauth.revocation.failed`. The classes include `invalid_entry`, `discovery`,
`resource_mismatch` and `issuer_mismatch` (the server's sign-in changed: check
the pinned `issuer` and `resource`), `pkce_unsupported`, `cimd_unsupported`,
`cimd_mismatch`, `dynamic_unsupported`, `ssrf_refused` (an address the entry may
not reach: a home address without `private_network`, or a URL at another
origin), `state_unmatched`, `iss_mismatch`, `invalid_grant`, `invalid_client`,
`scope_exceeded`, `unavailable`, and `cancelled`. The counters
`home_agent.mcp.oauth.connects`, `home_agent.mcp.oauth.refreshes`, and
`home_agent.mcp.oauth.step_ups` count each step by `home_agent.server` and
`home_agent.outcome`.

## 6. Grafana and alerts

Grafana runs from `home-monitoring` on the NAS LAN address, port 3000. Log in as
`admin`, with the password copied without printing it:

```sh
security find-generic-password -a home-monitoring -s grafana.admin-password -w | pbcopy
pbcopy </dev/null   # after login
```

Check that the Prometheus and Tempo data sources are present, that the Home Agent
dashboards show activity after `/status`, and that Tempo finds traces for
`service.name=home-agent`. Dashboards are provisioned from `home-monitoring`; edit
them there.

Rare failure series (turn errors per error kind and safety check, and the
`timeout`, `cancelled`, and `failed` model-call outcomes) are created at zero at
startup, so `increase()` counts the first failure. `home_agent_model_calls`
counts every model call by outcome: a call that Pi retries and then recovers
counts once as `completed`, while `timeout` and `cancelled` mean the turn ended
while the model call was still open. The model call duration and token series carry the
requested `effort` beside the answering `model`. Each turn's trace shows
`home_agent.model.call` spans (with `pi.auto_retry` events) and
`home_agent.tool.call` spans. A model call that Pi had to retry logs one
`pi.model_call.retried` warning with its `category`, `retries`, and `outcome`.
A turn that hears nothing from Pi for 45 seconds before any tool call or
reply text is stopped, its model call ending as `stalled`, and run once more
on its restored session. A silence after that point waits for the turn's own
deadline. Both are counted in `home_agent_model_stalls` by outcome
(`retried_ok`, `retried_failed`, `not_retried`) and log `pi.turn.stalled` with
the run's `kind` and `pi_started`: false means Pi never got as far as answering
its first command (a slow disk or host), true that it went silent later, usually
waiting for the provider.
`home_agent_model_processes` shows how many Pi processes are running and how
many are waiting for one of the 5 slots, by `kind` and `state` (`running`,
`waiting`). The kinds are `chat` for chat turns, `task` for background tasks
(at most 2 at a time), and `background` for everything else (also at most 2).
If chat turns keep waiting while memory stays well below the container limit,
raise the limits in `internal/runtime/pi/limit.go`. When Pi exits or closes its
output before a turn completes, `pi.process.exited_early` logs the exit code
and the scrubbed last kilobyte of its stderr. A conversation's photos are
stripped from its Pi session file when it closes. The scheduler's hourly
session prune deletes closed conversations and their files 90 days after
they close.

Add a Telegram contact point `Hearthwatch` with the alert bot token and chat ID
from Keychain. Start with an alert on an absent `home_agent_application_running`
metric, pending for two minutes.

### Trips

Migration 029 adds the `trips` and `trip_bookings` tables, and migration 030 adds
a `travel_pause` column to jobs and watches; neither can be undone, so take a data
backup before the first deploy that carries them. No setting is needed. Each user
turns the Trips scan on in `/settings`; it is offered only while Google mail or
calendar is on for them, and it runs daily at 07:30 as the job "Trips" (also
visible in `/jobs`). Heads-up runs once a day at 07:30; at start, a Heads-up job
still on an earlier built-in schedule (08:00 and 19:00, or 07:30 and 18:30) is
moved once, and one the user changed is left alone. A user who wants an evening
run moves the job in conversation; the method still covers tomorrow on a run
after 15:00.

Heads-up now runs a built-in method and keeps the job's text as the user's
notes. At start, a job whose text is still exactly the old built-in
instruction gets the default notes; a job whose text the user edited keeps it
as its notes. A job that stores a `model` cannot be read by an older image,
so rolling back to an image from before this change fails every run of any job
that stored one until the model is removed.

Migration 033 adds `trip_scans`, which keeps when each user's last successful
scan started. A scan with no success in the last 7 days searches 180 days of
mail on a budget of 60 tool calls; otherwise it searches 8 days on 40. A failed
or unreadable scan, one whose cards could not be sent, or one that could not
read mail (`mail=false` on `trip.scan.done`) records nothing. Turning Trips on,
or pressing *Scan now* in `/settings`, queues a manual run at once and logs
`trips.scan.queued`, unless a scan is already queued or running.

`home_agent_schedule_travel_paused_total` counts occurrences skipped because a job was
paused for a trip, and `schedule.run.travel_paused` logs the same with IDs only.
If a scan fails or sends no card, look for `trip.scan.done` (the days searched and counts
of found, new, updated, and dropped trips), `trip.scan.unreadable` (the model did not return
valid JSON), and `trip.scan.card_failed` in the logs, and check that the user's
model subscription is connected and Google mail or calendar is on. A manual Run
now from `/jobs` answers "nothing to report" when nothing is new, and otherwise
says how many trips it found or updated. Start and end
notices log `trip.notice.sent` and, when a send fails and is retried on the next
minute, `trip.notice.send_failed`. Logs carry IDs and counts, never titles,
destinations, or references.

### Daily notes

Migration 081 adds `memory_daily_notes`, one note per user and local day, and
`memory_daily_floor`, the earliest time each user's notes may cover; take a data
backup before the first deploy that carries it. No setting is needed. Each user
turns daily notes on in the Memory page of `/settings`; they run daily at 03:00
as the job "Daily notes" (also visible in `/jobs`), cover the 3 days before
today that have no note, and start from the time the user turned them on.
Turning them off deletes the job and keeps the notes, which are pruned after a
year or deleted with Forget everything. Forget everything and turning memory
back on set the floor, so the run covers nothing said before the forget or
while memory was off. The run is quiet: it sends the user nothing, not even a
failure, and a day that failed is tried again by the next run.

In the logs, `memory.daily.done` gives a day's message counts, how many replies
were left out, and whether the note is empty; `memory.daily.failed` is a failed
model turn (check that the user's model subscription is connected),
`memory.daily.unreadable` a reply that was not the JSON asked for,
`memory.daily.day_unreadable` a day whose session files could not be read,
`memory.daily.prune_failed` a failed prune, `memory.daily.run_failed` a store
failure, `memory.daily.no_job` a run whose job was deleted meanwhile, and
`memory.daily.forgotten` a note not stored because the floor moved during its
turn.
`memory.daily.section_failed` is a prompt section left out because the notes
could not be read, and `research.notes.unread` a Research run that went on
without them.
`memory.daily.changed` logs each switch. To check a run, look for
`memory.daily.done` the morning after. Logs carry IDs and counts, never notes or
messages.

### Weekly review

Migration 044 adds `tool_outcome_counts`, one count per user, UTC day, tool, and
outcome, written in the background and pruned after 30 days, and a `heading`
column on `approvals`; neither can be undone, so take a data backup before the
first deploy that carries them. No setting is needed. Each user turns the review
on in the Memory page of `/settings`; it runs Sundays at 18:00 as the job
"Weekly review" (also visible in `/jobs`), and *Review now* queues a manual run
unless one is already queued or running. Its cards go to the Reports tab and
stay confirmable for 24 hours, or until a restart expires them like any pending
proposal.

`home_agent_memory_reviews_total` counts reviews by outcome: `sent`, `nothing`
(the model proposed nothing valid), `skipped` (memory off, or a week with nothing
to review, which asks no model), and `failed`. `home_agent_memory_review_changes_total`
counts the proposals sent, and `home_agent_memory_lessons_total` now carries a
`mechanism` label (`feedback`, `procedure`, `review`), so dashboard queries on it
should sum or filter by that label. In the logs, `memory.review.done` gives the
sent and dropped counts, `memory.review.dropped` the action and reason of each
dropped change, `memory.review.unreadable` a reply that was not the JSON asked for
(nothing is sent, and it counts as `failed`), and `memory.review.exchange_unreadable`
a session file that could not be read. `tools.outcome.dropped` counts tool outcomes
the background writer had no room for, `tools.outcome.unrecorded` a failed write.
Logs carry IDs and counts, never reply texts or memory entries.

The review offers tasks only to a user who connected a catalog MCP server that
declares `suggestions` and chose its target project; otherwise
`mcp.suggestion.skipped` gives the reason and `memory.review.dropped` logs the
dropped tasks with reason `no_board`, without their text.

Migration 077 drops `backlog_items`, the table of the built-in backlog that plan
0181 replaced with the user's own task board, and cannot be undone. Before the
first deploy that carries it, check that no open item is left, copy every row of
the table from the production database into an ignored file under `~/Backups/`,
and compare the file's row count with the table's. A backlog proposal still
waiting at the deploy fails on Confirm, saying nothing was written.

### Inbound events

Migration 045 adds `event_sources`, `inbound_events`, and `event_token_messages`;
it cannot be undone, so take a data backup before the first deploy that carries
it. No setting is needed: inbound events are on with conversation. Each user adds
sources in the Events page of `/settings`, which shows each token once and
deletes that message after ten minutes, also across a restart.

`POST /api/events` is served on the application's listener beside `/healthz`, so
the home edge proxy's site for the assistant must forward the path `/api/events`
to the application. Keep it on the private network; the token is the boundary
only if it is ever exposed further, which is out of scope. From a system on the
home network:

```sh
curl -sS https://assistant.example/api/events \
  -H "Authorization: Bearer $EVENT_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"title":"Nightly backup failed","text":"Exit status 2.","severity":"warning","dedupe_key":"backup-2026-11-01"}'
```

It answers `202` with the event's ID, `401` for a missing or wrong token or a
user no longer allowlisted, `403` while the source is paused, `400` for a body
over 16 KiB, invalid JSON, a field out of range, or a control character, and
`429` past 60 events in an hour; a body not sent within 10 seconds is cut off.
A source in assess mode spends one model turn of its owner's subscription per
event, at most 90 seconds before the event is forwarded instead, counted in the
usual turn metrics; forward mode spends none. `home_agent_events_inbound_total` counts finished events by mode and
outcome (`delivered`, `suppressed`, `failed`, `dropped`, `duplicate`). In the
logs, `events.api.accepted` and `events.api.rejected` carry the source ID and
reason, `events.event.finished` each outcome, `events.event.retry` a send to be
retried, `events.assess.failed` an assessment that fell back to forwarding, and
`events.token_message.deleted` a token message removed; none carries a token or
an event's text.

### Anchored jobs, conditions, and weather watches

Migration 047 rebuilds `scheduled_jobs` and `schedule_runs` to admit jobs anchored
to a repeating event (`anchor = 'repeating'`, with an `occurrence_key` and a `last_occurrence_key`), keeping
every job and run with their travel flag, destination, and delivery progress.
Migration 048 rebuilds the three watch tables so their kind check admits
`weather` and `place` watches, keeping `travel_pause` and every index. Both are
this release's riskiest steps and neither can be undone: take a data backup
before the first deploy that carries them and keep it until jobs and watches are
verified, and never roll back to an older image afterwards (section 7). No setting
is needed.

Calendar anchors are read only for users with anchored jobs, with their own
Google accounts: each enabled anchored job is read every 15 minutes, once more
within 30 minutes of its run, and right after it is saved or run, each call
limited to 10 seconds, in a loop of its own beside the scheduler. Weather watches
are offered with the web connector and read Open-Meteo's 15-minute forecast every
10 minutes under the owner's web access switch, one request per place per 10
minutes whoever asks. In the logs, `schedule.anchor.moved` marks a job that
followed its event, `schedule.anchor.notice` a cancelled event (`anchor_gone`) or
a calendar that could not be read three passes in a row (`anchor_failed`), and
`schedule.anchor.failed` each failed read; a run whose condition did not hold is
`schedule.run.skipped` with reason `condition_unmet`, and a failed condition check
is `schedule.condition.failed`, after which the run still goes ahead. Weather
checks count in `home_agent_watch_checks_total` with kind `weather`, and a
failed forecast in `home_agent_watch_upstream_errors_total` with service
`weather`. Logs carry IDs and kinds, never event titles or places.

### Saved places and arrivals

Saved places come with shared locations (`HOME_AGENT_LOCATION_ENABLED=true`);
there is no setting of their own. Migration 049 only adds the `places` and
`place_presence` tables; as with any migration, an older image refuses the
database afterwards (section 7). Place watches need watches on as well, and place anchors need nothing more.
Arrivals and leavings are noticed only while a user shares a live location, and
may be noticed late when the phone pauses its updates. In the logs,
`location.place.crossed` marks each arrival or leaving with its place ID and
edge, `location.place.stale` one older than five minutes, from edits Telegram
queued while the bot was down, which is not acted on, `schedule.anchor.moved` with kind `place` a job it made due, and
`watch.alert.queued` an alert it queued; `location.presence.failed` is a failed
presence step, which never fails the share. Place checks count in
`home_agent_watch_checks_total` with kind `place`. No log line, metric label, or
span attribute carries a place's point or a position.

### Projects

Migration 050 adds `projects`, `project_items`, and `project_links`; it cannot be
undone, so take a data backup before the first deploy that carries it. No setting
is needed: projects are on with conversation, and with tabs on each open project
gets its own tab like a trip's. `/projects` lists them. A project's nudges and
reminders are ordinary jobs whose `destination` is `project:<id>`, so they show
in `/jobs` and count toward the job limits. In the logs, `project.created` and
`project.changed` carry the project ID, the tool, and item and link counts, and
`telegram.project_tab.created`, `telegram.project_tab.failed`, and
`telegram.project_tab.pin_failed` follow its tab as the `telegram.trip_tab.*`
events follow a trip's; none carries a title, an item, or a link.

### Content intake

Migration 051 adds `intake_records` and `intake_scans`; it cannot be undone, so
take a data backup before the first deploy that carries it. No setting is
needed: the intake tools are on with conversation. Each user turns the inbox
check on as Inbox intake in the Everyday tools page of `/settings`; it is
offered only while Google mail is on for them, runs as the job "Inbox intake"
(also visible in `/jobs`) every hour between 08:00 and 22:00 in the
household zone, and each run is one model turn on the user's own subscription
with a budget of 40 tool calls. With tabs on, its summaries and cards go to the
Inbox tab. A job still on the old three-hour schedule is moved to the hourly one
at startup.

A check reads only mail that is still unread when it runs, and a message that
was opened in another client is never reported. It reports a message only when
it asks the user to do something ("Needs something from you") or brings
important news about something already in motion ("Worth knowing"); receipts,
confirmations, newsletters, and informational mail send nothing, and updates
come with no card. Gmail's importance label plays no part. The user tells the
assistant in chat what matters to them; that edits the job's notes through
`schedule_update`, and every check follows them. The notes are part of the
job's stored config, so backup and restore carry them.

In the logs, `intake.recorded`, `intake.updated`, and `intake.deleted` mark
records, `intake.scan.done` sums up a check with counts of what it recorded,
dropped, offered, kept waiting, and its stalls, `intake.scan.unreadable` a reply
that was not the JSON asked for (the run fails and records nothing; a second one
in a row skips that stretch of mail and tells the user once),
`intake.scan.failed` a storage error that ended the check,
`intake.scan.refused` a follow-up its builder refused, such as a reminder time
already past or one agent watch more than the cap, `intake.scan.lost` a
follow-up dropped because an earlier check failed while offering it, and
`intake.scan.offer_failed` or `intake.scan.undelivered` a card that could not be
stored or sent. A failed check that the next one makes up for sends nothing until
the third in a row; until then it shows as `schedule.run.skipped` with `timeout`,
`runtime`, `tool_provider`, `handler`, or `unreadable` as its reason. Logs carry
IDs and counts, never record text. Turning Inbox intake off forgets where it read
to, the waiting follow-ups, and the notes, so turning it on again reads the last
day with no preferences.

### Loose ends

Migration 072 adds `loose_ends` and `loose_end_scans`; it cannot be undone, so take
a data backup before the first deploy that carries it. No setting is needed. Each
user turns Loose ends on in `/settings` (off by default). Turning it on creates or
enables the job "Loose ends" (also visible in `/jobs`), which runs daily at 07:20
in `HOME_AGENT_TIMEZONE`; *Check now* runs it at once. Each run sends the nudges
first, with no model turn, then scans mail and calendar when Gmail or Calendar is
on and connected, and that scan is one model turn on the user's own subscription.
The scan also reads up to the 10 newest messages the user sent since the last run
for dated promises; before nudging one, the job lists its Gmail thread to note a
later reply from the user.
Without Google, the chat tools (`loose_end_track`, `loose_ends_list`,
`loose_end_close`) still work and the job only expires and nudges. A run sends
nothing when no item is due for a nudge. Turning the switch off disables the job
and forgets its read position and calendar digest; tracked items are kept.

In the logs, `looseend.tracked`, `looseend.closed`, and `looseend.undone` mark
changes, `looseend.run.done` sums up a daily run, `looseend.scan.done` a scan with
counts of what it recorded, dropped, and closed, `looseend.scan.skipped` a run
whose model turn was skipped because nothing was new, `looseend.scan.unreadable` a
reply that was not the JSON asked for, `looseend.scan.close_refused` a close
that failed the domain or DMARC check, and `looseend.nudge.failed` a nudge that
could not be sent. Logs carry IDs and counts, never item text.

### Research

Migration 079 adds `research_notes` and `research_finds`; it cannot be undone, so
take a data backup before the first deploy that carries it. The only setting is
`HOME_AGENT_PI_RESEARCH_MODEL` (`<model>[:<effort>]`, default `gpt-6.1-sol:high`),
which falls back to the chat default as job models do. Each user turns Research on
in `/settings` (off by default). Turning it on creates or enables the job
"Research" (also visible in `/jobs`), which runs daily at 10:00 in
`HOME_AGENT_TIMEZONE` and runs nothing at once; *Check now* runs it. A run is one
model turn on the user's own subscription with read-only tools, and none at all
once a find was sent on the same local day or three in the last 7 days, which also
holds for *Check now*. Turning the switch off disables the job and forgets the
notes and the finds. The brief is the job's notes, edited in chat.

In the logs, `research.run.found` marks a sent find, `research.run.quiet` a run
with nothing to say, `research.cap.reached` a run stopped by the cap,
`research.reply.invalid` a reply that was not the JSON asked for, and
`research.message.too_long` a message over 1500 characters that was dropped. Logs
carry IDs and counts, never message or note text.

### Deferred tool groups

Chat turns declare rarely used tools only after the model loads their group
with `load_tools` (plan 0164): watch writes, route writes, intake,
collections (while the user keeps one), projects, charts, and images. Every
other run kind declares all tools directly. There is no setting or migration;
turning it off is a new tagged deploy. A conversation started before the deploy
resends its tool list once, uncached, on its first turn after it, and loads
groups as it needs them from then on. Compaction unloads the groups.

`home_agent_tool_offered_bytes` records what each chat turn offers by `source`
and `part`: `definitions` and `guidance` are sent on every turn, `deferred` is
what the groups hold back, and `loader` is the group list and `load_tools`
itself. `home_agent_tool_group_loads` counts `load_tools` calls by `group`. A
group loaded again and again in one conversation, or a turn that answers "I
can't" for something a group does, points at a group summary to rewrite.

### Reply traces and /why

Migration 052 adds `turn_traces`, `turn_trace_calls`, and `turn_messages`, and
a `trace_key` column on `watch_alerts`; it cannot be undone, so take a data
backup before the first deploy that carries it. No setting is needed. Each
keyed turn writes one trace row and a row per tool call when it ends, and each
delivered message one link row. The scheduler's hourly prune removes traces
after 30 days, with their calls and links, and the traces of watch checks and
event assessments that raised no message after 2 days. Messages sent before the
deploy have no trace, so `/why` on them answers that the record is gone.

A trace holds no arguments or results, but its source labels can name private
things, such as a mail's sender and subject or a file path, so they stay in the
database: logs carry only `turn.trace.failed` and
`turn.trace.message_failed` with the principal and error, and
`provenance.reply.sent`, `provenance.reply.failed`,
`provenance.explanation.failed`, and `provenance.history.failed` with the
principal, the trace's kind, and a call count. Each `/why`, or "how do you
know?" in reply, on a model-written message costs one turn without tools on the
asker's own subscription and the runtime's default model, counted in the usual
model metrics as a `chat` process; each user has at most one running, and a
bare "why?" goes to the conversation instead. A chat trace still being written
at shutdown is waited for by the "turn traces" step.

### Dutch phrase of the day

Migration 065 adds `dutch_phrases`; it cannot be undone, so take a data backup
before the first deploy that carries it. No setting is needed. Each user turns
the phrase on with the `dutch-phrase` switch on the Heads-up page of
`/settings`, shown while Heads-up is on. Each first Heads-up of a day then
costs one more turn without tools on the user's own subscription and the
background task model. A manual Heads-up run on a day before its scheduled run
uses up that day's phrase, so the scheduled run adds none. In the logs, `dutchphrase.chosen` gives the candidate
and valid counts and the chosen rank, `dutchphrase.failed` a phrase turn that
failed, `dutchphrase.unreadable` a reply that was not the JSON asked for,
`dutchphrase.none_usable` a reply whose candidates were all invalid or sent
before, `dutchphrase.conflict` a lost race for the day's row,
`dutchphrase.model_catalog.failed` a model list that could not be read,
`dutchphrase.language_unread` a user's language that could not be read, and
`schedule.headsup.phrase_failed` a switch or store read that failed; each of
these leaves the Heads-up run as its turn made it. `headsup.phrase.changed`
records the switch being turned on or off. Logs carry IDs and counts, never a
phrase.

### Personal details

Migration 078 adds `personal_details`; it cannot be undone, so take a data
backup before the first deploy that carries it. No setting is needed. Each user
saves their own email address, phone number and postal address in `/settings`
under Accounts → Personal details. The overview shows how many of the three are
saved. The page shows each detail masked: the email's first letter and domain,
the phone's last two digits, and the street's first letter with the postcode's
digits. `app_help` tells the model only whether each detail is set.

*Set* (or *Change*) asks for the detail as the user's next message within 10
minutes. That message is deleted at once and never reaches the model. A valid
detail is saved, and the reply shows it masked. A phone number needs its country
code, written as `+` or `00`. An address needs a street with a house number and
a postcode of four digits and two letters, on one line or several. Anything
else is deleted and refused with a hint, nothing is saved, and the page keeps
waiting, so the user sends it again. When the bot cannot delete the message,
the detail is still saved and the reply asks the user to delete it themselves.
A voice message while the page waits is deleted without being transcribed, and
the page keeps waiting for text. Pressing *Set* closes any other waiting intake,
so the newest press wins, and any command ends the wait. The wait lives in
memory: after a restart, a command, or once the 10 minutes pass, the next
message is an ordinary turn. *Clear* removes the detail.

When a memory entry or a procedure already holds the saved detail, in any
format, the reply to *Set* points the user to `/memory` to delete that entry;
the page never edits memory. A chat message that holds nothing but a saved
detail is deleted, with a short reply, and never reaches the model; a sentence
that holds one goes on as a turn, with the email and phone hidden. This holds
even when the bot asked for the detail in chat, so the user writes it in a
sentence. A message holding a payment card number is deleted the same way,
before any intake.

`/export` leaves the details out, so after `/restore` the user saves them again.
In the logs, `personal.intake.started`, `personal.detail.saved`, and
`personal.detail.cleared` mark the page's steps, and
`personal.detail.save_failed` and `personal.memory_check.failed` its failures.
`personal.guard.read_failed` means a chat message could not be checked for a
saved detail and went on as a turn, where hiding still applies. A
tool call refused because it carries a saved detail has the outcome
`personal_details_refused`. Logs carry the principal and the kind of detail,
never its value.

## 7. Logs and rollback

```sh
ssh -tt home-nas 'cd /volume1/docker/home-ai-assistant/deploy && sudo docker compose --env-file runtime.env -f compose.app.yaml logs --tail=200 home-agent'
```

Logs are JSON with trace and span IDs. They never contain message text,
usernames, Telegram IDs, or tokens, and rotate at 10 MB × 5 files.

To roll back, choose a line from `deployments.log`, which gives the tag and the
`<repository>@sha256:<digest>` it ran, and pin both:

```sh
ssh -tt home-nas
cd /volume1/docker/home-ai-assistant/deploy
sed -i -e 's|^HOME_AGENT_IMAGE_TAG=.*|HOME_AGENT_IMAGE_TAG=<tag>|' \
  -e 's|^HOME_AGENT_IMAGE_DIGEST=.*|HOME_AGENT_IMAGE_DIGEST=sha256:<digest>|' runtime.env
sudo docker compose --env-file runtime.env -f compose.app.yaml pull home-agent
sudo docker compose --env-file runtime.env -f compose.app.yaml up -d home-agent
```

Never start an older binary against a database with newer migrations. Keep a data
backup until the replacement is verified.

## 8. Backup and restore

A user's `/export` and the operator's backup do different jobs. `/export` gives
one user a file with what they set up and keep here, which `/restore` adds back
into the same user's account, adding only what is missing. It holds no secrets,
connections, conversations, or records of what ran, so it is no replacement
for the operator's backup, which alone recovers the whole installation.

The file is signed with the installation's export key, `export.key` in the data
directory: 32 bytes, mode 0600, created on the first export. The data backup
below keeps it, so exports made before a recovery still restore after it.
Losing the key makes every earlier export unrestorable, and restoring a user's
export into another installation needs that installation to hold the same key,
which only the operator copies, deliberately. A restored event source has no
token until its owner presses *New token* in `/settings`.

For a consistent backup, stop `home-agent`, snapshot or copy the whole data
directory, and start it again. Application state matters more than telemetry, and
Prometheus, Tempo, and Alloy state can be recreated. A full recovery needs the
repository, the Keychain secrets, `deploy/.env.nas`, the users, roots, and MCP
catalog files, and the recorded image digest.

A backup counts only after a restore into an isolated directory passes the SQLite
integrity check, readiness, identity mapping, and polling-cursor check without
sending duplicate replies.

## 9. Rotation and incidents

- Telegram token: revoke in BotFather, update Keychain, run
  `scripts/nas-sync-secrets`, and restart only its consumer.
- NS, TypeSafe, and Home Assistant keys: regenerate (for Home Assistant, a new
  token for the Home Agent user), `security add-generic-password -U …`, sync, and
  redeploy.
- `grafana.admin-password`: rotate in Grafana and Keychain together.
  `grafana.secret-key` needs Grafana's re-encryption procedure.
- Event source token: the user presses *New token* for the source in
  `/settings`, which ends the old token at once, and updates the system that
  posts with it; *Pause* refuses its events meanwhile.
- Lost Mac or SSH key: revoke the public key on the NAS.
- Treat an unexpected host-key change, plaintext registry credentials, broad NAS
  secret permissions, or a token in logs as an incident, and stop deploying.
