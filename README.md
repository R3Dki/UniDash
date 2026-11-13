# UniDash

Modular Dashboard based on a webserver and "agents" that retrieve data from machines and send it to the server.
Allows for multiple dashboards with configurable grids and modules to fit every need, both statuses and action, even good for log aggregation if need be.

Everything shown comes from **modules**: small scripts that print JSON. The program is `unidash`: one binary is the server, the web interface and the agent.

- Multiple dashboards, each public or login-only, with its own layout, background, colors and custom CSS.
- Live updates: whatever a module prints reaches the browser immediately.
- Controls: modules can have actions, such as turning a PC on (Wake-on-LAN) or off.
- Modules are installed separately, from the [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) repository: `system` (CPU, memory, disk, temperatures), `weather`, `power`, `logs` (systemd journal, one machine or all of them), `scheduler` (rules that press buttons, wait and show notices: once, on a repeating schedule, on a weekly plan or when data changes, with conditions), or your own. Only the agent's built-in `agent` module comes with UniDash.
- Keeps the history of everything, compressed as it ages, with charts.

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

Move the mouse (or tap) on a dashboard and a menu button shows at the bottom left. It opens the menu: your dashboards, *Edit this dashboard*, *Dashboard settings*, *Server settings* and your account.

- **Server settings → Server sources**: run a module on the server, such as weather for your city.
- **Edit this dashboard → Add widget**: drag a module from the list onto the grid, or press its **+** to put it in the first free spot. `server/<name>` is a server source, `<agent>/<module>` comes from an agent, and *All machines* merges one module from every machine (for logs).
- Drag widgets to move them and drag their corner to resize; they snap to the grid's cells. With the keyboard, use the arrow keys, or Shift+arrows to resize. **Done** saves, **Cancel** throws the changes away.
- **Menu → Export this dashboard** saves it as a file (its look, widgets and background, without its sharing), and **Import a dashboard** (in the menu and on the dashboard list) makes a new dashboard from such a file, on this server or another. Widgets keep their sources by name.
- **Dashboard settings**: name, sharing, the grid (columns, row height, gap), the background (a color, a gradient, an animated shader, an image or a video) and the style: a preset (Midnight, Daylight, Ember, Forest, Mono), accent color, card opacity, corners, blur and font. Changes preview live behind the panel.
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
- **Exceptions**: for one module everywhere (`logs`: keep 30 days) or one feed (`desk/logs`, `server/weather`), with their own times, or *Don't save* at all. A feed's exception wins over its module's.

*Server settings → Rules → Log storage limit* caps the space; when it's reached, the oldest rows of all tables are compressed early to make room. The *Logs* view of a source or agent charts any of its numbers over the last hour, day, week, month or year.

*Server settings → Backups* backs up on a schedule: daily, weekly, monthly or every so many minutes, hours or days. It also sets how long backups are kept, and how many: with a limit of 3, the fourth backup replaces the oldest. *Back up now* makes one immediately.

Each backup holds the history, the availability log and the settings: users, dashboards and their backgrounds, sources, agents, rules, and the server's HTTPS key (so agents still trust a server restored on a new machine). They're kept in `/var/lib/unidash/backups`; copy that folder elsewhere to survive a broken disk.

*Restore* always rolls back the log data. Tick *Also restore the settings* to roll those back too: devices signed in now stay signed in if their user existed then, agents added since have to be added again, and the server restarts to load them. Before restoring, it backs up the current data and settings, so a restore can be undone. Backups made before module tables (including all from before SQLite) can't be restored.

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

A module is a folder, installed with `unidash module install` (see *Installing modules*). The modules in the [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) repository are good examples, and its README has each one's guide. The folder name is the module's id: lowercase letters, digits and dashes, and `agent` is reserved for the built-in agent module.

```
modules/disk-health/
  module.json   name, settings, actions
  run           any executable
  widget.js     optional: how to draw it
```

