# Plan: everything Loki and Grafana have that UniDash doesn't

Status (2026-11-16): phases 1 to 10 are built; phase 11 (operations) is being built, as
[operations.md](operations.md) says.
- Phase 1: the log format and `logs` in module.json, the log store, retention, limits, profiles, backups, moving old
  tables, the agent's state folder and its confirmed log queue, the journal module on the store.
- Phase 2: LogQL over logs and numeric history, the query API (volume, patterns, fields, labels, context, live tail,
  delete), API tokens, the Loki-compatible API, self-monitoring.
- Phase 3: the Explore page.
- Phase 4: `unidash tail` and the files module, the docker module, syslog, Loki and OTLP receivers, pushes to
  UniDash's own port (Loki and OTLP), `unidash pipe` (parse, relabel, redact, sample at the edge).
- Phase 5: query rules with `for`, no data, per-series alert states, resolved and repeat notifications, routing,
  grouping, templates, silences and quiet hours (the scheduler module), the notify module (ntfy, Telegram, email,
  Discord, Slack, Gotify, Matrix, Pushover, webhook), recording rules, annotations.
- Phase 6: the dashboard time range, widget options, variables, query panels with display settings, thresholds,
  mappings, overrides, transformations, data links and inspect, and the panel elements (state timeline, status
  history, histogram, Markdown, alert list, dashboard list) in ui.js, used as query panel visualizations (state
  timeline, status history, histogram, text), the built-in Text and Dashboard list widgets and the scheduler's Alerts
  widget, and Add to dashboard from Explore (39).
- Phase 7: actions that return data (with `cache` for queries), the prometheus, influxdb, sql and jsonapi modules, and
  the query panel's source picker.
- Phase 8: versions, folders, tags, search, stars and home dashboards, playlists and kiosk mode, groups (also in
  *Who can see it*), OIDC single sign-on and trusted proxy headers, provisioning (59: dashboards, sources and
  recording rules; not users and groups), library widgets (60) and snapshots (61).
- Phase 9: object storage (69: chunks older than a setting move to an S3-compatible bucket, read back through
  an LRU cache on disk; the index stays in `logs.sqlite`, and keys are laid out by organization and day so per-day
  index files can join them later).
  Also query splitting and the results cache (70: parts per hour, several at once, sized by the profile; metric
  results of wholly past parts cached in memory, Redis or memcached, keyed by the caller's permissions and dropped
  when late lines, deletes or retention change their times), agents with several server addresses (71: next address
  on failure, back to the first when it answers again, pins per address) and audit events in the log store (78: the
  admin-only feed `server/audit`, kept a year, and forwarding to a SIEM as syslog or a webhook). Then cluster mode
  ([cluster.md](cluster.md)): shared state in PostgreSQL (72), server roles with forwarding (73), gossip membership,
  the ring, leases, and logs and chart history spread over instances in `local` or `shared` storage (74), live data
  and server sources placed once across instances (75), organizations with a switcher (76) and limits per
  organization and user (77). Next: phases 10 (traces and profiles) and 11 (operations). Phase 12 (Windows and macOS
  agents) waits.

Changes from the spec below: lines over a feed's lines-a-second limit are slowed down rather than dropped, lines over
its label combinations keep their labels as fields, fields don't split a metric's series (like Loki's structured
metadata), memory only ever holds lines on their way to disk (durability *safe* or *fast*), and per-chunk token
filters (item 18) are left for later: they'd add 40–100 % to the store for little gain at home sizes.

The goal: UniDash does everything people run the Grafana stack for (Loki for logs, Grafana for dashboards and
alerting, and the rest of the stack: traces, profiles, on-call, SLOs, synthetic checks), from a Raspberry Pi to a
cluster. The same binary runs everywhere: modules decide what it collects and shows, and settings decide how big it
runs (memory, storage, how many machines). What isn't enabled costs nothing.

