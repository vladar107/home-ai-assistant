# 0215 — Cheaper web searches

Status: `done`

## Context

The vendored `pi-web-search` 1.6.0 runs each search as a model request at the chat's own effort, so
a Research run at `high` also searches at `high`. The tokens of a search are not counted anywhere:
the request is made inside the extension and Pi never reports it. Upstream 2.0.0 runs searches at
the lowest level the model supports, returns token usage for virtual models, and sends the prompt in
the format the Responses API documents.

## Goal

A search costs the same at any chat effort, answers stay as good, and its tokens show in the token
metric.

## Decisions

- Port by hand into `third_party/pi-web-search/src`. The directory holds the search check from plan
  0059 and must never be overwritten.
- Searches default to `low`, not to upstream's minimum. That minimum is `none` on models that can
  switch reasoning off, and on `gpt-6-luna` it searched more often and used more tokens than `low`
  (results below). Other models that allow `none` were not measured. A model without `low` gets its
  next supported level.
- `thinking` in `web-search.json` sets another level, as upstream; `off` leaves the choice to the
  provider. The application writes no such file.
- Upstream reports usage only for virtual models. The Codex response carries the same numbers, so
  the extension reads them there and returns them with the tool result.
- Search tokens go to `home_agent.model.tokens` with `home_agent.call="search"`, the search's own
  model and effort. They stay out of the turn's usage, `/status`, and a task's progress, which
  describe the turn's own model calls. The dashboard's total cache share now includes searches; its
  breakdown shows them as their own row.
- Left out: DeepSeek, Ollama, Antigravity and virtual models, `urls` and `url_context` (plan 0051),
  and fixes for providers the application does not use.

## Approach

1. Measure the current version on ten questions.
2. Port the effort, the setting, the message format, and usage. Update `VENDORED.md`.
3. Record the usage of a `web_search` result in the Pi runtime and the telemetry.
4. Measure again, and run the live search check from plan 0026.
5. A fresh test-writer covers the request, the usage, and the metric.

## Files affected

- `third_party/pi-web-search/src`, `third_party/pi-web-search/VENDORED.md`
- `internal/runtime/pi/runtime.go`, `internal/observability/telemetry.go`, and tests
- `docs/operations.md`

## Validation

- The Go checks, the plan check, and the real-Pi smoke test.
- The same ten questions before and after, comparing time, tokens, and answers.
- A live turn on the real Pi that searches twice, and one where the check denies.

## Results

Two passes of ten questions on 2026-12-29, except `high`, which had one. Each cell is the mean per
search.

| Model | Effort | Seconds | Input tokens | Output tokens |
| --- | --- | --- | --- | --- |
| gpt-6.1-sol | high | 12.7 | 17,000 | 252 |
| gpt-6.1-sol | medium | 11.3 | 12,500 | 219 |
| gpt-6.1-sol | low | 11.0 | 11,800 | 201 |
| gpt-6-luna | high | 8.6 | 13,200 | 242 |
| gpt-6-luna | medium | 8.1 | 11,000 | 201 |
| gpt-6-luna | low | 6.9 | 11,200 | 165 |
| gpt-6-luna | none | 8.6 | 14,400 | 224 |

- The saving is clear against `high` and small against `medium`: most input tokens are the search
  results, which do not depend on the effort. Single searches vary more than the levels do.
- Answers at `low` held up against `medium` and `high` in both passes. On `gpt-6-luna`, `medium` once
  gave an outdated rate and once missed a nominee where `low` was right; `low` gave the day a rate
  change was announced instead of the day it took effect. `none` once could not find a release date.
- The live check passed on Pi 1.10.0 and 1.12.0: two searches per turn at `low` with the chat at
  `medium` or `high`, usage on every result, and a cited answer. A denied query ran no search.

## Risks and open questions

- A question that needs reasoning across many pages may do worse at `low`. The chat model still
  reasons over the results at its own effort and can search again.
- Live Research runs were not compared; watch their quality after the deploy.
