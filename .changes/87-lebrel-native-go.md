# lebrel without the bridge

The `lebrel` provider no longer needs an external bridge process. The gateway
now holds the session accounts itself, rotates them over the free allowance,
and talks to lebrel.ai's encrypted web endpoint directly.

The provider was a surface for a Python service on the operator's machine: the
bridge owned the session-cookie account pool, the PoW solver and the EHPB/HPKE
encrypted chat to `https://lebrel.ai`, and the gateway only ever spoke plain
HTTP to that bridge. Everything the bridge did is now in the gateway.

- The account pool (`internal/lebrel/pool.go`) is the bridge's pool without the
  file: 20 turns per account per day, reset at 00:00 UTC, a round-robin
  rotation so the allowance spreads over the pool, and a per-account lock that
  parks an account that failed. The counters live in the connection row, so a
  restart does not hand the same twenty turns out twice.
- The transport (`internal/lebrel/ehpb.go`) is the upstream's own: X25519 ECDH,
  the HPKE key schedule, AES-256-GCM, a length-prefixed sealed request and a
  chunked sealed response. The PoW solver (`internal/lebrel/pow.go`) and the
  signup PRNG arithmetic are transcribed rather than approximated — a PRNG
  that merely looks similar derives salts the server rejects.
- The request shape is the upstream's too: a `system` message is folded into
  the user turn that follows it (the upstream answers 400 on a system role),
  an `assistant` turn becomes a user turn, and the browser identity and every
  session cookie travel on the wire.
- The accounts come in from where they were: `POST /api/providers/lebrel/import`
  takes the bridge's own `accounts.jsonl` and turns it into a lebrel
  connection, and the dashboard offers the same import. An account without a
  session cookie cannot spend the free allowance, so it is skipped and the
  count comes back to the operator.
- The model catalogue is read from lebrel.ai itself for a native connection
  (5 min TTL, 60 s negative window, stale-while-revalidate). The upstream
  states per model whether the free endpoint carries it, so the provider page
  shows what the allowance actually buys today instead of a static list.
- Account creation (signup + email verification) stays manual for now. The
  import is what this release adds; the gateway does not create accounts.

Both modes coexist. A connection holding session accounts is native and needs
no bridge URL; a connection holding a bridge URL is still served by the plain
OpenAI forwarder, so PR #86's behaviour is untouched. The mode is read off the
connection, never off the model.

The failure vocabulary is the bridge's, so a client's handling does not change
when the provider stops using a bridge: a model the upstream does not carry is
a 404, an exhausted pool is a 502 (the reset is at 00:00 UTC and a minute
would be a lie), and a session that cannot be renewed is a 401. The model
refusal is recognized by its text rather than by its status, because the
upstream answers `model_not_allowed` with a 400 — and a model the free
endpoint does not carry is a property of the model, not of any account, so
the model is parked and the accounts are left alone.
