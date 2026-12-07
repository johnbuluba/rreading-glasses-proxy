# rreading-glasses-proxy: design

Date: 2026-12-07. Status: draft for maintainer approval.

## Intent

[rreading-glasses](https://github.com/blampe/rreading-glasses) is a metadata server for
Readarr/Bookshelf. Self-hosted instances with the Hardcover backend use a personal
Hardcover API token, which is limited to 1000 requests per day on the free tier. When the
quota runs out, rreading-glasses does not return the 429: each uncached lookup waits on its
internal 60 s deadline and then fails with HTTP 500. Bookshelf's author refreshes, searches
and imports then fail until the quota resets.

`rreading-glasses-proxy` is a small reverse proxy between Bookshelf and rreading-glasses. It
sends each request to the user's own instance(s) first and, when they fail, answers from a
cache of earlier fallback answers or from a public rreading-glasses instance
(default `https://hardcover.bookinfo.pro`, which serves the same software with the same
Hardcover IDs, so responses are interchangeable). Over-quota days degrade to "answered by
the public instance" instead of "lookups fail".

It is an open-source project on GitHub, usable by any rreading-glasses user. It is
distributed as a multi-arch container image and a Helm chart listed on Artifact Hub.

## Goals

- Transparent to Bookshelf: same paths, queries, status codes, redirects and bodies.
- Local first, always. The public instance is only a fallback.
- Fallback on failure (configurable statuses, default 429/500/502/503/504) or timeout; never
  on 404 or other 4xx.
- A bounded total latency per request (one overall deadline).
- Optional cache of public fallback answers: off, memory, SQLite (pure Go, no cgo) or Redis.
- Config file plus environment overrides, good structured logs, Prometheus metrics.
- Behave politely towards the public instance: honest User-Agent, concurrency limit, no
  client IPs forwarded.
- Conventional Commits and semantic versioning from the first commit.

## Non-goals (v1)

- Smart routing across several local instances, e.g. assigning authors to instances to
  spread quota across tokens. v1 has an ordered list of local instances (failover only); the
  config shape must allow adding routing later without a breaking change.
- Caching or stale-serving of *local* responses (stale-on-error). Only public answers are
  cached.
- Writing public answers back into the local rreading-glasses cache.
- Ingress/HTTPRoute, authentication or TLS termination. The proxy is a cluster-internal
  service. Users who need more add it themselves.
- A Postgres cache backend. The store interface allows adding it later.

## Anti-goals (failure even if it "works")

- Falling back on 404: it would hide real not-founds and send needless traffic to the public
  instance.
- Hammering the public instance (a free community service): unbounded concurrency, retries,
  or browser-imitating User-Agents.
- Holding a Bookshelf request longer than the configured deadline (default 60 s).
- Leaking client details (X-Forwarded-For, client IPs) to the public instance.
- Changing response bodies.

## Facts this design rests on (checked 2026-12-07)

Upstream source (`blampe/rreading-glasses` @ a2939b6, `internal/handler.go`, `controller.go`):

- Routes: `GET /author/{id}` (optionally `?edition=N`), `/work/{id}`, `/series/{id}`,
  `/book/{id}`, `/book/isbn/{isbn}`, `/book/asin/{asin}`, `/book/bulk`, `/search?q=`,
  `/recommended`, `/author/changed`. Upstream also serves `/`, `/swagger.json`,
  `/debug/pprof/*`, `/debug/metrics` and `/reconfigure`.
- `/book/*` lookups always answer with a **303 redirect** to `/work/{id}` or
  `/author/{id}?edition={id}`, using relative `Location` paths.
- `/book/bulk` is called with **POST** and answered with a 303 to `GET /book/bulk?id=…`.
- `DELETE` on `/author/{id}`, `/work/{id}`, `/series/{id}`, `/search` and `/recommended`
  expires upstream cache entries. Upstream supports it; whether Bookshelf itself sends it
  has not been verified.
- Errors are 500 unless the error carries a status (404 for not found, 400 for bad request).
  `GET /author/*` has a throttle (2 concurrent, backlog 100, 1 min) that answers **429 with
  `Retry-After`**.
- When a cached author has expired, upstream re-fetches it synchronously and returns the
  pre-refresh copy while refreshing works in the background, with a fresh TTL of about
  7 days. A *first* fetch can therefore be a partial author (no works yet) with a 7-day
  `s-maxage`. If the synchronous fetch fails, upstream returns the error rather than its
  stale copy.
- Cache headers: `Cache-Control: public, s-maxage=<seconds>`; `/search` and `/recommended`
  set them too late, so they carry none.

Public instance (`hardcover.bookinfo.pro`, behind Cloudflare):

- `/author/67839`: 226 KB raw, 18 KB gzip, 200 in under 0.1 s (Cloudflare hit).
- Responses arrive `Content-Encoding: gzip` when asked, with
  `Cache-Control: public, s-maxage=…, no-store` (Cloudflare adds `no-store`).
- 404s carry `Cache-Control: no-store`.
- `/search?q=` returned Cloudflare 524 after ~125 s in two tests.
- A descriptive User-Agent (`rreading-glasses-proxy/0.1.0 (+https://github.com/…)`) and
  Go's default are accepted (200); `Python-urllib` is refused (403).

## Approaches considered

1. **nginx with `error_page` fallback** (ConfigMap only). Smallest, but no cache of public
   answers, no failover cooldown, awkward per-upstream deadlines, no metrics and nothing to
   publish as a reusable project. Rejected in favour of code.
2. **Go service using `net/http` + `httputil`-style proxying** with a small cache interface.
   **Chosen.** Full control over fallback rules, deadlines, caching and observability; one
   static binary; easy multi-arch builds.
3. **An off-the-shelf HTTP cache (Souin, `gregjones/httpcache`)**. These implement
   RFC 9111 semantics (cache everything per headers). We want "cache only fallback answers,
   ignore Cloudflare's `no-store`", which fights their model; `httpcache` is unmaintained.
   Rejected.

Cache libraries considered: `eko/gocache` (maintained, TTL support, memory and Redis
stores, no SQLite) is used for the memory and Redis backends; `philippgille/gokv` was
rejected because it has no per-entry expiry.

## Design

### Request handling

Per request, one overall deadline (`requestDeadline`, default 60 s) starts.

**GET and HEAD:**

1. For each local instance in order (skipping any in cooldown, see below):
   - Send the request with the per-attempt timeout `local.timeout` (default 25 s), capped by
     the remaining overall deadline. The timeout covers time to response headers.
     (rreading-glasses only writes headers once the body is ready.) Body streaming after
     that is bounded only by the overall deadline.
   - If the status is **not** in `fallbackOn` (default 429, 500, 502, 503, 504), stream the
     response to the client unchanged. `X-Metadata-Source: local`. Done.
   - Otherwise (fallback status, timeout, connection error), record the failure and try the
     next local instance.
2. If the cache is enabled and holds a fresh entry for the key, serve it.
   `X-Metadata-Source: cache`. Done.
3. If the public fallback is enabled, send the request there (concurrency-limited, see
   below, timeout `public.timeout` default 30 s, capped by the remaining deadline).
   - 200 or a redirect (301, 302, 303, 307, 308): serve it,
     `X-Metadata-Source: public`, and store it in the cache (rules below).
   - 404 and other 4xx: pass it through (`public`), not cached. The local instances were
     unavailable, so the public answer is the best information we have.
   - Fallback status, timeout or error: go to 4.
4. Everything failed. Return the most informative error, in this order: the last local
   HTTP error response (status and body), the public HTTP error response, or
   `504 Gateway Timeout` if nothing answered. `X-Metadata-Source: none`.

HEAD is handled like GET and served from GET cache entries (headers only). A HEAD that
reaches the public instance is sent as HEAD and its answer is not cached.

With several local instances the overall deadline can run out before the public attempt;
the README tells users to lower `local.timeout` so that
`len(local.urls) × local.timeout + public.timeout ≤ requestDeadline`, and start-up logs a
warning when the config breaks that rule.

**All other methods (POST, DELETE, …):** forwarded to the first local instance that is not
in cooldown (the first one if all are), with no fallback and no caching. `POST /book/bulk`
works because its 303 makes the client come back with a GET.

**Redirects:** `Location` headers are passed through. Absolute `Location` URLs that point
at an upstream's own origin are rewritten to relative paths so the client stays on the
proxy. The proxy never follows redirects itself.

**Cooldown (failover circuit):** after `local.cooldown.failures` consecutive failures
(default 3) of a local instance, skip it for `local.cooldown.duration` (default 60 s). After
that one request probes it again; success closes the circuit, failure starts a new
cooldown. Over quota, this keeps every uncached request from waiting the full local timeout.
`failures: 0` disables cooldown.

**Public concurrency limit:** at most `public.maxConcurrent` (default 4) in-flight requests
to the public instance; waiting requests block until a slot frees or their deadline ends.

**Headers:**
- To local instances: the client's headers minus hop-by-hop headers; `X-Forwarded-For`
  and `X-Forwarded-Proto` added.
- To the public instance: only `Accept`, `Accept-Encoding: gzip` and the configured
  `User-Agent`. Default UA: `rreading-glasses-proxy/<version>
  (+https://github.com/johnbuluba/rreading-glasses-proxy)`. No forwarded-for headers, no
  cookies. TLS with SNI and `Host` set from the public URL.
- To the client: upstream headers minus hop-by-hop headers, plus `X-Metadata-Source`.
- Bodies pass through byte for byte, including `Content-Encoding`.

### Cache

Stores only answers from the public instance (200 and redirects), never local ones.

- **Key:** method family (GET/HEAD share one key) + path + query with parameters sorted.
  Stored under a versioned prefix (`v1:`) so the format can change later.
- **Entry:** status, a whitelist of headers (`Content-Type`, `Content-Encoding`,
  `Location`, `Vary`), body, and stored-at time. Serialised with a small versioned binary
  or JSON envelope.
- **Body:** stored as received, i.e. gzip-compressed, since we always ask the public
  instance for gzip. A client that does not accept gzip gets it decompressed on the fly.
- **TTL:** `min(s-maxage from the response, cache.maxTTL)`, using `cache.maxTTL` when
  there is no `s-maxage`. `no-store` is ignored on purpose (it comes from the CDN, and these
  are fallback copies). Default `maxTTL` is **6 h**, because a first-fetch author from
  upstream can be partial while still advertising a 7-day TTL. Users can raise it.
- **Size:** responses larger than `cache.maxEntryBytes` (default 8 MiB, compressed) are
  served but not cached.
- **Errors:** cache failures are logged and counted, never fatal to a request.

Backends, behind an internal interface:

```go
type Store interface {
    Get(ctx context.Context, key string) (*Entry, bool, error)
    Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error
    Ping(ctx context.Context) error
    Close() error
}
```

| `cache.type` | Implementation | Notes |
|---|---|---|
| `none` (default) | no-op | |
| `memory` | `eko/gocache` + ristretto store | bounded by `cache.memory.maxBytes` (default 128 MiB) using entry size as cost; lost on restart |
| `sqlite` | own store on `modernc.org/sqlite` (no cgo) | file at `cache.sqlite.path`; WAL mode; table `(key PK, expires_at, entry BLOB)` with an index on `expires_at`; expired rows deleted at start-up and every `cache.sqlite.cleanupInterval` (default 10 m); single process only |
| `redis` | `eko/gocache` + go-redis store | `addr`, `db`, `username`, `password`, `tls`, `keyPrefix` (default `rrgp:`); native TTL; works with Valkey, Dragonfly, KeyDB; the only backend for several replicas |

If `gocache` turns out to add nothing over calling ristretto and go-redis directly behind
this interface, the builder may drop it. That is an internal detail.

### Configuration

Loaded with `koanf`, in this order (later wins): built-in defaults, YAML file
(`--config` flag or `RRGP_CONFIG`, optional), environment variables. Env keys use the
`RRGP_` prefix and `__` between levels, e.g. `RRGP_CACHE__TYPE=sqlite`,
`RRGP_LOCAL__TIMEOUT=20s`. Lists in env are comma-separated
(`RRGP_LOCAL__URLS=http://a:8788,http://b:8788`). The config is validated at start-up
(URLs parse, durations positive, cache settings complete); invalid config exits non-zero
with a clear message. The effective config is logged at start-up with secrets redacted.

```yaml
listen: ":8788"
adminListen: ":9090"
requestDeadline: 60s
fallbackOn: [429, 500, 502, 503, 504]

local:
  urls: ["http://rreading-glasses:8788"]   # ordered; tried in turn
  timeout: 25s
  cooldown:
    failures: 3
    duration: 60s

public:
  enabled: true
  url: https://hardcover.bookinfo.pro
  timeout: 30s
  maxConcurrent: 4
  userAgent: ""            # empty = built-in default with version and project URL

cache:
  type: none               # none | memory | sqlite | redis
  maxTTL: 6h
  maxEntryBytes: 8MiB
  memory:
    maxBytes: 128MiB
  sqlite:
    path: /data/cache.db
    cleanupInterval: 10m
  redis:
    addr: redis:6379
    db: 0
    username: ""
    password: ""           # prefer RRGP_CACHE__REDIS__PASSWORD from a Secret
    tls: false
    keyPrefix: "rrgp:"

log:
  level: info              # debug | info | warn | error
  format: json             # json | text
```

`local.urls` is a list of strings in v1. A later routing feature can add a sibling key
(e.g. `local.routing`) without breaking this shape.

The image's default config makes `local.urls` required (no useful default outside a
cluster): start-up fails with a clear message if it is empty.

