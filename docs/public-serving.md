# Public Serving

The serve listener (default port `4102`) is the public side of NeoCDN. It maps an incoming request to a stored object and returns it, optionally resized. There is no authentication here; anything reachable through a route is public.

## Routing

A request is resolved in three steps:

1. Take the `Host` header, strip any port, lowercase it.
2. Find the configured route with the same host whose `base_path` is a prefix of the request path. **The longest matching `base_path` wins.**
3. The remainder after `base_path` is canonicalized into the object key.

```yaml
routes:
  - host: "cdn.example.com"
    base_path: "/myfiles/"
    bucket: "mybucket"
  - host: "cdn.example.com"
    base_path: "/custom/sample/"
    bucket: "mybucket"
```

| Request | Resolves to |
|---------|-------------|
| `GET https://cdn.example.com/myfiles/2024/a.png` | `mybucket` / `2024/a.png` |
| `GET https://cdn.example.com/custom/sample/2024/a.png` | `mybucket` / `2024/a.png` |
| `GET https://other.example.com/myfiles/a.png` | no route → `404` |
| `GET https://cdn.example.com/myfiles/` | empty key → `400` |

Path normalization collapses duplicate slashes, and any segment that decodes to `.` or `..` is rejected with `400`. Query strings are ignored for routing and only used for transforms.

The response carries `X-NeoCDN-Bucket` and `X-NeoCDN-Key` headers naming what was resolved.

## Serving originals

Without transform parameters, the blob is streamed with `http.ServeContent`:

- `Content-Type` from metadata.
- `ETag` = the object's MD5.
- `Accept-Ranges: bytes` and full `Range` request support.
- `Cache-Control: public, max-age=<caching.originals_max_age_seconds>`.
- `Last-Modified` from the object's update time, enabling conditional requests.

`GET` and `HEAD` are handled identically apart from the body.

## Image transforms

Any request whose query contains `w`, `h`, `fit`, or `q` is treated as a transform request:

```bash
curl -o thumb.jpg 'http://127.0.0.1:4102/myfiles/2024/a.png?w=300&h=300&fit=cover&q=75'
```

| Parameter | Meaning |
|-----------|---------|
| `w` | Target width in pixels. At least one of `w`/`h` is required. |
| `h` | Target height in pixels. |
| `fit` | `cover`, `contain`, or `inside` (alias of `contain`). Default `contain`. |
| `q` | Encoder quality, clamped to `[quality_min, quality_max]`. Default is the midpoint. |

Behavior details:

- **Aspect ratio** is preserved when only one of `w`/`h` is given; the other dimension is derived.
- **No upscaling by default.** If a target dimension exceeds the source, it is clamped to the source size. Enable `transforms.allow_upscale` to change this.
- **`cover`** scales to fill and center-crops the overflow. **`contain`** scales to fit inside and centers the result on a transparent/black-free canvas of the requested size.
- **Limits.** `w` and `h` above `max_width`/`max_height` return `400`. A source larger than `max_pixels` is rejected before decoding, and a result larger than `max_pixels` returns `400`.
- **Output format** follows the source: PNG stays PNG, everything else is encoded as JPEG (including WebP and GIF sources, whose first frame is used).
- **Non-image sources** (and content types outside `allowed_source_types`) are served unchanged with `200` even if transform parameters are present. Transform parameters are never an error on a non-image.
- **`transforms.enabled: false`** makes the serve port ignore transform parameters entirely.

Headers on a transformed response:

| Header | Value |
|--------|-------|
| `ETag` | `<source ETag>-<param key>`, e.g. `"9f2c…-w=300&h=300&fit=cover&q=75"` |
| `Cache-Control` | `public, max-age=<caching.derivatives_max_age_seconds>` |
| `X-NeoCDN-Cache` | `HIT` or `MISS` |

## Derivative cache

Transformed images are cached on disk under `data_dir/.cache/{bucket}/{hash(key)}/{hash(sourceETag + params)}.{bin,ct}`.

- The cache key includes the **source ETag**, so overwriting the original automatically makes old derivatives unreachable.
- Overwriting or deleting an object also deletes its cached derivatives.
- Derivatives are **local only** and are never replicated; each node builds its own cache on demand. This is deliberate — derivatives are cheap to regenerate and would otherwise multiply storage and sync traffic.
- Cache writes are atomic (temp file + rename) and durable under the same `storage.fsync_dirs` setting as blobs.

## Rate limiting

Per-IP token buckets protect the serve port:

| Budget | Config key | Applies to |
|--------|------------|------------|
| General | `rate_limit.serve_rps_per_ip` | Every request except health checks |
| Transform miss | `rate_limit.transform_miss_rps_per_ip` | Requests that must compute a transform |

Cache hits only consume the general budget, so a client repeatedly fetching the same thumbnail is limited by one bucket. Exceeding either returns `429` with `Retry-After: 1`.

Client IP resolution:

- A request from a non-trusted peer uses its socket address.
- A request from a `server.trusted_proxies` CIDR has `X-Forwarded-For` walked right-to-left; the first untrusted hop is the client. `X-Real-IP` is used only as a fallback when no `X-Forwarded-For` is present.
- The serve listener does **not** rewrite `RemoteAddr` from client headers, so a direct client cannot spoof its way past the limiter.

Idle per-IP buckets are dropped after 10 minutes, so the limiter's memory footprint stays proportional to active clients.

## Transform concurrency

Decoding a transform holds the full source bitmap plus scaled copies in memory. The serve handler caps concurrent transforms at `GOMAXPROCS` (minimum 2) with a semaphore; requests beyond that wait for a slot or until the client disconnects. This bounds peak memory regardless of request rate.

## Concurrency and writes

A public read never sees a partially written object: blobs are written to a temp file and renamed into place. Overwriting an object mid-download serves either the old or the new file, not a mixture.

Deletes are immediate: a tombstoned object returns `404` on the next request, on every node that has applied the delete.

## Error responses

The serve port returns plain-text bodies with these status codes:

| Situation | Status |
|-----------|--------|
| Unknown host / path outside every route | 404 |
| No route host match | 404 |
| Empty or traversal key | 400 |
| Transform parameters outside the whitelist | 400 |
| Object missing or tombstoned | 404 |
| Rate limited | 429 |
| Decode or encode failure | 500 |
| Internal storage failure | 500 |

## Health

`GET /health` and `GET /.neocdn/health` return JSON and bypass rate limiting:

```json
{"status":"ok","service":"neocdn-serve","version":"1.0.0","node_id":"node-1","uptime_s":42}
```
