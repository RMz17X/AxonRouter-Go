### CI: GitHub Actions on InstaBox runners (Travis port)

- Added `.github/workflows/ci.yml` (manual dispatch) and `.github/workflows/release.yml` (`v*` tags + dispatch), porting the `.travis.yml` pipeline — changelog-fragment check + version guard, web build + tests + svelte ratchet, `go vet` / `go test`, release-binary PGO assertion, env-gated dashboard E2E — to ephemeral InstaBox runners (`instabox-medium`, no GitHub Actions minutes).
- Release tags now publish from `release.yml`: `make cross`, multi-arch `Dockerfile.release` push to GHCR (`<tag>` / `latest` / `sha-<short>`), and a GitHub Release carrying the five binaries + `SHA256SUMS.txt`, all authenticated with the built-in `GITHUB_TOKEN` instead of the Travis-era PAT secrets. `.travis.yml` remains in-tree, inert, as the fallback.
