# free-pi provider — bug audit

Date: 2026-12-01 · Scope: the free-pi provider as merged (PR #17, tag v1.10.95) —
`internal/providers/freepi.go`, `capabilities_freepi.go`, `errorclassify_freepi.go`,
`internal/handlers/oauth/freepi_device.go`, `internal/handlers/dashboard/usage_freepi.go`,
`internal/handlers/suggestedmodels.go` (the `freepi-free` filter and the endpoint that serves it),
plus the classification glue in `errorclassify.go`, `fallback.go`, `combo.go`.

Read-only audit: nothing below is applied yet.

## F1 — HIGH — an unparseable free-pi failure is classified as an *account* fault

**What happens.** `ClassifyErrorWithBody` (`internal/providers/errorclassify.go:643-654`) tries
`classifyFreePi` on the raw body and then on the extracted text. When neither parses —
`classifyFreePi` returns `ok=false` — control falls through to
`ClassifyErrorForProvider`, i.e. the generic, provider-agnostic rule list.

**Why that is wrong.** The invariant this provider was built around is that *every* free-pi verdict
is model-scoped: a busy seat parks that seat, never the account. The fall-through breaks the
invariant, and the generic rules are exactly the ones that park the account:

| generic rule (`errorclassify.go:262-270`) | effect for free-pi |
| --- | --- |
| `{Status: 403, CooldownMs: cooldownLong}` | account-wide `LockConnectionRateLimit` → all 21 seats dead |
| `{Status: 404, CooldownMs: cooldownBannedAccount}` | banned-account class → `LockConnectionModelGone` (durable, quota auto-release cannot lift it), plus 24 h |
| `{Status: 401, 402}` | account-wide cooldown |

**Triggers that are realistically reachable.** The body only needs to lack a top-level `code` or
`error.code`:
- Cloudflare / edge 403 or 502 HTML in front of `api.freepi.ai` (an incident, not a design).
- `{"error":{"message":"..."}}` without a code — the two envelope shapes the service has answered
  live are `{code}` and `{error:{code}}`; a third without a code is not far-fetched.
- A plain-text 404 from a path/mid-rollout change → **banned-account class**, the worst outcome in
  the table.

**Fix.** Clamp the fall-through: when the provider resolves to `free-pi` and no envelope parsed,
return a model-scoped classification with a bounded cooldown (and never `DeactivateKey`,
`BannedAccount`, or `Exhausted`). Free-pi's contract is known and closed; an unknown shape must
degrade to the safest verdict, not the generic one. A test should assert
`classifyFreePi`-bypass → `ModelScoped == true` for 401/403/404/500 with an HTML body.

## F2 — MEDIUM — `invalid_key` is request-scoped, so a dead session token is invisible

`freePiRequestScopedCodes` (`errorclassify_freepi.go:151-162`) contains `invalid_key`, which yields
`{ShouldFallback: false, CooldownMs: 0}`: no fallback to the next model/connection, no lock, and the
connection is excluded only for that turn (`fallback.go:600-607`).

`unauthorized` and `expired_token` sit in the cooldown map instead (3600 s, model-scoped, with
fallback). Those two are the same class of problem as `invalid_key` — the credential, not the
request, is at fault — so the split is inconsistent. Consequence: a rotated or revoked free-pi
session answers `invalid_key`, the combo chain stops on that connection for every subsequent
request, and nothing in state reflects it (the dashboard keeps reporting the connection as valid
until a manual Check).

**Fix.** Move `invalid_key` out of the request-scoped set; treat it like `unauthorized`
(model-scoped, fallback allowed, bounded cooldown). Consider surfacing it as a stale credential in
the connection status the way `expired_token` already is.

## F3 — MEDIUM — `GET /api/providers/suggested-models` fetches an arbitrary URL (SSRF)

`HandleSuggestedModels` (`internal/handlers/suggestedmodels.go:319-347`) takes `url` from the query
string and issues `client.Get(feedURL)` with no allowlist, then reads up to 32 MB and returns the
filtered body. Any dashboard session can make the gateway fetch an internal address
(`http://127.0.0.1:*`, link-local metadata endpoints, RFC1918 hosts on the operator's LAN) and read
the response back through the model filter.

Authenticated, so the blast radius is a dashboard user or a stolen session — but the endpoint's
contract is "fetch a provider's public catalogue", and nothing enforces that.

**Fix.** Accept only URLs that match a `ModelsFetcher.URL` declared by a provider in the catalogue
(plus the custom-node case if it is intended), and reject non-public IPs after DNS resolution.
`allowlist` by exact URL is enough for the current callers.

Related, minor: the handler builds a fresh `http.Client` per request. It reuses
`proxy.NewFallbackTransport(http.DefaultTransport)`, which wraps the shared pool, so there is no
connection leak — the allocation is just avoidable (a package-level client would do).

## F4 — LOW/MEDIUM (needs a live probe) — a refusal inside a 200 stream is never classified

`UpstreamError.Body` is only populated for a non-2xx status (`internal/proxy/proxy.go:377-385`); a
2xx response's body is handed on wrapped for progress logging. So a refusal delivered as an SSE frame
after the stream opened (`data: {"error":{"code":"model_at_capacity",...}}`, the shape the CLI's
`parseErrorEnvelope` reads out of chunks) never reaches `classifyFreePi`: no model lock is written,
the seat stays "available" in the selector, and every subsequent request pays the same refusal.

The live run during PR #17 saw refusals as HTTP 403, so this is a gap rather than a demonstrated
defect. It is worth one probe: saturate a seat, then watch whether the service answers 4xx or an
in-stream error frame. If in-stream, the stream scanner needs the same body-aware hook.

## F5 — LOW — `ParseFreePiRefusal` copies the body to find the first brace

`errorclassify_freepi.go:76`: `start := strings.IndexByte(string(body), '{')` materialises the whole
body (upstream error bodies are capped at 1 MB in `proxy.go`) to locate one byte.
`bytes.IndexByte(body, '{')` does the same without the copy. Cheap to fix, and it runs on every
non-2xx response for this provider — i.e. exactly when an incident multiplies it.

## F6 — LOW — comment contradicts code on `x-session-id`

`providers.go:1152-1161` states *"x-session-id is deliberately omitted … revisit only if a live call
proves otherwise"*, while the very next lines (`:1167`) send `"x-session-id": freePiSessionID`, and
`freepi.go:47-57` documents why the header *is* sent (one stable id per process, the honest
equivalent of the CLI's session id). The comment is a stale artifact of the first draft and misleads
the next reader — including this audit, which had to check the code to resolve it.

## F7 — LOW — the post-sign-in `/me` call ignores request cancellation

`freepiTokensFor` (`freepi_device.go:181-199`) uses `context.Background()` with a 10 s timeout. If
the operator closes the modal mid-poll, the handler still waits up to 10 s before writing the
connection row. Passing the request context through is enough.

## F8 — LOW — the allowance row can show negative usage

`usage_freepi.go:96-98` computes `cap_usd_today - remaining_usd_today` as "used". If the account's
remaining exceeds the cap (a top-up or a mid-day cap change), `used` goes negative and the quota bar
renders below zero. Clamp at 0 and, when remaining > cap, extend the effective cap to remaining.

## Checked and found correct

- **Per-model lock across aliases.** `canonicalLockModel` (`connections.go:1324-1332`) keys on the
  model string only, and the provider alias does not enter the key, so `fp/particle` and
  `free-pi/particle` write and read the same `modelLock_particle`. No alias bypass.
- **Combo behaviour on a model-scoped verdict.** The connection is not excluded from the chain
  (`combo.go`, `comboLockRetryable` guard) — the fix from PR #17 holds.
- **Catalogue filter.** `filterFreePiFree` drops `section: "defense"` and `unavailable`, and keeps
  only `free`/`access: free*` seats; premium-only seats cannot leak into "suggested free models".
- **Artwork.** Fixed separately in PR #19: `getIconPath` builds `/providers/<id>.png`, and seven
  providers (free-pi among them) shipped only an SVG.
