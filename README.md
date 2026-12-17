# UniDash

Modular Dashboard based on a webserver and "agents" that retrieve data from machines and send it to the server.
Allows for multiple dashboards with configurable grids and modules to fit every need, both statuses and action, even good for log aggregation if need be.

Everything shown comes from **modules**: small scripts that print JSON. The program is `unidash`: one binary is the server, the web interface and the agent.

- Multiple dashboards, each public or login-only, with its own layout, background, colors and custom CSS.
- Live updates: whatever a module prints reaches the browser immediately.
- Controls: modules can have actions, such as turning a PC on (Wake-on-LAN) or off.
- Modules are installed separately, from the [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) repository: `system` (everything about a machine), `weather` (the weather now, the coming hours and days for your places, from Open-Meteo, MET Norway, OpenWeatherMap, WeatherAPI.com or Pirate Weather), `power` (Wake-on-LAN, shut down, restart, suspend), `netmap` (a map of the network), `logs` (systemd journal, one machine or all of them), `files` (log files), `docker` (Docker or Podman containers: logs, events, state and stats, images, volumes and compose projects; start, stop, update, remove, prune, compose up and down, run a command and open a shell in the browser), `kubernetes` (a cluster through its API server: nodes, pods, workloads, services, jobs, events and pods' logs; restart, scale, delete pods, cordon nodes, run a command and open a shell in a pod), `syslog`, `loki` and `otlp` (logs pushed from routers, log shippers and OpenTelemetry; `otlp` also takes traces and profiles, over HTTP and gRPC), `zipkin` and `jaeger` (traces from Zipkin and Jaeger clients), `pyroscope` (profiles from Pyroscope's SDKs and Alloy); these four show what comes in, by service, the slowest and failing operations, the latest traces, the hottest functions, flame graphs and refused pushes, and charts by service over time, `notify` (ntfy, Telegram, email, Discord, Slack, Matrix, Pushover, Gotify, webhooks), `prometheus`, `influxdb` and `jsonapi` (data sources: queries polled into history, and queries for query panels), `sql` (PostgreSQL, MySQL, MariaDB and SQLite, built into unidash: queries polled into history, stats, tables and charts, and queries for query panels), `scheduler` (rules that press buttons, wait, notify and alert on log queries: once, on a repeating schedule, on a weekly plan or when data changes, with conditions), `probe` (synthetic checks: HTTP, steps, TCP, ping, DNS, certificates) and `load` (load tests), or your own. Their lists (checks, queries, channels, rules) are records edited with forms in their widgets. Only the agent's built-in `agent` module comes with UniDash.
- Keeps the history of everything, compressed as it ages, with charts.
- Talks to devices that can't run an agent, so modules stay shell scripts: MQTT (`unidash receive mqtt`, from your broker or as one itself, and `unidash mqtt publish`), Modbus TCP (`unidash modbus read|write`) and SNMP v1, v2c and v3 (`unidash snmp get|walk|set`, and traps with `unidash receive snmptrap`). See [Talking to devices](docs/modules.md#talking-to-devices).

## Documentation

- [Dashboards](docs/dashboards.md): widgets, the grid, editing, settings, sharing, export and import.
- [Making modules](docs/modules.md): how modules work and how to write one, with its widgets.
- [Themes](docs/themes.md): the theme template, every variable, import and export.
- [Synthetic checks and load tests](docs/checks.md): the probe and load modules, from one machine or several.
- [SLOs](docs/slo.md): objectives like 99.9 % good over 30 days, their error budget and burn rates, and multi-window burn-rate alerts routed like any alert.
- [Incidents](docs/incidents.md): open one by hand, from an alert or by a rule; status, severity, roles, a timeline of notes, alerts, annotations and actions, paging, and a Markdown summary for the postmortem.
- [On-call](docs/oncall.md): schedules of who's on call, escalation chains that page people until someone acknowledges, and acknowledging from the notification (links, ntfy and Telegram buttons).
- [Reports](docs/reports.md): a dashboard as PDF or PNG, drawn by UniDash itself, now or daily, weekly or monthly, sent through the notify module with the files attached (or a snapshot link).
- [Module catalogs and the fleet](docs/catalog.md): git catalogs of signed modules, trusting publishers in each machine's policy, rolling modules out to agents in stages, and agents updating themselves.
- [Provisioning](docs/provisioning.md): dashboards, sources (also notification channels) and recording rules from files, kept in sync.
- [Organizations and limits](docs/organizations.md): one server for several teams or customers, each with its own members, dashboards, agents and logs, and limits per organization and per user.
- [The assistant](docs/assistant.md): a chat that reads your dashboards, logs, traces and alerts as you, and proposes changes you approve; Claude or any OpenAI-compatible model, local ones too.
- [The API](docs/api.md): everything the web app does, for programs with an API token: authenticating, errors, streams, every endpoint, and the OpenAPI file at `/api/openapi.json`.
- [Security design](docs/security.md).
- [Benchmarks](docs/benchmarks.md): the log store against Grafana Loki on one machine, how they were measured and what the profiles showed.

## Build

Needs Go 1.26 or newer. The one dependency, the SQLite driver `modernc.org/sqlite`, is written in Go, so building for ARM needs no C compiler.

```bash
./build.sh
```

That makes `dist/unidash.tar.gz` with binaries for x86-64, 64-bit ARM and 32-bit ARM (Raspberry Pi) and the install scripts. Modules aren't in it. The version shown by agents is today's date; set `VERSION=1.2.0` before `./build.sh` to choose one.

For one binary of your own, `go build .` in this folder makes `unidash` (`-ldflags "-X unidash/src.version=1.2.0"` sets its version). `main.go` only starts it: the code is in `src/`, with the web interface in `src/web/` and the unit tests next to the code. `test/` holds the tests that run the built binary beside real programs and containers, each only with its variable set: `UNIDASH_TEST_DOCKER=1` (docker-logs), `UNIDASH_TEST_SYSLOG=1` (logger and rsyslogd), `UNIDASH_TEST_SHIPPERS=1` (Grafana Alloy and the OpenTelemetry Collector), `UNIDASH_TEST_TRACES=1` (tracing and profiling programs and Grafana), `UNIDASH_TEST_OPS=1` (probes, load tests, catalogs, reports and on-call), and `UNIDASH_TEST_E2E=1` with `UNIDASH_TEST_PG` (a cluster). Run them with `go test -p 1 ./test/`; `UNIDASH_TEST_PG`, `UNIDASH_TEST_REDIS` and `UNIDASH_TEST_MEMCACHED` add the database and cache tests to `go test -p 1 ./src/`, and `scripts/` has the S3 tests' runner (`s3.sh`), a load test and a test machine for the install scripts.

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

