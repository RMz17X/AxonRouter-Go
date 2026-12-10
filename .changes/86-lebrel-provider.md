# lebrel provider

A first-class `lebrel` provider: a surface for the self-hosted Lebrel bridge,
an OpenAI-compatible front end for a pool of `lebrel.ai` session accounts.

lebrel.ai has no free inference API — an inference key (`leb_live_…`) only
spends prepaid credit, and a free account answers `402 insufficient_quota`. The
free allowance (20 chat turns per account per day, reset at 00:00 UTC) is only
reachable through the session cookie on the encrypted web endpoint, so an
operator runs a bridge that holds the account pool and speaks plain
OpenAI-compatible HTTP to whoever points at it.

The provider mirrors `croli`, which is the same shape: the bridge is the
upstream, so there is no Lebrel protocol left to emulate.

- The bridge URL is a per-connection field (`providerSpecificData.baseUrl`).
  The registry entry carries no `BaseURL`, so the provider is inert until an
  operator adds a connection.
- The model catalogue is discovered from the bridge's own `/v1/models`,
  cached per origin (5 min TTL, 60 s negative window, stale-while-revalidate)
  and pruned when a connection is created, edited or deleted. The upstream
  marks a model `selectable` only while its free window is open, so the pool
  changes with lebrel.ai's schedule.
- The failure vocabulary is classified provider-scoped, and the model/account
  split is the point: a `404 model_not_allowed` parks the model (every
  account gets the same refusal, so retiring them would empty the pool for a
  reason that has nothing to do with them), a `502 all_accounts_exhausted`
  parks the model until the daily reset, and a `401` retires the connection.

The dashboard's bridge-URL field is now shared by both bridge providers, and
the Add/Edit Connection modals render it for lebrel too.
