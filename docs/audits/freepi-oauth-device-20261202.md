# Audit — free-pi OAuth sign-in system (post-v1.10.109)

- **Date:** 2026-12-02
- **Scope:** `internal/handlers/oauth/freepi_device.go`, `freepi_signin_cache.go`, `naming.go`, `device.go` (devicePoll / saveDeviceConnection), `internal/providers/freepi.go`
- **Trigger:** operator incidents 2026-12-02 — adds appearing to fail, series naming, spent-session reuse (09:26 session reused at 09:45)
- **Mode:** read-only audit; code fixes already shipped via PR #40 / #41 / #42 (v1.10.109, live in prod, verified)

## 1. Architecture vs the other device flows

Every other device-flow provider in `devicePoll` (github, qoder, kimi, glm, muse,
nous, workbuddy, zcode, minimax-code) is **stateless on the gateway side**: start
mints a `device_code`, the provider holds all state, a terminal verdict is a plain
error and the next click buys a fresh code. Nothing on the gateway can go stale.

free-pi is the one deviation: freepi.ai's connect flow carries a one-time token in
the URL, so the gateway must hold the session (`session_id` + `poll_secret`) and
poll `/auth/connect/poll`. That forced a gateway-side session cache
(`freepi_signin_cache.go`) — unique in the repo, and the source of the incident.

## 2. Verified-fixed (v1.10.109)

| # | Finding | Fix | Evidence |
|---|---|---|---|
| V1 | Terminal poll verdicts (`already_used` 409, `denied`, `consent_required`, `expired`, default refusal) left the spent session cached → every Connect click re-served the same dead session for up to 30 min | `forgetFreePiSession()` on every non-pending verdict (`freepi_device.go`, poll switch) | `TestFreePiTerminalPollVerdictDropsCachedSession` (5 cases), `TestFreePiPendingPollKeepsCachedSession` |
| V2 | Connection names were a `free-pi-N` series (commit `d8f71a34d`), hiding account identity | Reverted to the shared `connectionDisplayName` rule — handle/email first | Live: prod row named `edu-7689e6` after a real add on v1.10.109 |
| V3 | Dashboard did not show newly added connections until a manual reload | Refresh on tab focus/visibilitychange, event-driven, 3 s throttle | PR #41 |
| V4 | Paste-token door resolved no identity | `providers.FreePiAccountHandle` resolves the handle live via `/me` at save time | same live row evidence |

## 3. Open findings (no action ordered)

| # | Severity | Finding |
|---|---|---|
| F1 | low | **Late-terminal-poll race in the cache.** `freepiPoll`'s terminal branches call `forgetFreePiSession()`, which can drop a session a concurrent `freepiConnectStart` just stored. Effect: one extra session minted on the next click. Harmless (the in-flight modal keeps its own session in the request body; the poll never reads the cache), no fix needed. |
| F2 | low | **`freepiTokensFor` degradation paths.** If `/me` fails (10 s timeout, network), `t.email` is empty and the row falls back to the provider label `free-pi`; when the handle is empty but `tier` is set, the row is named after the tier (e.g. `free`). Cosmetic only — the connection id is `free-pi-<hash(token)>`, so re-login still upserts the same row. |
| F3 | low | **`devicePoll` classifies pending by substring** (`strings.Contains(msg, "pending")`). A freepi refusal whose message happens to contain "pending" would be shown as a pending poll and the modal would keep waiting. Shared convention across all providers in `device.go`; noted, not a free-pi-specific defect. |
| F4 | info | **GitHub-device fallback (`freepiStart`) bypasses the session cache.** Double-clicking that door mints two sessions. Consistent with the stateless standard flows; the connect door (default) is the cached one. |
| F5 | info | **Cache is process-local.** On the cluster compose shape (N replicas) each replica holds its own session, so N operators can hold N live sign-in sessions against freepi's per-IP budget. Single-node prod is unaffected. |
| F6 | info | **Consent is submitted at start**, before the operator opens the browser — matches the CLI's `runDeviceLoginOnce` ordering and is documented in-code. |
| F7 | medium | **Dashboard self-call probes fail instantly on the prod deployment shape** (`test-model`, `test-models`, `test-batch`, scan, combo health check, usage replay all dial `RequestOrigin` = the public tunnel domain, unreachable from inside the container → 3–5 ms transport error → generic "Test failed"). The free-pi lane itself is healthy (diagnose chat 200 OK, 4.1 s). Fix in flight: `handlerutil.SelfOrigin` dialing the recorded local listener (`pr/dashboard-selfcall-local`). |

## 4. Cache lifecycle (current, correct)

- `storeFreePiSession` keeps a minted session until `expires_in − 15 s`; a reply
  without `expires_in` stores nothing.
- `freePiCachedSession` serves it only while ≥ 30 s remain — a double-click reuses
  the open modal's session instead of spending another attempt from the per-IP
  sign-in budget (the reason the cache exists at all).
- `forgetFreePiSession` fires on the minted token and every terminal verdict.
- Payload is cloned one level deep because the poll path mutates the nested
  `session` map — two callers never share it.

## 5. Verdict

The free-pi sign-in system now behaves like the standard device flows at every
observable boundary: fresh session on each real start, terminal verdicts clean up,
naming follows the repo-wide email/handle-first rule. The remaining deviations are
the deliberate 30 s reuse window (forced by freepi.ai's non-standard flow) and the
open findings above, none of which block operators.
