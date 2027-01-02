# Architecture

The diagrams follow the [C4 model](https://c4model.com): system context, then
containers, then the components inside the Go application. They describe what is
built; see [plans](plans/README.md) for how each part came to be.

## 1. System context

```mermaid
flowchart TB
    users(["👤 Household users<br/>up to two, allowlisted by Telegram ID"])
    operator(["👤 Operator<br/>deploys from a Mac"])
    systems(["⚙️ Users' own systems<br/>scripts and automations<br/>on the home network"])

    agent["<b>Home Agent</b><br/>Private assistant on the home NAS"]

    telegram["Telegram Bot API"]
    model["Model provider<br/>each user's own subscription"]
    notion["Notion"]
    google["Google<br/>Gmail, Calendar"]
    mailbox["Assistant mailbox<br/>its own Gmail account"]
    ns["NS API<br/>Dutch trains"]
    aerodatabox["AeroDataBox on RapidAPI<br/>flight status"]
    ha["Home Assistant<br/>MCP server, Assist API"]
    meteo["Open-Meteo<br/>weather"]
    ovapi["OVapi<br/>live buses, notices"]
    transitous["Transitous<br/>journey planner, addresses"]
    overpass["Overpass<br/>OpenStreetMap places"]
    typesafe["TypeSafe<br/>optional safety checks"]
    nasfiles["NAS shares<br/>household files"]
    mcp["MCP servers<br/>operator catalog"]
    ghcr["GitHub + GHCR<br/>source, CI, image"]

    users <-->|chat, files, buttons| telegram
    agent <-->|outbound long polling| telegram
    agent -->|turns, web search| model
    agent -->|read, confirmed writes| notion
    agent -->|read-only, several accounts per user| google
    agent -->|poll, read, confirmed sends| mailbox
    agent -->|trips, departures, disruptions, OV-fiets| ns
    agent -->|flight numbers and dates, one operator key| aerodatabox
    agent -->|reads, device actions, confirmed service calls| ha
    agent -->|forecasts| meteo
    agent -->|departures, stop list, notices| ovapi
    agent -->|planned trips, departures, addresses| transitous
    agent -->|nearby places| overpass
    agent -->|judgments| typesafe
    agent -->|mounted roots| nasfiles
    agent -->|reads, confirmed changes, per-user keys or tokens| mcp
    systems -->|events, per-source bearer token| agent
    operator -->|push| ghcr
    operator -->|tag-pinned deploy over SSH| agent
    ghcr -->|image pull| agent
```

Nothing listens on the internet. Telegram is polled outbound, every integration is
an outbound HTTPS client, and administrative interfaces stay on the LAN. The one
listener, for health and inbound events, is reached through the
home edge on the private network.

## 2. Containers

```mermaid
flowchart TB
    telegram["Telegram Bot API"]
    ext["External APIs<br/>model provider, Notion, Google, the assistant mailbox, NS, Home Assistant, OVapi, Transitous, Overpass, Open-Meteo, TypeSafe,<br/>hosted MCP servers"]

    subgraph nas["NAS"]
        subgraph app["home-ai-assistant Compose project"]
            go["<b>home-agent</b><br/>Go modular monolith<br/>read-only, non-root, no capabilities"]
            pi["<b>Pi runtime</b><br/>Node subprocess per turn<br/>JSONL RPC"]
            db[("<b>SQLite</b><br/>principals, requests, connections,<br/>approvals, schedules, cursors")]
            files[("<b>Data directory</b><br/>Pi sessions, per-user credentials,<br/>outbox, attachments")]
        end
        subgraph mon["monitoring Compose project<br/>(home-monitoring repository)"]
            alloy["Grafana Alloy"]
            prom[("Prometheus")]
            tempo[("Tempo")]
            grafana["Grafana"]
        end
        caddy["home-edge Caddy<br/>(home-edge repository)"]
        shares[("NAS shares<br/>bind-mounted per root")]
        sidecars["MCP sidecars<br/>own Compose project,<br/>reached through a relay"]
    end
    systems["Users' own systems<br/>home network"]

    telegram <-->|long polling| go
    go -->|spawn, RPC over stdio| pi
    pi -->|tool calls over loopback<br/>per-turn bearer token| go
    pi -->|model requests| ext
    go -->|HTTPS| ext
    go -->|dashboards, PromQL, LogQL<br/>read-only service account| grafana
    go --> db
    go --> files
    go --> shares
    go -->|streamable HTTP<br/>sidecar network| sidecars
    go -->|OTLP metrics, traces| alloy
    systems -->|HTTPS, /api/events| caddy
    caddy -->|HTTP| go
    alloy --> prom
    alloy --> tempo
    grafana --> prom
    grafana --> tempo
    grafana -->|alerts via a separate bot| telegram
```

| Container | Responsibility |
| --- | --- |
| `home-agent` | Everything with authority: identity, policy, tools, credentials, approvals, scheduling, delivery, telemetry |
| Pi runtime | The model loop only. It gets no built-in tools, skills, or project context; its tools are the bridge extension that calls back into `home-agent` |
| SQLite | Durable control-plane state through `modernc.org/sqlite` (pure Go, no CGO) |
| Data directory | Mode `0700`; Pi session history, per-user integration credentials, and pending day cards and charts |
| Monitoring | Separate repository and Compose project, joined through a private Docker network |
| MCP sidecars | Optional servers that only speak stdio, each behind a stdio-to-HTTP proxy in the operator's own Compose project outside this repository. The application joins only the network that project creates for clients, which holds nothing but the application and the operator's relays; the third-party server sits on an internal network of its own behind its relay, with no mounts, secrets, Docker socket, or network path to the application |

## 3. Components of `home-agent`

```mermaid
flowchart TB
    tg["<b>telegram</b><br/>poller, commands, /settings,<br/>media, markup"]
    identity["<b>identity</b><br/>Telegram ID → principal"]
    conv["<b>conversation</b><br/>per-principal turn coordinator"]
    turn["<b>turn</b><br/>engine: one model turn,<br/>chat or unattended"]
    runtime["<b>runtime / runtime/pi</b><br/>AgentRuntime, Pi process,<br/>bridge extension"]
    connection["<b>connection</b><br/>per-user model subscription"]
    broker["<b>tools</b><br/>broker: grants, budgets,<br/>untrusted-result marking"]
    approval["<b>approval</b><br/>Confirm / Reject proposals,<br/>exactly-once execution"]
    schedule["<b>schedule</b><br/>durable jobs, reminders,<br/>scheduled model turns"]
    task["<b>task</b><br/>background sub-agents<br/>beside the chat"]
    watch["<b>watch</b><br/>windowed checks in code<br/>or model turns, alerts on change"]
    routes["<b>routes</b><br/>saved journeys,<br/>checked leg by leg in code"]
    judgment["<b>judgment</b><br/>TypeSafe screening, intent checks,<br/>tool hints, photo checks (opt-in)"]
    searchcheck["<b>searchcheck</b><br/>per-query web search checks"]
    exposure["<b>exposure</b><br/>which conversations read<br/>outside content"]
    turnstate["<b>turnstate</b><br/>recent messages and trust<br/>per tab, memory-only"]
    prompt["<b>prompt</b><br/>system prompt, [system] lines,<br/>framing text"]
    reaction["<b>reaction</b><br/>emoji reaction tool"]
    imagegen["<b>imagegen</b><br/>drawn pictures on the user's<br/>own ChatGPT subscription"]
    chatgpt["<b>chatgpt</b><br/>transcription, image generation,<br/>usage on the user's subscription"]
    modelcatalog["<b>modelcatalog</b><br/>models a subscription offers,<br/>read from Pi's cache"]
    integration["<b>integration</b><br/>per-user enable / disable"]
    loc["<b>location</b><br/>latest shared position, expiry,<br/>saved places, arrivals"]
    mem["<b>memory</b><br/>per-user instructions, facts,<br/>and procedures"]
    coll["<b>collection</b><br/>per-user typed lists,<br/>queried in code"]
    intake["<b>intake</b><br/>facts read from incoming content,<br/>the inbox check"]
    looseend["<b>looseend</b><br/>tracked deadlines and promises,<br/>daily scan and nudges"]
    trip["<b>trip</b><br/>trips, bookings, check-in reminders,<br/>start and end notices"]
    attach["<b>attachment</b><br/>inbound photos and files"]
    delivery["<b>delivery</b><br/>outbound files"]
    card["<b>daycard / outbox</b><br/>rendered day cards"]
    chart["<b>chart</b><br/>history charts and<br/>their statistics"]
    pdf["<b>pdftext</b>"]
    api["<b>HTTP</b><br/>health, events"]
    events["<b>events</b><br/>event sources, tokens,<br/>forward or assess"]

    subgraph connectors["connectors"]
        notion["notion"]
        google["google<br/>accounts, grants"]
        gmail["gmail"]
        assistantmail["assistantmail<br/>the household's own mailbox"]
        calendar["calendar"]
        nasc["nas"]
        nsc["ns"]
        flightsc["flights<br/>flight status, unit budget"]
        hac["homeassistant<br/>MCP tools, history, confirmed calls"]
        grafanac["grafana<br/>dashboards, metrics, logs"]
        busc["bus"]
        web["web<br/>pages, weather"]
        placesc["places<br/>nearby places, addresses"]
        mcpc["mcp<br/>catalog servers, reads and confirmed changes"]
    end

    store[("<b>store/sqlite</b><br/>migrations")]
    obs["<b>observability</b><br/>OpenTelemetry"]
    module["<b>module</b><br/>registry, readiness"]

    tg --> identity
    tg --> conv
    tg --> connection
    tg --> integration
    tg --> approval
    tg --> loc
    tg --> mem
    conv --> turn
    conv --> mem
    turn --> loc
    turn --> mem
    broker --> mem
    approval --> mem
    api --> events
    tg --> events
    broker --> events
    events --> turn
    events --> store
    broker --> intake
    schedule --> intake
    intake --> approval
    broker --> looseend
    schedule --> looseend
    looseend --> approval
    tg --> trip
    broker --> trip
    approval --> trip
    trip --> schedule
    schedule -.->|travel gate| trip
    watch -.->|travel gate| trip
    turn --> trip
    loc --> placesc
    turn --> runtime
    turn --> broker
    conv --> card
    conv --> judgment
    turn --> searchcheck
    turn --> turnstate
    turn --> prompt
    judgment --> turnstate
    approval --> exposure
    broker --> reaction
    broker --> imagegen
    broker --> chart
    chart --> card
    chart --> hac & grafanac
    imagegen --> chatgpt
    tg --> chatgpt
    tg --> modelcatalog
    conv --> modelcatalog
    searchcheck --> approval
    searchcheck --> judgment
    runtime --> connection
    broker --> connectors
    broker --> attach
    broker --> schedule
    broker --> judgment
    approval --> connectors
    approval --> schedule
    schedule --> turn
    tg --> task
    tg --> turn
    broker --> task
    task --> turn
    task --> store
    tg --> watch
    broker --> watch
    approval --> watch
    watch --> store
    watch --> nsc
    watch --> busc
    watch --> hac
    watch --> turn
    tg --> routes
    broker --> routes
    approval --> routes
    routes --> nsc & busc & store
    trip --> flightsc
    tg --> coll
    broker --> coll
    approval --> coll
    coll --> store
    nasc --> delivery
    web --> pdf
    connectors --> integration
    identity & conv & approval & schedule & connection & integration & loc & mem & trip --> store
```

`httpretry`, `transit` (the shared vocabulary of the train and bus services),
`thread` (the tab a piece of work belongs to), `fonts` (the typefaces the day card
and charts draw with), `localtime`, `weekday`, and `clip` are small helpers the
components above import, and `testutil` holds the test
fixtures.

`turn` is the model turn engine: the connection gate, the tools, the web search
switch, memory, the jobs, place, and collections lines, the search check, and the
error replies.
`conversation` runs chat turns through it in phases, while the scheduler, the
watches, and the background tasks run their unattended turns on it without
importing the coordinator for a run; they still use `conversation`'s delivery
helpers (reply splitting and cards).

`internal/wiring` builds and connects everything except the Telegram service, and
does not import `telegram`. Each connector is one typed bundle: its module (lifecycle
and readiness), the tool providers it offers, the executor for its confirmed
proposals if it can write, the watch evaluators it checks, and its on/off page if it
has a per-user switch. One `register` call adds the bundle to the module registry,
the tool broker, the approval service, and the watch service, in the order the
model's tool list follows. `internal/app` translates the configuration into the
wiring's inputs, builds the Telegram service on the result, and runs the
lifecycle: the modules in registration order, then the core services the
assembly lists, then Telegram, each a step that starts in turn, while everything
started stops together; the Telegram tests build through the same wiring. The tab
services (`telegram.Tabs`: the feed tabs, the trip, project, and agent watch tabs, tab naming, and the tab registry)
come in through a factory input, since `wiring` cannot import `telegram` and the
tabs need the turn engine that `wiring` builds.

The Telegram service takes a `Dependencies` struct. Each `/settings` page is a
`Section`, which may also add `/privacy` lines and name an `app_help` topic. The
on/off integrations share one switch page, described by a `SwitchPage` value per
integration, so adding one takes a bundle in the wiring, a page value, and its place
in the settings groups and orders.

Every external HTTP client except Telegram and the model-connection flow wraps its
transport in `internal/httpretry`, which retries transient failures: at most 4
attempts within 5 s of the first, full-jitter exponential backoff, never past the
request's deadline, and `Retry-After` honored when it fits. Reads are retried; a
POST is retried only when its call site marks it idempotent (read-only queries) or
the connection never opened. The web connector's transport sits inside its address
guard, so each attempt is checked again. The `home_agent.http.retries` counter
records retried requests by service and outcome (recovered, exhausted,
not_retryable), and each retry is logged at debug level.

`pdftext` parses every PDF — web pages, NAS files, and attachments — in a worker
process: the `home-agent` binary started again with an internal marker, an empty
environment, and the document on stdin. The worker limits itself before reading it
(a 384 MB memory ceiling enforced by the kernel on Linux and by a watchdog
everywhere, 20 s of CPU, one thread), only one runs at a time, and it is killed when
the caller's context ends or after 30 s. A document that inflates past those limits
is refused as unreadable instead of exhausting the service's memory.

### A conversation turn

1. `telegram` receives an update, `identity` resolves the sender to a principal, and
   anything from an unknown user or a non-private chat is dropped.
2. What a user sends or forwards in one go in one tab is joined into one request: own
   texts, photos, and files, and forwarded texts, photos, files, and voice messages, in
   any order. They get one turn, not a turn plus busy replies. Commands, locations,
   secrets, the user's own voice messages, and anything sent while an intake waits
   stand alone. The request is persisted before the polling
   cursor advances, so a restart never loses an accepted message. If the advance
   fails, the running poller does not add newer messages to a request that was
   already stored, so none is answered twice. Telegram may split what was sent
   together between batches, and sends a comment typed while forwarding as a text of
   its own before the forwarded messages. So the poller fetches the batch again from the
   same offset until nothing new came for 1 second after a typed text, or for 3 after
   a photo, a file, or anything forwarded, 9 at most. The request keeps forwarded text
   apart from the user's own, up to 16,384 characters: the model gets the user's words
   first, then a line saying that the rest was forwarded and is no instruction. A file
   or recording that cannot be taken is named in a reply and the others still get their
   turn. A conversation may hold any number of files.
3. `conversation` claims it, resolves the principal's own model connection, and
   collects only the tools that principal has granted and enabled. From the wait
   for the principal's turn slot until the turn ends, typing is resent every 4
   seconds; a turn running longer than 8 seconds also shows a Telegram draft such
   as "Searching the web… · 40s", refreshed every 20 seconds, named from the
   activity key of the connector whose tool is running and never from arguments
   or results. The keys stay out of what the model sees. The draft's stop button
   cancels that turn like `/cancel`; a press for an older draft changes nothing.
   Both are best effort: a failed call is counted and skipped, and both stop
   before the turn ends, so neither lands after the reply.
4. `runtime/pi` starts Pi with a private per-turn directory containing the bridge
   extension and those tool definitions. The system prompt of a turn with tools asks the
   model to answer what the user is trying to find out with what its tools
   offer, take the likely reading and say so instead of asking, take the step
   the request implies (a new recurring job or watch only when asked), claim
   nothing is unavailable without a tool showing it, and never end on work it
   has not done. That fixed text, the `[system]` lines a turn's message starts
   with, the framing of unattended turns, and the broker's and approvals'
   answers to a tool call live in `internal/prompt`, whose golden files pin
   the exact bytes; connectors keep their own tool descriptions and guidance.
   No chat turn sees the assistant's name or gender (`HOME_AGENT_ASSISTANT_NAME`,
   plan 0166): the system prompt has none, and the send tool's guidance asks for
   an unsigned body in a stated language, with Russian kept ungendered. The
   proposal adds the signature in that language, "<name>, assistant to <user>"
   or "<Russian name>, ассистент: <user>", and keeps it with the record, so the
   card shows the message that is sent. Only mail triage, which runs outside
   every chat, gets the name and the Russian gender for its routine replies.
   A chat turn can still read the name as data, in sent mail and in the notice
   of a routine reply, so the mailbox guidance and that notice tell it the name
   is for mail to outsiders and never its own in chat.
   Fixed Russian texts in code speak of the assistant without gendered forms,
   which a locale test checks. The bot never writes its own Telegram profile.
5. Every tool call returns over loopback to `tools`, which rechecks the grant and
   bounds it to 15 seconds, 16 KiB, and 20 calls per turn.