**`run`** prints one JSON message per line, whenever it likes, and each line is sent on at once. Plain text lines become JSON strings. A script can run forever, or exit and be run again after `interval` seconds. Its settings arrive as `SETTING_<KEY>` environment variables. With an argument, as in `run shutdown`, it should do that action and exit; data sent with an action arrives as `ARG_<KEY>` variables.

The same module can run on the server and on agents. `$UNIDASH_ROLE` is `server` or `agent`, so one script can behave differently in each place, as the power module does:

```sh
case $UNIDASH_ROLE in
server) ... ;;
agent) ... ;;
esac
```

```sh
#!/bin/sh
while :; do
	echo "{\"load\": $(cut -d' ' -f1 /proc/loadavg)}"
	sleep 5
done
```

**`module.json`**:

```json
{
  "name": "Load",
  "version": "1.0.0",
  "capabilities": ["read"],
  "requires": ["awk"],
  "depends": ["system"],
  "interval": 0,
  "keep": 1,
  "size": [3, 2],
  "settings": [
    { "key": "every", "label": "Seconds", "hint": "Default 5", "required": false, "secret": false },
    { "key": "mode", "label": "Mode", "options": ["fast", "quiet"] },
    { "key": "target", "label": "Target", "role": "server" }
  ],
  "actions": [
    { "name": "reset", "label": "Reset", "confirm": true },
    { "name": "probe", "label": "Probe", "hidden": true }
  ],
  "table": { "load": "real", "status": "text", "temps.cpu": "real" },
  "tables": { "disks": { "name": "text", "used": "int" } }
}
```

`capabilities` says what the module does, from this list: `read` (only reports data), `network` (contacts other hosts), `power` (wakes, shuts down or restarts machines), `control` (changes the machine: services, files, settings), `shell` (runs any command or opens a terminal) and `remote-desktop` (sees the screen or sends input). People see them before installing. Without the field, a module counts as `read`, or `control` if it has actions. `requires` lists programs it needs on the PATH; if one is missing, the module is blocked and says which. `depends` lists modules it needs on the same machine (see *Installing modules*).

`table` is what the history saves: each column is a key of the module's messages, or a path into them (`temps.cpu`, `load.0` for the first of a list), with its type: `int` (whole numbers), `real` (decimals), `text` or `bool`. The time and the feed are added on their own. Every column can be empty: a message without that key, or a module told to send only some keys, leaves it so. Types are enforced: a message with `"load":"n/a"` is still shown but not saved, and the widget says why until a message is saved again. Keys that aren't columns are shown but not saved, so a module can send more than it keeps, like the weather forecast. A module without a table isn't saved at all. `tables` adds more tables for one module, named `<module>/<name>` (`load/disks`); a message goes to one of them by naming it in its `"table"` key, and to `table` otherwise.

A new version of a module can add columns; columns it no longer declares stay with their data. A column whose type changes loses its saved values (a migrator is planned), so while machines run versions that disagree on a type, update them together.

`keep` is how many recent messages a new viewer gets: 1 for a status, hundreds for logs. After a restart they come back from the module's table, so keys that aren't columns are missing until the next message. `runs` limits where the module runs: `["server"]` (like the scheduler) or `["agent"]`; without it, both. Secret settings are never sent back to the browser. A setting with `options` shows as a list to choose from; empty means the first option. A setting with `"role": "server"` or `"role": "agent"` only shows, and only reaches the script, in that place. A setting with `"lines": true` is a box for several lines of text. A `hidden` action gets no button: it's for other modules to call through the API.

**`widget.js`** is optional. Without it, the dashboard shows the latest message as a table. With it, export a custom element class, built from the standard UI elements in `/static/ui.js`:

