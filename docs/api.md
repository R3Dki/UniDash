# The API

Everything the web app does, it does through UniDash's HTTP API, and a program with an API token can do the same,
as the token's user and no more. This page explains how to authenticate, what answers look like and how the
endpoints are grouped. The full reference, with every endpoint's parameters, bodies, answers, errors and the
permission it needs, is the OpenAPI 3 file the server serves at **`GET /api/openapi.json`** (no login needed; it's
`src/web/openapi.json` in the repository). Load it into Swagger UI, Postman, an API client generator or your editor.

- [Authenticating](#authenticating)
- [Sending requests safely](#sending-requests-safely)
- [What stays with a person logged in](#what-stays-with-a-person-logged-in)
- [Answers and errors](#answers-and-errors)
- [Times, limits and paging](#times-limits-and-paging)
- [Streams](#streams)
- [Endpoints](#endpoints)

## Authenticating

**API tokens** are how programs talk to UniDash. An admin makes one in *Server settings → Tokens*, or with
`POST /api/tokens`:

```sh
ud /api/tokens --json '{"name": "backup-script", "user": "ops", "scope": "full", "days": 90}'
```

which answers `{"token": "udt_…", "id": "…"}`. The secret is shown this once; UniDash keeps only its SHA-256. A
token has:

- **a user**: it acts as that user, with their permissions (admin, edit, the modules they see, the actions they may
  press, the dashboards they view or edit, their groups'). Change the user and the token changes with them; delete
  the user and their tokens go too. Only a server admin can make a token for a server admin.
- **a scope**: `read` sends only `GET` and `HEAD` (and the few `POST`s that only read: Loki's `series`, and
  Pyroscope's and Tempo's queries as Grafana sends them); anything else gets `401`. `full` may do whatever its user
  may. Each operation in `openapi.json` says which scope it needs (`x-token-scope`) and who may call it
  (`x-permission`).
- **an expiry**: days until it stops working, or never (`0`). A token made with another token never outlives it.
- **an organization**: the one it was made in (see [organizations](organizations.md#programs-and-grafana)). It acts
  there only. A request naming another one with `X-Unidash-Org` or `X-Scope-OrgID` gets `403`.

Send it as a bearer token, `Authorization: Bearer udt_…`, or as the password of basic auth with any user name,
which is how Grafana and log shippers send one. `GET /api/me` says who a request acts as, and for a token which one
(`"token": {"id", "name", "scope", "expires"}`). `GET /api/tokens` lists an organization's tokens and
`DELETE /api/tokens/{id}` revokes one at once.

**Sessions** are the web app's: `POST /api/login` with `{"user", "password"}` sets a `session` cookie. A script can
log in that way too, but a token is better: it can be scoped, revoked on its own and it never holds a password.
With two-factor login on, the password's answer is `200` with `{"step": "code", "ticket"}` instead of a cookie: send
`{"ticket", "code"}` to `POST /api/login` again (see [Security](security.md#14-two-factor-login-built)). API tokens are
unaffected by two-factor login: a token is already a second thing you have, made by someone who logged in.
Behind a trusted reverse proxy that logs people in, the proxy's header works as in the web app.

Other credentials aren't API tokens: an agent's token (its connection, and the feeds its modules read), a server
source's key (its module's `$UNIDASH_TOKEN`, see [Talking to UniDash](modules.md#talking-to-unidash)), a push key
(for `/api/push/{source}` only) and the signatures cluster instances put on their requests. They belong to the
machines and modules that hold them. The operations only they use are marked `x-internal` in `openapi.json`.

Every change made with a token is in the audit log (*Server settings → Audit*, `GET /api/audit`) like a change in
the web app: who, from where, what, and whether it worked, with *through token backup-script (id)* added, so you
can tell a program's changes from a person's.

## Sending requests safely

**Don't put the token on a command line.** `curl -H "Authorization: Bearer udt_…"` shows it to every user of the
machine (`ps`, `/proc/<pid>/cmdline`) and keeps it in the shell's history. Keep it in an environment variable and
hand it to curl on stdin instead: `printf` is built into the shell, so it never shows up as a process's arguments.
The examples on this page use this function:

```sh
export UNIDASH_URL=https://dash.example.com:8080
read -rs UNIDASH_TOKEN && export UNIDASH_TOKEN    # paste the token; it isn't echoed or kept in the history

ud() {  # ud PATH [curl options…]
  local path=$1; shift
  printf 'header = "Authorization: Bearer %s"\n' "$UNIDASH_TOKEN" |
    curl -sS --fail-with-body -K - --cacert ~/unidash-tls.crt "$@" "$UNIDASH_URL$path"
}

ud /api/info
ud /api/dashboards --json '{"name": "Ops"}'                     # --json sends a POST with a JSON body
ud /api/dashboards/ops -X DELETE
```

UniDash's port is HTTPS with its own certificate: copy `tls.crt` from its data folder for `--cacert`, or put the
server behind a proxy with a certificate your system trusts. On a machine where the server's certificate is
trusted, `unidash api METHOD PATH [BODY]` does the same with `$UNIDASH_URL` and `$UNIDASH_TOKEN`
([Talking to UniDash](modules.md#talking-to-unidash)). In a program, read the token from the environment or a file
only its user can read, and set the header in its HTTP client.

## What stays with a person logged in

A token can do anything its user can in the web app, with these exceptions, each on purpose:

- **Changing one's own password** (`POST /api/password`) answers `403` to a token: a program mustn't take over the
  login of the person it acts for, and it would log them out everywhere. An admin sets another user's password with
  `PUT /api/users/{name}`, as in the web app.
- **Two-factor login** (`POST /api/me/2fa/…`) answers `403` to a token: setting it up, turning it off and new
  recovery codes are the person's own. Reading its status works.
- **Switching organization** (`POST /api/me/org`) answers `400` to a token, which acts in the organization it was
  made in. Make a token in each organization you script.
- **A token can't outlast itself**: one made with a token expires no later than the token that made it, and a read
  token can't make any.
- **Approving modules and trusting publishers** is root's, on each machine, in its local policy (`sudo unidash
  policy …`, `sudo unidash module install`): it decides what runs there, so neither the web app nor the API can
  change it ([security](security.md#2-local-policy-built)). The API installs modules from catalogs
  (`POST /api/catalogs/{name}/modules/{id}/install`), uninstalls them (`DELETE /api/modules/{id}`) and rolls them
  out to agents or off them (`/api/fleet/rollouts`); each machine's policy still decides whether they run, and a
  module root installed on a machine stays until root removes it.
- **What the server starts with** (`unidash serve` flags, `unidash passwd` when nobody can log in) is set on its
  machine.

The [assistant](assistant.md) acts through this API as its viewer, but never touches logins, passwords or tokens
([security](security.md)).

## Answers and errors

Bodies are JSON (`Content-Type: application/json`), at most 1 MiB unless an endpoint says more; send the field names
`openapi.json` gives. Answers are JSON, or `204 No Content` when there's nothing to say. Some endpoints answer
files (exports, report files, profiles as pprof, backgrounds) or streams ([below](#streams)).

Errors are **plain text**, one sentence saying what's wrong, with these status codes:

| Code | Means |
|---|---|
| 400 | The request is wrong: bad JSON, a missing or invalid field, a query that doesn't parse. The text says which |
| 401 | `login required`: no credentials, an unknown or expired token, or a read token sending a change |
| 403 | `not allowed`: the user lacks the permission, or the request names another organization than its token's |
| 404 | No such thing, or it's in another organization (they look the same on purpose) |
| 409 | It can't be done now: the item comes from a provisioning file, an agent is offline, or a conflict the text names |
| 413 | A push's body is too big (elsewhere a body over the limit is a 400) |
| 429 | Over a limit: queries at once or a minute, an organization's or user's quota, or too many password tries. Wait and try again |
| 500, 502 | The server, or an agent or another instance it asked, failed |

Requests a browser sends from another site are refused (Go's cross-origin protection: they carry `Origin` or
`Sec-Fetch-Site`); programs, which send neither, aren't affected. Answers under `/api/` are never cached.

In a [cluster](cluster.md), any instance answers any request: one that hasn't the role or the data passes it on to
one that has, as the same user.

## Times, limits and paging

- **Times** in log, trace and profile queries (`from`, `to`, Loki's `start`, `end` and `time`) take unix seconds
  (fractions allowed), milliseconds, microseconds or nanoseconds, told apart by size, or RFC 3339
  (`2026-12-16T09:00:00Z`). The default range is the last hour. `step` is seconds or a duration like `1m`.
  History (`/api/history`) and most other endpoints use unix seconds; annotations use milliseconds, as Grafana does.
  Times in answers are unix seconds unless a field says otherwise.
- **Limits**: lists that can grow long take `limit`: the audit log and module logs 200 by default and 5,000 at most,
  incidents 100 and 10,000, log lines 100 and 5,000. A log query spans at most 31 days, a metric query 400, and any
  query stops after a minute.
- **No cursors**: queries over time take a window (`from`, `to`) and a `limit`; for more, ask again with the window
  ending where the last answer did. The audit log, module logs and incidents come newest first, up to `limit`.
  Lists of things (dashboards, users, sources, rules…) come whole.
- **Changes are whole**: a `PUT` replaces the thing with what it sends. To change one field of a user, a source or
  a dashboard, `GET` it, change the field and `PUT` it back; a field left out is cleared, not kept.

## Streams

These answers stay open and send as things happen (use `curl -N`):

| Endpoint | Framing |
|---|---|
| `GET /api/stream?feeds=a/b,*/system` | JSON lines: `{"f": feed, "m": module, "d": data}`, status changes, record changes; an empty line every 15 s |
| `GET /api/dashboards/{slug}/events` | Server-sent events: a dashboard's live data, as its widgets get it |
| `GET /api/query/tail?q=…` | Server-sent events: each new log line that matches |
| `POST /api/assistant/chat` | Server-sent events: the assistant's answer as it writes it, its tool calls and proposals |
| `POST /api/feeds/{src}/{name}/terminal/{action}` | JSON lines: a module's terminal's output, until it ends; type into it with `POST …/terminal/{action}/{id}` |

```sh
ud '/api/stream?feeds=*/system' -N
ud '/api/query/tail?q=%7Bunit%3D%22nginx.service%22%7D' -N
```

## Endpoints

Every endpoint by area, with who may call it. The parameters, bodies and answers are in `openapi.json`.

### Server

Health: `GET /ready` answers `ready` with no login, for load balancers and monitors; each instance of a cluster answers
for itself, and one that's [draining](cluster.md#draining) answers 503.

| | | Who |
|---|---|---|
| `GET /api/availability` | Get uptime of server and agents | admin |
| `GET /api/info` | Server version and uptime | logged in |
| `GET /api/openapi.json` | This API, as OpenAPI 3 | no login |

```sh
ud /api/info
```

### Session

| | | Who |
|---|---|---|
| `POST /api/login` | Log in with a password | no login |
| `POST /api/logout` | Log out | no login |
| `GET /api/me` | Who is logged in | no login |
| `POST /api/password` | Change your own password | logged in |
| `GET /api/me/2fa` | Your two-factor login | logged in |
| `POST /api/me/2fa/setup` | Start setting up two-factor login | logged in, not a token |
| `POST /api/me/2fa/confirm` | Turn on two-factor login | logged in, not a token |
| `POST /api/me/2fa/off` | Turn off two-factor login | logged in, not a token |
| `POST /api/me/2fa/recovery` | New recovery codes | logged in, not a token |

```sh
ud /api/me
```

### Users and access

`PUT /api/users/{name}` replaces the whole user: `GET /api/users` first and send every field back. Only the password, the groups and `require2fa` may be left out, and then stay as they are.

| | | Who |
|---|---|---|
| `GET /api/groups` | List groups | admin |
| `DELETE /api/groups/{name}` | Delete a group | admin |
| `PUT /api/groups/{name}` | Create or change a group | admin |
| `GET /api/login-settings` | Get login settings | server admin |
| `PUT /api/login-settings` | Change login settings | server admin |
| `GET /api/logins` | List signed-in devices | server admin |
| `DELETE /api/logins/{id}` | End a login | server admin |
| `GET /api/permissions` | List modules and actions to grant | admin |
| `GET /api/users` | List users | admin |
| `DELETE /api/users/{name}` | Delete a user | server admin |
| `PUT /api/users/{name}` | Create or change a user | server admin |
| `GET /api/users/{name}/limits` | Get a user's limits and usage | server admin |
| `PUT /api/users/{name}/limits` | Set a user's limits | server admin |
| `PUT /api/users/{name}/sso` | Link or unlink single sign-on | server admin |
| `DELETE /api/users/{name}/2fa` | Reset a user's two-factor login | server admin |

```sh
ud /api/users
ud /api/users/sam -X PUT --json '{"edit": true, "modules": ["system"], "actions": [], "dashboards": {"*": "view"}, "password": "a long new password"}'
ud /api/groups/ops -X PUT --json '{"modules": ["*"], "actions": ["power/*"]}'
```

### Organizations

See [organizations](organizations.md). `/api/orgs` is the server admin's; `/api/org` is the request's organization's admin's.

| | | Who |
|---|---|---|
| `GET /api/me/invites` | List your invitations | logged in |
| `POST /api/me/invites/{org}` | Accept or decline an invitation | logged in |
| `POST /api/me/org` | Switch the organization you act in | logged in |
| `GET /api/org` | Get your organization | admin |
| `GET /api/org/invites` | List open invitations | admin |
| `POST /api/org/invites` | Invite a user | admin |
| `DELETE /api/org/invites/{name}` | Take back an invitation | admin |
| `GET /api/org/members` | List members | admin |
| `DELETE /api/org/members/{name}` | Remove a member | admin |
| `PUT /api/org/members/{name}` | Set a member's permissions | admin |
| `GET /api/orgs` | List organizations | server admin |
| `POST /api/orgs` | Create an organization | server admin |
| `PUT /api/orgs/modules` | Set modules organizations' sources may use | server admin |
| `PUT /api/orgs/settings` | Turn organizations on or off | server admin |
| `DELETE /api/orgs/{id}` | Delete an organization | server admin |
| `PUT /api/orgs/{id}` | Rename an organization and set its limits | server admin |

```sh
ud /api/orgs --json '{"name": "Customers"}'
ud /api/org/invites --json '{"user": "sam", "edit": true, "modules": ["*"]}'
```

### Tokens

| | | Who |
|---|---|---|
| `GET /api/tokens` | List API tokens | admin |
| `POST /api/tokens` | Create an API token | admin |
| `DELETE /api/tokens/{id}` | Delete an API token | admin |

```sh
ud /api/tokens
ud /api/tokens/abcd1234 -X DELETE
```

### Dashboards

See [dashboards](dashboards.md). A dashboard's `PUT` takes the whole dashboard as `GET` gave it; `export` and `import` move one between servers.

| | | Who |
|---|---|---|
| `GET /api/dashboards` | List dashboards | no login |
| `POST /api/dashboards` | Create a dashboard | editor |
| `POST /api/dashboards/import` | Import a dashboard file | editor |
| `DELETE /api/dashboards/{slug}` | Delete a dashboard | logged in |
| `GET /api/dashboards/{slug}` | Get a dashboard | no login |
| `PUT /api/dashboards/{slug}` | Save a dashboard | logged in |
| `GET /api/dashboards/{slug}/background` | Get a dashboard's background | no login |
| `PUT /api/dashboards/{slug}/background` | Upload a dashboard's background | logged in |
| `GET /api/dashboards/{slug}/events` | Follow a dashboard's live data | no login |
| `GET /api/dashboards/{slug}/export` | Export a dashboard | logged in |
| `GET /api/dashboards/{slug}/share` | List who can see a dashboard | logged in |
| `PUT /api/dashboards/{slug}/share` | Set who can see a dashboard | logged in |
| `GET /api/dashboards/{slug}/versions` | List a dashboard's versions | logged in |
| `GET /api/dashboards/{slug}/versions/{n}` | Get a dashboard version | logged in |
| `POST /api/dashboards/{slug}/versions/{n}/restore` | Restore a dashboard version | logged in |
| `POST /api/dashboards/{slug}/widgets/{id}/actions/{action}` | Run a widget's action | no login |
| `POST /api/dashboards/{slug}/widgets/{id}/refresh` | Refresh a widget's feed | no login |
| `PUT /api/me/favorites` | Set your favorite dashboards | logged in |
| `PUT /api/me/home` | Set your home dashboard | logged in |

```sh
ud /api/dashboards
ud /api/dashboards/home/export -o home.json
ud /api/dashboards/import --json @home.json
ud /api/dashboards/home/versions/3/restore -X POST
```

### Playlists

| | | Who |
|---|---|---|
| `GET /api/playlists` | List playlists | no login |
| `POST /api/playlists` | Create a playlist | editor |
| `DELETE /api/playlists/{slug}` | Delete a playlist | logged in |
| `GET /api/playlists/{slug}` | Get a playlist | no login |
| `PUT /api/playlists/{slug}` | Change a playlist | logged in |

```sh
ud /api/playlists --json '{"name": "Wall", "dashboards": ["home", "network"], "seconds": 60}'
```

### Library

| | | Who |
|---|---|---|
| `GET /api/library` | List library widgets | logged in |
| `POST /api/library` | Save a widget to the library | logged in |
| `DELETE /api/library/{id}` | Delete a library widget | logged in |
| `PUT /api/library/{id}` | Change a library widget | logged in |

```sh
ud /api/library
```

### Snapshots

| | | Who |
|---|---|---|
| `GET /api/dashboards/{slug}/snapshots` | List a dashboard's snapshots | logged in |
| `POST /api/dashboards/{slug}/snapshots` | Take a snapshot | logged in |
| `DELETE /api/dashboards/{slug}/snapshots/{id}` | Delete a snapshot | logged in |
| `GET /api/snapshots/{key}` | Get a snapshot | key in the URL |
| `GET /api/snapshots/{key}/background` | Get a snapshot's background | key in the URL |

```sh
ud /api/dashboards/home/snapshots --json '{"name": "Before the upgrade", "expires": 604800}'
```

### Feeds and actions

A feed is `<source>/<module>`: `server/<source>` for a server source, `<agent>/<module>` for an agent's, `*/<module>` for every machine's.

| | | Who |
|---|---|---|
| `GET /api/feeds` | List feeds | logged in |
| `GET /api/feeds/{src}/{name}` | Get a feed's latest data | logged in |
| `POST /api/feeds/{src}/{name}/actions/{action}` | Run a feed's action | logged in |
| `POST /api/feeds/{src}/{name}/refresh` | Refresh a feed | logged in |
| `POST /api/feeds/{src}/{name}/terminal/{action}` | Open a terminal action | logged in |
| `POST /api/feeds/{src}/{name}/terminal/{action}/{id}` | Type into a terminal | logged in |
| `GET /api/stream` | Follow feeds live | logged in |

```sh
ud /api/feeds
ud /api/feeds/gaming-pc/system
ud /api/feeds/server/weather/refresh -X POST
ud /api/feeds/desk/power/actions/wake --json '{"args": {"mac": "aa:bb:cc:dd:ee:ff"}}'
```

### Records

See [records](modules.md#records). Reading needs to see the module; writing also the table's write action.

| | | Who |
|---|---|---|
| `GET /api/feeds/{src}/{name}/records/{table}` | List records | logged in |
| `POST /api/feeds/{src}/{name}/records/{table}` | Upsert and delete records in a batch | logged in |
| `DELETE /api/feeds/{src}/{name}/records/{table}/{key}` | Delete a record | logged in |
| `GET /api/feeds/{src}/{name}/records/{table}/{key}` | Get a record | logged in |
| `PUT /api/feeds/{src}/{name}/records/{table}/{key}` | Create or change a record | logged in |

```sh
ud /api/feeds/server/inventory/records/devices
ud /api/feeds/server/inventory/records/devices/printer -X PUT --json '{"name": "printer", "room": "office"}'
```

### Sources

Server sources: modules the server runs, each with its settings.

| | | Who |
|---|---|---|
| `GET /api/instances` | List server sources | admin |
| `DELETE /api/instances/{name}` | Delete a server source | admin |
| `PUT /api/instances/{name}` | Create or change a server source | admin |
| `DELETE /api/instances/{name}/push-key` | Remove the push key | admin |
| `POST /api/instances/{name}/push-key` | Make a new push key | admin |

```sh
ud /api/instances
ud /api/instances/weather -X PUT --json '{"module": "weather", "settings": {"city": "Oslo"}}'
ud /api/instances/weather -X DELETE
```

### Agents

| | | Who |
|---|---|---|
| `GET /api/agents` | List agents | admin |
| `POST /api/agents` | Add an agent | admin |
| `DELETE /api/agents/{name}` | Delete an agent | admin |
| `GET /api/agents/{name}/config` | Get an agent's module settings | admin |
| `PUT /api/agents/{name}/config` | Set an agent's module settings | admin |
| `GET /api/agents/{name}/fields` | Get what an agent reports about itself | admin |
| `PUT /api/agents/{name}/fields` | Set what an agent reports about itself | admin |
| `POST /api/agents/{name}/info` | Ask an agent for its data now | admin |

```sh
ud /api/agents --json '{"name": "nas"}'        # answers the token install.sh asks for, once
ud /api/agents/nas/config
```

### Modules and catalogs

See [catalogs and the fleet](catalog.md). Approving modules stays with root on each machine ([above](#what-stays-with-a-person-logged-in)).

| | | Who |
|---|---|---|
| `GET /api/catalogs` | List module catalogs | server admin |
| `PUT /api/catalogs` | Replace the catalog list | server admin |
| `POST /api/catalogs/{name}/modules/{id}/install` | Install a module from a catalog | server admin |
| `POST /api/catalogs/{name}/pull` | Pull a catalog now | server admin |
| `GET /api/modules` | List installed modules | admin |
| `DELETE /api/modules/{id}` | Uninstall a module installed from a catalog | server admin |

`DELETE /api/modules/{id}` answers 409, naming them, while the server's sources use the module, agents run it or
other modules depend on it; `?remove=1` removes those sources too and starts a roll-out that uninstalls it from those
agents. It never removes what root installed on a machine: if that's all there is, 409 says so.

```sh
ud /api/modules
ud /api/catalogs/main/pull -X POST
ud /api/catalogs/main/modules/docker/install -X POST
ud '/api/modules/docker?remove=1' -X DELETE
```

### Fleet

| | | Who |
|---|---|---|
| `GET /api/fleet` | Get the fleet | server admin |
| `PUT /api/fleet/agents/{name}/tags` | Set an agent's tags | server admin |
| `POST /api/fleet/rollouts` | Start a roll-out | server admin |
| `DELETE /api/fleet/rollouts/{id}` | Forget a roll-out | server admin |
| `POST /api/fleet/rollouts/{id}/{op}` | Pause, resume or roll back a roll-out | server admin |

```sh
ud /api/fleet
ud /api/fleet/rollouts --json '{"kind": "module", "module": "docker", "tag": "servers", "first": 1, "percent": 50}'
ud /api/fleet/rollouts --json '{"kind": "uninstall", "module": "docker", "all": true}'   # take it off them again
```

### Settings

Other settings are with their area: login settings under users, history, audit, backups, cluster, on-call, the assistant and trace sampling under theirs.

| | | Who |
|---|---|---|
| `GET /api/logs/objectstore` | Get the object storage settings | server admin |
| `PUT /api/logs/objectstore` | Save the object storage settings | server admin |
| `POST /api/logs/objectstore/test` | Test object storage settings | server admin |
| `GET /api/provisioning` | List provisioned settings | server admin |
| `GET /api/rules` | Get the rules | server admin |
| `PUT /api/rules` | Change the rules | server admin |
| `GET /api/rules/profiles` | Get the log store limit presets | server admin |

```sh
ud /api/rules
```

### Backups

| | | Who |
|---|---|---|
| `GET /api/backups` | List backups | server admin |
| `POST /api/backups` | Make a backup now | server admin |
| `PUT /api/backups/settings` | Change backup settings | server admin |
| `DELETE /api/backups/{name}` | Delete a backup | server admin |
| `POST /api/backups/{name}/restore` | Restore a backup | server admin |
| `GET /api/backups/{name}/download` | Download a backup | server admin, full-scope token |
| `POST /api/backups/upload` | Upload a backup | server admin |
| `PUT /api/backups/encryption` | Set backup encryption | server admin |
| `GET /api/backups/offsite` | List off-site backups | server admin |
| `PUT /api/backups/offsite` | Set off-site copies | server admin |
| `POST /api/backups/offsite/test` | Test off-site settings | server admin |
| `POST /api/backups/offsite/{file}/import` | Copy an off-site backup here | server admin |

```sh
ud /api/backups
ud /api/backups -X POST
ud /api/backups/20261216-031500-auto/restore --json '{"settings": false}'
ud /api/backups/20261101-031500-auto -X DELETE
ud /api/backups/20261216-031500-auto/download -o unidash-backup.tar.gz
ud /api/backups/upload --data-binary @unidash-backup.tar.gz -H 'Content-Type: application/octet-stream'
ud /api/backups/upload --data-binary @unidash-backup.tar.gz.enc -H @passphrase.hdr  # a file with "X-Backup-Passphrase: …", kept off the command line
ud /api/backups/offsite/20261216-031500-auto.tar.gz.enc/import -X POST
```

A download is one file, streamed: a tar.gz of the backup, or with encryption on, that file encrypted
(`….tar.gz.enc`). It holds the server's secrets, so a read-only token can't download, and every download is
audited. An upload or a copy from the bucket becomes a new backup (`…-uploaded`, `…-offsite`) once all of it was
checked; restore it as any other. Plain files are always taken; an encrypted one opens with the saved passphrase or
the one in `X-Backup-Passphrase` (or `passphrase` in the import's JSON). A wrong one is a 400 and nothing is kept.

### Cluster

| | | Who |
|---|---|---|
| `POST /api/cluster/drain` | Drain an instance (`?name=`, this one by default): it hands its work over and stops ([Draining](cluster.md#draining)) | server admin |
| `POST /api/cluster/key` | Make a new cluster key | server admin |
| `PUT /api/cluster/settings` | Set cluster settings | server admin |
| `GET /api/cluster/status` | Get cluster status | server admin |

```sh
ud /api/cluster/status
```

### Audit and server logs

| | | Who |
|---|---|---|
| `GET /api/audit` | Read the audit log | admin |
| `GET /api/audit/settings` | Get audit settings | server admin |
| `PUT /api/audit/settings` | Change audit settings | server admin |
| `GET /api/logs` | Get a feed's or agent's log | admin |

```sh
ud '/api/audit?limit=50'
ud '/api/logs?feed=server/weather'
```

### History

| | | Who |
|---|---|---|
| `GET /api/history` | Get a feed's history | logged in |
| `GET /api/history/settings` | Get history settings | server admin |
| `PUT /api/history/settings` | Change history settings | server admin |
| `DELETE /api/org/history` | Follow the server's history settings again | admin |
| `GET /api/org/history` | Get your organization's history settings | admin |
| `PUT /api/org/history` | Give your organization its own history settings | admin |

```sh
ud "/api/history?feed=gaming-pc/system&from=$(date -d '-1 day' +%s)&points=100"
```

### Logs

LogQL, as the [README](../README.md#searching-logs) describes.

| | | Who |
|---|---|---|
| `GET /api/query` | Run a LogQL query | logged in |
| `GET /api/query/context` | Get the lines around a line | logged in |
| `POST /api/query/delete` | Delete log lines matching a query | admin |
| `GET /api/query/fields` | Detect the fields of a log query's lines | logged in |
| `GET /api/query/labels` | List log label names | logged in |
| `GET /api/query/labels/{name}/values` | List a log label's values | logged in |
| `GET /api/query/patterns` | Group a log query's lines into patterns | logged in |
| `GET /api/query/tail` | Follow a log query's new lines | logged in |
| `GET /api/query/volume` | Count a log query's lines by level | logged in |
| `GET /api/recording` | Get the recording rules | admin |
| `PUT /api/recording` | Replace the recording rules | admin |

```sh
ud /api/query -G --data-urlencode 'q={unit="nginx.service"} |= "error"' --data-urlencode limit=50
```

### Loki compatible

Loki's query API, also at `/loki/api/v1/…`, for Grafana and logcli. Pushing logs (`POST /loki/api/v1/push`, `POST /v1/logs`) is in the [README](../README.md#searching-logs).

| | | Who |
|---|---|---|
| `GET /api/v1/index/stats` | Estimate what a query reads (Loki) | logged in |
| `GET /api/v1/index/volume_range` | Count lines over time by level (Loki) | logged in |
| `GET /api/v1/label` | List label names (Loki, old path) | logged in |
| `GET /api/v1/label/{name}/values` | List a label's values (Loki) | logged in |
| `GET /api/v1/labels` | List label names (Loki) | logged in |
| `GET /api/v1/query` | Run an instant LogQL query (Loki) | logged in |
| `GET /api/v1/query_range` | Run a LogQL query over a range (Loki) | logged in |
| `GET /api/v1/series` | List streams matching selectors (Loki) | logged in |
| `POST /api/v1/series` | List streams matching selectors (Loki, form) | logged in |

```sh
ud /api/v1/labels
```

### Traces

TraceQL, see [traces](traces.md). OTLP traces are pushed to `POST /v1/traces`.

| | | Who |
|---|---|---|
| `GET /api/sampling` | Get trace sampling settings | server admin |
| `PUT /api/sampling` | Set trace sampling settings | server admin |
| `GET /api/spans/query` | Run a TraceQL metrics query | logged in |
| `GET /api/spans/search` | Search traces with TraceQL | logged in |
| `GET /api/spans/servicegraph` | Get the service graph | logged in |
| `GET /api/spans/tags` | List span attribute names | logged in |
| `GET /api/spans/tags/{name}/values` | List a span field's values | logged in |
| `GET /api/spans/trace/{id}` | Get a trace's spans | logged in |
| `POST /api/traces` | Push Jaeger spans (Thrift) | logged in |
| `POST /api/v1/spans` | Push Zipkin v1 spans | logged in |
| `POST /api/v2/spans` | Push Zipkin v2 spans | logged in |

```sh
ud /api/spans/search -G --data-urlencode 'q={ status = error }'
```

### Tempo compatible

Tempo's query API, for Grafana's Tempo data source.

| | | Who |
|---|---|---|
| `GET /api/metrics/query` | Run an instant TraceQL metrics query (Tempo) | logged in |
| `GET /api/metrics/query_range` | Run a TraceQL metrics query (Tempo) | logged in |
| `GET /api/search` | Search traces (Tempo) | logged in |
| `GET /api/search/tag/{name}/values` | List an attribute's values (Tempo v1) | logged in |
| `GET /api/search/tags` | List span attribute names (Tempo v1) | logged in |
| `GET /api/traces/{id}` | Get a trace as OTLP (Tempo v1) | logged in |
| `GET /api/v2/search/tag/{name}/values` | List a field's typed values (Tempo) | logged in |
| `GET /api/v2/search/tags` | List span attribute names by scope (Tempo) | logged in |
| `GET /api/v2/traces/{id}` | Get a trace as OTLP (Tempo v2) | logged in |

### Profiles

See [profiles](profiles.md).

| | | Who |
|---|---|---|
| `GET /api/profiles/diff` | Compare profiles of two ranges | logged in |
| `GET /api/profiles/labels` | List profile label names | logged in |
| `GET /api/profiles/labels/{name}/values` | List a profile label's values | logged in |
| `GET /api/profiles/merge` | Merge profiles into a flame graph | logged in |
| `GET /api/profiles/series` | Chart profile totals over time | logged in |
| `GET /api/profiles/types` | List profile types | logged in |

```sh
ud /api/profiles/types
```

### SLOs

See [SLOs](slo.md).

| | | Who |
|---|---|---|
| `GET /api/slos` | List SLOs | member |
| `DELETE /api/slos/{id}` | Delete an SLO | admin |
| `GET /api/slos/{id}` | Get an SLO | member |
| `PUT /api/slos/{id}` | Create or replace an SLO | admin |

```sh
ud /api/slos
```

### Incidents

See [incidents](incidents.md).

| | | Who |
|---|---|---|
| `GET /api/incidents` | List incidents | member |
| `POST /api/incidents` | Open an incident | logged in |
| `DELETE /api/incidents/{id}` | Delete an incident | admin |
| `GET /api/incidents/{id}` | Get an incident | member |
| `PUT /api/incidents/{id}` | Change an incident | member |
| `POST /api/incidents/{id}/notes` | Add a note | member |
| `POST /api/incidents/{id}/page` | Page a chain about an incident | member |
| `GET /api/incidents/{id}/summary` | Get an incident as Markdown | member |

```sh
ud /api/incidents --json '{"title": "Backups failing", "severity": "major"}'
ud /api/incidents/7/notes --json '{"text": "Disk full on nas, cleaning up"}'
```

### On-call

See [on-call](oncall.md).

| | | Who |
|---|---|---|
| `GET /api/oncall` | Get the on-call overview | logged in |
| `DELETE /api/oncall/chains/{name}` | Delete an escalation chain | admin |
| `PUT /api/oncall/chains/{name}` | Create or replace an escalation chain | admin |
| `POST /api/oncall/chains/{name}/page` | Page an escalation chain | logged in |
| `GET /api/oncall/contacts/{user}` | Get a user's contact routes | logged in |
| `PUT /api/oncall/contacts/{user}` | Set a user's contact routes | logged in |
| `POST /api/oncall/contacts/{user}/test` | Send a test notification | logged in |
| `GET /api/oncall/link/{token}` | Read a notification's link | logged in |
| `POST /api/oncall/pages/{id}/{how}` | Acknowledge or resolve a page | logged in |
| `DELETE /api/oncall/schedules/{name}` | Delete a schedule | admin |
| `PUT /api/oncall/schedules/{name}` | Create or replace a schedule | admin |
| `POST /api/oncall/schedules/{name}/overrides` | Add an override | logged in |
| `DELETE /api/oncall/schedules/{name}/overrides/{id}` | Remove an override | logged in |
| `GET /api/oncall/schedules/{name}/shifts` | List a schedule's shifts | logged in |
| `PUT /api/oncall/settings` | Set on-call settings | server admin |
| `POST /api/oncall/{how}/{token}` | Acknowledge or resolve by a link | key in the URL |

```sh
ud /api/oncall
ud /api/oncall/pages/42/ack -X POST
```

### Reports

See [reports](reports.md).

| | | Who |
|---|---|---|
| `GET /api/reports` | List reports | logged in |
| `POST /api/reports` | Create a report | editor |
| `GET /api/reports/files/{key}/{name}` | Download a report file | key in the URL |
| `POST /api/reports/preview` | Preview a report | editor |
| `DELETE /api/reports/{id}` | Delete a report | logged in |
| `PUT /api/reports/{id}` | Change a report | logged in |
| `POST /api/reports/{id}/run` | Run a report now | logged in |

```sh
ud /api/reports/weekly/run -X POST
```

### Assistant

See [the assistant](assistant.md).

| | | Who |
|---|---|---|
| `GET /api/assistant` | Ask whether you may use the assistant | no login |
| `POST /api/assistant/chat` | Ask the assistant | logged in |
| `GET /api/assistant/conversations` | List your conversations | logged in |
| `DELETE /api/assistant/conversations/{id}` | Delete a conversation | logged in |
| `POST /api/assistant/proposals/{id}` | Approve or reject a proposal | logged in |
| `GET /api/assistant/settings` | Get assistant settings | server admin |
| `PUT /api/assistant/settings` | Set assistant settings | server admin |

### IP places

Where IP addresses are, from [DB-IP](https://db-ip.com)'s free IP to City Lite database (CC BY 4.0), once a server
admin turned it on (*Settings → IP places*: it downloads about 130 MB, and the new version each month). Private and
reserved addresses answer `{"local": true}` whether it's on or not; others `{"country", "countryName", "region",
"city", "lat", "lon", "known": true}`, or `"known": false` when the database doesn't have them. Maps that use it show
the `credit` line the answer gives, *IP geolocation by DB-IP*, linked to `link`.

| | | Who |
|---|---|---|
| `GET /api/places` | Look up where IP addresses are (`?ip=…&ip=…`, up to 256) | logged in, server sources, agents' modules |
| `POST /api/places` | Look up where many IP addresses are (`{"ips": […]}`, up to 10,000) | logged in, server sources, agents' modules |
| `GET /api/places/settings` | Get IP places settings | server admin |
| `PUT /api/places/settings` | Change IP places settings (`{"enabled": true}`) | server admin |

```sh
ud '/api/places?ip=8.8.8.8&ip=192.168.1.10'
```

```sh
ud /api/assistant/chat -N --json '{"message": "Why did nas go offline last night?"}'
```

### Annotations

| | | Who |
|---|---|---|
| `GET /api/annotations` | List annotations | logged in |
| `POST /api/annotations` | Add an annotation | logged in |
| `DELETE /api/annotations/{id}` | Delete an annotation | logged in |

```sh
ud /api/annotations --json '{"text": "Deployed 2.4", "tags": ["deploy"]}'
```

### Machines' endpoints

Agents, cluster instances, devices and Telegram use these with their own credentials. They're in `openapi.json` (marked `x-internal`) so the list is complete, not for programs to call:

- **Agent machine API**: `POST /api/agent/bye`, `POST /api/agent/connect`, `GET /api/agent/fleet/modules/{id}`, `GET /api/agent/fleet/release`, `GET /api/agent/fleet/release/binary`, `POST /api/agent/fleet/report`, `POST /api/agent/upload`
- **Cluster internal**: `GET /api/cluster/agents`, `POST /api/cluster/count`, `POST /api/cluster/delete`, `GET /api/cluster/fleet/binary`, `GET /api/cluster/fleet/module/{id}`, `POST /api/cluster/gossip`, `POST /api/cluster/held`, `POST /api/cluster/history`, `POST /api/cluster/history/availability`, `POST /api/cluster/history/events`, `POST /api/cluster/history/lines`, `GET /api/cluster/kept`, `POST /api/cluster/lines`, `POST /api/cluster/mark`, `POST /api/cluster/profilebase`, `POST /api/cluster/push`, `POST /api/cluster/query`, `POST /api/cluster/records`, `POST /api/cluster/stats`, `GET /api/cluster/stream`, `PUT /api/cluster/stream`, `POST /api/cluster/streams`, `POST /api/cluster/tail`, `POST /api/cluster/top`, `POST /api/cluster/traces`, `POST /api/cluster/who`
- **Tempo compatible**: `GET /api/echo`, `GET /api/status/buildinfo`
- **Records**: `DELETE /api/feeds/{src}/{name}/settings/{key}`
- **On-call**: `POST /api/oncall/telegram`
- **Device push**: `GET /api/push/{source}`, `POST /api/push/{source}`

Devices push with a source's push key as [Pushes from devices](modules.md#pushes-from-devices) shows.