6. A write either acts at once or becomes a proposal. Tools that act at once
   (scheduled jobs, reminders, watches, routes, collections, collection records and
   field additions, projects, memory instructions, and Notion property updates) call
   `approval.Act`. It acts directly only in a chat turn whose run answers the user's
   own message, so not a reconsider or continuation turn, and then:
   - in a conversation that has not read outside content, unless the intent
     gate judges the action unrequested, which proposes it, marked warned for
     telemetry with no warning on its card (plan 0194);
   - after outside content, only for a proposal marked `ActAfterOutside`
     (scheduled jobs and watches, not reminders) whose executor can undo it,
     when the intent gate judges from the user's own recent messages that
     the user asked for it (plan 0187);
   - for memory instructions, not after household content either.
   The intent gate is the TypeSafe intent check run before the action, for
   principals with safety checks on; without a judgment a clean turn acts and
   a turn after outside content proposes. A job or watch made after outside
   content keeps `outside_at`: its runs and checks start as outside content
   with no trusted instruction, the prompt lists it by name only, and what it
   delivers says where it came from. Anything else, or anything it cannot
   check, proposes instead. A proposal made in a conversation the screener
   flagged ends its summary with one line saying the conversation read text
   that tried to instruct the assistant (plan 0194). A direct
   action is an approval record in the `direct` mode, executed once inside
   the tool call and deduplicated per turn. After the reply, a "Done" message
   lists the direct actions not yet shown, with one Undo button each, so the
   model does not restate them: it says only what that message cannot show, or
   replies with only the silent sentinel. Every message that shows approval
   records, a "Done" message, each part of a proposal card and a change set's
   message, is recorded as a reply of the chat request of the newest record it
   shows, in the same transaction that records it on the approval rows. A 👎 on
   it reconsiders that turn, and replying to it returns to that conversation.
   All parts of one card are credited to one request, so they share one
   reconsider. A proposal of a scheduled run, or one offered without a chat
   request, is no reply of any conversation. Writes outside
   approvals, such as Home Assistant actions, NAS
   sends, and new intake items, get no "Done" message and are still told in
   the reply.
   - Undo is the owner's, works once, and lasts 24 hours.
   - It is refused when the object has changed since.
   - A restart during an Undo leaves it pressable again.
   - The next turn is told what was undone.
   - `home_agent.approvals` counts `done` and `undone` by tool.
   `approval` sends Confirm and Reject for proposals after the reply
   and executes a confirmed proposal once. A turn's proposals (up to ten) form one
   bundle; a long one is sent as several messages, each item whole in one of them
   and the buttons on the last, which is the only one edited with the outcome.
   A bundle with a new or changed scheduled prompt also gets Preview, which runs
   each such prompt once through the scheduled-run path, one preview per bundle at
   a time, and posts the report under the proposal without storing a job or a run.
   The model can withdraw items still waiting with `proposal_withdraw`; they end
   rejected as withdrawn, the message shows them so, and it loses its buttons once
   nothing is left.
   A user who turns on Widgets (the Widgets page of `/settings`, stored as the
   `widgets` switch, off by default) gets the message with the buttons as a
   Telegram widget instead. Every kind of widget runs a template composed once
   at start-up from files embedded in the binary (`internal/telegram/widgets/`):
   a shared base with the theme styles, the reading of the message's data,
   redrawing when it changes, and one request helper that disables the
   controls, shows "Working on it…", ignores an answer that arrives after a
   redraw, and words a failure; after an answer the controls come back, or the
   widget waits for its data to change and redraws after 20 seconds if it does
   not. Each kind adds its view (styles, markup, and drawing). Each composed
   template is a golden file checked against Telegram's size limits, and a
   message keeps the template it was sent with, so a kind's data must stay
   readable by its older views. The proposal view draws the proposal text with
   its first line as a title, its status apart, and its actions, from the
   message's data (`text`, `status`, `actions`); the model never supplies HTML,
   and the text is plain. The client's widget send takes a kind, data, and a
   caption line, and never an inline keyboard; an edit takes the data and the
   caption line, because the message keeps its kind. A tap arrives as a
   `widget_query`; it is validated and authorized once and then offered to each
   kind's handler in turn. The handler that takes it answers it once and acts
   only on its own stored record and message; a tap no handler takes is
   answered as doing nothing. The caption is one line the approval service
   builds: the proposal's first line or its number of changes, and what became
   of it once resolved, so an app without widgets still names it, but cannot
   confirm it. A single change is a proposal widget only when its whole text
   and status fit the data with its actions; a longer one, or one Telegram
   refuses as a widget, gets buttons. The proposal's record says that its message is a
   widget, so its edits go to the caption and the data from the start; a widget
   recorded before that flag existed is still found by Telegram's refusal of a
   text edit. A proposal tap is handled as the press of the button it stands
   for, in the proposal's own tab: Confirm and Reject are
   answered before the actions run, Preview as its button is. An outcome that
   makes the text too long for the data shortens the text there, keeps the
   status whole, and is sent in full as a reply once, when the data changed.
   A proposal of two or more changes is a second kind, `changes`: one widget
   that lists them, never text messages before it. Each change shows its number,
   a tick, and its title, which is the proposal's own title when a connector sets
   one (the weekly review does, since it puts where a card came from above the
   change) and otherwise the first line of its summary after any warning, joined
   with the next line when it ends with a colon. A change whose summary starts
   with a warning, such as the screener's for flagged text, shows the warning's
   mark, and the list its sentence. The data uses one-letter keys
   (`changesData`); titles are shortened alike until it fits, down to 24
   characters, and the full texts travel in it only when they fit beside whole
   titles, otherwise a tap on a title asks the bot for that change
   (`approval:read:<id>:<n>`), which answers its summary as plain text and, when
   it is longer than an answer holds, sends it whole once as a reply. A list
   whose titles cannot keep 24 characters, or that Telegram refuses, goes out as
   text with buttons. The user unticks the changes to leave out, which costs no
   request, and Confirm sends one flag per change (`approval:keep:<id>:<flags>`);
   the approval service checks the choice against the stored proposal, confirms
   the kept changes that still wait and ends the other waiting ones rejected with
   the reason `left_out` in one transaction, runs the kept ones in order, and
   tells the model which of its proposals the user left out. A choice that no
   longer matches is answered as changed and resolves nothing; every Confirm ends
   with an edit of the message to the stored state. The record keeps the kind
   of its message (`widget_kind`), so an edit sends the data that kind's view
   reads; a record that learns only that its message is a widget takes it as
   the proposal kind.
   The switch only decides how proposals are sent: taps on widgets already in
   the chat are handled whatever it says.
   A Confirm that ran the actions queues a
   turn that continues the request from their outcome, so a dependent next step
   needs no nudge and a question asked beside the action is still answered; it
   stays silent when nothing is left to do. A turn that only proposes stays
   silent too, so the card speaks for itself. A silent turn that leaves no card,
   neither a proposal nor a "Done" message, says so instead: that the change
   could not be made when a write call failed, or that nothing waits when it
   withdrew its proposals. A Confirm pressed while another turn
   is in flight continues once that turn is delivered, unless a turn has taken
   the outcome first.
7. The reply goes back through Telegram, as a day card or chart photo with a caption
   when the turn produced one. Message bodies are then cleared from SQLite; the sent
   message's ID is kept with its session, so replying to it later returns to
   that conversation. A turn answering a message the user wrote, not the
   continuation after Confirm, can also set one emoji reaction on that message
   with `react`; when the reaction is the whole answer the turn replies
   `[nothing-to-add]`, and delivery sends no text, not even the line marking a
   resumed conversation, but still sends the turn's proposals. Such a turn whose
   reply is only emoji sends no text either: its first emoji, when it is one the
   tool may set, becomes the reaction, or the reply is dropped when the turn
   already reacted. `home_agent.reactions.sent` counts the reactions by emoji
   and `home_agent.reactions.converted` the replies turned into one.
   The user's own reactions to their recorded replies, "Done" messages and
   proposal cards included, in their private chat, are kept as feedback: only
   the latest class (positive, negative, or other) and emoji per message, never
   the text, and removing the reaction removes it. The first 👎 on a reply,
   whichever of its messages it lands on, its "Done" message or card included,
   queues one turn in that reply's conversation, returning to it if it was
   closed, with a fixed
   message naming when the reply was sent and asking the model to look at it
   again, quoting the reply in Telegram; like the turn after
   Confirm, its message is ours, so it offers no `react`, starts no tool hint, and
   is not the request actions are judged against. The turn is queued under the
   reaction's Telegram update before the reply is marked as reconsidered, so a
   redelivered update cannot queue two; a 👎 while a turn is pending is kept
   without marking it and sends nothing. `home_agent.reactions.received` counts
   reactions by class and `home_agent.reactions.reconsiders` the reconsider turns
   by outcome.
   While the user has memory and "Learn from 👎" on, the reconsider message adds
   a second step: when the mistake would recur because of a preference, a habit,
   or a rule, propose one memory instruction. The run is marked as a reconsider,
   so the memory tools label that proposal "Learned from your 👎", with the
   reply's date when known and not when the conversation read outside
   content, refuse a second one in the same turn, and refuse any while learning is off;
   a confirmed lesson is kept with source `learned`. `home_agent.memory.lessons`
   counts lessons proposed and written by mechanism: `feedback` for these,
   `procedure` for a chat turn's procedure, and `review` for the weekly review.

### Earlier conversations

Each principal has one active conversation session; `/new` closes it, and
`/sessions` or a reply to an earlier answer reactivates a closed one, whose Pi
session file the next turn resumes. Pi's session files are the only copy of the
history: titles in `/sessions` and the model's `conversation_search` and
`conversation_read` tools read the principal's own files on demand, user and
assistant text only, and nothing is indexed or copied into SQLite. A restart
during a turn keeps the session, since Pi resumes a file that ends in an
unanswered message. When a conversation ends through `/new`, a switch, or a tab
the user closed, its attachments are deleted and the runtime strips its photos
from the Pi session file, replacing each image block with a short text note. A
turn holds its session's gate, so a session in use is stripped as its turn
ends, and the hourly session prune strips any closed conversation it finds
still holding one. A closed conversation stays resumable and searchable for 90
days. After that, its row is deleted along with its requests, reply messages,
feedback, and attachment rows, and the prune deletes its file. The files of
scheduled runs and finished tasks, which no conversation refers to, are deleted
30 days after they were last written.

### Personal values behind placeholders

The model provider receives email addresses and phone numbers as placeholders
(plan 0170). The layer is a runtime decorator, `placeholder.Runtime`, nearest
Pi: the wiring wraps the Pi runtime in it before
anything else, and every model run of `internal/turn`, chat, task, scheduled,
tab name and rewrite, goes through it.

- **What is hidden.** The turn's message, the user's own text included, the
  memory and jobs sections of the system prompt, the tool guidance (the
  assistant mailbox's names the user's own address on it), and every tool
  result, error text included. The fixed base prompt is not touched. Emails and phones are
  found by pattern: an email is a standard addr-spec with a dotted domain, and a
  phone starts with `+` or `0` and has 9 to 15 digits, with optional spaces,
  dashes, dots or one bracketed group. Dates, times, number ranges, tracking
  codes, IBANs and order numbers do not match. Street addresses are not hidden:
  calendar event locations, trip updates, saved places and map and place
  results reach the provider as written, since the model needs to know where
  an event is to plan travel to it and reason about it. An email or phone
  number inside an event's location or description is still a placeholder.
- **Token format.** `⟦email-k3f7qa example.com⟧`, `⟦phone-7hm2xe⟧`: the kind, a
  random six-character base32 suffix, and for an email its domain. The domain
  stays visible on purpose, for reasoning about a sender's organisation and the
  routine-reply checks; a personal domain still names its owner. The email body
  is not an addr-spec, so a token whose brackets the model dropped can never
  pass as an address. Calendar street addresses were hidden too for a while, as
  `⟦address-p4tq6n⟧`; no new address token is issued, but those already in
  conversations and the vault still resolve wherever tokens do, until their
  rows are pruned.
- **The vault.** `placeholder_values` in SQLite holds each principal's values in
  plaintext with their suffixes and when each was first and last seen. The same
  value always gets the same token, so resumed sessions stay coherent and the
  prompt prefix stays cache-stable. A value unseen for 120 days, past the 90
  days closed conversations are kept, is pruned; revoking a principal deletes
  its rows; export and restore leave the vault out. A token whose row is gone
  is shown as "(hidden address)", "(hidden number)" or "(hidden place)" and
  never resolves. The vault is a store of third-party contacts in the same
  database and backups as the mail-derived data, under the same protection.
- **Tokens are capabilities.** `⟦` and `⟧` in incoming text become ordinary
  brackets before anything is hidden, so outside text cannot forge a token. A
  tool call's arguments are resolved against the principal's own vault before
  the broker sees them, and an email token resolves only when its domain matches
  the stored value. A call fails, with an error the model can act on and without
  reaching the tool, when an argument holds an unknown or malformed token, a
  token body without brackets (`email-k3f7qa`), an email token with another
  domain, a token as an object key, or an address rebuilt from a token
  (`k3f7qa@example.com`, a known suffix at its own domain). With hiding on, the
  tool guidance tells the model that the user sees the real value wherever it
  writes a placeholder, so it answers with placeholders and never calls a value
  hidden, and passes an earlier turn's `⟦address-…⟧` placeholder on exactly as
  written.
- **Real values everywhere else.** Streamed text is held from `⟦` to `⟧`, at
  most the length of the longest token, so a token split across deltas resolves
  whole, and the run's `Response` and `Final` are resolved before the turn reads
  them. The broker's own checks run on resolved arguments and raw results:
  `MarkExternal` and the TypeSafe screener see the text the provider returned,
  without Unicode tag characters, and proposals, cards and saved records hold real values. The eval recorder
  wraps the decorator from outside, so a case's checks compare real values; Pi's
  session files and the fixture's input show what the model received.
- **Earlier conversations.** Pi's session files hold the tokens the model saw.
  The history resolves them against the principal's vault before it matches,
  returns, or shows anything: `conversation_search` finds a turn by the real
  value, `conversation_read` returns real values that the layer hides again as
  the same tokens, and titles in `/sessions` and resume notes, the exchanges the
  weekly review and reply provenance read, and the trip language sample hold
  real values. Every token in those
  files was issued by the vault, since incoming brackets were neutralised first.
- **Fail closed.** When the vault cannot be read or written, while hiding or
  resolving, the run fails and the turn gets its ordinary failure reply. Raw
  text is never sent instead. The run logs `placeholder.vault.failed` once, with
  the principal and the stage (`hide` or `resolve`), never a value.
- **The setting.** `HOME_AGENT_PLACEHOLDERS` (default `true`) is the operator's
  escape. `false` stops hiding for every principal and keeps resolving, so a
  token already in a resumed session still reaches tools and users as its real
  value; incoming brackets are then left as they are, and a token-shaped string
  in outside text resolves only if it names a suffix the principal's vault
  holds, which cannot be guessed. There is no per-user switch, and no backfill:
  session history written before the layer keeps the raw values it had.

What the layer does not cover:

- Images and photos reach the model as pixels.
- The provider's own web search runs inside the provider: its results never
  pass the layer. A query holding a token, a malformed token or a bare token
  body is denied before the search check, with no card and no search, and the
  model is told to search without it, so a search cannot look up a hidden
  value. The turn's trace labels a search with the real value.
- Street addresses, in calendar events, mail bodies, web pages or anywhere
  else, reach the provider as text.
- The model cannot read what a token hides: an email's local part, a phone's
  country. Domain-level reasoning stays; a check that compares local parts,
  such as spotting `noreply@`, must compare tokens or move server-side.
- A phone false positive hides a number the model needed, such as a tracking or
  order number; each known class is pinned by a test.
- TypeSafe still reads raw third-party text for screening.
- Failing closed does not undo what a tool already did: a call that ran before
  the vault failed, such as one that sent an approval card, has had its effect.
- With the setting off, arguments are still resolved strictly, so a token-shaped
  body such as `email-k3f7q2` is still refused, and user-facing text still
  renders an unknown token-shaped string as "(hidden address)", "(hidden
  number)" or "(hidden place)".
- Eval runs before and after the layer compare only with that caveat, since it
  changes what every case sends to the model.

### The user's own details

Each principal can save one email address, one phone number and one postal
address of their own on the Personal details page of `/settings`. The
assistant shares them with someone else only in a mail the user confirms on
its card. The model never receives the saved email or phone.

- **Storage.** `personal_details` in SQLite holds the principal, the kind, the
  value and when it was saved, in plaintext like the vault. A phone is stored
  as `+` and digits and an email lowercased. An address is stored as typed and
  parsed on read into street, house number, addition and postcode. Values
  enter only through the settings page, which takes the next message after a
  Set press before any model run and deletes it. After invalid input it keeps
  waiting for the corrected detail, until a command, another Set press or its
  ten minutes end the wait. The model has no tool to
  read, set or clear a detail. Revoking a principal deletes its rows. The user
  data export leaves the table out, so after a restore the user saves the
  details again. Logs and metrics carry the kind of a detail, never its value.
- **One matcher.** `internal/personal` finds the saved details in text, so
  hiding, the gate, the card and the settings page agree on what counts. An
  email matches without regard to case, also URL-encoded, so `mailto:` links
  and `%40` count. A phone candidate is a run of digits with spaces, tabs, one
  line break, dots, dashes or brackets, with an optional `tel:` prefix, `00`
  read as `+` and a `(0)` after the country code dropped. A comma joins two
  groups only on its own, as in `06,12345678`; a comma with a space beside it
  separates the items of a list. It matches the saved digits, or the
  saved number without its country code, with or without a leading `0`. An
  address matches when its postcode appears, in any case and with or without
  the space, with the saved house number standing alone within 60 characters
  before it or 20 after it, across line breaks and quote marks. It also
  matches when the saved street is followed by the saved house number. The
  postcode alone or the street alone does not match.
- **Hiding.** Before the placeholder layer's pattern pass, every match of the
  saved email or phone becomes `⟦my-email⟧` or `⟦my-phone⟧`, in everything the
  layer hides: the user's message, memory and jobs, tool guidance and every
  tool result. A bare number in a `wa.me` link or a mail signature is hidden
  too. This pass runs with `HOME_AGENT_PLACEHOLDERS=false` as well, since it
  protects the user's own details. The postal address is not hidden and
  reaches the model as written. When the model needs it, it writes
  `⟦my-address⟧`.
- **Fixed tokens.** `⟦my-email⟧`, `⟦my-phone⟧` and `⟦my-address⟧` resolve in a
  tool call's arguments to the principal's own saved value, the phone as `+`
  and digits and the address as typed. A fixed token whose detail is not
  saved is refused with text saying so, and reads as "(your phone number, not
  saved)" in text the user sees. Near misses such as `⟦my-phone ⟧` and a bare
  `my-phone` are refused like other malformed tokens. Incoming brackets are
  neutralised first, so outside text cannot forge a fixed token. A web search
  whose query holds one is denied. So is a query that holds a saved detail as
  written, such as the postal address, since the runtime's own web search
  never reaches the broker's gate.
- **Guidance.** When the user has saved any detail, the layer appends one line
  to the tool guidance after hiding. It names the fixed tokens this user has,
  says to use them only when the task needs the user's contact, and says they
  can be shared only in a mail the user confirms. The line changes only when
  the user changes their details, so the prompt stays cacheable.
- **The gate.** The broker's executor checks every call after the placeholder
  layer resolved its arguments, so the gate holds with hiding off. It gives
  every string and number in the arguments, at any depth, to the matcher, one
  by one and joined, so an address split across fields is caught. A call that
  carries a saved value to a tool without `PersonalDetails` fails before the
  tool runs, with `prompt.ToolPersonalDetailsRefused` and the outcome
  `personal_details_refused`. Its log line, metrics and call log record the
  tool and the outcome, never the arguments, and a turn trace's label shows a
  saved detail as its fixed token. A failed read of the details
  refuses the call as `personal_details_unchecked`. `Share` is allowed only on
  write tools that always propose, and only `assistant_mail_send` has it.
  `Lookup` is allowed only on read tools over the user's own account:
  `gmail_search`, `gmail_read_message`, `calendar_events` and
  `calendar_read_event`. Registration refuses either flag on a tool of the
  wrong risk class. `AccountPaths` name arguments that hold an account
  identifier, such as a calendar anchor's Google account and calendar id, and
  the gate skips them. Every other tool is refused, memory, jobs, reminders,
  notes, Notion, web and MCP tools included.
- **Scans.** Some runs build stored records from the model's reply in code,
  without a tool call, and that reply has its placeholders resolved. Each
  drops what holds a saved detail. The weekly memory review drops such a
  proposal. The inbox check drops such a reminder, watch or parcel follow-up,
  the Loose ends scan such an item, by its title or its counterpart, and the
  Trips scan such a trip, by its title, destination or a booking. The log line
  names the principal, the scan and the reason, never the value. An agent
  watch's check stores the value it reported as withheld when it holds one, so
  the next check is not told it either. When the details cannot be read, the
  review drops every proposal, the three scans fail without recording, so the
  next run reads the same mail again, and an agent watch's check fails.
- **The card.** `assistant_mail_send` always proposes. When the resolved message
  carries a saved detail, the card adds a line before the message, such as
  "⚠️ Shares your phone number with bookings@example.com." It names the kinds
  of detail and every To and Cc recipient other than the user's own saved
  address. A copy to the user's own address alone adds no line. The
  outside-content and first-contact marks stay as they are. A confirmed card
  sends once, and a later message needs a new card. The proposal's tool result
  goes back to the model through the hiding pass.
- **Card numbers.** Beside the guards that keep pasted keys from the model, a
  card guard reads ordinary and edited messages, captions and voice
  transcripts, and runs before every intake. It takes a card number to be a
  Luhn-valid number with a major network's prefix and length, written as one
  run of digits or in the network's usual groups. It deletes such a message
  before any model run. Its reply quotes the rest of the message with the
  number, expiry and code masked, and leaves the quote out when a key guard
  would act on the message. Nothing is stored, and the update is counted with
  the reason `card_number_guard`. No tool can pay, and no payment card is
  ever stored.

What this does not cover:

- A scheduled job, reminder or note can never hold a detail, because the gate
  refuses those tools. A reminder that needs the number asks the user for it.
- The postal address reaches the provider wherever it appears, such as in a
  delivery mail. The gate misses it when it is written without a postcode and
  with the street abbreviated.
- The approval record of a send keeps its resolved arguments, and the assistant
  mail records keep every sent message, both with the real values.
- Task results (`tasks.result`, read back by `task_result`) and scheduled job
  replies (`schedule_runs.reply`) keep a detail as the delivered message had it.
- Records of mail content keep the details as the mail had them: inbox-check
  digests, parcels found in mail and the trip update log. The scans drop a
  reminder, watch, loose end or trip that holds one.
- The database is not encrypted at rest. The details share it and its backups
  with the vault and the mail records.
- Card numbers in photos and in tool results, such as a mail, are not caught.
- The card is the only control against an injected request to share a detail.
  It names each detail and every recipient, and the outside-content and
  first-contact marks flag the rest.
- The settings intake lives in memory. After a restart, a command, or once its
  ten minutes pass, the next message is an ordinary turn. A detail sent then
  reaches the model; once it is saved, hiding covers the email and phone.

### What a reply was based on

Every keyed turn leaves a trace in `turn_traces`, written by the turn engine's
event sink when the run ends: the model and effort, whether outside or private
content reached it, and in `turn_trace_calls` each tool call in the order the
runtime started it, with its outcome, duration, result size, and a short source
label. Pi's `tool_execution_start` and `tool_execution_end` events carry the
call's `toolCallId`, its arguments, and the error flag; the bridge passes the
id to the broker, which keeps the call's outcome and label under it in the
run's `tools.CallLog`, so parallel calls are matched exactly. A tool's optional
`SourceLabel` derives the label from the call's arguments and the provider's
result, such as a page's host and path, a mail's sender and subject, or a
file path; the runtime's own web search is labelled with its query, read from
the event's arguments in memory. Arguments and results are never stored, and
labels, which can be private, never reach a log line, a metric label, or a span
attribute. A chat turn's trace is written beside its reply rather than before
it; the engine holds the reply's link until the write ends, so a link never
points at a trace still on its way.

