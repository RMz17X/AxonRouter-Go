### Changed

- **A finished credential leaves routing, whatever provider it belongs to.** `402 Payment Required`,
  or a `401/403` whose body names a spent balance or a revoked key (`insufficient_quota`,
  `available tokens exhausted`, `invalid_api_key`, `insufficient credit`, …), now disables the
  connection instead of parking it for a cooldown that waiting cannot fix. This is the general form of
  the `provider == "dahl"` branch that used to sit in the chat fallback — a provider-name check that
  only one company could ever hit.
- **A provider that owns its credential policy keeps it.** `minimax-code` / `minimax-code-global`
  answer `402` for a plan that resets, so their rule stays "park until the reset window" and the
  generic rule is skipped for them explicitly (`ownsCredentialPolicy`), not by accident of classifier
  ordering. `free-pi` stays model-scoped for the same reason.
- **A disabled connection carries no cooldown.** The account lock is skipped when the verdict
  disables the row, so the dashboard does not imply it recovers by waiting.
- **The dashboard's model test acts on the same rule.** A probe is read-only for routing with this one
  exception: when the provider says the credential is finished, the account that answered is disabled
  and the test result names it (`disabledConnectionId`). The chat layer publishes the answering
  connection in `X-Axonrouter-Connection-Id`, so a probe can tell which account to retire.
- **A provider with no active connection no longer reads as "available".** `IsProviderAvailable`
  returned `true` whenever the active list came back empty, so a provider whose accounts had all been
  retired still appeared healthy: `/v1/models` advertised it and every request was accepted, then
  failed deep in routing. A provider that has rows but none active is now reported unavailable; a
  provider with no rows at all keeps the benefit of the doubt.
- **The combo path uses the same rule.** `combo.go` carried its own `provider == "dahl"` branch for
  `402`/`401`; it now calls the classifier, so combo requests honour the per-provider policies too.
- **A refused upstream no longer answers 5xx to clients.** Upstream `429`, `402` and `403` were masked
  to `503 upstream_unavailable — "Upstream capacity temporarily exhausted"`, and CLI agents read that
  as "the gateway is down" and end the turn instead of retrying. They now answer `429` with
  `Retry-After` and `code: upstream_rate_limited` (`type: rate_limit_error`), which every client's
  retry path handles; `X-Axonrouter-Upstream-Status` still carries the real verdict for the operator.
