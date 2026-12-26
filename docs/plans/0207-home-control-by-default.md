# 0207 — Home control by default, confirmation for settings and risky actions

Status: `done`

## Context

Plan 0039 let the assistant reach only the entities the household exposed to
Assist by hand, plus those labelled `assistant-confirm`. Each control nobody
thought of in advance ends in "I can't". Asked to reset maintenance counters,
the assistant could read them, but their reset buttons were not exposed. Of
the controls in the household's Home Assistant, only a small share is exposed.

Exposing everything to Assist does not solve it. Assist's tools have nothing
for selects, numbers, or times, they act at once on settings too, and the live
context would grow to several hundred entities on each read.

Home Assistant already gives a non-admin token what a default needs:

- The entity registry carries each entity's category (`config` for settings),
  integration, labels, and device.
- `GET /api/services` says which entities a service targets. Restarting Home
  Assistant or purging its history has no entity target.

## Goal

The assistant can use a control in Home Assistant that nobody exposed or
labelled. Everyday controls run at once. Settings and risky actions ask for one
Confirm. The operator marks exceptions, not permissions.

## Decisions

- **Calendar and Gmail stay read-only.** The operator decided this. Editing in
  other integrations and the default for new MCP servers are a separate plan.
- **Every entity gets one tier, from the registry.** The first match wins:
  1. *Hidden*: never listed, read, or called. Parcel integrations, companion
     app entities, `person`, `device_tracker`, `zone`, and `calendar`, and
     anything labelled `assistant-hidden`. These belong to one person, and the
     home is shared. An entity exposed to Assist or labelled
     `assistant-confirm` keeps what it has today, unless it carries the label.
     Exposure never opens a calendar. Assist's live context still shows an
     exposed entity with the label.
  2. *Confirm*: the `assistant-confirm` label, the sensitive domains and cover
     classes of plan 0039, the `config` category, entities without a registry
     entry, restart buttons, and `automation`, `notify`, scripts, and scenes
     that are not exposed, because they can wrap anything or reach someone
     outside the home. A switch hidden in Home Assistant, which may stand behind
     a lock, and a group with a member of this tier belong here too.
  3. *Direct*: everything else, including `diagnostic` buttons.
- **Exposing a setting or a script by hand makes it direct**, because that is
  an explicit choice. It never does so for the label or a sensitive domain.
- **The service can raise the tier, never lower it.** These always confirm: a
  service from outside the entity's own domain (an integration's own services,
  such as deleting a map), `send_command` on a vacuum, and any service whose
  name starts with `delete`, `remove`, or `clear`. A service field that names more
  entities takes the strictest tier among them, and refuses a hidden one.
- **Only services that target the entity are callable**: the service's target
  must match its domain, integration, and supported features. A service that only
  returns data is not offered. A service with no entity target is refused, so restart, reload, purge, and backup stay out of
  reach. The token stays non-admin.
- **Outside content keeps its rule.** After the conversation has read outside
  content, a direct call becomes a proposal, as for today's home actions.
  Scheduled runs still get no home actions.
- **Assist's own tools stay** as the fast path for exposed devices. A sensitive
  entity exposed by mistake, or a group with such a member, still withholds them,
  but no longer stops `ha_service_call`, which knows each entity's tier.
- **A call that cannot work is refused before any card**: a missing required field,
  or an entity that is unavailable now, which Home Assistant would ignore.
- **A failed registry read refuses calls**, because no tier is known.

## Approach

1. Snapshot: read category, integration, device, and area from the registries,
   and compute each entity's tier. Keep the live-context check.
2. Replace `ha_confirmed_devices` with `ha_devices`. It takes words from a
   name, device, or area, and returns matching entities with ID, state, options
   or range, the services they accept, and whether a call asks first. Without a
   filter it lists devices with counts, so the result stays small. It never
   says that hidden entities exist.
3. `ha_service_call`: accept any entity that is not hidden and a service as
   `name` or `domain.name`. Validate the target and fields, then run or propose
   by tier. Execution of a confirmed call checks the entity again. Pending
   proposals from before the change stay valid.
4. `ha_history`, charts, and watches resolve any sensor that is not hidden.
   Exposed names win when a name is ambiguous.
5. Guidance: before saying something at home cannot be done, look for it with
   `ha_devices`; never tell the user to expose a device.
6. Extend the Home Assistant simulator with category, integration, device, and
   service targets. Add eval cases: an unexposed counter reset runs at once, a
   setting change proposes, and a hidden entity is not offered.
7. Update README, architecture, and operations: exposure becomes optional, and
   the `assistant-hidden` label is new.
8. Rollout: label personal sensors that do not come from the companion app
   `assistant-hidden` before the deploy. After it, remove the reset buttons
   exposed by hand as a stopgap.

## Files affected

- `internal/connectors/homeassistant/` (`snapshot.go`, `confirmed.go`,
  `tools.go`, `watch.go`, `chart.go`)
- `internal/testutil/homesim/`, `internal/eval/`, `evals/cases/`
- `internal/chart/tool.go` for the sensor wording
- `README.md`, `docs/architecture.md`, `docs/operations.md`

## Validation

- Integration tests against the simulator, one per rule: each tier, a service
  that raises the tier, a refused service without an entity target, a hidden
  entity in every tool, outside content, a failed registry read, and a sensitive
  entity exposed by mistake.
- The full test, vet, build, and plan checks, then the new and existing home
  eval cases.
- On production: reset a counter by voice, change a cleaning mode, and change a
  setting, which must ask first.

## Risks and open questions

- An integration may forget to mark a setting as `config`, and then it runs at
  once. The `assistant-confirm` label corrects it.
- A new personal integration is visible to the whole household until it is
  labelled `assistant-hidden`. Operations will say so beside "add a device".
- Direct home actions have no Undo, as today.
- The two tools are now always declared, which adds a little to each prompt.
