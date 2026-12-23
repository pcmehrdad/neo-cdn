# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.0.0] - 2026-12-23

### Added
- S3-compatible management API (Signature V4, path-style): PUT/GET/HEAD/DELETE, ListObjectsV2, multipart upload, bucket-scoped credentials, `strip_prefixes`.
- Public serve port with host + base-path routing (longest prefix), ETag / Range / Cache-Control, path canonicalization and traversal rejection.
- Image transforms (`w`/`h`/`fit`/`q`) with on-disk derivative cache, invalidation on overwrite/delete, and per-IP rate limits on serve and transform misses.
- Multi-master cluster sync on a dedicated PSK-protected port: event push + periodic pull reconcile, LWW overwrite, delete tombstones; standalone mode without the sync port.
- Pure-Go SQLite (`modernc.org/sqlite`) metadata store; `/ops/fs-resync` and sync-status endpoints guarded by `ops.token`.
- Build metadata (`neo-cdn --version`, `version` field in `/health` on every port).
- Multi-stage non-root Docker image, single-node and two-node demo Compose files, 3-node `examples/cluster-3node`, GitHub Actions CI, GoReleaser + GHCR multi-arch release workflow.