### Logging and metrics

- `log/slog`, JSON by default, text optional; level configurable.
- One access-log line per request at info: `method`, `path`, `query`, `status`, `source`
  (`local|cache|public|none`), `upstream` (URL host that answered), `attempts` (list of
  `{upstream, outcome, status, durationMs}`), `durationMs`, `bytes`, `cache`
  (`hit|miss|stored|skipped|error|off`), `requestId` (from `X-Request-Id` or generated,
  also sent to local instances).
- Debug lines for each upstream attempt and cooldown state changes; warn when a local
  instance enters cooldown or the cache backend errors.
- Admin server on `adminListen` (separate port, so nothing collides with upstream routes):
  `/healthz` (process alive), `/readyz` (config loaded and cache backend `Ping` OK; does
  **not** depend on upstreams, so a dead rreading-glasses does not take the proxy out of
  its Service), `/metrics` (Prometheus):
  - `rrgp_requests_total{method,source,code}`
  - `rrgp_request_duration_seconds{source}` (histogram)
  - `rrgp_upstream_attempts_total{upstream,outcome}`
    (`ok|fallback_status|timeout|error|skipped_cooldown`)
  - `rrgp_upstream_cooldown{upstream}` (gauge 0/1)
  - `rrgp_cache_operations_total{op,result}`
  - `rrgp_public_inflight` (gauge)
  - Go runtime and process collectors.
