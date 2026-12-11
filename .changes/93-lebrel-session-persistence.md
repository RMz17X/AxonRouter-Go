### Fixed

- **Lebrel: a renewed session survives a restart, and a dead account stays out of the rotation.**
  A cookie the gateway renewed lived only in the in-memory pool, so a restart — or a pool rebuilt from the stored row — resurrected the stale cookie the upstream had already refused. The session now travels with the turn counters through the same write path: the renewed cookie, the moment it was issued, and the death mark. Every one of them moves forward only, so a write can never carry an older cookie back over a newer one.

  Each account now carries a freshness marker (`sessionUpdatedAt`) and a death mark (`deadAt`). The marker is a timestamp and nothing else — no credential reaches a log line or a response through it. An account whose session the upstream refused and whose renewal failed is marked dead instead of parked: it is no longer a candidate, it is not alive, and it is not counted as connected in the provider stats. It comes back only when a session issued *after* its death mark arrives — the stale cookie that killed it cannot bring it back, and one carrying a fresher cookie means somebody actually re-signed the account in.

  The Petanian sync job sends the Collector's own refresh time (`last_refreshed`) as the marker, and the merge keeps the cookie that was issued last. A sync that carries an older cookie no longer rolls back the renewal the gateway just made.
