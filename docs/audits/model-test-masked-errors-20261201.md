# Why a dashboard model test showed a masked 503 instead of the upstream error

Date: 2026-12-01 · Scope: `POST /api/providers/{id}/test-model` on the dashboard, and the
client-facing error masking in `internal/handlers/chat/error_mask.go`.

## Symptom

Testing a model from the dashboard (Available models → test) answered, for every failure:

```
zai-org/GLM-5.3-Flash: HTTP 503: Upstream service temporarily busy, please retry
```

The upstream status and sentence were gone. A model that was genuinely at capacity, one whose key
was rejected and one that had simply exhausted its quota all produced that same line, so an operator
could not tell them apart — which defeats the purpose of a diagnostic button.

## Cause

The test is not an isolated probe. `pingModelByKind` (`internal/handlers/dashboard/batch2_ping.go`)
reaches the provider by calling **this gateway's own public lane** over loopback —
`POST {origin}/v1/chat/completions` with `x-axonrouter-test-request: 1`. It therefore travels through
the same response path as client traffic, including the masking step:

`MaskClientFacingError` (`internal/handlers/chat/error_mask.go:60`) rewrites the upstream verdict for
clients on purpose:

| upstream | relayed as | why |
| --- | --- | --- |
| `429` | `503 Upstream service temporarily busy, please retry` | so client tools retry instead of marking the account exhausted |
| `402` / `403` | `503 Upstream capacity temporarily exhausted, please retry` | so a customer's own key is not blamed for the provider's balance |
| Cloudflare `52x` | `503 Upstream gateway error …` | so a CDN hiccup is not read as a client fault |

The masking is correct for `/v1`. It is wrong for the dashboard, whose whole job in that click is
"tell me what the provider said". The probe was sent the client answer because nothing distinguished
it from a client: the `x-axonrouter-test-request` header it already set was **not read by anything**
(`grep` finds only the producer, in `batch2_ping.go`).

## Fix (PR #29 in this repo's numbering at the time of writing)

1. **A process-scoped diagnostic token.** `internal/handlerutil/diagnostic.go` generates one random
   UUID per process. The dashboard probe sends it in `X-Axonrouter-Diagnostic`; `IsDiagnosticRequest`
   compares in constant time. Plain loopback is not enough — behind the Cloudflare tunnel every
   request arrives from the proxy's local address — and a constant header would be forgeable by any
   client with a gateway key, so the token is per-process and never sent to a browser.
2. **A single write path for upstream failures.** `internal/handlers/chat/upstream_error_write.go`
   holds `WriteUpstreamFailure`. Client traffic gets `MaskClientFacingError`'s verdict; a diagnostic
   context gets the upstream status and body verbatim, and every response carries
   `X-Axonrouter-Upstream-Status` so the caller can show "HTTP 401 (relayed as 503)".
3. **The probe reads it.** `test-model` now reports `HTTP <upstream>: <upstream sentence>` — and when
   a relay did rewrite the status, the label says both.

## Verification

- Unit: `TestWriteUpstreamFailure*` — client traffic on a `429` still answers `503` and never leaks the
  upstream sentence; a diagnostic context gets the `429`, the body byte-for-byte and the upstream
  `Retry-After`; a forged header never reaches the diagnostic path.
- Live, against a real upstream: a connection with an invalid OpenAI key tested through
  `POST /api/providers/{id}/test-model` answered
  `HTTP 401: Authentication required. Provide an API key via Authorization: Bearer <key> …` with
  `status: 401` — the provider's own words, where the previous build would have said
  `HTTP 503: … temporarily exhausted`.

## Consequence worth knowing

The raw upstream body is now available **only** on this internal path. `/v1` traffic keeps the masked
answer, and the token is not exposed to the browser: the dashboard calls the test endpoint, and the
server-side probe is what carries the token.


## Follow-up (same day): the 503 mask itself was the bug

The masking table above relays upstream `429`/`402`/`403` as `503 upstream_unavailable` with the
sentence "Upstream capacity temporarily exhausted, please retry". That status is wrong for a client:
`503` is the gateway saying *it* is unavailable, and several CLI agents end the turn on it instead of
retrying. Verified live against a spent dahl account:

```
before: 503 {"code":"upstream_unavailable","message":"Upstream capacity temporarily exhausted, please retry"}
after : 429 {"code":"upstream_rate_limited","type":"rate_limit_error",
             "message":"Upstream provider has no capacity for this model right now, please retry"}
        Retry-After: 1   X-Axonrouter-Upstream-Status: 402
```

The admin side is unchanged: a diagnostic request still receives the upstream status and body verbatim.
