# Operations

Running NeoCDN in production: deployment options, the operator endpoints, durability, and observability.

## Deployment

### Docker image

Published to GHCR for `linux/amd64` and `linux/arm64` on every release:

```bash
docker pull ghcr.io/pcmehrdad/neo-cdn:latest

docker run -d --name neo-cdn \
  -p 4101:4101 -p 4102:4102 \
  -v "$PWD/data:/app/data" \
  -v "$PWD/configs/config.yaml:/app/config.yaml:ro" \
  ghcr.io/pcmehrdad/neo-cdn:latest
```

The image runs as UID/GID `1000`, so the data directory must be writable by that user:

```bash
mkdir -p data && chown -R 1000:1000 data
```

Image characteristics:

- Multi-stage build on `alpine`, static binary, `ca-certificates` and `curl` in the runtime layer.
- `HEALTHCHECK` on `http://localhost:4101/health`.
- Config mounted read-only at `/app/config.yaml`; the entrypoint is `neo-cdn --config /app/config.yaml`.

### Release binary

Download `neo-cdn_<version>_linux_<arch>.tar.gz` from the releases page and run:

```bash
./neo-cdn --version
./neo-cdn --config configs/config.yaml
```

### Docker Compose

Single node:

```bash
make compose-up          # docker compose up -d --build
```

Two-node demo cluster:

```bash
docker compose -f docker-compose.cluster.yml up --build
# node-a  api :4101  serve :4102  sync :4103
# node-b  api :4201  serve :4202  sync :4203
```

`example.env` overrides port mappings, `UID`/`GID`, `TZ`, and the Compose project name. Copy it to `.env` to use it.

Multi-host deployments are described in `examples/cluster-3node/`.

### From source

```bash
go install github.com/pcmehrdad/neo-cdn@latest
# or
make run
```

### Reverse proxy and TLS

Terminate TLS in front of the serve port (nginx, Caddy, Traefik):

```text
cdn-a.example.com  ──TLS──▶  127.0.0.1:4102
```

When a proxy fronts the serve port, add its CIDR to `server.trusted_proxies` so per-IP rate limiting sees real client addresses instead of the proxy's.

### Port exposure

| Port | Exposure |
|------|----------|
| `api` | Private network or firewall-allowlisted operators only |
| `serve` | Public, normally via the reverse proxy |
| `sync` | Peer IPs only |

`api` and `sync` bind all interfaces; restrict them with the host firewall.

## First start checklist

1. Copy and edit the configuration; set `node.id`, routes, and credentials.
2. For a cluster, set `sync_psk`, `advertise_url`, and `peers` on every node and verify NTP.
3. Run `./scripts/bootstrap.sh configs/config.yaml` (or `make bootstrap`) to check clock and cluster settings.
4. Set `ops.token` before production.
5. `chown -R 1000:1000 data` when using the container.
6. Start the service and confirm `GET /health` returns `status: ok` with the expected `version` and `node_id`.

## Operator endpoints

Both live on the **API** port and are restricted to loopback. When `ops.token` is set, add:

```text
X-NeoCDN-Ops-Token: <token>
```

or `Authorization: Bearer <token>`.

### fs-resync

`POST /ops/fs-resync?bucket=<bucket>&prefix=<prefix>`

Reconciles the blob tree on disk with the metadata database. Use it after copying, moving, or removing files directly under `data_dir` (bypassing the S3 API).

```bash
curl -sS -X POST \
  -H "X-NeoCDN-Ops-Token: $NEOCDN_OPS_TOKEN" \
  'http://127.0.0.1:4101/ops/fs-resync?bucket=mybucket&prefix=2024/07/'
```

```json
{"bucket":"mybucket","prefix":"2024/07/","added":12,"updated":3,"deleted":1,"skipped":540,"buckets_scanned":1}
```

Behavior:

- **Disk wins** within the requested scope. Files without a metadata row are added; changed files update the row (ETag and size recomputed); metadata rows with no file become tombstones.
- `prefix` requires `bucket`. A trailing `/` is treated as a directory boundary, so `2024/07/` never matches `2024/070`. Prefer the trailing slash.
- Omitting both scans every valid bucket directory plus every bucket known to the database.
- Content type is preserved for existing rows; new files get a type inferred from the extension.
- Each change appends a normal sync event, so peers receive resync results through ordinary replication.
- Only one resync runs at a time; a second call returns `409`.
- Internal directories `.neocdn` and `.cache` are skipped.

### sync-status

`GET /ops/sync-status`

Reports replication lag per peer by querying each peer's event head:

