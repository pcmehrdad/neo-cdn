# Security

NeoCDN exposes three listeners with different trust levels. This page describes what each one protects, how those protections work, and what to configure before exposing the node publicly.

## Trust boundaries

| Listener | Trust | Protection |
|----------|-------|------------|
| `api` | Operator | SigV4 signature, per-key bucket scope, 15-minute clock window, payload hash binding |
| `serve` | Public | Route allow-list, key canonicalization, per-IP rate limits |
| `sync` | Peer | Shared pre-shared key (constant-time compare) |

## Management API authentication

Each request carries an AWS SigV4 `Authorization` header. Verification (`internal/s3/sigv4.go`) checks:

1. Algorithm is `AWS4-HMAC-SHA256`, service is `s3`, and the credential scope ends in `aws4_request`.
2. The signed region equals `s3.region`.
3. The access key exists in `s3.credentials`.
4. `X-Amz-Date` is within ±15 minutes of server time and the date stamp in the credential scope matches it.
5. The recomputed HMAC over the canonical request matches the supplied signature (compared with `hmac.Equal`).

This blocks replay outside the clock window, wrong-region requests, and any tampering with the signed headers, path, or query.

### Payload integrity

The signature proves the client committed to a `X-Amz-Content-SHA256` digest, not that the bytes sent match it. When that header holds a literal SHA-256, the handler wraps the request body in a verifying reader that hashes the stream and fails at EOF on mismatch (`XAmzContentSHA256Mismatch`). The write is aborted before the temp file is renamed into place.

`UNSIGNED-PAYLOAD` (the common client choice over TLS) and `STREAMING-*` variants opt out of this body check by design.

### Credential scope

Each access key may be unrestricted or limited to a set of buckets. A scoped key:

- Is rejected with `AccessDenied` on any other bucket, including object, bucket, and multipart routes.
- Sees only its own buckets in `ListBuckets`.

Use unrestricted keys for admin tooling and one scoped key per tenant or application.

### Ops endpoints

`/ops/*` is restricted to loopback by socket address. `X-Forwarded-For` is intentionally **not** consulted here, so a remote client cannot claim to be local. When `ops.token` is set, the token is compared in constant time. Keep the token set in production and never proxy `/ops/*` through a public reverse proxy.

## Public serving safety

The serve port is unauthenticated by definition; everything reachable through a route is public. What it does enforce:

- **Route allow-list**: only hosts and path prefixes in `routes` are served. There is no filesystem browsing.
- **Key canonicalization**: each path segment is percent-decoded, and any segment equal to `.` or `..`, or containing `/` or `\` after decoding, is rejected. Storage paths are additionally confined to `data_dir/{bucket}/` with a second containment check in the blob store.
- **Bucket validation**: reserved names (`.neocdn`, `.cache`, dotted names) cannot be addressed.
- **Rate limiting**: per-IP general and transform-miss budgets, with correct `X-Forwarded-For` handling and an idle sweep that stops the limiter itself from becoming a memory-exhaustion vector.
- **Transform bounds**: source pixel count is checked from the image header *before* decoding, so a few KB of compressed data cannot expand into hundreds of MB of bitmap.

## Sync port security

- All `/sync/*` endpoints require `X-NeoCDN-PSK` equal to `cluster.sync_psk`, compared in constant time.
- `source_url` in a pushed event is honored only if it matches a configured peer's `sync_url`. Otherwise the receiver falls back to the peer URL registered for the event's origin node. This prevents an attacker who somehow reaches the port from using it to fetch arbitrary URLs with the shared secret attached.
- The sync HTTP client never follows redirects, because Go forwards custom headers (including the PSK) across a redirect.
- Fetched blobs are verified against the event's ETag and size; a mismatch deletes the fetched file and fails the event.

## Filesystem safety

- Object blobs are written to a temp file in the destination directory and atomically renamed, so a crash or a rejected upload never leaves partial bytes at a public path.
- Multipart parts are staged under `.neocdn/multipart/{uploadId}/`, with upload IDs restricted to `[A-Za-z0-9-]` so a request-supplied ID cannot traverse directories.
- An upload ID is bound to its bucket and key; using it against a different object returns `NoSuchUpload`.

## Denial-of-service considerations

| Vector | Mitigation |
|--------|------------|
| Slowloris | `server.read_header_timeout` (10s default) |
| Oversized requests | `server.max_upload_size` per body, `max_header_bytes`, 4 MiB cap on the complete-multipart manifest |
| Unlimited request bodies held in memory | Streaming uploads to temp files; `MaxBytesReader` on every body |
| Request flood | Per-IP limits on serve; TCP-level protections belong in the proxy/firewall |
| Image bomb | Header-time pixel check plus `transforms.max_pixels` |
| Transform CPU exhaustion | Concurrency semaphore sized to `GOMAXPROCS`, plus the transform-miss budget |
| Memory growth from limiter maps | Idle buckets dropped after 10 minutes |
| Unbounded sync pushes | Bounded push queue with four workers; overflow left to the pull loop |
| Poison sync event wedging a cursor | Skipped after five consecutive failures |

## Threat model summary

| Threat | Impact | Control |
|--------|--------|---------|
| Stolen S3 credentials | Unauthorized writes to permitted buckets | Bucket-scoped keys; rotate on compromise |
| Tampered request in transit | Modified upload | SigV4 over TLS; payload hash binding |
| Path traversal on serve | Reading files outside a bucket | Segment rejection plus path containment |
| Public URL enumeration | Discovering object names | Inherent to a public CDN; do not store secrets; routes are the only guard |
| Leaked sync PSK | Cluster-wide write capability | Rotate `sync_psk` on all nodes together; firewall the sync port |
| Leaked ops token | Local operator actions | Token plus loopback restriction; rotate |
| Cross-node LWW abuse | Overwriting objects with a newer timestamp | Requires write credentials on any node; the cluster trusts its members |
| Malicious peer | Fetching arbitrary URLs / poisoning data | Peer allow-list for `source_url`, ETag/size verification |

## Hardening checklist

1. Replace every `change-me` placeholder: `s3.credentials`, `cluster.sync_psk`, `ops.token`.
2. Give each application its own scoped access key.
3. Terminate TLS in front of the serve port and the API port; keep SigV4 on top of TLS.
4. Firewall `api` and `sync`; expose only `serve` publicly.
5. Set `server.trusted_proxies` only to your actual proxy CIDRs, or leave it empty.
6. Keep `caching.send_immutable: false` (enforced).
7. Keep `transforms.max_pixels` and `max_width`/`max_height` conservative for your hardware.
8. Keep `storage.fsync_dirs: true` on production disks.
9. Run a synchronized clock (required for LWW and for SigV4's skew window).
10. Watch `429` rates and `/ops/sync-status` lag; both are early warning signs.
