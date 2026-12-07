# rreading-glasses-proxy Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the Go reverse proxy, its container image, Helm chart and GitHub Actions as specified in the design.

**Architecture:** A single Go binary. `internal/config` loads koanf config. `internal/proxy` implements local-first/cache/public request handling. `internal/cache` defines the store interface with memory, SQLite and Redis backends. `internal/admin` serves health and metrics on a separate port. `cmd/rreading-glasses-proxy` wires everything together.

**Tech Stack:** Go 1.26, koanf v2, log/slog, prometheus/client_golang, eko/gocache v4 (ristretto + go-redis stores), modernc.org/sqlite, Helm 3/4, GitHub Actions, release-please, docker buildx.

**Spec:** `docs/superpowers/specs/2026-12-07-rreading-glasses-proxy-design.md`

## Global Constraints

- Module path `github.com/johnbuluba/rreading-glasses-proxy`; licence GPL-3.0-or-later.
- `CGO_ENABLED=0` everywhere; images for `linux/amd64`, `linux/arm64`, `linux/arm/v7`.
- Env prefix `RRGP_`, `__` between levels, comma-separated lists.
- Defaults: listen `:8788`, adminListen `:9090`, requestDeadline 60s, fallbackOn 429/500/502/503/504, local.timeout 25s, cooldown 3 failures / 60s, public url `https://hardcover.bookinfo.pro`, public.timeout 30s, maxConcurrent 4, cache.type none, maxTTL 6h, maxEntryBytes 8MiB, memory.maxBytes 128MiB, sqlite.path `/data/cache.db`, cleanupInterval 10m, redis keyPrefix `rrgp:`.
- Response header `X-Metadata-Source: local|cache|public|none`.
- Metric names as listed in the spec (`rrgp_*`).
- Conventional Commits, no co-author trailers, no personal or home-lab data in any file.

## Review Focus

- Client disconnects mid-request: upstream attempts are cancelled and no fallback is started (test: cancelled request context → no public hit).
- Public instance returns an absolute `Location` to its own host: rewritten to a relative path (test in Task 5).
- Gzip entry served to a client without `Accept-Encoding: gzip`: decompressed body, no `Content-Encoding` header, correct `Content-Length` (test in Task 5).
- Very large local response (multi-MB author) is streamed, not buffered, and is not cut off by the per-attempt timeout once headers arrived (test: slow body after fast headers).
- Every local instance in cooldown: requests go straight to cache/public without waiting (test in Task 5).

---

### Task 1: Scaffold, version, config

**Files:** `go.mod`, `internal/version/version.go`, `internal/config/config.go`, `internal/config/config_test.go`, `config.example.yaml`, `.gitignore`

**Produces:**
- `version.Version, version.Commit, version.Date string` (ldflags), `version.UserAgent() string` = `rreading-glasses-proxy/<Version> (+https://github.com/johnbuluba/rreading-glasses-proxy)`.
- `config.Load(path string, environ []string) (*config.Config, error)`; `(*Config).Validate() error`; `(*Config).Redacted() *Config`; `(*Config).Warnings() []string`.
- `Config` fields mirror the spec YAML; durations are `time.Duration`, byte sizes are a `ByteSize int64` type accepting `8MiB`, `128MiB`, plain integers.

- [ ] Tests: defaults match Global Constraints; file overrides defaults; env overrides file (`RRGP_CACHE__TYPE=sqlite`, `RRGP_LOCAL__TIMEOUT=20s`, `RRGP_LOCAL__URLS=http://a:1,http://b:2` → 2 URLs, `RRGP_CACHE__MAXENTRYBYTES=1MiB`); validation errors for empty `local.urls`, bad URL, unknown cache type, non-positive durations; warning when `len(urls)*local.timeout+public.timeout > requestDeadline`; `Redacted()` hides redis password.
- [ ] Implement, run `go test ./internal/config/...`, commit `feat(config): load config from file and environment`.

### Task 2: Cache core and backends

**Files:** `internal/cache/cache.go` (Entry, Store, Key, codec, noop, `New`), `internal/cache/memory.go`, `internal/cache/sqlite.go`, `internal/cache/redis.go`, `internal/cache/store_test.go`, `internal/cache/cache_test.go`

**Produces:**
- `type Entry struct { Status int; Header http.Header; Body []byte; StoredAt time.Time }`
- `type Store interface { Get(ctx, key string) (*Entry, bool, error); Set(ctx, key string, e *Entry, ttl time.Duration) error; Ping(ctx) error; Close() error }`
- `cache.Key(u *url.URL) string` → `v1:` + path + `?` + sorted query (no `?` when empty).
- `cache.New(ctx, cfg config.Cache, log *slog.Logger) (Store, error)`; `cache.Noop`.
- `cache.Encode(*Entry) ([]byte, error)` / `Decode([]byte) (*Entry, error)` (versioned envelope).

- [ ] Tests: key normalisation (`/a?b=2&a=1` == `/a?a=1&b=2`); codec round trip; shared suite `runStoreSuite(t, Store)` for get/miss, set/get, overwrite, TTL expiry (short TTL, sleep), 1 MiB body; memory evicts when over `maxBytes`; SQLite file survives reopen and cleanup removes expired rows; Redis suite runs when `RRGP_TEST_REDIS_ADDR` is set.
- [ ] Implement, run `go test ./internal/cache/...` (with Redis via `docker run -d -p 6379:6379 redis:7-alpine`), commit `feat(cache): add memory, sqlite and redis stores`.