To keep the settings in PostgreSQL instead of `state.json`, so several instances can share them, start the server with `-db-file FILE`, a file only the service's user can read holding `postgres://user:pass@host/db` (or `-db URL`, `UNIDASH_DB`, which other local users can see); see [docs/cluster.md](docs/cluster.md).

To run several instances as a cluster that shares the work, give each `-db` and `-peers host:port,…` (the other instances, or a DNS name with all their addresses), and optionally `-roles` (`all`, or some of `web,ingest,query,rules,compact`), `-advertise URL` (how the others reach it) and `-name NAME` (default the hostname). Each also comes from `UNIDASH_PEERS`, `UNIDASH_ROLES`, `UNIDASH_ADVERTISE` and `UNIDASH_NAME`; see [docs/cluster.md](docs/cluster.md#a-cluster).

For one address that always reaches a live instance, give the instances a floating address they move between themselves (`-vip 192.168.1.50/24`, Linux, with the small root helper `install.sh` sets up as `unidash-vip`), or put HAProxy, Caddy, nginx, keepalived or DNS in front, with health checks on `GET /ready`; a stop drains first (`-drain 15s`), so load balancers, browsers and agents move on without errors. Recipes: [docs/cluster.md](docs/cluster.md#one-address-for-the-cluster).

For each other machine, open **Server settings → Agents → Add agent** in UniDash. It shows a command like this to run on that machine, and the agent's token, which the command asks for:

```bash
sudo ./install.sh agent https://192.168.1.10:8080 sha256/PIN
```

The token never goes on the command line, where the process list, the shell's history and sudo's log would keep it: paste it when asked, or pipe it in (`sudo ./install.sh agent URL PIN < token-file`), or give a file holding it as `UNIDASH_TOKEN_FILE`. The last part pins the server's key: the agent refuses to talk to any other server, even one pretending to be it. An agent installed with an `http://` address, or before the server had HTTPS, moves over by itself: the server offers its key over the plain connection, the agent checks the same address answers over HTTPS with that key, remembers it and reconnects. Browsers that open `http://` are sent to `https://`. The agent runs as a `unidash-agent` user. While a module with the `power` capability is installed, it gets permission to shut down and restart the machine and nothing else; while one needs `journalctl`, it may read the system journal.

An agent can have **several server addresses**, separated by commas, in the install command or later as `UNIDASH_SERVER` in `/etc/unidash/agent.env` (or one address behind a load balancer). It uses the first; when that fails it moves to the next one a second later, and only waits longer, up to 30 seconds, once every address has failed. While it's on a later address, it checks every 5 minutes whether an earlier one answers again and moves back to it. Its log queue covers the switch, so no lines are lost. Pins go the same way, `UNIDASH_PIN=sha256/A,sha256/B`, one per address in the same order (one pin alone applies to all), and each address moves to HTTPS on its own.

To remove either one (add `--purge` to also delete the data and modules):

```bash
sudo ./uninstall.sh server
```

## Using it

[docs/dashboards.md](docs/dashboards.md) explains dashboards in full. In short: move the mouse (or tap) on a dashboard and a menu button shows at the bottom left. It opens the menu: your dashboards, *Edit this dashboard*, *Dashboard settings*, *Server settings* and your account. Settings pages have a search bar at the top: type to find a setting (`/` or Ctrl+F jumps to it).

- **Server settings → Server sources**: run a module on the server, such as weather for your city.
- **Pushes from devices**: an inverter, a smart plug or a script on a router can send readings to `/api/push/<source>` on UniDash's own address, for a server source whose module takes them, with the push key its *Push key* button makes. See [Pushes from devices](docs/modules.md#pushes-from-devices).
- **Edit this dashboard → Add widget**: drag a module's widget from the list onto the grid, or press its **+** to put it in the first free spot. Modules can offer several widgets, each a tile of its own. `server/<name>` is a server source, `<agent>/<module>` comes from an agent, and *All machines* merges one module from every machine (for logs).
- Drag widgets to move them and drag their corner to resize; they snap to the grid's cells. With the keyboard, use the arrow keys, or Shift+arrows to resize. **Done** saves, **Cancel** throws the changes away.
- **Menu → Export this dashboard** saves it as a file (its look, widgets and background, without its sharing), and **Import a dashboard** (in the menu and on the dashboard list) makes a new dashboard from such a file, on this server or another. Widgets keep their sources by name.
- **Dashboard settings**: name, sharing, the grid (columns, row height, gap), the background (a color, a gradient, an animated shader, an image or a video) and the style: a preset (Midnight, Daylight, Ember, Forest, Mono), a theme file, accent color, widgets on cards or on the page itself, card opacity, corners, blur and font. Changes preview live behind the panel.
- **Themes**: *Dashboard settings → Style* has sixteen themes that come with UniDash (Midnight, the default, Daylight, Ember, Forest, Mono, Ops Dark and Ops Light in the style of Grafana, Neon, Blueprint, Aurora, Terminal, Paper, and Outrun, Deep Space, Lava Lamp and Abyss with moving shader wallpapers), imports a theme (a CSS file), exports the dashboard's look as one, and downloads the template to make your own. See [docs/themes.md](docs/themes.md).
- **Server settings → Agents → Configure**: turn an agent's modules on or off and change their settings from here. Changes reach the agent as soon as it's online, and it remembers them while the server is unreachable.
- **Server settings → Rules**: failsafe limits per agent (upload rate, largest message, how much recent data to keep, rows each feed keeps in a module's [records](docs/modules.md#records)).

## Installing modules

Each machine only runs modules that root approved there. To add or update one, run on that machine:

```bash
sudo unidash module install ./disk-health
```

It shows what the module can do (its capabilities, colored by risk: `shell` is critical, `power` high, `read` normal) and the programs it needs, marking new capabilities on an update and programs that aren't installed. A `widget.js` shows as high risk too: it runs in the browser of everyone who looks at it, with their permissions. Then it asks, copies the module into `/usr/local/lib/unidash/modules`, approves that copy and restarts the UniDash services on that machine. A module with a symlink in it is refused.

A module that needs other modules on the same machine lists them in `depends`. If a dependency is neither installed nor in the same command, the command stops with an error and installs nothing: install them together (`unidash module install ./temp ./ac`) or the dependency first. A module whose dependency is removed later, or doesn't run there (a server-only module on an agent), is blocked.

The approvals live in `/etc/unidash/policy.json`, with a hash of each module's files. A module that isn't approved, or whose files changed since, is **blocked**: it doesn't run, and its widgets and *Server settings → Agents → Configure* say why. So does a module whose required programs are missing.

- `sudo unidash policy update` approves every installed module as it is now, for example after copying one in by hand.
- `sudo unidash policy off` turns the checks off, and `sudo unidash policy on` turns them back on. Off, the machine runs whatever modules it's given, also what the server rolls out to it.
- `sudo unidash policy trust -publisher NAME KEY` trusts a publisher: modules signed with that key run without approving each one (`untrust KEY` takes it back).
- `sudo unidash policy updates signed` lets the agent update itself to the version the server offers if a release key trusted with `sudo unidash policy trust -releases -publisher NAME KEY` signed it (recommended; `build.sh` signs with `UNIDASH_RELEASE_KEY`); `server` takes any version the server offers, and `off`, the default, none. See [docs/catalog.md](docs/catalog.md#agent-updates).
- `sudo unidash policy downgrades allow` lets a roll-out replace a module with an older version (`refuse`, the default).
- `sudo unidash policy privileges` gives the service users the shutdown rule and journal access that the installed modules need, and takes away what none needs; installing a module does it by itself, so run it after a roll-out or a catalog brings one that needs them.

**Catalogs and the fleet**: *Server settings → Modules* fetches git catalogs of modules (the server needs `git`), shows each module's signature, and installs one on the server. *Fleet* in the menu shows every agent's version, modules and policy, and rolls a module, or a new agent version from the release bundle, out to chosen agents, a tag or all of them, a few first and the rest once those are healthy, with pause and roll-back. Each agent checks what it gets against its own policy. Publishers sign with `unidash catalog keygen` and `unidash catalog sign`. See [docs/catalog.md](docs/catalog.md).

## Users and logging in

The installer creates the `admin` account. Under **Server settings → Users** you can add more accounts and choose for each one:

- **Administrator**: can do everything, including settings and users, and sees and changes every dashboard.
- **Can create their own dashboards**: dashboards they make are theirs. Only they and admins see them, unless they share them.
- **Dashboards**: *All shared dashboards* (the ones admins make) can be *Can view*, *Can view and change* or *None*, and each dashboard can be given its own access on top. So a user can see only the Living room, or change the Kitchen dashboard but only view the rest.
- **Modules**: which modules' widgets and data the user sees. Widgets of other modules don't appear for them.
- **Actions**: which buttons the user may press, one by one. For example *Power: Turn on* but not *Power: Shut down*.
- **Groups**: the groups the user is in. Each group (*Server settings → Users → Groups*) has the same choices as a user, except Administrator, which stays per user, and its members get them on top of their own. Removing a group takes it off its members.

A dashboard's owner, or an admin, chooses who else sees or changes it under *Dashboard settings → Who can see it*; admins can also hand a dashboard to another owner. Changing a dashboard doesn't allow deleting it: only its owner or an admin can. Public dashboards can be viewed by anyone without logging in, with what whoever saved it last may see (and press, with *Viewers can use its buttons too*).

**Organizations**: to share one server between teams or customers, turn on *Server settings → Organizations*. Each organization has its own members (with a role and permissions in each), dashboards, sources, agents, groups, tokens and logs, and users in several switch in the menu. Organizations and users can also have **limits**: log lines and bytes a second, streams, stored bytes, retention, queries, dashboards, users, agents, alert rules and assistant tokens a day. See [docs/organizations.md](docs/organizations.md).

**Assistant**: once a server admin sets up a provider under *Server settings → Assistant* (Anthropic's Claude, or any OpenAI-compatible endpoint: OpenAI, Ollama, LM Studio, vLLM, OpenRouter), *Assistant* in the menu or Ctrl+/ opens a chat on any page, and *Built in → Assistant* puts one on a dashboard. It lists and queries what you may see, as you, and anything it would change is a proposal you approve first; the key never reaches a browser. See [docs/assistant.md](docs/assistant.md).

**Two-factor login**: anyone who logs in with a password can turn it on under *Your account → Set up two-factor login*: scan the QR code with an authenticator app (Aegis, 2FAS, Google Authenticator, 1Password…), type its first code, and keep the ten recovery codes shown once, each good for one login if the phone is lost. Logging in then asks for a code after the password; *Trust this device for 30 days* skips it on that browser. Turning it off takes the password and a code. *Server settings → Login → Two-factor login* can require it of administrators or of everyone (an organization can require it of its own members, a provisioned user with `require2fa`); those without it set it up at their next login, or may put it off for the days set there. An admin can reset a user's two-factor login (*Edit* the user), which the audit log records. Single sign-on and a logging-in proxy leave it to their provider, and API tokens are unaffected. See [docs/security.md](docs/security.md#14-two-factor-login-built).

**Audit**: *Server settings → Audit* lists what each user did, newest first: logins and failed logins, every button pressed (with its result), and every change to dashboards, sources, agents, users, rules and backups, with the device and address it came from. It's kept in `/var/lib/unidash/audit.sqlite` and copied into backups, but restoring a backup never rolls it back.

Each entry is also a line of the built-in log feed `server/audit`, labeled `user`, `kind` (`login`, `action` or `change`) and `ok`, with the target, device, the source it came through and the error as fields. So admins can search it in Explore (`{feed="server/audit", ok="false"}`) and alert on it with query rules (`sum(count_over_time({feed="server/audit", kind="login", ok="false"}[10m])) > 5`). Only admins see that feed, even users allowed every module, and agents never read it. It keeps its lines a year by default, apart from other logs (*Keep in the log store*; the log store's size limit still applies). *Send on to a SIEM* forwards every entry as it happens: `udp://host:514`, `tcp://host:514` or `tls://host:6514` sends RFC 5424 syslog (facility *log audit*, severity *warning* for failures, the entry as JSON in the message), and an `http(s)://` address gets the entry as JSON in a POST, with an optional `Authorization` header (like `Splunk …`) that's never sent back to a browser. Sending never holds up a request: entries wait in a queue of 1,000, and the settings show the last error.

**Automatic login**: when it's allowed (*Server settings → Login*), the login form offers *Log in automatically on this device*, for a wall tablet for example. That device stays logged in until you remove it under *Server settings → Signed-in devices*.

**Turning login off**: while `admin` is the only account, *Server settings → Login → Turn off login* lets anyone who opens UniDash use it as admin. It's off by default, and it stops applying as soon as another account exists. It only applies to addresses of your own network: an IP address, a name without dots or ending in `.local`, `.lan`, `.home` or `.internal`, the machine's own name, or the *Public address*; opened under any other name, UniDash asks for the password, so a web page elsewhere can't use it through a name of its own.

> Automatic login and turning login off are for home networks only. Anyone who can reach the server, or pick up a device with automatic login, gets that access, including shutting machines down.

**Single sign-on**: *Server settings → Login → Single sign-on* logs people in with any OpenID Connect provider. Register UniDash at the provider as a web app (a confidential client) with the redirect URI shown there, `https://<your address>/login/oidc/callback`, and fill in the issuer, client ID and secret. The login form then shows the button (*Button label*, like "Log in with Authentik"). The user name comes from `preferred_username` (else `email`, which counts only when the provider says it's verified), the groups from `groups`; both claims can be changed. An account is tied to the provider's identity it first logged in with: someone else who later gets that name at the provider can't log in as it. An account that has a password takes single sign-on only once it's linked: its user logs in with the password and presses *Your account → Link single sign-on*, or an admin lets its next single sign-on link it (*Server settings → Users → Edit*). Groups with the same names as the provider's are used, or list them in *Group map* (`provider group = UniDash group`, one per line). *Make an account on first login* (on by default) gives new people an account with only their groups' permissions; when the provider sends groups, a user's groups follow them at each login. *Public address* sets the address the provider sends people back to, and the one links in notifications use; empty, it's taken from the request (and notification links use the server's own address). *Only administrators log in with a password* makes everyone else use single sign-on, and keeps admins a way in if the provider is down.

| Provider | Issuer | Notes |
|---|---|---|
| Authentik | `https://auth.example.com/application/o/unidash/` | An *OAuth2/OpenID Provider* (confidential) and an application with slug `unidash`. Its default `profile` scope sends `groups`. |
| Keycloak | `https://kc.example.com/realms/home` | A client with *Client authentication* and *Standard flow* on. For groups, add a *Group Membership* mapper with the claim name `groups` and *Full group path* off. |
| Google | `https://accounts.google.com` | An OAuth client of type *Web application*. Names are email addresses; there are no groups, so give them by hand. Turn off *Make an account on first login*: any Google account could log in otherwise. Make the accounts (named by their email) beforehand, without a password. |
| Microsoft Entra | `https://login.microsoftonline.com/<tenant id>/v2.0` | An app registration with a *Web* redirect URI and a client secret. For groups, *Token configuration → Add groups claim*; they arrive as object IDs, so map them: `3f2a…-…-… = family`. |

**Logging in through a reverse proxy**: when a proxy logs people in itself (Authelia, Authentik's outpost, oauth2-proxy), *Server settings → Login → Logging in through a proxy* takes the user from its header. Set the *User header*, optionally the *Groups header* (comma- or `|`-separated; the user's groups then follow it on every request), and the proxy's addresses under *Trusted proxy addresses* (addresses or CIDRs, like `127.0.0.1` or the Docker network `172.18.0.0/16`). Only requests coming straight from those addresses are believed; the same list makes UniDash trust their `X-Forwarded-Host` and `X-Forwarded-Proto`. Run UniDash on plain HTTP behind the proxy (`-tls=false`), and make sure its port can't be reached around the proxy. Logging out happens at the proxy.

| Proxy | User header | Groups header |
|---|---|---|
| Authelia (behind Caddy, Traefik or nginx) | `Remote-User` | `Remote-Groups` |
| Authentik outpost (proxy provider, forward auth) | `X-authentik-username` | `X-authentik-groups` |
| oauth2-proxy (`--pass-user-headers`) | `X-Forwarded-Preferred-Username` or `X-Forwarded-User` | `X-Forwarded-Groups` |

Caddy, with Authelia:

```
dash.example.com {
	forward_auth authelia:9091 {
		uri /api/authz/forward-auth
		copy_headers Remote-User Remote-Groups
	}
	reverse_proxy unidash:8080
}
```

Traefik, with Authelia (the router of UniDash uses this middleware):

```yaml
http:
  middlewares:
    authelia:
      forwardAuth:
        address: http://authelia:9091/api/authz/forward-auth
        authResponseHeaders: [Remote-User, Remote-Groups]
```

Both replace whatever a browser sends in those headers. See [docs/security.md](docs/security.md) for what single sign-on and proxy login trust.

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

Modules that declare a table in their `module.json` have every message saved in an SQLite database, `/var/lib/unidash/logdb.sqlite`, so it survives restarts and can be charted. Each module gets its own table, named after it (`system`, `weather`), with the time, the feed (`desk/system`) and a column per declared field. A table can mix numbers and text, like `temp` (real) and `place` (text): every `int` and `real` column gets a chart without any setup. The database's own tables start with `_`, so `sqlite3 logdb.sqlite .tables` lists the modules' tables next to them. *Server settings → History* sets how long:

- **Keep as received**: each row stays exactly as it came for this long (7 days by default).
- **Then compress**: in stages. By default, from 7 days old each feed's numbers become one point per 5 minutes, and from 90 days one point per hour. Each point keeps the average, the lowest and the highest value and how many readings it covers, so a short spike still shows. Text and bools (like log lines, or `sunny`) can't be averaged, so they're deleted when their time as received is up; a row with both keeps its numbers as points.
- **Delete after**: 2 years by default; 0 keeps it forever.
- **Keep log lines for**: 30 days by default, for modules that write logs (below).
- **Keep spans for**, **raw profiles for** and **profiles for**: 7 days, 1 day and 30 days by default (3 days, 6 hours and 7 days with the *Small* profile under *Rules*), for [traces and profiles](docs/traces.md#storage-and-retention), which the log store keeps too.
- **Exceptions**: for one module everywhere (`system`: delete after 1 year, `logs`: log lines 90 days, `otlp`: spans 14 days) or one feed (`desk/logs`, `server/weather`), with their own times, or *Don't save* at all. A feed's exception wins over its module's.
- **Keep log lines by label**: for some streams of a feed, a stream selector as in Explore and a time: `{feed="desk/logs", unit="noisy.service"}` for 1 day, or `{agent="solar"}` for 0 (forever, as far as the log store's disk space allows). The lines of the streams it matches are kept for that time instead of their feed's or module's, longer or shorter; the first rule that matches wins. Only labels can be matched (`unit`, `level`, a pushed line's `app`…), not fields, and lines go a chunk at a time, once the newest line in it is past the time. The audit log keeps its own time.

With [organizations](docs/organizations.md#history-and-deleting-log-lines), each can have settings of its own, which its feeds then follow.

*Server settings → Rules → History storage limit* caps the space; when it's reached, the oldest rows of all tables are compressed early to make room. The *Logs* view of a source or agent charts any of its numbers over the last hour, day, week, month or year.

Modules that write logs, like `logs` (the journal), keep their lines in the **log store** instead, `/var/lib/unidash/logs.sqlite`: lines grouped by their labels (machine, unit, level…) and compressed together, usually 5 to 10 times smaller than as text. The newest lines, which most searches read, are compressed for speed (LZ4: read several times faster, about a third bigger on disk) and rewritten smaller (deflate) once they're older than *Fast chunks for* (an hour on a Pi, two on a server, six on a cluster node; 0 writes them small at once): with the defaults, a day of lines takes about the disk Loki gives it. New lines wait in memory, where they're searched, and go to a log on disk next to it, `logs.wal`, before a push of them is answered or an agent is told they're saved (pushes that wait together share one sync), so a crash loses nothing; with *Durability: Fast*, for busy servers, they're only written once compressed, and a crash loses what's in memory. A stream's lines are compressed together as a chunk once there are enough of them (*Chunk size*), once the oldest has waited *Chunk age* (30 minutes on a Pi, an hour on a server, two on a cluster node; at most 15 minutes with *Fast*), after a third of that with nothing new, or when memory runs short; on a clean stop every stream's are, and the log goes. *Server settings → Rules → Logs* sets its limits, with profiles for a Raspberry Pi, a server or a cluster node: disk space (10 GB by default; the oldest lines go first), memory for recent lines, chunk size and age, how long chunks stay fast, lines a second per feed (faster sources are slowed down, not cut off) and how much each agent keeps on its own disk (256 MB): agents keep every log line until the server confirms it saved it, so none are lost when the server restarts or the network drops. In a cluster, each log stream is kept by several instances, and queries ask them all: see [docs/cluster.md](docs/cluster.md#logs). Spans and profiles are kept there too, in streams of their own that log searches never see, with their own limits under *Rules → Traces and profiles*: see [docs/traces.md](docs/traces.md). The server gives Go's garbage collector a soft limit of 85% of the memory it may use (its container's or systemd unit's limit, else the machine's), so a big search on a small machine makes it work harder instead of getting the server killed for its memory; `GOMEMLIMIT` sets another. How the log store compares with Grafana Loki: [docs/benchmarks.md](docs/benchmarks.md).

Long searches and charts run **in parts**: a query over more than an hour (6 hours with the *Small* profile, the *Split queries every* setting) is cut into one part per hour, several at once (*Parts of a query at once*: 2 on a Pi, 8 on a server), and the parts are joined, with the same result as in one go. A search isn't cut: it reads its chunks newest first, as many at once, and stops as soon as no other chunk could hold a newer match (in a cluster each ingester does so with its own, [docs/cluster.md](docs/cluster.md#logs)); the parts of a chart that aren't cached read their lines once between them. Charts over hours or days that are wholly past, more than 10 minutes ago, are kept in the **results cache** (*Results cache*: 16 MB on a Pi, 256 MB on a server, the least recently used go first); a part the chart's start cuts is counted whole and kept, so a dashboard's chart finds its first hour there too as it moves on. The newest part, where lines still arrive, keeps its counts for charts of `count_over_time`, `rate`, `bytes_over_time`, `bytes_rate`, `present_over_time` and `absent_over_time` (*Newest counts*: 4 MB on a Pi, 64 MB on a server, 256 MB on a cluster node; it works with the results cache on), so the same chart asked again only counts the lines that came since: a dashboard refreshing a day's chart answers in about a millisecond. Cached results are per permissions: a user only ever gets results built from what they may see. Lines that arrive late (an agent catching up), deletes and lines past their time make cached results over those times be counted again; the newest part's counts take late lines as they come, and are counted again after a delete. *Keep cached results in* puts them in Redis (`redis://:password@host:6379`, or `redis://user:password@host:6379/2` for an ACL user and database 2) or memcached (`memcached://host:11211`, or `memcached://user:password@host:11211` when it runs with `-Y` logins; it keeps no result over its 1 MB item size) instead of memory. `rediss://` and `memcacheds://` connect with TLS; add `?ca=/path/to/ca.pem` when the cache's certificate is from your own CA; if it can't be reached, queries just run without it, and it's tried again every 30 seconds. A chart's times only match the cache when they start on a whole step, as Grafana's do.

**Object storage** (*Server settings → History → Object storage*, off by default) moves older log lines to an S3-compatible bucket: AWS S3, MinIO, Ceph, Garage, Cloudflare R2, Backblaze B2, or Google Cloud Storage through its S3 API. Chunks whose newest line is older than a day (a setting, at least an hour) are uploaded, compressed small (deflate) whatever their age; `logs.sqlite` keeps their labels, times and sizes and the object's key, so queries find them as before and read them back through a cache in `/var/lib/unidash/logs-cache` (1 GB by default; the least recently used go first). A chunk stays on local disk until the bucket confirms it has it, and failed uploads are tried again, waiting longer each time, up to 15 minutes. When a chunk's time is up, its object is deleted too. Set the endpoint (`https://s3.eu-west-1.amazonaws.com`, `http://nas:9000`), the region (empty means `us-east-1`; R2 uses `auto`, Garage `garage`), the bucket, an optional prefix (`unidash/`), path-style addresses for MinIO, Ceph and Garage (an endpoint that's an IP address always uses them), the access and secret key (kept in the settings like other secrets, never sent to a browser; a new endpoint needs them again) and optional server-side encryption (`AES256` or `aws:kms`). *Test connection* writes, reads, lists and deletes a small object, and says what failed: wrong keys, a wrong region, no such bucket, no answer, or a certificate this machine doesn't trust. A bucket whose HTTPS certificate is from your own CA needs that CA in the system's certificates (or `SSL_CERT_FILE` pointing at it in UniDash's environment). Objects are named `<prefix>chunks/1/<day>/<stream>/<chunk>-<hash>`: the organization, the day of their first line, so a day can be listed together. In a cluster they're under `<prefix>members/<instance>/`. The storage limit under *Rules* counts local disk only; the bucket keeps chunks for their feed's time. Turning it off stops moving chunks; those already in the bucket are still read from it and deleted from it.

For example, with [Garage](https://garagehq.deuxfleurs.fr) on a NAS, once its quick start has assigned the layout: `garage bucket create unidash`, `garage key create unidash`, `garage bucket allow --read --write unidash --key unidash`, then set the endpoint `http://nas:3900` (its `s3_api` port), region `garage` (its `s3_region`), bucket `unidash`, path-style addresses, and the key ID and secret that `garage key info --show-secret unidash` shows. `scripts/s3.sh` runs UniDash's bucket tests against Garage in Docker.

*Server settings → Backups* backs up on a schedule: daily, weekly, monthly or every so many minutes, hours or days. It also sets how long backups are kept, and how many: with a limit of 3, the fourth backup replaces the oldest. *Back up now* makes one immediately.

Each backup holds the history, modules' [records](docs/modules.md#records), the log store, the availability log and the settings (with object storage, the log store's part is the lines still on local disk and the list of chunks in the bucket, not the bucket's chunks themselves: those stay in the bucket, so turn on its versioning or replication to protect them; restoring an older backup can't bring back chunks deleted from the bucket since, because their time was up; chunks in the bucket that only the data replaced by a restore had stay while the backup made before the restore does, so that one can be restored in turn, and are deleted once it's pruned): users, dashboards and their backgrounds, sources, agents, rules, and the server's HTTPS key (so agents still trust a server restored on a new machine). They're kept in `/var/lib/unidash/backups`. To survive the loss of the server, download them, copy them off-site, or both:

- **Download and upload.** *Download* next to a backup gives it as one file, `unidash-<name>.tar.gz`, streamed as it's packed. *Upload a backup* on this or a brand-new server takes such a file and adds it to the list (as *Uploaded*); restore it from there as any other. Everything in it is checked before it's listed: only the files a backup holds, no links or paths outside it, a format this version can read, settings that parse, at most 64 GB unpacked and never more than the disk has room for, less 1 GB. A file that fails any of that is refused whole. Only server admins can do either (an API token with full scope, not a read-only one, since a backup holds the server's secrets), and each is in the audit log.
- **Off-site copies** (*Off-site copies*, off by default). After each scheduled or manual backup, the newest one is copied to an S3-compatible bucket (AWS S3, MinIO, Garage, Ceph, Backblaze B2, Cloudflare R2…) as `<prefix><name>.tar.gz`, streamed in parts with nothing extra on disk. It has its own endpoint, region, bucket, prefix and keys (kept like the other secrets: never sent to a browser, and a new endpoint needs them typed again), and keeps its own number of copies and age in the bucket; the newest copy is never deleted. *Test connection* checks the bucket. A copy that fails is tried again after a minute, then twice as long each time up to an hour; the section shows the last copy, when copying last worked, and the last error. *Off-site backups* lists what's in the bucket; *Restore* downloads a copy, checks it as an upload, adds it to the list (as *Off-site*) and restores it. In a cluster only one instance copies, the holder of the `offsite` lease, its own backups (with `-db` they hold the shared settings; see [docs/cluster.md](docs/cluster.md)).
- **Encryption** (*Encrypt downloads and off-site copies*, off by default). With it off, downloads and off-site copies are plain `.tar.gz` files, as before, and nothing asks for a passphrase. Turned on with a passphrase (12 characters or more), every download and off-site copy is encrypted: `….tar.gz.enc`, in 64 KB chunks, its key made from the passphrase and a random salt per file. The form chooses how: the key derivation, *Argon2id* (the default: 64 MiB and 3 passes, roughly a second on a Raspberry Pi), *scrypt* (64 MiB) or *PBKDF2-SHA256* (600,000 rounds, what files had before), and the cipher, *AES-256-GCM* (the default) or *XChaCha20-Poly1305* (faster on processors without AES instructions, like older Raspberry Pis). Each file's header names its algorithms and their settings, so a change applies to new files and every older one still opens, as do the files made before there was a choice. Backups in the folder on this server stay unencrypted. The passphrase is kept in the settings like the other secrets, so scheduled copies run unattended; it's never shown again. **Losing the passphrase loses those backups: nothing, not UniDash nor anyone else, can open them without it.** Keep it somewhere other than the server, like a password manager. Restoring an encrypted file uses the saved passphrase; a file made with an earlier passphrase asks for that one (UniDash keeps only the current one), and a wrong one is refused before anything is written. Plain files are always taken, with encryption on or off. Turning encryption off forgets the passphrase.

*Restore* always rolls back the log data. Tick *Also restore the settings* to roll those back too: devices signed in now stay signed in if their user existed then, agents added since have to be added again, and the server restarts to load them. Before restoring, it backs up the current data and settings, so a restore can be undone. Backups made before module tables (including all from before SQLite) can't be restored.

## Searching logs

Lines from log modules can be searched with **LogQL**, the query language of Grafana Loki, so Loki queries work as they are:

```
{agent="nas", unit=~"smb.*"} |= "denied" | logfmt | status >= 400
sum by (unit) (rate({module="logs"} | level="error" [5m]))
```

A query picks streams by their labels (`feed`, `module`, `agent`, `level`, and each module's own, like `unit`), then filters lines (`|=`, `!=`, `|~`, `!~`, `|>` patterns), parses them (`json`, `logfmt`, `regexp`, `pattern`, `unpack`), filters on what it found (`status >= 500`, `took > 1s`), reformats them (`line_format`, `label_format`, `keep`, `drop`), or turns them into numbers over time (`count_over_time`, `rate`, `bytes_rate`, `sum/avg/max/quantile_over_time` with `unwrap`, then `sum by (…)`, `topk`, arithmetic and comparisons). Each user only ever sees the lines of modules they're allowed. A line's fields (like the journal's `_PID`) can be filtered on, unwrapped and grouped by, but don't split a metric into one series each, like Loki's structured metadata. A range function gives at most 1,000 series (one a stream, unless grouped); `sum by (…)` of `count_over_time`, `rate`, `bytes_over_time` or `bytes_rate` counts by group as it reads, so it works over any number of streams. Each chunk of lines keeps a small filter of the words and ids in them (at most 1% of the lines' size), so a search for an id or a rare word reads only the chunks that may hold it: a literal of 15 letters and digits or more (`|= "4bf92f3577b34da6a3ce929d0e0e4736"`), or shorter words the literal sets apart (`|= "user=bob "` checks `bob`), in `|=`, `|~` (with `(?i)` too) and `|>`. A `line_format` or `label_format` template does at most 1 MB of work on a line, plus 16 times the line and its labels (each function's text in and out, what it writes, 64 for each turn of a `range`), and can't call other templates (`template`, `block`): past that the line gets `__error__="TemplateFormatErr"`, so no query can make the server run out of memory.

Metric queries read numeric history too: each feed with a table is a stream labeled `feed`, `module` and `agent`, whose columns are fields (`temps.cpu` as `temps_cpu`), so the same language charts and alerts on readings: `avg_over_time({feed="desk/system"} | unwrap cpu [10m])`, or `max_over_time({module="system"} | unwrap temps_cpu [1h]) by (agent)`.

- **Explore** (*Menu → Explore*) runs queries with a volume histogram, line details, context, patterns and fields; see [Dashboards](docs/dashboards.md#exploring-logs). Its switch at the top goes to traces and profiles.
- **The API**: `GET /api/query?q=…&from=…&to=…` (`limit`, `direction`, `step`: seconds or a duration, a millisecond at least, 11,000 steps at most) returns lines or series; `/api/query/volume`, `/patterns`, `/fields`, `/labels`, `/labels/<name>/values`, `/context` and `/tail` (live, server-sent events) do what their names say. Admins can delete lines (an organization's admins only its own), for a secret logged by mistake: `POST /api/query/delete` with `{"query": "{feed=\"desk/app\"} |= \"password=\"", "from": …, "to": …}` (a selector and line filters only).
- **Grafana**: UniDash answers Loki's API (`/loki/api/v1/query_range`, `query`, `labels`, `label/<name>/values`, `series`, `index/stats`, `index/volume_range`). In Grafana, add a *Loki* data source with UniDash's address, and under *Authentication* basic auth with any user name and an API token as the password.
- **Traces** are searched with **TraceQL**, Grafana Tempo's query language (`{ resource.service.name = "checkout" && status = error }`, `{ kind = server } | rate() by (resource.service.name)`): `GET /api/spans/search`, `/api/spans/trace/<id>`, `/api/spans/query` (metrics, as `/api/query` answers), `/api/spans/tags` and `/api/spans/servicegraph` (which services call which). UniDash answers Tempo's API too, for Grafana's *Tempo* data source, and recording rules take TraceQL metrics, with a *Span metrics* preset. See [docs/traces.md](docs/traces.md#searching-traces).
- **Profiles** (continuous profiling, as Grafana Pyroscope does) come from Pyroscope's SDKs, Grafana Alloy and OpenTelemetry profilers, are merged per minute after a day, and show as flame graphs: `GET /api/profiles/types`, `/api/profiles/merge` (a flame graph tree, or pprof for `go tool pprof`), `/api/profiles/series` and `/api/profiles/diff`. UniDash answers Pyroscope's query API too, for Grafana's *Pyroscope* data source. See [docs/profiles.md](docs/profiles.md).
- **Pushing logs to UniDash**: Loki clients (Promtail, Alloy, Fluent Bit, Vector, Docker's Loki driver) and OpenTelemetry exporters can send straight to UniDash's own address: `POST /loki/api/v1/push` (JSON or protobuf) and `POST /v1/logs` (OTLP over HTTP, JSON or protobuf), with an API token of full access as the basic-auth password or bearer token, for a user who may see *Pushed logs*. The lines land in the feed `server/push`, labeled by `service_name`, `job`, `host`, `container`, `app` and `namespace` (other labels, structured metadata and OpenTelemetry attributes become fields, the instrumentation scope's name and version too, as `scope_name` and `scope_version`). Bodies may be gzipped (OTLP also snappy; not zstd or deflate). Over a user's or organization's lines or bytes a second (a line's bytes are all of it as stored: text, labels and fields), a push gets 429 and shippers send it again; a batch sent twice doesn't double lines, as a line with the same time, text and fields in a stream is kept once. UniDash's port is HTTPS with its own certificate: give a shipper `tls.crt` from the data folder as its CA, with a name the certificate holds as the server name (Alloy: `tls_config { ca_file = "/path/tls.crt"  server_name = "localhost" }`). A shipper in a container reaches the host as `host.docker.internal`: Docker Desktop passes it on even to `127.0.0.1`; Docker Engine on Linux needs `--add-host=host.docker.internal:host-gateway` (Compose: `extra_hosts`), which is the bridge's address (`172.17.0.1`), so UniDash must listen there or on all addresses (the default `-addr :8080`). *Server settings → Rules → Pushes* bounds what one push may cost, with the log store's profile filling them in (Small, Server, Cluster): lines, spans or profiles per push (20,000, 100,000, 500,000), the most it may expand to as lines or spans, the labels and attributes they share counted for each (16, 64, 256 MB), pushes read and decoded at once (4 and 2, 16 and 4, 64 and 16), and the time to send a body in (30, 30, 60 seconds). Bigger pushes are refused, saying to send smaller batches; [receivers](docs/modules.md#log-modules) take the same limits as flags. To take pushes on a port of their own, or syslog from routers and NAS boxes, add a server source with the `loki`, `otlp` or `syslog` module (and for traces, the `otlp`, `zipkin` or `jaeger` module).
- **Annotations** mark events on time charts (Explore shows them, and *Add note* adds one): `GET /api/annotations?from=…&to=…` (`tags=a,b`, `dashboard=slug`, `feed=src/name`), `POST /api/annotations` with `{"time", "end", "text", "tags", "dashboard", "feed", "tone"}` (time defaults to now) returns `{"id"}`, `DELETE /api/annotations/<id>` (its author or an admin). Anyone logged in, or a token with full access, can add them; on a dashboard only its editors. They go after the history's *Delete* time: their organization's, when it has its own history settings. Time series and bars on dashboards show them too ([Query panels](docs/dashboards.md#query-panels)).
- **API tokens** (*Server settings → Tokens*, or `POST /api/tokens` with `{"name", "user", "scope": "read" or "full", "days"}`) let programs use the API as a user: sent as `Authorization: Bearer udt_…` or as a basic-auth password. A read token can't change anything. The secret is shown once. See [the API](docs/api.md).

**Recording rules** (*Server settings → Recording rules*) run a metric query every so often and save each series' value in the feed `server/recorded`, labeled `rule` and with the series' labels, the value as the field `value`. Charts and alerts over weeks then read a few points instead of every line again: `last_over_time({feed="server/recorded", rule="errors"} | unwrap value [5m]) by (unit)`. A rule may be a TraceQL metrics query too; *Span metrics* adds rules for each service's requests, errors and duration quantiles ([docs/traces.md](docs/traces.md#traceql)). They're kept like other log lines, so give the `recorded` module a longer time under *History → Exceptions* to look further back. Anyone allowed the recorded feed sees all its rules' values, so record only what they may see.

The server watches itself too: the built-in feed `server/unidash` reports the log store's lines a second, how far writing is behind, memory, disk space, and queries, every 10 seconds (with object storage, also uploads, upload bytes and failures, and cache hits, misses and bytes fetched in those 10 seconds); it's kept as history, so it can be charted on a dashboard.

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
"$UNIDASH_BIN" api POST /api/agents/desk/info '{"fields":["uptime","time","modules"]}'
```

(from a module, which has `$UNIDASH_BIN`, `$UNIDASH_URL` and `$UNIDASH_TOKEN`; it keeps the token off the command line, where other users would see it.)

For any other module, *Only send these fields* makes the agent send just the named top-level fields of its messages, to save bandwidth.

## Writing a module

A module is a folder with a `module.json` (its name, settings, buttons, widgets and what to save), an executable `run` that prints one JSON message per line, and optionally a `widget.js` that draws it from the standard UI elements. A module can offer several widgets, each with its own size and minimum size, that zoom or fill their card as it's resized, with options set in each card's *Edit* dialog and choices each viewer picks, declared in `module.json`.

`unidash module new NAME` writes a working module to start from, and `unidash module dev ./NAME` runs it in a throwaway UniDash on 127.0.0.1 that reloads it, and the page, on every save; `unidash module check` and `test` check it for CI.

[docs/modules.md](docs/modules.md) covers all of it, starting with a guide to those commands: how modules run, every `module.json` field, widgets, sizes and scaling, the UI elements and charts, the API modules use to read other feeds and press buttons, history tables, and records:
tables of rows people edit, like a network map's devices. Open `/static/ui.html` on your server to see every UI element live.

## The scheduler

Add a server source with the scheduler module, put its widget on a dashboard and build rules in the widget's forms. Each rule says when it runs, optionally if it should, and what it does.

- **When**: a single date and time, each day of a period, a repeating schedule (every few minutes, hours, days, weeks, months or years, at set times and days, until a date, for a while or a number of times), a weekly plan with its own times each day, or whenever a feed's data changes (optionally only once it has held for a while, or for a number of readings, and again every so often while it holds).
- **If**: checks on live values (above, below, between, is, changed), a device that has sent nothing for a while, the time of day, days of the week and dates, grouped as *all of* or *any of*, nested as deep as needed, and *not*.
- **Do**: press buttons of other server sources (with retries), wait, show notices in the widget or send them through the notify module, and open an [incident](docs/incidents.md) (`{"incident": {"title", "severity", "page"}}`), which the same alert joins again while it's open.
- **Alerts on log queries**: a rule can watch a LogQL metric query, like `sum by (unit) (rate({module="logs"} | level="error" [5m])) > 0.1 for 5m`, checked every minute (or as often as `every` says). Each series (each `unit` here) is an alert of its own: *pending*, then *firing* once it has held for `for`, then *resolved*. The actions run once for each series that starts firing, again every `again` while it fires, and when it's resolved if asked. `noData` fires when the query returns nothing for a while, like a feed gone silent. The widget shows what's firing and pending, and the History tab keeps every firing and resolution.
- **Notifications**: a notify step can go through a source of the `notify` module (ntfy, Telegram, email, Discord, Slack, Matrix, Pushover, Gotify or a webhook; its channels are made in its widget, with their tokens in its Secrets setting) instead of the widget, with a title, the channels to use, a severity from its tone, and a link to Explore with the query. Text and title are templates: `Errors on {{.labels.unit}}: {{.value}}/s`. The scheduler's *Runs as* user needs the notify source's `send` button and must be allowed to see the feeds it queries.
- **Routing**: a notify step set to send *through the routes* goes to the first route whose labels match (the alert's labels plus `rule` and `severity`, with `=`, `!=`, `=~`, `!~` as in LogQL). A route can continue to the next ones, group notices that come together into one ("3 alerts: …"), and repeat a firing alert every few hours. A route can also page an [on-call](docs/oncall.md) escalation chain instead: each alert pages it until someone acknowledges, and the alert's end resolves the page.
- **Silences**: from an alert, *Silence* keeps its notices in for an hour, a day, a week or until a time. Its alert still fires and shows in the widget, marked silenced. Who may silence is a button of its own, apart from editing rules.
- **Quiet hours**: at night (or any time on chosen days), notices to phones, mail and chat wait, except those that match an exception like `severity=critical`. When quiet hours end, they go out as one summary; an alert that was resolved meanwhile is dropped. Routes, silences and quiet hours are on the widget's *Alerting* tab.

Every rule appears as a plain sentence with its next and last run, and a History tab lists what ran and why. Anyone allowed to use the source's buttons can run a rule now, pause it or skip its next run. Times follow the server's clock, including daylight saving. A rule can be limited to once in a while (`cooldown`) and can make up a run missed while the scheduler was stopped (`catchUp`). Set the source's *Runs as* to a user with only the buttons it needs; everything it presses shows in the audit log. Rules, routes, silences and quiet hours are the module's [records](docs/modules.md#records), one row each, which the engine reads again as soon as one changes, without restarting; who may edit rules, alerting and silences are buttons of their own in *Server settings → Users*. A source made before kept them in its *Rules* setting, which the server moves into the records once (the format is described at the top of `src/schedule.go`).

## Security notes

- Modules run with the service's permissions, so only install modules you trust. The web interface can't add or change scripts, and each machine only runs modules root approved there, or that a publisher root trusts there signed. Roll-outs from the server change nothing on that.
- Trust a publisher's key only if you'd let them install software on the machine, and allow agent updates only for agents whose `agent.env` has the server's HTTPS address and pin, preferably as `"updates": "signed"`: with `"server"`, whoever controls the server is root on those agents.
- A server source's API key has full access unless its *Runs as* names a user; give modules that press buttons, like the scheduler, a user with only the buttons they need.
- Traffic is encrypted with the built-in HTTPS. With `TLS=off`, keep it behind an HTTPS reverse proxy or a VPN such as Tailscale: over plain HTTP, passwords and agent tokens travel unencrypted.
- "Viewers can use its buttons" on a public dashboard means anyone who can open it can, for example, shut down your PC.
- [docs/security.md](docs/security.md) has the security design: what is built, and what comes with modules that can run commands or control a machine remotely.
