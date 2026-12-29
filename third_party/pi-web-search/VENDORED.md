# Vendored: pi-web-search

- Source: npm package `pi-web-search` 1.6.0 (upstream
  `github.com/ttttmr/pi-web-search`, git head
  `eb72d5553a47fc0803887c5c7e673a32e04fca57`).
- Integrity: `sha512-UwUDER9JoA/EwoTeJQZKQ23FctfY4o6ygFrahsRKeHBYExiadr4SMzJbqh6uScYtZGWrF1BJQ0A7UUsIj1NuWg==`,
  checked against the downloaded tarball.
- Vendored: 2026-09-27, for plan
  [0026](../../docs/plans/0026-web-weather-and-pdf-tools.md).
- `package.json` and `README.md` are copied from the tarball unmodified.
  Neither the tarball nor the upstream repository ships a licence file;
  `package.json` and the README declare MIT, so `LICENSE` holds the standard
  MIT text with the author named in `package.json`.
- `src/` is modified (2026-10-04, plan
  [0051](../../docs/plans/0051-confirm-actions-after-outside-content.md)):
  the `urls` argument of `web_search` and its code paths in `web_search.ts`
  and `index.ts` are removed; the `url_context` tool, `src/url_context.ts`,
  and the model-scoped tool manager that only existed to deactivate
  `url_context` on non-Gemini models are removed. The model must not hand
  addresses to the search provider; `fetch_page`, with its SSRF guard and
  exposure gate, is the one way to read a given address. The README still
  describes the removed `urls` argument and `url_context`; it is left as
  upstream. `format.ts` keeps its now-unused URL-context helpers.
- `src/` is modified again (2026-10-08, plan
  [0059](../../docs/plans/0059-search-after-outside-content.md)): the new
  `src/search_check.ts` posts each query to the application's search check
  (`HOME_AGENT_SEARCH_CHECK_URL`, with the turn's bearer token) and
  `webSearch` in `web_search.ts` returns the decision's text instead of
  searching unless the application answers `allow`. A missing endpoint, a
  failed or slow request (5 s), or a malformed answer also means no search.
  The hook is that one call at the top of `webSearch`.
- `src/` is modified again (2026-12-29, plan
  [0215](../../docs/plans/0215-cheaper-web-searches.md)) with changes ported by
  hand from 2.0.0 (git head `a891147a796dd593a1b44827fbda755f220df614`,
  integrity
  `sha512-TDtGeBxXazRbPDenRaUJit1OiPelTmYqScL/we3g/xmEV+3ryM6mf9pZ8xoJ6+tOizKIVvCoBIMRTHpmAL8MAA==`):
  - an OpenAI Responses search no longer runs at the conversation's thinking
    level. Upstream defaults to the model's minimum, which is `none` where the
    model allows it; ours defaults to `low`, because on `gpt-6-luna` `none`
    searched more and used more tokens. `thinking` in `web-search.json` sets
    another level, and `off` leaves the choice to the provider. The README still
    describes the inherited level; it is left as upstream;
  - the prompt goes to every OpenAI Responses provider as a list of messages;
  - a tool result carries the search's token usage. Upstream fills it only for
    virtual models; `toUsage` in `providers/openai.ts` is ours and reads it from
    the finished response. `details.effort` is ours too.

  Left out of 2.0.0: DeepSeek, Ollama, Antigravity, virtual models,
  `preferCurrentModel`, the Grok dialect for other gateways, `urls` and
  `url_context`, and its fixes for providers the application does not use.

The image copies this directory to `/usr/local/lib/home-agent/pi-web-search`.
The application loads `src/index.ts` with `--extension` only for principals
who have web access turned on; no `npm install` runs for it, since Pi's
extension loader resolves its Pi, `pi-ai`, `pi-tui`, and `typebox` imports.

To refresh, vendor the new version the same way, review the whole of `src/`
again, update this file, and re-run the live search check from plan 0026.
