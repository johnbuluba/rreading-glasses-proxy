# rreading-glasses-proxy Helm chart

Deploys [rreading-glasses-proxy](https://github.com/johnbuluba/rreading-glasses-proxy):
a reverse proxy for [rreading-glasses](https://github.com/blampe/rreading-glasses)
metadata servers that answers from a public instance (and optionally a cache of its
answers) when your own instance fails, for example because the Hardcover API quota ran out.

## Install

```sh
helm install metadata-proxy oci://ghcr.io/johnbuluba/charts/rreading-glasses-proxy \
  --set 'config.local.urls={http://rreading-glasses:8788}'
```

Then set Bookshelf/Readarr's metadata source to
`http://metadata-proxy-rreading-glasses-proxy.<namespace>.svc:8788`.

## Common setups

Persistent SQLite cache (single replica):

```yaml
config:
  local:
    urls: [http://rreading-glasses:8788]
  cache:
    type: sqlite
persistence:
  enabled: true
  size: 1Gi
```

Redis/Valkey/Dragonfly cache (several replicas possible):

```yaml
replicaCount: 2
config:
  local:
    urls: [http://rreading-glasses:8788]
  cache:
    type: redis
    redis:
      addr: valkey:6379
redisPassword:
  existingSecret: valkey-auth   # key "password"
```

## Values

| Key | Default | Description |
|---|---|---|
| `replicaCount` | `1` | Must be 1 with the sqlite cache. |
| `image.repository` | `ghcr.io/johnbuluba/rreading-glasses-proxy` | |
| `image.tag` | chart `appVersion` | |
| `config` | see `values.yaml` | Rendered into the app's `config.yaml`; same schema as [`config.example.yaml`](https://github.com/johnbuluba/rreading-glasses-proxy/blob/main/config.example.yaml). `config.local.urls` is required. |
| `redisPassword.existingSecret` / `.key` | `""` / `password` | Secret holding the Redis password. |
| `persistence.enabled` | `false` | PVC for `/data` (sqlite cache). Without it `/data` is an emptyDir. |
| `persistence.existingClaim` | `""` | Use an existing PVC. |
| `persistence.size` | `1Gi` | |
| `service.port` | `8788` | Proxy port. |
| `service.metricsPort` | `9090` | `/metrics`, `/healthz`, `/readyz`. |
| `serviceMonitor.enabled` | `false` | Prometheus Operator ServiceMonitor. |
| `resources` | 10m CPU / 32Mi requests, 256Mi limit | Raise the limit if you raise `config.cache.memory.maxBytes`. |
| `extraEnv`, `extraEnvFrom` | `[]` | Extra environment, e.g. `RRGP_*` overrides. |
| `extraVolumes`, `extraVolumeMounts` | `[]` | |
| `podSecurityContext`, `securityContext` | non-root, read-only root FS | |
| `nodeSelector`, `tolerations`, `affinity`, `podAnnotations`, `podLabels` | | |

The chart renders no Ingress: the proxy is meant to be reached inside the cluster.

## License

GPL-3.0-or-later.