```js
import * as ui from '/static/ui.js';
export default class extends HTMLElement {
  connectedCallback() {
    this.cpu ||= ui.bar(null, { label: 'CPU', warn: 70, bad: 90 });
    this.state ||= ui.indicator(null, { label: 'Unknown' });
    this.replaceChildren(ui.col(this.state, this.cpu, ui.actions(this)));
  }
  push(data, feed) {
    this.cpu.set(data.cpu);
    this.state.set(data.online, data.online ? 'Online' : 'Offline');
  }
  // this.act('reset') runs an action, this.refresh() asks for a new reading,
  // and this.canControl says whether the viewer may use buttons.
}
```

**Standard UI elements**: every function in `/static/ui.js` returns a plain element that follows the dashboard's style, so all widgets look and work alike. Open `/static/ui.html` on your server to see them all, in every preset, with live data. Outputs have `set()` to update them in place as data arrives; inputs call back with the new value, and have `set()` and `value` too (`set()` doesn't call back). Colors come in tones: `accent`, `good`, `warn`, `bad`, `neutral` and `off`. `warn` and `bad` are levels: past them, a value takes that tone (higher is worse, unless `bad` is below `warn`, like a battery).

| | |
|---|---|
| Inputs | `button(text, onclick, { kind, icon, small, confirm })` (kind `primary`, `danger`, `soft`, `ghost`; busy while a returned promise runs) · `actions(widget)` (buttons for the module's actions, when the viewer may use them) · `toggle(text, on, cb)` · `checkbox(text, on, cb)` · `toggleButton(text, pressed, cb, { icon, on, round })` (stays pressed, like Mute; `on: { text, icon }` shows while pressed) · `radios(options, value, cb)` · `segmented(options, value, cb)` · `choice(options, value, cb, { round })` (separate buttons with icons, one pressed) · `select(options, value, cb)` · `input(value, cb, { type, unit, suggestions, live })` · `textarea(value, cb, { rows, mono, live })` · `slider(value, cb, { min, max, step, unit })` · `stepper(value, cb, { min, max, step, unit })` · `knob(value, cb, { min, max, step, unit, look })` (look `arc` or `dial`; steppers and knobs also turn with the mouse wheel, one step a notch) · `pad({ x, y }, cb, { x, y })` (a 2D area split in four, each axis with its own range, like `x: { min: -100, max: 100 }`; `curve: true` takes a list of points, like a fan curve) · `colorPicker('#rrggbb', cb, { swatches, inline })` · `upload(files => …, { accept, multiple, compact })` · `download(text, data, { filename })` |
| Pickers | `wheel(options, value, cb)` (like a phone's: swipe, drag, or one option a notch of the mouse wheel) · `timePicker('07:30', cb, { format, step })` (format `h:m`, `h:m:s` or `h`) · `datePicker('2026-11-12', cb)` · `weekPicker('2026-W46', cb)` (ISO weeks, Monday to Sunday) · `monthPicker('2026-11', cb)` · `yearPicker('2026', cb)` · `calendar(day, cb, { marks })` (laid out like a phone's date picker: the date picked on top, the month and the year with ‹ › and a list each, the days, and Today; `marks` puts dots under days) · `weekdays(['mon', 'fri'], cb, { format, multiple })` (format `narrow` M T W, `short` Mon Tue Wed, `long` Monday…) · `monthDays([1, 15, 'last'], cb)` (days of the month) |

| Menus and help | `menu(text, items)` (items `{ label, icon, onclick, checked, danger, disabled, items }`, `items` being a submenu, or `'-'`; no text makes a ⋯ button) · `splitButton(text, onclick, items)` · `tip(text)` (a ? button with an explanation, to put by a label: `field(['Every', tip('…')], control)`) · `tooltip(element, text)` (shown on hover and keyboard focus) |
| Outputs | `bar(value, { label, max, unit, detail, warn, bad })` (`null` shows it busy) · `stackedBar(parts, { size, vertical, share })` (thick with `size`, standing up with `vertical`, shares in the legend) · `gauge(value, { label, max, unit, warn, bad, zones })` (a thin ring shows the levels: fine, high, critical) · `indicator(state, { shape, icon, label, pulse })` (shape `dot`, `square`, `ring`, `led`, `bar` or `icon`; state a tone, or `true`/`false`) · `badge(text, tone, { icon })` · `stat(value, { label, unit, sub, trend })` · `sparkline(values)` (and `.push(v)`) · `columns(values, { labels })` · `chart(rows, options)` (below) · `keyValue(object)` · `table(columns, rows, { sort, striped })` (column `type: 'check'` shows ✓ Yes and ✕ No badges, `type: 'badge'` a badge, `href(row)` a link) · `list(items)` (rows of `{ label, sub, icon, tone, value, onclick }`) · `output(text)` (read-only text with copy and open-larger buttons; `.push(line)` adds a line) · `steps(names, current, { failed, running })` (how far a process has got; `set(i)` moves it on one step after another, and `running` turns a ring around the current step) · `image(url, { caption, ratio, refresh })` (a click opens it over the page, to zoom and move around) · `carousel(elements, { auto })` (goes round, after the last comes the first) · `browser(url)` (a web page inside the widget; many public sites refuse it, devices on your network usually don't) · `spinner(label, { kind, size })` (kind `ring`, `dots`, `spokes`) · `empty(text)` |
| Maps and graphs | `worldMap(data, { links, scale, colors, view, detail })` (countries lit up by value, or points at `{ lat, lon }`, with animated links between countries or points; zoom with the wheel, pinch or `zoomTo('europe' \| 'IT' \| [lon0, lat0, lon1, lat1])`; hover shows the value and its share of the total) · `sankey(links, { nodes, columns })` (flows from sources to targets) · `treemap(items, { color, other })` (parts of a whole, nested in groups, or colored by value; click a group to open it) · `network({ nodes, links })` (services and the calls between them, with stats and flowing dots) · `chart3d(data, { type })` (3D `bars`, `surface` or `scatter`; drag to turn) · `logs(lines, { numbers, wrap })` (a log viewer: colors by level, filters, search, follow, download, and a larger live view) |
| Messages | `toast(text, { tone, action })` (a few seconds at the bottom of the page, above everything) · `alert(text, { tone, title, actions, onclose })` (a box at the top of a widget or page) |
| Text and layout | `label(text, icon)` · `text(text, { size, tone, muted, mono })` · `field(label, control, hint)` · `tabs([{ label, icon, content }])` (one page at a time; anything outside the tabs stays on every page) · `col(...)` · `row(...)` · `spread(...)` (to both ends) · `grid(n, ...)` · `divider()` · `icon(name, size)` (names in `ICONS`) · `format(value, { unit, digits })` · `level(value, { warn, bad })` · `h(tag, attrs, ...children)` |

Each picker is a field that opens a grid, with `wheel: true` it opens wheels instead, and `inline: true` shows the grid or wheels themselves. Date, week, month and year pickers pick a period with `range: true`: the value is then `{ from, to }`, picked by clicking where it starts and where it ends (or on From and To wheels). `min` and `max` limit them; `header: false` and `today: false` leave out the top and the Today button. Saturdays and Sundays show in the weekend color (`--weekend`) in every calendar and in `weekdays`.

**World map borders**: without more data, `worldMap` draws a simplified world where regions are continents; points and links are still exact. For country borders, save `countries-110m.json` from the [world-atlas](https://github.com/topojson/world-atlas) package (made from Natural Earth's public domain data, about 100 kB) as `web/world.json` and rebuild. Any TopoJSON or GeoJSON of countries with ISO ids works too.

Menus, tips and pickers open in floating panels that show above everything, so a card's edge never cuts them off. Panels, dialogs and alerts fade in and out; `leave(element)` takes your own element away the same way.

**Charts**: `chart(data, options)` draws a `line`, `area`, `bar`, `hbar` (sideways bars), `scatter`, `pie`, `donut`, `radar` or `heatmap` chart. `data` is a list of numbers, or of rows with an x value and one value per series; `set(data)` redraws it and `push(row)` adds a row.

```js
ui.chart(rows, { type: 'bar', x: 'day', series: ['solar', 'grid'], unit: 'kWh', values: 'over' })
ui.chart(rows, { x: 'time', series: [{ key: 'cpu', label: 'CPU', band: ['low', 'high'] }], unit: '%', curve: 'smooth',
  detail: () => loadWeek() })   // the larger view can show other data, like a longer history
```

| Option | |
|---|---|
| `x` | the rows' key for x: a label, a number or a `Date` (lines, areas and scatter charts space those by value) |
| `series` | keys, or `{ key, label, tone, unit, type, curve, band, below, axis, color }`; default every number in the rows. `type` mixes kinds (bars with a line); `band: [low, high]` shades a range around a line; `below: true` draws it mirrored under the axis, like traffic sent under traffic received; `axis: 'right'` gives a line or area its own scale on the right (set it with `right: { min, max, unit }`) |
| `curve` | `linear`, `smooth` or `step` |
| `stacked` | stacks bars and areas; negative values stack downwards, so ups and downs make centered bars. `'percent'` stacks each row as shares of its total, filling the chart |
| `zones` | bands behind the data, `[{ from, to, tone }]`, like heart-rate zones; `true` makes them from `warn` and `bad` |
| `color` | `'value'` colors bars by their value and lines and areas along it: by `zones`, else `warn` and `bad`, else `colors` (tones or CSS colors from low to high, or `'heat'`, `'traffic'`, `'cool'`). Heatmaps take `colors` and `log: true` too |
| `sync` | a name: charts sharing it show the same moment when one is pointed at, like panels of one dashboard |
| `values` | each value `over` the bar or point, `inside` the bar near its end, or `under` the chart; `true` on pies and heatmaps. Values that don't fit drop their unit, then are left to the hover readout |
| `grid` | gridlines at round values that follow the data's range and the chart's height (on by default) |
| `hover` | a crosshair (lines) or a highlight (bars, slices, cells) with every series' value under the pointer, or with the arrow keys once the chart is focused (on by default) |
| `detail` | a button that opens a larger view with a table of the data; a function returns other data for it, or a promise of it |
| `legend` | shown for two or more series or slices; clicking a key hides or shows its series. `'table'` lists the series with stats (`stats: ['mean', 'max', 'min']`, also `'last'` and `'sum'`); `'share'` shows each one's share of the total in big figures |
| others | `min`, `max`, `unit`, `digits`, `warn` and `bad` (bars past them take those tones), `height` (pixels, default 160), `label` (for screen readers and the larger view), `xFormat(x)`, `keep` (rows kept, default 1000) |

A chart has one value axis, plus one on the right for series with `axis: 'right'`; for more units, use separate charts with the same `sync`. One series is drawn in the accent color; several take eight chart colors in a fixed order chosen to stay distinguishable with color blindness.

Options are values, `[value, text]` pairs or `{ value, label, icon }`. Widgets that build their own HTML still match: plain buttons, inputs, selects, checkboxes and radio buttons are styled already, and the colors are CSS variables (`--text`, `--muted`, `--accent`, `--good`, `--warn`, `--bad`, `--line`, `--control`, `--field`, and `--tone` under any `data-tone`). `h` and `addStyle` are also still exported from `/static/app.js`.

**Reading other feeds**: a module can fetch any feed's latest data, or trigger a fresh reading, through the API. It gets `$UNIDASH_URL` and `$UNIDASH_TOKEN` for this:

```sh
curl -H "Authorization: Bearer $UNIDASH_TOKEN" "$UNIDASH_URL/api/feeds/gaming-pc/system"
curl -X POST -H "Authorization: Bearer $UNIDASH_TOKEN" "$UNIDASH_URL/api/feeds/server/weather/refresh"
```

`GET $UNIDASH_URL/api/feeds` lists every feed. To run another module's action with data, send it as JSON; it arrives as `ARG_MAC` and so on:

```sh
curl -X POST -H "Authorization: Bearer $UNIDASH_TOKEN" -H 'Content-Type: application/json' \
  -d '{"args":{"mac":"aa:bb:cc:dd:ee:ff"}}' "$UNIDASH_URL/api/feeds/desk/power/actions/check"
```

**Following feeds live**: instead of asking again and again, a module can follow feeds as they change. `$UNIDASH_BIN watch desk/system */logs` prints one JSON line per message (`{"f":"desk/system","m":"system","d":{...}}`), starting with each feed's current data, and reconnects by itself:

```sh
"$UNIDASH_BIN" watch desk/system | while read -r line; do
	# react to each reading here
done
```

It's the same as reading `$UNIDASH_URL/api/stream?feeds=desk/system,*/logs` with the token. Lines like `{"f":...,"off":true,"e":"..."}` say a feed went offline or started failing.

**Keeping things**: a server source gets `$UNIDASH_STATE`, a private folder of its own in the server's data directory, for whatever it keeps between runs (the scheduler keeps its last runs there). It lasts through restarts of the source and the server, and goes when the source is removed.

**History**: `GET $UNIDASH_URL/api/history?feed=desk/system&from=<unix time>&to=<unix time>&points=300&fields=cpu` returns the feed's numbers in about that many points, each field as `[average, lowest, highest, readings]`.

**What a module may do**: each server source gets its own `$UNIDASH_TOKEN`. With *Runs as* set to a user in the source's settings, it may read and press only what that user may; without it, it has full access. Either way, what it presses is recorded in the audit log. Agents' modules can read and refresh feeds as long as the *Rules* allow it, but not press buttons.

## The scheduler

Add a server source with the scheduler module, put its widget on a dashboard and build rules in the widget's editor. Each rule says when it runs, optionally if it should, and what it does.

- **When**: a single date and time, each day of a period, a repeating schedule (every few minutes, hours, days, weeks, months or years, at set times and days, until a date, for a while or a number of times), a weekly plan with its own times each day, or whenever a feed's data changes (optionally only once it has held for a while, or for a number of readings, and again every so often while it holds).
- **If**: checks on live values (above, below, between, is, changed), a device that has sent nothing for a while, the time of day, days of the week and dates, grouped as *all of* or *any of*, nested as deep as needed, and *not*.
- **Do**: press buttons of other server sources (with retries), wait, and show notices in the widget.

Every rule appears as a plain sentence with its next and last run, and a History tab lists what ran and why. Anyone allowed to use the source's buttons can run a rule now, pause it or skip its next run. Times follow the server's clock, including daylight saving. A rule can be limited to once in a while (`cooldown`) and can make up a run missed while the scheduler was stopped (`catchUp`). Set the source's *Runs as* to a user with only the buttons it needs; everything it presses shows in the audit log. Rules are kept as JSON in the source's *Rules* setting (the format is described at the top of `schedule.go`), and the old one-rule-per-line format still works.

## Security notes

- Modules run with the service's permissions, so only install modules you trust. The web interface can't add or change scripts, and each machine only runs modules root approved there.
- A server source's API key has full access unless its *Runs as* names a user; give modules that press buttons, like the scheduler, a user with only the buttons they need.
- Traffic is encrypted with the built-in HTTPS. With `TLS=off`, keep it behind an HTTPS reverse proxy or a VPN such as Tailscale: over plain HTTP, passwords and agent tokens travel unencrypted.
- "Viewers can use its buttons" on a public dashboard means anyone who can open it can, for example, shut down your PC.
- [docs/security.md](docs/security.md) has the security design: what is built, and what comes with modules that can run commands or control a machine remotely.