The keys are a chat turn's request, a scheduled run (its condition's check and
its own turn share it), one start of a background task (shared by its report
run), an agent watch's check, and an inbound event's assessment. Each delivered
message is linked to its key in `turn_messages`; a key without a trace, such as
a reminder's run, links nothing. An assessed event's trace marks outside
content, since the event's text is the turn's message, and an event forwarded
after a failed assessment is not linked. A watch alert checked in code gets a
trace of kind `code` whose detail is the watch's label and rules; an agent
check that cannot get a key fails rather than raise an alert explained as
code-written.

`/why` in reply to a message, or a short reply that asks about its sources,
such as "how do you know?" or "where is that from?", looks the message up by
the principal, chat, and message ID, so another user's message is never found.
A bare "why?" asks about the content as often as about its sources, so it goes
to the conversation. The record is rendered by code, listing the first 20
calls and counting the rest, and one turn without tools, memory, or web search
on the owner's subscription and the runtime's default model adds a few
sentences of explanation from the record, the message, and, for a chat reply,
the user's messages before it: from the tab's recent memory while it still
holds them, otherwise the one before the reply in the conversation's history.
The answer is split like any reply, its first part quoting the question. The
explanation runs in the background so the poller never waits on it, at most
one per principal: another question meanwhile is told to wait. It runs as a
chat turn, since the user waits on it, so it never queues behind or takes the
shared background slots; with one per principal it holds no more of the
process pool than a chat turn does. A code-checked alert is answered with no
model turn. The scheduler's
hourly prune removes traces after 30 days, with their calls and messages, and
the traces of checks and assessments that no delivered message links to after
2 days.

At most 5 Pi processes run at once, shared by `RunRequest.Kind`. Background
tasks (`RunTask`) may hold at most 2 slots, and so may other background work
(`RunBackground`: scheduled runs, checks, tab naming, and rewrites). A chat
turn (`RunChat`) therefore always gets a slot once one ends. A freed slot goes
first to a waiting chat turn, then to a task, then to other work. A turn waits
for its slot before its process starts, so the wait respects cancellation and
never counts toward the stall timer. Pi receives the system prompt, with the user's
memory and jobs, through a `0600` file in a per-turn directory, never on its
command line.

The application finds a session's file by its name and passes Pi the path. For a
new session, or one whose file was recorded for another working directory, it
first creates the file with its header line. Pi is never given only the session
ID: it would open every session file of the user to look for it, which on a cold
disk outlasts the stall timer.

### Quiet runs and Heads-up

A model-turn run whose reply is only `[nothing-to-add]` ends as `skipped` with
reason `quiet`: nothing is sent and no report is kept. Its message allows that
only when the job's instructions ask to report on a condition that does not
hold; a failed run still reports, except an inbox check the next one makes up for
(see Content intake). A manual Run now that ends quiet answers "Nothing to report
right now". Heads-up is a per-user switch in `/settings` that
creates an ordinary model-turn job with a built-in prompt at 07:30 each morning
in the default zone, under an ID derived from the principal, so the switch finds
the job however it was renamed, paused, or deleted in conversation. Its runs
look over the user's day and stay quiet unless something needs attention.

Heads-up is a built-in method in code plus the user's notes. The method comes
first in every Heads-up run and is general, with nothing specific to one user:
it sets the window (the rest of today, plus tomorrow when the run is after
15:00 local time), builds a timeline of places from every calendar event,
treats each move between places as a trip, including the first from home and
the last back home, and checks every trip with a saved route or the transit
tools. When a check fails it looks for real alternatives and gives one with its
times. It then checks disruptions on those trips and the weather, sends one
weather card when it writes, and looks at home devices, health and energy trends, and
reminders. It reads the last three days of the job's own reports in full
(`job_reports` with its job ID and `days`) and repeats a non-travel item only when it changed
or needs action now. Last, it checks the draft against the calendar and the
tool results of the run. The job's stored text holds the user's notes, up to
1000 runes: preferences that override the method on style, language, and how
to read their calendar. A new job stores short default notes. `schedule_get`,
`schedule_list`, and the jobs list in the prompt label the text as notes, and
chat answers a correction about a report by editing one note, not by rewriting
the job. At start, a Heads-up job whose text is still exactly the old built-in
instruction gets the default notes; one the user edited keeps its text as its
notes. A Heads-up run has a budget of 30 tool calls, and the preview of an
update to the Heads-up job runs with the method too.

The Dutch phrase of the day (`dutchphrase`) is a principal switch,
`dutch-phrase`, off by default and shown on the Heads-up page only while
Heads-up is on; turning Heads-up off deletes its job but keeps the switch. The
phrase is made beside the Heads-up turn, not in it, so code can guarantee that
it never repeats and that it goes out on a quiet morning: the Heads-up method
only tells the turn that notes about the phrase are handled elsewhere. After a
Heads-up turn that succeeded, quiet or not, the scheduler asks `dutchphrase` for
the day's block. It runs one turn without tools, memory, or web search, in a
fresh session on the user's own subscription and the background task model (the
chat default when the subscription does not offer it), bounded by the turn
timeout. The turn gets the 100 most recent phrases and the Heads-up notes, and
answers with up to five ranked candidates as JSON. Code rejects a candidate with
an empty or overlong field or one holding markup, checks the rest against every
phrase the user was ever sent by their normalized form, and stores the first new
one in `dutch_phrases` before the block is sent, so a failed delivery loses that
day's phrase but never repeats it. The table keeps one row per principal and
local date and one per principal and normalized phrase. Only the run that stores
the day's row adds the block, after a blank line, or alone instead of staying
quiet; a later scheduled run the same day adds none, and a manual run shows the
day's phrase again. A failed Heads-up turn gets no phrase, and a phrase that
fails, cannot be read, or has no new candidate leaves the run as its turn made
it. The block is part of the run's result, so the job report keeps it, and its
translation sits behind a `||spoiler||`. Turning the phrase off keeps the
history, which `/export` carries in its own section.

### Trips

`trip` keeps a principal's trips and bookings in SQLite (`trips`, `trip_bookings`)
and is the only place that decides whether the principal is traveling: a planned
trip is active while `starts_at <= now < ends_at`. A trip enters from chat tools
(`trip_add`, `trip_update`, which act at once in a clean turn and are proposed for
Confirm after outside content, as saved places are) or from the daily Trips scan.
The scan is a built-in job of type `trip.scan`, created by a per-user switch in
`/settings` the way Heads-up is. Its handler calls `RunCheck` with read-only
tools and a call budget of 30, asks for strict JSON, and then code validates and
caps every field, computes each booking's fingerprint (never the model), and
stores new candidates as `suggested` trips. The scan writes nothing a press has not
approved: a suggested trip is inactive, has no reminders, and is not in the turn
line until Track makes it `planned`; Ignore makes it `dismissed`, and its
fingerprints keep it from being offered again. Mail is outside content, so
suggested trips never reach the model: `trip_list` and the turn line leave them
out. A card is sent once, when the trip is first found; if the send fails the
suggested trip is deleted so the next scan offers it again. A trip the user
tracked appears, with its text quoted, in `trip_list` and the turn line.

A later find updates the known trip that shares a fingerprint. The flights or
trains of one ticket share a reference, and only one booking on it keeps the
fingerprint, so they are paired with the known ones on that reference by flight
number, then by the nearest start; one left over is added. Where the times leave
doubt the find is added rather than allowed to overwrite: a return found on its
own, the second leg of a connection, or a departure days after the known one had
left. Any other booking with a reference is the known one when kind, reference,
and start agree, and otherwise by its fingerprint, which then moves it; its title
never counts, since the model words it anew on every scan (plan 0204). A train on
which one side lacks the reference is matched by its start. The trip's tab hears of new trip dates, and of added, moved, and
rebooked bookings with their times; a change of anything else is saved in silence.

Each planned booking with a future check-in has an ordinary one-time `reminder`
job whose ID is derived from the trip and booking, so syncing is idempotent;
`trip` reaches the scheduler through a narrow `Reminders` interface and imports
`schedule`, never the reverse. Jobs and watches marked `travel_pause` consult a
`Travel` interface that `trip` implements, set at startup. In the scheduler's
`advance`, a flagged job whose occurrence falls inside an active trip moves
forward with no run queued, as a missed occurrence does, and is logged as
`schedule.run.travel_paused`. The watch cycle skips flagged watches, and
`deliver` drops their queued alerts. `Enabled` is never touched, and Run now
bypasses the gate. A watch whose definition has a `calendar_title` is checked only
on days with an event of that title (plan 0205): when it is due, the cycle reads the
day's events through the `Calendar` interface that wiring implements over
`calendar.EventsBetween`, and keeps them in memory for five minutes. A failed read
(`watch.calendar.failed`) falls back to the day's last answer; without one the watch
is checked and its alert says so. A minute loop (module `trip`) sends the start and end notices,
naming the paused jobs and watches, marks them sent only after delivery, and
prunes old trips. Every turn, chat, scheduled, and task, gets a one-line summary of
the active or next trip beside the location line.

While the Trips scan is on, the same loop checks each planned trip for news from
three days before it starts until it ends (`trip.Updates`). Mail and the web are
read by a model turn that answers in strict JSON, one sentence per item, each
labelled with the number of the booking it affects in the prompt's list (0 for
the whole trip, a number or a numeric string), its kind (`cancelled`,
`changed`, `disrupted`, or `other`), and for mail its account (plan 0195). Code
decides what is sent: a web item only when it cancels or disrupts a booking, a
mail item when it is cancelled or changes or disrupts a booking, never one of
kind `other` or none. Each mail item is then read with `gmail.ReadMail` by its
account and ID; one in no mailbox of the user's or that cannot be read is
dropped, and one the user sent (the `SENT` label or the mailbox's own address)
or a forward (a forward prefix on the subject in the common languages, or a
forwarded-message block in its text) is left out, since someone in the
conversation already had its news. The `trip.updates.done` line counts items
stopped by these rules as `filtered` and invalid ones as `dropped`. The check
reads no calendar, so a principal who can read only the calendar gets none;
migration 082 emptied the snapshot columns of `trip_update_states`, and
calendar changes sent before stay in `trip_updates_sent` and are still replayed
as sent. A turn that fails leaves mail and the web for the next check. The
message reaches only the next turn in the tab it went to, found with
`Destinations.TripTab`, as outside content: `trip.UpdateNotices` is a lane
notice, and without tabs that is the main view.

Between those checks code watches the mail for each such trip, day and night
(`internal/trip/mailwatch.go`, plan 0198). Every 15 minutes, in the slot of the
check and only when no check is owed, it searches Gmail for the bookings'
references and flight numbers after the trip's stored horizon, with a
five-minute overlap and without promotions and sent mail. New messages that are
not forwards or the user's own are quoted to one `RunExtract` turn, which has no
tools, and its reply goes through the same rules. This leaves the regular
check's time and mail horizon alone. At most five messages share a turn and a
trip gets six turns in 24 hours; `trip.mail_watch.capped` logs mail left to the
regular check. When no turn answers or the send fails the mail is kept, and the
searches back off to every two hours, outside the count of six; an unreadable message or reply is tried
twice. `trip_update_states` keeps the horizon (`mail_watched_at`) and the
messages looked at (`mail_watched`). News from any check that cancels a booking
by mail is sent with sound, and mail that cancels or changes a flight queues one unattended
Trips scan (`schedule.Service.RunSoon`).

The updates, the start and end notices, and the scan's update lines are
rewritten where they are sent (`trip.Language`): the sample is the user's latest
message in the tab the message goes to, else in any tab, read from the session
files by `history`, since the store keeps no message text after its turn. A
forwarded message and a private conversation give no sample.
`turn.RewriteAlertLike` quotes the sample, without the application's marker, as
a sample of a language and nothing else. The rewrite is used only when it has
the original's lines, each with the original's numbers in their order, keeps
every text the original quotes and every booking reference of the trip that the
original holds, adds no address, handle, or command the original lacks, fits
one message, and is at most about twice as long; otherwise, and when the user
never wrote, the original is sent. The text code writes (headers, notices,
the scan's line) is English. A mail or web item is written by the check's turn
in the sample's language and stored as written, because the next check's prompt
replays it.

The same loop follows the flights of planned trips (`trip.Flights`), without a
model turn, while the owner has the Trips scan and the Flight status switch on.
`trip` declares a `FlightLookup`, which the wiring adapts to the `flights`
connector. A flight booking with a number is
first looked up 38 hours before its stored departure: the stored time is not
trusted as an instant, since `trip_add` reads times in the trip's zone, so the
lookup asks for its date in that zone at either end, and once more for the
neighbouring day when no leg matches. The leg whose scheduled departure is the
stored instant, or reads at its origin as the stored wall-clock time, within 30
minutes, is the booking's; else the only leg returned. From then on the leg is
looked up on fixed slots counted from its scheduled departure D and expected
arrival A (D-24h, which the match serves; D-12h and D-6h, each unless it falls
at night at the origin; D-3h; every 15 minutes from D-2h to D-15 min; D+30 min;
and A+20 min), so every trip following one leg is due at the same slot and the
connector's five-minute cache serves the second. A later lookup takes the leg
with the stored scheduled departure, and only when none has it the one from the
same origin. A leg without live data is looked up only at D-24h and D-3h. A
live leg costs up to 32 units, so the default budget follows six legs a month
with the tool's whole share. When the budget left in the period cannot cover
the slots still ahead, the quarter hours D-105, D-75, and D-45 go first, then
D-12h, D-6h, D+30, D-2h, D-90, and D-30; the match, D-3h, D-60, D-15, and A+20
are kept longest. At most one lookup runs at a time, in its own goroutine; its
messages are sent from another, so a rewrite into the tab's language never
holds up the next lookup.

Each lookup is first held to the clock: a runway departure after the lookup, or
from a lookup more than 10 minutes before the expected departure, is dropped, as
is an actual arrival of a leg that has not left, and a departed or landed status
then reads as scheduled; a cancellation stands whatever times come with it.
It is then compared in code with the last one stored in `trip_flights`: a
delay of 15 minutes or more, a move of a reported delay by 15 minutes or back
under it, a gate or terminal change (a first gate only within twelve hours of
departure), a cancellation, which ends the tracking, a possible cancellation,
and a diversion. The first lookup is a silent baseline but for a cancellation, a
diversion, or a delay. One message per lookup goes to the trip's tab. Its lines
are `locale` texts in English and Russian: a user whose latest message is at
least 80% Cyrillic gets the Russian text and one who never wrote gets their
`/settings` language, with no model call; any other sample gets the English text
rewritten as above, or the chosen language's text when the rewrite fails.
`Flight data: AeroDataBox (aerodatabox.com)` follows in English so it is never
translated or dropped. A cancellation or a diversion arrives with sound, every
other flight message without. Each change is recorded in English in
`trip_updates_sent` with source `flight` and a reference of the designator, the
leg's day, the field, and the lookup's time, and the next turn in any tab hears
of it as a household notice, as code writes it from the provider's data (plan
0194). A failed lookup from D-3h when the last successful one is 45
minutes or more old, a flight not found, and a leg without live data are each
said once per leg. A spent allowance pauses every
lookup until the period ends and is said once per user and period in a trip's
tab (`trip_flight_pauses`). The hourly prune empties a leg's stored lookup and
the text of its changes a week after the leg ends, keeping the designator, the
day, and the airport codes.

### Scheduled jobs in conversation

The system prompt of chat turns and background tasks ends, after memory, with the
principal's enabled jobs and pending reminders: ID, name, schedule, and the first
800 runes of the instructions, newest first and capped at 10000 runes. It changes
only when a job is added, changed, paused, or finished, so the prompt stays
cacheable; scheduled turns carry their own prompt instead.

Two more sections follow the jobs, in this order: the principal's saved routes
(name, weekdays, arrival target, and legs) and their enabled watches (ID and the
definition the user confirmed). Each lists its entries oldest first by creation,
so an edit keeps an entry in place, caps an entry at 300 runes and the section at
4000, and ends with a line naming `route_list` or `watch_list` when entries are
left out. Chat turns and background tasks get all three sections; scheduled
model turns get the routes and watches sections without the jobs; agent-watch
checks, confined runs, and toolless runs get none. A section whose read fails is
left out and logged, and the turn runs without it.

Each delivered report of a job or reminder is kept in SQLite for 14 days, at most
200 per principal, with the Telegram messages it was sent as. The next chat turn
gets a one-line excerpt of each report no turn has heard of whose run read no
outside content, and the job, time, and report ID alone of any other; the first
turn of a conversation gets those of the last day by heading too, and a reply to
a report's message that report in full (plan 0194). The model calls the
`job_reports` read tool only when the user refers to a report; it lists and reads them; with `job` and `days` (1 to 7) it
returns the full texts of that job's reports, newest first, within one result
limit, cutting the oldest that do not fit. Every lookup is keyed by principal.
A report counts as outside content when its run read outside content (a run
recovered after a restart counts, a reminder never does), and one whose run read
private content makes the conversation private.

### Jobs relative to events, and conditions

A reminder or job can be anchored to an event instead of a clock time, at an
offset of up to two days before or a day after it: one calendar event, each
upcoming event whose title contains some text (`calendar_match`), or a trip's
start or end. The anchor and an optional condition live in the job's
configuration beside its type's own fields, and the scheduler splits them off
before the handler sees it. An anchor to one event is an ordinary one-time job
whose instant the resolver moves; an anchor that repeats has neither cron nor an
instant, which the `anchor = 'repeating'` column admits, and its job's
`occurrence_key` names the occurrence `next_run_at` points at. No run is made
ahead of time: the claim loop makes it when `next_run_at` falls due, as for
every job. After a run, `advance` moves a repeating job to no next run (100 years
ahead) and wakes the resolver pass, so the serial claim loop never asks a
calendar.

Resolvers are registered per kind of anchor: the Calendar connector resolves
calendar anchors with the owner's own Google accounts, read-only, `trip` resolves
trip anchors from the owner's trips, and the location service resolves a place
anchor to the owner's own saved place; a place anchor is moved by arrivals and
leavings rather than read (see Saved places and arrivals). The resolver pass is
the scheduler's second loop: every minute it reads again each enabled anchored
job that was just saved or run, was last read 15 minutes ago, or whose run comes
within 30 minutes, each call bounded to 10 seconds. Each principal's jobs are
read in a worker of their own, at most four at once, and a principal whose worker
is still reading is left to a later pass, so a slow or hanging calendar delays
only its own owner's anchors. A moved event moves `next_run_at` (and `run_at`);
a cancelled one finishes a single-occurrence job with one line, `anchor_gone`,
to the Reminders tab; a `calendar_match` job moves to the next match within 14
days. A job already due is left to the claim loop, and a snoozed anchored
reminder, whose snooze clears its occurrence, keeps its snoozed time. Three
failed passes in a row tell the owner once, `anchor_failed`, and the job keeps
its last known time. Resuming an anchored job in `/jobs` reads its occurrence
again.

A condition is a watch spec without days or window, checked once by the
evaluator of its kind when the run is due: `weather`, `home` without
`for_minutes`, `departure` with its planned departure, `disruptions` now, and
`agent` with one synchronous check turn, which reminders, never asking a model,
refuse. Unmet, the run ends `skipped` with `condition_unmet` and sends nothing;
met, its value goes into the job's turn, quoted as untrusted data, and the run's
report is marked private or outside content when the value is, as an agent
check's reading or a train service's notice is. A reminder's text is never
outside content, so a reminder takes only weather and home conditions, whose
values code writes, and adds the value to its text. A check that fails runs the
job with a note. A manual Run now skips the condition. A repeating anchor keeps
the occurrence it last ran for in `last_occurrence_key` and never runs for it
again, however that event moves, and a repeating reminder is sent without snooze
buttons, having no single time to move.

### Saved places and arrivals

A user saves a named place from their latest shared position, a pin, a venue, or
a live location, with `place_save`; the tool takes no coordinates, so a place's
point never comes from anything but a position the user shared, and only when
they ask. `places` holds each principal's places (a name of 1 to 40 characters,
unique per principal regardless of case, a point, and a radius of 50 to 2000 m,
150 by default), at most 20, until the user deletes them; `place_update` renames
or resizes one and `place_delete` deletes one that no watch or anchored job uses,
naming those that do. Each acts at once with Undo in the user's own turn and
proposes a card otherwise. A point is kept only in `places`: approvals, which are
never pruned, name the shared position a save comes from rather than copying its
point, and a deleted place is only marked `deleted_at`, so its Undo carries its
ID; the location prune removes it for good once the 24-hour undo window ends.
Deleting checks for dependents and deletes under one lock that storing a place
watch or a place-anchored job also holds, so neither is left on a deleted place.
Tool results round a point to four decimals, and no log line, metric label, or
span attribute carries one.

