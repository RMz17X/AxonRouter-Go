### Changed

- **Connections list no longer re-reads the whole table on every call.** `GET
  /api/connections` now serves the previous snapshot while one throttled
  background reload refreshes it (stale-while-revalidate), so a syncer
  writing every few seconds no longer makes each list call re-hydrate tens
  of thousands of rows. Selection, locking and point lookups keep the strict
  fresh-or-reload contract.
- **Fatal-disable sweep skips rows it already judged clean.** Each
  connection's data blob is fingerprinted (FNV-1a); an unchanged blob costs
  one hash instead of a JSON unmarshal per request. The cache is bounded
  (128k entries, pruned to 64k) and a changed blob is rescanned.
- **Add-from-link modal reads per-provider pages** for its name-collision
  check and model-catalogue donor lookup instead of fetching the unfiltered
  connections list.