- Graceful shutdown on SIGTERM: stop accepting, drain in-flight requests up to the request
  deadline, close the cache.
- `--version` prints version, commit and build date (set through ldflags).

### Repository layout

```
cmd/rreading-glasses-proxy/   main: flags, config, wiring, servers, shutdown
internal/config/              koanf loading, defaults, validation
internal/proxy/               handler, upstream attempts, cooldown, header rules
internal/cache/               Store interface, Entry codec, key normalisation
internal/cache/memory|sqlite|redis/
internal/admin/               health, readiness, metrics
internal/version/
charts/rreading-glasses-proxy/
.github/workflows/
Dockerfile
config.example.yaml
README.md, CHANGELOG.md (release-please), LICENSE
```

Module path: `github.com/johnbuluba/rreading-glasses-proxy`. Go version: current stable.

### Container image

- Multi-stage Dockerfile; the build stage runs on `$BUILDPLATFORM` and cross-compiles with
  `GOOS/GOARCH/GOARM` from `TARGETPLATFORM` and `CGO_ENABLED=0`, so no QEMU emulation is
  needed.
- Runtime base: `gcr.io/distroless/static:nonroot`. Runs as non-root, works with a
  read-only root filesystem; `/data` is the conventional SQLite volume.
- Platforms: `linux/amd64`, `linux/arm64`, `linux/arm/v7` (Raspberry Pi 32-bit; cheap since
  everything is pure Go).