- [What UniDash has today](#what-unidash-has-today)
- [Where things go: module, binary, server, web](#where-things-go)
- [From a Raspberry Pi to a cluster](#from-a-raspberry-pi-to-a-cluster)
- [What's missing](#whats-missing)
- [Specs](#specs)
- [Plan](#plan)
- [Decisions](#decisions)

## What UniDash has today

- **Logs**: the `logs` module streams the systemd journal from each agent, one machine or all merged (`*/logs`).
  The log viewer (`ui.logs`) colors levels, filters, searches, follows, downloads and opens larger.
- **Storage**: modules that declare a `table` have messages saved in SQLite (`logdb.sqlite`), with retention,
  downsampling of numbers (average, lowest, highest), per-module and per-feed exceptions, and a size cap. Text is
  deleted when its time as received is up (7 days by default). `GET /api/history` returns numbers only.
- **Live data**: one stream per dashboard, `GET /api/stream` and `unidash watch` for modules.
- **Rules**: the scheduler (one engine: WHEN → IF → DO) runs on schedules or when data changes (`temps.cpu > 95 for
  3` readings) and can press buttons, wait and show notices.
- **Dashboards**: grid layout, many chart types (line, area, bar, heatmap, pie, radar, scatter), zones, value
  colors, gradients, sync between charts, stats legends, maps, Sankey, treemaps, network graphs, 3D, themes,
  public dashboards, export and import, backups, audit, users with per-module and per-button permissions.

## Where things go

Each feature goes in the lowest layer that can do it well.

| Layer | Ships in | Takes |
|---|---|---|
| **Module** | UniDash-Modules | Anything that collects, converts, sends or draws, and works with today's module API: collectors, receivers on their own port, notification channels, data-source queries, widgets |
| **Binary helper** | the `unidash` binary, as a subcommand (like `unidash watch`) | Heavy or delicate work that many modules share and that should be fast and correct: tailing files with rotation, the parse/relabel pipeline. Modules call it; it does nothing by itself |
| **Agent** | the agent | Getting data off a machine reliably: buffering to disk while the server is away, a state folder for modules |
| **Server** | the server | Anything that stores, indexes, queries or authorizes; listens on UniDash's own port; changes `module.json` or the dashboard format; or that every module relies on |
| **Web** | `web/` (ui.js, app.js), served by the server | UI elements and dashboard features: the time picker, variables, the Explore page, panel editing |

A module can't store logs where queries reach them, add routes to UniDash's port, change `module.json`, or check
permissions. So storage, querying, authorization and the dashboard format are server work. Everything at the edges
(where logs come from, where alerts go, what a widget looks like) stays in modules.

## From a Raspberry Pi to a cluster

Nothing is left out because it's big. Instead, every feature follows these rules, so a Pi pays only for what it uses
and a company can switch on the rest:

- **Off until enabled, free while off**: an optional feature starts no goroutines, keeps no memory and opens no
  ports until a setting or a module turns it on.
- **Sizes come from settings, never constants**: memory for recent lines, chunk size, query concurrency, caches and
  retention, all in *Server settings*. **Profiles** set them together: *Small* (a Raspberry Pi: 64 MB for logs in
  memory, 2 queries at a time), *Server* (the default) and *Cluster*. Each value can still be changed.
- **Interfaces from day one**: storage goes through one interface (put, get, list, delete chunks), with local disk
  first and object storage later. Taking lines in, querying and evaluating rules are separate parts that talk
  through interfaces, so a cluster can run them in different processes without a rewrite.
- **Organizations from day one**: everything stored carries an organization id (always 1 until organizations are
  turned on), so multi-tenancy later is a setting, not a migration.
- **One binary, roles by setting**: `unidash serve` runs everything (the default). In a cluster, each instance gets
  roles (`ingest`, `query`, `rules`, `compact`, `web`) and finds the others.
- **Standard library first**: a dependency only where a protocol needs one (a PostgreSQL driver). S3 signing,
  snappy and protobuf decoding for the Loki and OTLP formats are small enough to write.

## What's missing

**Where**: M module, B binary helper, A agent, S server, W web. **Phase**: see [Plan](#plan).

### Getting logs in (Loki, Promtail and Alloy)

| # | Feature | Where | Phase |
|---|---|---|---|
| 1 | A log format for modules: timestamp, line, level, labels, fields; `"logs"` in module.json | S | 1 |
| 2 | Several lines per message, so busy sources don't pay per-message overhead | S | 1 |
| 3 | Agent spool: log feeds buffer on disk while the server is unreachable and are replayed in order | A | 1 |
| 4 | A state folder on agents (`$UNIDASH_STATE`), for journal cursors and file offsets | A | 1 |
| 5 | Journal module: labels (unit, identifier, level), a cursor so restarts neither repeat nor miss lines | M | 1 |
| 6 | File tailing on Linux, Windows and macOS: globs, rotation, multi-line entries (stack traces), offsets kept across restarts | B + M | 4 |
| 7 | Docker and Podman container logs, labeled by container, image and compose project | M | 4 |
| 8 | Syslog receiver (RFC 3164 and 5424, UDP and TCP), for routers, NAS, switches and firewalls | M | 4 |
| 9 | Loki push receiver (JSON and protobuf), so Alloy, Promtail, Fluent Bit, Vector and Docker's Loki driver can send to UniDash | M, then S | 4 |
| 10 | OpenTelemetry (OTLP) logs receiver | M | 4 |
| 11 | Pipeline stages: parse JSON, logfmt, regex; detect the level; turn fields into labels; drop, sample, redact secrets | B | 4 |
| 12 | Push endpoint on UniDash's own port with per-source push keys (the open push proposal) | S | 4 |
| 13 | Per-feed limits: lines per second, label cardinality, line length | S | 1 |
| 14 | Out-of-order lines within a window, and dropping exact duplicates | S | 1 |

### Storing logs (Loki)

| # | Feature | Where | Phase |
|---|---|---|---|
| 15 | A log store: compressed chunks per stream, a label index, recent lines in memory | S | 1 |
| 16 | Retention for logs by age per feed, module or label, plus a size cap; oldest go first | S | 1 |
| 17 | Deleting logs by query and time range (a secret logged by mistake) | S | 2 |
| 18 | Skipping chunks quickly for text searches (a token filter per chunk) | S | 2 |
| 19 | Log store in backups and restores | S | 1 |
| 20 | Moving the existing `logs` table into the log store | S | 1 |

### Querying (LogQL)

| # | Feature | Where | Phase |
|---|---|---|---|
| 21 | Stream selectors: `{feed="desk/logs", unit=~"nginx.*"}` | S | 2 |
| 22 | Line filters: `\|=`, `!=`, `\|~`, `!~` | S | 2 |
| 23 | Parsers: `json`, `logfmt`, `regexp`, `pattern`, `unpack` | S | 2 |
| 24 | Filters on parsed fields: `\| status >= 500 and duration > 1s` | S | 2 |
| 25 | `line_format`, `label_format`, `keep`, `drop` | S | 2 |
| 26 | Metric queries: `count_over_time`, `rate`, `bytes_rate`, `absent_over_time`, `sum/avg/min/max/topk by (…)`, `unwrap` with `avg/max/quantile_over_time` | S | 2 |
| 27 | The same metric functions over numeric history (`avg_over_time({feed="desk/system"} \| unwrap cpu [5m])`) | S | 2 |
| 28 | Label names, values, series, log volume, detected fields and patterns endpoints | S | 2 |
| 29 | Live tail filtered on the server | S | 2 |
| 30 | Loki-compatible HTTP API, so Grafana can use UniDash as a Loki data source and Loki clients can push | S | 4 |
| 31 | Query limits and cancelling: lines, series, time range, timeout | S | 2 |

### Exploring (Grafana Explore and Logs Drilldown)

| # | Feature | Where | Phase |
|---|---|---|---|
| 32 | Explore page: query editor with a label browser and completion, time range, shareable link | W + S | 3 |
| 33 | Volume histogram over the results, stacked by level; drag on it to zoom the time range | W | 3 |
| 34 | Fields under each line; click a value to filter by it or exclude it | W | 3 |
| 35 | Context: the lines before and after a match, in the same stream | W + S | 3 |
| 36 | Dedupe (exact, ignoring numbers, by signature), JSON prettify, local or UTC time, newest or oldest first | W | 3 |
| 37 | Patterns: similar lines grouped, with counts and a sparkline each | S + W | 3 |
| 38 | Log viewer that stays fast with 100,000 lines (draws only what's visible) | W | 3 |
| 39 | "Add to dashboard" from Explore | W | 6 |

### Alerting (Grafana Alerting and the Loki ruler)

| # | Feature | Where | Phase |
|---|---|---|---|
| 40 | Rules on queries: "rate of errors > 5 per minute for 5 minutes", "no data for 10 minutes" | S | 5 |
| 41 | Alert states (pending, firing, resolved), their history, an alerts page and an alert list widget | S + W | 5 |
| 42 | Notification channels: email, ntfy, Gotify, Telegram, Discord, Slack, Matrix, Pushover, webhook | M | 5 |
| 43 | Routing by labels and severity, grouping, repeat interval, resolved messages, message templates | S | 5 |
| 44 | Silences (by label, for a time) and quiet hours | S + W | 5 |
| 45 | Recording rules: a query evaluated on a schedule and saved as a numeric feed, for cheap long charts | S | 5 |
| 46 | Annotations: events on time charts (rule fired, reboot, deploy, a note), from rules, the API or a log query | S + W | 5 |

### Dashboards (Grafana)

| # | Feature | Where | Phase |
|---|---|---|---|
| 47 | Dashboard time range (last 15 minutes … 30 days, custom), passed to widgets | W | 6 |
| 48 | Options per widget, with an editor the widget provides | S + W | 6 |
| 49 | Query panel: a widget users build from a query, with no module to write | W | 6 |
| 50 | Panel settings: units, decimals, min and max, thresholds, value mappings, per-series overrides, legend | W | 6 |
| 51 | Transformations: reduce, rename, filter, join by time, calculated fields, group by, sort, limit | W | 6 |
| 52 | Variables: `$host`, `$unit`… from agents, label values or a list; feeds and queries use them | S + W | 6 |
| 53 | Data links: a click on a series or point opens a dashboard or Explore with its time and variables | W | 6 |
| 54 | Inspect: the data as a table (exists), CSV download, the query and its timing | W | 6 |
| 55 | New visualizations: state timeline, status history, histogram, text (Markdown), alert list, dashboard list | W | 6 |
| 56 | Dashboard versions: every save kept, compare, restore | S + W | 8 |
| 57 | Folders, tags, search, favorites, a home dashboard per user | S + W | 8 |
| 58 | Playlists and kiosk mode for wall screens | S + W | 8 |
| 59 | Provisioning: dashboards, rules and sources from files, kept in sync | S | 8 |
| 60 | Library widgets: one widget shared by several dashboards | S + W | 8 |
| 61 | Snapshots: a dashboard frozen with its data, shared read-only | S | 8 |

### Data sources (Grafana)

| # | Feature | Where | Phase |
|---|---|---|---|
| 62 | Actions that return data to the widget (for on-demand queries over a time range) | S + W | 7 |
| 63 | Prometheus, InfluxDB, SQL (PostgreSQL, MySQL, SQLite) and JSON API data sources | M | 7 |

### Access and running it (Grafana and Loki)

| # | Feature | Where | Phase |
|---|---|---|---|
| 64 | API tokens and service accounts: scoped (push only, read only…), expiring | S | 4 |
| 65 | Groups of users, with permissions given to the group | S | 8 |
| 66 | Single sign-on: OIDC (Authentik, Keycloak, Google…) and a trusted proxy header | S | 8 |
| 67 | Self-monitoring: lines in per second, dropped, store size, query times, as a feed and a dashboard | S | 2 |

### Agents on every platform

| # | Feature | Where | Phase |
|---|---|---|---|
| 96 | Agent builds for Windows (x86-64, ARM64) and macOS (Intel, Apple silicon), next to Linux's | A | 12 |
| 97 | Running as a service: a Windows service and a macOS launchd daemon, like systemd on Linux | A | 12 |
| 98 | Installing and approving modules as Administrator on Windows and root on macOS, with each platform's folders | A | 12 |
| 99 | Run scripts on Windows: `run.exe`, `run.ps1` (PowerShell) or `run.cmd`, since Windows has no executable bit | A | 12 |
| 100 | `platforms` in module.json (`linux`, `windows`, `darwin`): a module for another platform shows as not available instead of failing | S | 12 |
| 101 | The built-in `agent` module's data on all three platforms | A | 12 |
| 102 | Windows Event Log collector (System, Application, Security and chosen channels), labeled by channel, provider and level, through a `unidash winlog` helper | B + M | 12 |
| 103 | macOS unified log collector (`log stream`), labeled by subsystem, process and level | M | 12 |
| 104 | The system module (CPU, memory, disks, temperatures) and the power module's actions on Windows and macOS | M | 12 |
| 105 | Installers: a script or MSI for Windows, a script or package for macOS | A | 12 |

### Scale and enterprise (Loki and Grafana Enterprise)

| # | Feature | Where | Phase |
|---|---|---|---|
| 68 | Resource profiles (Small, Server, Cluster) setting memory, concurrency, cache and chunk sizes | S | 1 |
| 69 | Storage backends behind one interface: local disk, and S3-compatible object storage (AWS, MinIO, Ceph, R2, B2, GCS and Azure through their S3 APIs) | S | 9 |
| 70 | Query splitting by time and a results cache (in memory, or Redis and memcached by setting) | S | 9 |
| 71 | Agents with several server addresses, failing over between them | A | 9 |
| 72 | Shared state for clusters: settings, users and dashboards in PostgreSQL instead of the local state file | S | 9 |
| 73 | Server roles in one binary: everything (default), or `ingest`, `query`, `rules`, `compact`, `web` per instance | S | 9 |
| 74 | Cluster membership: instances find each other, streams spread over ingesters with replicas, queries split over queriers, one rule evaluator by election | S | 9 |
| 75 | Live data across instances: a dashboard on one sees feeds taken in by another | S | 9 |
| 76 | Organizations: separate users, feeds, dashboards, retention and limits per organization, off by default | S | 9 |
| 77 | Limits and quotas per organization and per user | S | 9 |
| 78 | Audit events in the log store, searchable and alertable, and sent on to a SIEM | S | 9 |
| 79 | Module catalog: browse, search, install and update modules from signed catalogs; root approval stays on each machine, or a fleet policy trusts chosen publishers | S + B | 11 |
| 80 | Fleet management: roll modules and agent versions out to agents from the UI, under that policy | S + A | 11 |

### Traces and profiles (Tempo and Pyroscope)

| # | Feature | Where | Phase |
|---|---|---|---|
| 81 | Trace receivers: OTLP, Zipkin and Jaeger formats | M | 10 |
| 82 | Trace store: spans in chunks, found by trace id, service and chosen attributes | S | 10 |
| 83 | Trace search, a subset of TraceQL: `{ resource.service.name = "api" && duration > 500ms }` | S | 10 |
| 84 | Trace view: waterfall, span details, a service graph built from spans, links between logs and traces by trace id | W | 10 |
| 85 | Metrics from spans (rate, errors, duration per service) through recording rules | S | 10 |
| 86 | Profile receivers (pprof push, OTLP profiles) and a profile store | M + S | 10 |
| 87 | Flame graph and profile comparison elements | W | 10 |

### Operations (Grafana OnCall, Incident, SLO, Synthetic Monitoring, k6, Reporting, Assistant)

| # | Feature | Where | Phase |
|---|---|---|---|
| 88 | Synthetic checks from chosen agents: HTTP, TCP, ping, DNS, certificate expiry, multi-step HTTP | M | 11 |
| 89 | On-call: schedules, rotations, overrides, escalation chains (notify A, then B after 10 minutes), acknowledge and resolve from the message | S + W | 11 |
| 90 | ~~Phone call and SMS channels~~ (dropped on 2026-11-16) | M | 11 |
| 91 | Incidents: a timeline gathering alerts, notes, annotations and who did what | S + W | 11 |
| 92 | SLOs: objectives on good and total queries, error budgets, burn-rate alerts over several windows, made as rules | S + W | 11 |
| 93 | Load tests: scripted load from chosen agents, reported as feeds | M | 11 |
| 94 | Reports: dashboards rendered to PDF or PNG on a schedule and sent through `notify` (needs a headless browser where it runs) | M | 11 |
| 95 | Assistant: answers questions and writes queries through the query API, with a cloud model or a local one (Ollama), in a chat widget | M + W | 11 |

## Specs

### 1. Log messages and `module.json`

A module becomes a log module by declaring `logs`:

```json
"logs": { "labels": ["unit", "identifier", "level"], "fields": true }
```

- A message is one entry, or `{ "lines": [ … ] }` for several. An entry is
  `{ "ts": "2026-11-14T10:00:00.123456789Z" | <unix ns>, "line": "text", "level": "error", "labels": { … }, "fields": { … } }`.
  Without `ts` the server stamps it on arrival. Without `level`, it's detected from the line (`error`, `warn`,
  `ERR`, `E`, journal priorities…).
- **Labels** pick the stream: `feed`, `agent` and `module` are always there, plus those the module lists. Few,
  low-cardinality values only (unit, container, host), never request ids. Limits: 15 labels, values up to 128
  bytes, 1,000 streams per feed by default (*Server settings → Rules*). Over the limit, extra labels become fields
  and the feed shows why.
- **Fields** are kept with the line and can be filtered and charted, but aren't indexed (structured metadata in Loki).
- A log module's messages go to the log store, not to a history table. Widgets still get them live as today.

### 2. The log store (server)

A new SQLite file, `logs.sqlite`, next to `logdb.sqlite`, in backups like it.

- `streams(id, feed, labels, hash, first, last)` and `stream_labels(stream, name, value)`, indexed by
  `(name, value)`: a selector finds its streams without reading any lines.
- `chunks(stream, t0, t1, lines, bytes, filter, data)`: up to about 256 KB of lines (or 15 minutes) per stream,
  compressed with the standard library's flate. Logs compress about 5–10 times. `filter` is a small token filter
  (a Bloom filter of words in the chunk), so `|= "timeout"` skips chunks that can't contain it.
- **Head**: each stream's unwritten lines stay in memory and queries read them too. They're also in a write-ahead
  table so a crash loses nothing.
- **Retention**: *Server settings → History* gains log rules: keep for N days, per feed, module or label selector,
  and the whole store has a size cap (`maxLogStore`). Deleting drops whole chunks; the delete API rewrites the few it
  cuts across.
- **Why chunks and not a full-text index**: SQLite FTS5 would answer text searches instantly, but its index is about
  as big as the text. Chunks plus token filters keep logs 5–10 times smaller and still search a home lab's logs fast
  (Loki makes the same trade). FTS5 stays an option per feed if searches turn out slow.
- **Migration**: the existing `logs` table is read into the log store once, then dropped.

### 3. Query language and API (server)

A subset of LogQL, written so Loki queries paste in and work:

```
{agent="nas", unit=~"smb.*"} |= "denied" != "guest" | logfmt | status >= 400 | line_format "{{.user}} {{.path}}"
sum by (unit) (rate({module="logs"} | level="error" [5m]))
quantile_over_time(0.95, {feed="server/web"} | json | unwrap duration_ms [5m]) by (path)
avg_over_time({feed="desk/system"} | unwrap cpu [10m])      # numeric history too
```

- **Parsing and planning**: parse to a tree, then pick streams from the label index, then chunks by time and token
  filters, then run the pipeline on each line. Metric queries step through time and aggregate. Work is split across
  streams and chunks in parallel, and stops early when the line limit is reached.
- **Numeric history** shows up as streams whose entries are the table's rows, so the same metric functions chart
  and alert on `cpu` or `temp` with no second language.
- **API** (native; the Loki-compatible paths in phase 4 translate to these):
  - `GET /api/query?q=&from=&to=&limit=&direction=&step=` → lines, or series for a metric query
  - `GET /api/query/labels`, `/api/query/labels/{name}/values`, `/api/query/series`
  - `GET /api/query/volume`, `/api/query/fields`, `/api/query/patterns`, `/api/query/context?stream=&ts=&before=&after=`
  - `GET /api/query/tail?q=` live, filtered on the server
  - `POST /api/query/delete` (admin)
- **Permissions**: a query only sees feeds of modules the user may see; a server source's token sees what its *Runs
  as* user sees. Public dashboards' panels can only run their saved queries.
- **Limits**: 5,000 lines, 500 series, 30 days per query, 30 seconds, all in *Server settings → Rules*.

### 4. Getting logs in

- **Journal (`logs` module)**: labels `unit`, `identifier`, `level` from `PRIORITY`; keeps its cursor in
  `$UNIDASH_STATE` and starts with `--after-cursor`, so a restart neither repeats nor loses lines.
- **`unidash tail` (binary)**: follows files by glob (`/var/log/*.log`, `/srv/app/**/*.log`), handles rotation
  (rename and copy-truncate), joins multi-line entries by a start pattern, keeps offsets in `$UNIDASH_STATE`, prints
  log entries. The `files` module wraps it: settings are the globs, labels and multi-line pattern.
- **`unidash pipe` (binary)**: reads entries, runs stages from a setting: `json`, `logfmt`, `regex`, `level`,
  `labels` (fields to labels), `drop` (by match), `sample`, `redact` (patterns like tokens and passwords become
  `***`), `limit` (lines per second). Any collector can pipe through it.
- **Docker module**: lists containers through the Docker or Podman socket, follows each one's logs, labels
  `container`, `image`, `compose_project`, `compose_service`; picks up containers as they start.
- **Receivers** (server sources, each listening on its own port first):
  - `syslog`: UDP and TCP, RFC 3164 and 5424; labels `host`, `app`, `facility`, `level`.
  - `loki`: `POST /loki/api/v1/push`, JSON and protobuf with snappy, labels taken from the pushed streams.
  - `otlp`: OTLP/HTTP logs, JSON and protobuf; resource attributes become labels (only the few configured),
    the rest fields.
  - Each has a push key setting and optional TLS. In phase 4 the server's push endpoint
    (`POST /api/push/<source>`, per-source keys) hands bodies to the source's process, so they can share UniDash's
    port and certificate instead.
- **Agent spool**: log feeds write to a file in the agent's data folder while the server is away (up to a size,
  default 256 MB, oldest dropped first, and counted), and replay in order when it's back. The server accepts lines up
  to an hour out of order per stream and drops exact duplicates.

### 5. Explore (web, with the query API)

`/explore`, in the menu for users who can see any log or history feed.

- Query box with completion of labels and values, a label browser beside it, and the last queries.
- Time range picker (relative and absolute), and live mode.
- Logs view: volume histogram by level at the top (drag to zoom), then the lines in `ui.logs`. Each line opens to
  show its labels and fields, with filter-for and filter-out buttons, and *Show context*.
- Dedupe, prettify JSON, wrap, local or UTC time, sort order.
- *Patterns* tab: the lines grouped into patterns (`<_>` where they vary), each with a count and a sparkline; click
  one to filter by it.
- Metric queries show as a chart with a table.
- The URL holds the query and range, so a link opens the same view. *Add to dashboard* comes with the query panel
  (phase 6).

### 6. Alerting

The scheduler stays the one engine; it gains:

- **WHEN a query**: `when sum by (unit) (rate({module="logs"} | level="error" [5m])) > 0.1 for 5m`, checked every
  `interval`; `when no data for 10m`. One rule can fire separately per series (per `unit` here).
- **Alert states**: pending → firing → resolved, with labels and the values that fired it, kept in history. An
  *Alerts* page and an `alertList` widget show what's firing; *Acknowledge* stops repeats.
- **`notify` steps** go to channels. Channels are a module, `notify`: a server source whose settings hold the
  channels (email over SMTP, ntfy, Gotify, Telegram, Discord, Slack, Matrix, Pushover, webhook) and whose hidden
  action `send` delivers a title, text, severity and link. New channels are new modules, with no server change.
- **Routing**: by labels and severity to channels, grouping alerts that fire together, a repeat interval, a message
  when resolved, and templates (`{{ .labels.unit }} errors at {{ .value }}/s`).
- **Silences** by label matchers for a time, and quiet hours (only `critical` at night).
- **Recording rules**: a query evaluated every N minutes and saved as a numeric feed (`server/rec-<name>`), charted
  and alerted on like any feed.
- **Annotations**: `POST /api/annotations` and rule steps add events (time, text, tags, optional end); time charts
  show them as markers, with their text on hover; a log query can also show each match as one.

### 7. Dashboards

- **Time range**: a picker in the bar (last 5 minutes … 30 days, or from–to). Widgets get `this.range` and a
  `range(r)` callback; charts reload history for it. Dragging across a time chart zooms the whole dashboard.
- **Widget options**: a dashboard widget gains `options` (JSON, up to 16 KB). `widget.js` can export
  `static editor(options, done)`, shown in the widget's *Edit* dialog.
- **Query panel**: a built-in widget made from a query instead of a module, so it ships with the server. Its
  options:
  - the query: a log or metric query, or a feed with fields;
  - the visualization: time series, bars, stat, gauge, bar gauge, table, logs, heatmap, pie, state timeline,
    status history, histogram, map or text;
  - display: unit, decimals, min and max, thresholds, value mappings (`0` → "Off" in gray), per-series overrides
    (color, axis, unit, hidden), legend;
  - transformations, applied in order: reduce, rename, filter by name, join by time, calculate field, group by,
    sort, limit.
- **Variables**: the dashboard defines `host` (from the agents), `unit` (label values of a query), a custom list or a
  text box. They show as pickers in the bar; a widget's feed can be `$host/system` and queries can use `$unit`. The
  server resolves them, checking permissions as usual.
- **Data links**: options on series and points: `/d/host-details?var-host=${__series.labels.agent}&from=${__from}`.
- **New UI elements**: `stateTimeline` (states as colored bands over time, like online/offline), `statusHistory`
  (a grid of cells by time), `histogram` (values bucketed), `markdown` (text), `alertList`, `dashboardList`.
- **Versions**: each save keeps the previous one (up to 50); *Dashboard settings → Versions* compares and restores.
- **Folders, tags, search and favorites** on the dashboard list; each user picks a home dashboard.
- **Playlists**: a list of dashboards shown in turn, every N seconds, in kiosk mode (`?kiosk`: no menu, no cursor).
- **Provisioning**: dashboards, rules, sources and channels from files in `/etc/unidash/provisioning`, reloaded when
  they change and read-only in the UI.
- **Library widgets** and **snapshots** last, if wanted.

### 8. Data sources

- **Actions that return data**: an action declared `"returns": "json"` gives its output to the widget:
  `await this.act('query', { from, to, q })`. Cached briefly by arguments.
- **Modules**: `prometheus` (PromQL, range queries), `influxdb` (Flux and InfluxQL), `sql` (PostgreSQL, MySQL,
  SQLite; read-only connection), `jsonapi` (poll a URL, map with JSON paths). The query panel lists them as sources
  next to UniDash's own queries.

### 9. Access and running it

- **API tokens and service accounts**: tokens with a scope (`push`, `read`, a user's rights), an expiry and a last-used
  time, under *Server settings → Tokens*. Loki clients, Grafana and scripts use them.
- **Groups**: users belong to groups; permissions can be given to groups.
- **Single sign-on**: OIDC login, mapping a claim to groups; or a trusted header from a reverse proxy (Authelia,
  oauth2-proxy).
- **Self-monitoring**: `server/self` feed and a built-in dashboard: lines in per second by feed, dropped lines,
  store size, chunk counts, query times, spool sizes on agents.

### 10. Scaling out

- **Object storage** (built for chunks, objstore.go): chunks and closed index files go to an S3-compatible bucket;
  each instance keeps recent ones on local disk as a cache (size by setting). The local backend stays the default
  and the one a Pi uses. Chunks live at `<prefix>chunks/<org>/<day>/<stream>/<id>-<hash>`; a day's index file can
  go to `<prefix>index/<org>/<day>` next to them.
- **Index for clusters**: the label index is written per period (a day) as a file next to its chunks, so any querier
  can read it from the bucket; the open period lives with the ingesters.
- **Shared state** (decided: PostgreSQL in cluster mode): the state file's contents (settings, users, dashboards,
  rules) move behind an interface with two backends: the local file (a single instance) and PostgreSQL (cluster
  mode).
- **Membership** (decided: built in, no etcd or Consul): instances join with a list of peers or a DNS name and
  gossip who's alive. Streams are placed on
  ingesters by hashing their labels, with a replication factor (default 1, 3 in a cluster). Queriers split queries
  by time and by stream and merge the results. Rule evaluation runs on one instance, chosen by election. Live streams
  pass between instances so any web instance serves any dashboard.
- **Agents** take a list of server addresses (or one behind a load balancer) and move to the next when one fails;
  their spool covers the gap.
- **Organizations**: when turned on, users belong to organizations, every request carries one, and each has its own
  feeds, dashboards, retention and limits. An admin of the whole server manages them.

### 11. Traces and profiles

- Receivers are modules, like the log receivers: `otlp` also takes traces and profiles, plus `zipkin` and `jaeger`.
- Spans are stored like log lines: chunks per service, with a trace id index (a Bloom filter per chunk, as Tempo
  does) and the attributes chosen in settings as labels.
- The query language gets trace queries, a TraceQL subset, and span metrics (rate, errors, duration) for recording
  rules and alerts.
- The web gets a trace view (waterfall and span details), a service graph (the `network` element), and a flame
  graph for profiles, with a comparison of two time ranges. Log lines with a trace id link to their trace.

### 12. Operations

- **Synthetic checks** (`probe` module, on any agent): HTTP (status, body match, timing phases), TCP, ping, DNS,
  certificate expiry, and multi-step HTTP; results are feeds with history, so SLOs and alerts use them.
- **On-call**: schedules with rotations and overrides, escalation chains, and acknowledging or resolving from the
  notification (a link back to UniDash, or a reply where the channel allows it). Phone and SMS are channel modules.
- **Incidents**: opened by hand or by a rule; a timeline of the alerts, notes, annotations and actions, and who did
  them.
- **SLOs**: an objective (99.9 % over 30 days) on a good and a total query; UniDash makes the recording rules, the
  error budget chart and the burn-rate alerts.
- **Load tests, reports and the assistant** are modules: they need nothing from the server beyond the query API,
  `notify` and actions that return data. Each declares what it needs (`requires: ["chromium"]` for reports), so a
  Pi that hasn't installed it runs none of it.

## Plan

Each phase ends with something usable, docs updated, gallery or examples where it applies.

| Phase | Builds | Mainly in | Size |
|---|---|---|---|
| 1. Log foundation | Log format and `logs` in module.json (1, 2), log store with head, retention, size cap, backups, migration (15, 16, 19, 20), limits, out of order and duplicates (13, 14), resource profiles (68), agent state folder and spool (3, 4), journal module upgrade (5), following the rules in [From a Raspberry Pi to a cluster](#from-a-raspberry-pi-to-a-cluster) | S, A, M | L |
| 2. Queries | LogQL subset for logs, then metrics, numeric history as streams (21–27), labels, volume, fields, patterns, tail, context (28, 29, 35), limits (31), delete (17), token filters (18), self-monitoring (67) | S | L |
| 3. Explore | The Explore page (32–37), a faster `ui.logs` (38) | W | M |
| 4. More sources | `unidash tail` and the files module (6), Docker (7), syslog (8), Loki and OTLP receivers (9, 10), `unidash pipe` (11), API tokens (64), push endpoint (12), Loki-compatible API (30) | B, M, S | L |
| 5. Alerting | Query rules with `for` and no data (40), alert states, page and widget (41), `notify` module (42), routing, templates, silences, quiet hours (43, 44), recording rules (45), annotations (46) | S, M, W | L |
| 6. Dashboards | Time range (47), widget options (48), query panel with settings and transformations (49–51), variables (52), links (53), inspect (54), new elements (55), Add to dashboard (39) | W, S | L |
| 7. Data sources | Actions returning data (62), Prometheus, InfluxDB, SQL and JSON modules (63) | S, M | M |
| 8. Admin and sharing | Versions (56), folders and search (57), playlists and kiosk (58), provisioning (59), groups (65), single sign-on (66), library widgets and snapshots (60, 61) | S, W | L |
| 9. Scale-out | Object storage (69), query splitting and cache (70), agent failover (71), PostgreSQL state (72), roles and clusters (73–75), organizations and quotas (76, 77), audit in the log store (78) | S, A | XL |
| 10. Traces and profiles | Receivers, stores, queries, views and span metrics (81–87) | M, S, W | XL |
| 11. Operations | Synthetic checks (88), on-call and phone channels (89, 90), incidents (91), SLOs (92), load tests (93), reports (94), assistant (95), module catalog and fleet (79, 80) | M, S, W | XL |
| 12. Windows and macOS agents | Builds, services, installing and approving, run scripts, `platforms`, the agent module, Event Log and unified log collectors, system and power modules, installers (96–105) | A, B, M, S | L |

Phases 1 → 2 → 3 are in order (each needs the one before). 4 needs 1; its Loki-compatible API needs 2. 5 needs 2.
6 needs 2 for query panels, but its time range and widget options could start any time. 7 needs 6. 8 is
independent and can be split up. 9 needs 1 and 2 (and is cheap only because phase 1 follows the scaling rules).
10 needs 2 and 5. 11 needs 5; synthetic checks and the catalog could start any time. 12 needs nothing, but is set aside
until much later; until then collectors are written for Linux.

**Suggested start**: phase 1, in this order:

1. the log entry format;
2. the log store with its tests;
3. the journal module moved onto the store;
4. retention and backups;
5. the agent spool.

It changes the most and everything else stands on it.

## Decisions

Made on 2026-11-14:

- **Storage**: compressed chunks with token filters per chunk (no full-text index).
- **Receivers**: modules listening on their own ports first; the push endpoint on UniDash's port comes later
  (phase 4).
- **Platforms**: agents are to run on Linux, Windows and macOS. Today they're Linux only; phase 12 adds the other
  two, set aside until much later.
- **Query language**: compatible with Loki's LogQL, so Loki queries and Grafana work unchanged.
- **Notification channels first**: ntfy, Telegram, email, Discord and webhook.
- **Single sign-on**: generic OpenID Connect, which works with any provider (Google, Microsoft, Authentik, Keycloak…),
  plus a trusted proxy header. No provider has to be chosen.
- **Defaults**: logs kept 30 days, the log store capped at 10 GB (both settings; the *Small* profile uses less).
- **Order**: logs and the low-level parts first (phases 1 to 5), then dashboards. Windows and macOS (phase 12) much
  later.
- **Clusters**: instances find each other with UniDash's own discovery (gossip between instances, from a list of
  peers or a DNS name); no external coordinator.
- **Shared state in cluster mode**: PostgreSQL. A single instance keeps the local state file.
- **Cluster storage** (2026-11-14): both modes, by setting. `local`: instances keep what they store, with replicas,
  and queries ask them all. `shared`: chunks in a bucket, their index and chart history in PostgreSQL. See
  [cluster.md](cluster.md).
- **Organizations**: a user can belong to several, with a role in each, and switches between them.
- **Traces and profiles** (2026-11-15): profiles kept raw for a while, then merged per minute; UniDash answers the
  Tempo and Pyroscope APIs for Grafana; optional tail sampling, off by default. See [traces.md](traces.md).
- **Operations** (2026-11-16): the assistant acts only after the viewer confirms; reports are drawn by UniDash itself
  (PDF and PNG, no browser); module catalogs are git repositories for now (signed HTTPS catalogs left open); no SMS or
  phone channels, so item 90 is dropped. See [operations.md](operations.md).
