# Architecture

NeoCDN is a single Go binary that runs up to three HTTP listeners over one shared state: a blob tree on the filesystem and a SQLite metadata database.

## Components

| Component | Package | Responsibility |
|-----------|---------|----------------|
| API listener | `internal/s3` | S3-compatible management API, SigV4 verification, `/ops/*` |
| Serve listener | `internal/serve` | Public CDN: route matching, transforms, derivative cache, rate limits |
| Sync listener | `internal/syncsrv` | Peer replication endpoints and the push/pull engine |
| Object service | `internal/object` | Coordinates blob + metadata writes for put/get/delete/multipart |
| Blob storage | `internal/storage` | Filesystem blob store under `data_dir/{bucket}/{key}` |
| Metadata | `internal/meta` | SQLite schema, object rows, sync event log, cursors |
| Derivative cache | `internal/cache` | On-disk cache of transformed images |
| Transform engine | `internal/transform` | Query parsing and image resize/encode |
| Route matcher | `internal/route` | Resolves `Host` + path to `(bucket, key)` |
| Path utilities | `internal/pathutil` | Key canonicalization, prefix stripping, bucket validation |
| Rate limiter | `internal/ratelimit` | Per-IP token buckets for the serve port |
| Key locks | `internal/keylock` | Per-object mutexes shared by local writes and sync applies |
| Ops | `internal/ops` | `fs-resync` and `sync-status` operator endpoints |

## Listeners

Each listener is an independent `http.Server` built by `internal/server` with the configured timeouts. `main.go` starts two listeners in standalone mode and three when the cluster is enabled.

| Listener | Default port | Auth | Purpose |
|----------|--------------|------|---------|
| `api` | 4101 | SigV4 (except `/health` and `/ops/*`) | Upload, manage, and list objects |
| `serve` | 4102 | None (public) | Serve objects and transforms to browsers |
| `sync` | 4103 | Pre-shared key | Replicate originals between peers |

All listeners expose `GET /health`, which reports `status`, `service`, `version`, `node_id`, and `uptime_s`. The API health endpoint additionally pings SQLite and returns `503` with `status: "degraded"` if the database is unreachable.

## Request flows

### Upload (management)

1. Client sends a SigV4-signed request to the API port.
2. `requireSigV4` verifies the signature, checks the request clock skew (15 minutes), and checks bucket scope for the access key.
3. `object.Service.Put` normalizes the bucket and key, takes the per-object lock, streams the body to a temp file, fsyncs, and atomically renames it into `data_dir/{bucket}/{key}`.
4. The metadata row is upserted and a sync event is appended **in the same SQLite transaction**.
5. The derivative cache for that key is invalidated and the new event is announced to peers (best effort).

### Download (public)

1. The router matches `Host` + path against configured `routes`; the longest matching `base_path` wins.
2. The remainder is canonicalized into an object key.
3. If no transform parameters are present, the original blob is streamed with `http.ServeContent` (ETag, `Range`, `Cache-Control`).
4. If transform parameters are present and the source is an allowed image type, the derivative cache is consulted. A hit streams the cached file; a miss decodes, resizes, encodes, stores the derivative, and streams it back.

### Replication

1. After a local write commits, the engine pushes the event to every peer's `/sync/apply`.
2. Independently, each node pulls `/sync/changes?since=<cursor>&limit=N` from every peer on a timer, applies each event, and advances its stored cursor.
3. Applying a `PUT` fetches the blob from the originating peer's `/sync/blob` and verifies ETag and size before writing metadata. Applying a `DELETE` writes a tombstone and only then removes the local blob.

## Data model

### SQLite tables

| Table | Purpose |
|-------|---------|
| `buckets` | Bucket names and creation time |
| `objects` | One row per `(bucket, key)`: ETag, size, content type, update time, origin node, tombstone fields |
| `sync_events` | Append-only local change log (`seq` autoincrement) used by peers to pull |
| `applied_events` | Event IDs already applied, to make replication idempotent |
| `sync_cursors` | Last pulled `seq` per peer |
| `multipart_uploads` | In-progress multipart uploads |
| `multipart_parts` | Staged parts per upload |

The database runs in WAL mode with `busy_timeout=5000` and is limited to a single connection (`SetMaxOpenConns(1)`), which serializes writers and keeps the event log ordering simple.

### On-disk layout

```text
data_dir/
├── {bucket}/{key}              # object blobs (plain files, original path preserved)
├── .neocdn/
│   ├── meta.db                 # SQLite metadata (default location)
│   └── multipart/{uploadId}/   # staged parts, never publicly visible
└── .cache/{bucket}/{keyHash}/  # derived images, keyed by source ETag + params
```

- Bucket directories are validated: lowercase, 3–63 characters, `[a-z0-9.-]`, and never `.neocdn` or `.cache`.
- Object keys are stored as slash-separated relative paths; segments that decode to `.` or `..` are rejected.
- Blob writes go to a temp file, are fsynced, renamed into place, and the parent directory is fsynced (unless `storage.fsync_dirs: false`).

## Consistency model

- **Local writes are transactional in SQLite** (object row + sync event), so peers never observe a change that was not durably recorded.
- **Blob and metadata agree under concurrency** because every write to a given `(bucket, key)` — local or replicated — takes the same per-object lock in `internal/keylock`.
- **Deletes are tombstones**, not row removals. A tombstone participates in conflict resolution like any other version and keeps a deleted key from being resurrected by an older in-flight event.
- **Cross-node conflicts resolve by last-writer-wins** on `(timestamp, node_id)`; see [Cluster Sync](cluster-sync.md).

## Language and libraries

Go 1.27, built with `CGO_ENABLED=0` (fully static), so the release binary and container are self-contained.

| Library | Role |
|---------|------|
| `go-chi/chi/v5` | HTTP routing and middleware |
| `modernc.org/sqlite` | Pure-Go SQLite driver (no cgo) |
| `google/uuid` | Event IDs (v7 where available) and multipart upload IDs |
| `golang.org/x/image` | High-quality resampling (`draw.CatmullRom`) and WebP decoding |
| `golang.org/x/time` | Token-bucket rate limiter |
| `gopkg.in/yaml.v3` | Configuration parsing |

Image encoding uses the standard library (`image/jpeg`, `image/png`). The S3 authorizer is implemented directly in `internal/s3/sigv4.go` rather than pulling in the AWS SDK.
