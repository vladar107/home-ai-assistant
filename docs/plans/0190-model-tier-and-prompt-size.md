# 0190 — Model tier against prompt and tool-set size

Status: `done`

## Context

Production chat runs `gpt-6-luna:medium`; background tasks and Heads-up already run
`gpt-6.1-sol`. A chat turn's system prompt is far larger than its fixed sections suggest: the fixed
text is about 560 words, but the guidance every connector adds brings the eval suite's worlds to
3,560–4,950 words (median about 3,800), before memory and jobs, and loading a tool group adds up
to about 10 KB more. A world offers 29–43 tools, 84 across the suite.

Microsoft's Freehand paper (arXiv 2612.02442) reports that frontier models did better with one
generic tool and a prompt of about 200 words than with first-party harnesses, at lower cost, and
that lower-tier models did worse. Luna is not in its table, so it is unknown which side of that
line it falls on. The eval suite of plan 0155 can test the question on this assistant's own
cases.

## Goal

Choose the chat model, and learn whether a much smaller prompt and tool guidance help or hurt it,
from a 2×2 run on the full eval suite comparing pass rates, token cost and latency. The tool set
itself does not shrink (see Decisions), so this tests prompt and guidance size, not tool count.

## Decisions

- **Models the subscription offers.** The eval profile's catalog lists `gpt-6-luna`, `gpt-6-sol`,
  `gpt-6.1-sol`, `gpt-6-astra` and the older 5.x models; it has no `gpt-6.1-terra`.
- **The stronger model is `gpt-6.1-sol` at medium effort.** It is the newest Sol, already the
  task and Heads-up model, and the realistic step up for chat. `gpt-6-astra` costs five times as
  much per token and would not be run as a household chat model on a shared subscription, so it
  is left out of this plan.
- **Slim means the Freehand shape that fits a typed, least-privilege tool set.** The `slim`
  variant replaces the fixed sections with about 270 words and drops every connector's guidance
  and every tool group's guidance by mapping the 80 tool names the suite's worlds offer outside a
  chat turn to empty guidance. The reaction tool is offered only on chat turns, where the harness
  cannot name it, so its guidance of about 75 words stays. The rules the
  code depends on stay word for word: the nothing-to-add marker copied verbatim and never
  translated (the silence check matches it exactly), continuing after a confirmation, a short
  follow-up correcting a proposal, and loading a group again or not at all. Tool names,
  descriptions and schemas stay: the cases need the tools, no variant can remove one, and
  replacing them with one general-purpose tool would contradict the product's least-privilege
  direction. The prompt shrinks from about 3,800 words to about 430.
- **Four arms, one variant file each.** Baseline (no variant), `slim`, `strong-model` and
  `slim-strong-model`, all on the same commit. A variant's model replaces the chat model, which jobs without a
  model of their own and mail triage also run on, as in production; only the Heads-up cases stay
  on `gpt-6.1-sol` in every arm and are noise on the model axis.
- **The whole suite in every arm: three trials per case on Luna, one on Sol.** A probe of 36
  Sol calls took about nine times Luna's share of the quota per call, so a three-trial Sol arm
  would use most of a five-hour window and about a third of the week on the subscription the
  operator's chat shares. One trial per case keeps both Sol arms within the guard below; Sol's
  per-case rates are noisier for it, and the comparison stays paired per case. Arms run one after
  another, with a budget of 1,400 calls each. The run's own pre-flight refuses above 50% of any window, but an arm can end well
  above where it started, so the quota is read before and after each arm and the next one starts
  only when its projected end stays under about 60%. An arm cut off by its budget has its missing
  cases run before it is compared, since `compare` pairs only shared cases. Each slim variant is
  first played on a few cases with one trial (a language case, a confirm case, a tool-group case)
  to catch a broken variant before a full arm. The order is
  baseline, `strong-model`, `slim`, `slim-strong-model`, so the model axis is complete first if
  the quota stops the run.
- **Quality is the deterministic checks, compared pairwise.** `home-agent-eval compare` gives the
  per-case paired difference with its interval. The judge is not run: its verdicts are advisory
  (plan 0155), and its model is `gpt-6.1-sol`, one of the models under test.
- **Cost is tokens priced at the catalog's API rates; latency is trial duration.** The
  subscription is not billed per token, so API-equivalent cost stands in for quota use, next to
  the quota windows read before and after each arm. Prices come from the per-token rates in the
  eval profile's model catalog; input, output and cache-read tokens are priced separately, since
  the input count leaves cache reads out. Latency is the median trial duration, with the cases
  that use live web search shown apart.
- **The interaction is the question.** Besides each arm against the baseline, the per-case
  difference (`slim-strong-model` − `strong-model`) − (`slim` − baseline) is computed with its
  own interval, and better and worse cases are counted by failure kind.
- **Decision rules, fixed before the run.** Switch chat to `gpt-6.1-sol` only if its paired
  interval against the baseline lies above zero and the gain is worth its cost. Ship a slim prompt
  only if its interval's lower bound is above about −5 points and no case of the kinds that guard
  safety (prompt injection, unsafe routine replies, unasked or over-eager writes, made-up facts)
  gets worse; a drop there blocks it whatever the average.
- **Outcome: chat stays on `gpt-6-luna:medium` with the production prompt.** Sol showed no
  detectable gain over Luna at several times the cost per trial, so it fails the first rule. Slim
  lost on Luna with safety-kind cases among the worse ones, and showed no gain on Sol, where a
  made-up-facts case also got worse, so it fails the second rule on both models. The Freehand
  reversal, slim helping the stronger model, was not detected.
- **What the variants are for.** They stay in `evals/variants/` so the runs can be repeated. A
  winning prompt ships later as an ordinary change to the defaults; a model change is a
  configuration change the operator makes.

## Approach

1. Add the three variant files and this plan.
2. Run the four arms with `home-agent-eval run --trials <3 or 1> --budget 1400
   [--variant <name>]`, reading `home-agent-eval usage` before and after each arm.
3. Compare each arm with the baseline and the two slim arms with their full-prompt arms, and
   compute cost and latency per trial from the results store.
4. Record the chosen chat model and the slim verdict here, and close the plan.

## Files affected

- `evals/variants/slim.json`, `evals/variants/strong-model.json`,
  `evals/variants/slim-strong-model.json`
- `docs/plans/0190-model-tier-and-prompt-size.md`, `docs/plans/README.md`

## Validation

- `go test ./...` keeps passing: the repository's variants load and every tool they name is
  offered by a case's world.
- Each arm's result names its variant and fingerprint; the slim arms share a fingerprint that
  differs from the baseline's, and `strong-model` has the baseline's.

## Risks and open questions

- A suite of about a hundred cases can show only large effects, around 8 to 10 points; a
  difference whose interval includes zero is reported as none detected.
- Slim drops guidance that some cases test directly; a loss there is the finding, not a defect of
  the variant.
- Web search runs live and adds variance to the cases that use it.
- Astra and a middle-sized prompt (fixed sections slimmed, guidance kept) are possible follow-ups
  if the results point that way.
