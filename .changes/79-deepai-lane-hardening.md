### deepai

- **Streaming answers in any non-ASCII script no longer arrive corrupted** on the
  `deepai-free` lane. The relay marshalled each raw 128-byte read into an SSE
  frame, and `json.Marshal` replaces a truncated multi-byte sequence with U+FFFD,
  so a Chinese or emoji reply was visibly broken (`"你\ufffd…"`). A read is now
  split after its last complete UTF-8 sequence and the tail waits for the next
  one; a tail left over at EOF is sanitized instead of aborting the frame, and the
  non-streaming path carries the same guard. Verified end to end against the live
  lane: `answer="你好世界"`, frames valid.
- **The keyed lane identifies itself per process instead of pretending to be one
  install.** `X-DeepAI-Code-Instance` was a hardcoded 32-hex string shared by every
  deployment; the shipped client draws it as 16 random bytes at process start, and
  we now do the same. `X-DeepAI-Code-Machine` is **no longer sent**: it is a host
  SMBIOS identity, not a constant, and upstream is entitled to refuse metered
  models for it (`machine_required` stays model-scoped, so the free catalogue keeps
  serving). An operator holding a real binding can still supply one through the
  connection's stored headers, which override the static set. Live check: the
  machine-less header set still clears the version gate (`401 auth_required` with a
  fake key, against `426 lane_version_unsupported` when the lane headers are
  omitted).
- **Every refusal code now has a verdict.** Only `auth_required` was classified, so
  `426 lane_version_unsupported` - our own build's fault, identical for every
  account - was read as a one-minute throttle on a healthy key, and one stale build
  could burn a whole pool. It now falls back without penalizing the key or parking
  the account; `check_in_refused` deactivates the key (the same operator action
  `auth_required` needs) and counts as a permanent credential failure;
  `machine_bound` / `network_bound` park the account for 24h because only the
  operator can clear a binding; `pro_required` and `theos_exhausted` /
  `theos_insufficient` are model-scoped and parked. The rule is scoped to
  `deepai` / `deepai-free` and their aliases - another provider keeps the generic
  verdict, pinned by a test.
- `internal/proxy/executor/deepai.go` drops from 325 to 206 lines: the island-key
  algorithm moves to `deepai_hash.go`, the SSE relay to `deepai_stream.go`, and the
  multipart envelope becomes `deepaiFormBody` so its exact field set is pinned by a
  test.