```bash
curl -sS -H "X-NeoCDN-Ops-Token: $NEOCDN_OPS_TOKEN" \
  http://127.0.0.1:4101/ops/sync-status
```

```json
{
  "node_id": "node-a",
  "mode": "cluster",
  "local_head": 1842,
  "in_sync": true,
  "peers": [
    {"id": "node-b", "sync_url": "http://node-b:4103", "cursor": 1740,
     "peer_head": 1740, "lag": 0, "reachable": true}
  ]
}
```

| Field | Meaning |
|-------|---------|
| `mode` | `standalone` or `cluster` |
| `local_head` | Highest local event `seq` |
| `cursor` | Highest peer `seq` this node has applied |
| `peer_head` | The peer's current head, when reachable |
| `lag` | `peer_head - cursor` (0 when caught up) |
| `reachable` / `error` | Probe result for that peer |
| `in_sync` | True only when every peer is reachable at zero lag |

In standalone mode the report has `mode: standalone`, no peers, and `in_sync: true`.

## Durability

NeoCDN assumes a normal POSIX filesystem with atomic `rename`.

- **Blobs**: written to a temp file in the destination directory, fsynced, renamed, then the parent directory is fsynced. Object contents and directory entries survive power loss.
- **Metadata**: SQLite in WAL mode with `synchronous` at the driver default. The object row and its sync event are written in one transaction.
- **Multipart**: staged parts are fsynced before their part row is recorded; assembly also uses temp file + rename, so a failed complete leaves the previous object intact.
- **Crash mid-write**: leaves either the old object or the new one. Leftover temp files are inert.

### Backup

Back up `data_dir` as a whole:

```bash
# With the service stopped (simplest, consistent)
docker compose stop
tar czf neo-cdn-backup.tar.gz data/
docker compose start
```

For a running node, snapshot at the filesystem/volume level (LVM, ZFS, cloud volume snapshot) rather than copying files individually. A shell copy can capture `meta.db` mid-write and `meta.db-wal` out of step; restore from a filesystem snapshot or a stopped-service copy.

### Restore and recovery

1. Restore `data_dir` and the configuration.
2. Start the node and check `/health`.
3. If files and metadata disagree (for example after restoring only part of the tree), run `POST /ops/fs-resync` to reconcile. Disk state is authoritative.

`fs-resync` is also the repair path for the one known partial-failure case: a delete whose tombstone committed but whose blob removal failed leaves a local orphan blob that no longer has metadata. Resync will **re-add** such a file as a live object if it is still on disk. Remove the file first if the delete should stand.

## Observability

### Logs

Structured logs to stdout, in `text` or `json` format with `debug|info|warn|error` levels.

| Level | Examples |
|-------|----------|
| `info` | Startup banner (version, node id, mode), listeners, shutdown, pull loop start, cache/store init |
| `warn` | Empty `ops.token`, blob delete failure after tombstone, sync apply failures, poisoned events |
| `error` | Health ping failure, server failure, internal operation errors |
| `debug` | Signature rejections, bucket denials, push results, pull errors |

Startup always logs the resolved mode (`standalone` / `cluster`), `data_dir`, and database path.

### Health

`GET /health` on each port:

| Port | Behavior |
|------|----------|
| api | Pings SQLite; `503` and `status: "degraded"` if unreachable |
| serve | Always `200` while the process runs |
| sync | `200` with peer count |

All include `version`, `node_id`, and `uptime_s`, which makes the endpoint usable both as a liveness probe and as a deployment check that the intended build is running.

### What to monitor

- `/health` per node (status code, `version`).
- `/ops/sync-status` `lag` and `reachable` per peer, plus `in_sync`.
- Disk usage of `data_dir` (blobs + cache).
- Transform latency and `X-NeoCDN-Cache` hit ratio, from access logs.
- `429` rates, as a signal that per-IP limits are too tight for a population behind one NAT.

There are no Prometheus metrics in the current release; logs and the health endpoints are the intended integration points.

## Scaling

- **Read scale**: add nodes behind a DNS round-robin or a load balancer. Each node serves its own copy of every original.
- **Write scale**: writes are cheap locally; the cluster cost is `N-1` pushes per write plus periodic pulls.
- **Transform cost**: bounded by the per-request concurrency cap (see [Public Serving](public-serving.md#transform-concurrency)) and the per-IP miss budget. For very hot images, warm the derivative cache with a pre-fetch pass.
- **Large libraries**: listing is backed by an indexed `(bucket, key)` scan with stable pagination; keep client `max-keys` at or below 1000.
