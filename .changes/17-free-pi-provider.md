### Added

- **free-pi provider.** Connects the gateway to free-pi's backend (`https://api.freepi.ai/v1`), the OpenAI-completions
  endpoint the free-pi CLI drives, so `free-pi/<model>` and `fp/<model>` route to it with the operator's freepi.ai
  session token as the connection key. The gateway behaves like the CLI's own session: it sends the CLI's
  `x-client-version`, a stable per-process `x-session-id`, and the ad-context opt-out (the gateway serves no ads);
  every seat carries the context window and 32k output ceiling the CLI publishes instead of a family guess; the
  dashboard's Check probes the token against `GET /me` (401 = expired/revoked, not a silent pass); and the quota
  tracker renders the live allowance — today's USD cap and remaining, the credit wallets, the next refill — from
  the same `/me` the CLI's `/usage` reads.
- **free-pi sign-in (device flow).** The dashboard's Connect button runs the same GitHub device flow the CLI runs:
  `POST /auth/github/device` → consent recorded (`/auth/consent`, version 4, without which the token poll 403s) →
  poll `/auth/token` until the JWT is minted, then the connection is created automatically — anchored on the
  freepi.ai account handle from `/me`, so a re-login updates the existing row instead of duplicating it. The modal
  shows the code with a copy button, opens the verification link, honours the server's `retry_after` pacing, and
  states what the consent covers; denied/expired/lost-reply polls read as sentences, not status codes.
  **Browser sign-in is the default flow** (freepi.ai/connect, which accepts Google and email as well as
  GitHub — the CLI's own default); the GitHub device code is the alternative picked with
  `authMethod: "device"`.
- **free-pi error policy is per model, never per account.** The service answers a refusal as one JSON
  envelope whose `code` — not the HTTP status — is the verdict (`model_at_capacity`, `model_requires_credits`,
  `premium_allowance`, `reward_required`, `daily_cap`, `rolling_cap`, `hourly_ceiling`, `queue_wait`,
  `concurrent`, `concurrent_session`, `global_cap`, `guest_allowance`, auth/config codes). Every verdict is
  classified model-scoped, with the cooldown taken from the server's `retry_after_seconds`/`clears_at`
  (bounded to a day): one busy or credit-gated seat parks itself in `modelLock_<model>` and the account keeps
  serving the rest of the catalogue. The connection is never auto-disabled, and no account-wide cooldown is
  written — a free-tier refusal says nothing about the credential. Request-level codes (`context_too_long`,
  `payload_too_large`, …) lock nothing at all. The combo path honours the same rule: a model-scoped
  verdict no longer excludes the connection, so a combo falls through to the next member on the same
  account instead of failing the request. The catalogue is the service's own 21-seat list (9 allowance-covered
  seats, 12 credit-priced), the dashboard suggests the allowance-covered ones live from the public
  `/client-version` feed.
  Ported from free-pi-cli 0.6.28 (`src/provider.ts`, `src/env.ts`, `src/update-check.ts`), reviewed with REA over the
  extracted modules, and confirmed against the live service: only `/v1/chat/completions` exists — `/v1/models`,
  `/v1/messages`, `/v1/responses` and `/v1/embeddings` all answer 404, so this provider has one lane and no sync
  endpoint. The CLI's `section: "defense"` seats stay out: the CLI serves those as a second provider
  (`free-pi-defense`) and this gateway keeps the same split.
