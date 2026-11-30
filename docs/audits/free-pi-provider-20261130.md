# Audit — free-pi provider (PR #17)

- Date: 2026-11-30
- Subject: `pr/free-pi-provider` → `main` on RMz17X/AxonRouter-Go, PR https://github.com/RMz17X/AxonRouter-Go/pull/17
- Mode: read-only re-audit of the shipped diff, re-run of every gate at PR HEAD.
- Result: **PASS with 3 open risks** (none blocking; all live-verification items).

## What was audited

`gh pr diff 17 --name-only` — exactly 12 files, all intended, nothing else:

```
.changes/17-free-pi-provider.md
internal/handlers/suggestedmodels.go
internal/handlers/suggestedmodels_freepi_test.go
internal/integration/freepi_test.go
internal/providers/aliases.go
internal/providers/freepi.go
internal/providers/freepi_test.go
internal/providers/provider_registry.go
internal/providers/providers.go
internal/providers/registry_models.go
web/public/providers/free-pi.svg
web/src/lib/models.ts
```

## Gates re-run at PR HEAD (worktree `.worktrees/free-pi-provider`)

| gate | result |
| :--- | :--- |
| `go build ./cmd/axonrouter-go/` | ok |
| `go vet ./...` | clean |
| `go test ./internal/providers/ ./internal/handlers/ ./internal/changelogfrag/` | ok (incl. `TestDashboardCatalogListsEveryRoutedModel`, 126 providers) |
| `go test -tags=integration ./internal/integration -run TestFreePi` | ok — `TestFreePiChatRoutesWithItsRegistryHeaders`, `TestFreePiAliasRoutesToTheSameProvider` |
| `cd web && bun test src/lib/models.test.ts src/lib/providers.test.ts` | 25/25 pass (run inside the worktree, not the main checkout) |
| `make vet-svelte` | 0 unresolved identifiers, 0 errors (baseline 0) |
| `go run ./cmd/changelog-merge --tag v1.10.95 --dry-run` | fragment renders under the next tag |

## Conventions checked

- §7.6 / §10.4 — no `CHANGELOG.md`, `VERSION`, `version.json`, `go.mod`, `go.sum`, `updater.go` in the diff. Fragment is `17-free-pi-provider.md` per the `<pr-number>-<slug>` rule.
- §3 provider isolation — one provider, one alias (`fp`), no cross-provider aliasing or model hijacking; the CLI's `section: "defense"` seats are excluded on purpose (the CLI itself serves them as a second provider, `free-pi-defense`).
- §4.F — no dependency added, so the CGO-disabled portability gate is not triggered.
- §5 — tests are stdlib `testing.T`, table-free where single-case, integration test uses the harness helpers (`newEnv`, `NewUpstream`, `AddConnection`), no real network.
- §6 — no new frontend test files; only data (`models.ts` block) and artwork. Parity with the Go catalogue is enforced by the existing Go-side test.
- §10.1 — branch `pr/free-pi-provider` cut from `origin/main` inside `.worktrees/`, author `ErNor <rickiar@hijitoko.com>`, no force-push, no merge performed by an agent.
- Working tree of the main checkout left clean (research artifacts moved to `/storage/trash/` per the deletion policy).

## Finding fixed during this audit

- `internal/providers/providers.go` claimed `x-session-id` is "reproduced here" — it is not, and cannot be honestly: it is the CLI's local pi-session id. Comment and `.changes/` fragment corrected and pushed (`2a7de84b3`).

## Open risks (need the operator, not more code)

1. **No live call to `api.freepi.ai` yet.** Everything gateway-side is pinned against a fake upstream; the real completion needs the freepi.ai session JWT as the connection key (guest trial is closed: `POST /auth/guest` → 403 `guest_unavailable`). If the backend rejects requests without `x-session-id`, the fix is a per-request header in an executor — one small follow-up.
2. **Context windows not registered.** The CLI carries a `CONTEXT_WINDOWS` map (420000 for most seats, 262144/200000/… for others); the gateway falls back to its substring/catalog heuristics for free-pi ids. Worth a follow-up if truncation behaviour looks off.
3. **`POST /api/providers/validate` answers `valid: true` for a dummy key** on free-pi — pre-existing generic behaviour for providers without a probe (dahl, atria, …), not introduced here; free-pi has no key-check endpoint to probe (`/me` lives at the origin, outside the `/v1` base).

