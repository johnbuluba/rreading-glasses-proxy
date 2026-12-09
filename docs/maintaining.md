# Maintaining

Notes for the maintainer (and agents working on their behalf): how releases and the
repository are set up, known caveats, and open items. Read [AGENTS.md](../AGENTS.md) for
code-level rules and [design.md](design.md) for behaviour.

## Releasing

1. Merge PRs with Conventional Commit titles. `feat:` and `fix:` make release-please open
   or update a `chore(main): release X.Y.Z` PR.
2. Check that PR's diff: `.release-please-manifest.json`, `CHANGELOG.md` and the three
   `# x-release-please-version` lines in `charts/rreading-glasses-proxy/Chart.yaml`
   (`version`, `appVersion`, the Artifact Hub image) must all move to the new version.
3. Merge it with the admin bypass: `gh pr merge <n> --admin --squash --delete-branch`.
   Release PRs are created with `GITHUB_TOKEN`, and GitHub runs no CI on those, so the
   required checks never report. The code in them already passed CI on `main`. (A GitHub
   App token for release-please would remove this step; deliberately not set up.)
4. The `release` workflow tags `vX.Y.Z`, creates the GitHub release and runs `publish`:
   multi-arch image (`X.Y.Z`, `X.Y`, `latest`; `X` from 1.0), cosign signature, GitHub
   build provenance, OCI chart (signed) and Artifact Hub metadata.
5. Verify (commands in the [README](../README.md#verifying-releases)):
   `cosign verify` on image and chart, `gh attestation verify` on the image,
   `docker run --rm ghcr.io/johnbuluba/rreading-glasses-proxy:X.Y.Z --version`.

If `publish` fails after the tag exists, fix the workflow on `main`, then run the
`release` workflow manually with input `tag: vX.Y.Z`. Caveat: such a re-publish stamps the
commit of the workflow run, not the tag, into `--version` and the image's
`org.opencontainers.image.revision` label (this happened to 0.1.2, which reports
`e5f45b9`; its code is the tagged code). Normal releases are correct.

Versions before 1.0: `feat` and breaking changes bump the minor version, `fix` the patch
version. App and chart share one version.

## Repository setup

- **`main` is protected:** required checks `go`, `chart`, `image`, `conventional-title`;
  squash merges only (PR title = commit message); linear history; no force-push; admins
  can bypass.
- **Renovate** (GitHub App, config in `renovate.json`): automerges patch updates and
  non-major CI tooling once checks pass; everything else waits for review. Tool versions
  pinned in workflows need a `# renovate: datasource=… depName=…` comment to be tracked.
- **Security:** CodeQL default setup (Go, Actions), Dependabot alerts, private
  vulnerability reporting (see `SECURITY.md`), `govulncheck` in CI (`task vuln`).
- **Signing:** cosign keyless from `release.yml` on `main`; identity
  `https://github.com/johnbuluba/rreading-glasses-proxy/.github/workflows/release.yml@refs/heads/main`.
  Releases from 0.1.2 on are signed; Artifact Hub shows them as signed.
- **Artifact Hub:** the chart repository is registered; its ID is in
  `artifacthub-repo.yml`, pushed with every release as the `artifacthub.io` tag.
- **GHCR cleanup** (`.github/workflows/cleanup.yml`): Sundays 03:17 UTC, and manually as a
  dry run by default. Keeps the 10 newest `sha-*` images, all release tags, `latest`,
  `edge` and everything they reference; deletes orphaned untagged versions. The chart
  package is not touched.

## Lessons and caveats

- **Public instances are not always interchangeable with a self-hosted one.**
  `hardcover.bookinfo.pro` follows Hardcover's author `canonical_id` (merged authors),
  self-hosted rreading-glasses does not, so the same `/author/{id}` can come back under
  another `ForeignId` (seen: 62001→344588, 558993→237155, 1466819→202120). Bookshelf took
  that as an author move, relinked the authors, deleted their series and orphaned books.
  Fixed in 0.2.0: the ID check, and author refreshes no longer use the public instance by
  default (`public.authorRefresh`). Even with a matching ID, a public author can list
  different works.
- **Public `/search` is slow:** it returned Cloudflare 524 after about 125 s in tests, so a
  search fallback usually just uses up the request deadline.
- **Go toolchain:** `go.mod` pins `toolchain` (Renovate bumps it) and the Dockerfile's
  `golang:` image should move together. golangci-lint must be built with a Go version at
  least as new as the toolchain; a local install built with an older Go refuses to run, so
  use CI's pinned version.
- `cosign-installer` publishes no floating major tag; pin exact versions.

## Open items

- Renovate PR #18: `go.yaml.in/yaml` v3 → v4 (major). Check that config loading
  (`internal/config`, including `config.example.yaml` and the rendered chart configs via
  `task chart:lint`) behaves identically before merging.
- Ideas, not planned: per-path timeout for public `/search`; a Grafana dashboard and
  PrometheusRule alerts in the chart (cooldown open, fallback rate, public failures);
  tag-triggered publishing; stale-on-error for local answers; spreading author refreshes
  over several local instances (tokens).
