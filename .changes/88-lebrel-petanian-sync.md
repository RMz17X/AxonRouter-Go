### feat(lebrel): a machine sync endpoint for Petanian's account pool

Petanian's Collector creates and refreshes the lebrel.ai session accounts, and
the gateway cannot see its database. Until now the pool had to be pasted into
the dashboard by hand, so every refresh meant another paste.

`POST /api/providers/lebrel/sync` closes that gap. It is a machine endpoint
with a credential of its own — `AXONROUTER_LEBREL_SYNC_TOKEN`, presented in
the `x-9r-sync-token` header — and it is the only write that credential
reaches:

- **The endpoint is closed until a token is provisioned.** An unset token
  matches nothing at all, so the route answers a flat 401 for every caller,
  including one that sends an empty header. A missing configuration is a
  disabled lane, never an open write door.
- **The token is scoped to one method and one path.** It does not open the
  dashboard, the other provider writes, or the operator's own lebrel import
  (`POST /api/providers/lebrel/import`), which stays operator-only. An engine
  API key — the lowest-trust principal in the system — is refused here too.
- The comparison is constant time, and the answer never echoes a credential:
  the sync job logs its answer, and a cookie in it is a cookie in the log.

The sync maintains ONE native connection in place (`lebrel-petanian-sync`).
The credentials are always the incoming ones — Petanian's cookies are the
freshest — but the turn counters merge rather than replace: on the same UTC
day the higher count wins, and a newer day wins outright. The gateway's own
spend therefore survives a sync, including the turn that is in flight when
the sync lands. An account that disappeared from the payload disappears from
the pool.

`scripts/lebrel-petanian-sync.py` is the other half: a stdlib-only job that
reads the Collector's SQLite database READ-ONLY and POSTs the pool. It logs
counts and reasons and never a secret. Without a token it logs one
count-only line and exits 0 — the lane is off, not broken.

The counter mapping is the one place the two clocks have to agree: the
upstream reports the free allowance as turns LEFT plus the moment it resets
(midnight UTC, the END of the window), so the window belongs to the day
BEFORE that moment and the spent count is `per_day - left`. Filing the
allowance under the reset day itself would file today's allowance under
tomorrow, and the gateway would then refuse to serve the account today.

The compose stacks pass the token through as an optional variable (empty by
default), and `.env.example` documents it.
