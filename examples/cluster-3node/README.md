# NeoCDN 3-node cluster example

Per-host stacks for a multi-master NeoCDN cluster. Each `node-*` folder is
deployed on its own host. All values are placeholders — replace them before use.

| Node | Host (placeholder) | Public CDN (placeholder) |
|------|--------------------|--------------------------|
| a | `203.0.113.10` | `https://cdn-a.example.com/` |
| b | `203.0.113.11` | `https://cdn-b.example.com/` |
| c | `203.0.113.12` | `https://cdn-c.example.com/` |

Ports (host and container): `4001` api · `4002` serve · `4003` sync.

## Before going live

Set the same values on **every** node:

- `s3.credentials[].access_key` / `secret_key`
- `cluster.sync_psk` (e.g. `openssl rand -base64 36`)
- `ops.token`

Set per node: `node.id`, `routes[].host`, `cluster.advertise_url`, `cluster.peers[]`.

Every node needs NTP (chrony) — LWW conflict resolution uses wall-clock timestamps.
Run `../../scripts/bootstrap.sh node-X/configs/config.yaml` to verify.

## Deploy (on each node)

```bash
cd examples/cluster-3node/node-X
cp example.env .env
mkdir -p data && chown -R 1000:1000 data
docker compose pull
docker compose up -d
```

- Reverse proxy (TLS): `cdn-X.example.com` → `http://127.0.0.1:4002`
- Restrict `:4001` (S3 API + `/ops`) with the host firewall.
- Allow `:4003` (sync) only from peer IPs.

## Re-index after manual changes under `./data`

```bash
docker exec -it neo-cdn_app curl -sS -X POST \
  -H "X-NeoCDN-Ops-Token: <OPS_TOKEN>" \
  'http://127.0.0.1:4001/ops/fs-resync?bucket=mybucket&prefix=2024/07/'
```

See [`docs/operations.md`](../../docs/operations.md#fs-resync).

## Upload with AWS CLI

```bash
export AWS_ACCESS_KEY_ID=<ACCESS_KEY> AWS_SECRET_ACCESS_KEY=<SECRET_KEY> AWS_DEFAULT_REGION=us-east-1
aws --endpoint-url http://127.0.0.1:4001 s3 sync ./uploads/ s3://mybucket/
```
