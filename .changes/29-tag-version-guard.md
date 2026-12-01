### Fixed

- **A release tag must match the version inside it.** `v1.10.99` and `v1.10.100` were cut outside a
  release PR and shipped `VERSION=1.10.98`, so two published images reported a version that was not
  their own — and `/api/version`, the manifest and the operator all saw 1.10.98 for three different
  binaries. The release workflow now checks, on every `v*` tag, that the tag name equals `VERSION`,
  `version.json`'s `latestVersion` and `updater.CurrentVersion`, and that the tag is newer than the
  highest existing one. The PR-side guard could not catch this: it keys on
  `github.event.pull_request.base.sha`, which is empty on a tag push.
