<p align="center"><img src="docs/assets/banner.png" alt="rreading-glasses-proxy" width="640"></p>

# rreading-glasses-proxy

A small reverse proxy for [rreading-glasses](https://github.com/blampe/rreading-glasses)
metadata servers, the metadata backend for Bookshelf and Readarr.

Self-hosted rreading-glasses with the Hardcover backend uses your own Hardcover API token,
which the free tier limits to 1000 requests a day. Once that runs out, lookups wait about a
minute and fail with HTTP 500 until the quota resets. Put this proxy between Bookshelf and
your instance: it asks your instance first and, when that fails or is too slow, repeats the
request against a public rreading-glasses instance (by default
`https://hardcover.bookinfo.pro`, which runs the same software with the same IDs). It can
also cache the public answers.

```
Bookshelf ──► rreading-glasses-proxy ──► your rreading-glasses (1..n, in order)
                       │
                       ├─(all failed)──► cache of earlier public answers (optional)
                       └─(cache miss)──► public rreading-glasses instance
```

## Features

- **Local first, always.** The public instance and the cache are only used when your
  instances fail.
- Falls back on `429`, `500`, `502`, `503`, `504` (configurable) or a timeout. Never on
  `404` or other client errors.
- One overall deadline per request (60 s by default), so Bookshelf is never kept waiting
  longer.
- **Cooldown:** a local instance that keeps failing (e.g. over quota) is skipped for a
  minute, so requests go straight to the fallback instead of waiting for a timeout each time.
- **Optional cache** of public answers: in memory, SQLite (pure Go, no cgo) or
  Redis/Valkey/Dragonfly/KeyDB.
- Polite to the public instance: a concurrency limit, an honest `User-Agent`, and no client
  headers (cookies, API keys, `X-Forwarded-For`) forwarded.
- `X-Metadata-Source: local|cache|public|none` response header, structured access logs and
  Prometheus metrics.
- Config file plus `RRGP_*` environment overrides.
- Multi-arch images (`amd64`, `arm64`, `arm/v7`) and a Helm chart.

## Quick start

### Docker

```sh
docker run -d --name rreading-glasses-proxy -p 8788:8788 \
  -e RRGP_LOCAL__URLS=http://rreading-glasses:8788 \
  ghcr.io/johnbuluba/rreading-glasses-proxy:latest
```

With a persistent SQLite cache:

```sh
docker run -d --name rreading-glasses-proxy -p 8788:8788 \
  -e RRGP_LOCAL__URLS=http://rreading-glasses:8788 \
  -e RRGP_CACHE__TYPE=sqlite \
  -v rrgp-data:/data \
  ghcr.io/johnbuluba/rreading-glasses-proxy:latest
```

### Kubernetes (Helm)

```sh
helm install metadata-proxy oci://ghcr.io/johnbuluba/charts/rreading-glasses-proxy \
  --set 'config.local.urls={http://rreading-glasses:8788}'
```

See the [chart README](charts/rreading-glasses-proxy/README.md) for cache and persistence
options.

### Point Bookshelf at it

In Bookshelf (or Readarr with metadata-source support), set the metadata source to the
proxy, e.g. `http://rreading-glasses-proxy:8788`. In Bookshelf this is the
`metadataSource` field of `/api/v1/config/development`.

## Configuration

Settings are read in this order, later ones winning:

1. built-in defaults,
2. a YAML file (`--config path` or `RRGP_CONFIG=path`), optional,
3. environment variables: `RRGP_` + the key in upper case, `__` between levels, commas
   between list items. For example `RRGP_LOCAL__URLS=http://a:8788,http://b:8788`,
   `RRGP_CACHE__TYPE=sqlite`, `RRGP_CACHE__REDIS__PASSWORD=...`.

Unknown keys in the file are an error; unknown `RRGP_*` variables are logged as a warning
at start-up. `rreading-glasses-proxy --check-config` validates the configuration and exits.

| Key | Default | Meaning |
|---|---|---|
| `listen` | `:8788` | Proxy address. |
| `adminListen` | `:9090` | `/healthz`, `/readyz`, `/metrics`. |
| `requestDeadline` | `60s` | Hard limit per client request, all attempts included. |
| `fallbackOn` | `[429, 500, 502, 503, 504]` | Local statuses that trigger the fallback. |
| `local.urls` | *(required)* | Your rreading-glasses instance(s), tried in order. |
| `local.timeout` | `25s` | Time to response headers per attempt. |
| `local.cooldown.failures` | `3` | Consecutive failures before an instance is skipped (`0` = never). |
| `local.cooldown.duration` | `60s` | How long it is skipped before one request probes it again. |
| `public.enabled` | `true` | Use the public fallback. |
| `public.url` | `https://hardcover.bookinfo.pro` | Public rreading-glasses instance. |
| `public.timeout` | `30s` | Time to response headers. |
| `public.maxConcurrent` | `4` | Concurrent requests to the public instance. |
| `public.userAgent` | `rreading-glasses-proxy/<version> (+project URL)` | |
| `public.authorRefresh` | `false` | Also answer author refreshes (`GET /author/{id}`) from the public instance and the cache. Off by default: see below. |
| `cache.type` | `none` | `none`, `memory`, `sqlite` or `redis`. |
| `cache.maxTTL` | `6h` | Upper bound for the public answer's `s-maxage`. |
| `cache.maxEntryBytes` | `8MiB` | Larger answers are served but not cached. |
| `cache.memory.maxBytes` | `128MiB` | Memory cache size. |
| `cache.sqlite.path` | `/data/cache.db` | SQLite file (one process per file). |
| `cache.sqlite.cleanupInterval` | `10m` | How often expired rows are deleted. |
| `cache.redis.addr` | `redis:6379` | |
| `cache.redis.db`, `.username`, `.password`, `.tls` | `0`, `""`, `""`, `false` | |
| `cache.redis.keyPrefix` | `rrgp:` | |
| `log.level` | `info` | `debug`, `info`, `warn`, `error`. |
| `log.format` | `json` | `json` or `text`. |

A commented example is in [`config.example.yaml`](config.example.yaml).

With several local instances, keep
`number of instances × local.timeout + public.timeout` under `requestDeadline`; the proxy
warns at start-up otherwise.

## How requests are handled

**GET and HEAD**

1. Each local instance in order (skipping those in cooldown). An answer whose status is not
   in `fallbackOn` is returned as is, including `404`, redirects and large bodies (streamed).
2. If all failed: a fresh cache entry, if the cache is enabled.
3. Otherwise the public instance. `200` and redirects are returned and cached; `404` and
   other client errors are returned but not cached. A `200` for `/author/{id}`,
   `/work/{id}` or `/series/{id}` whose `ForeignId` is not the requested ID (the public
   instance merged it into another record) is refused, because Bookshelf would relink the
   author and orphan its books.
4. If everything failed: the last local error (status and body), else the public error,
   else `504`.

**Author refreshes** (`GET /author/{id}` without `?edition=`) are only answered by your
own instances unless `public.authorRefresh` is enabled. Another instance's view of an
author can differ (merged records, a different list of works), and Bookshelf would rewrite
your library to match it. A failed refresh is simply retried on the next run. Book lookups
(`/book/…`, which lead to `/author/{id}?edition=…`) and searches still fall back.

**Other methods** (`POST /book/bulk`, `DELETE` cache refreshes) go to the first local
instance only: no fallback, no cache.

### Cache

Only public answers are cached, never your instance's. Entries are stored as the public
instance sent them (gzip) and decompressed for clients that don't accept gzip. The
lifetime is the answer's `s-maxage`, capped at `cache.maxTTL`. The cap is low (6 h) by
default because a newly fetched author can come back without its works while still
carrying a lifetime of about a week.

| Backend | Survives restarts | Replicas | Needs |
|---|---|---|---|
| `memory` | no | each has its own | nothing |
| `sqlite` | yes | 1 | a volume at `/data` |
| `redis` | yes | any | Redis, Valkey, Dragonfly or KeyDB |

## Observability

Every request is logged once, for example:

```json
{"level":"INFO","msg":"request","method":"GET","path":"/author/67839","status":200,
 "source":"public","upstream":"hardcover.bookinfo.pro","durationMs":88,
 "attempts":[{"upstream":"rreading-glasses:8788","outcome":"fallback_status","status":500},
             {"upstream":"hardcover.bookinfo.pro","outcome":"ok","status":200}],
 "cache":"stored","requestId":"958d019036be169b"}
```

Metrics on `adminListen` at `/metrics`:

| Metric | Labels |
|---|---|
| `rrgp_requests_total` | `method`, `source`, `code` |
| `rrgp_request_duration_seconds` | `source` |
| `rrgp_upstream_attempts_total` | `upstream`, `outcome` (`ok`, `fallback_status`, `timeout`, `error`, `skipped_cooldown`, `id_mismatch`, `skipped_author_refresh`) |
| `rrgp_upstream_cooldown` | `upstream` |
| `rrgp_cache_operations_total` | `op`, `result` |
| `rrgp_public_inflight` | |

`/healthz` reports the process is alive. `/readyz` checks the cache backend only: a dead
rreading-glasses instance does not take the proxy out of service.

## Verifying releases

Release images and charts are signed with [cosign](https://github.com/sigstore/cosign)
keyless signing from the release workflow, and images carry a GitHub build-provenance
attestation:

```sh
cosign verify ghcr.io/johnbuluba/rreading-glasses-proxy:<version> \
  --certificate-identity https://github.com/johnbuluba/rreading-glasses-proxy/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify ghcr.io/johnbuluba/charts/rreading-glasses-proxy:<version> \
  --certificate-identity https://github.com/johnbuluba/rreading-glasses-proxy/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

gh attestation verify oci://ghcr.io/johnbuluba/rreading-glasses-proxy:<version> \
  --repo johnbuluba/rreading-glasses-proxy
```

Releases from 0.1.2 on are signed.

## Development

Common tasks are in the [Taskfile](Taskfile.yml) (`task --list`): `task test`, `task test:all`
(adds the Redis tests in a throwaway container), `task lint`, `task chart:lint`,
`task docker:build`, and `task ci` for everything CI runs. The equivalent raw commands:

```sh
go test -race ./...                              # unit tests
docker run -d -p 6379:6379 redis:7-alpine
RRGP_TEST_REDIS_ADDR=localhost:6379 go test ./internal/cache/   # Redis store tests
golangci-lint run
docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 .
```

Commits and PR titles follow [Conventional Commits](https://www.conventionalcommits.org/);
[release-please](https://github.com/googleapis/release-please) turns them into versioned
releases, which publish the image and the Helm chart to GHCR.

How it works and why: [docs/design.md](docs/design.md).

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