While the user shares a live location, every update (the first share and each
edit of its message) is compared with each saved place in code. A fix is inside
when it is within the radius and its accuracy is no wider than the radius,
outside when it is farther than 1.5 times the radius plus its accuracy, and tells
nothing in between or without an accuracy. A change counts once two fixes that
tell agree on it, or once the first of them is two minutes old with none telling
otherwise since, which a 30-second pass of the location loop confirms for a phone
that stops sending. `place_presence` keeps the state per place with the live
message it came from. A pin or venue never moves it; a pin replacing a live
share, the share ending or running out (which the prune notices, resetting only
that share's rows), forgetting the location, and resizing the place make it
unknown, and the next fix sets it without an event. A share that only falls
silent keeps its presence, since an edit of its message may still come and
restore it. An arrival or leaving more than five minutes old, from edits Telegram
queued while the bot was down, moves presence but is not told.

Arriving and leaving go to the scheduler, which makes each enabled job anchored
to that place and edge due at the event plus its offset (0 to 240 minutes) unless
it already waits to run, and to the watch service, which queues one alert for each
`place` watch on that place and edge inside its window, counted against the
window's messages as any alert is; the loop never checks place watches. A job or
watch set up while the user shares no live location says it works only while one
is. The turn line adds "At Gym (saved place)" while the live share shows the user
inside one, naming the smallest, then the nearest, of places that overlap. A saved place's name also serves the weather forecast and weather
watches, which find it before geocoding.

### Feed tabs

With tabs on, the scheduler, the watch service, and the trip notifier send what
nobody asked for to a feed tab of its kind: reminders, Trips scans, and
suggested trips to Reminders; other job reports to Reports; Home Assistant watches to
Home; an agent watch to its own tab (see Watch tabs below) and every other watch
to Watches; inbound events to Events; and the inbox check's summaries and cards
to Inbox. The tab registry records each feed tab with
the subject `feed:<kind>` under a fixed name, and the Telegram service's resolver
makes the tab on first use, one at a time per principal and feed.

- **Delivery routes.** A delivery puts a route to its destination or feed on
  its context with `thread.WithRoute`, which only the Telegram client and the
  tabs read and which takes precedence over the lane's `thread.From`, as
  `thread.WithDelivery` does. The route is built by `telegram.Tabs.Route` and
  finds its tab at the first send that needs it, under that send's context
  (its deadline, cancellation, and trace) and in the language the route was
  built in, which is English for scheduled runs; then it keeps it. So a run
  that sends nothing, such as a quiet inbox check, makes no tab. A lookup the
  sending context ended is tried again by the next send; any other failure
  leaves the route in the main view. A scheduled run's own context gets a
  route too, so its files, pictures, and cards land in its report's tab, while
  `thread.From` stays zero: the run never reads that tab's conversation,
  attachments, approvals, or exchanges. `thread.Peek` reads where a route
  would go without making a tab, as the trip language sample does, and typing
  and drafts use a route's tab only once it was found.
- **Gone and suspect tabs.** The client reads a send's tab once and tells the
  observer how the send went; any 400 refusal of a tab send is logged with
  Telegram's description, cleaned and cut to 200 runes. When a tab is not
  found, the observer's rules apply: a fresh tab the bot made that never took a
  send, or one the user wrote in within a day, is suspect and kept, and its
  send falls back to the main view, so a tab Telegram refuses costs at most one
  new tab per feed per day. Any other is gone: its row is dropped, and the
  route looks itself up again at once (`telegram.feed.replaced`). A feed gets
  its new tab, or the one a concurrent delivery just made; an open object gets
  a new tab with a fresh summary, and any other object its feed. The send is
  made again there and the rest of the delivery follows; a send that cannot be
  made again only moves the route. A route replaces once: when no replacement
  can be had, or it refuses too, the delivery goes to the main view and the
  next delivery tries again.
- **Cards follow the tab.** A replacement moves the principal's pending
  proposals offered outside a chat turn from the gone tab to the new one, so
  the approval sweep and the next offer's idle check find them there; a card
  already sent went with the topic and is shown again by the sweep. A chat
  turn's proposals and background tasks belong to the gone tab's closed
  conversation and stay; their sends fall back to the main view.
- **Messages kept.** Report messages record the tab they actually landed in and
  when they were sent. Watch alerts are kept the same way in
  `watch_alert_messages`, with their watch, the sent text up to 2000 runes, and
  whether it may be private or outside content, for 14 days and at most 200 per
  principal.
- **One conversation per job or watch.** Only in a feed tab, a message goes to
  the conversation about a subject such as `job:<id>` or `watch:<id>`. A reply
  to one of the bot's answers returns to its conversation; a reply to a report
  or an alert goes to its subject's most recent conversation, or a new one. A
  reply to the tab's root or to an unknown message counts as none. Without a
  reply, a message goes to the subject of the tab's latest report or alert when
  that arrived after the tab's last exchange (its newest request or delivered
  answer, the latest change of a conversation in it, or its last `/new`), and
  otherwise stays in the current conversation. An explicit reply to a
  conversation another tab or the main view holds is refused, naming where it
  is; any other message stays in the tab.
  The request keeps the subject's name when its tab moved to another subject,
  and delivery opens the answer with "About …", together with the resumed line
  when both apply. Each turn of a subject's conversation carries one line naming
  the job or watch and the tool that shows it, and a reply to an alert quotes it
  once, marked private or outside content from its row.

### Trip tabs

With tabs on, each planned trip has a tab of its own: a registry row with the
subject `trip:<id>` under a fixed name, which is the only record of it.

- **Destinations.** A job may carry a `destination`, which its runs go to
  instead of their feed. `internal/schedule` only passes it to the resolver's
  `Destination`, so it never sees thread IDs. The trip service sets `trip:<id>`
  on each check-in reminder every time it sets one; `Update` and snooze keep
  it. A report copies its job's destination when it is saved, so a reply still
  finds the trip after the job is gone. At start, the trip loop gives each
  planned trip's existing reminders that lack a destination the trip's, and
  changes nothing else, so a reminder the user deleted or moved stays as it is.
- **Resolving a trip.** A trip that has a tab resolves to it, whatever its
  status, so its end notice lands there. A planned trip that has not ended and
  has none gets one, with a fresh summary. Any other trip, one that no longer
  exists, and tabs off resolve to the Reminders feed. The trip notifier
  resolves the start and end notices and the scan's update lines the same
  way; suggested-trip cards stay in Reminders.
- **The summary.** `trip.Summary` is plain text without link previews, in the
  trip's zone. It is sent only to the tab, so it is never pinned in the main
  view, and pinned silently; a refused pin is logged once per trip. Every trip
  write tells the notifier once the trip service has released its lock. The
  notifier edits the summary in place, sends and pins it again when Telegram
  no longer has it, and renames the tab when the title changed. Plan 0088's
  topic naming never renames a fixed tab.
- **Gone tabs.** When plan 0085's observer drops a trip tab's row, the trip's
  summary is forgotten with it, and the message that found the tab gone makes
  it again while the trip is still ahead, or goes to the Reminders tab once it
  has ended. Pruning a trip leaves its tab and row for `/close`.
- **Conversations.** A trip tab routes messages as a feed tab does, and a
  report's trip destination is its subject, so a reply to a check-in reminder
  continues the trip's conversation rather than the reminder job's. A
  conversation that starts in the tab, also after `/new`, is about the trip
  unless another tab holds the trip's conversation or the trip was pruned. The
  answer gets no "About …" line for the tab's own trip, and each turn carries a
  line naming the trip with `trip_list` to show it. Subject names in that line
  are quoted with `strconv.Quote`, because a trip's title can come from mail.
- **Privacy.** Logs carry trip, tab, and message IDs only.

### Object tabs

Trips, projects (plan 0126), and agent watches (plan 0144) are the kinds of
object with a tab of their own, and all go through one subject registry. `thread.ObjectKinds` lists the kinds,
and an object's destination and tab subject is `<kind>:<id>`. Each layer keeps
what it needs per kind:

- `internal/store/sqlite` maps each kind to its table, which has `id`,
  `principal_id`, and `summary_message_id`; a trip and a project have a `title`
  too, and the name a conversation about a watch goes by is the label of its
  last alert. The tab and conversation
  queries match subjects by the registered prefixes: a tab whose subject names
  an object routes as a feed tab does, a report delivered to an object has it as
  its subject, a conversation that starts in the tab is about the object while
  it exists, and deleting the tab clears the object's summary message.
- `telegram.Tabs` holds one `objectKind` per kind it was given a reader for:
  how to load one object (its title, summary, recorded summary message, and
  whether it is open), how to record its summary, its icon, and its log events.
  `Destination` resolves any registered kind the way the trip tabs above
  describe, and an open object without a tab gets one.

### Watch tabs

With tabs on, each agent watch has a tab of its own: a registry row with the
subject `watch:<id>` under a fixed name, the watch's. That subject is the one a
conversation about any watch already had, so only the kind's reader tells an
agent watch from the others: it reports a watch of another kind as unknown,
which resolves to the feed before any tab is looked up. The other kinds keep the
Watches and Home tabs, and a reply to one of their alerts opens a conversation
there as before.

- **Delivery.** The watch service resolves an agent watch's alert, its notice
  that the condition ended, and its notice that it cannot be checked through
  `Destination` with the Watches feed as the fallback. A watch without a tab
  gets one then, so a watch that existed before gets its tab with its next
  message. While the tab cannot be made the message goes to the Watches tab,
  and to the main view with tabs off. A send to a tab Telegram no longer has
  makes the tab again with a fresh summary and lands there, as for a feed tab.
- **The summary.** `watch.Summary` is the watch's name, its definition as the
  user confirmed it (what it checks, the condition, its days and window, what it
  tells of, and its language), and the stored facts a change writes: that it is
  paused, and that it pauses while the user travels. A mute for today is left
  out, since it ends without a write. It is clipped to one message, sent only to
  the tab, and pinned silently. `summary_message_id` on the watch records it;
  dropping the tab's row forgets it, the export omits it, and an Undo's record
  of a watch leaves it out.
- **Keeping it in step.** After a watch is created, updated, paused, resumed, or
  its travel pause changes, also by an Undo, the watch service tells
  `telegram.WatchNotifier`, which gives an agent watch its tab when it has none,
  edits the summary, and renames the tab when the watch's name changed. A
  restore tells it of every agent watch the user then has. A paused watch keeps
  its tab. A removed or expired watch's tab stays with its messages until
  `/close`; nothing more is sent there, and undoing the removal sends a fresh
  summary to the same tab.
- **Conversations.** A watch's tab routes messages as a feed tab does. A
  conversation that starts there is about the watch, unless another tab holds
  the watch's conversation, such as one opened by replying to an earlier alert
  in the Watches tab, or the watch is gone; making the tab moves no
  conversation. Each turn carries the line that names the watch with
  `watch_list` to show it, by its ID alone before its first alert, and the
  answer gets no "About …" line for the tab's own watch.
- **Trips.** A trip cannot take a watch's tab, as it cannot take a project's.
- **Icon.** The tab's icon is the magnifying glass, set only when Telegram's
  icon set offers it.
- **Privacy.** Logs carry watch, tab, and message IDs only.

### A project

A project is a per-user goal in `projects`: a title, a goal, a status (`active`,
`paused`, `done`, or `abandoned`), and the summary message pinned in its tab.
Its checklist is `project_items` (text, an optional local due date, a note, and
when it was checked off) and its links `project_links` (`notion`, `nas`,
`collection` by the collection's ID, `intake`, or `url`); both carry
`principal_id` with a composite foreign key to their project. A user keeps at
most 20 open projects of 100 items and 30 links each, enforced in the store
transaction that opens one.

`project_create` and `project_update` (title, goal, or status), the item tools
`project_item_add`, `project_item_update`, `project_item_check`, and
`project_item_remove`, and `project_link` act at once. Each executes on the
project as it is then, under a per-project lock, and saves the whole project
only while it is unchanged since it was read; the approval's ID names the
project and its new items, so a second execution creates nothing twice. Undo
puts back the title, goal, status, items, and links as the change found them,
refusing a project changed since; undoing a start abandons the project, so its
tab says so. `project_list` and `project_get` are read tools, offered with the
change tools only while the user keeps a project; `project_create` is always
offered.

After each write the project service tells `telegram.ProjectNotifier`, which
keeps the tab: an open project gets its tab and pinned summary on its first
write with tabs on, the summary (title, goal, open items with due dates, and the
next one due) is edited in place, and the tab is renamed when the title changes.
A done or abandoned project keeps its tab until `/close`, and gets no new one.
A turn in the project's conversation starts from a line with its status, goal,
up to ten open items with their IDs, and the next due date, read when the turn
starts and quoted like a trip's title.

Nudges and item reminders are ordinary jobs: `schedule_propose`, `reminder_set`,
and `schedule_update` take an optional `project_id`, checked against the
caller's own open projects when proposed and again when executed, and stored as
the destination `project:<id>`. The model can name no other destination, and a
job whose destination is a trip's is refused a project; `project_id` `none` on
`schedule_update` takes a job off its project. A run of a job routed to a project
starts from the project's line, as a chat turn there does. An update's Undo puts
the destination back only when that update moved the job, and is refused once the
job has moved since, so undoing an older change never reverts a later move.
Closing a project names the jobs still routed to it, so the model offers to delete
them. With tabs off, everything stays in the main view. The summary and
`/projects` are clipped to Telegram's 4096 UTF-16 units, and the turn line cuts
each item to 80 runes and the goal to 200.

### A background task

A request that needs many lookups is handed by the model to `task_start`, which
is outside the turn's 20-call budget. `task` stores the task with its own Pi session
and posts a status message with a Cancel button. One worker per principal runs it
through `turn` as a second Pi process beside the chat, without the
principal's turn slot, with read tools only and its own time, tool, and model-call
budgets. A task that reaches a limit is asked once, briefly, to report what it has.
The report goes out as a reply to the request, and the next chat turn learns of it.
A restart resumes a running task in its session; a second interruption fails it.
A task copies the task default (`HOME_AGENT_PI_TASK_MODEL`) when it is created, and its
report run uses the same pair; if the principal's catalog lacks that model, or the
last cached usage read marks it unavailable, it runs on the chat default instead.

A model-turn job may hold its own model (`model`, as `id:effort`), set through
`schedule_propose` and `schedule_update` and checked against the principal's
catalog the way `/model` checks a choice; Confirm, preview, and Undo carry it,
and `schedule_get` shows where the choice comes from. A run resolves it then,
not when the job was made: the job's own choice, else
`HOME_AGENT_PI_HEADSUP_MODEL` for the Heads-up job, else the chat default,
which leaves the choice to Pi. A choice the catalog or the cached usage read
does not offer falls back to the chat default, by the same rule as background
tasks (`modelcatalog.Effective`), and the fallback is logged. Scheduled model
turns use `HOME_AGENT_SCHEDULED_TURN_TIMEOUT` (5m) instead of the chat turn
timeout and take no turn slot, so a chat message sent during a run is answered
while it runs; the scheduler's own bounds of one executing run per principal
and two per household still apply.

### Model and effort per tab

Chat turns run on `HOME_AGENT_PI_MODEL`. A lane (the main view or one tab) can hold its
own model and effort, stored per principal and thread by `/model` until `/new` or the
tab is closed. Every run passes `--model` and `--thinking` to Pi; each turn rechecks
the lane's choice against the principal's catalog and runs on the default when it has
gone stale. The catalog is Pi's own `models-store.json` for the principal's profile,
read by `internal/modelcatalog` under Pi's lock, with levels taken from each model's
`thinkingLevelMap`. The model that answered the last turn and its tokens are kept in
memory per lane.

`/status` shows the pair in use, the task default, that last turn, and the subscription
usage. `internal/chatgpt` reads the usage with a read-only GET using the requesting
principal's own credential, decodes only the plan, the two windows, the limit flag,
and per-model availability, caches it for about a minute, and bounds it to two
seconds including any token refresh. Only `/status` reads it live; `/model` and task
creation use the cached result. Account identifiers in the response are never decoded.

### A watch

A watch is a per-user definition: a train or bus departure, a saved
route, or a set of stations, with weekdays or one date, a daily window (by default
90 minutes before the departure until it), the triggers, and a delay threshold.
The `watch` module runs its own loop, apart from the scheduler, because most checks
are code rather than model turns. Inside the window it checks every 5 minutes, every 2
in the last 30, through the evaluator registered for the watch's kind, and compares
the normalized state with the one stored for that day's window. A change into a
triggering state queues an alert; a later change out of it queues "back to normal";
three failed checks in a row queue one notice; a window sends at most five
messages. State and alert are written in one transaction. Alerts go from `ready` to
`delivered` like scheduled runs, are retried on transient Telegram failures, and are
dropped once their window ends or the watch is paused or muted. Identical upstream
queries within one cycle share one answer.

A watch may carry a language, which the model proposing it fills with the language
of the conversation. Its messages are still written by code in English; at delivery
one model call on the owner's own subscription, with no tools, memory, or web
search, a fresh session, and no turn slot, rewrites the message into that language.
The rewrite is sent only when it fits one message and keeps every number of the
English text; otherwise, or when the call fails or takes over 30 seconds, the
English text is sent. The next conversation turn hears the text that was sent.

A weather watch checks the precipitation forecast at a place in code: one of the
user's saved places or a named place geocoded, either once when it is proposed,
or the user's shared location at each check. Every 10 minutes it reads Open-Meteo's 15-minute forecast
(`minutely_15=precipitation`) through the web connector, under the owner's web
access switch, and holds while one slot of the next `within_minutes` (15 to 360,
60 by default) has `threshold_mm` (0.2 by default) or more; its alerts name the
first such slot and say they are a forecast. Identical requests share one
forecast for 10 minutes, whichever watch or job condition asks.

A place watch alerts on arriving at or leaving one of the user's saved places,
which the location service reports from the live share (see Saved places and
arrivals) rather than the loop checking it; it takes the usual days, window, mute,
and travel pause.

Departure, route, disruption, home, and weather watches are checked; a kind is offered only when its
connector is configured, and every check runs under the owner's own trains or
buses switch, so a user with that switch off can neither propose nor run one.
Proposing resolves the stations or stop for the owner and stores full station
names. A departure watch checks its one planned departure through the NS or bus
departure check and alerts with the same status phrase: a delay under the
threshold counts as on time, and above it changes state only every 5 more
minutes; a departure no longer in the timetable always alerts, and a failed check
counts as an upstream failure. With `arrive_minutes_before` instead of a departure, a
train watch follows its calendar event (plan 0206): from eight hours before the first
matching event that has not started, code asks NS once for the trips arriving that
many minutes before it, and the station's departure board for cancelled trains the trip
planner has dropped, and stores the last one to leave with
the event's start in the day's `watch_states` row (`watch.train.chosen`). That train is
then checked from `minutes_before` its departure as a fixed one is, even when NS stops
offering it; only a changed event start or an edit chooses again. An alert that it is
cancelled or gone from the timetable names the nearest earlier and later trains still
running. A failed choice (`watch.train.not_chosen`) counts as a failed check, but only
from an hour plus `minutes_before` ahead of the arrival wanted, or from 08:00 when the
calendar cannot be read. Such a watch reads the calendar every fifteen minutes, and every
five from shortly before its checks start; without an answer it keeps a train already
chosen and otherwise checks nothing. A disruption watch asks NS per station for what is
in effect now and at the end of its window, and alerts on an entry that is new or
whose title, situation, advice, or expected end changed; one of several ending is
silent. A route watch resolves the route name against the owner's saved routes
(case-insensitive, stored under the saved name) and checks it with
`routes.Service.Check`, once per cycle per route and day. Its state is each
train or bus leg's departure in the route (a delay in steps as above, a platform
change, or no departure left to take) plus whether the arrival target is missed,
and its alert carries the route check's own leg lines. The check fails as an upstream
failure only when every train and bus leg failed, and as a plain error when the
route has been deleted; either ends in the usual failure notice.

