### Perf: the MiniMax daily auto-claim sweep stops doing duplicate and unpaced work

The scheduler that claims MiniMax Code check-in rewards runs in the background on
every replica and had three efficiency gaps. All three are fixed without moving
the claim cadence, which is the owner's decision.

- **One replica sweeps, not all of them.** The in-process mutex only serialised
  a sweep against itself: in a multi-replica stack (the cluster compose file
  runs two) every replica ran the whole sweep, so each account's credit read was
  issued once per replica and they raced the same claim call. The sweep now takes
  a lease in the shared `upstream_leases` table before it starts, keyed on the
  WIB check-in day, so exactly one replica does the upstream work and the guard
  resets the instant the reward does. It fails open: an unreachable lease table
  means the sweep runs anyway, because a duplicated sweep costs upstream calls
  while a skipped one costs the day's reward. A sweep that does not run to
  completion releases the lease immediately instead of holding it for a window in
  which nothing happened.
- **The pacing covers the whole sweep.** The 350 ms pause between accounts was
  applied only after a claim call, so on any sweep where every account had
  already claimed today — the common case after the first tick of the day — the
  per-account balance refresh fired back to back with no spacing at all. Pacing
  now happens before each account's work, through the same `fetchgate` the usage
  path uses, so the burst the pause existed to prevent no longer occurs.
- **The claim-status cache is bounded.** Entries were only dropped when read
  again or explicitly invalidated, so a connection that was deleted or renamed
  left its entry behind for the life of the process. The cache now has a cap and
  reaps expired entries first, which keeps the footprint bounded on the small box.

The sweep is idempotent and was already correct; these are efficiency changes, so
a lease failure, an unswept replica, or a missing cache entry changes nothing
about the rewards an account receives.
