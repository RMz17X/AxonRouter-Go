### Fixed
- **The dashboard quota refresh now exchanges under the same per-connection
  refresh lock as chat, the claim sweep and the probe.**
  The refresh token is single-use: once a provider exchanges it, the old one
  is invalidated. Chat (`gemini_handler.go` RunRefresh), the MiniMax claim
  sweep (`claim_minimax_code_refresh.go`) and the connection probe
  (`connection_probe.go`) all exchange under
  `oauth.WithRefreshLock(conn.ID)` and re-read the stored row inside that
  lock. The quota read did not: `runUsageRefresh` called
  `adoptStoredUsageCredentials` and then `refreshUsageCredentials` with no
  lock at all.
  The result was a race that bricked healthy accounts. The quota path
  adopted the stored token R1, a locked path spent R1 and persisted the
  rotated R2, and the quota path then spent R1 — which the provider had
  already invalidated. The answer was `invalid_grant`, and the quota path
  treated that as proof the grant was dead: `markDeadGrant` disabled the
  account and required a re-authorization, even though the stored token R2
  was alive and the account was serving chat traffic the whole time.
  The whole read → exchange → persist sequence now runs under the
  connection's refresh lock, so each token is spent exactly once.
- **An `invalid_grant` on a token another path already rotated no longer
  disables the account.**
  The refusal is about the token, not about the account. When the exchange is
  refused as a dead grant, the refresh re-reads the stored row once: if the
  stored refresh token differs from the one just spent, the exchange is
  retried once with the stored token, and a success persists and returns
  normally. Only when the stored token IS the refused one — or the retry is
  refused too — does `markDeadGrant` run, exactly as before.
  The background refresher (`internal/proxy/oauth/background.go`) rotates
  tokens without taking the per-connection lock, so this case is live in
  production: a quota read overlapping a background refresh is what produced
  the accounts that were disabled while their stored token was still good.
- **The rotated tokens are persisted onto the row's current blob, not onto the
  caller's stale snapshot.**
  `persistUsageTokens` rewrote the whole connection blob from the caller's
  snapshot — a blob read before the refresh — which dropped every field a
  concurrent writer had added in the meantime. The rotated token material is
  now written onto the blob the row carries now, and the caller's snapshot is
  still updated so the quota read that triggered the refresh presents the
  fresh access token instead of the stale one.
- **The background refresher now takes the same per-connection lock.**
  The five-minute background tick was the one refresh path that did not: it
  exchanged the token with no lock and no re-read, so a tick that overlapped
  a request path spent a token the request path had already rotated. The
  answer was `invalid_grant`, and the tick then parked the account.
  The tick now exchanges under `oauth.WithRefreshLock(conn.ID)` and re-reads
  the row inside that lock. A tick whose snapshot has gone stale spends
  nothing: when the stored refresh token differs from the tick's snapshot —
  another path rotated it — or when the row's expiry moved out of the refresh
  lead — another path renewed it, the tick skips the connection instead of
  presenting a token the provider already invalidated.
