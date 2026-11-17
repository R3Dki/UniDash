# Spec: cluster mode (plan items 72–77)

Part of [the Loki and Grafana plan](logs-and-grafana.md), phase 9. Built on 2026-11-14; what it does is in
[docs/cluster.md](../cluster.md) and [docs/organizations.md](../organizations.md).

One binary still runs everything by default; everything here is off until its flag or setting is used, and costs nothing while off.

Decided on 2026-11-14:

- Shared state is in **PostgreSQL**. Any instance may use it, and a cluster must.
- Instances find each other by **built-in gossip**. There's no etcd or Consul.
- Logs and chart history have **two storage modes, chosen by a setting**:
  - `local` (the default): each instance keeps what it stores, log streams are copied to several instances, and
    queries ask every instance and merge the answers. A cluster of a few Raspberry Pis needs nothing else.
  - `shared`: log chunks go to an S3-compatible bucket and their index and chart history go to PostgreSQL. Instances
    hold only the newest lines, so any of them can answer any query. This is Loki's design.
- **Organizations**: a user can belong to several, with a role in each, and switches between them from the menu.

## Starting an instance

Flags are needed before the state is read, so these are flags. Each one can also be set by its environment
variable.

| Flag | Env | Meaning |
|---|---|---|
| `-db URL` | `UNIDASH_DB` | PostgreSQL URL (`postgres://user:pass@host/db`). When set, the state lives there instead of `state.json`. |
| `-peers LIST` | `UNIDASH_PEERS` | Comma-separated `host:port` of other instances, or a DNS name whose addresses are all instances. When set, the instance is in cluster mode, which needs `-db`. |
| `-roles LIST` | `UNIDASH_ROLES` | `all` (the default) or some of `web,ingest,query,rules,compact`. |
| `-advertise URL` | `UNIDASH_ADVERTISE` | How other instances reach this one. The default is `https://<hostname>:<port>`, or `http://` without built-in HTTPS. |
| `-name NAME` | `UNIDASH_NAME` | This instance's name in the cluster. The default is the hostname. |

The cluster settings live in the shared state as `State.Cluster`. Admins change them in *Settings → Cluster*.

- `key`: a random secret made on first start, never sent to browsers. Instances sign every request to each other
  with it.
- `replicas`: how many ingesters keep each log stream. The default is 3, and the value is capped at the number of
  ingesters.
- `storage`: `local` or `shared`. `shared` needs object storage to be set up.
- `folderMax`: the most bytes of a server module's state folder that are copied to follow it; 0 means 64 MB.

## Requests between instances

Requests between instances use the main port, under `/api/cluster/…`.

- **Signing.** Every request carries three headers:
  - `X-Unidash-Peer`: the sender's name;
  - `X-Unidash-Time`: unix seconds;
  - `X-Unidash-Sig`: hex HMAC-SHA256 with the cluster key over `method \n path?query \n time \n hex sha256(body)`.

  A request that's more than 30 s off, or badly signed, gets 401.
- **Acting for a user.** A signed request may carry `X-Unidash-As: <user>` and `X-Unidash-Org: <id>`. The receiver
  then treats it as that user's request. These headers are believed only on signed requests. `X-Unidash-As: *` is
  the sending instance itself, for requests made with its own modules' keys, which only it knows.
- **TLS.** Each instance gossips the pin of its TLS certificate, inside the signed gossip. A connection to a peer
  must show that pin. The first contact with a seed checks the certificate it got against the pin in the seed's
  signed reply, which detects a man in the middle. Without built-in HTTPS (`-tls=false`), instances use the
  advertised `http(s)://` address as it is.

## Membership (gossip)

- **Rounds.** Every second, each instance POSTs `/api/cluster/gossip` to up to 3 random live members, and to a seed
  while it knows fewer members than seeds. The body is its whole member list: name, address, roles, pin, version,
  start time, incarnation, heartbeat, state, the server modules it can run, and its quota counts (see Quotas). The
  reply is the receiver's list.
- **Merging.** For each name, the higher (incarnation, heartbeat) wins.
- **Liveness.** A member whose heartbeat hasn't grown for 5 s is *suspect*, and after 15 s it's *dead*. Dead entries
  are dropped after an hour. An instance that stops cleanly gossips `left` first.
