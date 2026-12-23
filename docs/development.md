# Development

## Requirements

- Go 1.27 or newer (see `go.mod`).
- Docker and Docker Compose, only for the container workflows.
- NTP-synchronized clock when testing cluster mode.

No cgo, no SQLite library, no system image codecs are required.

## Repository layout

```text
neo-cdn/
├── main.go                 # wiring, startup, multipart sweeper, graceful shutdown
├── internal/
│   ├── cache/              # derivative cache
│   ├── config/             # YAML loading, defaults, validation
│   ├── fsutil/             # durable mkdir and directory fsync helpers
│   ├── keylock/            # per-object mutexes
│   ├── meta/               # SQLite store, objects, LWW, sync log, multipart
│   ├── object/             # object service (put/get/delete/multipart)
│   ├── ops/                # fs-resync and sync-status
│   ├── pathutil/           # key and bucket canonicalization
│   ├── ratelimit/          # per-IP token buckets
│   ├── route/              # host + base_path matcher
│   ├── s3/                 # API listener, SigV4, S3 XML responses
│   ├── serve/              # public CDN listener
│   ├── server/             # HTTP server construction and shutdown
│   ├── storage/            # filesystem blob store and multipart staging
│   ├── syncsrv/            # sync listener and replication engine
│   ├── transform/          # image transform engine
│   └── version/            # build metadata
├── configs/                # example single-node and cluster configs
├── docs/                   # this documentation
├── examples/cluster-3node/ # per-host 3-node deployment example
├── online-test/            # PHP integration test for a live cluster
├── scripts/                # bootstrap checks and S3 smoke client
├── Dockerfile
├── docker-compose.yml
└── docker-compose.cluster.yml
```

## Build and run

```bash
make build            # static binary with version metadata
make run              # go run . --config configs/config.yaml
make test             # go test ./...
make test-race        # go test -race -count=1 ./...  (what CI runs)
make fmt vet
make help             # list all targets
```

Version metadata is injected at link time:

```bash
VERSION=1.2.3 COMMIT=abc1234 make build
./neo-cdn --version
```

Without it, a source build reports `dev` / `none` / `unknown`.

## Tests

The suite is standard `go test`, run under the race detector in CI. Test files sit next to the code they cover:

| Package | Focus |
|---------|-------|
| `internal/config` | Defaults, partial sections, validation failures |
| `internal/pathutil` | Canonicalization, traversal rejection, prefix stripping |
| `internal/route` | Host/port handling, longest-prefix matching |
| `internal/meta` | Object CRUD, LWW ordering, listing and pagination, tombstones |
| `internal/storage` | Blob write/read/delete, atomicity, multipart staging |
| `internal/s3` | SigV4 verification, payload hash binding, handler behavior, multipart integrity |
| `internal/serve` | Routing, transforms, rate limiting |
| `internal/transform` | Parameter parsing, sizing, decode bounds |
| `internal/syncsrv` | Event apply, push/pull behavior |
| `internal/ops` | fs-resync reconciliation, sync-status reporting |

Write tests against the real SQLite store using a temp directory; there are no mocks for the metadata layer.

## Local workflow

```bash
# 1. Start a node with the dev config
make run

# 2. Upload something (AWS CLI)
export AWS_ACCESS_KEY_ID=dev-access AWS_SECRET_ACCESS_KEY=dev-secret-change-me
export AWS_DEFAULT_REGION=us-east-1 AWS_EC2_METADATA_DISABLED=true
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./pic.jpg s3://mybucket/2024/pic.jpg

# 3. Fetch it publicly
curl -H 'Host: localhost' -o /tmp/out.jpg \
  'http://127.0.0.1:4102/myfiles/2024/pic.jpg?w=300&fit=cover'

# 4. Or use the SDK smoke client
go run ./scripts/s3smoke.go
```

Two-node cluster locally:

```bash
docker compose -f docker-compose.cluster.yml up --build
```

## CI

`.github/workflows/ci.yml` runs on every push and pull request to `main`:

1. `gofmt -l` (fails if anything is unformatted)
2. `go vet ./...`
3. `go test -race -count=1 ./...`
4. `CGO_ENABLED=0 go build -trimpath`
5. `govulncheck ./...`
6. Docker image build plus a `/health` smoke test asserting the injected version

Run the first four locally before opening a pull request:

```bash
make fmt-check vet test-race
```

## Release

Pushing a `vX.Y.Z` tag triggers `.github/workflows/release.yml`:

1. Verify job: format, vet, race tests.
2. GoReleaser publishes `neo-cdn_<version>_linux_{amd64,arm64}.tar.gz` archives with `LICENSE`, `README.md`, `CHANGELOG.md`, configs, and `scripts/bootstrap.sh`, plus `checksums.txt`.
3. A multi-arch image is pushed to `ghcr.io/pcmehrdad/neo-cdn` with tags `X.Y.Z`, `X.Y`, and `latest` (the moving tag is skipped for prereleases).
4. A smoke job pulls the exact released tag and asserts `/health` reports that version.

Changelog entries follow [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## Integration testing against a live cluster

`online-test/` contains a PHP script that exercises a 3-node cluster end to end: health, upload on one node, public retrieval from all three, a transform, an overwrite on a second node, a delete on a third, and the resulting `404` everywhere. See `online-test/README.md` for environment variables.

## Contributing guidelines

- Keep the inner packages free of HTTP concerns; handlers translate, services decide.
- Every write that touches both a blob and a row must take the per-object lock from `internal/keylock`.
- New S3 operations need matching error mapping and a test.
- Update the relevant page under `docs/` in the same change as a behavioral change.
