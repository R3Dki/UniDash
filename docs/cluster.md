# Running several instances

One UniDash instance runs everything and needs nothing else. This page is for when you want more than one: to keep
the state in a database, to survive a machine going down, or to spread a big load.

## PostgreSQL

Without it, an instance keeps its settings in `state.json` in its data folder. With PostgreSQL, the settings live in
the database instead: users and their sign-ins, dashboards, folders, playlists, library widgets, server sources,
agents, rules, tokens and every other setting, along with uploaded dashboard backgrounds and the dashboards'
versions, snapshots, annotations and incidents. Any instance may use it, and a cluster must. Several instances on one database
share all of it, and each sees the others' changes within a moment: a dashboard saved on one reloads for its viewers
on all of them.

Start the server with `-db URL` (or `UNIDASH_DB`), or with `-db-file FILE` (or `UNIDASH_DB_FILE`), a file holding the
URL. For the systemd service, keep the URL in a file only the service's user can read:

```bash
sudo install -m 600 -o unidash -g root /dev/null /etc/unidash/db.url
sudoedit /etc/unidash/db.url   # one line: postgres://unidash:secret@db.example.com:5432/unidash?sslmode=require
sudo systemctl edit unidash
```

and add:

```ini
[Service]
Environment=UNIDASH_DB_FILE=/etc/unidash/db.url
```

Don't put the URL with its password in `Environment=UNIDASH_DB=…` or on a command line: unit files and drop-ins can
be read by every user of the machine (`systemctl show unidash` prints them), and so can a command line (`ps`). Whoever
has the URL can read and change everything in the database, the cluster key included, and with that act as any user
on every instance. UniDash warns at start when the file can be read by everyone.