- **Seeds.** Seeds come from `-peers`. A DNS name is resolved again every 30 s.
- **The ring.** Ingesters, live or suspect, get 128 tokens each (the hash of `name#i`: fnv64a mixed by murmur3's
  finalizer, as plain fnv bunches short names up). `owners(key, n)` walks the ring clockwise from the hash of key and
  collects n distinct members. A log stream's key is `org \x00 labelKey(labels)`.
- **Leases.** Leases are rows in PostgreSQL, in `unidash_leases(name, holder, until)`. They're held for 15 s and
  renewed every 5 s, and the holder stops the work if it can't renew before `until`. An instance waiting for a lease
  tries again the moment it runs out, by the database's clock, and every 5 s. The leases are:
  - `rules`: alert rules, recording rules, routing, and shared compaction of history;
  - `compact`: retention and deletes in shared storage;
  - `module:<instance>`: one per server module instance.

  The member that wins rendezvous hashing over live `rules` members that can run the module tries to take a module's
  lease first. The others try only once the lease has expired, so a module never runs twice. The holder stops a module
  while a fifth of its lease is left, and a clean stop frees module leases only after that time, so the module's
  process is gone before another member starts it. A holder that isn't the first choice hands the module over once
  the first choice has been up for 30 s (`settleFor`): it stops it, copies its folder while still renewing the lease,
  and only then frees the lease the same way; once per incarnation of the first choice, so one that doesn't take it
  doesn't get it again. Folder copies, both ways, run on goroutines of their own (one per module, two in all), so
  placement never waits for one; a module starts once its folder is written back.

## Shared state (72)

- **The backend.** `store` gets a backend: the file (today) or PostgreSQL. Nothing that calls `update`/`view`
  changes.
- **Tables.** The state is saved in `unidash_state(org int, kind text, key text, doc jsonb, rev bigint, primary key
  (org, kind, key))`, with `doc` null meaning deleted. Revisions come from the `unidash_state_rev` sequence.
  - Rows come from reflection over `State`'s fields. Each map field (users, logins, agents, dashboards…) is a kind,
    with a row per entry. Every other field is a row of kind `settings`, keyed by its JSON name.
  - So a field added later needs no change here.
- **Writing.** `update(fn)` runs in a transaction:
  1. take `pg_advisory_xact_lock`;
  2. catch up on rows with a newer rev;
  3. run fn;
  4. write only the entries whose JSON changed, and delete the removed ones;
  5. `NOTIFY unidash_state`, then commit.

  If the commit fails, the whole state is read again.
- **Others' changes.** Each instance LISTENs, and also catches up every 10 s in case a notice was lost. Changes made
  by other instances go to `s.stateChanged(changes)`, which reacts:
  - dashboards: reload their viewers;
  - rules: store the new ones;
  - agents' settings: send them to connected agents;
  - instances: start or stop server modules;
  - login, history and object storage settings: apply them.
- **Moving in.** On first start with an empty database and a `state.json` present, it's imported, and the import
  is logged.
- **Files.** Dashboard backgrounds and uploaded modules (`backgrounds/`, `modules/`) are rows in
  `unidash_files(path, data bytea, rev)`, mirrored to the local data folder when they change.
- **Dashboard data.** Dashboard versions, snapshots and annotations move to PostgreSQL tables with the same
  columns. A small dialect layer (`?` → `$n`, upserts) keeps the SQL shared with SQLite.
- **Backups and restore.** Backups dump the `unidash_*` rows, and restore writes them back.

## Roles (73)

| Role | Does |
|---|---|
| `web` | The UI and API for browsers and programs |
| `ingest` | Agents connect, receivers listen, log streams are stored here |
| `query` | Runs queries and parts of other instances' queries |
| `rules` | Alert and recording rules, and server modules (scheduler, notify, data sources…) |
| `compact` | Retention and compaction in shared storage |

- **Forwarding.** An instance asked for something it has no role for forwards the request, signed and acting for
  the user, to a live member that has the role.
- **Agents.** An agent connecting to an instance without `ingest` gets 503 and a list of ingesters, which it adds to
  its server list.

## Live data across instances (75)

- **No directory.** Each instance keeps one SSE stream open to every other live member, `GET /api/cluster/stream`.
  It says which feeds and modules its viewers watch, the same set `hub.subscribe` gets, with
  `PUT /api/cluster/stream`; when that set changes it updates it (debounced 1 s).
