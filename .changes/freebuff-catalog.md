### Added

- **Freebuff has a model catalogue again.** The provider shipped no
  `ProviderModels` entry and no fetcher, so its page listed nothing, the session
  banner's "Switch model" had no options, and `/v1/models` never advertised an
  `fb/...` id — the only way in was hand-typing a model string. The list now comes
  from the Freebuff CLI 0.2.38 build itself (`internal/providers/freebuff_models.go`),
  in the CLI's own order, and drives the page, the picker and the free/premium badge.

### Fixed

- **The model → root-agent table was a CLI generation behind.** Five mapped ids
  (`glm-5.2`, `glm-5.3-flash`, `mimo-v2.5`, `muse-spark-1.2-contributor`,
  `gpt-5.6-luna`) were mapped to agents while eleven models the current CLI offers
  were absent; an unknown id did not fail, it was silently served by `base2-free`.
  The table is now transcribed from the CLI's own agent maps, including the
  `base3-fast-free-deepseek-flash` route for `deepseek-v4-flash-fast` (a different
  agent prefix, not a variant) and the `base2-free-*` ids that have no base3 agent.
  An id in neither map is refused with `unknown_freebuff_model` **before** a seat is
  claimed, instead of being downgraded.
- **Freebuff refusals are classified by provider.** A ban (`account_banned`,
  `banned`, `tos_violation`) now disables the account through the classifier rather
  than waiting for something else to notice; a waiting room (`waiting_room_required`)
  and a model lock (`model_locked`) park the seat for a minute; a country gate parks
  it for thirty. Scoped to `freebuff` — no sibling provider sees these markers.
- **One CLI user agent.** `providers.FreebuffCLIUserAgent` is now the single source
  for the session, agent-run and dashboard-probe call sites; the probe used to carry
  its own copy of `codebuff-cli/0.0.138`.

### Changed

- **Session admission uses the CLI's current route and fingerprint.** Admission moved to
  `POST /api/v1/freebuff/session/admission` in the 0.2.x client, and the CLI sends a header set
  this executor did not: `x-freebuff-client-version: 0.2.38`, `x-freebuff-wallet-spend-limit:
  session`, `x-freebuff-multi-session: 1`, `x-freebuff-purchase-continuity: 1` beside the model.
  The call is feature-detected: admission first, and only a **404/405** on that path falls back to
  the legacy `POST /session` — a 401/409/429 is the verdict itself and is never retried on the old
  route, so a dead token does not double the admission traffic. `providers.FreebuffCLIClientVersion`
  carries the version, next to the user agent.
- **A dead Freebuff token retires the account instead of being retried.** The live service answers a
  spent token with `401 {"error":"unauthorized","message":"Invalid API key"}`; the extracted error
  text is the short code, so the account stayed active and every later request paid the same round
  trip while the dashboard only showed `status: error`. A 401 carrying `unauthorized` /
  `invalid api key` / `token expired` now disables the connection through the classifier, matching
  what `probeFreebuff` already reported for the same answer.

### Fixed (client-facing)

- **An upstream `401` no longer reaches the client as a `401`.** That status reads as "your API key is
  invalid" to a CLI, and the key it names is not the one that failed — it is the gateway's upstream
  account. It now takes the same retryable lane as the other refusals (`429` with `Retry-After: 1`,
  `code: upstream_auth_failed`), while `X-Axonrouter-Upstream-Status: 401` and the diagnostic body
  keep the real verdict for the operator. Verified end to end against a spent Freebuff token: client
  `429`, header `401`, connection disabled in the same request.
