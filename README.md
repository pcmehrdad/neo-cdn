<p align="center">
  <img src="docs/neo-cdn.png" alt="NeoCDN" width="320">
</p>

<h1 align="center">NeoCDN</h1>

[![CI](https://github.com/pcmehrdad/neo-cdn/actions/workflows/ci.yml/badge.svg)](https://github.com/pcmehrdad/neo-cdn/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/pcmehrdad/neo-cdn)](https://github.com/pcmehrdad/neo-cdn/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/pcmehrdad/neo-cdn)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

Self-hosted **public CDN** with:

- **S3-compatible** management API (Signature V4)
- **Permanent public URLs** via per-node host + base-path routes
- **Multi-master sync** of originals (PSK), LWW overwrite, delete tombstones — or **standalone** (no sync port)
- **Image transforms** (`w`/`h`/`fit`/`q`) with local on-disk derivative cache
- Three ports when clustered: `api` / `serve` / `sync` (NeoFS-inspired)

Sibling project: [**NeoFS**](https://github.com/pcmehrdad/neo-fs) (private tokenized file distribution). NeoCDN is a **new** Go codebase — not a fork.

**WordPress plugin:** [`pcmehrdad/neocdn-media-offload`](https://github.com/pcmehrdad/neocdn-media-offload) (separate repo).

**Multi-node example:** [`examples/cluster-3node/`](examples/cluster-3node/README.md).

→ Documentation: [`docs/`](docs/README.md)  
→ Architecture: [`docs/architecture.md`](docs/architecture.md)  
→ Configuration: [`docs/configuration.md`](docs/configuration.md)

## Install

**Docker (GHCR, multi-arch amd64/arm64):**

```bash
docker pull ghcr.io/pcmehrdad/neo-cdn:latest
docker run -d --name neo-cdn \
  -p 4101:4101 -p 4102:4102 \
  -v "$PWD/data:/app/data" \
  -v "$PWD/configs/config.yaml:/app/config.yaml:ro" \
  ghcr.io/pcmehrdad/neo-cdn:latest
```

The image runs as UID/GID `1000` — `chown -R 1000:1000 data` first.

**Binary:** download `neo-cdn_<version>_linux_<arch>.tar.gz` from [Releases](https://github.com/pcmehrdad/neo-cdn/releases), then:

```bash
./neo-cdn --version
./neo-cdn --config configs/config.yaml
```

**From source:**

```bash
go install github.com/pcmehrdad/neo-cdn@latest
```

## Quick start

```bash
# Optional: verify NTP + config before first run
./scripts/bootstrap.sh configs/config.yaml

make run
# or: make compose-up
```

`GET /health` on every port reports `status`, `node_id`, and the build `version`.

### Standalone vs cluster

| Mode | Config | Ports |
|------|--------|-------|
| **Standalone** | `cluster.enabled: false` (or empty `peers`) | `api` + `serve` only |
| **Cluster** | peers + `sync_psk` + `advertise_url` | `api` + `serve` + `sync` |

Default `configs/config.yaml` is **standalone**. Demo cluster: `configs/cluster/node-*.yaml` + `docker-compose.cluster.yml`.

Ports publish on all interfaces; **restrict API/sync with the host firewall** (ops still requires localhost + `ops.token` when called). Production: allow sync `:4003` only from peer IPs.

### NTP (required for multi-master)

LWW uses wall-clock timestamps. Every node needs NTP/chrony.

```bash
# Debian/Ubuntu
sudo apt-get install -y chrony
sudo systemctl enable --now chrony
chronyc tracking   # Leap status should be Normal

timedatectl set-ntp true
timedatectl status   # "System clock synchronized: yes"
```

```bash
./scripts/bootstrap.sh configs/config.yaml
# or: make bootstrap
```

---

## AWS CLI — install, configure, copy files

NeoCDN’s management API is **path-style S3** on the **api** port. Use AWS CLI v2 (or any SigV4 S3 client).

### Install AWS CLI v2

**Linux (x86_64):**

```bash
curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-x86_64.zip" -o /tmp/awscliv2.zip
unzip -q /tmp/awscliv2.zip -d /tmp
sudo /tmp/aws/install
aws --version
```

**Linux (aarch64 / ARM):**

```bash
curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-aarch64.zip" -o /tmp/awscliv2.zip
unzip -q /tmp/awscliv2.zip -d /tmp
sudo /tmp/aws/install
```

**macOS (Homebrew):** `brew install awscli`  
**Windows:** [MSI installer](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html)

### Configure credentials (inline `export`)

Use `export` (not bare assignment) so the following `aws` commands see the keys:

```bash
export AWS_ACCESS_KEY_ID='blog-access'          # from s3.credentials.access_key
export AWS_SECRET_ACCESS_KEY='your-secret-here' # from s3.credentials.secret_key
export AWS_DEFAULT_REGION='us-east-1'
export AWS_EC2_METADATA_DISABLED=true           # avoid IMDS delays offline
```

Or one-shot (no `export` needed — vars apply only to that command):

```bash
AWS_ACCESS_KEY_ID='blog-access' \
AWS_SECRET_ACCESS_KEY='your-secret-here' \
AWS_DEFAULT_REGION='us-east-1' \
AWS_EC2_METADATA_DISABLED=true \
aws --endpoint-url http://127.0.0.1:4101 s3 ls s3://blogbucket/
```

Dev defaults: `dev-access` / `dev-secret-change-me`. Production: keys from the node’s `s3.credentials` (optionally bucket-scoped).

Optional named profile:

```bash
aws configure set aws_access_key_id blog-access --profile neo-cdn
aws configure set aws_secret_access_key your-secret-here --profile neo-cdn
aws configure set region us-east-1 --profile neo-cdn
```

**Important:** always pass `--endpoint-url` and use **path-style** addressing:

```bash
# AWS CLI v2
export AWS_ENDPOINT_URL=http://127.0.0.1:4101   # optional shorthand (CLI ≥2.13)

alias neo-cdn-s3='aws --endpoint-url http://127.0.0.1:4101 s3 --region us-east-1'
# If listings look empty or you get PermanentRedirect, also try:
#   aws configure set default.s3.addressing_style path
```

### Large files / multipart

NeoCDN supports S3 multipart upload, so the AWS CLI's automatic multipart path
for large files works without any client configuration:

```bash
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./big-video.mp4 s3://mybucket/media/big-video.mp4
```

Supported operations: `CreateMultipartUpload`, `UploadPart`, `ListParts`,
`ListMultipartUploads`, `CompleteMultipartUpload`, `AbortMultipartUpload`.

Parts are staged under `data/.neocdn/multipart/<uploadId>/` and only become an
object when the upload completes, so an interrupted upload is never publicly
visible. Abandoned uploads are reclaimed automatically after 24 hours; aborting
frees the parts immediately.

The completed object's ETag is the MD5 of the assembled bytes rather than the
S3 `<md5-of-part-md5s>-<n>` composite, which keeps it consistent with the ETags
used for the derivative cache, replication, and `fs-resync`.

Ensure `server.max_upload_size` is large enough for the biggest **part** you
send (the CLI defaults to 8 MiB parts).

### Copy a single file

```bash
# Local → NeoCDN (key = path after bucket)
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./photo.jpg s3://mybucket/2024/07/photo.jpg

# With Content-Type
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./photo.jpg s3://mybucket/2024/07/photo.jpg \
  --content-type image/jpeg

# Download back
aws --endpoint-url http://127.0.0.1:4101 s3 cp s3://mybucket/2024/07/photo.jpg ./photo-out.jpg
```

Public CDN URL (match a `routes[]` entry — Host + base_path):

```bash
curl -fsS -H 'Host: localhost' -o /tmp/out.jpg \
  'http://127.0.0.1:4102/myfiles/2024/07/photo.jpg'
# Transform:
curl -fsS -H 'Host: localhost' -o /tmp/thumb.jpg \
  'http://127.0.0.1:4102/myfiles/2024/07/photo.jpg?w=300&h=300&fit=cover'
```

### Sync a whole directory (mirror uploads)

```bash
export AWS_ACCESS_KEY_ID='blog-access'
export AWS_SECRET_ACCESS_KEY='your-secret-here'
export AWS_DEFAULT_REGION='us-east-1'
export AWS_EC2_METADATA_DISABLED=true

# Push a folder tree into the bucket
aws --endpoint-url http://127.0.0.1:4101 s3 sync ./my-media/ s3://mybucket/2024/07/ \
  --exclude "*.tmp" --exclude ".DS_Store"

# WordPress uploads example (path after uploads/ becomes the object key prefix)
aws --endpoint-url http://127.0.0.1:5101 s3 sync \
  /home/debian/dc-blog/src/blog/wp-content/uploads/2023/ \
  s3://blogbucket/2023/

# List
aws --endpoint-url http://127.0.0.1:4101 s3 ls s3://mybucket/2024/07/ --recursive

# Delete one object
aws --endpoint-url http://127.0.0.1:4101 s3 rm s3://mybucket/2024/07/old.jpg
```

WordPress-style keys (if `strip_prefixes` includes `wp-content/uploads/`):

```bash
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./pic.jpg \
  s3://mybucket/wp-content/uploads/2024/07/pic.jpg
# Stored/served as key: 2024/07/pic.jpg → /myfiles/2024/07/pic.jpg
```

### Copy into a **cluster** (multi-node)

Upload to **any** node’s API; peers pull/push originals via sync.

```bash
# Demo compose cluster
docker compose -f docker-compose.cluster.yml up --build -d

# Upload on node-a
aws --endpoint-url http://127.0.0.1:4101 s3 cp ./hello.txt s3://mybucket/hello.txt

# Wait a few seconds for sync, then fetch from node-b’s serve port
curl -fsS -H 'Host: localhost' http://127.0.0.1:4202/myfiles/hello.txt

# Or HEAD via node-b API
aws --endpoint-url http://127.0.0.1:4201 s3 ls s3://mybucket/
```

Production (from a trusted host / after firewall allows your IP):

```bash
aws --endpoint-url http://NODE_A_IP:4001 s3 sync ./site-uploads/ s3://mybucket/
```

### Alternative: drop files on disk + fs-resync

If you `cp`/`rsync` files straight into `./data/{bucket}/...` (bypassing S3):

```bash
# On the node
mkdir -p data/mybucket/2024/07
cp ./photo.jpg data/mybucket/2024/07/photo.jpg

docker exec -it neo-cdn_app curl -sS -X POST \
  -H "X-NeoCDN-Ops-Token: $NEOCDN_OPS_TOKEN" \
  'http://127.0.0.1:4101/ops/fs-resync?bucket=mybucket&prefix=2024/07/'
```

Prefer trailing `/` on directory prefixes. Docs: [`docs/operations.md`](docs/operations.md#fs-resync).

### Go smoke (no AWS CLI)

```bash
go run ./scripts/s3smoke.go
curl -H 'Host: 127.0.0.1' http://127.0.0.1:4102/myfiles/2024/sdk-smoke.txt
```

---

## Ops / fs-resync

```bash
curl -sS -X POST \
  -H "X-NeoCDN-Ops-Token: dev-ops-token-change-me" \
  'http://127.0.0.1:4101/ops/fs-resync?bucket=mybucket&prefix=2024/07/'
```

## Docker

```bash
make compose-up            # build locally from source
make docker-build          # ghcr.io/pcmehrdad/neo-cdn:latest with version metadata
make build-push            # multi-arch buildx push (TAG=v1.0.0 ./build-push.sh)

docker compose -f docker-compose.cluster.yml up --build
# node-a API :4101  serve :4102  sync :4103
# node-b API :4201  serve :4202  sync :4203
```

## Quick Mental Model

```text
WP / S3 client  --SigV4-->  :api   -->  ./data + SQLite
Browser         --GET---->  :serve -->  public path → object (± ?w=&h=)
Peer nodes      --PSK---->  :sync  -->  replicate originals only (cluster mode)
```

Example: key `2024/a.png` published as:

- `https://cdn-a.example.com/myfiles/2024/a.png`
- `https://cdn-a.example.net/custom/sample/2024/a.png`

## WordPress plugin

Lives in its own repo: [`pcmehrdad/neocdn-media-offload`](https://github.com/pcmehrdad/neocdn-media-offload).

Media → NeoCDN Offload: use **Save & Test connection** (saves then HeadBucket). Media Library has a **NeoCDN** column (Offloaded / Error / Local) and **Retry NeoCDN offload**. The client uses curl so the signed `Host` matches the request.

## Releases

Push a `vX.Y.Z` tag: CI runs gofmt/vet/`go test -race`, GoReleaser publishes linux amd64/arm64 archives, and the multi-arch image is pushed to `ghcr.io/pcmehrdad/neo-cdn` (`X.Y.Z`, `X.Y`, `latest`) and smoke-tested against the tag. See [CHANGELOG.md](CHANGELOG.md).

## License

[MIT](LICENSE)
