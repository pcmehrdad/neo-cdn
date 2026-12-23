# Configuration

NeoCDN reads a single YAML file, by default `configs/config.yaml`. Pass another path with `--config`:

```bash
./neo-cdn --config /etc/neocdn/config.yaml
```

Every key is optional and falls back to the default shown below. The file is validated at startup; an invalid value aborts the process with a message naming the offending key.

## Complete reference

```yaml
node:
  id: "node-1"                     # unique per node; stamped on every local write
  name: "neo-cdn-1"                # human-readable label for logs

server:
  api_port: "4101"                 # management API (SigV4)
  serve_port: "4102"               # public CDN
  sync_port: "4103"                # peer replication (cluster only)
  shutdown_timeout: "15s"          # graceful drain budget on SIGINT/SIGTERM
  max_upload_size: 5368709120      # 5 GiB per request body (single PUT or one part)
  trusted_proxies: []              # CIDRs whose X-Forwarded-For is honored
  read_header_timeout: "10s"       # guards against slow-header (Slowloris) clients
  read_timeout: "0s"               # 0 = unlimited (large uploads/downloads)
  write_timeout: "0s"              # 0 = unlimited
  max_header_bytes: 1048576        # 1 MiB

storage:
  data_dir: "./data"               # bucket tree, metadata, cache, multipart staging
  fsync_dirs: true                 # fsync parent dir after rename/unlink

metadata:
  db_path: ""                      # empty → <data_dir>/.neocdn/meta.db

s3:
  region: "us-east-1"              # SigV4 region; clients must sign with the same value
  default_bucket: "mybucket"       # created at startup; used by routes that omit a bucket
  strip_prefixes: []               # e.g. ["wp-content/uploads/"]
  credentials:
    - access_key: "dev-access"
      secret_key: "dev-secret-change-me"
      buckets: []                  # empty = access to every bucket

routes:
  - host: "cdn.example.com"
    base_path: "/myfiles/"
    bucket: "mybucket"

transforms:
  enabled: true
  max_width: 4096
  max_height: 4096
  max_pixels: 20000000             # source and result size ceiling
  quality_min: 40
  quality_max: 90
  allow_upscale: false
  allowed_fit: ["cover", "contain", "inside"]
  allowed_source_types:
    - "image/jpeg"
    - "image/png"
    - "image/webp"
    - "image/gif"

caching:
  originals_max_age_seconds: 31536000
  derivatives_max_age_seconds: 31536000
  send_immutable: false            # must stay false; startup rejects true

cluster:
  enabled: false                   # omitted → enabled when peers are configured
  sync_psk: ""                     # shared secret for the sync port
  advertise_url: ""                # this node's sync base URL, e.g. http://node-a:4103
  pull_interval: "30s"             # periodic pull reconcile
  peers:
    - id: "node-b"
      sync_url: "http://node-b:4103"

ops:
  token: ""                        # required in production; empty = localhost-only

rate_limit:
  serve_rps_per_ip: 60             # general public requests per IP per second
  transform_miss_rps_per_ip: 5     # cache-missing transform requests per IP per second

log:
  level: "info"                    # debug | info | warn | error
  format: "text"                   # text | json
```

All duration fields accept Go duration strings (`"30s"`, `"15m"`, `"0s"`).

## Options in detail

### `node`

- `id` is required and must be unique across the cluster. It is the tie-breaker in last-writer-wins conflict resolution, so keep it stable for the life of the node.
- `name` is cosmetic and appears in startup logs.

### `server`

- `max_upload_size` limits a single request body — one `PutObject` **or one multipart part**. The AWS CLI defaults to 8 MiB parts, so the default 5 GiB is generous.
- `trusted_proxies` only affects client-IP detection for rate limiting on the serve port. When a request arrives from a trusted CIDR, the limiter walks `X-Forwarded-For` right-to-left and uses the first untrusted hop. Leave it empty when NeoCDN is directly exposed.
- `read_header_timeout` is always enforced; keep it short.
- `read_timeout` / `write_timeout` default to disabled because a CDN streams multi-gigabyte transfers and a wall-clock cap would abort slow but legitimate clients. Set them only if every object is small.
- `:4001`, `:4002`, `:4003` are common production ports; the defaults are `410x`.

### `storage` and `metadata`

- `data_dir` holds everything at runtime: object blobs, the SQLite database, the derivative cache, and multipart staging. Back up this directory and nothing else.
- `fsync_dirs: false` speeds up writes at the cost of durability: after a power loss, a freshly created directory entry may be missing even though the file was written. Leave it `true` unless you have measured a need.
- When `metadata.db_path` is empty, the database lives at `<data_dir>/.neocdn/meta.db`. A custom path is supported but must be writable by the service user.

### `s3`

- `region` must match what clients sign with. Mismatched regions fail with `SignatureDoesNotMatch`.
- `default_bucket` is created automatically at startup. Routes that omit `bucket` fall back to it.
- `strip_prefixes` removes a leading prefix from incoming keys before storage. With `wp-content/uploads/` configured, uploading `wp-content/uploads/2024/07/pic.jpg` stores the object as `2024/07/pic.jpg`. Prefixes are normalized to no leading slash and exactly one trailing slash.
- `credentials` is a list of access keys. An entry with no `buckets` is unrestricted (admin/devops). An entry with `buckets` may only touch those buckets; `ListBuckets` is filtered accordingly and any other bucket returns `AccessDenied`. Duplicate access keys are rejected at startup.

