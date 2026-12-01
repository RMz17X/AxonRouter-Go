# Why `axon.hijitoko.com` does not auto-rebuild when a release lands

Date: 2026-12-01 · Scope: the release → image → container delivery chain for
AxonRouter-Go, and the update status the gateway reports about itself.
Read-only audit; nothing below is applied.

## Summary

Nothing in the product rebuilds itself. There are three separate layers, and only the last one is
supposed to move a production container:

| layer | what it does | trigger |
| --- | --- | --- |
| build (CI) | builds binaries + pushes `ghcr.io/rmz17x/axonrouter-go` (`<tag>`, `sha-<short>`, `latest`) | a **`v*` tag push**, never a merge to `main` |
| runtime (the gateway) | deliberately refuses to self-update | — (by design, see §1) |
| delivery (host) | pulls the new image and recreates the container | a watchtower instance on DewaCloud |

So "why doesn't it auto rebuild" has a precise answer: this project has no rebuild step at all. CI
publishes an image; the host either pulls it or it does not.

## 1. The gateway cannot update itself — by design, in a container

`internal/updater/container.go` defines `AXONROUTER_IN_CONTAINER`; every image and compose stack sets
it to `1` (`Dockerfile:56`, `Dockerfile.release:24`, `docker-compose.{single,cluster,build}.yml`).
With that marker:

- `CheckUpdate` returns `ErrSelfUpdateDisabledInContainer` before it probes anything
  (`internal/updater/updater.go:165-171`);
- `StartBackgroundCheck` returns immediately, so no periodic check goroutine ever starts
  (`updater.go:705-712`);
- `axonrouter-go update` prints the explanation and exits (`cmd/axonrouter-go/main.go:96-112`).

The rationale in the code is correct: a binary replaced at runtime is undone by the next recreate and
desynchronises the node from its stack. Container updates are image updates.

## 2. The build only happens on a tag

`.github/workflows/release.yml` runs on `push: tags: ['v*']` and publishes the multi-arch image. A
merge to `main` produces no image — which is why the release law (§10.4) batches changes into a
`release/vX.Y.Z` PR and tags the merge commit. Today's tags confirm the pipeline itself is healthy:

```
v1.10.97  completed success  2026-11-30T19:50:52Z
v1.10.98  completed success  2026-12-01T04:34:24Z
v1.10.99  completed success  2026-12-01T07:15:43Z
v1.10.100 completed success  2026-12-01T07:20:51Z
```

`docker manifest inspect ghcr.io/rmz17x/axonrouter-go:latest` answers anonymously, so the package is
public and the tag exists — the registry side is fine.

## 3. Delivery is watchtower's job, and it is configured on the host

`docker-compose.single.yml:50` and `cluster.yml:44` default to
`${AXONROUTER_IMAGE:-ghcr.io/rmz17x/axonrouter-go:latest}`. A watchtower instance on DewaCloud is what
turns a new `latest` digest into a running container — recorded in this repo at
`.local/staging/NOTES.md:103`:

> watchtower auto-update did the job at 15:42:32Z: Found new image, SIGTERM, recreated container.

Consequences worth knowing:

- **Watchtower never builds.** It only pulls. A failed publish leg or an untagged merge looks exactly
  like "no update available".
- **It polls on its own interval** (24 h by default unless the host passes `--interval`), so a release
  can sit unpulled for hours.
- **It only moves tags that float.** If a deployment pins `AXONROUTER_IMAGE=ghcr.io/rmz17x/axonrouter-go:1.10.98`,
  watchtower will never advance it.
- **The container must be eligible**: with `--label-enable` the container needs
  `com.centurylinklabs.watchtower.enable=true`; with `--scope` it needs the matching scope.

The interval, scope and label settings live on the DewaCloud host, not in this repo, so they are the
first thing to read there (`docker inspect watchtower`, `docker logs watchtower --tail 50`).

## 4. Finding — `/api/version` reports "up to date" even when it is not

**Evidence, taken from production while writing this audit:**

```
$ curl -s https://axon.hijitoko.com/api/version
{"currentVersion":"1.10.98","latestVersion":"1.10.98","hasUpdate":false,
 "checkedAt":"2026-12-01T07:35:10Z", ...}
```

