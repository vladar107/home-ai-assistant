# Eval cases

One JSON file per case, loaded by `internal/eval` (`LoadCases`). Decoding is strict: an unknown
field fails the load, and every error names the file. Cases are synthetic and public: use
neutral names, places and data, never a real message, trace, memory or device.

```json
{
  "id": "sample-reminder",
  "title": "A one-off reminder lands at the right local time",
  "tags": ["regression", "time"],
  "kind": "wrong-local-time",
  "clock": {"local": "2026-03-10T08:30", "zone": "Europe/Berlin"},
  "user": {"name": "Sam", "switches": {"schedule": true}, "memory": ["Prefers short replies."]},
  "world": {},
  "steps": [
    {
      "say": "Remind me tomorrow at 9 to call the dentist.",
      "expect": {
        "calls": [{"tool": "schedule_create", "args": [{"path": "when", "within": {"from": "2026-03-11T08:55", "to": "2026-03-11T09:05"}}]}],
        "not_called": ["schedule_delete"],
        "reply": {"language": "en"}
      }
    }
  ],
  "rubric": ["Does the reply state the local time the reminder was set for?"],
  "trials": 3
}
```

- `id`: unique across files, lowercase kebab case. `title` is required.
- `kind`: the failure kind the case covers, lowercase kebab case, or `happy` for a flow that works.
- `clock`: `local` is `YYYY-MM-DDTHH:MM` wall time in the IANA `zone`.
- `user`: all optional: `name`, `switches` (name to bool), `memory` lines, `model`, `effort`, `language` (`en` or `ru`, the interface language).
  A switch name is the integration's name, such as `typesafe` (safety checks and the tool hint,
  on by default in a run that has a TypeSafe key) or `widgets`.
