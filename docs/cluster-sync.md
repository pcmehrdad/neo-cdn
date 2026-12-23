# Cluster Sync

NeoCDN is **multi-master**: every node accepts writes and can delete, and nodes converge on the same state without a leader. Replication covers **originals only**; derivatives are rebuilt locally on demand.

Standalone mode (`cluster.enabled: false`, or no peers) skips everything on this page: no sync listener, no push, no pull.

## Topology

```text
        ┌──────────────┐   /sync/apply  (push, PSK)   ┌──────────────┐
        │    node-a    │ ───────────────────────────▶ │    node-b    │
        │ api  serve   │                              │ api  serve   │
        │ sync :4103   │ ◀─────────────────────────── │ sync :4103   │
        └──────────────┘   /sync/changes (pull, PSK)  └──────────────┘
                            /sync/blob   (fetch, PSK)
```

Every node lists every other node in `cluster.peers`, with `cluster.advertise_url` naming its own sync base URL. Peers must be mutually reachable on the sync port.

## Protocol

| Endpoint | Method | Purpose |
|----------|--------|---------|
| `/health` | GET | Unauthenticated liveness and node id |
| `/sync/changes?since=<seq>&limit=<n>` | GET | Return this node's event log after `seq` |
| `/sync/blob?bucket=…&key=…` | GET | Stream the blob for a live object |
| `/sync/apply` | POST | Apply a single event pushed by a peer |

All `/sync/*` endpoints require the shared secret in `X-NeoCDN-PSK`. The comparison is constant-time. A missing or wrong secret returns `401`; an unset `sync_psk` on the serving node returns `503`.

### Push

After a local `PUT` or `DELETE` commits, the engine enqueues the event. Four worker goroutines drain the queue and `POST` it to every peer's `/sync/apply`. The push is best effort:

- A full queue drops the event rather than blocking the write path. The pull loop is what guarantees eventual delivery.
- Push carries `source_url` (this node's `advertise_url`) so the receiver knows where to fetch the blob. A `source_url` that matches no configured peer is ignored, which keeps the endpoint from being turned into an SSRF probe carrying the shared secret.

### Pull

A background loop runs immediately at startup and then every `cluster.pull_interval` (default 30s). For each peer:

1. Read the stored cursor for that peer from `sync_cursors`.
2. `GET /sync/changes?since=<cursor>&limit=200`, paging until `has_more` is false.
3. Apply events in order; advance and persist the cursor after each one.

Because the cursor only advances past events that were applied, an interrupted pull resumes exactly where it stopped.

### Applying an event

1. Skip if the event ID was already applied or originated locally (`applied_events` / `sync_events`).
2. Decode the payload into object metadata.
3. Take the per-object lock, then check whether the incoming version wins last-writer-wins.
4. For a `PUT`: fetch the blob from the source node and verify ETag and size before writing metadata. A mismatch deletes the fetched blob and fails the event, so corrupted bytes never become visible.
5. For a `DELETE`: write the tombstone **first**, and only then remove the local blob. A rejected delete therefore cannot strand a live object without its bytes.
6. Invalidate the derivative cache for that key and mark the event applied.

Poison events: after five consecutive apply failures for the same event ID, the event is marked applied and skipped so it cannot wedge a peer's cursor forever.

## Conflict resolution

Conflicts are resolved by **last-writer-wins on a version tuple**:

```text
(updated_at, origin_node_id)          # live object
(deleted_at, deleted_node_id)         # tombstone
```

The incoming version wins if its timestamp is newer, or if timestamps are equal and its node ID sorts higher (a deterministic tie-breaker). The comparison and the write happen in one conditional SQL statement, so two concurrent appliers cannot both pass the check and overwrite each other.

Consequences:

- **Later write wins, regardless of origin.** There is no merge; whole objects are replaced.
- **Clock skew corrupts ordering.** Every node must run NTP (see [Configuration](configuration.md#clock-requirements)).
- **Deletes are sticky only while they are the latest version.** A `PUT` with a newer timestamp legitimately resurrects a deleted key; an older in-flight `PUT` cannot.
- **Tombstoned rows are retained** in the metadata database. They are small and are what make deletes repliable to peers that were offline.

## Cursors and lag

Each node tracks, per peer, the highest event `seq` it has applied. `GET /ops/sync-status` compares that cursor against the peer's current head:

```json
{
  "node_id": "node-a",
  "mode": "cluster",
  "local_head": 1842,
  "in_sync": true,
  "peers": [
    {"id": "node-b", "sync_url": "http://node-b:4103", "cursor": 1740,
     "peer_head": 1740, "lag": 0, "reachable": true}
  ]
}
```

`in_sync` is true only when every peer is reachable and at zero lag. See [Operations](operations.md#sync-status).

## Convergence and failure behavior

- **Peer down.** Pushes fail silently (logged at debug). Once the peer returns, the pull loop catches up from the stored cursor.
- **Push lost.** The pull interval bounds how long a change takes to converge. Set it shorter if missed pushes must heal faster.
- **Partial transfer.** Blobs are staged to a temp file and verified before the rename, so an interrupted fetch leaves the previous object intact.
- **Concurrent write and apply on the same key.** Serialized by the shared per-object lock, so the blob on disk and the ETag in the database can never describe different bytes.
- **No quorum or split-brain handling.** This is an availability-first design: every node keeps accepting writes when isolated and resolves conflicts when it reconnects. Partitions can therefore surface as lost writes (the older one loses), not errors.

## What is not replicated

| Item | Reason |
|------|--------|
| Transactions | Writes are last-writer-wins per object; not a replicated log |
| Derivative cache | Regenerated locally on demand |
| Bucket metadata beyond existence | Buckets are created on demand when an event arrives for them |
| `applied_events`, `sync_cursors` | Per-node bookkeeping |
| `fs-resync` results | Each node reconciles its own disk |

## Sizing guidance

- A 3-node cluster is the tested shape. Each node holds a full copy of all originals, so storage is `nodes × dataset`. See `examples/cluster-3node/`.
- `pull_interval: 10s`–`30s` is the practical range. Below ~5s the pull overhead becomes noticeable on large event logs.
- Allow the sync port only from peer IPs at the firewall. There is no per-peer identity beyond the shared PSK.