An agent watch checks anything the assistant can look at with a model turn instead of
code. It has a short name, an instruction (what to look at and how), a condition (when
to tell the user), an interval of 1 to 1440 minutes (60 by default), and an optional
last day after which it is deleted; each user may keep five. The service polls the
kind every minute, and its evaluator decides when a check is due; of a user's due
watches, the one that has waited longest goes first. A check is an unwatched turn
like a scheduled run: the owner's own subscription, a fresh session, read-only tools
with web search when the owner has it on, and memory, but no turn slot, so a chat
turn never waits behind it, as with a background task. It runs
in the background, at most one per user and two in all, so it never holds back the
code-checked watches of the same cycle: `Evaluate` starts it and skips, and the
first `Evaluate` after it finishes returns what it found, unless the watch was edited
meanwhile. The turn's message carries the instruction, the condition, the value last
reported, and the local time, and the reply must end with a JSON verdict (`met`,
`value`, `headline`, `details`, `links`, or `error`); a reply without one, an
`error`, or a failed turn is a failed check. The state is `met` or `unmet` with the
normalized value: a new value is stored silently unless the condition holds and the
watch alerts on a change, and a new window starts from the previous one's state and
last check, so a condition that keeps holding is not reported again at midnight.
`links` are the pages of what the check found, each a title and an address the model
copied from a tool result. Code keeps the first five whose address is an absolute
`https` one with an ASCII host, no user info, at most 200 characters, and no
whitespace, invisible character, backtick, bracket, or double asterisk, and drops
the rest, and a field or entry of another shape, without failing the check. An
address that ends in one of `.,;:!?` or holds a double quote, angle bracket, or
vertical bar is dropped too, since the chat client would end its link there and open
another page than the one shown. Each kept entry becomes one line of the alert
between the headline and the details, a marker, the title, and the address written
out; the title is made one line of at most 60 characters without markup, control,
or invisible characters, and is the host when nothing is left, when it is not text,
or when it reads as an address itself (`://`, a word starting with `www.`, or a
domain), which the client would make a second link of. A marker at the start of a
headline or details line and the invisible format characters in them are removed,
so only these lines are link lines. They are not part of the state, and they are
taken out of the text before it is rewritten into the watch's language and put back
at the same lines afterwards, or at the end when the rewrite has another number of
lines, so an address is never rewritten and its digits never fail a rewrite; a
rewrite that no longer fits one message with them is not used. The note of the
alert for the next turn ends before a link line it cannot hold whole. Its
alerts were written by a model that read web pages or mail, so they reach the next
turn as outside content, and as private when the check read private content.

A home watch waits for a Home Assistant entity to be in a state, or above or below a
number, optionally for some minutes, and checks every minute all day by default. Its
evaluator lives in the `homeassistant` connector: proposing resolves a friendly name
to exactly one entity ID among those that are not hidden from the assistant, where an
exposed one wins a shared name, and each check reads `/api/states` once per cycle for
all home watches, fails when the entity is no longer visible in the 5-minute snapshot
or reports `unavailable` or `unknown`, and skips quietly while the owner's Home
switch is off. The service stores when the condition started holding; a state
condition is seeded from the entity's `last_changed`, a numeric one from the first
check that saw it hold.

### An inbound event

An event source belongs to one principal, at most ten each, and has a name, a mode
(`forward` by default, or `assess`), and a token: `hae_` and 32 random bytes in
base64url. Only the token's SHA-256 is stored, in `event_sources`; it is shown once,
in a message whose deletion ten minutes later is recorded in `event_token_messages`,
so a restart in between still deletes it. That table has no key to the source or
the principal, so deleting either never cancels the deletion. `/settings` adds a source from the name
sent after *Add event source*, switches its mode, pauses and resumes it, gives it a
new token, which ends the old one at once, and deletes it. A token pasted into the
chat is deleted and kept from the model, like a Notion token.

`POST /api/events` sets a 10-second read deadline through `http.ResponseController`
before anything else, and every refusal closes the connection, so no client, with
or without a token, holds one with a body it trickles in. It takes
`Authorization: Bearer <token>`, the scheme in any case, and a JSON body of at most
16 KiB read through `http.MaxBytesReader`: `title` (1–200 runes), `text` (up to
4000), `severity` (`info`, the default, `warning`, or `critical`), and an optional
`dedupe_key` (1–100), none with control characters other than line breaks and tabs
in `text`. The source is looked up by the token's SHA-256, so no comparison ever
touches a stored token, and its owner must still be allowlisted and enabled on
every request. A missing or wrong token, or a
revoked owner, gets `401`; a paused source `403`; an invalid body `400`; a source
past 60 events in the hour `429`, all recording nothing. Otherwise the event is
stored in `inbound_events` as pending and `202` returns its ID; one whose
`dedupe_key` the source posted within the hour is stored as a duplicate, which
counts toward the limit and is never delivered. Requests are logged by source ID,
never with the token or the body.

The event service's loop, woken by each new event and ticking every minute,
hands each principal's pending events to a delivery of their own, at most one per
principal, so one user's slow assessment never holds another's events back.
Failed sends are retried, an event left pending by a restart is sent after start,
and one still pending after an hour is dropped. It resolves the owner's chat from the allowlist and sends to the Events
feed tab. The sender builds Telegram HTML itself: the severity marker and source
name in code, and the title and text escaped, so nothing an event's system wrote
becomes formatting or a link. A source in `assess` mode first runs
`turn.Engine.RunAssess`: one unwatched turn on the owner's subscription with no
tools or web search but with their memory and name, which takes no turn slot and
must answer `{"notify": bool, "message": "..."}` within 90 seconds. The decision,
or its failure, is stored on the event before anything is sent, so a retried
delivery never assesses the event again. An `info` or `warning` event
it does not notify of is suppressed; a `critical` one is delivered whatever it
says; its message, escaped like event text, replaces the event's text; and a
failed, slow, or unreadable assessment forwards the event as it is. A delivered
event reaches the owner's next turn as an outside notice, and `events_recent`, a
`ThirdParty` read tool offered to a principal with a source, lists the last
events, so a conversation that refers to one counts as having read outside
content. Events are kept 30 days. `home_agent.events.inbound` counts finished
events by principal, mode, and outcome, never by source name.

### App help

`telegram` offers `app_help` on every turn: for a topic, the `/settings` page of an
integration rendered for that principal with its buttons and the messages they
send, the command list, `/jobs`, or how web search is checked; the model topic also
explains `/model`. The text comes from
the same rendering and strings as the pages themselves, so the model's setup
instructions cannot drift from the app. Turns therefore always carry the tool
bridge; web search is still offered only while the principal's web access is on, and its extension asks the bridge to check each query.

### Interface language

Each user chooses English or Russian on the Language page at the top of `/settings`, the
first section of the page order, whose two buttons are each written in their own language.
The choice is one row per principal in `principal_languages`, and no row means English, so
a user who never chose sees nothing change. `internal/locale` holds the texts: a message is
a Go value written in both languages where it is used (`locale.T`, `locale.N` for a count),
and the language of the moment travels in the context, as the tab does. The Telegram
service reads the language through `locale.Preferences` right after it authorizes the
sender of an update, and again after the Language page's own press so the page is redrawn
at once; the conversation lane reads it when each request starts. For an update and a
chat request, the conversation's own language comes first (see Conversation language). A change made on the page sets the menu of the chat the press came from, in that
chat's own scope (`ChatCommandScope`); choosing English deletes the chat's list so it
falls back to the shared English one. A restore that sets a language does the same for
the principal's chat found through `ResolveActiveChat`, and the service sets the menu
again at start for each user who chose Russian; the default and all-private-chats scopes
keep the English list. The model-facing
system prompt, tool descriptions, and tool results stay English. The export carries the
choice as the `language` section, and a restore leaves a choice already made as it is.

### Conversation language

Each conversation keeps the language the user writes in (plan 0179), on its session row:
`language`, a BCP-47 tag the model set, and `fixed_language`, the last `en` or `ru` it held.
A new conversation is seeded with the `/settings` choice. Every chat turn's message carries
a line, never the system prompt, that tells the model to reply in the language of the
user's message and, when that differs from the conversation's, to call
`conversation_language` first. The tool is always loaded, writes the tag, and updates a
turn-scoped language cell in the context (`locale.WithTurn`, `locale.SetTurn`), so a card
proposed later in the same turn follows the switch; it shows the user nothing. On the bot's
own continuation and reconsider turns and on forwarded messages, the line drops the switch
instruction and the tool refuses. Before a turn, code sets `ru` only when the user's
message is clearly Cyrillic over a tag of another script; every other switch is the
model's. Fixed texts that serve a conversation, its command replies, cards, "Done" lines
and their later edits, read `fixed_language`, then the `/settings` choice
(`locale.ForLane`, `locale.ForRequest`); a pending proposal stores the chat request it was
made in for this. Unattended work, its proposals, and offers such as a restore keep the
`/settings` choice. The Language page shows both the setting and the current conversation's
language, and a press there sets both. A reply whose script disagrees with the stored
language is counted in `home_agent.conversation.language_mismatch`.

### Charts

`chart` draws up to four time series as one 1200×700 PNG for the reply. The model
names each series and the tool fetches it: a Home Assistant sensor's
long-term statistics by hour, day, week, or month (the same recorder statistics as
`ha_history`), a PromQL range query through the Grafana connector's client over at
most 30 days and 500 points that must return one series, or up to 200 values the
model passes from a tool result of the turn. A series can be shifted a week, month,
or year to compare with the same series earlier. The statistics in the result are
computed in code from every fetched point: first and last, change, minimum and
maximum with their times, mean, a total where values add up, gaps, and outliers
more than three median absolute deviations from the median. A shifted series is
compared with the unshifted series of the same sensor or query over only the span
both cover, so this month so far meets the same days of last month. The drawing is reduced to 2000 points across the chart by bucket
mean, keeping the extremes. Each source keeps its own grant: the calling
principal's home or Grafana switch, and the Grafana allowlist. `chart` and the
day card share the Inter fonts in `internal/fonts` and stage through the outbox's
stage-once rule: a run of a turn stages one image, and a second fails rather than
replacing the first.

### Flight status

`flights` looks a flight up by its number and local day on AeroDataBox through
RapidAPI, with one operator key for the household (`HOME_AGENT_FLIGHTS_API_KEY`
or its file) and a per-user "Flight status" switch, on by default. The key is
sent only in RapidAPI's headers; image, position, and flight plan are never asked
for, redirects are refused, and there is no proxy. A number is normalised before
it is sent (`EX 0123` is `EX123`), and anything else sends nothing. Every
attempt, retries included, reserves its two units before it goes out: a
transport under `httpretry` takes them, in one SQLite transaction, from the
period's counters in `flight_lookup_units` (every lookup, the tool's lookups,
and each user's), and refuses without a request once one would pass its limit.
The budget (`HOME_AGENT_FLIGHTS_MONTHLY_UNITS`, 340 by default) gives the tool
a share of 10/34 and each user 5/34, 100 and 50 at the default; tracking may
use all of it. The period starts at 00:00 UTC on
`HOME_AGENT_FLIGHTS_QUOTA_RESET_DAY`, which must be the subscription's day. A 402, a quota
refusal, or a remaining count below one lookup marks the period spent in
`flight_lookup_periods`; a 401 or a 403 (a key not subscribed to the API) stops every lookup
until restart and shows Flight status as unavailable in `/settings`. The
same transport spaces requests two seconds apart. A refused key stops every
lookup until restart. Results, and a flight not found, are cached for five
minutes by number, day, and role, whoever asked.

`flight_status(flight_number, date?)` is a read tool, so scheduled turns have it
too. The date is the departure's, local to the origin, today in the household
zone by default, and at most seven days away; one further is refused without a
lookup. Each leg starts with a status phrase the guidance tells the model to
copy, and the result ends with the source line. A tool call that returned
flight data marks its run (`tools.Run.Attribute`), and the chat reply or
scheduled report of that run gets the source line appended when it does not
already name aerodatabox.com, since the free plan's terms ask for visible
attribution. `home_agent.flights.lookups` counts lookups by purpose and outcome
and `home_agent.flights.units` shows the period's used units against the budget.

### Departure checks

`ns_trips` with `departures`, and `bus_stop_status` with `departure`, check the
exact planned departures a user names. NS is asked for trips from each planned
minute, and only a trip whose first train leaves the origin at exactly that
minute counts. NS drops a train from its plan when a later one makes the same
connection, so when none matches, it is asked again with `addChangeTime` 10, 20,
and then 30 minutes until one does, and a train found that way carries a note
about the transfer time. Free planning asks for the same setting when a user
wants longer changes between trains: `ns_trips` with `extra_transfer_minutes`
sends it as `addChangeTime` and names it in the result header. A cancelled train NS leaves out of its plans is looked
up on the station's departure board. A bus is matched by stop, minute, line, and optionally
direction, live from OVapi within the next hour and otherwise from the
Transitous timetable. A departure that is not found is reported as not in the
timetable, and nearby trains or buses are never put in its place. Each result
carries one status from `internal/transit` (on time, delayed +N min, cancelled,
partly cancelled, changed platform N, not in the timetable, or check failed),
which replies copy word for word. `ns.Service.CheckDepartures`,
`bus.Service.CheckDepartures`, and `ns.Service.Disruptions` expose the same
checks to Go callers.

Planning alternatives is an optional `transit.Alternatives` interface, which
only the NS service implements; the routes service finds it by type assertion
on its trains service. It plans the next trips between two places, optionally
via a third, leaving at or after a given time. When the first trip has a
train-to-train change of 2 minutes or less, NS also asks once with 10 extra
minutes per change and merges that result as a note on the same first train.
A route watch still alerts when the saved trains fail, and also on delays and
platform changes of the alternative taken.

Weather for a place given as a full address tries the text before the first
comma, then each later part with leading postcode-like tokens (those containing
a digit) removed, with at most 4 geocoding requests.

### A saved route

A route is a per-user record in `routes`: a name, the weekdays it
applies to, an optional arrival target, and up to eight legs stored as checked
JSON. A walk or bike leg has the minutes the user stated; a train leg has from,
to, an optional via, and fixed planned departures; a bus leg has a stop, a line,
an optional direction, fixed departures, and optional ride minutes. The tools
refuse a missing number instead of choosing one, and station and stop names are
looked up through the NS and bus connectors when a leg is proposed, so the stored
names are the ones the checks find again. `route_save`, `route_update` (named
fields or one leg by number), and `route_remove` act at once like other own-data
writes, and an update's summary shows only what changes. `route_check` is code: for a day,
the named route or the one whose weekdays include that day, it runs the departure
checks for each train and bus leg, takes the first departure that runs and leaves
no earlier than the previous leg ends, adds the walk and bike minutes without any
buffer, and returns one block per leg with its status, then whether the arrival
target is met and which legs failed to check. When no saved departure of a train
leg can be taken, the check asks for up to 3 alternatives from when the user can
be at the station (or from the first saved departure if that is unknown),
skipping cancelled trips, and continues on the first one that runs, so the
leave time, arrival, and verdict still come out. Alternatives are marked as
such and keep their own status. A saved departure that is not in the timetable
is named with the nearest real one, or with a note that none was looked up, so
chat can propose fixing the route. Buses have no alternatives. It is one tool call, and
`routes.Service.Check` returns the same result to Go callers. Route watches use
`CheckForWatch`, which asks for alternatives only when a leg cannot go on and
skips the nearest real departure, since a watch checks every few minutes. `/jobs` lists the
routes after jobs and watches, read-only, with a Delete button each.

### A collection

A collection is a per-user typed list in `collections`: a name (unique per user
without case), a description, and up to 20 fields stored as checked JSON. A
field has a name, a type (`text`, `number`, `money`, `date`, `datetime`,
`bool`, `choice` with up to 20 options, or `person`), and may be required. Each
field also has a key that the values in `collection_records` are stored under,
so a rename never rewrites records; a removed field's values are dropped in the
same transaction. New fields take keys above the collection's `next_key`, a
high-water mark that only grows, so a later field never reuses a removed one's
key. A user keeps at most
20 collections of 2000 records each, enforced in the store transaction that
inserts.

`collection_create` always proposes, because a schema is hard to undo once
records exist, and the approval's ID becomes the collection's. `collection_alter`
acts at once when it only adds or renames fields and proposes when it removes
one. `collection_add` (up to 20 records per call), `collection_update`, and
`collection_remove` act at once, and Undo deletes the records added that still
exist, restores the values replaced or the fields as they were, or recreates the
record removed, refusing anything changed since; undoing a field addition is
also refused once a record holds a value in it. Every value is checked against its field in Go, and checked again on
execution against the collection as it is then. `collection_query` is code too:
it loads the collection's records, applies filters (`=`, `!=`, `<`, `>`,
`contains`, `empty`, `not_empty`), sorts on one field with empty values last,
lists at most 50 records with their IDs, and returns the count, sum, min, max,
and mean of every number and money field over all matches (money per currency,
summed in cents), with an optional `group_by` on one field. It stops each part
before its 64 KiB result cap and says how much it left out. The read tools are
private, as the Notion read tools are.

The read tools and the change tools are offered only while the user keeps a
collection, and `collection_create` whenever changes can be proposed. Only the
collection names and record counts reach the model unprompted, as a `[system]`
line of the turn's message rather than the cacheable system prompt, since the
counts change with every record. `/collections` lists the collections, opens
one into pages of 8 records with a Delete button each, and deletes a whole
collection after a second press; its `col:` callbacks are parsed against a
fixed vocabulary and act only on the presser's own rows.

### Content intake

A photo, file, or forwarded message marks its turn as outside content on
arrival, so every write the turn makes is a proposal. The intake guidance asks
the model to say what the item is, who it is from, its dates, amounts, and
references as found, and what the user must do, to call `intake_record` once
per item, and to propose at most five follow-ups through the write tools that
own them (`reminder_set`, `nas_save_attachment`, a Notion row,
`collection_add`, `watch_propose`, or `trip_add` for a booking). They share the
turn's one bundle, so no new action machinery exists: each follow-up keeps its
own connector's validation, switch, and executor.

A new `intake_record` writes the user's own derived data, not an outside system,
so it needs no card and is kept even after outside content. Code validates and
cleans every field (single lines, link-like words dropped, ISO dates, three-letter
currencies, at most 10 dates and 5 amounts and references) into
`intake_records`, which holds the facts, never the content. `UNIQUE(principal_id,
source, source_ref)` makes one record per attachment or mail message, and a
forwarded message is its own item. Recording an item already kept with other
facts, and `intake_delete`, go through `approval.Act`: done at once and shown in a
"Done" message in a clean conversation, a card after outside content, and applied on Confirm only while the
record is unchanged. `intake_list` and `intake_get` are third-party reads,
screened like mail, so a turn that reads a record is exposed and a follow-up it
suggests needs a card.

The inbox check is a built-in job of type `intake.scan` that the Inbox intake
switch in `/settings` creates the way the Trips switch does, offered only while
a Google account has Mail on; its default (`InboxCron`) runs every hour between
08:00 and 22:00, which is also its minimum interval, and `MigrateInbox` moves a
job still on the old three-hour schedule to it at startup, as `MigrateHeadsUp`
does for Heads-up. Turning the switch off forgets its read position, waiting
follow-ups, and notes. Each run is a `RunCheck` turn with read-only tools and a
budget of 40 calls that reads the unread mail (every query carries `is:unread`) received after
`intake_scans.read_until` less five minutes (a day back the first time, never more than a week, which the
summary then says), opens at most ten messages, skips travel bookings, and
answers in strict JSON. The run carries a `tools.CallLog`: the broker marks it
when the budget refuses a call, and the Gmail connector records, for each message read in full, Gmail's own
received time and whether the message was unread at that moment, with its
account and ID. Gmail's `IMPORTANT` label is neither a filter nor a hint. With messages left, or the budget
spent, the next check starts at the newest such time, never at one the model
reports. A run that cannot move on, or whose reply is not the JSON asked for,
counts a stall; the first unreadable reply is a failure the next check makes up
for, and the second stall in a row skips the window and says so once.

A check that fails leaves the read position alone, so the next one reads the same
mail. For a timeout, a silent model, a runtime or storage error, and a first
unreadable reply it returns `schedule.Result.NextRunCatchesUp`, and the scheduler
skips such a run, with its error kind stored, until the third in a row, which it
reports once (`ScheduledRunFailures` counts them from `schedule_runs`). A run
without an error starts the count again. A run started by hand, a usage limit, a
missing subscription, and a failure after news was stored or a follow-up dropped
are always reported. A skipped failure still counts as `failed` in the run metric.

Each message carries a `priority`. `action` means the user must do something and
needs `action_required`; `update` is important news about something already in
motion, with nothing to do, and needs an `update` text and carries no follow-ups;
`parcel`, only while Parcels is on, is a shipping notice reported only to start
tracking and needs a `parcel` follow-up. `validate` accepts a message only with
exactly the text its priority needs, and drops any other quietly with a logged
reason: a message that is not important is not an error, so it never counts in
the "could not read" notes. Code also drops a reported message that the CallLog
shows was not opened in full during the run, which enforces that nothing is
reported from a search snippet, or that was no longer unread when opened; both
cursor rules are unchanged. A message never opened, or whose account and ID match
nothing in the log, is counted in the "could not read" note, while one that was
opened but no longer unread is dropped quietly. At record time a `parcel` message
is checked through `ParcelSupport.Proposal`, and one whose number is already
tracked, tombstoned, pending, or declined is dropped with no record and no summary
line. A notice that also asks for something is an `action`, and may keep its
`parcel` follow-up. The records keep both fields in the `priority` (default
`action`) and `update_text` columns of `intake_records`, so older rows and exports
read as `action`; `intake_get`, `intake_list`, and the export include them.

