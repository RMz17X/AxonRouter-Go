### Fixed

- **`/api/version` no longer claims "up to date" from an empty cache.** In a container the background
  update cycle never starts (self-update is refused there by design), so `GetCachedInfo` fabricated
  `latest = current, hasUpdate = false` with a *fresh* `checkedAt` — the most misleading field in the
  response. The endpoint now answers from a read-only manifest probe cached for ten minutes
  (`updater.CheckAvailability`), which never downloads or swaps a binary and is therefore allowed in a
  container. A failed probe reports `error` instead of silently reading as "current".

### Added

- **The response names the deployment, not just the version.** `buildCommit` and `buildTime` are
  stamped at link time (`Makefile` LDFLAGS), and `imageRef` / `imageDigest` come from
  `AXONROUTER_IMAGE` / `AXONROUTER_IMAGE_DIGEST` when the stack passes them — a container cannot read
  its own image reference. `selfUpdate` reports `binary` or `disabled-in-container`.
- **The sidebar's update banner tells the truth for containers**: instead of an "Update now" button
  that the gateway would refuse, it shows the image pull (`docker compose pull app && docker compose
  up -d app`) and says the update arrives as a new image.

### Note

Tag builds carry no `VERSION_BASE_SHA`, so `scripts/check-version-bump.sh` skips them entirely — a tag
cut outside a release PR can ship a version that the carriers never moved to.
