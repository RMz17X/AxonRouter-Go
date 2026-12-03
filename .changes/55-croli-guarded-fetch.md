### Fixed

- Croli live catalog: `FetchCroliModels` now fails closed on a nil HTTP client
  instead of falling back to an un-guarded `http.DefaultClient`, and the
  `/v1/models` fetch for a croli bridge is bounded at 1s like the other fast
  fetchers, so a hung bridge can no longer stall the catalog.
