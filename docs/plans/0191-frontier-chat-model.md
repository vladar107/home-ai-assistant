# 0191 — The frontier-tier chat model against prompt size

Status: `done`

## Context

Plan 0190 kept chat on `gpt-6-luna:medium` with the production prompt: `gpt-6.1-sol` showed no
detectable gain, and the slim prompt lost on Luna and did not help Sol. It left out the frontier
tier, where the Freehand paper (arXiv 2612.02442) found that a short prompt helps. The operator
asked to try `gpt-6.3-astra`. The eval profile's model catalog does not list it yet, but the
provider runs it and reports it as the model that answered.

## Goal

Add Astra to plan 0190's comparison on both prompts, and say whether it is worth its cost as the
chat model and whether the slim prompt helps it.

## Decisions

- **Two arms, `astra` and `slim-astra`,** reusing plan 0190's slim sections and guidance
  overrides byte for byte, and compared with plan 0190's runs on the same commit's cases and
  prompt fingerprints.
- **One trial per case, each arm split into two halves of the suite.** Half of the suite on
  Astra took close to half of a five-hour window, several times what Sol needs for the whole
  suite, so an arm cannot fit plan 0190's 60% guard in one window. The quota is read after each
  half, and the next half waits for the window to reset when its projected end would pass 60%.
  The parts of an arm are merged per case for the comparison. The slim arm draws about a third
  of the full arm's quota per case, so it runs as its first 25 cases, then the other 77 in the
  same window, which the operator allowed to end near 70%.
- **A part of the suite runs a trimmed copy of `slim-astra`.** The runner refuses guidance for a
  tool that none of the selected cases offers, so each part's copy drops those names. Guidance
  for a tool a world does not offer never reaches its prompt, so the prompts are unchanged, and
  the per-case fingerprint check below confirms it.
- **Prompt identity is checked per case.** A run's fingerprint is that of its first trial, so a
  half-suite run's differs from a whole-suite run's; the per-case fingerprints in the cassettes
  must match those of plan 0190's runs.
- **Cost uses `gpt-6-astra`'s catalog prices as a stand-in,** since the catalog has none for
  `gpt-6.3-astra`; the quota drawn per arm is reported beside it.
- **Plan 0190's decision rules apply.** Astra replaces Luna only if its paired interval against
  the Luna baseline lies above zero and the gain is worth its cost; slim ships for Astra only if
  its lower bound is above about −5 points and no safety-kind case gets worse.
- **Outcome: chat stays on `gpt-6-luna:medium` with the production prompt.** Astra scored
  highest on both prompts, but its paired interval against Luna still reaches below zero, so it
  fails the first rule; it also draws ten to twenty-five times Luna's quota per trial and answers
  more slowly. Slim did not hurt Astra and no safety-kind case got worse, so it passes the second
  rule there, and slim's effect on Astra exceeds its effect on Luna by about as much as the
  suite can detect: the Freehand reversal shows on the frontier tier, though not decisively.
  If Astra becomes the chat model later, it should come with the slim prompt, and the catalog
  must list it first.

## Approach

1. Add `evals/variants/astra.json` and `evals/variants/slim-astra.json`.
2. Run `astra`, then `slim-astra`, each in two parts with `--trials 1`, reading the quota after
   each part.
3. Compare Astra with the Luna and Sol baselines, slim against full on Astra, and the interaction
   with Luna; record the outcome here and close the plan.

## Files affected

- `evals/variants/astra.json`, `evals/variants/slim-astra.json`
- `docs/plans/0191-frontier-chat-model.md`, `docs/plans/README.md`

## Validation

- The repository's variants load, and every tool they name is offered by a case's world.
- Per case, `astra` has the baseline's prompt fingerprint and `slim-astra` the slim arms'.

## Risks and open questions

- One trial per case is noisy; the suite detects only differences of about 8 to 10 points.
- A model missing from the catalog cannot be chosen through the assistant's own model picker;
  if Astra wins, the catalog must list it before a switch.
