# AGENTS.md

Guidance for coding agents and contributors working in this repository.

## What this is

A Go reverse proxy for [rreading-glasses](https://github.com/blampe/rreading-glasses)
metadata servers. It sends each request to the user's own instance(s) first and, when they
fail or time out, answers from an optional cache of earlier fallback answers or from a public
rreading-glasses instance. It ships as a multi-arch container image and a Helm chart.

Read [docs/design.md](docs/design.md) before changing behaviour; the
[README](README.md) is the user-facing reference.
[docs/maintaining.md](docs/maintaining.md) covers releases, repository setup, known
caveats and open items.

## Layout

```
cmd/rreading-glasses-proxy/  main: flags, wiring, servers, graceful shutdown
internal/config/             config loading (defaults → YAML → RRGP_* env), validation
internal/proxy/              request handling, upstream attempts, cooldown, metrics
internal/cache/              Store interface, entry codec, memory/sqlite/redis stores
internal/admin/              /healthz, /readyz, /metrics
internal/version/            build info set with -ldflags
charts/rreading-glasses-proxy/  Helm chart (ci/*-values.yaml are the test cases)
docs/                        design doc and logo/banner assets
```

## Commands

Use the [Taskfile](Taskfile.yml) (`task --list`):

- `task test`: unit tests with `-race` (Redis store tests are skipped)
- `task test:all`: also runs the Redis store tests against a throwaway container (needs Docker)
- `task lint`: `go vet` + golangci-lint (config in `.golangci.yml`)
- `task vuln`: govulncheck (known vulnerabilities reachable from the code)
- `task chart:lint`: lint/render every `ci/*-values.yaml`, kubeconform, `--check-config`
- `task ci`: everything CI runs
- `task docker:build` / `task docker:buildx`: local image / all platforms
- `task assets`: re-render `docs/assets/*.png` from the SVGs (Inkscape)

Run `task ci` (or at least `task lint test chart:lint`) before proposing a change.

## Behaviour that must not change by accident

These are deliberate design decisions; changing them needs a design-doc update:

- Local instances are always tried first; the cache and the public instance are fallbacks.
- No fallback on 404 or other 4xx except the statuses in `fallbackOn` (default
  429/500/502/503/504).
- Only GET/HEAD fall back. Other methods go to a local instance only and are never cached.
- Only public answers are cached; local answers never are.
- Public answers for `/author|/work|/series/{id}` are only used if their `ForeignId` equals
  the requested ID; anything else corrupts the client's library.
- Author refreshes (`/author/{id}` without `?edition=`) never use the public instance or the
  cache unless `public.authorRefresh` is enabled.
- Nothing identifying the client is sent to the public instance: only `Accept`,
  `Accept-Encoding` and the proxy's own `User-Agent`.
- Response bodies pass through unchanged (gzip is only decompressed for clients that do not
  accept it).
- One overall deadline per request; per-attempt timeouts cover time to response headers.
- The admin endpoints stay on their own port.

Every behaviour change needs a test in `internal/proxy/proxy_test.go` (fake upstreams with
`httptest`). Timing-based tests must stay stable under `go test -race -count=5`.

## Changing configuration

A new or changed setting touches all of these; keep them in sync:

1. `internal/config/config.go`: struct field (`koanf` tag = lower-case key), default in
   `Default()`, check in `Validate()`
2. `internal/config/config_test.go`
3. `config.example.yaml` (a test checks that it matches the defaults)
4. `charts/rreading-glasses-proxy/values.yaml` and `values.schema.json`
5. The configuration table in `README.md`, and `docs/design.md` if behaviour changes

Unknown keys in a config file are an error. Unknown `RRGP_*` variables only warn.

## Commits, PRs and releases

- [Conventional Commits](https://www.conventionalcommits.org/). PRs are squash-merged, so the
  **PR title** is the commit message and is checked in CI. `feat:` and `fix:` produce
  releases; `chore:`, `docs:`, `ci:`, `build:`, `test:` and `refactor:` do not.
- `main` is protected: the `go`, `chart` and `image` checks must pass.
- Do not add AI co-author or "generated with" trailers to commits or PRs.
- Never edit `CHANGELOG.md`, `.release-please-manifest.json` or the versions in
  `charts/rreading-glasses-proxy/Chart.yaml` by hand. release-please maintains them; keep the
  `# x-release-please-version` markers.
- App and chart share one version. A release publishes the image and the OCI chart to GHCR.
- Renovate keeps dependencies current but does not merge; the weekly maintenance run merges
  patch and minor updates and holds majors for the maintainer. Pin new
  tool versions in workflows with a `# renovate: datasource=… depName=…` comment above
  `version:` so Renovate tracks them.

## Public repository hygiene

Everything committed here is public. Do not commit personal data, private hostnames,
internal cluster details, credentials or test captures of real user traffic. Use generic
examples (`http://rreading-glasses:8788`) in docs and tests.

## Local notes

`CLAUDE.local.md`, if present, holds a maintainer's private notes and is not committed.