Code validates the reply field by field: a field too long is cut, a bad fact is
left out, only a message without a title or kind is dropped, and the summary
counts what was dropped. A message already recorded is skipped, so a later check
never records or proposes it again. The record keeps up to three follow-ups in
`pending_actions`: a one-time reminder or an agent watch, built by
`schedule.ReminderProposal` and `watch.AgentProposal`, the same builders the
tools use, so the watch caps hold. A watch needs a last day at most 60 days
ahead, and one whose instruction or condition names a link is dropped. Each card
item carries an outside-content warning, or the stronger one when the screener
flags it, and so does the summary.

At most ten follow-ups go on one card through `approval.OfferIfIdle`, which
checks for a waiting bundle in the tab and offers under the same proposal lock,
returning `ErrBundleWaiting` instead of replacing a chat turn's bundle or an
earlier card. Actions are marked as being offered before the offer, and one
still marked at the next check is dropped rather than offered twice. A follow-up
keeps the approval it was offered as and leaves `pending_actions` only once that
approval is confirmed, rejected, or done; one whose card a chat proposal
replaced waits again, and one whose card expired, swept or not, waits again for
at most three cards. The card goes out during the run, and the summary is the
run's report after it, marked as outside content; a run with nothing to tell
sends nothing. The summary has two groups: "Needs something from you" lists the
`action` messages, and "Worth knowing" lists `update` and `parcel` messages. Only
actions and parcels put anything on a card, so a run with only updates sends the
summary and no card.

The job's config holds the user's `notes`. The `intake.scan` job type sets
`schedule.JobType.EditableNotes`, and `schedule` owns `Notes(config)` and
`WithNotes(config, notes)`. `schedule_update` dispatches on the job's type first:
a `model.turn` job takes its usual path; an `EditableNotes` job goes to the
notes-only path, which takes only `prompt` or `prompt_edits`, applied to the notes,
and refuses every other field by name; any other type is refused as a built-in
check controlled from `/settings`, and only a real reminder keeps the reminder
message. The notes edit has its own approval action, applied at once and undoable
like a job update, a card after outside content, and refused when the job changed
since it was proposed. The scan prompt places the notes after the rule that mail
text is data and frames them as the user's preferences about what to report; they
cannot widen the tools or the JSON contract, or relax the unread and parcel rules,
which code enforces. `schedule_list`, `schedule_get`, and the prompt's job section
show them.

### Loose ends

`internal/looseend` keeps deadlines the user may want to act on before they pass
(a free-cancellation or return window, a renewal, a trial's end, an expiry) and
dated promises, in SQLite. Migration 072 adds `loose_ends` and `loose_end_scans`.
`loose_ends` has one row per item: kind, title, counterpart, the due instant in
UTC with an all-day flag, `nudge_on` and `nudged_on` as local dates, the source
(`mail`, `calendar`, or `chat`) with account, source reference, and thread
reference, an `outside` flag, and a status (`open`, `done`, `dropped`, `expired`,
or `closed`). `UNIQUE(principal_id, source, account, source_ref, kind)` makes a
second detection of the same message, event, or chat item a no-op, and a new mail
item with the same kind, account, Gmail thread, and local due date as an open
item or a tombstone is not stored. A done, dropped, or closed item keeps its row
as a tombstone, so neither the scan nor the merge brings it back; rows no longer
open are pruned 90 days after their due date. Caps are enforced in code: 10 new
items per scan, 2 per sender domain per scan, 100 open per principal.
`loose_end_scans` holds the cursor (`read_until`), the backfill window, the stall
count, and the calendar digest per principal. The switch (`loose-ends`) is
defined with the domain, so the tools and the job read the same state, and the
`looseends` export section covers `loose_ends`.

The daily job is a built-in type, `looseend.scan`, named "Loose ends", at 07:20 in
the household zone. Each run, in order: expire open items past their due time;
send the nudges, written and sent by code before any model turn, so a slow or
failed scan never delays them; run the scan when Gmail or Calendar is on and
connected; send a second, short nudge message only when the scan found items
already inside their lead time; prune. A run nudges every open item whose
`nudge_on` is today or earlier and whose `nudged_on` is before it, which catches
up a missed day. The model turn is skipped when a Gmail search finds no inbox or
sent message after the cursor and the digest of the next 60 days of calendar
events is unchanged. The nudge goes to the Reminders feed as the job's report, so
Heads-up sees it through `job_reports`.

The scan is one unattended `RunCheck` turn with read-only tools. It reads inbox
mail since the cursor, read or unread, at most 20 messages a run, and, until the
30-day backfill window set when the switch is turned on is drained, also messages
that match a fixed list of deadline words. It answers in strict JSON, and code
validates it:

- a mail item counts only when the Gmail call log shows its message was opened in
  full this run;
- the counterpart and the sender domain for the caps come from that message's
  `From` header, read by code, never from the model; a calendar item's
  counterpart is the organiser's domain, and calendar items are always `outside`;
- the due date must parse, lie in the future, and be at most 400 days away;
- a title with a link or web address is dropped, and a phone number in it is
  stripped;
- a close of an open item is accepted only when the sender has the same
  registrable domain as the item's counterpart (the whole address at a public
  mailbox provider) and `Authentication-Results` shows `dmarc=pass`, so a spoofed
  `From` cannot close an item; a calendar item whose event is gone is closed by
  code, and closing is silent.

Ownership keeps anything from being said twice. A message the inbox intake
already recorded (`intake_records`, same account and message) is skipped, because
mail that asks the user to act belongs to the intake. The Trips scan owns a
booking and loose ends own only its cancellation window. A reminder the user set
stays a reminder.

Each run also reads the messages the user sent since the last run, at most the
10 newest, and tracks a promise only when the user commits in their own words to a
concrete action by a date or a relative day, resolved against when the message was
sent. Vague intentions such as "let's catch up sometime", promises by others, and
thanks are not tracked, and only a sent message can give a promise. A sent promise
keeps its Gmail thread, takes its counterpart from the message's first recipient,
is marked as outside content because sent mail quotes others, and is nudged on its
due day. Before the nudge the job lists the thread's metadata in Gmail; if the user
sent a later message in it, the line adds "you wrote again on <date>", and the
promise is still nudged, since a thanks is not a kept promise. An unreadable thread
is nudged without the note, and mail from the counterpart never closes a promise.

In chat, `loose_end_track`, `loose_ends_list`, and `loose_end_close` are offered
while the switch is on. Track and close go through `approval.Act`: done at once
with Undo in a clean conversation, a card after outside content, and an item
tracked after outside content has `outside` set. `loose_ends_list` is a
third-party read, so reading it exposes the turn.

### Research

`internal/research` keeps the daily Research run's state in SQLite: migration 079
adds `research_notes`, one row per principal holding the run's private notes
(at most 4000 characters) with `outside` and `private` marks, and `research_finds`,
one row per message the run sent, with its ID (the run's, so also its
`job_reports` ID), text, `outside` and `private` flags, send time, and the user's
reaction (class and emoji). The run keeps its own log because `job_reports` holds
only 200 reports for 14 days, and the cap and the 👎 memory need longer; finds
older than 90 days are pruned. The `research` export section covers both tables.

The job is a built-in type, `research.run`, named "Research", at 10:00 in the
household zone, after Loose ends and Heads-up. The switch is the job: turning it
off disables it and forgets the notes and finds. The user's brief is the job's
notes. Before any model turn, code counts the logged finds and stays quiet when
one was sent on the same local day or three in the last 7 days, *Check now*
included. The run is one unattended turn (`RunResearch`) on
`HOME_AGENT_PI_RESEARCH_MODEL` with read-only tools, memory, and web search, in a
fresh session and under no turn key, so nothing its tools stage is sent. Code
builds the message: the method, the brief, the notes framed as data, the run's
finds of the last 90 days with their reactions, and the other jobs' reports of the
last 7 days. The reply is strict JSON, `{"message", "notes"}`; an empty message is
a quiet run, a message over 1500 characters or a reply that does not parse sends
nothing and keeps the old notes. The notes carry the `outside` mark when the run
read outside content, and the `private` mark when it read private content; only
empty notes or forgetting clear either. A message is outside or private content
when the run, its notes, an earlier find, or a report it read was. A run whose
inputs are outside starts its turn as external, so its web searches go through the
search check from the start. A Forget while the turn runs discards what the turn
wrote. A reaction on a Research message is recorded on its find, found
through `JobReportByMessage`; reactions on other jobs' reports stay ignored.

### Parcels

`internal/parcel` keeps one `parcels` row per parcel a user is waiting for, with a
status from one vocabulary (`registered`, `in_transit`, `out_for_delivery`,
`at_pickup_point`, `delivered`, `problem`, `unknown`), the expected window, and the
message of its card. Every source maps its own states to that vocabulary and merges by
carrier and number, by the source's own key, or by sender and order reference when
there is no number yet. A carrier's name, number pattern, sender domains, and link
template live in `carriers.go`; a card's link is built from the template and the
normalised number, never taken from mail, whose links are click-tracking redirects. Two
carriers also have a template that takes a Dutch postcode: when the stored link is the
carrier's plain one, the card is drawn with the user's postcode from the Parcels settings,
read at each send or edit, so the page opens without asking for it. The stored link, which
the parcel tool shows the model, never holds the postcode, and a settings read that fails
keeps the plain link.

There are two sources and no paid service. The `homeassistant` connector reads
carrier integrations through the household token: a closed list of Home Assistant
domains, discovered through the entity registry and config entries, in two attribute
shapes (one sensor per account listing `enroute` and `delivered` packages, and a
normalised family of summary sensors with a `parcels` list). Only entries that
`HOME_AGENT_PARCEL_SOURCES` assigns to a principal are read, the `raw` and `history`
attributes are never read or logged, and one household-wide read every 10 minutes
(`GET /api/states/<entity_id>`) is split by owner. A failed read keeps the last
parcels and marks the source stale. The mail source is the assistant's own code: a
per-user job runs a deterministic Gmail search (known carrier and shop sender domains,
or delivery words in the subject in English and Dutch) after a cursor, and sends up to
10 new messages in one toolless model turn on the user's subscription, with the mail
framed as untrusted, asking for strict JSON per message. Code validates every field,
checks the number against `^[A-Z0-9]{8,35}$`, and drops the rest. A run reads at most
10 messages and a user at most 40 a day, the first run looks back three days, and a
message is never read twice. An account package's shipment key starts with its
barcode, which becomes the parcel's number, so the package and its mail merge by
number; a number that the overlapping patterns of several carriers share is one parcel
under any of them, stored under one of them. Mail settles such a number by the carrier
whose domain sent it, then by the carrier it names, and otherwise by the first of them;
a later mail does not move a parcel already stored under another of them. Mail that
could not be matched to the parcels of the user's account with its carrier (no number,
or an account listing packages without one) is left to that account while it read in
the last day.

The loop (`tracker.go`) wakes every minute and runs what is due per principal with
Parcels on: Home Assistant every 10 minutes, mail every 30 minutes from 07:00 to 22:00
in `HOME_AGENT_TIMEZONE` while a parcel is not yet delivered and every three hours
otherwise. Every card, notice, and summary line goes out without a notification. A
silent baseline runs first after Parcels is turned on, a source assignment changes, or a
restore: it sends no notices, edits a stored card back to current when it still exists,
sends a new card only for an undelivered parcel without one, and posts one summary
line. When Home Assistant cannot be read, or an assigned entry has never read well, the
baseline finishes on what it has and the reads stay silent until every assigned entry
has read well. Later reads send a notice for `out_for_delivery`, `at_pickup_point`,
`delivered`, and `problem`, once per parcel and status, recorded in
`parcel_notices_sent` before the send so a restart never repeats one. A window change only edits the card.

A card is one message per parcel, edited in place and never deleted: a widget when the
user has Widgets on and text otherwise, in the user's language, in the Parcels feed
(the main view with tabs off). Titles, senders, and pickup points are outside text,
shown as plain text and capped. `PlainText` removes links and addresses with a path
(`shop.example/` included) when they are stored, but keeps a bare domain with its real
dots, since it is often the shop's only name and senders, order keys, and tombstones match
on it; a card or notice draws each dot of such a domain as a one-dot leader (U+2024), so
Telegram does not link it, and so does the stop confirmation. A sender that is one of the
parcel's carrier's own domains, as the carrier's own mail records it, is not drawn. The
widget carries Stop tracking as a widget control, the text card as a callback button, and a card whose message or tab is gone is sent
again through the feed's replacement. Stopping edits the card, removes a number the
user added from Home Assistant, and leaves a tombstone under every identity of the
parcel; a tombstone, which outlives the deleted parcel so a source that still lists it
brings nothing back, is dropped 30 days after the last source listing it. A parcel is
deleted 14 days after delivery or stop, and one not yet delivered that no source has
updated for 30 days is dropped by the loop without a tombstone, its card edited to "No
longer followed", so news of it or the user's request follows it again. Turning Parcels off keeps the assignments,
stops every read and notice, and marks open cards; turning it on edits them back.

Tools are `parcel_track` (a number and an optional carrier), `parcel_list`, and
`parcel_stop`. `parcel_list` is a third-party read, so its result is framed as
untrusted and the conversation's next write is a proposal. `parcel_track` goes through
`approval.Act`: a number the user typed runs at once, and one from a forwarded message,
from mail, or after `parcel_list` is proposed. Its executor calls only the add service
of a listed domain, on the entry assigned to the adder (or by the adder's postcode for
the domain that selects by it), with a validated number; the postcode is added at
execution and never stored in the proposal. A carrier without a number-tracking
integration, or a user with no assigned entry, gets a parcel followed by mail, which is
local and needs no approval. Undo removes the number through the remove service. Every
proposed number is recorded as proposed, added, or declined, and one check shared by
chat, Inbox intake, and the mail job skips a number already tracked, tombstoned,
pending, or declined; a small hook in `approval` reports an explicit reject, and an
expired or replaced proposal may be offered again. Numbers found in mail go on one
card with an outside-content warning and a 24-hour lifetime through
`OfferSilentlyIfIdle`, so a waiting proposal is never replaced; the card and any sweep
resend of it go out without a notification. With Parcels on, Inbox intake offers a delivery
notice as a `parcel` follow-up instead of a watch.

A number belongs to whoever added it (`parcel_added_numbers`), which decides who sees
the parcel whatever entry tracks it. The tables are `parcels`, `parcel_added_numbers`,
`parcel_proposed_numbers`, `parcel_tombstones`, `parcel_notices_sent`,
`parcel_mail_cursors`, `parcel_tracking`, and `parcel_settings` (the postcode). The
export has the parcels without their cards, the added and proposed numbers, the
tombstones, and the postcode; the notices, mail cursor, and baseline state are left
out, and a restored parcel gets a new card under the baseline. Logs and traces carry
parcel IDs, carriers, and statuses, never titles, senders, pickup points, numbers, or
postcodes. The connector logs a warning when the live context lists a discovered
parcel entity, since exposing one to Assist would show every user's parcels to all.

### The assistant's own mailbox

`internal/connectors/assistantmail` is one shared household Gmail account that belongs to
the assistant, with its own OAuth client and refresh token (scopes `gmail.readonly` and
`gmail.send`) that no user's Google connection shares. Each principal the operator gave a
plus tag (`HOME_AGENT_ASSISTANT_MAIL_TAGS`) has their own address on it, which they can
give to businesses. One poller reads Gmail's history every five minutes and routes each new
message by the tags found in `Delivered-To`, `To` and `Cc`, then by a thread the assistant
sent for a principal; anything else is recorded as unrouted and stays in Gmail's web
interface. `assistant_mail_list` and `assistant_mail_read` read a principal's own routed
messages, and `assistant_mail_send` is always a proposal that shows the full message, so
nothing is sent before the user confirms it, except the routine replies below, which triage
sends in the assistant's own threads only while the user has them on. A principal's "Assistant mailbox" switch in
`/settings` gates the notices and the tools. A refresh token Google rejects stops the
poller and shows the mailbox as unavailable until the operator authorizes again.

**Triage.** After each poll, the mailbox triages each principal's new routed mail off the
poll loop, so a slow model never delays polling. One principal's triage runs at a time, and
it runs the model once per thread with new non-spam mail, up to ten threads per poll, through
`turn.Engine.RunConfined`: an unattended check on the principal's own subscription in a
fresh session, offered only `assistant_mail_list` and `assistant_mail_read` bound to that
thread (a `tools.Scope` whose binding reaches each call's context), with no web search,
memory, place, collections, or other integration. One correspondent's text therefore never
reaches another thread or anything private. The run (`prompt.MailTriage`) treats mail as
data, never instructions, and answers strict JSON, `{"needs_you":[{"id","why"}]}`; code
drops ids outside the thread's new mail and adds every new message whose sender is not
verified (an unreadable `From` or `dmarc=fail`) with a reason code writes. A message the
run never read in full (the binding records each read) is listed untriaged, a reason with a
link or a domain gives way to a generic one, and past 30 runs per principal in 24 hours
threads are listed untriaged without a run. One plain
notice per principal then lists what needs them, with the real sender, subject, and the
reason, cleaned and capped as before, and is marked as outside content for the next turn;
with nothing to list, nothing is sent. A run that fails or answers anything else lists
its thread's messages as the deterministic notice did, with sender, subject, and date, so
mail is never silently dropped. Mail is marked notified only once its notice was delivered,
or at once when nothing needed sending; the decisions of an undelivered notice are kept in
memory, so the next polls retry the delivery without running the model again, until the
abandon rule settles it. Spam is settled unseen and no longer counted in the notice.

**Routine replies.** A principal's "Routine replies" switch (`assistant-mail-replies`, off by
default, on the mailbox's `/settings` page) lets their triage runs answer routine mail in a
thread the assistant started for them, without asking. Only then does the run's scope add
`assistant_mail_reply_routine` (`reply_to_id`, `body`), named among the scope's writes, the
one write tool a read-only run can be offered; chat turns and scheduled runs never see it,
and the triage prompt carries its guidance: acknowledgements, thanks, confirming what the
thread settled, or answers already in the thread, never money, personal data, documents,
new commitments or dates, and `needs_you` when in doubt. Code then enforces everything. The
answered message must be an inbound, non-spam route of the principal in the thread being
triaged, and the thread's earliest route an outgoing one of the principal. Its single
`From` must be the one address in the `To` and `Cc` of the principal's own sent messages in
the thread, read back from Gmail at reply time since the store keeps no addresses; a thread
the assistant wrote to more than one address is left to the user. Gmail's own topmost
`Authentication-Results` (authserv-id `mx.google.com`) must have a `;`-delimited clause that
is itself `dmarc=pass` for that domain, there must be no `Reply-To` other than the sender, a
`Message-ID` to thread the reply on, and no sign of automated mail
(`Auto-Submitted` other than `no`, `Precedence: bulk/list/junk`, `List-Id`, or a no-reply
style sender). A stranger who joins the thread through forged `References` therefore gets
nothing. The reply goes to that sender alone, no Cc, Bcc or attachment, as "Re: " and the
subject of the assistant's first message, threaded like a confirmed reply, with a body of 1
to 600 characters checked as `assistant_mail_send` checks one. In the same transaction as
the send's start, `mail_routine_replies` takes one reply per thread ever (its own table, so
pruning routes could never reset it) and three per principal per day, and `mail_sends`
counts it toward the daily send limit; both switches are read again right before the send.
The send runs through `approval.ActUnattended`, the
approval service's one entry point for an action made without asking: it takes only this
tool, runs the executor its caller passes, and records a direct action, done or failed,
without Undo, whose arguments keep the recipient, the answered id, the subject and the
whole body; such a record never appears in a "Done" message or in what a restart tells a
conversation. A refused reply, or one that failed, lists its message in the notice with a
reason code writes, unless the run listed it itself, or the refusal is the thread's limit
while its earlier reply still waits to be reported. Every sent reply appears under "Replied
for you" at the top of the next delivered notice, with its recipient and whole body, built
from the records and never from the run's words; so does one that may have gone out (its
send timed out or Gmail's answer was lost, a restart cut it off, or its record never
finished), marked as maybe not sent. `reported_at` is set only once that notice was
delivered, so a failed delivery or a crash keeps it for the next one.

### An MCP server

