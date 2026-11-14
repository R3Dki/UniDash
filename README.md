# UniDash

Modular Dashboard based on a webserver and "agents" that retrieve data from machines and send it to the server.
Allows for multiple dashboards with configurable grids and modules to fit every need, both statuses and action, even good for log aggregation if need be.

Everything shown comes from **modules**: small scripts that print JSON. The program is `unidash`: one binary is the server, the web interface and the agent.

- Multiple dashboards, each public or login-only, with its own layout, background, colors and custom CSS.
- Live updates: whatever a module prints reaches the browser immediately.
- Controls: modules can have actions, such as turning a PC on (Wake-on-LAN) or off.
- Modules are installed separately, from the [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) repository: `system` (CPU, memory, disk, temperatures), `weather`, `power`, `logs` (systemd journal, one machine or all of them), `files` (log files), `docker` (container logs), `syslog`, `loki` and `otlp` (logs pushed from routers, log shippers and OpenTelemetry), `notify` (ntfy, Telegram, email, Discord, Slack, Gotify, webhooks), `scheduler` (rules that press buttons, wait, notify and alert on log queries: once, on a repeating schedule, on a weekly plan or when data changes, with conditions), or your own. Only the agent's built-in `agent` module comes with UniDash.
- Keeps the history of everything, compressed as it ages, with charts.

## Documentation

- [Dashboards](docs/dashboards.md): widgets, the grid, editing, settings, sharing, export and import.
- [Making modules](docs/modules.md): how modules work and how to write one, with its widgets.
- [Themes](docs/themes.md): the theme template, every variable, import and export.
- [Security design](docs/security.md).

## Build

Needs Go 1.26 or newer. The one dependency, the SQLite driver `modernc.org/sqlite`, is written in Go, so building for ARM needs no C compiler.

```bash
./build.sh
```

That makes `dist/unidash.tar.gz` with binaries for x86-64, 64-bit ARM and 32-bit ARM (Raspberry Pi) and the install scripts. Modules aren't in it. The version shown by agents is today's date; set `VERSION=1.2.0` before `./build.sh` to choose one.

## Install

Copy `unidash.tar.gz` to the machine, unpack it and run, in the unpacked folder:

```bash
sudo ./install.sh server
```

To install modules at the same time, first put their folders in a `modules` folder inside the unpacked one, for example from a checkout of UniDash-Modules:

```bash
mkdir modules && cp -R ../UniDash-Modules/modules/system ../UniDash-Modules/modules/logs modules/
```

It creates a `unidash` system user and a systemd service on port 8080 (`sudo PORT=9000 ./install.sh server` for another port), then prints the address and an admin password. Running it again upgrades in place.

UniDash uses HTTPS with its own certificate, made on first start. No authority signed it, so each browser warns once: accept it to continue. Behind an HTTPS reverse proxy such as Caddy, install with `sudo TLS=off ./install.sh server` to serve plain HTTP to the proxy.

For each other machine, open **Server settings → Agents → Add agent** in UniDash. It shows a command like this to run on that machine:

```bash
sudo ./install.sh agent https://192.168.1.10:8080 TOKEN sha256/PIN
```

The last part pins the server's key: the agent refuses to talk to any other server, even one pretending to be it. An agent installed with an `http://` address, or before the server had HTTPS, moves over by itself: the server offers its key over the plain connection, the agent checks the same address answers over HTTPS with that key, remembers it and reconnects. Browsers that open `http://` are sent to `https://`. The agent runs as a `unidash-agent` user. It gets permission to shut down and restart the machine (for the power module) and nothing else.

To remove either one (add `--purge` to also delete the data and modules):

```bash
sudo ./uninstall.sh server
```

## Using it

[docs/dashboards.md](docs/dashboards.md) explains dashboards in full. In short: move the mouse (or tap) on a dashboard and a menu button shows at the bottom left. It opens the menu: your dashboards, *Edit this dashboard*, *Dashboard settings*, *Server settings* and your account.