### `routes`

Each route maps a `Host` header plus a path prefix to a bucket:

```yaml
routes:
  - host: "cdn.example.com"
    base_path: "/myfiles/"
    bucket: "mybucket"
```

- `host` is compared case-insensitively, with any port stripped. It must match the request `Host` exactly (use explicit entries for `localhost` and `127.0.0.1` in development).
- `base_path` is normalized to start and end with `/`. **The longest matching `base_path` wins** for a given host; ties keep declaration order.
- Requests whose path does not start with any route's `base_path` return `404`.
- The path remainder after `base_path` becomes the object key. The root of a route (`/myfiles/` with nothing after it) is a `400`.

### `transforms`

See [Public Serving → Image transforms](public-serving.md#image-transforms) for the query semantics these limits apply to. `allowed_source_types` decides which content types may be resized; anything else is served unchanged even if transform parameters are present.

### `caching`

`originals_max_age_seconds` and `derivatives_max_age_seconds` set `Cache-Control: public, max-age=…` for originals and derivatives respectively. A non-positive value falls back to one year.

`send_immutable` must be `false`. Originals are overwritable — the same key can be replaced — so `immutable` would let browsers keep stale bytes indefinitely. Startup fails if it is set to `true`.

### `cluster`

See [Cluster Sync](cluster-sync.md) for the protocol. Configuration rules:

| Situation | Behavior |
|-----------|----------|
| `enabled: false` | Standalone. No sync listener, no push, no pull. |
| `enabled` omitted, `peers` empty | Standalone. |
| `enabled` omitted, `peers` non-empty | Cluster. |
| `enabled: true` | Cluster; requires `sync_psk`, `peers`, and `advertise_url`. |
| `enabled: false` with peers set | Declares standalone explicitly; peers are ignored. |

- `sync_psk` is a shared secret. Generate one per cluster with `openssl rand -base64 36` and use the same value on every node.
- `advertise_url` is how **other** nodes reach this node's sync port; it must be a URL peers can resolve, not `localhost`.
- `pull_interval` is the reconcile cadence. Shorter intervals recover faster from a dropped push and cost more requests.

### `ops`

`/ops/*` endpoints (`fs-resync`, `sync-status`) only accept requests from loopback. `ops.token` adds a shared-secret check on top via `X-NeoCDN-Ops-Token` or `Authorization: Bearer …`.

- Empty token: localhost callers are accepted with no credential. Useful in development; a warning is logged at startup.
- Set token: every `/ops/*` call needs it. Do this in production, including behind `docker exec`.

### `rate_limit`

- `serve_rps_per_ip` applies to every public request except health checks.
- `transform_miss_rps_per_ip` applies additionally when a transform must be computed (a cache miss or a first request). Cache hits only consume the general budget. This bounds CPU per client without penalizing well-cached traffic.

Both are token buckets with a burst equal to the rate. A `0` or negative value falls back to the defaults shown above.

### `log`

`level` accepts `debug`, `info`, `warn`, `error`; `format` accepts `text` or `json`. Logs are written to stdout, in the shape a container runtime or journald expects.

## Standalone vs cluster

| Mode | Config | Ports started |
|------|--------|---------------|
| Standalone | `cluster.enabled: false`, or no peers configured | `api` + `serve` |
| Cluster | peers + `sync_psk` + `advertise_url` | `api` + `serve` + `sync` |

The shipped `configs/config.yaml` is standalone and is safe to start as-is for local testing. `configs/cluster/node-a.yaml` and `node-b.yaml` are a two-node demo used by `docker-compose.cluster.yml`.

## Clock requirements

Last-writer-wins uses wall-clock timestamps. Every node needs a synchronized clock before it joins a cluster:

```bash
# Debian/Ubuntu
sudo apt-get install -y chrony
sudo systemctl enable --now chrony
chronyc tracking       # "Leap status" should be Normal

timedatectl set-ntp true
timedatectl status     # "System clock synchronized: yes"
```

`scripts/bootstrap.sh` verifies NTP synchronization and cluster settings before first start:

```bash
./scripts/bootstrap.sh configs/config.yaml
# or: make bootstrap
```

## Validation rules

Startup fails if any of the following is violated:

- `node.id` empty.
- `server.api_port` or `server.serve_port` empty.
- `cluster` enabled without `server.sync_port`.
- `server.max_upload_size` or `server.shutdown_timeout` not positive.
- `storage.data_dir` empty.
- `s3.default_bucket` empty or not a valid bucket name.
- `s3.region` empty.
- A credential missing `access_key`/`secret_key`, or a duplicate access key.
- A credential or route referencing an invalid bucket name.
- A route missing `host`/`bucket`, or with a `base_path` that is not absolute and slash-terminated.
- A malformed CIDR in `server.trusted_proxies`.
- `caching.send_immutable: true`.
- `log.level` or `log.format` outside the allowed values.
- Cluster enabled without `sync_psk`, `peers`, or `advertise_url`, or a peer missing `id`/`sync_url`.

## Environment variables

The binary reads no environment variables for behavior. `example.env` only feeds Docker Compose substitutions (`UID`, `GID`, `DC_TZ`, port mappings, project name).
