# Provisioning

Provisioning sets up dashboards, server sources and recording rules from files, so they can be kept in git and rolled
out with Ansible, NixOS, Docker or a Kubernetes ConfigMap. Notification channels and scheduler rules are sources too
(of the `notify` and `scheduler` modules), so the same files cover them. UniDash reads the files at start and checks
them every 15 seconds. When one changes, what it defines is added, changed or removed. Provisioned items are read-only
in the UI, and everything made in the UI is left alone.

- [The folder](#the-folder)
- [Dashboards](#dashboards)
- [Sources](#sources)
- [Recording rules](#recording-rules)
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
  dashboards/*.json
  sources/*.json
  recording/*.json
```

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
  [Sharing](dashboards.md#sharing)).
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
*Who can see it*, and that survives reloads.

## Sources

A source has the same fields as in *Server settings → Server sources*:

- `name`: its feed is `server/<name>`. Lowercase letters, digits and dashes.
- `module`: an installed module.
- `settings`: the module's settings by key, as listed in its `module.json`. Values may read secrets from the
  environment or from files: see [Secrets](#secrets).
- `runAs`: the user whose permissions its key has; empty means full access.
- `editable`: see [Read-only in the UI](#read-only-in-the-ui).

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

The scheduler's `rules` setting is its rules as JSON (the format is at the top of `schedule.go`); keeping them in a
file of their own, as here, keeps the sources file readable. A `runAs` user must already exist.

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

## Secrets

In a source's settings, `${NAME}` is replaced by the environment variable `NAME`, and `$__file{/path}` by the content
of that file, without the spaces and newline around it. A relative path is in the provisioning folder. The names
are letters, digits and `_`; anything else with a `$`, like `$5`, stays as it is. A variable that isn't set, or a
file that can't be read, makes the file bad, so a typo never sets an empty password.

This way the files can go in git, and the secrets come from systemd's `Environment=` or `LoadCredential=`, Docker
secrets, or a Kubernetes Secret. UniDash keeps the values in its state file, which only its user can read, as it does
for secrets typed into the UI. Settings a module marks secret are never sent to browsers, provisioned or not. Only
sources' settings are expanded: dashboards are sent to browsers, so they should hold nothing secret.

## Read-only in the UI

Provisioned items carry a *Provisioned* badge: on the dashboard list and in the menu, in *Server sources* and in
*Recording rules*. The UI doesn't offer to change or delete them, and the API refuses to, with `409 Conflict` and
`provisioned from <file>: change the file instead`. That goes for a dashboard's settings, widgets, background and
restoring a version.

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

## Removed items and name conflicts

An item gone from the files (its file deleted, or the item taken out of it) is deleted, like deleting it in the UI:
a dashboard with its versions and background, a source with its folder. With `-provision-delete-removed=false` it
stays instead, no longer provisioned, so it can be changed and deleted in the UI.

A file's item with the same name (or slug) as one made in the UI takes it over: from then on it's provisioned.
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

Users, groups, agents and the server settings (rules, history, backups, login) aren't provisioned yet: set them in
the UI, or restore them from a backup.
