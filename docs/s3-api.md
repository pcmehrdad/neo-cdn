# S3 API

The API listener (default port `4101`) exposes a path-style, S3-compatible management API. Use it with the AWS CLI v2, any SigV4 S3 SDK, or the WordPress offload plugin.

## Authentication

Every request except `GET /health`, `GET /api/health`, and `/ops/*` must be signed with **AWS Signature Version 4**:

- Credentials are the `access_key` / `secret_key` pairs from `s3.credentials`.
- The signing region must equal `s3.region` (default `us-east-1`).
- The service must be `s3`.
- `X-Amz-Date` must be within 15 minutes of the server clock.
- `UNSIGNED-PAYLOAD` is accepted. A literal SHA-256 in `X-Amz-Content-SHA256` is additionally verified against the streamed body, so a signature cannot be reused with different bytes.

A key scoped to specific buckets is rejected with `AccessDenied` for any other bucket, and `ListBuckets` returns only the buckets it may use.

### Client setup

```bash
export AWS_ACCESS_KEY_ID='dev-access'
export AWS_SECRET_ACCESS_KEY='dev-secret-change-me'
export AWS_DEFAULT_REGION='us-east-1'
export AWS_EC2_METADATA_DISABLED=true

alias neo-s3='aws --endpoint-url http://127.0.0.1:4101 s3'

neo-s3 ls s3://mybucket/
```

Always pass `--endpoint-url` and use path-style addressing. If listings look empty or you see a redirect, also set:

```bash
aws configure set default.s3.addressing_style path
```

## Supported operations

| Operation | Request | Notes |
|-----------|---------|-------|
| ListBuckets | `GET /` | Filtered to buckets the access key may use |
| CreateBucket | `PUT /{bucket}` | `409 BucketAlreadyOwnedByYou` if it exists |
| HeadBucket | `HEAD /{bucket}` | `404 NoSuchBucket` if missing |
| DeleteBucket | `DELETE /{bucket}` | `409 BucketNotEmpty` unless there are no live objects |
| ListObjectsV2 | `GET /{bucket}?list-type=2` | `prefix`, `delimiter`, `continuation-token`, `start-after`, `max-keys` (≤ 1000) |
| PutObject | `PUT /{bucket}/{key}` | Stores the body and returns its ETag |
| GetObject | `GET /{bucket}/{key}` | Range requests supported |
| HeadObject | `HEAD /{bucket}/{key}` | Returns `Content-Length`, `ETag`, `Last-Modified` |
| DeleteObject | `DELETE /{bucket}/{key}` | Writes a tombstone; returns `204` |
| CreateMultipartUpload | `POST /{bucket}/{key}?uploads` | Returns an `UploadId` |
| UploadPart | `PUT /{bucket}/{key}?partNumber=N&uploadId=…` | Parts may arrive in any order and be re-sent |
| ListParts | `GET /{bucket}/{key}?uploadId=…` | |
| ListMultipartUploads | `GET /{bucket}?uploads` | Optional `prefix` |
| CompleteMultipartUpload | `POST /{bucket}/{key}?uploadId=…` | Body lists part numbers and ETags |
| AbortMultipartUpload | `DELETE /{bucket}/{key}?uploadId=…` | Frees staged parts immediately |

`HEAD` and `GET` on an object also accept `?uploadId=…` to list parts, mirroring S3 clients that probe that shape.

## ETags

- Single-part objects: the hex MD5 of the stored bytes.
- Multipart objects: the MD5 of the **assembled bytes**, not the S3 `<md5-of-part-md5s>-<n>` composite. This keeps ETags consistent across replication, `fs-resync`, and derivative-cache keys.

## Key normalization

Incoming keys pass through two steps before they become storage paths:

1. **Strip prefixes** — if the key starts with a configured `s3.strip_prefixes` entry, that prefix is removed.
2. **Canonicalize** — decode each segment, reject any segment that is `.`, `..`, or contains `/` or `\`, collapse empty segments, and trim leading/trailing slashes.

So with `wp-content/uploads/` configured:

```bash
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./pic.jpg \
  s3://mybucket/wp-content/uploads/2024/07/pic.jpg
# Stored and served as /myfiles/2024/07/pic.jpg
```

Bucket names are validated as lowercase, 3–63 characters of `[a-z0-9.-]`, and may not be `.neocdn`, `.cache`, or start with a dot.

## Multipart uploads

Large uploads work with the AWS CLI's default multipart path and need no client configuration:

```bash
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./big-video.mp4 s3://mybucket/media/big-video.mp4
```

- Parts are staged under `data_dir/.neocdn/multipart/{uploadId}/` and only become an object when the upload completes, so an interrupted upload is never publicly visible.
- Completing verifies every requested part against what was staged and fails on a missing part, an ETag mismatch, or non-ascending part numbers.
- Aborting frees the parts immediately. Uploads abandoned for 24 hours are reclaimed by a background sweeper.
- `server.max_upload_size` caps a single **part**, not the whole object.

## Copying directories and bulk operations

```bash
# Mirror a directory tree
aws --endpoint-url http://127.0.0.1:4101 s3 sync ./my-media/ s3://mybucket/2024/07/ \
  --exclude "*.tmp" --exclude ".DS_Store"

# List recursively
aws --endpoint-url http://127.0.0.1:4101 s3 ls s3://mybucket/2024/07/ --recursive

# Delete one object
aws --endpoint-url http://127.0.0.1:4101 s3 rm s3://mybucket/2024/07/old.jpg
```

Writes made through the API are announced to peers immediately when clustering is enabled; see [Cluster Sync](cluster-sync.md).

## Ops endpoints (same listener)

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/health`, `/api/health` | GET | Health and version |
| `/ops/fs-resync` | POST | Reconcile disk with the metadata database |
| `/ops/sync-status` | GET | Cluster lag and peer reachability |

`/ops/*` is restricted to loopback and, when `ops.token` is set, requires `X-NeoCDN-Ops-Token` (or `Authorization: Bearer …`). See [Operations](operations.md#operator-endpoints).

## Error responses

Errors use S3-style XML bodies:

```xml
<Error>
  <Code>NoSuchKey</Code>
  <Message>not found</Message>
  <Resource>/mybucket/2024/a.png</Resource>
  <RequestId>…</RequestId>
</Error>
```

| Situation | HTTP | Code |
|-----------|------|------|
| Bad or missing signature, clock skew, wrong region | 403 | `SignatureDoesNotMatch` |
| Access key not allowed for the bucket | 403 | `AccessDenied` |
| Missing bucket | 404 | `NoSuchBucket` |
| Missing object | 404 | `NoSuchKey` |
| Invalid key, traversal attempt, bad argument | 400 | `InvalidArgument` |
| Body exceeds `max_upload_size` | 400 | `EntityTooLarge` |
| Body does not match the signed SHA-256 | 400 | `XAmzContentSHA256Mismatch` |
| Bucket exists (create) | 409 | `BucketAlreadyOwnedByYou` |
| Bucket not empty (delete) | 409 | `BucketNotEmpty` |
| Unknown/completed/foreign upload id | 404 | `NoSuchUpload` |
| Bad part list | 400 | `InvalidPart` |
| Malformed XML body | 400 | `MalformedXML` |
| Unsupported POST shape | 501 | `NotImplemented` |
| Unexpected failure | 500 | `InternalError` |

## Go smoke test

A minimal AWS SDK v2 client without the CLI:

```bash
go run ./scripts/s3smoke.go
curl -H 'Host: 127.0.0.1' http://127.0.0.1:4102/myfiles/2024/sdk-smoke.txt
```