- **What peers send.** Each peer sends only what it holds of that set: kept messages and status first, then live
  frames.
- **Mirrors.** The receiver publishes the frames into local mirror feeds, which record no history, no logs and no
  messages. A mirror goes 30 s after its last viewer.
- **Status.** A mirror is online while any member says its feed is online; the error shown is that member's. An
  agent moving to another member therefore never shows a false "offline".
- **Finding an agent.** Actions and other requests about an agent held elsewhere go to the member whose stream
  says the feed is online. If none says so, every member is asked (POST `/api/cluster/who?agent=`); for a server
  module, the holder of its lease. The request is forwarded signed and acting for the user, with
  `X-Unidash-Forwarded`: the receiver doesn't audit it (the sender did) or forward it again.
- **Server modules.** A server module runs on the holder of its `module:<instance>` lease, and its feed reaches
  the others the same way. Its `$UNIDASH_STATE` folder goes with it, in `unidash_source_files(source, path, part,
  data)`, each file in parts of up to 1 MB: the holder looks every second and copies the files whose size or time
  changed, and once more when the module stops, up to `folderMax` for the folder, and the next holder writes them
  back before starting it.
- **Agents in lists.** The agents and feed lists ask every member (GET `/api/cluster/agents`) which agents are
  connected to it, with their byte counts, addresses, latest info and manifests.

## Logs (74)

### Both modes

- **Distributing.** Any instance taking lines in (agents, receivers, push, `pipe`, tails) groups them by stream.
  Each stream's lines go to its `replicas` owners: appended locally, or sent with POST `/api/cluster/push` (gzip
  batches).
- **Quorum.** A write counts once ⌊replicas/2⌋+1 owners stored it. Agents' acks wait for that, so their spool keeps
  lines that didn't make it.
- **Querying.** The query engine doesn't change; only `streamsWhere` and `lines` learn about the cluster.
  - A querier gets matching streams from every ingester (POST `/api/cluster/streams`), merged by label set.
  - It gets their lines in time order (POST `/api/cluster/lines`).
  - It drops repeats from replicas by entry hash.
- **Splitting.** With more than one `query` member, the time parts of a long query (`logcache.go`'s `each`) are
  sent round-robin to them (POST `/api/cluster/query`) and merged as today.

### `local` mode

- **Storage.** Each ingester keeps its streams in its own `logs.sqlite`, as today.
- **Bucket.** Older chunks may still go to the bucket, under `<prefix>members/<name>/…`, so stream ids of different
  instances don't collide.

### `shared` mode

- **Ingesters.** A flushed head becomes a chunk held in `logs.sqlite`. Chunks go to the bucket and the chunk index
  (streams, labels, chunks with t0, t1, lines, bytes and token filter) to PostgreSQL. Ingesters keep only the head,
  held chunks and a disk cache.
- **Owners upload** (decided 2026-11-15), so each line is stored once:
  - Every 5 s, a stream's first live owner on the ring holds its head too, and sends every other live instance POST
    `/api/cluster/held` with the hashes (sha256 of time, line and fields, 8 bytes) of its held lines. Each holds its
    head and answers with the held lines the owner lacks and its last held chunk read. The owner uploads one chunk
    with all of them.
  - The chunk's row and, in the same transaction, a row of `unidash_log_covered` per instance (writer, its stream id,
    last held chunk id, that chunk's t1) go in. Each instance deletes its covered held chunks once the row is a minute
    (the query timeout) old, if the chunk's t1 still matches. No bucket reads.
  - Failover: the next live owner in ring order uploads at once if the owner is suspect, dead or gone; if a held
    chunk waits 30 minutes anyway, it takes over, the one after it waits an hour. Held chunks over a quarter of
    `maxLogStore` (1 GB without one) are uploaded as they are. These may store a line twice; reads drop repeats.
  - Chunks from before stay, one per copy, until retention removes them.
- **Queriers.** Streams come from the PostgreSQL index plus the ingesters' heads. Lines come from the bucket (through
  the chunk cache) plus the heads, with repeats dropped.
- **Retention.** Retention and deletes run on the `compact` lease holder.

## Chart history (74)

- **`local` mode.** The instance that takes in a feed's messages records them, as today. History reads (the history
  API and LogQL over history) ask every member and merge points by time bucket.
