# axon-index — fast local context index for AxonRouter-Go

Stdlib-only Go CLI. No new dependency, no cgo, no `go.mod` change, so the
gateway's portability guarantee (AGENTS.md §4.F) is untouched. It is a dev
tool, not gateway code: it never touches `VERSION`, `version.json`, or
`CHANGELOG.md`, and it is not committed by this change — see Status below.

## What it does

One chunk per symbol, so an agent retrieves a function, not a 500-line file:

- **Go** (`go/parser`, exact): func, method, struct, interface, type,
  const/var groups, with imports and callee names per chunk.
- **TS / Svelte**: exported functions, classes, types, plus a component
  chunk per `.svelte` file. API route literals (`/api/...`, `/v1/...`)
  are stored as tags.
- **Markdown**: one chunk per H1–H3 section (AGENTS.md, ARCHITECTURE.md,
  `docs/`, `wiki/`). `CHANGELOG.md` is deliberately excluded: 30k lines
  of release history drowned code hits in every search.

Search is BM25 over an in-memory inverted index, with boosts for exact
symbol-name hits and code over prose. Tokens split camelCase and
snake_case, so `autoDetectSmartPools` matches `smart`, `pools`, and the
full name. `context` expands 1 hop: callers + callees + same-file
neighbours (Go call graph only; TS calls are not tracked yet).

## Usage (from the repo root)

```bash
go run ./tools/axon-index index                         # build .axon-index/index.json (incremental by file hash)
go run ./tools/axon-index search "rate limit sign in"   # top 10 hits, file:line + snippet
go run ./tools/axon-index search "SSE tool call id" -n 5
go run ./tools/axon-index symbol autoDetectSmartPools   # exact symbol lookup
go run ./tools/axon-index context autoDetectSmartPools  # symbol + callers + callees + same file
go run ./tools/axon-index map internal/proxy            # repo map for one subtree
go run ./tools/axon-index stats                         # files / chunks / kinds
```

`search`, `symbol`, `context`, `map`, and `stats` auto-build the index
on first use if `.axon-index/index.json` is missing.

## Measured on this repo (1 Des 2026, commit 10e90572)

- Index: **2.362 files, 18.876 chunks, 25 MB JSON**, first build ~6 s
  (incl. `go run` compile), incremental re-index ~3,5 s.
- Search: ~1,8 s per query cold (load 25 MB + build inverted index),
  most of it JSON parsing, not the search itself.
- Verified: `search "autoDetectSmartPools"` returns
  `web/src/components/combos/types.ts:755` as top hit (score 31,04),
  confirmed against `rg`. `context autoDetectSmartPools` returns the
  full function plus 45 same-file neighbours. `search "free pi paste
  token"` returns `HandleFreePiTokenConnection` and its tests in the
  top 10. `go vet` clean, `go test ./tools/axon-index/` passes.

## Known limits (honest)

- Query yang samar (mis. `rate limit sign in` = 3 konsep sekaligus)
  mengembalikan campuran doc + test + handler; query nama simbol yang
  exact selalu pinpoint, query samar butuh dipersempit.
- Call graph hanya untuk Go. `context` pada simbol TS/Svelte tidak
  menampilkan callers/callees, hanya tetangga satu file.
- Belum ada embeddings/semantik: ini lexical + struktural. Untuk
  pertanyaan bahasa manusia yang tidak mengandung kata kunci kode,
  tambahkan sinonim ke query atau pakai `map` dulu untuk menemukan
  paketnya.
- Index JSON 25 MB, dibaca utuh tiap query. Kalau terasa lambat,
  langkah berikutnya adalah simpan inverted index-nya (bukan cuma
  chunk) atau pindah ke SQLite FTS5.

## Status

- Kode di `tools/axon-index/` (7 file Go + 1 test, tiap file <300 baris),
  index di `.axon-index/index.json` (generated, jangan di-commit).
- **Belum di-commit, belum ada PR.** Sesuai AxonGate Law (§10):
  PR butuh konfirmasi bos; kerja ini selesai lokal, bos yang putuskan
  mau di-PR-kan atau tidak.
- Follow-up yang belum dikerjakan: tambahkan `.axon-index/` ke
  `.gitignore` (perlu PR), simpan inverted index biar search <0,5 s,
  dan TS call graph.