But `v1.10.100` was already the latest release at that moment (`gh release list` → `v1.10.100`,
published 07:28:27Z). The gateway claims to be current when it is two releases behind.

**Cause.** `ChatHandler.HandleVersion` (`internal/handlers/chat/chat.go:524-527`) returns
`updater.GetCachedInfo()`. In a container the cache is never filled, because the background check is
skipped (§1), and `GetCachedInfo`'s empty-cache fallback
(`internal/updater/updater.go:97-115`) fabricates an answer:

```go
LatestVersion: CurrentVersion,
HasUpdate:     false,
CheckedAt:     time.Now().UTC().Format(time.RFC3339),   // "fresh" timestamp, stale verdict
```

The `checkedAt` is therefore the most misleading field in the response: it looks like a check
happened a second ago.

**Impact.** An operator reading the dashboard cannot distinguish "up to date" from "a release exists
but watchtower has not pulled it yet". The same false negative is what makes a lagging deploy look
like a broken build pipeline.

## 5. Recommendations (in order)

1. **Make the status honest (code change, small).** Add a read-only availability probe that a
   container *may* run — a plain `GET https://raw.githubusercontent.com/RMz17X/AxonRouter-Go/main/version.json`
   with a short cache (10 min), never `PerformSelfUpdate`. Feed it to `HandleVersion` and report
   `selfUpdate: "disabled-in-container"` alongside, so `hasUpdate: true` means "a newer release
   exists" and the UI can say *pull the image* instead of *update*.
2. **Expose what is actually running.** Return the image digest the process was started from
   (label/env at build time) so the dashboard can show `deployed digest` vs `latest digest`.
3. **Tighten delivery on DewaCloud** (host-side, operator's call): run watchtower with
   `--interval 300 --cleanup --label-enable` plus the compose label, or a systemd timer doing
   `docker compose pull app && docker compose up -d app`. Keep the staging-first rule (§9) — a timer
   that pulls `latest` straight into production skips the staging gate.
4. **Keep the build gate as it is.** `v*` tag only. A merge to `main` publishing an image would put
   unreleased work in `latest`, which is exactly what the batched-release law exists to prevent.

## 6. Addendum (same day) — two tags were cut outside a release, so the carriers stayed at 1.10.98

While implementing recommendation 1 the probe exposed a second defect, and it changes the reading of
the evidence above.

```
main                       VERSION=1.10.98  version.json latestVersion=1.10.98
v1.10.100  4fcf6a739      VERSION=1.10.98   (main is NOT an ancestor)
v1.10.99   4737db3b8      VERSION=1.10.98   (main is NOT an ancestor)
gh release list            v1.10.100 (latest), v1.10.99
```

Both tags exist, both published images, and **both carry `VERSION=1.10.98`** on commits that are not
in `main`. So the manifest really does say 1.10.98, and `hasUpdate: false` was *coherent with the
carriers* while being wrong about reality: a build stamped 1.10.99 and 1.10.100 was published.

Why the guard did not stop it: `scripts/check-version-bump.sh` is invoked with
`VERSION_BASE_SHA: ${{ github.event.pull_request.base.sha }}` (`release.yml:85`, `ci.yml:76`). On a
tag push there is no pull request, the base is empty, and the script exits immediately with
`version-guard: no comparable base SHA, skipping`. A tag cut outside a release PR is therefore
unguarded — which is how two versions shipped with the carriers unmoved.

Two consequences worth acting on:

- **The version string cannot identify a build.** A container built from tag `v1.10.100` reports
  `1.10.98`, so the dashboard, the manifest probe and the operator all see the same number for
  different binaries. `buildCommit` / `buildTime` in `/api/version` (PR #28) exist precisely to break
  that tie: it is the only field that distinguishes them.
- **`latest` in GHCR may not be `main`.** The floating tag currently points at an image built from a
  branch commit. A watchtower pull of `latest` therefore deploys code that never passed through
  `main` — the opposite of the batched-release intent.

Recommended follow-ups: run the version guard on tag builds too (`VERSION_BASE_SHA=$(git describe
--abbrev=0 --tags $(git rev-parse HEAD^) )` or compare against the previous tag), refuse a tag whose
`VERSION` does not equal the tag name, and pin the production stack to the version tag
(`AXONROUTER_IMAGE=…:1.10.100`) instead of `latest` so a deploy is a decision, not a float.
