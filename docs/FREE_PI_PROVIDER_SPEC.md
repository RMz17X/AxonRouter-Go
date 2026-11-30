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

## 2. Two login types (both first-class, same credential)

A free-pi connection can be created **two ways**. They are not alternatives in the sense that one
replaces the other: both are permanent doors in the dashboard, and both produce a connection holding
the same freepi.ai session JWT.

### 2a. OAuth sign-in (`authType: "oauth"`)

`POST /api/oauth/device/start {"provider":"free-pi","authMethod":"browser"|"device"}`

- **browser** (default) — `POST /auth/connect/start` (`x-freepi-signin-exp: 1`) → the operator opens
  `https://freepi.ai/connect`, picks **Google, email or GitHub**, and confirms; the dashboard polls
  `/auth/connect/poll`.
- **device** — the GitHub-only fallback: `POST /auth/github/device` → `POST /auth/consent`
  (`consent_version: "4"`, mandatory — the poll 403s without it) → poll `POST /auth/token`.
- On success the handler calls `/me` and stores the row, anchored on the account handle so a re-login
  updates the same connection instead of duplicating it.

free-pi rate-limits these endpoints by IP (`Too many attempts. Wait a few minutes and try again`).
That limit is free-pi's, not the gateway's.

### 2b. Pasted session token (`authType: "apikey"`)

`POST /api/providers/free-pi/token` `{"token":"eyJ…","name":"optional"}`

- The token is free-pi's session JWT — the one the CLI keeps at
  `~/.free-pi/agent/credentials.json` (fallback `auth.json`), or the same credential visible in the
  browser session.
- The endpoint probes `GET /me` **before** writing: `401/403` → `400 Invalid or expired free-pi
  session token`; a short string → `400 … it is a long JWT`. Nothing is stored on refusal.
- On success it delegates to `POST /api/connections`, so the row shape and priority slot stay
  single-source.
- Use it when the sign-in flow is rate-limited, or when the CLI is already signed in and the
  operator does not want to sign in twice.

## 3. Naming (one rule for both doors)

`db.Repo.FreePiConnectionName` labels rows `free-pi`, `free-pi 2`, `free-pi 3`, … in connection
order. The account handle is **not** used as a label — it reads as an email address or a random
username — but it still anchors identity for the sign-in door, so a re-login updates the existing
row. A gap in the series is reused; a re-login keeps the number it already holds.

## 4. Error policy — per model, never per account

free-pi answers refusals as one JSON envelope whose `code` is the verdict
(`model_at_capacity`, `model_requires_credits`, `daily_cap`, `context_too_long`, …). Every verdict is
classified **model-scoped** (`internal/providers/errorclassify_freepi.go`):

- only `modelLock_<model>` is written; the account-wide rate-limit lock is skipped;
- the connection is never auto-disabled (`DeactivateKey` is never set);
- request-scoped codes (`context_too_long`, `bad_request`, …) lock nothing;
- the seat is parked for `retry_after_seconds` / `clears_at`, else a per-code default capped at 24 h.

The point: a busy or credit-gated premium seat must not take down the account that still serves the
free seats.

## 5. Dashboard surfaces

| surface | behaviour |
| --- | --- |
| Check (`POST /api/providers/{id}/test`) | probes `GET /me`; `401/403` = expired session |
| Quota tracker | today's allowance (`cap_usd_today` / `remaining_usd_today`, reset `refill_at`) plus the credit wallets |
| Suggested models (`?type=freepi-free`) | free/unlimited seats only, `defense` and `unavailable` rows dropped |
| Artwork | `web/public/providers/free-pi.png`, free-pi's own mark (`icon.svg`) at 128×128 RGBA |
