# Provisioning

Provisioning sets up a whole server from files: dashboards, server sources, recording rules, organizations, groups,
users, agents, on-call schedules and escalation chains, SLOs, reports, and the server settings. The files can be kept in git and rolled out with Ansible, NixOS, Docker or a
Kubernetes ConfigMap. Notification channels and scheduler rules are sources too (of the `notify` and `scheduler`
modules), so the same files cover them. UniDash reads the files at start and checks them every 15 seconds. When one
changes, what it defines is added, changed or removed. Provisioned items are read-only in the UI, and everything made
in the UI is left alone.

- [The folder](#the-folder)
- [Dashboards](#dashboards)
- [Sources](#sources)
- [Recording rules](#recording-rules)
- [Organizations](#organizations)
- [Groups](#groups)
- [Users](#users)
- [Agents](#agents)
- [On-call](#on-call)
- [SLOs](#slos)
- [Reports](#reports)
- [Server settings](#server-settings)
- [Secrets](#secrets)
- [Read-only in the UI](#read-only-in-the-ui)
- [Reloading](#reloading)
- [Removed items and name conflicts](#removed-items-and-name-conflicts)
- [Docker and Kubernetes](#docker-and-kubernetes)

## The folder

`unidash serve -provision /path/to/folder` reads that folder. Without the flag UniDash reads
`/etc/unidash/provisioning` if it exists, and otherwise nothing. The folder has a subfolder for each kind of item:

```
/etc/unidash/provisioning/
  orgs/*.json
  groups/*.json
  users/*.json
  agents/*.json
  dashboards/*.json
  sources/*.json
  recording/*.json
  schedules/*.json
  chains/*.json
  slos/*.json
  reports/*.json
  settings/*.json
```

They're read in that order, so a file may name what a file higher up adds: a user its groups, a dashboard its
organization. A file that names something that isn't there yet is bad (see [Reloading](#reloading)); it's read again
as soon as another file changes, so it loads once what it needs is added.

The files must be readable by the user UniDash runs as (`unidash` when installed with `install.sh`).

Each `.json` file holds one item (a JSON object) or a list of them (`[{…}, {…}]`), however suits you: one file per
dashboard, or all the sources in one file. Other files, and names starting with a dot, are skipped. Keys a kind
doesn't know make the file bad (see [Reloading](#reloading)), so a misspelt key doesn't go unnoticed.

Each item remembers its file, like `dashboards/ops.json`. The UI shows it on the item's *Provisioned* badge, and the
audit log names it.

## Dashboards

A dashboard file uses the [export format](dashboards.md#export-and-import), so *Menu → Export this dashboard* gives
you a file to start from. Provisioning adds a few keys:

- `slug`: the dashboard's address, `/d/<slug>`. Without it the slug comes from the name, so set it to keep links
  working when you rename the dashboard.
- `public` and `openControls`: viewable without logging in, and whether those viewers may use its buttons (see
  [Sharing](dashboards.md#sharing)). Visitors get a server admin's view of a provisioned dashboard until someone
  saves it in the UI (an `editable` one), whose view it is from then on.
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).

```json
{
  "unidash": "dashboard",
  "version": 1,
  "slug": "ops",
  "name": "Operations",
  "folder": "Servers",
  "tags": ["prod"],
  "public": false,
  "theme": { "cols": "12" },
  "time": { "from": "now-6h", "to": "now" },
  "widgets": [
    { "id": "cpu", "feed": "*/system", "title": "CPU", "x": 0, "y": 0, "w": 4, "h": 3 },
    { "id": "prom", "feed": "server/prometheus", "x": 4, "y": 0, "w": 8, "h": 3 }
  ]
}
```

A provisioned dashboard has no owner: it's shared, like one an admin made. Who may see it is still set in the UI with
*Who can see it*, and that survives reloads. `org` puts it in an [organization](organizations.md) (its number; none
is 1).

A widget can show a [library widget](dashboards.md#library-widgets): give it `lib`, the library widget's title or its
id, and its place and size, and leave out its feed, title and options, which come from the library widget. It stays
linked: changing the library widget in the UI changes the provisioned dashboard too. The library widget must be in
the dashboard's organization; a title that several library widgets have makes the file bad, so use the id then
(`GET /api/library` lists them with their ids). Deleting a library widget unlinks it here as everywhere, keeping its
copy, and the file can't be read again until it no longer names it.

```json
{ "id": "cpu", "lib": "CPU of every machine", "x": 0, "y": 0, "w": 4, "h": 3 }
```

## Sources

A source has the same fields as in *Server settings → Server sources*:

- `name`: its feed is `server/<name>`. Lowercase letters, digits and dashes.
- `module`: an installed module.
- `settings`: the module's settings by key, as listed in its `module.json`. Values may read secrets from the
  environment or from files: see [Secrets](#secrets).
- `runAs`: the user whose permissions its key has; empty means full access.
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).
- `org` and `internal`: its organization (1 when left out), and for another organization's source whether it may
  reach internal addresses: the server itself, loopback and cloud metadata (see
  [Outbound requests](security.md#outbound-requests)).

A source whose module takes [pushes from devices](modules.md#pushes-from-devices) gets its push key in *Server
sources* or through the API, never from a file (one with `pushKey` is refused): the key stays when the file changes.

This file adds a Prometheus source, a notify channel set and a scheduler, with no secret in the file:

```json
[
  {
    "name": "prometheus",
    "module": "prometheus",
    "settings": {
      "url": "http://prometheus:9090",
      "auth": "Bearer ${PROMETHEUS_TOKEN}",
      "queries": "cpu: 1 - avg(rate(node_cpu_seconds_total{mode=\"idle\"}[5m]))"
    }
  },
  {
    "name": "notify",
    "module": "notify",
    "settings": {
      "channels": "phone: ntfy://:${NTFY_TOKEN}@ntfy.example.com/alerts\nmail: $__file{/run/secrets/smtp-url}",
      "default": "phone"
    }
  },
  {
    "name": "alerts",
    "module": "scheduler",
    "runAs": "alerts",
    "settings": { "rules": "$__file{alert-rules.json}" }
  }
]
```

The scheduler's `rules` setting is its rules as JSON (the format is at the top of `src/schedule.go`); keeping them in a
file of their own, as here, keeps the sources file readable. The scheduler keeps its rules in its records: as the
source starts, the server moves the file's rules there (by their ids, so a rule changed in the file replaces the one
in the records each time the server starts). The notify module does the same with its `channels`. A `runAs` user must
already exist.

## Recording rules

Recording rules take the same fields as in *Server settings → Recording rules*: `name`, `query` (a LogQL metric
query) and `every` (seconds, 15 to 86400). They come after the rules made in the UI, and all of them together are at
most 100.

```json
[
  { "name": "errors", "query": "sum by (unit) (rate({module=\"logs\"} | level=\"error\" [5m]))", "every": 60 },
  { "name": "requests", "query": "sum(rate({feed=\"server/nginx\"} [1m]))", "every": 30 }
]
```

## Organizations

An organization has the fields of *Server settings → Organizations → Edit*, and its number:

- `id`: its number, 1 or more. Dashboards, sources, groups, users and agents name it by this. Organization 1 is the
  one every server has: a file can rename it and set its limits.
- `name`: unique, not a number.
- `limits`: as in [Limits](organizations.md#limits), like `{"linesPerSec": 5000, "agents": 20}`. Left out is no limit.
- `history`: [history settings](organizations.md#history-and-deleting-log-lines) of its own (the keys of `history`
  under [Server settings](#server-settings)); left out, it follows the server's. As in the UI, an exception for a feed
  must name one of its own: its agents' and sources', also those an agents or sources file adds. Others are left
  out, and the log says so, like `organization 3: lab-pi/system isn't one of its feeds`.
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).

```json
[
  { "id": 2, "name": "Customers", "limits": { "linesPerSec": 2000, "storedBytes": 10737418240, "agents": 50 } },
  { "id": 3, "name": "Lab", "history": { "raw": 86400, "logs": 604800 } }
]
```

Organizations only show once they're turned on: `"orgsOn": true` in a [settings file](#server-settings), or in the
UI. The UI never gives a provisioned organization's number to another one. Limits on how many dashboards, users and
agents an organization has count provisioned ones too, but never refuse them: the files decide.

## Groups

A group has the fields of *Server settings → Users → Groups*: `name`, `org` (none is 1), `edit` (creates
dashboards), `modules`, `actions` and `dashboards` (by slug, or `"*"` for all shared ones: `"view"` or `"edit"`), and
`editable`. Who is in it is up to the users: their files list their groups, and users made in the UI or by single
sign-on can be put in it as before.

```json
{ "name": "ops", "edit": true, "modules": ["*"], "actions": ["wol/*"], "dashboards": { "*": "view", "ops": "edit" } }
```

## Users

A user has the fields of *Server settings → Users*. Their permissions are those in organization 1, as in that dialog;
`orgs` has those in the others:

- `name`: lowercase letters, digits, `.`, `_`, `-` and `@`.
- `password`, from a [secret](#secrets), like `"${ANN_PASSWORD}"`; or `passwordHash`, the hash itself, which
  `echo 'the password' | unidash passwd -hash` prints. With neither, the user logs in only through single sign-on or
  a logging-in proxy.
- `admin`: administers the whole server. `orgAdmin`: administers organization 1 only.
- `edit`, `modules`, `actions`, `dashboards`, `groups`: what they may do in organization 1, as for a group. Left out
  is nothing; an admin may do everything anyway.
- `noMain`: not a member of organization 1 at all.
- `orgs`: their other organizations by number, each with `admin` (of that organization), `edit`, `modules`,
  `actions`, `dashboards` and `groups` (of that organization).
- `limits`: their own [limits](organizations.md#limits): `linesPerSec`, `bytesPerSec`, `queries`, `queriesPerMin`,
  `queryRange` and `dashboards`.
- `require2fa`: they must use [two-factor login](security.md#14-two-factor-login-built); without it set up, their
  next login sets it up. Its secret is never in a file: each user sets it up with their own phone, and it stays when
  the file changes.
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).

```json
[
  { "name": "admin", "password": "$__file{/run/secrets/admin-password}", "admin": true },
  { "name": "ann", "password": "${ANN_PASSWORD}", "edit": true, "modules": ["*"], "dashboards": { "*": "view" },
    "groups": ["ops"], "orgs": { "2": { "admin": true, "modules": ["*"] } } },
  { "name": "bob@example.com", "modules": ["system"], "dashboards": { "home": "view" } }
]
```

What users set for themselves stays when their file changes: their stars, their home dashboard, the organization
they last switched to and their two-factor login. A new password logs them out everywhere, as in the UI; the same one doesn't, and isn't hashed
again (hashing is slow on purpose, so for hundreds of users `passwordHash` reads faster at start). Single sign-on and
the proxy don't change a provisioned user's groups: the file has them.

A users file that would leave the server without an admin, say by taking `admin` away from the last one, is bad: its
last good version stays, and the log says why. And the last admin is never removed: gone from the files, they stay,
made editable.

## Agents

An agent has what *Settings → Agents* sets for it:

- `name`: lowercase letters, digits and dashes, not `server`.
- `org`: its organization (none is 1).
- `token`, from a [secret](#secrets), at least 16 characters: what `install.sh agent` is given on the machine (it asks for it).
  Or `tokenHash`, the token's sha256 in hex, as `state.json` keeps it. A new token disconnects the agent, which
  then needs the new one.
- `modules`: what *Configure* sets per module, by its id: `disabled`, `settings` and `fields` (the top-level keys its
  messages keep; none is all).
- `fields` and `every`: what its built-in agent module sends, and how often in seconds (0: only when a module's
  status changes; default 30). Without `fields` it sends the default ones.
- `tags`: up to 20, lowercase letters, digits and dashes, to pick agents for a [roll-out](catalog.md#rolling-out-a-module).
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).

```json
{
  "name": "desk",
  "token": "${DESK_AGENT_TOKEN}",
  "modules": {
    "system": { "settings": { "every": "5" } },
    "logs": { "settings": { "unit": "nginx.service" } },
    "power": { "disabled": true }
  },
  "fields": ["name", "version", "status", "uptime", "modules"],
  "every": 60
}
```

Module settings are checked against the agent's modules while it's connected, else against the server's module of
the same id; a module neither knows takes any settings. The modules an agent reports stay as it reports them.

## On-call

[On-call](oncall.md) schedules (in `schedules/`) and escalation chains (in `chains/`) take what the on-call page's
editors set, with their `name` (lowercase letters, digits and dashes, unique on the server), `org` (none is 1) and
`editable`:

```json
{
  "name": "platform",
  "zone": "Europe/Rome",
  "layers": [
    { "name": "Everyone", "people": ["amy", "tony", "ben"], "start": "2026-11-16T09:00", "days": 7 },
    { "name": "Office", "people": ["cat"], "start": "2026-11-16", "days": 1,
      "only": [{ "days": ["mon", "tue", "wed", "thu", "fri"], "from": "09:00", "to": "17:00" }] }
  ],
  "overrides": [{ "user": "ben", "from": "2026-12-24T00:00", "to": "2026-12-27T00:00" }]
}
```

```json
{
  "name": "platform",
  "steps": [
    { "schedule": "platform", "wait": "10m" },
    { "users": ["tony"], "wait": "30m" },
    { "group": "ops", "wait": "30m" }
  ],
  "repeat": 1
}
```

A chain may name schedules, groups and users that files higher up add. A provisioned schedule's people can still
add and remove overrides in the UI: when the file changes, its own overrides are replaced and those added in the UI
stay. Contact routes aren't provisioned: each person sets their own (or an admin does).

## SLOs

[SLOs](slo.md) (in `slos/`) take what the SLO editor sets, with their `id` (lowercase letters, digits and dashes, up
to 28, unique on the server), `org` (none is 1) and `editable`. Good and total are `good` and `total` (two metric
queries), `goodRule` and `totalRule` (two recording rules), or `feed`, `field`, `op` and `value`:

```json
[
  { "id": "api", "name": "API availability", "target": 99.9, "window": "30d",
    "good": "sum(count_over_time({app=\"api\"} | json | status < 500 [5m]))", "total": "sum(count_over_time({app=\"api\"} [5m]))",
    "alerts": { "source": "alerts", "send": "route", "incident": true, "page": "platform" } },
  { "id": "web-up", "name": "Website up", "target": 99.5, "window": "month",
    "feed": "edge/probe", "field": "up", "op": "==", "value": 1 }
]
```

An SLO's alerts need their scheduler source (`alerts` here) in the same organization: provision it in `sources/`. The
SLO's recording rules and alerts come and go with it.

## Reports

[Reports](reports.md) (in `reports/`) take what *New report* sets, as `/api/reports` has them, with their `id`
(lowercase letters, digits and dashes, unique on the server), `org` (none is 1), `owner` (a user: the report runs as
them, with what they may see and send) and `editable`:

```json
{ "id": "ops-weekly", "name": "Ops, weekly", "owner": "ann", "dashboard": "ops", "time": { "from": "now-7d", "to": "now" },
  "formats": ["pdf"], "paper": "a4", "landscape": true, "theme": "Daylight",
  "every": "weekly", "day": "mon", "at": "08:00", "tz": "Europe/Rome", "send": "server/notify", "channels": "mail" }
```

The dashboard and the notify source are checked when the report runs, so they can come from other files, or the UI;
a run that can't find them, or whose owner may not press the source's Send, fails and says why on the Reports page.
A provisioned report's schedule starts when the file is first read.

## Server settings

A settings file sets some of the server's settings, each by its name in `state.json`:

- `rules`: *Server settings → Rules*. A `profile` (`small`, `server` or `cluster`) fills in its log store, trace and
  push limits (`pushItems`, `pushOutput` in bytes, `pushReading`, `pushDecoding`, `pushBodyTime` in seconds) and
  `maxRecords` (rows each feed keeps in each of a module's [records](modules.md#records) tables), as picking it in the
  UI does; keys after it change single limits.
- `history`: *History*: `raw`, `stages`, `delete`, `logs` (seconds), `rules`, the exceptions by module or feed, and `streams`, the label rules
  (`[{"match": "{feed=\"desk/logs\", unit=\"noisy.service\"}", "logs": 86400}]`).
- `backup`: *Backups*: `enabled`, `every` (`daily`, `weekly`, `monthly` or `custom`), `interval`, `maxAge` and
  `limit`.
- `login`: *Login*: `disabled`, `autoLogin`, `publicUrl`, `adminPasswordsOnly`, `createUsers`, `groupMap`, `oidc`
  (`enabled`, `issuer`, `clientId`, `clientSecret`, `scopes`, `userClaim`, `groupsClaim`, `label`) and `proxy`
  (`header`, `groupsHeader`, `trusted`).
- `audit`: *Audit*: `keep` (seconds), `forward` (`udp://`, `tcp://` or `tls://host:port` for a SIEM's syslog, or an
  `http(s)://` webhook) and `auth`, the webhook's `Authorization` header, like `"Bearer ${SIEM_TOKEN}"`.
- `objectStore`: *Logs → Object storage*: `enabled`, `endpoint`, `region`, `bucket`, `prefix`, `pathStyle`,
  `accessKey`, `secretKey`, `encryption`, `after` (seconds) and `cache` (bytes). Give the keys as secrets, like
  `"$__file{/run/secrets/s3-secret}"`; as with keys typed into the UI, they're never sent to browsers.
- `cluster`: *Cluster*: `replicas`, `storage` and `folderMax`, and `key`, the secret its instances sign requests
  with, if you'd rather give them one than have the first instance make it.
- `orgsOn`: whether [organizations](organizations.md) are on.
- `orgModules`: the modules organizations' server sources may use, like `["probe", "weather"]` (*Server settings →
  Organizations*; none by default). Sources of other modules in an organization other than 1 don't run, unless a
  provisioning file locks them.
- `traces`: *Traces*, [tail sampling](traces.md#tail-sampling): `tailSampling`, `keepErrors`, `slowerThan`
  (seconds), `share` (percent), `services` (service → percent), `wait` (seconds) and `memory` (bytes). With a
  `profile` in `rules`, `memory` defaults to that profile's.
- `assistant`: *Assistant*, [the chat](assistant.md#setting-it-up): `provider` (`anthropic` or `openai`), `url`,
  `model`, `key` (give it as a secret, like `"${ANTHROPIC_API_KEY}"`; it's never sent to browsers), `users`, `groups`,
  `orgs`, `requestTokens`, `userDayTokens`, `orgDayTokens`, `keepDays` and `keepPerUser`.
- `oncall`: [on-call](oncall.md)'s `keepDays`, how long resolved pages are kept (default 30).
- `catalogs`: *Modules*, the [module catalogs](catalog.md#catalogs): a list of `{"name", "url", "branch", "key"}`
  (`branch` and the pinned publisher `key` may be left out).
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).

A setting is set as a whole: what it leaves out is as on a new server, not as it was. Settings it doesn't name stay
editable in the UI.

```json
{
  "rules": { "profile": "small", "maxRate": 10485760 },
  "backup": { "enabled": true, "every": "weekly", "limit": 4 },
  "login": {
    "publicUrl": "https://dash.example.com",
    "adminPasswordsOnly": true,
    "oidc": { "enabled": true, "issuer": "https://auth.example.com/application/o/unidash/", "clientId": "unidash",
      "clientSecret": "${OIDC_CLIENT_SECRET}" }
  },
  "orgsOn": true
}
```

What the UI couldn't do isn't done from a file either: login isn't turned off while there are other users, shared
cluster storage needs object storage, object storage keeps its endpoint and bucket while log chunks are in it, and
organizations aren't turned off while there are others. Such a setting is logged and stays as it was.

## Secrets

In a source's settings, and in any value of a users, agents or settings file, `${NAME}` is replaced by the
environment variable `NAME`, and `$__file{/path}` by the content of that file, without the spaces and newline around
it. A relative path is in the provisioning folder. The names are letters, digits and `_`; anything else with a `$`,
like `$5`, stays as it is. A variable that isn't set, or a file that can't be read, makes the file bad, so a typo
never sets an empty password.

This way the files can go in git, and the secrets come from systemd's `Environment=` or `LoadCredential=`, Docker
secrets, or a Kubernetes Secret. UniDash keeps the values in its state file, which only its user can read, as it does
for secrets typed into the UI; passwords and agent tokens only as hashes. Settings a module marks secret, the single
sign-on client secret, the audit webhook's header and the object storage keys are never sent to browsers, provisioned
or not. Dashboards, organizations and groups aren't expanded: dashboards are sent to browsers, so they should hold
nothing secret.

## Read-only in the UI

Provisioned items carry a *Provisioned* badge: on the dashboard list and in the menu, in *Server sources*,
*Recording rules*, *Users*, *Groups*, *Agents*, *Organizations*, *On-call* and *SLOs*, and on each server setting a file sets. The UI
doesn't offer to change or delete them, and the API refuses to, with `409 Conflict` and `provisioned from <file>:
change the file instead`. That goes for a dashboard's settings, widgets, background and restoring a version; for a
user's permissions, limits, memberships of organizations and own password; for an agent's configuration; and for an
organization's name, limits and history settings.

`"editable": true` on an item lets the UI change it anyway, until its file is next read: when the file (or a secret
file it reads) changes, or the server starts. It's for trying something out before putting it in the file. Who may
see a dashboard can always be changed.

## Reloading

Every 15 seconds UniDash compares each file's time and size, and those of the secret files it reads, with the last
check. Only files that changed are read again; a secret file changing reloads the sources that read it. A sources
file that changes restarts only the sources whose settings changed.

A bad file (broken JSON, an unknown key, a missing module, a check that fails, a secret that can't be read) is logged
with what's wrong, and what it last gave stays as it was, also after a restart. The other files still load. If the
provisioning folder itself can't be read, for a moment while a volume is mounted for example, nothing changes until
it can.

Every change is written to the server's log and the audit log, by *provisioning*, like "Changed dashboard ops from
dashboards/ops.json".

Restoring a backup with its settings (*Backups → Restore*) puts back provisioned items as the backup has them, so
right after, every file is read and applied again, as if each had changed: provisioned items are as the files say,
and what the files no longer have goes.

## Removed items and name conflicts

An item gone from the files (its file deleted, or the item taken out of it) is deleted, like deleting it in the UI:
a dashboard with its versions and background, a source with its folder, a user with their logins, an agent (it's
disconnected), a group (its members leave it). With `-provision-delete-removed=false` it stays instead, no longer
provisioned, so it can be changed and deleted in the UI.

Some stay anyway, made editable, and the log says why: the server's last admin; organization 1; and an organization
that still has something in it (dashboards, agents, sources, groups, tokens and so on), since deleting it would delete
them. Delete that one in the UI, which says what goes. A setting gone from the files stays as it is, no longer
provisioned.

A file's item with the same name (or slug, or an organization's number, or a setting) as one made in the UI takes it
over: from then on it's provisioned.
The dashboard as it was is kept in its [versions](dashboards.md#versions). When two files have an item of the same
name, the first file in path order (`dashboards/a.json` before `dashboards/b.json`) has it; the other is logged and
skipped. If the first file loses it, the other one's takes over at the next check.

## Docker and Kubernetes

In a container, mount the folder read-only at `/etc/unidash/provisioning` (or anywhere, with `-provision`), like
`-v ./provisioning:/etc/unidash/provisioning:ro`, and pass the secrets as environment variables (`-e NTFY_TOKEN=…`)
or Docker secrets (`$__file{/run/secrets/…}`).

In Kubernetes, mount one ConfigMap per subfolder, like `dashboards` at `/etc/unidash/provisioning/dashboards`.
ConfigMap files are links into a hidden folder, which UniDash follows, and an updated ConfigMap is picked up within
a minute or so (Kubernetes' own delay plus UniDash's 15 seconds). Secrets go in environment variables or a mounted
Secret read with `$__file{…}`.

Users' passwords and agents' tokens go well in a Secret mounted as files, read with `$__file{…}`.
