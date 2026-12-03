### Added

- **Croli joins the provider catalogue as a first-class provider** (`croli`, alias `cr`), for the
  community `croli2api` bridge: one bridge process per Croli account, OpenAI-compatible on `/v1`,
  authenticated with the bridge's own `--api-key`.
- **The bridge URL is a per-connection field** (`Bridge URL` in the add-connection modal, stored as
  `providerSpecificData.baseUrl`) — one bridge per account is the bridge's documented rotation model,
  so no registry constant could ever be right. A connection without one fails with a sentence that
  says so, not a dial to an empty host. Dials to the bridge are loopback-allowed (`LocalByDesign`),
  like ollama-local: the bridge runs on loopback, LAN or a tunnel by design.
- **The model catalogue is discovered from the bridge, not listed.** The Croli pool changes, so the
  provider page reads `{bridge}/v1/models` from each active connection and serves the union
  (deduplicated, cached per origin for five minutes, bounded cache, one dead bridge skipped while
  another answers). Editing a connection prunes the cache.
- **The bridge's failure vocabulary is classified, provider-scoped**: `503 no available channel` and
  `model_not_found` park the *model* for a minute — a dead channel is the pool being down, not the
  account; a bridge refusing our key (`401 unauthorized` / `device key unusable`) retires the
  connection; `access_denied "update Croli"` (a signature bypass) is a request fault with nothing to
  lock. Sibling providers never see these markers.
