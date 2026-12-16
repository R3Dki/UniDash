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

Off-site copies (README, *History and backups*) are set once for all instances. In a cluster only the holder of the
`offsite` lease copies, its own newest backup, which with `-db` holds the shared settings; if it stops, another
instance takes the lease and copies its own. Instances on one database without `-peers` each copy theirs into the
same prefix, side by side (a backup's name is its time, to the second), and the bucket's limit counts them together.
Any instance can restore a copy.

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
| `-vip ADDR/LEN` | `UNIDASH_VIP` | A [floating address](#the-floating-address) the instances share. |
| `-drain DURATION` | `UNIDASH_DRAIN` | How long a stop [drains](#draining): 15 seconds by default. |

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

Browsers can open any of the three (for one address that always reaches a live one, see [One address for the
cluster](#one-address-for-the-cluster)). Agents get all three addresses, with each Pi's pin (each Pi logs its own
`key pin for agents` on start):

```bash
sudo ./install.sh agent https://pi-1:8080,https://pi-2:8080,https://pi-3:8080 sha256/PIN1,sha256/PIN2,sha256/PIN3
```

(It asks for the agent's token.)

When `pi-2` is unplugged, the others mark it suspect, then dead; its agents move to the next address, and if it held
the rules lease another Pi takes it.

## One address for the cluster

Any instance takes any request ([Roles](#roles)), so all a cluster still needs is one address that always reaches a
live instance. There are three ways to get it, which work together: a **floating address** that the instances move
between themselves (built in, for a LAN), a **load balancer** in front, or **DNS** with every instance's address.
Planned stops [drain](#draining) first, so nobody notices them.

### The floating address

The instances share one more IP address, like `192.168.1.50`. One instance holds it at a time; when it dies the
address moves to another within about 8 seconds, and when it stops or drains, within a second or two. Browsers and
agents use that address and never need to know which instance answers.

| Flag | Environment | Meaning |
|---|---|---|
| `-vip ADDR/LEN` | `UNIDASH_VIP` | The floating address with its prefix length, like `192.168.1.50/24` or `fd00::50/64`. Give every instance that may hold it the same one. Needs `-peers` and Linux. |
| `-vip-role ROLE` | `UNIDASH_VIP_ROLE` | The role an instance needs to hold it: `web` (the default), or another. An instance without it refuses to start with `-vip`. |
| `-vip-socket PATH` | `UNIDASH_VIP_SOCKET` | Where the helper (below) listens: `/run/unidash-vip/vip.sock` by default. |

**Who holds it.** The live instances started with the same `-vip` stand for it, and the one with the lowest name is
the first choice. Holding it takes its lease, `vip:<address>`, in PostgreSQL, like the rules lease but shorter: it
lasts 6 seconds and is renewed every 2. When the holder dies, its lease runs out and the next instance takes it, so
the address moves within about 8 seconds. When it stops or drains, it takes the address off and frees the lease at
once, and the next takes it within a second or two. An instance with a lower name that comes back gets the address
once it has been up 30 seconds (once for each start of it, so one that can't take it doesn't pull it back and forth),
with a gap of a few seconds while it moves. The instance that took it says so in its log, `cluster: this instance
holds the floating address …`, and in the audit log (*Took the floating address … on pi-1 (eth0)*, and *Gave up …*
with the reason).

**Two holders can't happen.** The lease in the database decides, never the instances' view of each other:

- *The holder loses the database* but still sees the others: it can't renew its lease, takes the address off while
  2 seconds of the lease are left, by its own clock counted from before it last asked, and only then does the
  database let another instance take the lease.
- *The holder loses the others* but still reaches the database: they think it's dead, but its lease is still
  renewed, so none of them can take it. It keeps the address.
- *The holder hangs* (stuck, or out of memory): every second it tells the helper how long it may keep the address,
  a little less than its lease has left, and the helper takes it off when that runs out, before another instance
  can take the lease. If the server dies, its connection to the helper goes, and so does the address.
- *An instance can't reach the database* at all: it doesn't stand for the address meanwhile, so the others don't
  wait for it.
- *The database is down for everyone*: nobody can hold the lease, so the address is on no instance until it's back.
  The cluster can't work without its database in any case.
- *A machine freezes whole* (a paused VM): its helper freezes too. The next instance takes the address after the
  lease, and announces it; when the frozen one wakes, its helper's time has run out and it takes the address off
  at once, but may answer for it for a moment.

The instances' clocks don't matter for this: the database's clock says when a lease ran out, and each instance
counts its own time from before it asked.

**The helper.** Putting an address on an interface and announcing it needs root (`CAP_NET_ADMIN` and
`CAP_NET_RAW`), and the server runs as its own unprivileged user. So a small helper, `unidash vip-helper`, runs as
root in a unit of its own and does only this: it puts on and takes off the one address, on the one interface, named
on its own command line in its root-owned unit file, never any the server names. The server reaches it on a unix
socket only root and the `unidash` group can use (`/run/unidash-vip/vip.sock`, 0660, in a folder 0750), and says
two things: *up, for so many milliseconds*, and *down*. The helper answers with the address and interface it holds,
and the server refuses to go on when that isn't its `-vip`. When it puts the address on, it sends a gratuitous ARP
(IPv4) or an unsolicited neighbour advertisement (IPv6) three times, a second apart, so switches and neighbours send
the traffic to it at once; IPv6 addresses skip duplicate address detection, to be usable at once. It talks to the
kernel over netlink itself, so it needs no `ip` command. When it starts, and when it stops, it takes the address
off. An instance whose helper doesn't answer, or holds another address, doesn't stand for the address for 30
seconds, and *Server settings → Cluster* shows why.

Install it on each instance that may hold the address, with the server:

```bash
sudo VIP=192.168.1.50/24 VIP_INTERFACE=eth0 ./install.sh server
sudo systemctl edit unidash
```

and add, with the cluster's other settings:

```ini
[Service]
Environment=UNIDASH_VIP=192.168.1.50/24
```

`install.sh` writes `/etc/systemd/system/unidash-vip.service`, which runs
`unidash vip-helper -vip 192.168.1.50/24 -interface eth0 -group unidash` with only `CAP_NET_ADMIN`, `CAP_NET_RAW`
and `CAP_CHOWN` (for the socket), and `uninstall.sh server` removes it. To change the address or the interface,
run `install.sh` again with the new ones.

**Choosing the address.** A free address in the instances' own network, outside the DHCP server's range, with the
network's prefix length (`/24`, as the interface has) or `/32`. All instances that stand for it must be on the same
network segment (the same VLAN): the address moves by ARP, which doesn't cross routers. Cloud networks (AWS, GCP,
Azure, most VPS providers) ignore ARP announcements: use their load balancer instead. Switches with dynamic ARP
inspection or port security must allow the address on each instance's port. It works on Linux only; elsewhere, use a
load balancer or DNS.

**HTTPS and pins.** Each instance makes its own HTTPS key, so whoever uses the floating address meets a different
key after it moves: browsers warn again, and an agent given the floating address with one pin refuses the other
instances. Either give agents the instances' own addresses with their pins, as in [Three Raspberry
Pis](#three-raspberry-pis) (they fail over by themselves, and the floating address is for browsers), or give every
instance the same key: before an instance's first start, copy `tls.key` and `tls.crt` from the first instance's
data folder into its own (owned by `unidash`, `tls.key` mode 600). Then every instance has the same pin, and agents
need only that one. `-advertise` and `-peers` stay each instance's own address, never the floating one.

*Server settings → Cluster* shows the address, which instance holds it, on which interface and since when, and the
instances standing for it, lowest name first.

### A load balancer in front

Any load balancer works, with these settings:

- **Health check** `GET /ready`, which answers `200 ready` with no login, and `503` while the instance
  [drains](#draining). Each instance answers for itself, also one without the `web` role. Check every 2 seconds or
  so, and take an instance out after 2 failures: the draining instance gives load balancers 5 seconds to notice.
- **No sticky sessions.** Logins are kept in PostgreSQL, so a browser logged in through one instance is logged in
  on all of them. Requests for a feed (its actions, its terminal and what's typed into it) go to the instance its
  agent is connected to or its source runs on, whichever instance the load balancer picked.
- **Long streams.** Dashboards follow `/api/dashboards/{slug}/events` and the log explorer's live view
  `/api/query/tail` (server-sent events), programs `/api/stream` (JSON lines), agents keep `POST
  /api/agent/connect` (a streamed answer) and `POST /api/agent/upload` (a request body streamed for as long as the
  agent is connected) open, and a terminal is a streamed answer to `POST /api/feeds/…/terminal/…`, with what's
  typed sent in short requests of their own. Each sends something at least every 25 seconds, so an idle timeout of
  a minute is enough, but a long one (an hour) costs nothing. Don't buffer requests or answers, and talk HTTP/1.1
  or newer to the instances. No WebSockets are used.
- **TLS** either ends at the load balancer, which then holds the certificate browsers see (a real one, so they don't
  warn), or passes through it to the instances (TCP mode), which then show their own. Ending it there, the load
  balancer talks to the instances over HTTPS without checking their self-signed certificates (they're on your
  network), or over plain HTTP with `-tls=false` on a private network (see *Talking to each other* in [A
  cluster](#a-cluster): instances then talk plain HTTP among themselves too). Passing it through, agents and
  browsers meet each instance's own key, as with the floating address: give agents the instances' addresses, or
  every instance the same key. Either way, `-advertise` and `-peers` are each instance's own address: instances
  talk to each other directly, never through the load balancer.
- **Clients' addresses.** Behind a load balancer that ends TLS, UniDash sees the load balancer's address. List it
  under *Server settings → Login → Trusted proxy addresses*, and the load balancer's `X-Forwarded-For` then counts
  for slowing password guessing ([security.md](security.md)); the audit log still shows the load balancer's
  address. It must also pass the `Host` header on as the browser sent it, and set `X-Forwarded-Proto`. Passing TLS through, UniDash sees only the load
  balancer's address (it doesn't read the PROXY protocol).

**HAProxy**, ending TLS, the instances on their own HTTPS (`/etc/haproxy/haproxy.cfg`):

```
defaults
    mode http
    timeout connect 5s
    timeout client 1h
    timeout server 1h
    timeout tunnel 1h

frontend unidash
    bind :443 ssl crt /etc/haproxy/unidash.pem
    bind :80
    http-request redirect scheme https unless { ssl_fc }
    http-request set-header X-Forwarded-Proto https
    option forwardfor
    default_backend unidash

backend unidash
    option httpchk
    http-check send meth GET uri /ready
    http-check expect status 200
    default-server check inter 2s fall 2 rise 2 ssl verify none
    server pi-1 192.168.1.11:8080
    server pi-2 192.168.1.12:8080
    server pi-3 192.168.1.13:8080
```

Passing TLS through instead, the frontend and backend are `mode tcp`, the frontend `bind :443` without `ssl crt`
and without the `http-request` and `forwardfor` lines, and the servers
`server pi-1 192.168.1.11:8080 check check-ssl verify none`, with the same `option httpchk` lines.

**Caddy**, with a certificate of its own for the name (`Caddyfile`):

```
unidash.example.com {
    reverse_proxy 192.168.1.11:8080 192.168.1.12:8080 192.168.1.13:8080 {
        transport http {
            tls
            tls_insecure_skip_verify
        }
        health_uri /ready
        health_interval 2s
        health_status 200
        lb_try_duration 5s
        flush_interval -1
    }
}
```

Caddy passes on the `Host` header and sets `X-Forwarded-For` and `X-Forwarded-Proto` by itself, and streams
request bodies. Without `transport http { tls … }`, with the instances on `-tls=false`, it talks plain HTTP.

**nginx**:

```nginx
upstream unidash {
    server 192.168.1.11:8080 max_fails=1 fail_timeout=10s;
    server 192.168.1.12:8080 max_fails=1 fail_timeout=10s;
    server 192.168.1.13:8080 max_fails=1 fail_timeout=10s;
    keepalive 16;
}

server {
    listen 443 ssl;
    http2 on;
    server_name unidash.example.com;
    ssl_certificate     /etc/nginx/unidash.crt;
    ssl_certificate_key /etc/nginx/unidash.key;

    location / {
        proxy_pass https://unidash;
        proxy_ssl_verify off;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_request_buffering off;
        client_max_body_size 0;
        proxy_read_timeout 1h;
        proxy_send_timeout 1h;
        proxy_next_upstream error timeout http_502 http_503;
    }
}
```

`proxy_request_buffering off` matters: without it nginx waits for the end of an agent's upload, which never
comes. The free nginx doesn't poll `/ready` (only nginx Plus has active health checks): it notices an instance is
gone when it stops answering, and tries the next. A draining instance still answers until it stops, so with nginx
the drain's wait is only for requests to finish.

**keepalived** puts a floating address in front instead of the built-in one, on two load balancers or on the
instances themselves (`/etc/keepalived/keepalived.conf`; `priority 101` on the preferred one):

```
global_defs {
    enable_script_security
    script_user nobody
}

vrrp_script unidash_ready {
    script "/usr/bin/curl -fsk -m 2 https://127.0.0.1:8080/ready"
    interval 2
    fall 2
    rise 2
}

vrrp_instance unidash {
    state BACKUP
    interface eth0
    virtual_router_id 51
    priority 100
    advert_int 1
    virtual_ipaddress {
        192.168.1.50/24
    }
    track_script {
        unidash_ready
    }
}
```

On the instances, it also moves the address away from one that drains. Unlike the built-in address, keepalived
decides by VRRP between the machines, not by a lease in the database, so two machines that can't hear each other
both hold the address until they can; give each pair its own `virtual_router_id`.

**DNS** with every instance's address under one name (`unidash.lan` with three A records) needs nothing else:
browsers try the next address when one refuses the connection, as a stopped instance does. One that's down without
refusing (unplugged) makes them wait for a timeout first, so it's the plainest way but not the quickest. Keep the
time to live short (60 seconds). Agents are better given the addresses themselves, with each one's pin, as above.

### Draining

On `SIGTERM` (`systemctl stop` or `restart`, `docker stop`), or *Drain* on an instance under *Server settings →
Cluster* (`POST /api/cluster/drain?name=NAME`, server admins), an instance hands its work over before it stops:

1. At once, `GET /ready` answers `503 draining`, so load balancers stop sending it new requests. In a cluster, it
   takes the floating address off and frees its lease, frees its other leases (rules, compact, off-site copies),
   and tells the others it's leaving: they stop passing it requests and take its work over (its server sources go
   to their next choice once that has been up 30 seconds, or else when it stops).
2. After a third of `-drain` (`UNIDASH_DRAIN`, 15 seconds by default, so 5 seconds) for load balancers to notice,
   it ends its live streams: dashboards reconnect within a second, through the load balancer or the floating
   address to another instance; `unidash watch` reconnects; agents disconnect and connect to their next address
   (or the same one, now another instance) a second later. Agents that try it again meanwhile are turned away
   with a 503.
3. It stops taking connections and waits the rest of `-drain` for the requests left, then exits. A terminal still
   open on it ends then: open it again.

Outside a cluster there's nowhere else to go, so step 2 comes at once. A second `SIGTERM` stops it at once. A drain
asked for in *Server settings* stops the instance for good: start it again with `systemctl start unidash`. Keep
systemd's `TimeoutStopSec` (90 seconds by default) above `-drain`. Restarting to load a restored backup doesn't drain.

**The web app across a move.** Logins are in PostgreSQL, so nobody is logged out when the instance behind the
address changes. A dashboard's live data reconnects by itself, and if a load balancer answers with an error
meanwhile (no instance ready yet), it tries again every 2 seconds. Buttons pressed during the move may fail once
with an error: press again. The log explorer's live view stops when its stream fails: turn it on again.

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
- **Leases**: each lease, the instance that holds it, and until when; `module:<name>` is a server source's, and
  `vip:<address>` the [floating address](#the-floating-address)'s.
- **Floating address**, with `-vip`: which instance holds it, on which interface and since when, the instances
  standing for it, and this instance's helper's last error.
- **Drain** on each live instance: it hands its work over and stops ([Draining](#draining)).
- **Storage** and **Copies of each log stream**, which apply to the whole cluster: see
  [Storage modes](#storage-modes). Shared storage needs object storage set up first. The copies are capped at the
  number of ingesters.
- **Largest source folder copied**: how big a server source's folder may be and still go with it to another
  instance; see [Where server sources run](#where-server-sources-run).

The cluster key isn't shown here or anywhere else; *Make a new cluster key* replaces it (see *A new cluster key*
under [A cluster](#a-cluster)). Backups don't hold it, and a restore keeps the running cluster's key.