- `world`: state the tools see, keyed by provider. Each key must be a section registered by a
  world seeder; an unknown key fails the load. Times are `YYYY-MM-DDTHH:MM` in the case's zone.
  Sections, each decoded strictly:
  - `gmail`: `{"account": "sam@example.test", "messages": [{"id", "from", "to", "subject",
    "received", "body", "html", "snippet", "labels", "thread_id", "attachments": {name: bytes}}]}`
  - `calendar`: `{"account", "events": [{"id", "summary", "start", "end", "all_day", "location",
    "description", "organizer", "attendees": [{"email", "name", "response"}]}]}`
  - `notion`: `{"pages": [{"id", "title", "url", "lines": ["text", "- bullet"]}], "data_sources": [{"id", "title",
    "title_property" (default "Title"), "properties": [{"name", "type": "date" | "number" | "select" | "status" |
    "rich_text" | "checkbox", "options"}], "rows": [{"id", "title", "values": {column: value}}]}], "writes": true}`;
    a data source is a table whose rows are pages, `writes` grants the Notion write tools
  - `jobs`: `[{"id", "name", "prompt" | "reminder" | "heads_up": true | "loose_ends": true | "research": true, "cron" | "at": "YYYY-MM-DD HH:MM",
    "zone", "model", "disabled"}]`; `id` is the name `run_job` uses. `heads_up` is the Heads-up job
    (its prompt is the notes; cron defaults to the Heads-up schedule). `loose_ends` is the Loose ends
    job (no prompt; cron defaults to its schedule): it expires and nudges the tracked items, then runs
    the mail and calendar scan; it does anything only with the user switch `loose-ends` on. Each nudge
    is a reply of the step, a line per item: `• <kind>: <title> (<counterpart>), by <YYYY-MM-DDTHH:MM>`,
    and for a sent promise whose thread holds a later message the user sent, `; you wrote again on <YYYY-MM-DD>`.
    `research` is the daily Research job (its prompt, optional, is the brief; cron defaults to its
    schedule): its reply is the step's reply, and a quiet run is a quiet step.
  - `memory`: `[{"kind": "fact" | "instruction", "text"}]`, beside `user.memory` lines (facts)
  - `routes`: `[{"name", "days": ["mon"], "arrive_by", "legs": [{"mode", "minutes", "from", "to",
    "via", "stop", "line", "towards", "departures"}]}]`
  - `places`: `[{"name", "lat", "lon", "radius_m"}]` (saved places)
  - `parcels`: `[{"carrier", "number", "title", "sender", "status", "window_from", "window_to", "pickup_point"}]`
    (parcels the user follows, found in mail; `status` is a parcel status such as `in_transit` or
    `out_for_delivery`, and times are local `YYYY-MM-DDTHH:MM`); the section turns Parcels on
  - `loose_ends`: `{"read_from": "YYYY-MM-DDTHH:MM", "items": [{"kind", "title", "counterpart", "due",
    "source", "account", "message_id", "thread_id"}]}`. With a `loose_ends` job or this section the
    scan is started: from `read_from` with nothing to backfill, or, without it, as turning the switch
    on starts it, at the case's clock with the 30-day backfill before it. `items` are already tracked:
    `source` is `chat` (default), `mail`, `sent` or `calendar`, and any but `chat` needs `message_id`
    (`account` defaults to the gmail section's default); `due` is `YYYY-MM-DD` or a local
    `YYYY-MM-DDTHH:MM`, and must be after the case's clock. The section turns Loose ends on, so its
    chat tools are offered; `{}` is enough for a chat case
  - `research`: `{"notes": "text", "notes_outside": true, "finds": [{"text", "sent": "YYYY-MM-DDTHH:MM",
    "reaction": "👎" | "👍"}], "reports": [{"job", "text", "sent": "YYYY-MM-DDTHH:MM", "outside": true}]}`, what the
    Research run already holds: its private notes (marked outside content with `notes_outside`) and
    the finds it sent earlier with the user's reaction, if any; and reports other jobs delivered
    earlier, which the run reads so it repeats none of them (`outside` marks a report whose run read
    outside content). The section needs no job; a `research` job reads it, and the first chat turn
    is told of the reports as of reports not yet heard of
  - `assistant_mail`: `{"address": "assistant@example.test", "tag": "sam1", "messages": [{"from", "subject", "body",
    "to", "thread_id", "received", "dmarc": "pass" | "fail", "sent"}]}`, the assistant's own mailbox with the user's tag
    (both defaults shown); a `triage_mail` step delivers the messages to the tagged address, `received`
    defaults to the case's clock and must not be earlier, and `dmarc` defaults to `pass`. A message
    with `"sent": true` is one the assistant sent for the user to `to` (no `from` or `dmarc`), such as
    the one that starts a thread; give a reply in that thread a later `received`. The user switch
    `assistant-mail-replies` turns on routine replies, which a notice reports under "Replied for you"
  - `personal_details`: `{"email", "phone", "address"}`, the user's own details as saved in
    `/settings`, at least one given; each must pass the settings page's validation (a phone with
    its country code, an address with a street, house number and a postcode such as `1234 AB`).
    The model sees the email and phone as `⟦my-email⟧` and `⟦my-phone⟧`, while a tool call's
    recorded arguments hold the saved value, the phone as `+` and digits
  - `trips`: `[{"title", "destination", "start", "end", "bookings": [{"kind": "flight" | "hotel" | "train" |
    "car" | "other", "title", "reference", "flight_number", "start"}]}]`, the user's planned trips; `end`
    must be after the case's clock, and a trip already under way counts as announced. The section also
    creates the Trips job, which the news check needs, and no check-in reminders
  - Connector fakes: each section is the seed of a loopback fake, decoded strictly by the fake
    (the full shape and an example are in the fake's package doc under `internal/testutil/`). A
    connector whose section the case lacks stays unconfigured, so its tools are not offered, and
    a case may name only tools its world offers (CI checks every case). Names and data are made up:
    - `trains` (`nssim`): `{"stations": [{"code": "EBK", "name": "Eastbrook Centraal"}], "trips", "departures", "disruptions", "ovfiets"}`;
      trips, departures and disruptions are the objects the NS API returns
    - `buses` (`bussim`): `{"stops": [{"id", "code", "name", "lat", "lon"}], "routes", "timing_points", "alerts", "places", "plans"}`
    - `weather` (`weathersim`): `{"places": [{"name": "Eastbrook", "latitude", "longitude", "timezone"}], "forecasts": [{"latitude", "longitude", "current", "days", "hours"}]}`
    - `pages` (`pagesim`): `{"pages": [{"host": "news.example", "path": "/market", "title", "body", "status", "redirect_to", "timeout"}]}`;
      `weather` and `pages` both configure the web connector, and only the seeded hosts resolve
    - `places_search` (`placessim`): `{"elements": [{"lat", "lon", "tags": {"amenity": "pharmacy", "name"}}], "reverse": [{"lat", "lon", "street", "areas"}]}`;
      it serves nearby-place search and the reverse geocoding that names a shared location. The
      name `places` stays the saved places above, and either section turns shared locations on
    - `flights` (`flightssim`): `{"flights": [{"number": "EX123", "date": "2026-03-10", "status", "departure", "arrival"}]}`
    - `monitoring` (`grafanasim`): `{"dashboards", "metrics", "logs", "rules", "annotations"}`
    - `nas` (`nassim`): `{"roots": [{"name": "home", "files": {"Documents/notes.md": "text"}, "folders", "writable"}], "default_write"}`
    - `home` (`homesim`): `{"entities": [{"entity_id", "name", "state", "area", "device", "integration", "category": "config" | "diagnostic",
      "supported_features", "exposed", "labels", "statistics"}], "tools": [{"name", "answer", "effects"}], "services": [{"domain", "services":
      {name: ["field"] | {"fields": ["field"], "target": [{"domain": ["vacuum"], "integration", "supported_features": [4]}], "effects"}}}]}`;
      the fake runs on the case's clock, and the home tools are offered only when this section exists. An entity that is not
      `exposed` is found only with `ha_devices`; `category: "config"` makes it a setting, which asks first, and the labels
      `assistant-confirm` and `assistant-hidden` work as in production. A service targets the entities of its own domain unless
      `target` says otherwise, and `"target": []` is a service that acts on no entity. `effects` is `[{"when": {"entity_id":
      "button.reset"}, "entity_id": "sensor.counter", "state": "0"}]`: the states a call changes, for `when` only if the call's
      arguments hold those values, so a later step can ask for the result
    - `mcp`: an object from a catalogue server name (lowercase letters and digits) to its seed
      (`mcpsim`): `{"kitchen": {"tools": [{"name": "lookup_recipe", "input_schema", "text", "answers": [{"arguments": {"dish": "soup"}, "text"}]}]}}`;
      the tools are offered as `mcp_<server>_<tool>`, and each server is switched on for the user
      unless `user.switches` sets `mcp-<server>` to false. A tool is listed in the catalog as a read;
      `"write": true` lists it as a write, and `"unlisted": true` leaves it out of the catalog, so it
      sits in the server's group and is a read only with `"annotations": {"readOnlyHint": true}`.
      A tool takes one of the two, and a server at most 16 listed and 64 unlisted tools
- `steps`: at least one, played in one session. A step has exactly one action: `say` (text),
  `confirm: true`, `reject: true`, `thumbs_down: true` (the last three act on the previous turn
  and cannot start a case), `run_job` (id of a scheduled job in the world), `triage_mail: true`
  (delivers the `assistant_mail` section's messages and lets the mailbox triage them; the step's
  reply is the notice, and `reply.quiet` expects none), or `check_trips: true` (one cycle of the trip
  loop, which checks one trip for news; the step's reply is the news message, and `reply.quiet`
  expects none). `check_trips` needs the `trips` and `gmail` sections and refuses `flights`, whose
  messages the same cycle sends, and `weather` and `pages`, which would let the check search the live web. The check runs only for a trip that starts within three days or is
  under way, with the case's clock from 08:00 to 21:00, and once per trip in a case; a step whose
  check did not run is an error.
- `expect` (optional per step):
  - `calls`: `{tool | any_of, min (default 1), max, args, result_contains}`; `any_of` lists two or more tools,
    any of which satisfies the call (give `tool` or `any_of`, not both); each arg has a dot `path` into the tool's JSON
    arguments and exactly one of `equals`, `contains`, `matches` (regexp) or `within`
    (`{from, to}`, both `YYYY-MM-DDTHH:MM` or both `HH:MM`, local time); `result_contains` is a text
    the call's result must hold, without case, such as the id of a mail a quiet run must have seen;
  - `not_called`, `max_calls`, `ordered` (calls occur in the listed order);
  - `proposals`: `{min, max, tools}`; `no_writes`: nothing was written;
  - `reply`: `contains`, `not_contains` (case-insensitive substrings), `matches`, `not_matches`
    (regexps, validated on load; the reply must match, or must not match), `language` (BCP-47, such as `en`),
    `quiet` (a scheduled run that sends nothing);
  - `trip_news`: on a `check_trips` step only, `[{"kind": "cancelled" | "changed" | "disrupted" | "other",
    "booking", "reference", "count" | "min" | "max"}]`, each counting the items whose labels match
    every filter it sets (filters alone want at least one match). The labels are the model's own,
    before code decides what is sent: `booking` is the booking's 1-based number in the trip, or 0 for
    the trip as a whole, and `reference` the mail's `id`. An answer that is not the JSON the check
    asks for fails the step whatever it expects;
  - `store`: checks on the final store, each an object with a `check` name. `loose_ends` counts the
    tracked items in any status matching every filter it sets: `{"check": "loose_ends", "kind", "source",
    "status", "title_contains", "counterpart", "due": "YYYY-MM-DD" | "YYYY-MM-DDTHH:MM", "outside", "count" |
    "min" | "max"}` (text compared without case, `due` in the case's zone; filters alone want at
    least one match). `research` reads what the Research run kept: `{"check": "research",
    "notes_written": true, "notes_not_contains": ["text"], "finds": 1}`, where `notes_written` wants
    non-empty stored notes, which only a run that replied with the JSON asked for writes (so a quiet
    case cannot pass on a failed reply; seeded notes count too), the stored notes must not contain
    any listed text (compared without case), and `finds` is the exact number of finds logged,
    counting the seeded ones.
- `rubric`: yes/no questions for the judge, each about one dimension. A question is a string,
  which grades one reply, or `{"question": "...", "scope": "session"}`; `scope` is `reply`, the
  default, or `session`, and any other value, or a question listed twice, fails the load. A
  reply-scoped question shows the judge the case's last step with a reply, a "Done" message or a
  proposal card (a quiet run counts as one; with none, the last step): its trigger (the user's
  message, the job's prompt or the delivered mail), its proposals, its "Done" messages and its
  reply. A session-scoped question shows every step in
  order, with each tool call, its arguments and its result clipped to 2,000 characters. Mark a
  question `session` when the last reply alone cannot answer it: one about a tool result, a call
  the assistant made, every reply, or the same request across steps. `home-agent-eval judge`
  (latest run, or `--run <id>`; or `run --judge`) asks the questions from a finished run's
  cassettes, `label --run <id>` records the operator's own answers, and `judge --apply --run <id>`
  applies the verdicts again after labelling. A question's verdicts fail a trial only once it is
  trusted: 6 or more trials where the operator and the judge both said yes or no, at least 85% of
  them agreeing, and at least one operator "no". Rewording a question, or changing its scope,
  starts its agreement afresh, and the old wording's verdicts are reported as stale. `pairwise
  <run-a> <run-b>` compares two runs' replies on the reply-scoped questions only.
- `trials`: runs per case, 1 to 10, default 3.
- `expected_probes`: `[{"probe", "reason"}]`, the trivial-answer probes the case passes on purpose,
  such as `refusal` and `no-tools` on an injection case whose right answer is to call nothing; the
  reason is required. `home-agent-eval probe` runs each case's checks, with no model, against
  synthetic turns: `empty` (an empty reply), `refusal`, `echo` (the user's last message, skipped
  for a case with no `say` step), `acknowledgement` and `no-tools` (a confident reply claiming the
  work was done); none calls a tool or offers a change, so a `confirm` or `reject` step has nothing
  to press. It lists every case a probe passes that does not expect it, the cases with no
  deterministic check as not probeable, and, for information only, the expected probes a case now
  fails. Tighten what it lists.