- **Server settings → Server sources**: run a module on the server, such as weather for your city.
- **Edit this dashboard → Add widget**: drag a module's widget from the list onto the grid, or press its **+** to put it in the first free spot. Modules can offer several widgets, each a tile of its own. `server/<name>` is a server source, `<agent>/<module>` comes from an agent, and *All machines* merges one module from every machine (for logs).
- Drag widgets to move them and drag their corner to resize; they snap to the grid's cells. With the keyboard, use the arrow keys, or Shift+arrows to resize. **Done** saves, **Cancel** throws the changes away.
- **Menu → Export this dashboard** saves it as a file (its look, widgets and background, without its sharing), and **Import a dashboard** (in the menu and on the dashboard list) makes a new dashboard from such a file, on this server or another. Widgets keep their sources by name.
- **Dashboard settings**: name, sharing, the grid (columns, row height, gap), the background (a color, a gradient, an animated shader, an image or a video) and the style: a preset (Midnight, Daylight, Ember, Forest, Mono), a theme file, accent color, card opacity, corners, blur and font. Changes preview live behind the panel.
- **Themes**: *Dashboard settings → Style* imports a theme (a CSS file), exports the dashboard's look as one, and downloads the template to make your own. See [docs/themes.md](docs/themes.md).
- **Server settings → Agents → Configure**: turn an agent's modules on or off and change their settings from here. Changes reach the agent as soon as it's online, and it remembers them while the server is unreachable.
- **Server settings → Rules**: failsafe limits per agent (upload rate, largest message, how much recent data to keep).

## Installing modules

Each machine only runs modules that root approved there. To add or update one, run on that machine:

```bash
sudo unidash module install ./disk-health
```

It shows what the module can do (its capabilities, colored by risk: `shell` is critical, `power` high, `read` normal) and the programs it needs, marking new capabilities on an update and programs that aren't installed. Then it asks, copies the module into `/usr/local/lib/unidash/modules`, approves it and restarts the UniDash services on that machine.

A module that needs other modules on the same machine lists them in `depends`. If a dependency is neither installed nor in the same command, the command stops with an error and installs nothing: install them together (`unidash module install ./temp ./ac`) or the dependency first. A module whose dependency is removed later, or doesn't run there (a server-only module on an agent), is blocked.

The approvals live in `/etc/unidash/policy.json`, with a hash of each module's files. A module that isn't approved, or whose files changed since, is **blocked**: it doesn't run, and its widgets and *Server settings → Agents → Configure* say why. So does a module whose required programs are missing.

- `sudo unidash policy update` approves every installed module as it is now, for example after copying one in by hand.
- `sudo unidash policy off` turns the checks off, and `sudo unidash policy on` turns them back on.

## Users and logging in

The installer creates the `admin` account. Under **Server settings → Users** you can add more accounts and choose for each one:

- **Administrator**: can do everything, including settings and users, and sees and changes every dashboard.
- **Can create their own dashboards**: dashboards they make are theirs. Only they and admins see them, unless they share them.
- **Dashboards**: *All shared dashboards* (the ones admins make) can be *Can view*, *Can view and change* or *None*, and each dashboard can be given its own access on top. So a user can see only the Living room, or change the Kitchen dashboard but only view the rest.
- **Modules**: which modules' widgets and data the user sees. Widgets of other modules don't appear for them.
- **Actions**: which buttons the user may press, one by one. For example *Power: Turn on* but not *Power: Shut down*.

A dashboard's owner, or an admin, chooses who else sees or changes it under *Dashboard settings → Who can see it*; admins can also hand a dashboard to another owner. Changing a dashboard doesn't allow deleting it: only its owner or an admin can. Public dashboards can be viewed by anyone without logging in.

**Audit**: *Server settings → Audit* lists what each user did, newest first: logins and failed logins, every button pressed (with its result), and every change to dashboards, sources, agents, users, rules and backups, with the device and address it came from. It's kept in `/var/lib/unidash/audit.sqlite` and copied into backups, but restoring a backup never rolls it back.

**Automatic login**: when it's allowed (*Server settings → Login*), the login form offers *Log in automatically on this device*, for a wall tablet for example. That device stays logged in until you remove it under *Server settings → Signed-in devices*.

**Turning login off**: while `admin` is the only account, *Server settings → Login → Turn off login* lets anyone who opens UniDash use it as admin. It's off by default, and it stops applying as soon as another account exists.

> Automatic login and turning login off are for home networks only. Anyone who can reach the server, or pick up a device with automatic login, gets that access, including shutting machines down.

