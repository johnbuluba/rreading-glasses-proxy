# Design

This document explains how rreading-glasses-proxy works and why it is built the way it is.
The [README](../README.md) covers installation and the configuration reference.

## Problem

[rreading-glasses](https://github.com/blampe/rreading-glasses) is a metadata server for
Bookshelf and Readarr. A self-hosted instance with the Hardcover backend uses a personal
Hardcover API token, limited to 1000 requests a day on the free tier. When the quota runs
out, rreading-glasses does not pass the 429 on: each uncached lookup waits for its internal
60 s deadline and then fails with HTTP 500. Author refreshes, searches and imports fail
until the quota resets.

Public instances such as `https://hardcover.bookinfo.pro` run the same software with the
same Hardcover IDs, so their answers are usually interchangeable with a self-hosted
instance's. The proxy uses one as a fallback. They are not always identical: a public
instance can return a merged author under a different ID, which the proxy refuses to pass on
(see the ID check below).

## Goals

- Transparent to clients: same paths, queries, status codes, redirects and bodies.
- Local instances first, always; the public instance is only a fallback.
- Fall back on failure (429/500/502/503/504 by default) or timeout, never on 404 or other
  client errors.
- A bounded total time per request.
- Optional cache of public answers.
- Be polite to the public instance, which is a free community service.
- Configuration from a file and environment variables, structured logs, Prometheus metrics.

### Non-goals

- Smart routing across local instances (e.g. assigning authors to instances to spread
  quota across tokens). Local instances are an ordered failover list; the config shape
  leaves room for a routing option later.
- Caching local responses or serving stale local data.
- Writing public answers back into the local rreading-glasses cache.
- TLS termination, authentication, Ingress. The proxy is an internal service.

### Things that would make it fail even if it "works"

- Falling back on 404: it hides real not-founds and sends needless traffic to the public
  instance.
- Unbounded load on the public instance, or impersonating a browser.
- Keeping a client waiting longer than the request deadline.
- Forwarding client details (IPs, cookies, API keys) to the public instance.
- Changing response bodies.

## Upstream behaviour the design relies on

From the rreading-glasses source (`internal/handler.go`, `internal/controller.go`):

- Routes: `GET /author/{id}` (optionally `?edition=N`), `/work/{id}`, `/series/{id}`,
  `/book/{id}`, `/book/isbn/{isbn}`, `/book/asin/{asin}`, `/book/bulk`, `/search?q=`,
  `/recommended`, `/author/changed`. Upstream also serves `/`, `/swagger.json`,
  `/debug/*` and `/reconfigure`, which is why the proxy's own endpoints live on a separate
  port.
- `/book/*` lookups answer with a 303 redirect to `/work/{id}` or
  `/author/{id}?edition={id}`, using relative `Location` paths.
- `/book/bulk` is called with POST and answered with a 303 to `GET /book/bulk?id=…`.
- `DELETE` on several routes expires upstream cache entries.
- Errors are 500 unless they carry a status (404, 400). `GET /author/*` is throttled and
  can answer 429 with `Retry-After`.
- A first fetch of an author can return a partial author (works are filled in by a
  background refresh) while advertising a cache lifetime of about 7 days. This is why the
  proxy caps cache lifetimes (see Cache).
- Responses carry `Cache-Control: public, s-maxage=<seconds>`. The public instance sits
  behind Cloudflare, which also adds `no-store` and serves gzip when asked.

## Request handling

`internal/proxy`. Each client request gets one overall deadline (`requestDeadline`,
default 60 s).

### GET and HEAD

1. **Local instances, in order.** Instances in cooldown are skipped. Each attempt has a
   timeout (`local.timeout`, default 25 s) on the time to response headers, capped by the
   remaining deadline. rreading-glasses writes headers only when the body is ready, so this
   bounds the slow over-quota case. After headers arrive, only the overall deadline limits
   the body, so large authors are streamed and not cut off.
   - Status not in `fallbackOn`: stream it to the client unchanged
     (`X-Metadata-Source: local`). This includes 404, other 4xx and redirects.
   - Status in `fallbackOn`, timeout or connection error: keep the answer (up to 64 KiB)
     and try the next instance.
2. **Cache** (if enabled): a fresh entry for the request is served
   (`X-Metadata-Source: cache`).
3. **Public instance** (if enabled), limited to `public.maxConcurrent` requests in
   flight, with timeout `public.timeout`.
   - 200 or a redirect: served (`public`) and stored in the cache.
   - **ID check:** a 200 for `/author/{id}`, `/work/{id}` or `/series/{id}` must carry the
     requested ID as its top-level `ForeignId`. Public instances can answer with a merged,
     canonical record under another ID (seen for authors); Bookshelf/Readarr then treats it
     as a different author, relinks it and orphans its books. Such answers are neither served
     nor cached (attempt outcome `id_mismatch`); the client gets the local error and skips
     that refresh. `/book/…` lookups redirect to these paths and are checked on that hop.
   - 404 and other 4xx: passed through, not cached. The local instances could not answer,
     so this is the best information available.
   - 5xx, a `fallbackOn` status, timeout or error: go to 4.
4. **Everything failed:** the last local error answer (status, body, `Retry-After`), else
   the public error answer, else `504`. `X-Metadata-Source: none`.

If the client disconnects, no fallback is started and the attempt counts neither as a
success nor as a failure of the upstream.

HEAD follows the same path and can be served from a GET cache entry. A HEAD that reaches
the public instance is sent as HEAD and not cached.

### Author refreshes

`GET /author/{id}` without `?edition=` is an author refresh: Bookshelf/Readarr replaces its
view of the author, its works and series with the answer. By default
(`public.authorRefresh: false`) such requests are never answered from the public instance
or the cache, only by local instances; if they all fail, the client gets the local error and
retries on its next scheduled refresh (attempt outcome `skipped_author_refresh`). Even with
a matching ID, another instance's author can list different works, which would add or drop
books. `/author/{id}?edition=N` is a book lookup (the target of `/book/{id}` redirects) and
still falls back, with the ID check.

### Other methods

POST, DELETE and the rest go to the first local instance not in cooldown, with no
fallback and no caching. `POST /book/bulk` still works because its 303 makes the client
come back with a GET.

### Cooldown

A per-instance circuit breaker. After `local.cooldown.failures` consecutive failures
(default 3) the instance is skipped for `local.cooldown.duration` (default 60 s); then one
request probes it. Success closes the circuit, failure re-opens it. Without this, every
request on an over-quota day would wait the full local timeout before falling back.

### Headers

- **To local instances:** the client's headers minus hop-by-hop headers, plus
  `X-Forwarded-For`, `X-Forwarded-Proto`, `X-Forwarded-Host` and `X-Request-Id`.
- **To the public instance:** only `Accept`, `Accept-Encoding: gzip` and the
  `User-Agent` (default `rreading-glasses-proxy/<version> (+project URL)`).
- **To the client:** upstream headers minus hop-by-hop headers, plus `X-Metadata-Source`.
  An absolute `Location` pointing at an upstream's own origin is rewritten to a relative
  path, so clients stay on the proxy. The proxy never follows redirects.
- **Bodies** pass through byte for byte. Public answers arrive gzipped; they are
  decompressed only for clients that do not accept gzip.

## Cache

`internal/cache`. Only public answers (200 and redirects to GET requests) are cached.

- **Key:** `v1:` + path + query with parameters sorted by name. GET and HEAD share keys.
- **Entry:** status, a few headers (`Content-Type`, `Content-Encoding`, `Location`,
  `Vary`), the body as received (gzip) and the time stored. It is serialised as one format
  byte, a length-prefixed JSON header block, then the raw body.
- **Lifetime:** `min(s-maxage, cache.maxTTL)`, or `maxTTL` without `s-maxage`. The
  CDN's `no-store` is ignored on purpose. `maxTTL` defaults to 6 h because a freshly
  fetched author may be partial while advertising a 7-day lifetime.
- **Size:** answers larger than `cache.maxEntryBytes` (default 8 MiB) are streamed to the
  client and not cached.
- **Errors:** cache failures are logged and counted, never fatal to a request.

Backends implement one small interface:

```go
type Store interface {
    Get(ctx context.Context, key string) (*Entry, bool, error)
    Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error
    Ping(ctx context.Context) error
    Close() error
}
```

| Type | Implementation | Notes |
|---|---|---|
| `none` | no-op | default |
| `memory` | `eko/gocache` + ristretto | bounded by total entry size; lost on restart; one cache per replica |
| `sqlite` | `modernc.org/sqlite` (pure Go, no cgo) | WAL mode; expired rows deleted on start-up and every `cleanupInterval`; one process per file |
| `redis` | `eko/gocache` + go-redis | native TTL; works with Valkey, Dragonfly, KeyDB; the only backend shared by several replicas |

`philippgille/gokv` was considered and rejected because it has no per-entry expiry.

## Configuration

`internal/config`. Sources, later winning: built-in defaults, an optional YAML file
(`--config` or `RRGP_CONFIG`), then `RRGP_*` environment variables (`__` between levels,
commas between list items). Keys are matched case-insensitively, so `maxTTL` in the file
and `RRGP_CACHE__MAXTTL` address the same setting.

- Unknown keys in the file are an error.
- Unknown `RRGP_*` variables only produce a start-up warning, because Kubernetes injects
  `<SERVICE>_PORT`-style variables that can share the prefix. The chart also disables
  service links.
- `Validate()` reports every problem at once. `Warnings()` flags a timeout budget larger
  than the deadline (`instances × local.timeout + public.timeout > requestDeadline`) and
  a cache enabled with the public fallback disabled.
- `--check-config` loads, validates and exits. CI uses it on the configs the chart renders.

## Observability

- `log/slog`, JSON or text. One access-log line per request: method, path, query,
  status, source, answering upstream, the list of attempts (upstream, outcome, status,
  duration), duration, bytes, cache result (`hit`, `miss`, `stored`, `skipped`, `error`,
  `off`) and request ID.
- Admin server on its own port: `/healthz`, `/readyz` (cache backend only, so a dead
  rreading-glasses does not take the proxy out of service) and `/metrics`. Metrics:
  `rrgp_requests_total`, `rrgp_request_duration_seconds`,
  `rrgp_upstream_attempts_total`, `rrgp_upstream_cooldown`,
  `rrgp_cache_operations_total`, `rrgp_public_inflight`, plus Go and process collectors.
- SIGTERM stops accepting requests and drains in-flight ones for up to `requestDeadline`.

## Code layout

```
cmd/rreading-glasses-proxy/  flags, wiring, servers, shutdown
internal/config/             loading, defaults, validation, byte sizes
internal/proxy/              handler, upstream attempts, cooldown, metrics
internal/cache/              Store interface, entry codec, memory/sqlite/redis stores
internal/admin/              health, readiness, metrics endpoints
internal/version/            build information (set with -ldflags)
charts/rreading-glasses-proxy/
```

## Testing

- **Proxy:** `httptest` fake upstreams cover:
  - every fallback status, 4xx passthrough, and both kinds of timeout;
  - instance order, cooldown open/probe/recover, and client cancellation;
  - local-only writes, redirects and `Location` rewriting, HEAD;
  - gzip passthrough and decompression, header filtering towards the public instance;
  - the public concurrency limit, oversized answers, error selection, metrics and the access log.
- **Stores:** one shared suite runs against memory, SQLite and, when
  `RRGP_TEST_REDIS_ADDR` is set, Redis.
- **Config:** defaults, precedence, env syntax, validation and unknown keys. The shipped
  `config.example.yaml` must load and match the defaults.
- **Chart:** CI lints and renders each `ci/*-values.yaml`, validates the manifests with
  kubeconform, checks the rendered config with `--check-config`, and makes sure invalid
  combinations fail to render.

## Build and release

- **Image:** a multi-stage Dockerfile that cross-compiles on the build platform
  (`CGO_ENABLED=0`), so no emulation is needed. It targets `linux/amd64`, `linux/arm64`
  and `linux/arm/v7`. The runtime image is distroless and non-root, with a `/data`
  directory owned by the runtime user for the SQLite cache.
- **Chart:** Deployment, Service, ConfigMap (from `values.config`), optional PVC and
  ServiceMonitor, plus a values schema and Artifact Hub annotations. Rendering fails
  without `config.local.urls`, or with the sqlite cache and more than one replica.
- **CI** (`.github/workflows/ci.yml`): vet, golangci-lint, race tests with a Redis
  service, chart checks, and the multi-arch image build, published as `edge` and
  `sha-<short>` from `main`.
- **Releases:** Conventional Commits (PR titles are checked) feed release-please, which
  keeps one version for the app and the chart. A release publishes:
  - the image tagged `X.Y.Z`, `X.Y` and `latest` (plus `X` from 1.0), with provenance and an
    SBOM, signed with cosign (keyless) and attested with GitHub build provenance;
  - the chart at `oci://ghcr.io/johnbuluba/charts`, signed with cosign;
  - the Artifact Hub repository metadata.
- **Dependencies:** Renovate keeps Go modules, actions and base images up to date.

## Approaches considered

1. **nginx with `error_page` fallback.** The smallest option, but no cache of public answers,
   no cooldown, awkward per-attempt deadlines, no metrics, and nothing reusable to
   publish. Rejected.
2. **A Go service** with full control over fallback rules, deadlines, caching and
   observability. **Chosen.**
3. **An off-the-shelf HTTP cache (Souin, `gregjones/httpcache`).** These implement
   standard HTTP caching. "Cache only fallback answers and ignore the CDN's `no-store`"
   fights their model, and `httpcache` is unmaintained. Rejected.
