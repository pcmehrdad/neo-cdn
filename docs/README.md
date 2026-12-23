# NeoCDN Documentation

NeoCDN is a self-hosted **public CDN** with an **S3-compatible management API**, **multi-master cluster sync**, and **on-the-fly image transforms**. Objects are stored as plain files on disk with SQLite metadata, published through permanent public URLs, and replicated between nodes with last-writer-wins semantics.

This documentation describes the system as implemented. Start here, then follow the topic guides.

## Mental model

```text
WP / S3 client  --SigV4-->  :api   -->  ./data + SQLite
Browser         --GET---->  :serve -->  public path → object (± ?w=&h=)
Peer nodes      --PSK---->  :sync  -->  replicate originals only (cluster mode)
```

A key uploaded as `2024/a.png` into bucket `mybucket` is served at every route that maps to that bucket:

- `https://cdn-a.example.com/myfiles/2024/a.png`
- `https://cdn-a.example.net/custom/sample/2024/a.png`

## Contents

| Document | Topic |
|----------|-------|
| [Architecture](architecture.md) | Components, listeners, data model, on-disk layout, tech stack |
| [Configuration](configuration.md) | Full `config.yaml` reference, standalone vs cluster, NTP |
| [S3 API](s3-api.md) | Management API: operations, SigV4 auth, multipart, error codes |
| [Public Serving](public-serving.md) | Host/base-path routing, image transforms, caching, rate limits |
| [Cluster Sync](cluster-sync.md) | Replication protocol, LWW conflicts, cursors, sync status |
| [Operations](operations.md) | Deployment, ops endpoints, fs-resync, durability, observability |
| [Security](security.md) | Authentication, threat model, hardening checklist |
| [Development](development.md) | Building, testing, project layout, CI and release process |

## Feature summary

- **S3-compatible management API** (Signature V4, path-style): objects, buckets, `ListObjectsV2`, multipart upload, bucket-scoped credentials, prefix stripping.
- **Permanent public URLs** via per-node host + base-path routes with longest-prefix matching.
- **Image transforms** (`w` / `h` / `fit` / `q`) with a local on-disk derivative cache and per-IP miss limiting.
- **Multi-master sync** of originals on a PSK-protected port: event push + periodic pull reconcile, LWW overwrite, delete tombstones. Or run **standalone** with no sync port at all.
- **Three ports** when clustered: `api` / `serve` / `sync`. Two (`api` / `serve`) in standalone mode.

## Related projects

- [`pcmehrdad/neocdn-media-offload`](https://github.com/pcmehrdad/neocdn-media-offload) — WordPress media offload plugin for NeoCDN.
- [`pcmehrdad/neo-fs`](https://github.com/pcmehrdad/neo-fs) — sibling private file-distribution project. NeoCDN is an independent codebase that shares its port/layout conventions.