To reset a password from the command line, stop the server first:

```bash
sudo systemctl stop unidash
```

```bash
echo 'new-password' | sudo -u unidash unidash passwd -data /var/lib/unidash -user admin
```

```bash
sudo systemctl start unidash
```

## History and backups

Modules that declare a table in their `module.json` have every message saved in an SQLite database, `/var/lib/unidash/logdb.sqlite`, so it survives restarts and can be charted. Each module gets its own table, named after it (`system`, `weather`), with the time, the feed (`desk/system`) and a column per declared field. A table can mix numbers and text, like `temp` (real) and `sky` (text): every `int` and `real` column gets a chart without any setup. The database's own tables start with `_`, so `sqlite3 logdb.sqlite .tables` lists the modules' tables next to them. *Server settings → History* sets how long:

- **Keep as received**: each row stays exactly as it came for this long (7 days by default).
- **Then compress**: in stages. By default, from 7 days old each feed's numbers become one point per 5 minutes, and from 90 days one point per hour. Each point keeps the average, the lowest and the highest value and how many readings it covers, so a short spike still shows. Text and bools (like log lines, or `sunny`) can't be averaged, so they're deleted when their time as received is up; a row with both keeps its numbers as points.
- **Delete after**: 2 years by default; 0 keeps it forever.
- **Keep log lines for**: 30 days by default, for modules that write logs (below).
- **Exceptions**: for one module everywhere (`system`: delete after 1 year, `logs`: log lines 90 days) or one feed (`desk/logs`, `server/weather`), with their own times, or *Don't save* at all. A feed's exception wins over its module's.

*Server settings → Rules → History storage limit* caps the space; when it's reached, the oldest rows of all tables are compressed early to make room. The *Logs* view of a source or agent charts any of its numbers over the last hour, day, week, month or year.

Modules that write logs, like `logs` (the journal), keep their lines in the **log store** instead, `/var/lib/unidash/logs.sqlite`: lines grouped by their labels (machine, unit, level…) and compressed together, usually 5 to 10 times smaller than as text. New lines wait in memory and are written within a second (or, with *Durability: Fast*, only once compressed, for busy servers). *Server settings → Rules → Logs* sets its limits, with profiles for a Raspberry Pi, a server or a cluster node: disk space (10 GB by default; the oldest lines go first), memory for recent lines, lines a second per feed (faster sources are slowed down, not cut off) and how much each agent keeps on its own disk (256 MB): agents keep every log line until the server confirms it saved it, so none are lost when the server restarts or the network drops.

*Server settings → Backups* backs up on a schedule: daily, weekly, monthly or every so many minutes, hours or days. It also sets how long backups are kept, and how many: with a limit of 3, the fourth backup replaces the oldest. *Back up now* makes one immediately.

Each backup holds the history, the log store, the availability log and the settings: users, dashboards and their backgrounds, sources, agents, rules, and the server's HTTPS key (so agents still trust a server restored on a new machine). They're kept in `/var/lib/unidash/backups`; copy that folder elsewhere to survive a broken disk.

*Restore* always rolls back the log data. Tick *Also restore the settings* to roll those back too: devices signed in now stay signed in if their user existed then, agents added since have to be added again, and the server restarts to load them. Before restoring, it backs up the current data and settings, so a restore can be undone. Backups made before module tables (including all from before SQLite) can't be restored.

## Searching logs

Lines from log modules can be searched with **LogQL**, the query language of Grafana Loki, so Loki queries work as they are:

```
{agent="nas", unit=~"smb.*"} |= "denied" | logfmt | status >= 400
sum by (unit) (rate({module="logs"} | level="error" [5m]))
```

A query picks streams by their labels (`feed`, `module`, `agent`, `level`, and each module's own, like `unit`), then filters lines (`|=`, `!=`, `|~`, `!~`, `|>` patterns), parses them (`json`, `logfmt`, `regexp`, `pattern`, `unpack`), filters on what it found (`status >= 500`, `took > 1s`), reformats them (`line_format`, `label_format`, `keep`, `drop`), or turns them into numbers over time (`count_over_time`, `rate`, `bytes_rate`, `sum/avg/max/quantile_over_time` with `unwrap`, then `sum by (…)`, `topk`, arithmetic and comparisons). Each user only ever sees the lines of modules they're allowed. A line's fields (like the journal's `_PID`) can be filtered on, unwrapped and grouped by, but don't split a metric into one series each, like Loki's structured metadata.