## Process note for the owner

AGENTS.md §7 names `luqman-v1/9router-go` as the PR target, but that remote rejects `RMz17X` pushes (403) and the two histories have diverged (699 upstream-only vs 786 local-only commits), so a cross-repo PR is impossible from this tree. PR #17 therefore lives on `RMz17X/AxonRouter-Go`, where the repo's actual open PRs (#14–#16) are. The doc/reality mismatch is worth a line in AGENTS.md at the owner's discretion.

## Merge state at audit time

`mergeable: MERGEABLE`, `mergeStateStatus: BLOCKED`, `reviewDecision: REVIEW_REQUIRED` — the `main` ruleset requires 1 approval (designated reviewer: Bebi). Per §10.1 no agent merges; the merge click is the owner's once review passes.

## Addendum — "kerasa kaya free-pi beneran" pass (2026-11-30, commit e60ab1bbd)

Owner asked for the gateway to behave like real free-pi. Three of the audit's open risks are now fixed in code, one stays operator-gated:

1. **x-session-id — fixed.** Stable per-process id (`providers.FreePiSessionID()`), sent on every completion call; integration test asserts it.
2. **Context windows — fixed.** `capabilities_freepi.go` carries the CLI's `CONTEXT_WINDOWS` map + 32768 output ceiling, short-circuited like CommandCode so free-pi ids never inherit a family thinking dialect. `TestFreePiCapabilities` pins 7 seats + the alias.
3. **Validate probe — fixed.** `validate_freepi.go` (via `usage_freepi.go`'s shared `/me` helpers) probes `GET /me`; 401/403 = expired/revoked. Verified live: dummy key → `{"valid":false,"error":"Invalid or expired free-pi session token"}`.
4. **Live completion — still operator-gated.** Needs the freepi.ai session token as the connection key.

Bonus in the same commit: the quota tracker now renders the live allowance (`cap_usd_today`/`remaining_usd_today`, credit wallets, `refill_at`) from `/me` — the CLI's `/usage` equivalent. Gates re-run green: providers, handlers (+dashboard), integration `TestFreePi*`, web tests 25/25, vet-svelte 0 errors. PR state: 18 files, +827, MERGEABLE / BLOCKED on the 1-approval ruleset.

## Addendum 2 — sign-in device flow (2026-11-30, commit 7ec684dd4)

Owner asked for the login/register to be "sama persis dan bisa auto", with UI/UX attention. Implemented on the repo's existing device-code framework (`/api/oauth/device/start|poll` + `saveDeviceConnection`):

- `freepiStart` / `freepiPoll` in `internal/handlers/oauth/freepi_device.go` mirror free-pi-cli's `startDeviceFlow`/`pollForToken`. **Live finding during the smoke test:** the token poll 403s "consent required before sign-in" unless `/auth/consent` (version 4) is recorded first — the CLI submits it right after opening the browser; the gateway now does the same inside start.
- Connection auto-created on authorize, anchored on the freepi.ai handle from `/me` (`existingIdentityByEmail`, renamed from `codebuddyExistingIdentity` — it was never codebuddy-specific). Re-login updates the row instead of duplicating.
- UX: free-pi added to the frontend `isDeviceOAuth` list; device code gained a Copy button (parity with the CLI's clipboard copy); consent scope stated in the modal; `retry_after` honoured as the next poll interval; terminal states are sentences.
- Verified live through the gateway: start → real user code, consent recorded, poll → `{"status":"pending"}`.
- Gates: oauth/providers/handlers unit + integration `TestFreePi*` + web 439 tests + `vet-svelte` 0 errors + bundle weight unchanged (737 KB brotli). Two earlier full-suite failures were environmental (parallel-run flake in `TestX5LargeFile/toml`; web-embed tests against the stub dist) — both pass in isolation / after the real build.
- PR state: 23 files, +1241, 5 commits, MERGEABLE / BLOCKED on the 1-approval ruleset. Merge stays the owner's (§10.1).

## Addendum 3 — error policy per model (2026-11-30, commit 419487c5c)

Owner: study usage/pricing/free tier/models/errors, and make free-tier errors keep working — no blind
disable, no per-account cooldown, per model instead.

Study: `docs/audits/freepi-usage-pricing-20261130.md` (credits ≈ 13.333/USD via `CREDITS_PER_USD=40000/3`,
daily USD cap + `refill_at`, premium seats priced per Mtok, limit hierarchy hourly→rolling→daily→global→
queue→concurrent, lane slow, defense split, live catalogue 28 seats).

Implementation: `internal/providers/errorclassify_freepi.go` parses the refusal envelope and classifies
every code ModelScoped with `DeactivateKey=false`; cooldowns come from `retry_after_seconds`/`clears_at`
(capped at one day); request-level codes lock nothing. Because the chat layer only writes
`LockConnectionRateLimit` when a verdict is *not* model-scoped, a free-tier refusal now parks
`modelLock_<model>` and leaves the account serving the other seats. Catalog suggestions drop `unavailable`.

Gates: providers (incl. new table-driven verdict tests), handlers/dashboard, integration `TestFreePi*` — all green.

## Addendum 4 — real live test with the operator's token (2026-11-30, commit cf90cdfad)

Signed in through the gateway's own device flow (account RMz17X), then ran the whole path against
`api.freepi.ai`. Three defects surfaced that fake-upstream tests could not:

1. **404 on every request** — `KnownProviders["free-pi"].BaseURL` was the bare `…/v1` root and the OpenAI
   forwarder dials BaseURL verbatim. Fixed with `FreePiChatURL` (`/v1/chat/completions`); the registry test
   now pins the path suffix.
2. **Account cooldown on a model-scoped refusal** — `extractErrorText` keeps only `message`, so the
   code-based classifier never matched and the generic 403 rules wrote `rateLimitedUntil`. Fixed by
   `ClassifyErrorWithBody` / `ClassifyErrorWithPolicyAndBody` (raw body reaches the classifier) in both
   the fallback and combo paths.
3. **Combo lost the account** — a model-scoped verdict excluded the connection, so the next member on the
   same account could not serve and the request died with "capacity temporarily exhausted". Fixed: the
   connection is excluded only for account-scoped verdicts. Regression test
   `TestFreePiComboKeepsTheAccountAfterACreditGatedSeat`.

Live results after the fixes:

| test | result |
| :--- | :--- |
| Check (validate) | `valid:true` (probe `/me`) |
| `free-pi/particle` | 200, "HALO-FREEPI", 2.7 s, real usage tokens |
| alias `fp/particle` | 200, "ALIAS-OK" |
| streaming | SSE chunks with `reasoning_content` deltas |
| Anthropic `/v1/messages` | 200, translated both ways |
| premium seat without credits | 403 envelope → `modelLock_deepseek-v4-pro` (1800 s), **no** `rateLimitedUntil` |
| free seat while premium parked | 200, "AKUN-MASIH-HIDUP" |
| combo [premium, particle] | 200 via particle in 1.07 s, no account lock |
| quota tracker | `{"plan":"free-pi","quotas":{"Daily allowance":{"total":0.3,...}}}` from `/me` |
| `/v1/models` | 21 free-pi seats, `capabilities.contextWindow=420000`, `maxOutput=32768` |

Sign-in now covers every method free-pi offers: browser connect (`freepi.ai/connect` — Google/email/GitHub)
is the default, GitHub device code is the alternative, live-verified both (`connect_url` + `user_code` from
one gateway call each).
