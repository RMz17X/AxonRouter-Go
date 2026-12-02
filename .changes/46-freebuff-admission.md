### Changed

- **Session admission uses the CLI's current route and fingerprint.** Admission moved to
  `POST /api/v1/freebuff/session/admission` in the 0.2.x client, and the CLI sends a header set
  this executor did not: `x-freebuff-client-version: 0.2.38`, `x-freebuff-wallet-spend-limit:
  session`, `x-freebuff-multi-session: 1`, `x-freebuff-purchase-continuity: 1` beside the model.
  The call is feature-detected: admission first, and only a **404/405** on that path falls back to
  the legacy `POST /session` — a 401/409/429 is the verdict itself and is never retried on the old
  route, so a dead token does not double the admission traffic. `providers.FreebuffCLIClientVersion`
  carries the version, next to the user agent.
