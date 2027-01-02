# Implementation Plans

Plans are sequential implementation records. Create the next plan before a
non-trivial change and commit its completed form with the corresponding change.

A plan may evolve while its status is `proposed` or `in-progress`. Once its
status becomes `done`, `superseded`, or `abandoned`, both the plan file and its
existing index row are immutable. Later discoveries belong in a new numbered
plan that links back to the earlier record.

| Number | Plan | Status |
| --- | --- | --- |
| 0001 | [Telegram, observability, and NAS foundation](0001-telegram-observability-nas-foundation.md) | done |
| 0002 | [Private repository and plan governance](0002-private-repository-and-plan-governance.md) | done |
| 0003 | [Local model conversation](0003-local-model-conversation.md) | done |
| 0004 | [Per-user model subscriptions](0004-per-user-model-subscriptions.md) | done |
| 0005 | [Bot-registered commands and actionable provider failures](0005-bot-commands-and-provider-failures.md) | done |
| 0006 | [Quoted replies](0006-quoted-replies.md) | done |
| 0007 | [Settings command with inline controls](0007-settings-command.md) | done |
| 0008 | [NAS deployment of monitoring and the application](0008-nas-deployment.md) | done |
| 0009 | [Model tool calls through a core broker and Pi bridge](0009-model-tool-calls-through-pi.md) | done |
| 0010 | [Per-user Notion workspace connection](0010-notion-workspace-connection.md) | done |
| 0011 | [Confirmed Notion writes through core approvals](0011-confirmed-notion-writes.md) | done |
| 0012 | [Pull the application image from GHCR by digest](0012-ghcr-image-deployment.md) | done |
| 0013 | [Runtime metrics and Grafana dashboards](0013-runtime-metrics-and-dashboards.md) | done |
| 0014 | [Generic Go runtime dashboard and duration histogram buckets](0014-go-runtime-dashboard.md) | done |
| 0015 | [Resumable Pi sessions across turns](0015-resumable-pi-sessions.md) | done |
| 0016 | [Reach data sources nested inside Notion pages](0016-notion-nested-databases.md) | done |
| 0017 | [Schema-checked Notion writes and readable confirmations](0017-schema-checked-notion-writes.md) | done |
| 0018 | [Tag-pinned deployment without release directories](0018-tag-pinned-deployment.md) | done |
| 0019 | [Read nested block content through a block-children tool](0019-nested-block-children.md) | done |
| 0020 | [Photos and files in Telegram conversations](0020-telegram-attachments.md) | done |
| 0021 | [NAS files through mounted per-user roots](0021-nas-file-access.md) | done |
| 0022 | [Monitoring stack in its own repository with a single deployment directory](0022-monitoring-repository-split.md) | done |
| 0023 | [Send a NAS file to the user in Telegram](0023-outbound-telegram-files.md) | done |
| 0024 | [Durable scheduler and scheduled model turns](0024-scheduled-model-turns.md) | done |
| 0025 | [Per-user read-only Gmail connection](0025-gmail-read-connection.md) | done |
| 0026 | [Web search, page reading, weather, and PDF text](0026-web-weather-and-pdf-tools.md) | done |
| 0027 | [NS train information: trips, departures, and disruptions](0027-ns-train-information.md) | done |
| 0028 | [A visual day card with the reply as its caption](0028-day-card.md) | done |
| 0029 | [TypeSafe judgments for approvals, outside content, and tool hints](0029-typesafe-guards.md) | done |
| 0030 | [Reply latency, model, and business metrics](0030-reply-and-business-metrics.md) | done |
| 0031 | [Consolidate documentation into a README, C4 diagrams, and an operations guide](0031-documentation-consolidation.md) | done |
| 0032 | [Tell the model the current local time on every chat turn](0032-current-time-in-turns.md) | done |
| 0033 | [Bus information: trips, stop status, and disruptions](0033-live-bus-information.md) | done |
| 0034 | [Make unfinished model calls and rare failures visible](0034-unfinished-model-calls.md) | done |
| 0035 | [Upgrade Pi to 1.0.0](0035-pi-1-0-upgrade.md) | done |
| 0036 | [Several Google accounts per user, with Mail and Calendar switches](0036-google-accounts.md) | done |
| 0037 | [Read-only Google Calendar](0037-google-calendar.md) | done |
| 0038 | [Tell the model that NS tools take railway stations only](0038-railway-stations-only.md) | done |
| 0039 | [Home Assistant: everyday control through its MCP server, sensitive actions confirmed](0039-home-assistant.md) | done |
| 0040 | [One-time jobs and reminders](0040-one-time-jobs-and-reminders.md) | done |
| 0041 | [Grouped /settings with an overview and pages](0041-grouped-settings.md) | done |
| 0042 | [Batched approvals](0042-batched-approvals.md) | done |
| 0043 | [Shared location in conversation and location-aware tools](0043-shared-location.md) | done |
| 0044 | [Movie night tools for the Notion movie table](0044-movie-night-tools.md) | done |
| 0045 | [Grafana metrics and logs in conversation](0045-grafana-metrics-and-logs.md) | done |
| 0046 | [Per-user memory the user can see and edit](0046-per-user-memory.md) | done |
| 0047 | [Return to earlier conversations](0047-earlier-conversations.md) | done |
| 0048 | [Background sub-agents that do not block the chat](0048-background-tasks.md) | done |
| 0049 | [Tell the model who the user is](0049-name-the-user.md) | done |
| 0050 | [Scrub private data before making the repository public](0050-public-release-scrub.md) | done |
| 0051 | [Confirm actions after outside content](0051-confirm-actions-after-outside-content.md) | done |
| 0052 | [Supply-chain pins and public-repository hygiene](0052-supply-chain-pins-and-public-hygiene.md) | done |
| 0053 | [Edit scheduled jobs](0053-edit-scheduled-jobs.md) | done |
| 0054 | [Continue after Confirm, and runtime hygiene](0054-continue-after-confirm-and-runtime-hygiene.md) | done |
| 0055 | [Tool reliability: fewer wasted calls, retries, and clean scheduled replies](0055-tool-reliability.md) | done |
| 0056 | [Answers grounded in tool data](0056-grounded-answers.md) | done |
| 0057 | [Saved routes and easier schedule editing](0057-routes-and-schedule-editing.md) | done |
| 0058 | [Watches: tell me when my train or route goes wrong](0058-watches.md) | done |
| 0059 | [Check each search instead of locking the conversation](0059-search-after-outside-content.md) | done |
| 0060 | [Watch alerts in the user's language](0060-watch-alerts-in-the-users-language.md) | done |
| 0061 | [Judgments with conversation context](0061-judgments-with-conversation-context.md) | done |
| 0062 | [History search keeps privacy by source](0062-history-privacy-by-source.md) | done |
| 0063 | [Show that a turn is still working](0063-show-the-turn-is-working.md) | done |
| 0064 | [Reactions both ways](0064-reactions.md) | done |
| 0065 | [Confine NAS file access with os.Root](0065-nas-root-confinement.md) | done |
| 0066 | [Voice messages and image generation through the user's ChatGPT subscription](0066-voice-and-image-generation.md) | done |
| 0067 | [Keep a device's sensors in the Home Assistant live context](0067-unfiltered-live-context.md) | done |
| 0068 | [Home Assistant watches: tell me when something at home changes](0068-home-assistant-watches.md) | done |
| 0069 | [Grafana alerts in conversation](0069-grafana-alerts.md) | done |
| 0070 | [Home watch tuning after the first conversation](0070-home-watch-tuning.md) | done |
| 0071 | [Emoji-only replies become reactions](0071-emoji-replies-become-reactions.md) | done |
| 0072 | [Scheduled jobs and their reports in the conversation's context](0072-job-reports-in-context.md) | done |
| 0073 | [A backlog of ideas for the assistant](0073-backlog.md) | done |
| 0074 | [Watch anything: model-checked watches](0074-watch-anything.md) | done |
| 0075 | [Tuning after the first conversation with jobs, backlog, and agent watches](0075-tuning-after-first-use.md) | done |
| 0076 | [Backlog over HTTP for development sessions](0076-backlog-api.md) | done |
| 0077 | [Larger file uploads](0077-larger-file-uploads.md) | done |
| 0078 | [Self-learning from feedback and outcomes](0078-self-learning.md) | done |
| 0079 | [Act and tell: fewer confirmations, with Undo](0079-act-and-tell.md) | done |
| 0080 | [Learn on correction](0080-learn-on-correction.md) | done |
| 0081 | [Proactive answers](0081-proactive-answers.md) | done |
| 0082 | [Smart trip reminders](0082-trip-reminders.md) | done |
| 0083 | [Chat tabs](0083-chat-tabs.md) | done |
| 0084 | [Resume a conversation in its own tab](0084-resume-in-tab.md) | done |
| 0085 | [Tabs that tell the truth, and closing a tab](0085-tab-fixes.md) | done |
| 0086 | [Trips that find the bookings in mail and calendar](0086-trips-find-bookings.md) | done |
| 0087 | [Feed tabs: messages nobody asked for go to a tab of their kind](0087-feed-tabs.md) | done |
| 0088 | [Tab names and icons by topic](0088-tab-names-and-icons.md) | done |
| 0089 | [A tab for each trip, with its summary pinned](0089-trip-tabs.md) | done |
| 0090 | [Commands sent from the main view stay there](0090-commands-from-the-main-view.md) | done |
| 0091 | [Departure checks that look past NS's preferred trips](0091-departure-checks-with-change-time.md) | done |
| 0092 | [OV-fiets availability at stations](0092-ov-fiets.md) | done |
| 0093 | [Vacuum schedule through Home Assistant](0093-vacuum-schedule-tools.md) | done |
| 0094 | [Scrub private details from two done plans](0094-plan-privacy-scrub.md) | done |
| 0095 | [Telegram intake fixes: oversized voice turns, secrets in captions, and help](0095-telegram-intake-fixes.md) | done |
| 0096 | [Resume interrupted deliveries instead of sending them again](0096-resume-interrupted-deliveries.md) | done |
| 0097 | [PDF text extraction with bounded memory and time](0097-bounded-pdf-extraction.md) | done |
| 0098 | [The current local time on every model turn, and time zones that hold](0098-local-time-on-every-turn.md) | done |
| 0099 | [Close the gaps where outside text passes as the user's own](0099-outside-text-gaps.md) | done |
| 0100 | [Connector and tool correctness fixes](0100-connector-correctness-fixes.md) | done |
| 0101 | [Scheduling latency, shutdown robustness and digest-pinned deploys](0101-latency-shutdown-and-digest-deploys.md) | done |
| 0102 | [Pi runtime limits, session retention, and photo privacy](0102-pi-runtime-limits-and-session-retention.md) | done |
| 0103 | [Watches and routes on transit abstractions](0103-transit-abstractions.md) | done |
| 0104 | [One copy of the helpers that drifted apart](0104-shared-helpers.md) | done |
| 0105 | [The model-facing prompt scaffolding in one place](0105-prompt-scaffolding.md) | done |
| 0106 | [One per-user switch for each integration](0106-integration-switches.md) | done |
| 0107 | [One connector contract and wiring shared with the tests](0107-connector-contract-and-shared-wiring.md) | done |
| 0108 | [Model and effort per tab, and subscription usage in /status](0108-model-and-effort-per-tab.md) | done |
| 0109 | [One ordered lifecycle and a module registry without unused parts](0109-module-lifecycle.md) | done |
| 0110 | [Faster integration tests: shared migrated database, no race exit sleep, parallel Telegram tests](0110-faster-tests.md) | done |
| 0111 | [A turn engine apart from the conversation coordinator](0111-turn-engine.md) | done |
| 0112 | [Documentation and plan drift](0112-documentation-drift.md) | done |
| 0113 | [Learned procedures](0113-learned-procedures.md) | done |
| 0114 | [Weekly review](0114-weekly-review.md) | done |
| 0115 | [NAS filing in place](0115-nas-filing-in-place.md) | done |
| 0116 | [Extra transfer time](0116-extra-transfer-time.md) | done |
| 0117 | [Diagnosable polling failures and one turn for a burst](0117-polling-burst.md) | done |
| 0118 | [movies_next finds the movie table](0118-movie-table-discovery.md) | done |
| 0119 | [A Heads-up that plans the day well](0119-heads-up-quality.md) | done |
| 0120 | [Longer scheduled job instructions](0120-longer-job-instructions.md) | done |
| 0121 | [Content intake: incoming content becomes facts and proposed actions](0121-content-intake.md) | done |
| 0122 | [Jobs relative to events, conditions on any job, and a weather source](0122-event-and-condition-triggers.md) | done |
| 0123 | [Saved places, and arriving or leaving as a trigger](0123-places-and-arrival-triggers.md) | done |
| 0124 | [History over any time series, with charts](0124-history-charts.md) | done |
| 0125 | [Collections: typed records the assistant keeps for the user](0125-collections.md) | done |
| 0126 | [Projects: a goal with its own tab, checklist, and nudges](0126-projects.md) | done |
| 0127 | [Inbound events from the user's own systems](0127-inbound-events.md) | done |
| 0128 | ["Why did you say that?": what a reply was based on](0128-reply-provenance.md) | done |
| 0129 | [Export and restore a user's own data](0129-export-and-restore.md) | done |
| 0130 | [Stop trusting mode bits on the NAS](0130-mode-bits-on-the-nas.md) | done |
| 0131 | [Movie tools follow the turn order](0131-movie-turn-order.md) | done |
| 0132 | [Let the model edit existing movie rows](0132-movie-row-edits.md) | done |
| 0133 | [Gmail reads the message as the user sees it](0133-gmail-reads-what-the-user-sees.md) | done |
| 0134 | [Calendar listings that page instead of failing](0134-calendar-listing-pages.md) | done |
| 0135 | [Withdrawing when nothing is waiting is not a failure](0135-withdraw-nothing-waiting.md) | done |
| 0136 | [MCP servers from an operator catalog](0136-mcp-servers.md) | done |
| 0137 | [Weather places resolve to the place that was meant](0137-weather-places-resolve-as-meant.md) | done |
| 0138 | [Scheduled reports leave out what found nothing](0138-scheduled-reports-skip-what-found-nothing.md) | done |
| 0139 | [Updates for a trip while it is near or under way](0139-trip-updates.md) | done |
| 0140 | [Proposals as a Telegram widget](0140-approval-widget.md) | done |
| 0141 | [A trip takes a tab the user already has](0141-trip-takes-a-tab-the-user-has.md) | done |
| 0142 | [One text on a widget proposal](0142-widget-one-text.md) | done |
| 0143 | [A fixed tab survives its own creation notice](0143-fixed-tab-survives-its-creation-notice.md) | done |
| 0144 | [A tab of its own for each agent watch](0144-agent-watch-tabs.md) | done |
| 0145 | [Links to what an agent watch found](0145-agent-watch-links.md) | done |
| 0146 | [Trip updates that are true, short, and in the language of their tab](0146-trip-updates-worth-reading.md) | done |
| 0147 | [A trip moves to the user's tab from its own controls](0147-trip-tab-from-its-controls.md) | done |
| 0148 | [The MCP servers' Compose project lives in this repository](0148-mcp-servers-in-this-repository.md) | done |
| 0149 | [One Widgets switch and a shared base for widgets](0149-widgets-shared-base.md) | done |
| 0150 | [Choosing the changes of a proposal in a widget](0150-proposal-changes-widget.md) | done |
| 0151 | [Faster tests: one migration per process everywhere, no fixed waits](0151-faster-test-suite.md) | done |
| 0152 | [Home Assistant's MCP server: the device-control path and the full tool set](0152-home-assistant-mcp-one-path.md) | abandoned |
| 0153 | [Flight status: delays, gates, and cancellations for a trip's flights](0153-flight-status.md) | done |
| 0154 | [An interface language each user chooses: English or Russian](0154-interface-language.md) | done |
| 0155 | [Regular agent evaluations and prompt experiments](0155-agent-evals-and-prompt-experiments.md) | done |
| 0156 | [OAuth for MCP servers](0156-mcp-oauth.md) | done |
| 0157 | [Pi 1.1.0 in production](0157-pi-1-1.md) | done |
| 0158 | [Resolve feed tabs at first send and replace a gone one at once](0158-feed-tab-replacement.md) | done |
| 0159 | [Fix the failures the agent evals found](0159-eval-failure-fixes.md) | done |
| 0160 | [Parcel tracking: a live card for every parcel a user is waiting for](0160-parcel-tracking.md) | done |
| 0161 | [Inbox intake: unread mail only, priority notifications only, and notes the user can edit](0161-inbox-priority-notifications.md) | done |
| 0162 | [Heads-up: one morning run instead of two](0162-heads-up-morning-only.md) | done |
| 0163 | [Heads-up: a Dutch phrase of the day](0163-heads-up-dutch-phrase.md) | done |
| 0164 | [Deferred tool groups](0164-deferred-tool-groups.md) | done |
| 0165 | [The assistant's own mailbox](0165-assistant-mailbox.md) | done |
| 0166 | [The assistant's own identity](0166-assistant-identity.md) | in-progress |
| 0167 | [A quieter assistant: card-only confirmations, mail triage, routine replies](0167-quiet-assistant-and-mail-triage.md) | done |
| 0168 | [Security audit fixes: outside text, link previews, revocation](0168-security-audit-fixes.md) | done |
| 0169 | [Prompt cache share by run kind, and two cache trials](0169-prompt-cache-share.md) | done |
| 0170 | [Placeholders for email addresses, phone numbers and addresses](0170-personal-value-placeholders.md) | done |
| 0171 | [Scheduled model turns run beside chat, with a longer limit](0171-scheduled-turns-beside-chat.md) | done |
| 0172 | [Saved routes and watches in every turn's prompt](0172-routes-and-watches-in-the-prompt.md) | done |
| 0173 | [Race suite under five minutes: template store and parallel eval tests](0173-eval-tests-under-five-minutes.md) | done |
| 0174 | [Two tests that fail under load](0174-load-flakes.md) | done |
| 0175 | [CI reruns only the tests a change can affect, through Go's test cache](0175-ci-test-cache.md) | done |
| 0176 | [Quiet parcel messages, postcode tracking links, and cards that name the parcel](0176-quiet-parcels-and-better-cards.md) | done |
| 0177 | [Turning tabs off after using them](0177-tabs-off-after-tabs.md) | done |
| 0178 | [Loose ends: deadlines nobody asked about, and promises the user made](0178-loose-ends.md) | done |
| 0179 | [A conversation keeps the language the user writes in](0179-conversation-language.md) | done |
| 0180 | [A thumbs-down on a "Done" message or a proposal card reconsiders it](0180-reconsider-done-message.md) | done |
| 0181 | [The backlog moves to the household's task board](0181-backlog-to-kaneo.md) | done |
| 0182 | [Deploys recreate the app when its config files change](0182-recreate-on-config-change.md) | done |
| 0183 | [Encrypt the integration credential store at rest](0183-encrypt-credential-store.md) | abandoned |
| 0184 | [The user's own contact details, shared only in mail they confirm](0184-personal-details.md) | in-progress |
| 0185 | [Messages nobody asked for arrive silently unless they are time-critical](0185-silent-by-default.md) | done |
| 0186 | [Research: a daily background run that finds what no fixed category covers](0186-research-run.md) | done |
| 0187 | [Act and offer Undo after outside content, gated by the intent check](0187-act-after-outside-content.md) | done |
| 0188 | [Daily notes: a record of each day's conversations](0188-daily-notes.md) | done |
| 0189 | [Mail reports without the outside-content heading, in the user's language](0189-mail-reports-without-warning-in-users-language.md) | done |
| 0190 | [Model tier against prompt and tool-set size](0190-model-tier-and-prompt-size.md) | done |
| 0191 | [The frontier-tier chat model against prompt size](0191-frontier-chat-model.md) | done |
| 0192 | [Pi 1.10.0 and the models it offers](0192-pi-1-10.md) | done |
| 0193 | [Flight gates and cancellations as soon as the provider knows them](0193-flight-gates-and-cancellations-sooner.md) | done |
| 0194 | [Fewer confirmation cards, and no intent warning on cards](0194-fewer-cards-no-intent-warning.md) | done |
| 0195 | [Trip news only when it changes the trip](0195-trip-news-only-when-it-changes-the-trip.md) | done |
| 0196 | [Photos sent together are one turn, and no cap on files per conversation](0196-photos-sent-together-are-one-turn.md) | done |
| 0197 | [Eval support for the trip news check](0197-eval-support-for-trip-news.md) | done |
| 0198 | [Booking mail reaches the trip within minutes](0198-booking-mail-reaches-the-trip-within-minutes.md) | done |
| 0199 | [Pi's model list at startup](0199-model-list-at-startup.md) | done |
| 0200 | [Code cleanup](0200-code-cleanup.md) | done |
| 0201 | [Test audit cleanup](0201-test-audit-cleanup.md) | done |
| 0202 | [Flights that share a booking reference](0202-flights-that-share-a-reference.md) | done |
| 0203 | [One-off Inbox intake failures stay quiet](0203-quiet-one-off-inbox-failures.md) | done |
| 0204 | [Trip updates only for a real change, and with its details](0204-trip-updates-that-say-what-changed.md) | done |
| 0205 | [Watches that run only on days with a calendar event](0205-watches-that-follow-the-calendar.md) | done |
| 0206 | [Train watches that follow a calendar event's time](0206-train-watches-that-follow-an-event.md) | done |
| 0207 | [Home control by default, confirmation for settings and risky actions](0207-home-control-by-default.md) | done |
| 0208 | [MCP tools by default, confirmation for changes](0208-mcp-tools-by-default.md) | done |
| 0209 | [A comment and what is forwarded with it are one turn](0209-forwards-and-comments-are-one-turn.md) | done |
| 0210 | [Jev 1.16 and rechecked thresholds](0210-jev-1-16.md) | done |
| 0211 | [Photo checks in shadow mode](0211-photo-checks-in-shadow.md) | done |
| 0212 | [Open the session file directly](0212-open-the-session-file-directly.md) | done |
| 0213 | [Marktplaats search fix and our own package lock](0213-marktplaats-search-and-packages.md) | done |
| 0214 | [Pi 1.12.0](0214-pi-1-12.md) | done |
| 0215 | [Cheaper web searches](0215-cheaper-web-searches.md) | done |
| 0216 | [Strip invisible tag characters from outside text](0216-strip-invisible-tag-characters.md) | done |

Start new plans from [the template](TEMPLATE.md). Run `scripts/check-plans`
before every commit.
