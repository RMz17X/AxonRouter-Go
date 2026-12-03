# 53 — croli audit fixes

- **fix(croli): discovery now uses the SSRF-guarded transport** — the bridge catalogue fetch rides a shared pooled client on `proxy.NewSafeTransport()` with the loopback allowance, exactly like the chat lane; a bridge URL can no longer dial metadata/LAN targets with the bridge key attached.
- **perf(croli): discovery is cached, collapsed and parallel** — failed fetches are negative-cached for 60s, concurrent misses for one origin collapse into a single fetch, per-origin fetches run in parallel (bounded), and `GET /api/provider-models` skips croli discovery when `?provider=` asks for another provider.
- **fix(croli): an expired catalogue is served stale while the bridge is down** instead of blanking the model picker mid-outage.
- **fix(croli): cache prune is per origin on edit (old + new URL) and on delete**, instead of wiping every bridge's catalogue.
- **feat(croli): the bridge URL is editable** — the Edit Connection modal gains a Bridge URL field for croli, seeded from the stored URL and sent back through `providerSpecificData`.