- Published to `ghcr.io/johnbuluba/rreading-glasses-proxy` with tags `X.Y.Z`, `X.Y`, `X`,
  `latest` on releases, and `edge` + `sha-<short>` on pushes to `main`. OCI labels and
  provenance/SBOM attestations from buildx.

### Helm chart

`charts/rreading-glasses-proxy`:

- Deployment, Service (ClusterIP, port 8788 and a metrics port), ConfigMap rendered from
  `values.config` (same schema as the YAML above), optional PVC for SQLite, optional
  ServiceMonitor.
- `values.config.local.urls` must be set; the chart fails rendering with a clear message if
  it is empty.
- Secrets: `cache.redis.existingSecret` / `existingSecretKey` mapped to
  `RRGP_CACHE__REDIS__PASSWORD`; `extraEnv` / `extraEnvFrom` for anything else.
- `persistence.enabled/size/storageClass/existingClaim`, mounted at `/data`; used when
  `config.cache.type=sqlite`.
- `replicaCount > 1` with `sqlite` fails rendering; with `memory` it renders but NOTES.txt
  warns that each replica has its own cache. Deployment strategy is `Recreate` when a PVC
  is mounted.
- Defaults: 1 replica, requests 10m CPU / 32Mi, memory limit 256Mi (room for the memory
  cache), non-root, read-only root filesystem, liveness `/healthz`, readiness `/readyz`,
  checksum annotation on the ConfigMap so config changes roll the pod.
