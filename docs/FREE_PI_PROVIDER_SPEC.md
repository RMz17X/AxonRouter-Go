# free-pi provider — specification

free-pi (`https://freepi.ai`, alias `fp`) is an ad-supported distribution of the pi coding agent. The
gateway speaks to it over the **single** lane its CLI uses and stores the operator's session JWT as
the connection credential.

## 1. Wire facts

| fact | value |
| --- | --- |
| chat lane | `POST https://api.freepi.ai/v1/chat/completions` (OpenAI-completions; SSE while streaming) |
| auth | `Authorization: Bearer <freepi.ai session JWT>` |
| required headers | `x-client-version: 0.6.28`, `x-session-id: <one stable id per gateway process>`, `x-ad-context: none` |
| account/allowance | `GET https://api.freepi.ai/me` |
| catalogue | `GET https://api.freepi.ai/client-version` (public, no token) |
| not available | `/v1/models`, `/v1/messages`, `/v1/responses`, `/v1/embeddings`, `/v1/completions` → 404 |

`defense`-section seats are the CLI's separate uncensored provider and stay out of this catalogue
(`FreePiModels` in `internal/providers/freepi.go`).

## 2. Three ways to add an account (all permanent, same credential)

A free-pi connection can be created **three ways**. None replaces another: all three are permanent
doors in the dashboard, and each ends with a connection holding the same freepi.ai session JWT.
`POST /api/oauth/device/start {"provider":"free-pi","authMethod":"browser"|"device"}` is the entry
point for the first two; `POST /api/providers/free-pi/token` is the third.

### 2a. Browser sign-in — the default

- `POST /auth/connect/start` (`x-freepi-signin-exp: 1`) returns `session_id`, `poll_secret`,
  `confirm_code` and `connect_url` (`https://freepi.ai/connect#t=…`).
- The operator opens that URL and picks **Google, email or GitHub**; the dashboard polls
  `/auth/connect/poll` with `session_id` + `poll_secret` until the service mints the JWT.
- This is the only door that accepts every method free-pi offers.

### 2b. GitHub device code — the fallback

`POST /auth/github/device` → `POST /auth/consent` (`consent_version: "4"`, mandatory — the poll 403s
without it) → poll `POST /auth/token` with `session_id` + `poll_secret`.

On success the handler calls `GET /me`, stores the JWT, and anchors the row on the account handle, so
a re-login updates the same connection instead of duplicating it.

free-pi rate-limits both sign-in endpoints by IP — and the IP it sees is the **gateway's**, shared by
every dashboard user behind it (`Too many attempts. Wait a few minutes and try again`). One open
session per gateway is therefore reused rather than minted per click.

### 2c. Pasted session token — needs no sign-in

`POST /api/providers/free-pi/token` `{"token":"eyJ…","name":"optional"}`

- The token is free-pi's session JWT — the one the CLI keeps in its agent directory
  (`credentials.json`, fallback `auth.json`), or the same credential visible in the browser session.
- The endpoint probes `GET /me` **before** writing: `401/403` → `400 Invalid or expired free-pi
  session token`; a short string → `400 … it is a long JWT`. Nothing is stored on refusal.
- On success it delegates to `POST /api/connections`, so the row shape and priority slot stay
  single-source. Use it when the sign-in flow is rate-limited, or when the CLI is already signed in.

### Not a fourth door: the `connect#t=…` link

The `t` in `https://freepi.ai/connect#t=…` is the token the *page* uses; it cannot be exchanged for a
session. Probed live: `POST /auth/connect/poll {"token":"<t>"}` answers
`400 {"code":"bad_request","message":"invalid body"}` — the poll accepts only `session_id` (plus
`poll_secret`), which solely `start` issues. The CLI cannot take the link as an argument either:
free-pi-cli 0.6.28, the current npm release, parses no URL argument. A pasted link is therefore not a
login method; a pasted **session token** is, and that is 2c.

## 3. Naming (one rule for every door)

`db.Repo.FreePiConnectionName` labels rows `free-pi`, `free-pi 2`, `free-pi 3`, … in connection
order. The account handle is **not** used as a label — it reads as an email address or a random
username — but it still anchors identity for the sign-in doors, so a re-login updates the existing
row. A gap in the series is reused; a re-login keeps the number it already holds.

## 4. Error policy — per model, never per account

free-pi answers refusals as one JSON envelope whose `code` is the verdict
(`model_at_capacity`, `model_requires_credits`, `daily_cap`, `context_too_long`, …). Every verdict is
classified **model-scoped** (`internal/providers/errorclassify_freepi.go`):

- only `modelLock_<model>` is written; the account-wide rate-limit lock is skipped;
- the connection is never auto-disabled (`DeactivateKey` is never set);
- request-scoped codes (`context_too_long`, `bad_request`, …) lock nothing;
- the seat is parked for `retry_after_seconds` / `clears_at`, else a per-code default capped at 24 h;
- a body with **no** parsable envelope (edge HTML 403, proxy 502, plain-text 404) degrades to a
  bounded seat-scoped park — 2 min for 429, 5 min for 401/403/404, 60 s for 5xx — instead of falling
  through to the generic rules, where 403 parks the account and 404 lands in the durable
  banned-account class.

The point: a busy or credit-gated premium seat must not take down the account that still serves the
free seats.

## 5. Dashboard surfaces

| surface | behaviour |
| --- | --- |
| Check (`POST /api/providers/{id}/test`) | probes `GET /me`; `401/403` = expired session |
| Quota tracker | today's allowance (`cap_usd_today` / `remaining_usd_today`, reset `refill_at`) plus the credit wallets |
| Suggested models (`?type=freepi-free`) | free/unlimited seats only, `defense` and `unavailable` rows dropped |
| Diagnose (`GET /api/providers/free-pi/diagnose`) | connection state (`rateLimitedUntil`, `modelLocks`), a `/me` probe, a one-token chat probe, and a verdict that names the layer that refused |
| Artwork | `web/public/providers/free-pi.png`, free-pi's own mark (`icon.svg`) at 128×128 RGBA |
