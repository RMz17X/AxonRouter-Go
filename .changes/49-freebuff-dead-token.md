### Changed

- **A dead Freebuff token retires the account instead of being retried.** The live
  service answers a spent token with `401 {"error":"unauthorized","message":"Invalid API key"}`;
  the extracted error text is the short code, so the account stayed active and every
  later request paid the same round trip while the dashboard only showed `status: error`.
  A 401 carrying `unauthorized` / `invalid api key` / `token expired` now disables the
  connection through the classifier, matching what `probeFreebuff` already reported for
  the same answer.

### Fixed (client-facing)

- **An upstream `401` no longer reaches the client as a `401`.** That status reads as "your API key is
  invalid" to a CLI, and the key it names is not the one that failed — it is the gateway's upstream
  account. It now takes the same retryable lane as the other refusals (`429` with `Retry-After: 1`,
  `code: upstream_auth_failed`), while `X-Axonrouter-Upstream-Status: 401` and the diagnostic body
  keep the real verdict for the operator. Verified end to end against a spent Freebuff token: client
  `429`, header `401`, connection disabled in the same request.
