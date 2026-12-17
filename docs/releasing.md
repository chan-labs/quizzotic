# Releasing

Every PR merged to `main` cuts a release automatically. Nobody tags by hand.

## How it works

1. The merge queue squash-merges the PR to `main`. That push starts `.github/workflows/auto-release.yml`.
2. The `version` job finds the merged PR for each commit on `main` since the latest `v*` tag (the commits-to-pulls API), reads its labels and author, and runs `tools/nextversion` (unit tested; `go test ./tools/nextversion`). It then creates the tag through the API.
3. The `publish` job calls `.github/workflows/release.yml` for that tag. A tag pushed with `GITHUB_TOKEN` does not start other workflows, so the automatic path calls the release workflow directly instead of waiting for a tag push.
4. `release.yml` runs GoReleaser, which:
   - builds static binaries (`CGO_ENABLED=0`) for linux, darwin and windows on amd64 and arm64;
   - publishes archives, `checksums.txt` and release notes (one line per merged PR title, dependency bumps grouped apart) as a GitHub release;
   - builds and pushes a multi-arch (amd64, arm64) distroless image to `ghcr.io/chan-labs/quizzotic`, tagged `<version>` and `latest`.

Image tags have no leading `v`: git tag `v0.6.0` publishes `ghcr.io/chan-labs/quizzotic:0.6.0` (and `latest`).

Releases are serialized (concurrency group `auto-release`, never cancelled mid-run). GitHub keeps only the newest waiting run, so a run can be dropped while another publishes; the next run covers every PR since the latest tag, so no label is lost.

## Choosing the level

The level comes from labels on the PR, which apply per PR:

| Label | Effect |
| --- | --- |
| `no-release` | No release. Wins over every other label. Use for PRs that only change docs, CI, skills, agent files or other non-shipping tooling. |
| `major` | Next major version (`v0.5.0` to `v1.0.0`). Only the maintainer applies it. Agents never do. |
| `minor` | Next minor version (`v0.5.0` to `v0.6.0`). The default when no level label is set. |
| `patch` | Next patch version (`v0.5.0` to `v0.5.1`). Fixes and dependency bumps. |

- With several level labels, the highest wins. Other labels are ignored.
- PRs by bots (Dependabot and the like) default to `patch`. `.github/dependabot.yml` also adds the `patch` label to its PRs.
- Agent PRs are authored by the maintainer's account and default like any human PR: minor unless labelled.
- Still on 0.x, so a default merge goes 0.6.0, 0.7.0, and so on.
- Add or fix the label before the PR merges. A label changed afterwards does not alter a release already cut.
- The PR title is the release note, so write it for the reader. Release notes come from GoReleaser's changelog, which cannot see labels, so the title of a `no-release` PR still appears in the notes of the next release.

`CHANGELOG.md` is frozen. Release notes live on [GitHub Releases](https://github.com/chan-labs/quizzotic/releases); the entries that were queued in `CHANGELOG.md` before automation ship in the first automated release.

If publishing fails, the tag already exists, so the next run starts from it and would never publish that version. Re-run the failed `publish` job of the same workflow run (the tag is kept), or use the manual fallback below.

## Manual release (fallback)

If the automatic workflow is down, push a tag from an up-to-date `main`: `git tag v0.6.1 origin/main && git push origin v0.6.1`. `release.yml` still triggers on any pushed `v*` tag and publishes the same artifacts. Tags are `v` plus a semver version; the older `v0.1` predates this convention. Tags with a pre-release suffix (`v0.7.0-rc.1`) are marked as pre-releases and do not move `latest`. The automatic version job ignores such tags and picks the highest plain `vX.Y.Z` tag.

First release only: the GHCR package is created private. In the repository's package settings, change its visibility to public and link it to the repository, then check `docker pull ghcr.io/chan-labs/quizzotic:<version>` works while logged out.

## Trying it locally

Nothing below publishes anything.

```sh
mise run release-check   # validate .goreleaser.yaml
mise run snapshot        # build archives, checksums and local images into ./dist
```

Both run the prebuilt GoReleaser binary pinned in `mise.toml` (`mise install`
fetches it; no Go modules are downloaded). `release.yml` pins the same version,
so keep the two in step. `mise run snapshot` also needs Docker with buildx for the image step.

## Running the image

The image runs as the numeric user `65532:65532` (distroless `nonroot`), so it starts under Kubernetes `runAsNonRoot: true` with no `runAsUser` override. A mounted data volume must be writable by uid/gid 65532 (for example `fsGroup: 65532`).

```sh
docker run --rm -p 8080:8080 \
  -v "$PWD/quizzotic.yaml:/etc/quizzotic/quizzotic.yaml:ro" \
  ghcr.io/chan-labs/quizzotic:latest
```