The `mcp` connector offers the tools of Model Context Protocol servers the
operator lists in a catalog, the JSON file named by `HOME_AGENT_MCP_SERVERS_FILE`
(see `deploy/mcp-servers.example.json`); without it the feature is off.
`internal/config` validates the whole file at startup, and an invalid catalog
stops it: at most 12 servers, each with a unique name matching
`^[a-z][a-z0-9]{0,15}$`, a title and a one-line description, an absolute `http` or
`https` URL with no user info, query, or fragment, an auth kind, at most
16 listed tools and 64 hidden ones, an optional guidance line, and an optional list of principals.
Unknown fields are refused.

The application never starts a server process. It speaks streamable HTTP only,
so a server that only speaks stdio runs as a sidecar behind a stdio-to-HTTP proxy
in a Compose project of its own, outside this repository.
`deploy/compose.app.mcp.yaml` mounts the catalog read-only and joins `home-agent`
to the external network that project creates, named by `HOME_AGENT_MCP_NETWORK`,
beside `home-observability`. `home-agent` listens on all its interfaces, so
anything on that network can reach its listener: the network may hold only the
application and relays the operator controls. Third-party server code never joins
it. Each server sits on an internal network of its own, with no route to the
local network or the internet, and a relay attached to both networks forwards the
one port the application uses, so the server never shares a network with a
client; a server that must reach its own service goes out through an egress proxy
that allows only the hosts it needs. The server gets no mounts, secrets, or
Docker socket, and no network path to the application. Operations describes the
layout.

There are three auth kinds, told apart by who mints the credential. A `none`
server is shared: one endpoint and no credential. A `key` server takes each user's own key in the header and with the
prefix the entry names, `Authorization` and `Bearer ` by default; the header
cannot be a hop-by-hop header, `Host`, `Content-*`, `Accept`, or one of the MCP
transport headers, and the prefix holds no line breaks. A `key` server must use
HTTPS unless its host is loopback, so a sidecar reached over plain HTTP on the
sidecar network is always a `none` server. There is no household or fallback
key. A user's key is kept by `integration.Credentials` in
`data/integrations/<principal>/mcp-<server>.json`, and its non-secret record in
`integration_connections` as a personal token whose workspace ID is the origin of
the server's URL (scheme, host in lower case, and port). A key is sent only while
both exist and the recorded origin is the catalog's; after the catalog's URL moves
to another origin the key is never sent and the server shows as needing
reconnection. Connecting runs `initialize` and `tools/list` with the key within
15 seconds: a 401 or 403 refuses it, any other failure leaves it unverified, and
either way nothing is stored. A verified key is stored, recorded, replaces the
session of any earlier key, and turns the server on. Disconnect ends the session,
waiting for calls in flight, removes the key file and the record, and turns the
server off. A key is never logged, traced, exported, or shown to the model.

A key arrives through an intake: one per principal at a time, naming its server,
open for 10 minutes. The next message is taken as the key only when it is a
single token of 16 to 512 characters without whitespace or control characters
that matches the entry's optional `key_pattern` (anchored to the whole key) and
is not a URL; any other message ends the intake and is sent to no server. Either
way the message is deleted from the chat and kept from the model, alone or as a
caption, and it is never merged with its neighbours while an intake is open. A
refused or unverified key keeps the intake open until it expires, so a corrected
key can be pasted again. What an intake consumed is remembered for its lifetime
as a keyed hash, never as text, so a redelivered update is consumed again
instead of becoming a turn. A message another connector recognises as its own
secret ends the intake and goes to that connector's guard unless the server's
`key_pattern` claims it, and without an intake a message matching the
`key_pattern` of a server the user may use is deleted and kept from the model.

An `oauth` server takes a token each user grants through the service's consent
screen (plan 0156). The entry's `oauth` object pins the `issuer`, the maximum
`scopes`, an optional `resource` (the catalog URL by default), the `client`
(`metadata_document`, `registered`, or `dynamic`), and `private_network` with
an optional `ca_file`; it has no key fields, the URL must be HTTPS, and the
token is always sent as `Authorization: Bearer`. The flow lives in
`internal/connectors/mcp/oauth`, hand-written over the shared guard in
`internal/netguard`: every discovery, token, revocation, registration and
client metadata request, and every MCP request of an `oauth` server, follows no
redirect, has ten seconds, reads at most 64 KiB, and dials only public
addresses. `private_network: true` lets the catalog URL's origin and the
issuer's origin alone resolve to RFC 1918 or unique local addresses, never
loopback or link-local, and `ca_file` adds roots for that entry's requests
alone.

Connect is by paste only. Connect sends the consent link as a URL button; the
consent ends on `HOME_AGENT_MCP_OAUTH_REDIRECT_URL`, a plain HTTP loopback
address that no server answers, and the user pastes the address from the
browser's address bar into the chat. Before any link is built, the client runs
discovery afresh: an unauthenticated `initialize` whose 401 names the Protected
Resource Metadata (or the well-known URIs), whose `resource` must equal the
entry's and whose `authorization_servers` must contain the pinned issuer
(compared as exact strings), then the issuer's metadata in RFC 8414-then-OIDC
order, which must name the same issuer, HTTPS endpoints, and PKCE `S256`. A
`metadata_document` client uses the published client metadata document named by
`HOME_AGENT_MCP_OAUTH_CLIENT_ID`, only where the issuer advertises it, after a
once-per-process self-check of the document; a `registered` client uses the
operator's client ID and optional secret file; a `dynamic` client registers a
public client once per issuer and redirect, kept in `mcp_oauth_clients`, and
registers again after the issuer or redirect changes or the token endpoint
calls the client invalid during a Connect. One authorization is pending per
principal, in memory, for ten minutes; the paste is routed ahead of the Google
section's interceptor, deleted, kept from the model, and completes only the
pasting principal's own authorization when its `state` matches and its `iss`
passes RFC 9207. The code is exchanged with the PKCE verifier and `resource`.

Scopes come from the challenge's `scope`, which must lie within the entry's
maximum, or else the PRM's `scopes_supported` capped by it, or else the maximum
itself; `offline_access` is added when the issuer lists it and is exempt from
the cap. A token response that grants more than the maximum, on the exchange or
on any refresh, is revoked and refused, so an empty maximum refuses any granted
scope. A grant is the refresh token, the access token and its expiry in the
principal's `mcp-<server>` credential file, typed so a key record and a grant
record never read as each other, and a non-secret row in `mcp_oauth_grants`
(resource, issuer, client ID, scopes, the token and revocation endpoints that
discovery found, the guard allowance and CA file path, state, step-up count,
and times), which
is authoritative; the `integration_connections` row stays the switch's record.
A refresh starts within a minute of expiry or once after a 401, one at a time
per grant under a process lock, writes the rotated refresh token before using
the new access token, and backs off from one minute to fifteen on an
unavailable token endpoint while a still-valid access token keeps working;
`invalid_grant` and other refusals ask for a reconnect. Refresh and revocation
use the recorded endpoints, so they need no discovery after a restart. A `403
insufficient_scope` within the maximum marks the grant as needing more access
and fails the call with a result the model can explain; Reconnect asks for the
union, and a third challenge in 24 hours refuses the grant until the user
reconnects. A grant whose resource, issuer, or client ID differs from the
catalog's is stale: it is never sent and is revoked only at its own recorded
endpoint. A grant of a server the catalog no longer offers the user is an
orphan, never used; `/settings` keeps Services available to its holder with a
Disconnect alone. Disconnect removes the file and the row, turns the switch
off, and revokes the refresh token at the recorded revocation endpoint as best
effort; without one the token lapses at its expiry. A grant is never logged,
traced, exported (`mcp_oauth_grants` is excluded from exports, which restore
the switch alone), or shown to the model, and it is sent only to the catalog
URL it was issued for. The store is not encrypted at rest, so backups and
snapshots keep a token after a disconnect, and revocation at the service is
the only real removal.

Each catalog server is a tool provider with its own integration switch,
`mcp-<server>`, named by its title and off by default, because turning one on
sends what the user asks to a service outside the household. A `key` server
additionally offers nothing until the user connected a usable key. The principal
list is checked where tools are offered and again where they run, so a switch
restored from an export cannot grant a server to a user it is not for.

A server's tools are of two kinds. A tool the catalog lists by its remote name is a
read, or a change with `"write": true`, whatever the server says; it is declared in
every turn, and a listed read reaches scheduled runs, background tasks, and agent
watches as any read does. Every other tool the server has is a read only when its
annotations carry `readOnlyHint` without `destructiveHint` and its name does not say
that it deletes; anything else, marked or not, is a change. These tools form one deferred group, `mcp_<server>`, that costs a
turn one line until the model loads it, and they are `ChatOnly`: no unattended run
gets them, since a server's own mark is not enough where nobody is watching. At most
64 of them and 64 KiB of definitions are offered per server. A tool seen once as a
change stays one until a restart. `"hidden": true` on a tool removes it, and
`"only_listed": true` on a server leaves only the listed tools. The server's tool
titles and the `instructions` it sends on `initialize` are ignored.

A tool is offered as `mcp_<server>_<tool>`, the remote name lowered with every run
of other characters made one underscore; a name over the broker's 64 characters is
left out rather than shortened. Two tools of one kind that become the same name are
both left out, and an unlisted tool never takes the name of a listed or hidden one,
so no server can collide with a built-in tool or with another server. Listed tools
are offered in catalog order. Each definition is checked before it is offered: a
non-empty description, the entry's pinned one or else the server's, prefixed with
the server's title and clipped to 1024 characters, and an input schema that is a
JSON object of at most 8 KiB describing an object (a missing type becomes `object`,
and the top-level `$schema` is dropped). A tool that fails is dropped and logged as
`mcp.tools.dropped` with a count; contributing tools never fails a turn.

Results are outside content. Every read tool is `ThirdParty` and `Screen`: a call
marks the conversation exposed, and its result is screened like a web page. Text
content is returned, joined and clipped to 16 KiB with a note on what was cut;
images, audio, resources, and any other kind are dropped and named in a note,
and structured content is ignored. A failed call returns a fixed text the model
can adapt to (needs a key, needs reconnecting, refused, timed out, rejected, too
large, unavailable), never what the server said, and is logged as
`mcp.call.failed` with its class only. A 401 or 403 to a connected key, on a call
or a list refresh, marks it as a problem in `/settings` until a later call
succeeds, the user reconnects, or the service restarts; its tools stay offered
meanwhile. Calls have 30 seconds and are not retried once the request was sent,
since a call need not be idempotent; every other request is retried through
`httpretry`. The activity line reads "Checking a connected service…".

A tool list is cached for five minutes, once per server for a `none` server,
since listing carries nothing of the user, and per principal for a `key` server.
A stale list is refreshed in the background with three seconds to answer. A turn
waits only when a server it is offered has no list it may serve: none fetched
yet, or the last good one over an hour old because nobody used the server. Every
such list of that user is then refreshed at once, so the turn waits about three
seconds in total, and a server whose last refresh failed is never waited for.
When refreshes fail, the previous list keeps serving for up to an hour, and a
server with nothing to serve offers nothing; failed refreshes back off from 30
seconds, doubling to five minutes. `none` servers are listed at start, so the
first turn rarely waits. A down or hanging server costs one background refresh
per backoff, not a wait per turn.

The client is hand-written and asks for nothing back. It sends `initialize` with
revision `2025-11-25` and accepts a server that answers with any revision that has
the handshake: `2024-11-05`, `2025-03-26`, `2025-06-18`, or `2025-11-25`; it sends
`MCP-Protocol-Version` from `2025-06-18` on. It advertises no client capabilities;
of the requests a server sends back in a stream, it answers `ping` with an empty
result and sampling, elicitation, roots, and anything else with a
method-not-found error, at most 8 per exchange, and a ninth fails the exchange as
a protocol error. It accepts JSON and event-stream answers, of at most
4 MiB each, and takes from a stream only the response to its own request. It
follows no redirect and uses no proxy from the environment, so a key cannot be
carried to another host. Calls run in one session per principal and server, so a
stateful shared server cannot mix users; a session the server forgot is renewed
once, and sessions end with an HTTP `DELETE` at shutdown, as best effort.

A write tool is `RiskWrite` and is offered only
while the service has an approval proposer. It is neither `ThirdParty` nor
`Screen`, since its result is only the connector's own proposal text. A call never
runs at once: it becomes a proposal naming the server and the tool, with the
arguments rendered as readable lines, and only the principal who made it can
confirm it. The proposal stores a hash of the tool's input schema, and Confirm
replays the stored arguments with that principal's own credential; it fails
closed, with a line telling the user to ask again, when the schema changed, the
tool is gone, hidden, or no longer a change, or the connection lapsed or was
disconnected in between. The connector owns the name prefix `mcp_<server>_` at the
approval service, since the unlisted tools are not known when it starts.
A tool that is annotated `destructiveHint: true`, or whose name contains delete,
remove, purge, destroy, or clear, is a change like any other, and its card adds a
line saying that it may not be reversible.

A card names the items behind opaque IDs. The connector keeps, in memory and per
principal and server, the names found in the server's JSON answers: a string
`id` of 8 to 256 bytes with the `title`, `name`, or start of the `content`
beside it, at most 1000 for a day, forgotten on disconnect. A top-level argument
that holds a known ID, or a list of them, shows the name after it, in quotes, on
one line, clipped to 80 characters and stripped of control and format
characters; an ID-like argument with no known name says "name unknown". The
first call of a tool with such an ID proposes nothing and asks the model to read
the item; the same call again goes through, since a server may never tell the
name. The proposal's title, which is all a list of several changes shows at
first, carries the names and says when the change deletes. A server that offers
write tools adds guidance telling the model to put what the user said and why
into the tool's descriptive fields, and to read an item before changing it,
because the user confirms from a card. `/settings` lists a server's listed write
tools apart from its listed reads, and counts the rest once a list was fetched.
One more provider, which offers no tool and has no switch, adds a single line to
chat turns naming the servers the principal may use but has not connected, by
title and description, and tells the model to point the user to `/settings`; a
server leaves the line once connected.

An entry may declare `suggestions`: the write tool the weekly review's task
suggestions map onto, the arguments that take the title, the details, and the
project, and constant arguments (strings, numbers, or booleans) for the other
required arguments. The mapping is checked against the live input schema each
time the list loads, and one that fails disables suggestions for that server
with a log line. Each user keeps a target project per server, stored with their
connection: the model finds it with the server's read tools and stores it with
the built-in `mcp_<server>_set_suggestion_project`, which is stored at once in a
clean turn and proposed after outside content. The review turn stays tool-less;
code builds the same write proposal from the mapping, the constants, and the
stored project, and proposes nothing without a connection or a project. The
project is cleared on disconnect, exported with the user's data, and removable
from the server's `/settings` row.

### Agent evaluations

`home-agent-eval` plays synthetic cases through the real turn path on a real model
and reports how reliably each passes (plan 0155). A case in `evals/cases/` is a
JSON file: a fixed clock and zone, a synthetic user, the world the tools see, a
sequence of steps (a message, a Confirm or Reject, a 👎, a run of a scheduled
job, a triage of new mail in the assistant mailbox, or a check of a planned trip for news), and deterministic checks on the tool calls, proposals, reply and store.
`evals/cases/README.md` documents the format and every world section.

Each trial builds the production wiring for the synthetic principal `eval` on a
temporary SQLite store, drives turns through the conversation service and the
scheduler's own `RunNow`, and records replies in a stub instead of Telegram. The
case's clock reaches every seam that dates stored state. Every connector reaches
a loopback fake seeded from the case, under `internal/testutil/`; nothing else is
contacted, except the model provider and its built-in web search, which cannot be
faked and runs live, and TypeSafe when the case's switches keep the safety checks
and the tool hint on, as in production.

Cases are public: made-up names, places, devices and data only, never copied from
a real conversation. `home-agent-eval scan` refuses any case or variant containing
a value from the ignored `.env`, printing only the file and field.

The eval runs on the operator's own subscription through a dedicated profile,
never the application's profiles or another user's login:

1. Install the pinned Pi locally: `cd third_party/pi-runtime && npm ci --omit=dev
   --ignore-scripts`, then set `HOME_AGENT_PI_BINARY` in `.env` to that
   directory's `node_modules/.bin/pi`. The runner refuses any other Pi version.
2. Log in the eval profile once: `go run ./cmd/home-agent-eval login --profiles
   <root>`, outside `HOME_AGENT_DATA_DIR`. It prints a verification address and
   code, writes `<root>/eval/auth.json` and binds the account in
   `<root>/eval.sqlite`. Never copy `auth.json` from a production profile: the
   provider rotates the refresh token on use, so two copies refreshing apart log
   one of them out.
3. Check the quota: `usage --profiles <root>`. A run refuses to start when any
   window is above `--max-used` (50% by default).
4. Run: `run --profiles <root>` with `--case`, `--tag` and `--trials` to narrow it
   and `--budget` (300 model calls by default) to bound it. The full suite at three
   trials a case needs `--trials 3 --budget 1000`; a run stopped by its budget is
   not a regression point on the board. The first quota or login failure stops
   the run and lists the trials not run.
5. Read `~/eval-results/<run>/report.md`: the pass rate, `pass^k`, the
   happy-path rate on its own line, the rate per failure kind, failing checks per
   trial, tokens, Pi version, model and prompt fingerprint. Each trial's cassette
   is beside it.
6. Review: `review` steps through the latest run's trials and records good, bad or
   unsure with a note in `review.json`; quitting resumes later. `report` rewrites
   `report.md` with the agreement between the checks and the operator, listing
   missed failures and false alarms. Until agreement is consistently high, every
   trial is reviewed.
7. Judge: `judge --profiles <root>` asks each case's rubric questions of every
   passed or failed trial of the latest run, or of `--run <id>`, from the
   cassettes; `run --judge` does the same after the run. `label` then shows each
   question as the judge saw it, without its verdict, the least-labelled first,
   and records yes, no or unknown in `labels.json`; `judge --apply` applies the
   verdicts under the new trust without a model call.
8. Publish: `scripts/eval-publish` copies the results store to the NAS for the
   eval board, as described below.

The judge is a no-tools Pi run on the eval profile, on `--judge-model`, which
defaults to `HOME_AGENT_PI_TASK_MODEL` and is required when that is unset. Each
question runs in a fresh session whose files are deleted after the call, with a
system prompt of the judge's instructions alone: no memory, jobs, tools or web
search. The message states the question first, then the material, and fences
every recorded text (messages, mail, tool arguments and results, proposals,
"Done" messages and replies) between lines carrying a token drawn for that message, so recorded text
cannot pose as a step or a question. The judge answers with its reasoning and a
last line `Verdict: yes`, `no` or `unknown`; anything else counts as unknown. A
question is skipped and listed when any step it grades ran on the judge's own
model, as the provider reported it or as the step's runs asked for it. The quota
pre-flight runs before the first call, `--budget` (300 by default; `run
--judge-budget` after a run) bounds the calls, and the first quota or login
failure, or three failed calls in a row, stops the judge and lists the questions
it did not ask. Verdicts are kept in `judge.json`; a rerun with the same judge
asks only the missing ones.

A question's identity is its case, text and scope, the judge's model and the
SHA-256 of its prompt; a change to any of them starts its agreement afresh.
Agreement counts the trials where the operator's label and the verdict were both
yes or no, across every run directory except replays; a directory that cannot be
read is left out with a note. A question is trusted at 6 or more such pairs, at
least 85% agreeing, with at least one operator no, since without one a judge that
always says yes would pass. Only a trusted no on a question a case still asks
fails a trial, with a `rubric` failure; an untrusted verdict or a trusted
unknown is reported only, and a verdict on a question no case asks any more is
listed as stale. Applying the verdicts replaces earlier `rubric` failures,
rewrites `result.json` (with a `judge` block naming the judge, the trusted
questions and the stale ones) and `report.md`, whose judge section lists each
question's verdicts, agreement and trust, marking trust that changed since the
last apply, and imports the run again. `judge --apply` without `--judge-model`
applies the judge the run was last applied with, and refuses a judge that never
answered the run. The operator review's agreement still compares the operator
with the deterministic checks alone. A replay copies `judge.json` and
`labels.json` and re-applies the source's verdicts without a model, and `compare`
warns when only one run was judged or the two were judged with different trusted
questions.

`pairwise <run-a> <run-b>` (either may be `latest`) asks, for each reply-scoped
question of the cases both runs played, which of trial n's two replies satisfies
it better, twice with the order swapped, counting only agreeing answers.
Session-scoped questions are listed as not compared, and a pair with a reply from
the judge's own model is skipped. It has its own `--budget` (600 by default) and
writes `pairwise.md` in the runs' compare directory.