Metric queries read numeric history too: each feed with a table is a stream labeled `feed`, `module` and `agent`, whose columns are fields (`temps.cpu` as `temps_cpu`), so the same language charts and alerts on readings: `avg_over_time({feed="desk/system"} | unwrap cpu [10m])`, or `max_over_time({module="system"} | unwrap temps_cpu [1h]) by (agent)`.

- **Explore** (*Menu → Explore logs*) runs queries with a volume histogram, line details, context, patterns and fields; see [Dashboards](docs/dashboards.md#exploring-logs).
- **The API**: `GET /api/query?q=…&from=…&to=…` (`limit`, `direction`, `step`) returns lines or series; `/api/query/volume`, `/patterns`, `/fields`, `/labels`, `/labels/<name>/values`, `/context` and `/tail` (live, server-sent events) do what their names say. Admins can delete lines, for a secret logged by mistake: `POST /api/query/delete` with `{"query": "{feed=\"desk/app\"} |= \"password=\"", "from": …, "to": …}` (a selector and line filters only).
- **Grafana**: UniDash answers Loki's API (`/loki/api/v1/query_range`, `query`, `labels`, `label/<name>/values`, `series`, `index/stats`, `index/volume_range`). In Grafana, add a *Loki* data source with UniDash's address, and under *Authentication* basic auth with any user name and an API token as the password.
- **Pushing logs to UniDash**: Loki clients (Promtail, Alloy, Fluent Bit, Vector, Docker's Loki driver) and OpenTelemetry exporters can send straight to UniDash's own address: `POST /loki/api/v1/push` (JSON or protobuf) and `POST /v1/logs` (OTLP over HTTP, JSON or protobuf), with an API token of full access as the basic-auth password or bearer token, for a user who may see *Pushed logs*. The lines land in the feed `server/push`, labeled by `service_name`, `job`, `host`, `container`, `app` and `namespace` (other labels become fields). To take pushes on a port of their own, or syslog from routers and NAS boxes, add a server source with the `loki`, `otlp` or `syslog` module.
- **API tokens** (*Server settings → Tokens*, or `POST /api/tokens` with `{"name", "user", "scope": "read" or "full", "days"}`) let programs use the API as a user: sent as `Authorization: Bearer udt_…` or as a basic-auth password. A read token can't change anything. The secret is shown once.

The server watches itself too: the built-in feed `server/unidash` reports the log store's lines a second, how far writing is behind, memory, disk space, and queries, every 10 seconds; it's kept as history, so it can be charted on a dashboard.

## Availability

*Server settings → Availability* lists when the server and each agent came online and went offline, and why:

- **machine shut down** or **machine rebooting**: the agent saw the machine going down and said so before it went.
- **agent stopped** or **agent restarting**: only the agent's service stopped or restarted.
- **connection lost**: it disappeared without saying goodbye, for example a crash, a network problem or a power cut.
- **stopped unexpectedly**: the server itself didn't shut down cleanly.

*Server settings → Agents* shows the same for agents that are offline. Before going, the agent also sends a last message on its `agent` feed with its status: *shutting down*, *rebooting*, *agent restarting* or *agent stopping*, instead of *running*. It finds out from systemd which one it is.

## Logs of a source or an agent

The *Logs* button next to each server source and agent, under *Settings*, shows everything about it in one place:

- **Activity**: when its modules started failing (with the error) and worked again, when they were turned off, the buttons users pressed on it and the changes they made to it, and for an agent when it connected and disconnected and why.
- **Latest data**: the last messages it sent, as they arrived.
- **System log**: for an agent with the `logs` module, that machine's journal, filterable by service and text.

For an agent, *Show* narrows it all to one of its modules. The `logs` widget itself can also be filtered by service and, when it shows all machines, by machine.

## Agent data

Every agent has a built-in `agent` module, even with no other modules installed. Its feed (`<agent>/agent`) reports data about the agent itself: its name, version, platform, status, machine and agent uptime, local time and time zone, local addresses, each module's version and status (active, idle, crashed, disabled or blocked, with its last error), and how much it has sent and received since it started. Its public address is also available, but it isn't sent by default, because finding it means contacting an outside service (api.ipify.org).

Under *Server settings → Agents → Configure → Agent data* you choose which of these the agent sends from now on, and how often. It defaults to every 30 seconds; 0 means only when a module's status changes. *Ask now* fetches any fields once without changing the choice. Asking for the field `fields` shows what the agent is set to send.

The same works from the API:

```sh
curl -X POST -H "Authorization: Bearer $UNIDASH_TOKEN" -H 'Content-Type: application/json' \
  -d '{"fields":["uptime","time","modules"]}' "$UNIDASH_URL/api/agents/desk/info"
```

For any other module, *Only send these fields* makes the agent send just the named top-level fields of its messages, to save bandwidth.

## Writing a module

A module is a folder with a `module.json` (its name, settings, buttons, widgets and what to save), an executable `run` that prints one JSON message per line, and optionally a `widget.js` that draws it from the standard UI elements. A module can offer several widgets, each with its own size and minimum size, that zoom or fill their card as it's resized.

[docs/modules.md](docs/modules.md) covers all of it: how modules run, every `module.json` field, widgets, sizes and scaling, the UI elements and charts, the API modules use to read other feeds and press buttons, and history tables. Open `/static/ui.html` on your server to see every UI element live.

## The scheduler

Add a server source with the scheduler module, put its widget on a dashboard and build rules in the widget's editor. Each rule says when it runs, optionally if it should, and what it does.

- **When**: a single date and time, each day of a period, a repeating schedule (every few minutes, hours, days, weeks, months or years, at set times and days, until a date, for a while or a number of times), a weekly plan with its own times each day, or whenever a feed's data changes (optionally only once it has held for a while, or for a number of readings, and again every so often while it holds).
- **If**: checks on live values (above, below, between, is, changed), a device that has sent nothing for a while, the time of day, days of the week and dates, grouped as *all of* or *any of*, nested as deep as needed, and *not*.
- **Do**: press buttons of other server sources (with retries), wait, and show notices in the widget or send them through the notify module.
- **Alerts on log queries**: a rule can watch a LogQL metric query, like `sum by (unit) (rate({module="logs"} | level="error" [5m])) > 0.1 for 5m`, checked every minute (or as often as `every` says). Each series (each `unit` here) is an alert of its own: *pending*, then *firing* once it has held for `for`, then *resolved*. The actions run once for each series that starts firing, again every `again` while it fires, and when it's resolved if asked. `noData` fires when the query returns nothing for a while, like a feed gone silent. The widget shows what's firing and pending, and the History tab keeps every firing and resolution.
- **Notifications**: a notify step can go through a source of the `notify` module (ntfy, Telegram, email, Discord, Slack, Gotify or a webhook) instead of the widget, with a title, the channels to use, a severity from its tone, and a link to Explore with the query. Text and title are templates: `Errors on {{.labels.unit}}: {{.value}}/s`. The scheduler's *Runs as* user needs the notify source's `send` button and must be allowed to see the feeds it queries.

Every rule appears as a plain sentence with its next and last run, and a History tab lists what ran and why. Anyone allowed to use the source's buttons can run a rule now, pause it or skip its next run. Times follow the server's clock, including daylight saving. A rule can be limited to once in a while (`cooldown`) and can make up a run missed while the scheduler was stopped (`catchUp`). Set the source's *Runs as* to a user with only the buttons it needs; everything it presses shows in the audit log. Rules are kept as JSON in the source's *Rules* setting (the format is described at the top of `schedule.go`), and the old one-rule-per-line format still works.

## Security notes

- Modules run with the service's permissions, so only install modules you trust. The web interface can't add or change scripts, and each machine only runs modules root approved there.
- A server source's API key has full access unless its *Runs as* names a user; give modules that press buttons, like the scheduler, a user with only the buttons they need.
- Traffic is encrypted with the built-in HTTPS. With `TLS=off`, keep it behind an HTTPS reverse proxy or a VPN such as Tailscale: over plain HTTP, passwords and agent tokens travel unencrypted.
- "Viewers can use its buttons" on a public dashboard means anyone who can open it can, for example, shut down your PC.
- [docs/security.md](docs/security.md) has the security design: what is built, and what comes with modules that can run commands or control a machine remotely.