### Task 3: Proxy handler

**Files:** `internal/proxy/proxy.go`, `internal/proxy/upstream.go` (attempts, header rules), `internal/proxy/cooldown.go`, `internal/proxy/metrics.go`, `internal/proxy/proxy_test.go`, `internal/proxy/cooldown_test.go`

**Consumes:** `config.Config`, `cache.Store`, `cache.Key`.

**Produces:** `proxy.New(cfg *config.Config, store cache.Store, reg prometheus.Registerer, log *slog.Logger) (http.Handler, error)`.

- [ ] Tests (httptest fakes): local 200 → `local`, public never hit; local 404/400 passed through, no public; each of 429/500/502/503/504 → public, `public`; local timeout → public; overall deadline → 504 `none`; two locals tried in order; cooldown opens after 3 failures, skips local, half-open probe closes it; public 200 cached and next failure served `cache`; public 404 passed through, not cached; public failure after local 500 → local's status and body; POST/DELETE local only, no fallback; redirects passed through, absolute public Location rewritten; HEAD; gzip entry decompressed for non-gzip client; public gets only Accept/Accept-Encoding/User-Agent (no X-Forwarded-For, no cookies); public concurrency limit honoured; client cancel → no public request; slow body after fast headers is not cut by `local.timeout`; entries above `maxEntryBytes` not cached; TTL = min(s-maxage, maxTTL).
- [ ] Implement; access log line per request with fields from the spec; metrics from the spec. Run `go test -race ./internal/proxy/...`, commit `feat(proxy): local-first proxy with public fallback`.

### Task 4: Admin server and main

**Files:** `internal/admin/admin.go`, `internal/admin/admin_test.go`, `cmd/rreading-glasses-proxy/main.go`

**Produces:** `admin.New(store cache.Store, reg *prometheus.Registry) http.Handler` serving `/healthz`, `/readyz`, `/metrics`.

- [ ] Tests: `/healthz` 200; `/readyz` 503 when `Ping` fails, 200 otherwise; `/metrics` contains `rrgp_requests_total`.
- [ ] main: flags `--config`, `--version`; `RRGP_CONFIG`; logger from config; start both servers; SIGTERM drains up to requestDeadline; log effective (redacted) config and warnings.
- [ ] Smoke: run the binary against the real public instance as the "local" URL and `curl /author/67839`. Commit `feat: add admin server and main entrypoint`.

### Task 5: Container image

**Files:** `Dockerfile`, `.dockerignore`

- [ ] Multi-stage, `FROM --platform=$BUILDPLATFORM golang` builder, cross-compile from `TARGETOS/TARGETARCH/TARGETVARIANT`, ldflags for version; runtime `gcr.io/distroless/static-debian12:nonroot`, `EXPOSE 8788 9090`, `VOLUME`-free, entrypoint the binary.
- [ ] `docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 .` succeeds; run amd64 image with `RRGP_LOCAL__URLS`. Commit `build: add multi-arch Dockerfile`.

### Task 6: Helm chart

**Files:** `charts/rreading-glasses-proxy/{Chart.yaml,values.yaml,values.schema.json,README.md,.helmignore}`, `templates/{_helpers.tpl,configmap.yaml,deployment.yaml,service.yaml,pvc.yaml,servicemonitor.yaml,NOTES.txt}`

- [ ] Behaviour per spec: `config` rendered into ConfigMap; fail on empty `config.local.urls`; fail on `replicaCount>1` with sqlite; NOTES warning for memory with >1 replicas; PVC + `Recreate` when sqlite and `persistence.enabled`; redis `existingSecret` → `RRGP_CACHE__REDIS__PASSWORD`; checksum annotation; probes on admin port; Artifact Hub annotations.
- [ ] Verify: `helm lint`, `helm template` for each cache type piped to `kubeconform -strict`, expected failures for invalid combos. Commit `feat(chart): add helm chart`.

### Task 7: CI, releases, repo hygiene

**Files:** `.github/workflows/{ci.yml,pr-title.yml,release-please.yml}`, `release-please-config.json`, `.release-please-manifest.json`, `.golangci.yml`, `renovate.json`, `artifacthub-repo.yml`, `README.md`, `CHANGELOG.md` (left to release-please)

- [ ] ci.yml: go vet, golangci-lint, `go test -race` with a redis service, helm lint + kubeconform, buildx multi-arch build (push `edge` and `sha-<short>` on main).
- [ ] release-please.yml: release-please action (simple type, version 0.1.0 initial, extra-files bump `Chart.yaml` version/appVersion); when a release is created, in the same workflow: build/push image tags `X.Y.Z`, `X.Y`, `X`, `latest` to GHCR; `helm package` + `helm push oci://ghcr.io/johnbuluba/charts`; `oras push` `artifacthub-repo.yml` as `artifacthub.io` metadata tag.
- [ ] README: what it is, quick start (docker run, helm install), config reference table, env examples, metrics, cache backends, behaviour rules.
- [ ] Verify: `golangci-lint run`, workflow YAML parses (`actionlint` if available). Commit `ci: add build, test and release workflows` and `docs: write readme`.
