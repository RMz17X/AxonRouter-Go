### Changed

- **A refused upstream no longer answers 5xx to clients.** Upstream `429`, `402`
  and `403` were masked to `503 upstream_unavailable — "Upstream capacity
  temporarily exhausted"`, and CLI agents read that as "the gateway is down" and
  end the turn instead of retrying. They now answer `429` with `Retry-After: 1`
  and `code: upstream_rate_limited` (`type: rate_limit_error`), which every
  client's retry path handles; `X-Axonrouter-Upstream-Status` still carries the
  real verdict for the operator.

### Added

- **Bulk enable / disable in the provider page.** The connections card had selection checkboxes and a
  delete action, but no way to bring a retired pool back: after 1856 dahl accounts were disabled, the
  only routes back were one toggle per row or raw SQL. The toolbar now carries **Enable (n)** /
  **Disable (n)** for the selection and **Enable All** for the whole pool, both through
  `POST /api/providers/bulk-active`.
- **The id path of `bulk-active` is one statement and provider-scoped.** It used to loop one
  `SetConnectionStatus` per id — a thousand-selection click paid a thousand round trips — and it did
  not scope the ids to the named provider. `Repo.SetConnectionsActive(provider, ids, active)` now
  issues a single `UPDATE … WHERE provider = ? AND id IN (…)`, so an id from another provider is
  unreachable, and `ids` without a provider is rejected.
