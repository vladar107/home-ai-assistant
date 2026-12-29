# 0213 — Marktplaats search fix and our own package lock

Status: `done`

## Context

The Marktplaats server is built from upstream commit `6a02326`. A date sort returns at most 30 rows
a page, but that commit steps by 100, so `check_new_listings` can miss new ads. Upstream fixed this
in `98632c9`, its newest commit, and now dates "Vandaag" and "Gisteren" in Dutch time.

Upstream's lock file still has six runtime packages with known vulnerabilities: authlib, pyjwt,
cryptography, joserfc, dnspython and opentelemetry-api. The risk is low: the server has no login,
only clients on `home-mcp` reach it, and those clients send none of the affected input.

## Goal

- Date-sorted searches and `check_new_listings` skip no ads between pages.
- The image has no Python package with a known vulnerability that has a fix.

## Decisions

- **Move the pin to `98632c9`.** The diff changes paging, dates and one new dependency, `tzdata`. It
  reaches no new hosts, so the egress filter stays.
- **Keep our own `uv.lock` beside the Dockerfile** instead of waiting: upstream has not touched the
  affected packages and gives no date. It starts from upstream's lock file and upgrades only the six
  packages, and what they require.
- **Build with `uv sync --locked`, not `--frozen`.** `--frozen` would silently install a lock file
  that misses a dependency added by a later upstream commit. `--locked` fails the build.
- **Move uv to 0.14.0.** Its breaking changes do not affect a single `uv sync` on Linux.
- **Leave the rest of the lock file alone.** It also lists development tools and packages for Python
  3.10, some with known vulnerabilities (filelock, virtualenv, dnspython 2.8.0). The image never
  installs them.

## Approach

1. Move the upstream pin, in its own commit.
2. Add the lock file, move uv, switch to `--locked`, and describe the update in the README.

## Files affected

- `mcp-servers/marktplaats/Dockerfile`, `mcp-servers/marktplaats/uv.lock`
- `mcp-servers/README.md`

## Validation

- Build the stack locally and run `smoke/client.py` and `smoke/probes.py` as `scripts/smoke` does.
- Compare `check_new_listings` with a page-by-page search over the same day.
- Check the installed versions, and check them against OSV.
- Build with upstream's old lock file and see the build fail.

## Risks and open questions

- A later upstream bump also needs the lock file made again. Delete ours once upstream's own lock
  file is clean.
