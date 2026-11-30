# free-pi: usage, pricing, free tier, models, dan sistem error

Sumber: `free-pi-cli@0.6.28` (`src/provider.ts`, `src/env.ts`, `src/usage-tool.ts`,
`src/error-notice.ts`, `../pi-ads/src/errors.ts`, `../pi-ads/src/meter.ts`) + feed publik
`GET https://api.freepi.ai/client-version` + probe live `GET /me`/`POST /v1/chat/completions`.

## 1. Pricing & usage model

| konsep | nilai |
| :--- | :--- |
| unit | **credits**; `credits = USD × 40000/3` (`CREDITS_PER_USD = 40000/3`) ≈ 13.333/USD |
| allowance harian | `cap_usd_today` (batas) + `remaining_usd_today` (sisa), refill `refill_at` (UTC midnight) |
| seat gratis | `free: true` / `access: "free_unlimited"` — dibayar allowance, tidak dimeter per token |
| seat premium | `access: "premium_only"`, `tier: "premium"`, tarif `input_credits_per_mtok` / `output_credits_per_mtok` |
| estimasi biaya turn | `ceil((input_tokens × rate_in + EXPECTED_OUTPUT × rate_out) / 1e6)` credits; guard "big turn" >10% saldo |
| dompet | `credit_usd` (wallet), `premium_credits`, `premium_bought/gifted/expiring_credits`, `bonus_credits`, `regular_wallet_credits` |
| tier akun | `new` / `young` / `established` (`AccountTierSchema`) |
| lane | `standard` / `fallback` / `wait` ditambah `lane:"slow"` + `hourly_ceiling` saat kapasitas sempit |
| pendanaan | iklan (Gravity) + allowance harian; `ads_required` = free completion dipause kalau iklan tidak tampil |
| guest | trial guest (`guest_allowance`, `guest_requests_remaining`), `/login` menaikkan allowance |

### Hierarki limit yang dikirim server
`hourly_ceiling` (per jam, lane slow) → `rolling_cap` (window bergulir) → `daily_cap` (harian) →
`global_cap` (batas layanan, **bukan** limit akun) → `queue_wait` (dekat budget harian) →
`concurrent` (1 request sekaligus di free tier) → `concurrent_session` (1 sesi aktif per akun).

## 2. Free tier vs premium

- **Gratis (9 seat)** — `particle`, `deepseek-v4.1-flash`, `glm-5.3-flash`, `gpt-oss-20b`,
  `hy4-flash`, `ling-3.0-flash`, `ling-3.1-flash`, `qwen3.7-flash`, `solar-mini-4`.
  Semua bisa dipakai selama allowance hari itu belum habis; seat gratis **tidak** butuh kredit beli.
- **Premium (12 seat, non-defense)** — `deepseek-v4.1-flash-1017-ultrafast`, `deepseek-v4-pro`,
  `gemini-4-carbon/hydrogen/neon`, `gpt-6.2-astra`, `inkling-2-mini`, `kimi-k3.1-pro`,
  `mimo-v2.6-flash`, `qwen3.5-35b-darkbloom`, `solar-pro-4`, `ultra-ultra-fast-credits`.
  Butuh kredit beli; tanpa kredit server menjawab `model_requires_credits` / `premium_allowance`.
- **Defense (7 seat)** — `abliterated-large-flash`, `abliterated-large-v2`,
  `deepseek-v4.1-flash-abliterated`, `gemma-4-uncensored`, `glm-4.7-flash-heretic`,
  `qwen3.6-plus-uncensored`, `uncensored-1.2`. Semua `premium_only`; CLI memisahkannya sebagai
  provider kedua (`free-pi-defense`), dan gateway ini pun tidak mencampurnya ke katalog utama.
- `fusion` = planner `deepseek-v4-pro` + executor `particle` (bukan seat terpisah di katalog kita).

## 3. Envelope error (wire)

Body JSON pada status apa pun:
```json
{"code":"...","message":"...","limit":"...","retry_after_seconds":90,
 "clears_at":"2026-12-01T00:00:00Z","remaining_credits_today":123,"allowance_credits":45000,
 "lane":"slow","hourly_ceiling":900,"error":{"code":"...","message":"...","type":"free_pi_error"}}
```
CLI membacanya dari pesan `"<status>: <json>"` (`parseErrorEnvelope`), lalu memakai `code` —
**bukan** status — sebagai vonis. `message` sudah ditulis untuk manusia, mis.
*"this model is busy right now — try again in a few minutes, or switch models with /model"*.

## 4. Taxonomy & scope (dipakai gateway)

| scope | codes | perilaku gateway |
| :--- | :--- | :--- |
| **request** | `context_too_long`, `context_too_long_for_fallback`, `first_prompt_too_long`, `bad_request`, `payload_too_large`, `invalid_*` | tidak ada lock; seat tetap siap untuk prompt berikutnya |
| **model** | `model_at_capacity`, `model_requires_credits`, `premium_allowance`, `reward_required`, `upstream_error`, `upstream_rate_limited` | lock **per model** saja (`modelLock_<model>`) |
| **allowance/day** | `daily_cap`, `hourly_ceiling`, `rolling_cap`, `queue_wait`, `global_cap`, `guest_allowance` | lock per model, durasi dari `retry_after_seconds`/`clears_at` |
| **concurrency** | `concurrent`, `concurrent_session` | lock per model pendek (10–15 s) |
| **kredensial/config** | `unauthorized`, `expired_token`, `denied`, `expired`, `account_ceiling`, `account_review`, `region_unavailable`, `consent_required`, `upgrade_required`, `ads_required`, `ip_blocked` | lock per model panjang; **connection tidak pernah di-disable otomatis** |

Aturan yang dipasang (`internal/providers/errorclassify_freepi.go`): setiap vonis free-pi
`ModelScoped = true` dan `DeactivateKey = false`. Artinya loop fallback menulis lock per model dan
**tidak** menulis cooldown akun (`LockConnectionRateLimit`) — sesuai instruksi: jangan disable akun,
jangan cooldown per akun, cukup per model.

## 5. Katalog live (2026-11-30)

`GET /client-version` → 28 seat (9 free + 12 premium main + 7 defense premium), `unavailable: []`.
Gateway: 21 seat di `FreePiModels`; `section:"defense"` sengaja di luar; filter saran dashboard
membuang seat yang `unavailable`.