- No Ingress, HTTPRoute, PDB or NetworkPolicy templates (non-goals).
- `values.schema.json` for validation; `README.md` generated with helm-docs.
- Artifact Hub annotations in `Chart.yaml` (`artifacthub.io/license`, links, images,
  changes).

### CI and releases (GitHub Actions)

- `ci.yml` on pull requests and pushes to `main`: `go vet`, `golangci-lint`,
  `go test -race ./...`, the Redis store tests against a `redis` service container (tests
  skip when `RRGP_TEST_REDIS_ADDR` is unset, so they also run locally without Redis),
  `helm lint`, chart rendering checked with `kubeconform`, and a multi-arch image build
  without push.
- `pr-title.yml`: Conventional Commits check on PR titles (squash merges make the title the
  commit message).
- `release-please.yml` on `main`: one release-please component for app and chart, starting
  at `0.1.0`. A release PR bumps `CHANGELOG.md`, `Chart.yaml` `version` and `appVersion`
  together; merging it tags `vX.Y.Z` and creates the GitHub release.
- `release.yml` on the release: build and push the multi-arch image to GHCR, package the
  chart and push it as OCI to `ghcr.io/johnbuluba/charts/rreading-glasses-proxy`, push
  `artifacthub-repo.yml` as the Artifact Hub metadata artifact for that OCI repo.
- Dependency updates: Renovate config (`renovate.json`) for Go modules, GitHub Actions and
  the Dockerfile base images.

Registering the OCI chart repository on Artifact Hub is a one-time manual step on the
maintainer's account (needs the repository ID for `artifacthub-repo.yml`).

### Testing

- Proxy behaviour with `httptest` fake upstreams: each fallback status, 404/400 pass-through,
  timeouts at the per-attempt and overall deadlines, connection refused, several local
  instances in order, cooldown open/half-open/close, POST/DELETE local-only, redirects and
  `Location` rewriting, HEAD, gzip pass-through and decompression for non-gzip clients,
  public concurrency limit, no forwarded-for headers sent to public, all-failed error
  selection.
- One shared store test suite run against memory, SQLite (temp dir) and Redis (when
  available): get/set, TTL expiry, overwrite, large entries, key normalisation.
- Config tests: defaults, file + env precedence, `__` nesting, comma lists, validation
  errors.
- Chart: lint, render with each cache type, render failures for invalid combinations.

## Left to the builder

- Exact Go package boundaries inside `internal/`, entry serialisation format, metric
  bucket boundaries.
- Whether `gocache` stays (see Cache).
- golangci-lint rule set (start from a common preset).

## Licence

GPL-3.0-or-later, the same licence family as upstream rreading-glasses. Applies to the
code and the Helm chart.