- **`shared` mode.** The history tables live in PostgreSQL, through the same dialect layer.
  - Module tables are `"unidash/<module>"`, with a `rowid` identity column; bools are `SMALLINT` 1 or 0.
  - The `rules` lease holder compacts them.
  - Switching to `shared` copies each instance's history in once (a row of `unidash_history_moved` per instance).
  - Backups don't hold the PostgreSQL history, and restores leave it alone: it's `pg_dump`'s job.
- **Both modes.** The module log (`_events`) and the availability log stay per instance, as they say what that
  instance saw; listing them asks every member (POST `/api/cluster/history/events` and `/availability`).

## Settings → Cluster

The page shows:
- each member: name, address, roles, state, last heard, version;
- each ingester's share of the ring;
- leases and their holders;
- the storage mode and replicas.

## Organizations (76)

- **Off by default.** Turning them on keeps everything as it is, in organization 1.
- **Users.** Users and logins are server-wide. Each user's permissions (edit, modules, actions, dashboards, groups,
  favorites, home) become per organization, plus *organization admin*. Server admins manage organizations.
- **Per organization.** Dashboards, folders, groups, playlists, library widgets, agents, server module instances,
  rules, recording rules, history settings, tokens, retention and limits each belong to one organization.
- **Feeds and logs.** Feeds and log streams carry their organization, and other organizations' are invisible.
- **The current organization.** Each request has one: the `org` cookie, the `X-Unidash-Org` header, or the
  organization a token belongs to. A switcher in the menu changes it.

## Quotas (77)

- **Limits.** Per organization and per user:
  - lines and bytes a second taken in;
  - streams;
  - stored bytes;
  - longest retention;
  - queries at once and per minute;
  - longest query range;
  - dashboards, users, agents and alert rules.

  0 means no limit.
- **Enforcement.** Limits are checked where lines come in, where queries run and where things are created, and the
  answer says which limit was hit.
- **In a cluster.** Each member gossips its counts: for each key with any, `[now, over the last minute]` of lines and
  bytes a second (`lines org 2`, `bytes user ann`) or of queries running and started (`org 2`). A member adds those of
  the other alive members heard from in the last 3 rounds to its own. A rate limit gives a member what the others
  leave, and at least the limit divided by the live members, so a busy one doesn't starve the rest. Queries passed
  on for a user count where they run.
- **Usage.** Usage is shown next to each limit in Settings, as the cluster's totals. Streams and stored bytes: in
  `local` mode every ingester's (GET `/api/cluster/kept`, cached 5 s) added up and divided by the copies
  (replicas, capped at the ingesters); in `shared` mode the PostgreSQL index's.
- **Retention.** In `local` mode each ingester applies an organization's retention, and keeps its stored bytes at
  its own times limit ÷ the cluster's total; in `shared` mode the `compact` lease holder deletes the index rows (their
  objects go through `_log_gone`). The streams limit counts the cluster's streams of
  the organization (counted in the background every 5 s, from the same numbers as usage) plus those new on the
  instance; past 90 % of it, the instance takes the cluster's stream list (`allStreams`) so existing streams go on.

## Tests

- **PostgreSQL.** PostgreSQL tests use `UNIDASH_TEST_PG`, a database URL, and skip without it. For development:
  `docker run -d --name unidash-pg -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=unidash -p 127.0.0.1:55432:5432 postgres:17-alpine`,
  then `UNIDASH_TEST_PG=postgres://postgres@127.0.0.1:55432/unidash`. Each test makes its own schema and drops it.
- **Several instances.** Tests start several `Server`s in one process on `httptest` servers, which gossip with
  each other.
- **Processes.** `TestClusterE2E` (`test/cluster_e2e_test.go`, Linux) runs the cluster as people do: it builds `unidash`,
  starts three `serve` processes with built-in HTTPS and two `agent` processes with every address and pin, checks
  live feeds, logs, a server source and actions across them over the HTTPS API, kills the busiest instance with
  SIGKILL, checks the failover, starts it again, and checks organizations. It runs with `UNIDASH_TEST_E2E=1` and
  `UNIDASH_TEST_PG`, needs UniDash-Modules (`UNIDASH_TEST_MODULES`, default the checkout beside this one), and
  takes about 50 seconds.
