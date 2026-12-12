### Fixed
### Fixed
`internal/proxy/executor/lebrel_native.go` — one stalled account can no
longer eat the whole turn.

The native Lebrel lane rotates over the account pool: take the accounts that
can serve, try them round-robin, stop at the first that answers. Each
attempt had **no bound of its own** — the loop called the upstream with the
request's context, so one attempt could wait for the whole request.

The gateway's first-byte deadline (90 s) is absolute for the request, so a
single account that accepted the connection and then went quiet consumed the
entire budget. Measured on the production pool (133 accounts) on
2026-12-11: two of four turns through the `lebrel-free` combo died at
exactly 90 s with `first_byte_timeout`, while 130 healthy accounts sat
unused. The direct model path was unaffected — it has a single connection
and no rotation.

- `lebrelAccountTimeout()` resolves the per-account wait:
  `LEBREL_ACCOUNT_TIMEOUT_MS` when it holds a positive number, otherwise the
  default **25 s** — comfortably inside the 90 s first-byte deadline, so
  several accounts can be tried inside one request. A typo falls back to the
  default instead of silently disabling the bound.
- `lebrelChatAttempt()` runs one attempt under its own deadline. When the
  attempt's deadline runs out while the request is still alive, the error
  names the account that timed out and wraps `context.DeadlineExceeded`, so
  the rotation can tell "this account stalled" from "the request died".
- `lebrelSignIn()` bounds the session renewal by the same amount: the
  sign-in is part of the account's attempt and may not outlast it.
- The loop itself is unchanged otherwise: the timed-out account is parked
  for 60 s by the existing transient-failure lock, and the next candidate is
  tried.
