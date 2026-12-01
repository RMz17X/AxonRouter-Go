# Audit: Sistem Hedge — AxonRouter-Go vs OBF (2026-12-01)

Perbandingan dua implementasi speculative hedge di fleet: `internal/handlers/chat/hedging.go`
(repo ini) vs `lib/server/hedge.js` + `docs/features/HEDGE-SPECULATIVE.md` (`/workspaces/obf`).
Read-only; tidak ada kode yang diubah.

## Kesimpulan singkat

Dua sistem sejenis dalam mekanisme (race + stagger + cancel loser) tetapi **berbeda objek
balapan dan filosofi default**:

- **AxonRouter membalap akun** — kandidat = kredensial berbeda pada satu upstream API yang sama.
  Default **off**, dinyalakan selektif per provider (Gonka node 80ms/2, tokenharbor 75ms/32).
- **OBF membalap egress** — kandidat = jalur proxy/IP berbeda untuk request upstream yang sama.
  Default **on global** (parallel, 5000ms, maks 2 paralel), karena masalah dominan OBF adalah
  egress mati/lambat, bukan akun habis.

## Tabel perbandingan

| Aspek | AxonRouter-Go (`hedging.go`) | OBF (`lib/server/hedge.js`) |
|---|---|---|
| Objek balapan | Akun/kredensial provider (koneksi DB `providerConnections`) | Egress/proxy IP dari pool (`state.proxy`) |
| Default | Off; on untuk Gonka node (`IsGonkaNode`: dahl, gonka24) 80ms/2 attempt, tokenharbor 75ms/32 | On global sejak v2.6.63 (`ENABLE_SPECULATIVE_HEDGE=true`, `PROXY_FAILOVER_MODE=parallel`) |
| Delay | Flat per provider; override `ProviderStrategies` DB per provider | `hedgeDelayMs` 5000ms default; **adaptif**: 2000ms untuk egress terbukti lambat (EWMA time-to-headers > 4000ms, ≥3 sukses) — v2.6.64 |
| Paralelisme | `maxAttempts` = cap kandidat (2 Gonka, 32 tokenharbor), staggered launch | `maxHedgeConcurrency` = 2 pada mode parallel (`chat-attempt-core.js:139`), 1 sequential |
| Keputusan pemenang | **Commit on first write** — kandidat pertama yang menulis byte body menang (`hedgedResponseWriter`); header saja belum menang | **Header 200** — pemenang diputuskan di fase pre-stream; stream setelahnya di luar cakupan hedge |
| Header-cepat-stream-mati | Teratasi oleh commit-on-first-write: kandidat yang kirim header lalu stall sebelum body tidak jadi pemenang | Diakui tidak terbantu hedge; ditangani penalti stall terpisah (`penalizeStalledEgress`, cooldown 60→300→1800s bertier, guard idle fase awal bertier token 10/15/20s + override per model) |
| Budget kegagalan total | Admission timeout (hanya tokenharbor 90s); combo: volatile stall policy 30s + bench 3 menit untuk Gonka | `perAttemptTimeoutMs` 10s, `globalDeadlineMs` 65s, gerbang pre-stream 45s (`PRESTREAM_ATTEMPT_GATE_MS`) |
| Klasifikasi gagal saat race | `model_concurrency` → cooldown per-model 10s per-node (Gonka); spent credential → disable koneksi (classifier); media unsupported → break | 429 kuota per-IP-per-model → parkir egress; transport error → daftar `stalledEgress` di-exclude sisa request; 401/403 identik ≥3 → fail-fast seluruh chain |
| Rotasi kandidat | Cursor atomik per provider (`dahlHedgeCursor`, `gonka24HedgeCursor`, `tokenharborHedgeCursor`) — tiap wave ambil slice akun berbeda | `candidatePool.find(c => !triedProxies.has(c))` — exclude linear, tanpa cursor |
| Sesi/stickiness | `SessionAffinityStore.EvictConnection` saat kandidat gagal | `releaseTaskSession` per task gagal; `evictStreamFailure` saat stall |
| Biaya yang diakui | Tiap kandidat yang terbang = 1 request upstream atas akun masing-masing | Eksplisit didokumentasikan: tiap balapan = +1 hit kuota free-lane (dihitung per request, abort tidak mengembalikan) |
| Bukti drill | Unit test (policy, rotasi, cooldown, isolasi antar-node) + integration suite | Drill staging rig 6 leg terukur (rescue 5,01s @5000; +1 hit/6–8 request; penalti stall 6/6→1 stall) |

## Hal yang masing-masing punya dan yang lain tidak

**Punya AxonRouter, tidak ada di OBF:**
- Wave mode (`executeHedgedWaves`): seluruh pool di-walk ber-wave setelah fast-fail massal.
- Isolasi cooldown antar node sejenis (key cache per provider) — relevan sekarang ada 2 node Gonka.
- Bench provider-wide per combo (`benchProviderModels`) — stall satu node Gonka mem-bench semua
  entrinya di combo, bukan per-entry.

**Punya OBF, tidak ada di AxonRouter:**

> Update 2026-12-01: dua item dari daftar ini sudah di-port lewat PR #34 — fail-fast auth identik (≥3 kandidat) dan admission budget Gonka 30s dengan knob `hedgeAdmissionMs`. Sisanya masih terbuka.

- Hedge adaptif berbasis EWMA latency (balapan dini 2000ms hanya untuk egress terbukti lambat).
- Guard idle fase awal bertier token prompt (10/15/20s) + override per model (`mimo=30000`).
- Cooldown stall bertingkat 60→300→1800s untuk egress stall kronis.
- Fail-fast auth-error identik antar kandidat (≥3 → putus chain).
- Keputusan penolakan terdokumentasi: watchdog TTFB ditolak karena merugikan prefill lambat yang sah.

## Catatan desain

Perbedaan "akun vs egress" menjelaskan perbedaan delay: 80ms masuk akal untuk membalap akun
(429 Gonka instan, jawaban cepat), sedangkan 5000ms OBF adalah nilai yang dipilih operator
setelah drill membuktikan delay 1,5s "membalap reasoning yang wajar" dan membakar kuota —
lesson yang relevan bila suatu saat delay hedge Gonka dinaikkan: jangan balap attempt yang
masih wajar selesaian sendiri.

Commit-on-first-write (AxonRouter) secara prinsip lebih ketat dari header-commit (OBF), tetapi
tidak menutup kasus "chunk pertama lalu mati" — di sisi AxonRouter kasus itu ditangani lapisan
combo stall policy, bukan hedge.
