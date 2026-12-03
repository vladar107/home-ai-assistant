# 0182 — Deploys recreate the app when its config files change

Status: `in-progress`

This is a retrospective record: it was written after the script change was drafted.

## Context

`scripts/deploy-app-nas` copies the Telegram users file, the NAS roots file, and the MCP
catalog to the NAS and then runs `docker compose up -d home-agent`. The application reads
those files only at startup. When the image digest and the Compose configuration are
unchanged, Compose keeps the running container, so a deploy that changes only one of those
files reports success while the application keeps the old contents. The operator then has to
restart `home-agent` by hand, as the operations guide told them to for the MCP catalog.

`runtime.env` and the Compose files are not affected: their values become part of the
container's configuration, which Compose already compares.

## Goal

A deploy that changes any copied config file leaves `home-agent` running with the new file,
says so in its output, and fails if the container was not recreated.

## Decisions

- Detect a change on the NAS by comparing the uploaded file with the one it replaces (`cmp`)
  before the move. A missing target counts as changed.
- Record changed file names in `deploy/restart-pending` instead of a shell variable, and clear
  it only after the container was recreated, so a deploy that stops after the copy (a failed
  pull, a lost connection) still recreates the container on the next run.
- Use `up -d --force-recreate home-agent` instead of `up -d` followed by `restart`, so a
  deploy that also changes the image starts the container once.
- Check the result by comparing the container ID before and after; fail with a message when
  it did not change.

## Approach

1. Replace the three copy blocks with one `copy_config` function that uploads, compares,
   records the change, and moves the file into place with mode 600.
2. In the remote step, read the marker: when it is non-empty, print the changed names,
   force-recreate, verify the new container ID, and remove the marker; otherwise run `up -d`
   as before.
3. Document the behavior in the Deploy section of `docs/operations.md` and drop the manual
   restart step from the MCP servers section.

## Files affected

- `scripts/deploy-app-nas`
- `docs/operations.md`

## Validation

- `shellcheck` and `bash -n` on the script.
- The generated remote step run against a stand-in `docker` for: no marker, a marker, a
  marker whose recreate leaves the same container, and a first deploy with no container.
- The copy step's comparison run locally for a new, an unchanged, and a changed file.
- Live: the operator's next deploy that changes only a config file prints the changed names
  and `ps` shows a new container.

## Risks and open questions

- Docker secrets synced by `scripts/nas-sync-secrets` are files too; a changed secret value
  with an unchanged image still needs a manual restart. Out of scope for this ticket.
