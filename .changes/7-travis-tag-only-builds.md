### CI: Travis builds are tag-only

- Added a top-level `if: tag IS present` build condition to `.travis.yml` (owner order 2026-11-29, direct commit): Travis now generates builds only for release tags. Non-tag requests are rejected before any job is generated — they appear under the Requests tab as "Skipped as per condition" — so branch pushes no longer consume the shared Travis slot or credits. Tag builds run the full verification suite and the publish leg exactly as before, and `build_pushes` stays enabled in the repo settings because tag builds ride on it.