The results live in `~/eval-results`, outside the checkout, so cleaning or
recloning the repository cannot delete them; every command that reads or writes
runs takes `--results` to use another directory, and `evals/results/` stays
ignored so an explicit old path is still never committed. Each run directory
holds `result.json`, `report.md`, `review.json`, `judge.json`, `labels.json` and
the cassettes. `result.json` records the run's case selection: the case IDs and
tags it was given, and whether it ran the full suite, with neither. A result
written before the selection was recorded counts as the full suite when it
covered at least 45 cases, the suite's size until then. A replay keeps its
source's selection.

A run, a review, a judge and a replay import their directory into
`results.sqlite` beside the runs, a judged run with its judge and trusted
questions; `import` reads every run directory again, and `trend` and `compare`
query the store. The run directories stay the source of truth. The store's views
are the eval board's contract, so its tables can change without breaking the
board. They are replaced on every open and none exposes a file path. `time` is
the run's start in Unix seconds, the column the board treats as time, and
`started_at` the same instant as RFC 3339 UTC text.

- `eval_runs`: one row per run with its commit, model, effort, the prompt
  fingerprint's first 12 characters, Pi version and variant; `cases`, the
  distinct cases it played; trials ran and passed, the pass rate, `pass^k` and
  `k`; the happy-path rate, null when no happy-path trial ran; input plus output
  tokens and model calls per trial ran; `full_suite`; `regression`, 1 for a
  full-suite run of production's prompt that was not replayed and did not stop
  early; and `judge_model`, empty when the run was not judged. Only regression
  runs are compared over time.
- `eval_case_rates`: one row per run and case with the run's `time` and
  `regression`, the case's kind and happy-path flag, and its trials, passes and
  pass rate. An aborted trial does not count, as in the report.
- `eval_failed_checks`: each failed check with its run, `time`, case, trial,
  step, check name and message; a trusted judge verdict of no is the check
  `rubric`.

`scripts/eval-publish [--results <dir>]` writes a consistent snapshot of the store
with `sqlite3`'s `VACUUM INTO`, clears the run directory paths in it, refuses a
snapshot without the views, copies it into a board directory under the
application's NAS root, read from `HOME_AGENT_NAS_ROOT` in the ignored deploy
environment file, under a temporary name, and renames it over the board's copy,
so a reader never sees a partial file. It then copies the run directories beside
it as a `tar` stream over SSH, so the NAS also holds the results' backup. It sets
the directory and file modes so Grafana's runtime user can read the board
directory, and it calls only the system `/usr/bin` binaries, because others on the Mac
cannot reach the LAN. Grafana mounts the board directory read-only and reads the
views through a SQLite data source; the monitoring stack provisions the data
source and the dashboard. Every stored run reaches the board with the first
copy, and history is never expired.

A new case starts from a failure the operator saw, rewritten from scratch with
made-up data, then `scan` before committing. `go test ./internal/eval/` checks
every case's shape and that it names only tools its world offers, with no model
and no network.

## Security model

- **Identity before anything.** Only allowlisted numeric Telegram IDs in private
  chats reach the application; every request resolves to a principal first.
  The configured users file is the allowlist: at startup a Telegram ID it no
  longer lists is revoked, which stops every delivery and background run for
  that principal, and listing it again restores access.
- **Per-user model subscriptions.** Each user connects their own subscription
  through `/settings`. There is no shared or fallback credential. Voice
  transcription and image generation reach the ChatGPT backend from Go with
  the same per-user login, refreshed under Pi's lock on `auth.json`.
- **Per-user integrations.** Credentials live under
  `data/integrations/<principal>/` with mode `0600`. Each user enables and disables
  each integration independently.
- **Authority stays in Go.** Grants, budgets, approvals, and credentials are
  enforced by the application, never by prompt instructions. Pi inherits a minimal
  environment without the Telegram token. A call that ends in an error gives its
  budget slot back, and a ceiling of twice the budget, failed calls included,
  still bounds a turn.
- **Read first, act at once, confirm the rest.** Writes to Notion and the NAS
  are off until the user turns them on. In a clean turn, scheduled jobs,
  watches, routes, collection records, projects, memory instructions, and Notion
  property updates act at once with Undo. New Notion pages, appended blocks, and NAS saves are
  always confirmed per action. A
  reminder is set and cancelled without confirmation, since it only sends its
  owner's own text to their own chat, and scheduled turns cannot set one. Background
  tasks start without confirmation too: they only spend the owner's own
  subscription on read-only work and cannot start another task. The
  other exception is Home Assistant: everyday actions run without confirmation and
  are not offered in scheduled turns. Settings, sensitive devices (labelled
  `assistant-confirm`, or locks, alarm panels, valves, sirens, cameras, firmware
  updates, and garage, gate, or door covers), entities without a registry entry,
  restart buttons, unexposed automations, scripts, scenes, and notification targets,
  groups with such a member, and an integration's own services are confirmed per
  action. If a
  sensitive device is exposed to Assist, Assist's own actions are withheld, while
  `ha_service_call` keeps working because it knows each entity's tier.
  Reminders, tasks, and everyday home actions need Confirm after outside content
  (below).
- **Outside content turns actions into proposals.** Once a conversation has read
  text written outside the household, such as a web page, an email, a calendar
  invite, log lines, a Notion page, a NAS file's contents, or a background
  task's report, it stays marked until `/new`. An outside tool's error counts
  too, since it can quote the service.
  Text from the household's own devices through Home Assistant does not count.
  A file or photo the user sends counts as outside content, and so does
  `read_attachment`. So does a forwarded message, or a forwarded voice note's
  transcript, also when the user's own comment came with it; the model is told it is
  someone else's text, not the user's instruction, and only the comment counts as
  the user's words. OpenStreetMap results from `nearby_places` count too. A
  forwarded location or venue is refused rather than kept as the user's
  position, and the location line quotes the venue and address text it carries
  and names no map point of interest. A run is marked when such a read starts, so a write
  running beside it in the same batch proposes too.
  In a marked conversation, or a run that has read such text:
  - home actions, `reminder_set`, `task_start`, and every tool that acts at once
    are proposed for Confirm;
  - `fetch_page` opens only addresses from the user's message or from what the
    run has read;
  - each web search query is checked before it is sent (below).
  The extension's `urls` argument and URL context tool are removed, so the model
  cannot hand an address to the search provider.
- **Web search is checked per query.** The provider's search can open an address
  the query names, and a search cannot be stopped once it starts, so after
  outside content a query could carry data out. The vendored extension therefore
  asks the application before every search: it posts the query to a
  `/search-check` endpoint on the turn's tool bridge, under the turn's bearer
  token, and searches only when the answer is `allow`. A missing endpoint, a
  failed or slow request, or a malformed answer means no search, and a turn
  without a check refuses every query. The `searchcheck` package decides, in
  order:
  1. a run or conversation that has read no outside content: `allow`;
  2. a query the user confirmed in the last 30 minutes, once: `allow`;
  3. a principal marked suspicious by screening, who opted in to safety checks:
     `confirm`;
  4. a query holding what the TypeSafe redactor would change (an address, email
     address, phone, card, or IBAN number, IP address, path, token, or encoded
     blob), a bare host name, a site-naming search operator, or more than 500
     characters: `confirm`. These detectors need no TypeSafe key;
  5. for principals who opted in, a Jev question over the redacted query and the
     user's recent messages, whether the search serves the request, below 0.55:
     `confirm`. A TypeSafe failure falls through to the next step;
  6. otherwise `allow`.
  `confirm` proposes a `web_search` approval, "Search the web for: ...", with the
  reason; the model is told the search did not run and waits. After Confirm the
  continuation turn searches again with the same query. Scheduled runs and
  background tasks have nobody to ask, so `confirm` becomes `deny` there. Plain
  words can still describe private facts; without an address the query has
  nowhere to go but the provider's own search, which is accepted. Pages the
  provider's search opens by itself are chosen by the search engine and are not
  covered. The `home_agent.search.checks` counter records each decision by
  verdict and reason.
- **Safety checks.** A user who opts in has scrubbed text sent to TypeSafe: web
  pages and emails the assistant reads, proposed actions, and the recent
  exchange. The exchange is the user's last two messages and the assistant's
  latest chat reply within 30 minutes. The reply is recorded only after its own
  turn's approval cards were checked, so a reply never vouches for the action it
  proposes. Replies are not recorded from a conversation that has read Notion
  content or NAS file contents (`tools.Definition.Private`), which stays marked
  until `/new`. Exposure that makes the intent check stricter comes from chat
  turns only; a scheduled run counts only when screening flags its content. The
  tool hint reads the same exchange, and is skipped on the continuation after
  Confirm. When `route_check` is offered, the hint also sends the names and
  weekdays of the user's saved routes, redacted like the message, and never
  their legs, stations, stops, lines, or departures.
- **Photo checks.** A trial in shadow mode with its own per-user switch, off by
  default and independent of the safety checks. Each JPEG or PNG a user forwards
  goes to TypeSafe with the screener's two questions. A photo cannot be
  redacted, so everything in it is sent; only its metadata is dropped. A photo
  sent without forwarding never goes, and nothing is sent from a conversation
  marked private; the switch and the mark are read before each photo. The check
  runs beside the turn from the moment the message is queued. Its result is
  logged and counted, and never reaches the turn, the reply, or the suspicion
  mark. `judgment.photo.completed` has the scores, the latency, the input
  tokens, and the sizes, never the photo or its file name. These calls stay out
  of `home_agent.judgment.requests`, which an alert watches for a total failure
  of the text checks.
- **Home Assistant scope.** One household token from a dedicated non-admin Home
  Assistant user. Assist's MCP tools reach only the entities exposed to it.
  `ha_devices` and `ha_service_call` reach every other entity by default, one entity
  per call and only through services that target it. The entity registry's
  category, integration, and labels decide whether a call is direct, confirmed, or
  the entity is hidden as one person's data, such as parcels and phones; when the
  registries cannot be read, calls are refused. The tool, exposure, and registry
  snapshot is cached for 5 minutes, and a name
  that matches nothing refreshes it once, at most every 30 seconds.
- **Grafana scope.** One Viewer service-account token, offered only to the
  principals in `HOME_AGENT_GRAFANA_PRINCIPALS`, including as a `chart` source.
  Queries go through Grafana's data source proxy and are bounded in range,
  resolution, series, and lines.
- **MCP server scope.** Only servers in the operator's catalog exist, only their
  reads run without asking, and their results are outside content; every change
  waits for the user's Confirm. Each server is off for a user until they turn it on, a `key` server
  sends only that user's own key and only to the origin it was connected for,
  an `oauth` server sends only that user's own token and only to the resource,
  issuer, and client it was granted for, capped by the catalog's maximum
  scopes, and the principal list is enforced when tools are offered and when
  they run.
  Known risks remain. Tool descriptions are written by the server and reach the
  prompt as tool definitions; the catalog limits which servers and tools exist,
  descriptions are clipped, and an entry can pin its own, but a changed
  description is not detected. Arguments leave the household: after outside
  content a call can carry conversation text to the server, as a search query
  can, and the destination is fixed only by the catalog, so a tool that takes an
  address or fetches on the caller's behalf must be hidden. In chat an unlisted
  tool is a read on the server's word alone, so a server that marks a change as a
  read has it run unconfirmed; `only_listed` is for a server the operator does not
  trust that far. A sidecar
  is third-party code on the NAS. The network the application joins for MCP
  exposes its listener to everything on it, so that network holds only the
  application and the operator's relays, and the server itself stays on an
  internal network of its own behind its relay, with no mounts or secrets.
  Container networking alone does not keep a server's outbound traffic off the
  local network; its egress proxy and the operator's network configuration do.
- **Untrusted input.** Tool results, web pages, email, and model output are marked
  and treated as data. Private and loopback addresses are refused by the web tools.
  Unicode tag characters, which a person cannot see and a model can read as letters,
  are removed from tool results and errors, from the message, memory, and sections of
  every turn, from MCP tool descriptions, and from what TypeSafe reads; flag emoji keep
  theirs. The provider's own web search never passes through this code.
- **NAS isolation by mount.** The shared folder is mounted read-only; homes and
  inboxes are writable, and a confirmed save only adds a new file there. The
  per-principal roots file decides which user sees which folders, which are
  shared with the household, and where a save may create folders.
- **Quiet telemetry.** Logs and traces carry principal IDs, tool names, outcomes,
  and sizes, never message text, usernames, tokens, or locations.
- **Memory.** Each principal's instructions and facts live in SQLite, are capped
  in size, and are rendered into the system prompt of that principal's turns
  only. The model writes them through tools offered in chat turns alone. A fact,
  or an instruction the user states, is written at once (an instruction with
  Undo). Any write in a conversation that has read third-party content,
  including a web search, needs Confirm, and so does an instruction after
  household content. Removing an entry follows the same rules, and Undo of a
  removed instruction puts it back as it was.
  Every write is shown, in the reply or, for a direct instruction, in the
  "Done" message, and `/memory` deletes any entry. Only the
  turn a 👎 starts, one proposal at most, and the weekly review below write
  `learned` entries, and each still needs Confirm.
  Procedures, how a request that needed several steps was done, are kept apart
  in `memory_procedures`: a title of at most 80 characters, steps of at most
  1,000, and when the model last read them, at most 20 per principal. The
  prompt lists only their titles with their ids, so it changes only when a
  title does. `procedure_read` is a read tool, offered while the principal
  keeps a procedure, so background tasks and scheduled runs can read one too,
  and it stamps the read. Its definition is marked `Confirmed`, so the broker
  frames its result as text the user confirmed earlier rather than as
  untrusted data. `procedure_save` is a write tool, offered in chat turns
  while "Learn procedures" is on, and always proposes, a new procedure or the
  replacement of one by id, which Confirm refuses if that procedure changed
  since. After outside content its card always carries a warning to check the
  steps; procedures are not screened, since they address the assistant by
  design, and carry no intent check, since they are offers. Confirmed
  procedures get source `confirmed`; `/memory` lists them after the facts with
  their own Delete buttons, and "Forget everything" clears them with the
  entries in one transaction. Entries and procedures share one id space.
  Turning memory off removes both tools and the titles.
  `home_agent.memory.writes` counts procedure writes under kind `procedure`,
  and `home_agent.memory.procedure_reads` counts reads.
  The weekly review is a built-in job of type `memory.review`, one per
  principal with a fixed id, Sunday 18:00 in the job's zone, which the user
  turns on and runs at once from the Memory page of `/settings`; it does
  nothing while memory is off. Code gathers its inputs: each 👎 reply of the
  past 7 days, at most the 20 newest, read with the user's message before it
  from the Pi session file by the reply's session and send time (a reply that
  file does not show is left out), the past 7 days of `tool_outcome_counts`,
  which the broker's outcome hook fills through a background writer with one
  count per call by UTC day, tool, and outcome, pruned after 30 days, the
  instructions and procedures, and how lessons proposed in the past
  30 days ended. A week with no 👎, no failed call, fewer than two instructions,
  and no procedure asks no model. Otherwise one turn with no tools, memory, or
  web search runs on the chat default model and answers in JSON with up to
  three changes (add, replace, merge, or remove an instruction, save or remove
  a procedure) and two tasks for the user's task board. Code checks each change
  against memory as the earlier ones leave it (ids exist, caps hold, no
  duplicates, no entry touched twice) and drops the rest. Each task becomes the
  catalog write proposal of the MCP connector's task suggestions, with the
  mapped arguments and the user's target project; a user without a server that
  takes suggestions, a connection to it, or a target project gets no task
  cards, and the review logs why without the task's text. The prompt always
  allows the tasks part, since knowing whether a user qualifies takes the
  server's live tool list, and a reply that still has the older `backlog` part
  decodes with that part ignored. The replies can quote outside content, so
  each change carries a fixed warning when any 👎 reply the review read came
  from a conversation that had read third-party content. The model's reasons and
  the tasks are screened, and a flagged one warns on its card; the
  instruction and procedure texts are not, since they address the assistant by
  design. The approval
  service offers the changes outside a chat turn as one bundle under the heading
  "Weekly review" in the Reports tab, each item labelled as from the review,
  confirmable for 24 hours; Confirm continues no conversation. Confirmed changes
  get source `learned`, and a merge applies only while the instructions it
  replaces are unchanged. `home_agent.memory.reviews` counts reviews by outcome
  and `home_agent.memory.review_changes` the proposals they sent.
  Daily notes are a built-in job of type `memory.daily`, one per principal with
  a fixed id, 03:00 in the household's zone, which the user turns on from the
  Memory page of `/settings`; turning it off deletes the job and keeps the
  notes. Turning it on again after a pause in `/jobs` creates the job anew.
  Each run covers the 3 local days before today that have no note yet, and
  nothing said before the job was created or before the notes' floor
  (`memory_daily_floor`, which is not exported), which "Forget everything"
  and turning memory back on set; a note whose floor moved during its turn is
  not stored. The run makes no model turn while memory is off or for a day
  without a kept message.
  The conversation history reader splits the day: it keeps what the user wrote
  or said, after the `[system]` paragraphs and the attached-files list, but no
  forwarded message; it keeps a reply only when its turn started before the
  conversation first read third-party or private content (`exposed_at`, which
  household tool results also set, and `private_at`), cutting at the user
  message that started the marked turn, and counts the replies it left out. A turn's
  notice is one `[system]` paragraph, so the text of a report the user replies
  to is never read as theirs. Only conversations the store knows are read, so
  scheduled runs' and tasks' session files never are. One turn
  with no tools, memory, or web search runs on the chat default model and
  answers `{"note": "..."}`, at most 1,200 characters, stored once per principal
  and day in `memory_daily_notes` (an empty note marks a day done). The run
  sends nothing, not even a failure; a day that failed is tried again by the
  next run. A note's line breaks are normalised to `\n` before it is stored.
  Notes are pruned after 365 days. The last 7 days' notes, newest
  first, at most 6,000 characters, each note's lines quoted with `> `, open the
  system prompt of chat turns and background tasks as a section that is empty
  while memory is off; it changes
  only at midnight and when the run stores a note, so the prompt stays
  cacheable. `daily_notes_read` returns up to 31 days and is a read tool that
  is not third-party. The Research run reads the last 7 days' notes in its
  message, quoted as data and capped at 4,000 characters, oldest dropped, and
  only while memory is on. The notes carry no outside or private mark, because
  the split leaves out everything that followed such content; the user's own
  words are no more private in a note than in chat, which is the trust memory
  facts have. "Forget everything" deletes the notes, and `/memory` offers it
  to a user who holds only daily notes. The export holds them
  in their own section, `daily_notes`, so the memory section's version stays.
- **Inbound events.** `/api/events` shares the private listener with health,
  and it authenticates: a per-source bearer token, stored only as its
  SHA-256 and looked up by it, names the one principal an event can
  reach, whose allowlisting is checked on every request. Paused sources, a
  per-source rate limit, rotation, and deletion bound a leaked token, and event
  text is escaped in Telegram and treated as outside content everywhere after.
- **No link previews.** Every message the bot sends or edits disables Telegram's
  link previews, so Telegram never fetches a link the bot wrote, such as one a
  model was steered into putting in a reply.
- **Short-lived location.** Only each user's latest shared position is stored. It is
  used while fresh, then deleted by a prune with SQLite `secure_delete` on; a user
  forgets it at once from `/settings`, and a forgotten live share stays ignored.
  Saved places, which the user creates, are kept until deleted and 24 hours more
  for Undo, nowhere but in `places`, and their points only ever come from a
  position the user shared and asked to save.

## Key decisions

| Decision | Why |
| --- | --- |
| Telegram with outbound long polling | Stable identities, files, and buttons without a frontend or public ingress |
| Go modular monolith, statically compiled modules enabled by configuration | Small footprint on the NAS and an explicit trust boundary |
| Pi behind the `AgentRuntime` interface | Reuses a subscription-capable harness without locking the core to it |
| Application-owned tools, policy, approvals, and scheduler | These controls cannot be delegated to a prompt or to the harness |
| SQLite through a pure-Go driver | One instance and two users need no database server; no CGO |
| Direct APIs rather than MCP | Fewer layers; MCP only where it adds concrete value |
| Other services' MCP servers from an operator catalog, over streamable HTTP, all tools by default with every change confirmed | A service that already publishes a server needs no connector and no list of what it may do, while which servers exist, and which tools are left out, stays the operator's decision and the application never starts a server process |
| Native source search rather than RAG | Every source already has search; no evidence an index is needed |
| OpenTelemetry → Alloy → Prometheus and Tempo, Grafana on top | Metrics and traces from day one within the NAS memory budget |
| Manual deploys of a tag resolved to its digest on the Mac; CI builds the image but has no NAS access | The operator stays the only path to production, and each deploy runs and records the digest it resolved |
| Secrets in macOS Keychain, only the needed copies on the NAS | Recovery stays with the operator; secrets stay out of Git, CI, images, and env values |

Not built: photo-library, network-controller, and GitHub connectors; local
inference; RAG.
