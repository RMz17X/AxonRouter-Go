### Fixed

- **`/v1/models` now serves the croli bridge's catalogue to clients, not only
  to the dashboard.** The client-facing model list runs through the live-catalog
  path (`resolveLiveCatalog`), which croli was not registered on — the dashboard
  saw the bridge's models while a CLI's `/v1/models` did not. The fetch has a
  3-second timeout and inherits the existing singleflight and negative cache.
- **One fetcher.** `providers.FetchCroliModels` is the single parser (OpenAI
  `data[]` and plain `models[]`, route trimmed from a pasted URL, empty origin
  refused); the dashboard aggregate and the live catalog both call it, each
  with its own SSRF-guarded client and the loopback allowance croli carries by
  design.
- **The discovery cache prunes on create**, not only on edit and delete — a
  new bridge's origin joins the union at once instead of waiting out the TTL.