UniDash makes its tables on first start, all named `unidash_…` or `unidash/…`, so the user needs permission to create tables. Add
`search_path=NAME` to the URL to keep them in a schema of their own. Each instance still needs a data folder of its
own, which it locks: chart history (unless the cluster's [storage](#storage-modes) is shared), the log store, its HTTPS key, its backups and a copy of the backgrounds stay
there. It needs PostgreSQL 10 or newer.

Two instances on one database without `-peers` each run every server source and take their own agents. A cluster
(below) shares that work out.

**Moving an existing instance in.** Stop it, make an empty database, and start it with `-db`. On its first start
with an empty database, it copies in its `state.json`, its backgrounds, and the versions, snapshots, annotations and incidents
from `logdb.sqlite`, and logs `moved … into PostgreSQL`. `state.json` stays where it was, but isn't read or written
any more: starting without `-db` goes back to it, without the changes made since. More instances then start with
`-db` and an empty data folder. A database that already has settings is never overwritten by a `state.json`.

**Passwords.** `sudo -u unidash unidash passwd -db-file /etc/unidash/db.url -data DIR -user admin` sets a password in
the database (`-db URL` works too, but shows the URL to `ps`). The data folder must
not be in use by a running instance, but with `-db` any folder will do, such as a new empty one, so instances can
keep running: they all get the new password at once, and the user is logged out everywhere.

**Backups.** Each instance still makes its backups in its data folder, and with `-db` they hold what's in
PostgreSQL: the settings and backgrounds in `settings/`, the versions, snapshots, annotations and incidents inside the backup's
`logdb.sqlite`, where they'd be without it. Restoring writes them back to PostgreSQL, so every instance gets them. A
backup made before `-db` can be restored into PostgreSQL, and one made with it can be restored without. These
backups don't replace backing up the database itself, with `pg_dump`.

## A cluster

Instances started with `-peers` form a cluster: they find each other, share out the work, and take over from one
that goes down. A cluster needs PostgreSQL (`-db`); an instance started with `-peers` and without `-db` refuses to
start.

| Flag | Environment | Meaning |
|---|---|---|
| `-peers LIST` | `UNIDASH_PEERS` | Other instances, `host:port` separated by commas, or a DNS name whose addresses are all instances. Listing the instance itself is fine. A port left out is the instance's own. |
| `-roles LIST` | `UNIDASH_ROLES` | `all` (the default) or some of `web,ingest,query,rules,compact`; see [Roles](#roles). |
| `-advertise URL` | `UNIDASH_ADVERTISE` | How the other instances reach this one. The default is `https://<hostname>:<port>`, or `http://` with `-tls=false`. |
| `-name NAME` | `UNIDASH_NAME` | This instance's name in the cluster. The default is the hostname. Each instance needs its own. |

**Finding each other.** Every second, each instance tells up to three others what it knows about the cluster, and
they answer with what they know, so news spreads in a few seconds. One that isn't heard from for 5 seconds is
*suspect*, and after 15 seconds it's *dead*; one that stops cleanly says it's leaving first. Dead and departed
instances are forgotten after an hour. `-peers` is only where to start: an instance that knows fewer others than
there are peers asks one of them, and DNS names are looked up again every 30 seconds, so instances can come and go
behind one name.

**Talking to each other.** Instances talk over the main port, under `/api/cluster/`. Every request is signed with the
cluster key, which the first instance makes and keeps in the database; it's never shown or sent to browsers, and
backups don't hold it. The signature covers the method and path, the time, a one-time nonce, the body's SHA-256, the
instance the request is for, and the headers saying which user and organization it's for and where the user's
request came from. The receiver checks it before reading the body (which must then match it), takes each signature
only once, and refuses one meant for another instance, so a request seen on the wire can't be changed or sent again.
A request signed more than 30 seconds off the receiver's clock is refused, so keep the clocks right (NTP). Each
instance passes round the pin of its HTTPS key, and a connection to another instance must show that key. The first
contact with a peer checks the certificate it got against the pin in the peer's signed answer, which shows up anyone
in between; that first request, with this instance's list of members (their addresses, pins, roles and usage
counts), goes out before the check, so someone in between learns that list, but nothing more. With `-tls=false`,
instances use the `-advertise` address as it is: keep them on a private network, or give `https://` addresses with
certificates that check.

**A new cluster key.** If a copy of the database may have got out, *Make a new cluster key* under *Server settings →
Cluster* (`POST /api/cluster/key`, server admins) replaces the key. The instances take the new one from the database
within a second (10 at most). So that none is refused meanwhile, each instance goes on signing with the old key for
15 seconds after it sees the new one, and takes both for a minute; after that the old key is worthless. A key set in a
[provisioning](provisioning.md) file is changed in the file instead.

**Upgrading.** All instances of a cluster must sign the same way. UniDash 2026.11.17 changed it (the signature now
covers who a request is for, and the body is checked after the signature): instances from before refuse the newer
ones' requests and the other way round, so a cluster upgraded one instance at a time is split until the last one is
done, each side seeing the other as dead. Upgrade them all together: stop every instance, upgrade, start them again.
*Server settings → Cluster* names instances whose requests come signed the old way.

**Work done once.** Recording rules run on one instance at a time, the holder of the *rules* lease in the database.
When it dies, another instance with the `rules` role takes the lease over within 15 seconds, the moment it runs out;
after a clean stop, within a few seconds. Server sources, the scheduler's alerts among them, also run once in the
cluster: see [Where server sources run](#where-server-sources-run).

### Three Raspberry Pis

Three Pis, `pi-1`, `pi-2` and `pi-3`, and a PostgreSQL server on `db.lan` with an empty database. Install UniDash on
each as usual. On `pi-1` first, put `postgres://unidash:secret@db.lan/unidash` in `/etc/unidash/db.url` as
[above](#postgresql), run `sudo systemctl edit unidash`, add:

```ini
[Service]
Environment=UNIDASH_DB_FILE=/etc/unidash/db.url
Environment=UNIDASH_PEERS=pi-1.lan:8080,pi-2.lan:8080,pi-3.lan:8080
```

and `sudo systemctl restart unidash`: it moves its settings, with the admin password the installer printed, into the
database. Then do the same on `pi-2` and `pi-3`. Each takes its hostname as its name and advertises
`https://pi-1:8080` and so on, so the Pis must reach each other by those names; otherwise add
`Environment=UNIDASH_ADVERTISE=https://192.168.1.11:8080`. Within a few seconds *Server settings → Cluster* lists all
three as *alive*.

Browsers can open any of the three. Agents get all three addresses, with each Pi's pin (each Pi logs its own
`key pin for agents` on start):

```bash
sudo ./install.sh agent https://pi-1:8080,https://pi-2:8080,https://pi-3:8080 sha256/PIN1,sha256/PIN2,sha256/PIN3
```

(It asks for the agent's token.)

When `pi-2` is unplugged, the others mark it suspect, then dead; its agents move to the next address, and if it held
the rules lease another Pi takes it.

## Roles

Each instance does the work of its roles; by default, all of them.

| Role | Does |
|---|---|
| `web` | The UI, and the API for browsers and programs |
| `ingest` | Agents connect here, and log, span and profile pushes (`/loki/api/v1/push`, `/v1/logs`, `/v1/traces`, `/ingest`…) come here |
| `query` | Log, trace and profile queries: `/api/query…`, `/api/spans/…`, `/api/profiles/…`, and the Loki, Tempo and Pyroscope APIs (`/loki/api/…`, `/api/v1/…`, `/api/search…`, `/api/traces/<id>`, `/api/metrics/…`, Tempo's streaming gRPC, `querier.v1.QuerierService`) |
| `rules` | Recording rules, on the holder of the rules lease, and server sources, each on the holder of its lease |
| `compact` | Retention and compaction in shared storage, on the holder of the compact lease |

Any instance takes any request. One asked for something it has no role for passes it on to a live instance that has
the role, signed and as the same user in the same [organization](organizations.md), and sends the answer back, so a load balancer or one DNS name in front of all
of them works. The instance the request reached decides who the user is, proxy login included, from the address the
request came from; the one it's passed on to takes only that user, never the proxy's headers, and records the user's
address, not the passing instance's, in the audit log and the list of logins. A request without a login is passed
on with a body of at most 1 MB, sixteen at a time. An agent that connects to an instance without `ingest` gets the list of ingesters instead, adds them
to its server addresses and moves on to them (it asks again after it restarts). If no live instance has a role, its
requests get *503 no UniDash instance with the … role is up*: keep each role on at least two instances to ride out
one going down.

The three Pis above, split so the agents' traffic stays off the one people use:

```ini
# pi-1
Environment=UNIDASH_ROLES=web,rules
# pi-2 and pi-3
Environment=UNIDASH_ROLES=ingest,query,rules
```

Browsers opening `pi-2` still get the UI, from `pi-1`, and agents given `pi-1` move to `pi-2` and `pi-3`.

## Live data

A dashboard on any instance shows every feed live, wherever its agent is connected or its server source runs.

- **Streams between instances.** Each instance keeps a stream open from every other live instance
  (`/api/cluster/stream`), and tells it, within a second of a change, which feeds and modules its viewers watch:
  dashboards, and `/api/stream` readers like `unidash watch`. The other instance sends what it has of them: first
  its status of each feed and the messages it keeps, then new messages as they come.
- **Copies.** They go into copies of the feeds, which keep as many messages and record nothing: history, logs and
  module errors are recorded only where the feed comes from. A copy goes 30 seconds after its last viewer.
- **Online.** A feed shows online while any instance says it is, with that instance's error. An agent that connects
  to another instance before the first notices its old connection is gone doesn't show offline meanwhile.
- **Buttons and requests.** Actions, refreshes, reading a feed (`/api/feeds/…`) and asking an agent for its data go
  to the instance the agent is connected to, or where the server source runs, signed and as the same user, and its
  answer and errors come back as they are. The instance looks for it in the streams first; failing that, for an
  agent it asks every instance (`/api/cluster/who`), and for a server source it reads the lease. The instance the
  request came to puts it in the audit log; the one that ran it doesn't. An agent's settings page and saving its
  settings go there too, as its modules' manifests come from the agent.
- **Agents.** The agents list and the feed list ask every live instance which agents are connected to it, so an agent
  connected to any of them shows online, with that instance's address and byte count, and *on* the instance's name.
  An instance that doesn't answer within 2 seconds leaves its agents out.

## Where server sources run

Each server source (a module in *Server settings → Sources*, like the scheduler) runs on one instance with the
`rules` role at a time: the holder of its lease, `module:<name>`. Instances tell each other which server modules they
can run: those installed and not blocked by their policy. Rendezvous hashing over the live `rules` instances that can
run a source's module picks its first choice, so the sources spread over them, and only those of an instance that
comes or goes move. An instance that can't run a module is never a source's first choice. The first choice takes the
lease as soon as it's free; the others only once it has been free a few seconds. The holder stops a source while 3
seconds of its lease are left, so it's gone before another instance can take it. When the holder stops cleanly, its
sources start elsewhere within a few seconds; when it dies, within about 15. So the scheduler's alerts and rules fire
once per cluster, not once per instance. A device's push to a source ([Pushes from
devices](modules.md#pushes-from-devices)) may reach any instance: the one it reaches checks its key and passes it on
to the instance running the source, with a body up to *Largest message*.

**Coming back.** When an instance comes back, or joins, the sources it's the first choice for move to it once it has
been up for 30 seconds, so one that keeps restarting doesn't pull them back and forth: the instance running each one
stops it, copies its folder (below) while it keeps the lease, however long that takes, and frees the lease 3 seconds
after, for the first choice to take: so it starts there with all of the folder. If that one doesn't take it, another
does within about 15 seconds, and the source isn't handed to it again until it restarts.

**Its folder goes with it.** A source's `$UNIDASH_STATE` folder, where the scheduler keeps its alerts' states, is
copied into PostgreSQL (`unidash_source_files`) by the instance running it: within a second of a file changing, and
once more when the source stops there. Only the files whose size or time changed are copied, each in parts of up to
1 MB, so a big file needs no more memory than that. Copies run in the background, one at a time for a source and two
at a time in all, so a big or slow one doesn't hold up starting or moving other sources. The next instance to run it
writes the folder back before starting it, so alerts carry on instead of starting over or firing again. When an instance dies, what changed in its
last second is lost. A folder over *Largest source folder copied* (64 MB unless set under
[Settings → Cluster](#settings--cluster)) isn't copied, and the log says so: an instance the source moves to starts
with what it last got of it. Removing the source removes its copy.

## Storage modes

### Logs

In **local** storage (the default), each instance with the `ingest` role keeps the log streams it's given in its
own `logs.sqlite`, as a single instance does. A line can come in on any instance: from an agent, a push to
`/loki/api/v1/push` or `/v1/logs`, a receiver, a recording rule or the audit log. That instance applies the feed's
limits (lines a second, label combinations) once, and sends each stream's lines to the ingesters that keep it, the
stream's owners on the ring.

- **Copies.** *Copies of each log stream* (`replicas`, 3 by default) is how many ingesters keep each stream, at most
  as many as there are. A line counts as saved once more than half of them wrote it: 2 of 3, both of 2. Only then is
  an agent told its line is saved, and, with *safe* durability, a push to the instance answered (each ingester writes
  the line to its log, `logs.wal`, before it answers); when a line doesn't reach that many, the instance ends the
  agent's session, and the agent sends the line again from its spool, and a push gets an error to send again.
  Receivers get their answer at once, as with one instance.
- **Queries.** A query, a label list, a live tail or a log widget's recent lines ask every live ingester for its
  streams. Each ingester runs its part of a search or a chart on what it keeps, as a single instance does (it skips
  chunks without the words searched for, reads each chunk once, and counts lines by step), and sends back only its
  best lines, or its counts: the instance you're using keeps the best lines of all, each line once, or adds the
  counts up. Each stream is counted on one of its copies; the others only check they keep the same lines. A stream
  whose copies differ (a write that missed one, a stream that moved to another ingester) is counted from its lines,
  merged, as before; so are charts of the lines' values (`unwrap`, like `quantile_over_time`), and everything on an
  instance older than this. The instance you're using checks what you may see; the ingesters answer only the
  cluster's instances. A long chart runs in parts (*Rules → Query split*), which go in turn to the live instances
  with the `query` role; a search runs whole. A stream that's new shows up in queries within a second.
- **An ingester down.** Queries answer in full while each stream has a copy on a live ingester: with 3 copies, any 2
  can be down. Writing goes on while more than half of a stream's owners answer. With 2 copies, the streams of an
  ingester that stopped answering can't be written for the 15 seconds until it's *dead* and off the ring; agents
  keep those lines meanwhile and send them again.
- **Deletes** (`POST /api/query/delete`) run on every live ingester, and the number deleted counts each copy; an
  organization's administrator's reach only its streams. An ingester that's down keeps its copies: the delete says
  which, and should be run again once it's back.
- **Retention** and the size limit under *Rules* apply on each ingester, to what it keeps. So do an organization's
  [longest retention and stored bytes](organizations.md#in-a-cluster), with each ingester keeping its part of the
  stored bytes.
- **Object storage.** Chunks moved to the bucket go under `<prefix>members/<name>/`, so instances can share a bucket
  and their stream numbers never clash. Chunks moved before an instance joined a cluster keep their names, and are
  still read.

**Spans and profiles** ([docs/traces.md](traces.md)) are streams of the same store, so all of this holds for them: their
copies, quorum, queries, deletes and retention. Finding a trace asks every live ingester, and each reads only the
chunks whose trace id filter may hold it.

With **tail sampling** on ([docs/traces.md](traces.md#tail-sampling)), spans first go to the owner of their trace, the
first live ingester for `trace:<id>` on the ring, where the trace's spans wait and it's decided; its kept spans then
go to their streams' owners as above. The instance a span came in on answers its sender once the owner has it waiting
in its journal, synced to disk with *safe* durability. An owner that doesn't answer is passed over for the next one,
so a trace whose owner goes down (or that an instance joining takes over) while its spans come in may be decided
twice, a part on each. In either storage mode this holds the same, and *Settings → Traces* adds up every instance's
counts.

**Profiles sent whole** (Grafana Alloy's Go allocations, mutex and block profiles, [docs/profiles.md](profiles.md))
to UniDash's own port are kept as the difference from the series' profile before, so each series' last one is kept on
one instance, its owner: the first live ingester for `profile:<series>` on the ring. The instance a push comes in on,
whichever a load balancer picked, has the owner work out the difference, then stores it as any profile. An owner that
doesn't answer is passed over for the next one, whose first profile of the series only starts its count again.

**Losing an ingester for good** (a dead disk, say): 15 seconds after it stops answering it's off the ring, and its
streams get a new owner for new lines. Their older lines are on the other copies, but those lines have one copy fewer
from then on: UniDash doesn't copy them again. With 3 copies, losing one leaves at least 2 of everything; with 1,
what it kept is gone. A new instance in its place, under the same name or another, starts empty and takes its share
of new lines; queries still find the older ones where they are.

**Sizing.** Each ingester keeps about *copies ÷ ingesters* of all lines: 3 ingesters with 3 copies each keep
everything, 6 with 3 keep half. So disk per ingester is about *lines a day × days kept × copies ÷ ingesters*, at
the 5 to 10 times compression of chunks, and the store's limits under *Rules* (memory for recent lines, disk) apply
to each ingester. Each line also crosses the network once for each copy kept on another instance. On three Pis, 2
copies halve the disk each needs and survive one Pi down for queries; 3 copies survive it for writing too.

In **shared** storage, chunks are kept in the bucket and their index in PostgreSQL, so any instance reads every
line without the ingesters. It needs object storage set up (under *Logs*; any S3-compatible server, such as Garage
beside the cluster, set up as in the README), which every instance uses and whose endpoint and bucket stay set while
storage is shared, and the cluster's PostgreSQL, where UniDash makes the tables `unidash_log_streams`, `unidash_log_chunks`,
`unidash_log_covered`, `unidash_log_deletes`, `unidash_log_gone`, `unidash_log_moved` and `unidash_log_recompacted`. Lines come in and are
copied to a stream's owners as in local storage, with the same quorum. When a stream's recent lines become a chunk
(big enough, as old as *Chunk age* under *Rules*, quiet for a third of that, or memory short), each ingester keeping
it holds that chunk in its `logs.sqlite` until the stream is in the bucket.

**Each line is stored once.** Within 5 seconds, the stream's owner (the first of its owners on the ring that's
alive) asks every other live instance for the lines they hold of it and it lacks, such as a line that reached 2 of 3
copies without it, and uploads them with its own as one chunk under `<prefix>shared/chunks/<organization>/<day>/<stream>/`,
adding its row to the index. Instances compare lines by a hash first, so only missing lines cross the network. The
others then delete their held copies, a minute after the index shows them covered, so queries that already listed
them still find them. A line no newer than the stream's newest in the bucket, such as a copy that reached a replica
after the upload or a push sent again after a timeout, is looked for in the chunks around its time and left out if
it's there; newer lines need no look.

- **The owner down.** If the owner is suspect, dead or gone when a chunk is due, the next owner in ring order takes
  its place at once, with the same merge. If a held chunk waits longer than 30 minutes anyway (the owner is up but
  never uploads it), the next owner takes over; the one after that waits an hour. An instance holding chunks over a
  quarter of the store's size limit under *Rules* (1 GB without one) uploads its oldest as they are, so a broken owner
  can't fill its disk. These uploads leave out lines already in the bucket too; only two instances uploading a stream
  at the same moment may store a line twice, and reads drop the repeats.
- **Queries** read the chunks through the index and the bucket, via the instance's own cache, and ask the live
  ingesters for their recent and held lines only. Each line comes once: repeats are dropped as they're read. A
  search's ingesters find their own best lines, as in local storage; a chart merges every line, as a line can be
  stored twice in the bucket. Label lists, series, volume, stats, patterns, context and live tails work as in local
  storage, and the instance you're using checks what you may see.
- **An ingester down** leaves its chunks readable by every instance; only its recent and held lines are missing, and
  with 2 copies or more they're on another. **Lost for good**, it loses only lines that no other copy has: with 1
  copy, up to *Chunk age* of its streams (an hour with the server profile). A new instance in its place starts with
  none.
- **Deletes** are recorded in PostgreSQL, and queries leave their lines out at once. The live ingesters delete from
  their recent and held lines at once, and the holder of the *compact* lease rewrites or deletes the chunks within
  seconds, logging `applied the delete of …`. The number deleted counts only recent and held lines. An ingester
  that's down keeps its own: delete again once it's back. An organization's administrator's delete reaches only its
  own streams.
- **Retention** runs every 10 minutes on the holder of the compact lease, which deletes the chunks past each feed's
  time (for log lines, spans and profiles each), as its organization's history settings say, from the index, then
  their objects from the bucket.
  Organizations' longest retention and stored bytes
  ([limits](organizations.md#limits)) apply there too, every 10 minutes on the same instance. The size limit under
  *Rules* applies to each instance's own disk, not to the bucket. While no instance with the `compact` role is up,
  deletes and retention wait (queries still leave deleted lines out).
- **Recompaction.** Chunks are uploaded compressed for speed (LZ4) while their newest line is younger than *Fast
  chunks for* under *Rules* (six hours on a cluster node), as in local storage; every 10 minutes the holder of the
  compact lease rewrites those an hour older than that as smaller objects (deflate) and the old objects go. The hour's
  margin is for instances whose clocks disagree (keep them within an hour of each other); `unidash_log_recompacted`
  keeps how far it got.
- **Costs.** The bucket and the index hold each line once, whatever the copies. Chunks uploaded before UniDash did
  this hold a line once per copy until retention removes them, and count that often in stats meanwhile. PostgreSQL
  has a row for each chunk and stream, a few hundred bytes. A chunk read that isn't in the instance's cache is
  downloaded. Each ingester's disk holds its recent lines (in its log, up to *Chunk age* of them) and held chunks,
  usually a few minutes' worth. Owners upload in the background, a stream at a time, so a slow bucket holds up
  uploads but not writing.
- **Backups** don't hold the chunks or their index: back up the bucket, and the database with `pg_dump`.
- **Spans and profiles** are stored the same way. The index keeps each span chunk's trace id filter
  (`unidash_log_chunks.filter`), so finding a trace downloads only the chunks that may hold it; for a log chunk it's
  a filter of its lines' words and ids, so a search for an id does the same.

**Switching to shared** (*Settings → Cluster*): each instance copies the chunks in its `logs.sqlite`, those it moved
to the bucket included, into shared storage once, as soon as it learns of the change or on its next start. It then
deletes them from `logs.sqlite` and logs `log store: copied this instance's chunks into shared storage: … chunks`. If
the copy fails, it logs why, keeps answering for those chunks itself, holds new ones too without uploading, and
tries again on its next start. A delete made
while an instance copies may miss the chunks it copies afterwards: delete again once the copy is logged.

**Switching back to local** is refused while shared storage holds chunks, since local storage doesn't read them and
they'd drop out of queries. Retention empties it in time (a shorter time kept hurries it); then the switch goes
through, and switching to shared again later copies again.

### Chart history

In **local** storage, each instance keeps the history of the feeds whose messages it takes in, in its own
`logdb.sqlite`, and compacts it as a single instance does. A chart, its list of fields, and a log query over history
(like `| unwrap cpu`) ask every live instance and add up their answers, so a feed whose agent moved to another
instance shows one unbroken history: the averages, minimums, maximums and counts of its points come out as if one
instance had kept it all. An instance that's down meanwhile leaves its part out. The instance you're using checks
what you may see; the others answer only the cluster's instances.

In **shared** storage, the history (each module's table, the compressed points, and which module saved each feed)
is in PostgreSQL, in `unidash_points`, `unidash_feeds` and a `unidash/<module>` table per module, so any instance
reads all of it without asking the others. The holder of the rules lease compacts it. A table or column one
instance adds is seen by the others within 10 seconds.

**Switching to shared** copies each instance's history into PostgreSQL once, as soon as it learns of the change
(or on its next start, if that failed), and it logs `history: copied this instance's history into PostgreSQL`.
Instances copying at once take turns. The copy stays in `logdb.sqlite`, unused: switching back to local goes back to
it, without what was saved in PostgreSQL meanwhile, which stays there. Messages arriving during the switch aren't
saved.

**What each instance keeps.** The module log (when modules failed and worked again) and the availability log stay
in each instance's `logdb.sqlite` in both modes, as they say what that instance saw. Their lists ask every instance;
the others' own starts and stops show as *server* and the instance's name.

**Backups.** In shared storage, an instance's backups don't hold the history that's in PostgreSQL, and restoring one
leaves that as it is: back it up with `pg_dump`, as the rest of the database. The backups still hold the instance's
module and availability logs, and restore them.

### Records

Modules' [records](modules.md#records) are in PostgreSQL in both storage modes, as dashboard versions and annotations
are, in a `unidash_rec/<module>/<table>` table per module table, so any instance reads and writes them, whichever
holds the feed's agent or runs its source. After a write, the instance that took it tells the feed's viewers on every
live instance to read the table again. A table or column one instance adds is there for the others at once. Backups
copy the records into their `logdb.sqlite`, and restoring one puts them back in PostgreSQL for every instance.

## Settings → Cluster

In cluster mode, admins find *Server settings → Cluster*. It shows:

- **Instances**: each one's name, address, roles, state (*alive*, *suspect*, *dead* or *left*), when it was last heard
  from, and its UniDash version. *(this one)* marks the instance the browser is talking to. Above them, a warning
  names any instance whose requests came signed the way UniDash before 2026.11.17 signed them in the last 10 minutes:
  upgrade it (see *Upgrading* under [A cluster](#a-cluster)). Anyone can send a request claiming a name, so it's a
  reason to look, not proof.
- **Ring**: the part of the log streams each live ingester is the first to keep. Each ingester has 128 points on a
  ring, and a stream belongs to the ingesters at the first points after its hash, so the parts are about even and
  only the streams of an ingester that comes or goes move.
- **Leases**: each lease, the instance that holds it, and until when; `module:<name>` is a server source's.
- **Storage** and **Copies of each log stream**, which apply to the whole cluster: see
  [Storage modes](#storage-modes). Shared storage needs object storage set up first. The copies are capped at the
  number of ingesters.
- **Largest source folder copied**: how big a server source's folder may be and still go with it to another
  instance; see [Where server sources run](#where-server-sources-run).

The cluster key isn't shown here or anywhere else; *Make a new cluster key* replaces it (see *A new cluster key*
under [A cluster](#a-cluster)). Backups don't hold it, and a restore keeps the running cluster's key.
