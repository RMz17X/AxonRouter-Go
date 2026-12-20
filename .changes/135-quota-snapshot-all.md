### Added
- **Every provider's quota reading is now stored, and the quota page can be
  ordered by it.**
  Until now only the MiniMax credits balance was persisted: the dashboard
  quota read wrote one row per connection into `minimaxBalanceState`, and
  every other provider (Antigravity, Codex, Claude, GLM, Kiro, all of them)
  left nothing behind. The quota page therefore could not rank accounts by
  how much quota they had left — the "% quota: low to high / high to low"
  order sorted the twenty accounts of the fetched page only, so the account
  with the least quota could sit on page 40 of the roster, and the operator
  reading "who is about to run out" was reading one page of it.
  Every successful quota read now stores one row per quota window in the new
  `quotaSnapshotState` table (used, total, remaining, remaining percentage,
  reset time, plan, and when it was read), for every provider, not only
  MiniMax. A window that disappears upstream keeps its last row with a stale
  timestamp, so "gone" stays distinguishable from "never read". The write is
  best-effort: a failed store leaves the previous rows in place and never
  fails the quota read that already has its answer, and a failed or empty
  read stores nothing.
- **The quota page orders accounts by their binding quota window, across
  every page.**
  `GET /api/providers/client` accepts `sort=remaining-desc` and
  `sort=remaining-asc` for any provider filter. The order is decided in SQL
  before the page is cut, by the connection's smallest remaining percentage
  across its stored windows — the binding window, because an account with one
  window at 90% and one at 12% can serve 12% more of the work. An account
  whose quota was never read is unknown rather than empty, so it sorts behind
  every account with a known remaining amount in both directions. The
  existing provider/priority order stays as the tiebreak, the MiniMax
  `credit-desc` order is unchanged, and a request with no sort parameter
  renders the same statement as before.
  The binding window is answered by a `(connectionId, remainingPct)` index
  rather than by grouping the whole snapshot table: measured on the scratch
  database with 6,269 accounts and 376,134 snapshot rows, the grouped form
  took 367 ms (a sequential scan of the snapshot table) and the indexed form
  40 ms, and the gap grows with the fleet. A test pins that plan, so a later
  schema edit cannot silently reintroduce the scan.
  The Codex sort select now asks the server for that order, so the ranking
  covers the whole roster instead of the fetched page; the in-page sort
  remains as the live refinement on top of it.
