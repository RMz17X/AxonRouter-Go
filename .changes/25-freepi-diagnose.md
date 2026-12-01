### Fixed

- **A free-pi failure that carries no refusal envelope can no longer park the account.** The
  body-aware classifier parsed the envelope and, when nothing parsed, fell through to the generic
  rules — where a `403` becomes an account-wide lock and a `404` lands in the banned-account class
  (durable, 24 h, and the quota auto-release cannot lift it). One unreadable response from an edge
  proxy or a plain-text 404 was therefore enough to park every seat. free-pi verdicts are seat-scoped
  by contract, so an unparsed one now degrades to a bounded seat-scoped park (2 min for `429`,
  5 min for `401/403/404`, 60 s for `5xx`) and the chain keeps moving.

### Added

- **`GET /api/providers/free-pi/diagnose` answers "which layer refused me?"** with evidence instead
  of a guess. free-pi can answer `429` from the sign-in endpoints, from the chat lane (per IP:
  `hourly_ceiling`, `daily_cap`, `rolling_cap`), or the gateway can synthesize it when every
  connection is already parked. The endpoint reports the gateway's own view of each connection
  (`rateLimitedUntil`, `modelLocks`), probes `GET /me`, spends one token on a chat completion against
  `particle`, returns the upstream status and refusal `code` verbatim, and closes with a verdict
  sentence — including the case where a fresh token cannot help because the limit is the gateway's IP.
