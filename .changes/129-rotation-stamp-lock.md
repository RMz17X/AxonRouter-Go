### Fixed
- **The rotation stamp can no longer stall the request path (production
  incident, 2026-12-18).** The persistent round-robin stamped the selected
  connection synchronously inside the request, and that stamp transaction
  could wait for the pool's `statement_timeout` (30 s) before failing. Under
  load the requests stacked up behind the table lock, each holding a pooled
  connection and a handler goroutine, until the gateway stopped answering
  (502, then 504, then silence). Restarting the container cured the symptom;
  the mechanism was still there.
  The stamp is bookkeeping — losing one is harmless, because the selector
  already falls back to an in-memory stamp — so it now fails fast instead of
  waiting:
  - the whole stamp transaction runs under a **250 ms context deadline**,
    covering connection acquisition, and **`SET LOCAL lock_timeout = '200ms'`**
    is set inside the transaction, so the server cancels the waiting
    statement itself. The lock timeout is deliberately shorter than the
    deadline: the server-side cancel leaves the transaction aborted but
    ROLLBACK-able, whereas a deadline that fires first tears the socket down
    (pgx's default context watcher kills the connection rather than asking
    the server to cancel) and would trade a bounded wait for a pool of dead
    connections under exactly the load that caused the outage;
  - on timeout or lock failure the transaction is **rolled back** and the error
    is returned; the caller logs it once at Warn and proceeds with the
    in-memory stamp it already computed. A request now waits at most ~250 ms
    on a stamp instead of up to 30 s;
  - the request's context is **threaded** through the selection path
    (`selectByRecency` → `applyConnectionStrategy` → `TouchConnectionRotationContext`),
    so a disconnected client abandons the stamp immediately instead of holding
    a pooled connection for the rest of the timeout. The exported
    `ApplyConnectionStrategy` keeps its no-context signature for its existing
    callers.
- **The stamp no longer takes a table lock that blocks every other writer.**
  The transaction used `LOCK TABLE providerConnections IN EXCLUSIVE MODE`,
  whose conflict with the row-exclusive lock of every ordinary UPDATE meant a
  stamp writer blocked every writer of the table — and the stamp writer itself
  queued behind whoever held it. The mode is now **SHARE UPDATE EXCLUSIVE**:
  stamp writers still exclude each other, which is what keeps the
  `MAX(lastUsedAt)` read and the UPDATE atomic (and therefore what keeps two
  processes sharing one database from minting the same stamp), but ordinary row
  writers are no longer blocked by it. The lock is still taken up front,
  before the MAX read, for the same reason as before — a deferred transaction
  would only take it at the UPDATE, after MAX had been read.
- **No schema migration was needed for the whole-table MAX.** The brief asked
  to check first whether an index on `lastUsedAt` already exists: it does
  (`idx_pc_last_used_at` on `providerConnections(lastUsedAt DESC NULLS LAST)`),
  so the aggregate is an index-only scan that reads one index entry instead of
  the table — verified on PostgreSQL 17 with 5000 rows, execution 0.119 ms.
  The MAX+UPDATE pair and the strict-ordering guarantee are unchanged.
- **Selection order, sticky limits, consecutive-use counting and the
  in-memory fallback stamp are unchanged.** `UpdateConnectionLastUsed` keeps
  its no-context signature on purpose: the media handlers call it after the
  response has been written, when the request context is often already
  cancelled, so threading it would skip the write on exactly the requests
  that succeeded. The 250 ms deadline is what bounds that path.
