# NeoCDN online cluster test

PHP integration test against a live 3-node NeoCDN cluster
(e.g. [`examples/cluster-3node`](../examples/cluster-3node/README.md)).

## What it checks

1. Health on all nodes (`:4001/health`)
2. S3 PUT on **node-a**
3. S3 HEAD / GET / ListObjectsV2 on node-a
4. Public CDN sync → **a/b/c** same bytes
5. Image transform `?w=120` (if sample is an image)
6. Overwrite on **node-b** → LWW sync
7. DELETE on **node-c** → serve **404** everywhere
8. Missing key → **404** (no on-demand peer fetch)

## Run

Needs PHP CLI + curl extension and network access to the three nodes.

```bash
cd online-test

export NEOCDN_NODE_A_HOST=203.0.113.10
export NEOCDN_NODE_B_HOST=203.0.113.11
export NEOCDN_NODE_C_HOST=203.0.113.12
export NEOCDN_ACCESS_KEY=<ACCESS_KEY>
export NEOCDN_SECRET_KEY=<SECRET_KEY>

php full-test.php          # uses sample.jpg
php full-test.php my.jpg
```

## Optional env

| Variable | Default | Purpose |
|----------|---------|---------|
| `NEOCDN_NODE_{A,B,C}_URL` | `http://<host>:<serve_port>` | Public CDN base (e.g. `https://cdn-a.example.com`) |
| `NEOCDN_API_PORT` | `4001` | S3 API port on every node |
| `NEOCDN_SERVE_PORT` | `4002` | Serve port when no public URL is set |
| `NEOCDN_BUCKET` | `mybucket` | Target bucket |
| `NEOCDN_REGION` | `us-east-1` | SigV4 region |
| `NEOCDN_OBJECT_PREFIX` | `wp-content/uploads/` | Must match server `strip_prefixes` |
| `NEOCDN_WAIT_SECONDS` | `60` | Max wait for sync convergence |
| `NEOCDN_POLL_MS` | `1000` | Poll interval while waiting |
