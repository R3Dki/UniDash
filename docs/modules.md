# Making modules

Everything a dashboard shows comes from a module: a small program that prints JSON, and a `module.json` that says
what it is, what to keep and how its widget looks. This page starts with a guide to making one (`unidash module
new`, `dev`, `check` and `test`), then is the reference.

**Guide**

- [A first module](#a-first-module): make it, try it, check and test it, install it

**Reference**

- [How a module works](#how-a-module-works)
- [The run script](#the-run-script)
- [module.json](#modulejson)
- [Widgets](#widgets)
- [Sizes and scaling](#sizes-and-scaling)
- [Standard UI elements](#standard-ui-elements)
- [Layouts](#layouts)
- [Talking to UniDash](#talking-to-unidash)
- [History tables](#history-tables)
- [Records](#records)
- [Log modules](#log-modules)
- [Trace and profile modules](#trace-and-profile-modules)
- [Pushes from devices](#pushes-from-devices)
- [Checking and testing](#checking-and-testing)
- [Installing, approving and publishing](#installing-approving-and-publishing)

## A first module

### 1. Make it

```bash
unidash module new hello
```

writes a module that works as it is, in `./hello`:

```
hello/
  module.json   what it is: name, a setting, the history it keeps, its widget's layout
  run           a shell script that prints the load average every few seconds, a line of JSON each time
  README.md     what it does, for whoever installs it
  test.json     what unidash module test checks
```

`-kind` picks another start: `data` (the default: readings, with history), `log` (log lines, kept in the log store),
`action` (a button that runs one of its actions), `source` (a server source that runs every 10 seconds, added once
per folder it counts, each with its own history) or `push` (a server source devices push readings to; see
[Pushes from devices](#pushes-from-devices)). `-dir PATH` makes it in another folder than the current one. The
folder's name is the module's id: lowercase letters, digits and dashes.

`hello/run`:

```sh
#!/bin/sh
every=${SETTING_EVERY:-5}
while :; do
	read -r one five _ </proc/loadavg
	printf '{"load":%s,"load5":%s}\n' "$one" "$five"
	sleep "$every"
done
```

`hello/module.json`:

```json
{
  "api": 1,
  "name": "Hello",
  "version": "0.1.0",
  "description": "This machine's load average.",
  "capabilities": ["read"],
  "size": [4, 3],
  "settings": [
    { "key": "every", "label": "Seconds between readings", "hint": "Default 5" }
  ],
  "table": { "load": "real", "load5": "real" },
  "layout": [
    { "element": "stat", "label": "Load", "value": "load", "digits": 2, "sub": "5 minutes: {load5|2}" },
    { "element": "chart", "series": [{ "key": "load", "label": "1 minute" }, { "key": "load5", "label": "5 minutes" }], "min": 0 }
  ]
}
```

Every line `run` prints is a message; `table` keeps `load` and `load5` as history, and `layout` draws the widget, on
dashboards and in reports alike, with no JavaScript (see [Layouts](#layouts); a `widget.js` is for
widgets that need more, see [Widgets](#widgets)).

### 2. Try it

```bash
unidash module dev ./hello
```

starts a throwaway UniDash just for this module:

```
UniDash module dev: Hello (hello) from /home/me/hello, as the server source server/hello
Open http://127.0.0.1:38211/dev/login/K7QX… to log in (once; the link then stops working)
Watching /home/me/hello: saving a file reloads the module and the page. Ctrl-C stops and removes everything.
```

The link logs its browser in, with no password, and opens a dashboard with each of the module's widgets. Then
change the files: each save loads the module again, as the server would, restarts its script and reloads the page
(not while the dashboard is being edited). A change that doesn't load, like a typo in `module.json` or a `run` that
isn't executable, is shown in the terminal and at the bottom of the page, and the module as it was keeps running
until it's fixed. When the script fails, the terminal shows what it wrote on standard error, as its widget does.
A widget's [options](#options-and-choices) are in its *Edit* dialog (*Edit this dashboard*, then its pencil), and its
choices at its top or in its corner menu, as viewers will see them.

- `-settings every=2,mode=fast` gives the module settings, as *Server sources* or an agent's *Configure* would.
- `-role agent` runs it on an agent instead of as a server source: a local agent in the same process, connected to
  the dev instance and started again on every change; its feed is `dev/hello`. It's the default for modules with
  `"runs": ["agent"]`.
- `-port 8090` picks the port; by default it's a free one. It only listens on 127.0.0.1.

The dev instance has nothing to do with a UniDash running on the machine: its data is in a temporary folder that
Ctrl-C removes, it never reads or changes the local policy (`/etc/unidash/policy.json`), and the module runs without
being approved, there only. Changing a history column's type needs a fresh start (Ctrl-C, then again).

### 3. Check and test it

```bash
unidash module check ./hello
unidash module test ./hello
```

`check` reads the module as the server would, plus an author's checks, without running it; `test` runs it, checks what
it prints against its own `module.json` and the cases in `test.json`, and draws its widget to `preview.png`. Both exit
with an error when something's wrong, for CI. A module just made with `new` passes both. See
[Checking and testing](#checking-and-testing) for what they check, their flags and `test.json`.

### 4. Install it

On each machine that should run it, install it as root with `unidash module install ./hello`; or publish it in a
catalog and install it from the web interface. See [Installing, approving and publishing](#installing-approving-and-publishing).

## How a module works

A module is a folder. Its name is the module's id: lowercase letters, digits and dashes (`disk-health`). `agent` is
reserved for the agent's built-in module.

```
modules/disk-health/
  module.json   what it is: name, settings, actions, widgets, what to save
  run           any executable: prints one JSON message per line
  widget.js     optional: how to draw it on a dashboard
```

The same module can run in two places:

- **On the server**, as a *server source*: *Server settings → Server sources → Add* runs it with its own settings,
  under a name you choose (`server/weather`). One module can be added several times, like two weather sources for two
  cities.
- **On an agent**: every agent with the module installed runs it once (`desk/system`). Its settings are under
  *Server settings → Agents → Configure*. The agent starts its modules once it has reached the server, so their
  feeds and records are there when they start, or, when it can't reach it, with the settings it saved last.

Each running copy is a **feed**: `server/<source>` or `<agent>/<module>`. `*/<module>` is every machine's copy
merged, for widgets like the logs that show all machines together.

What happens to a message:

1. `run` prints a line of JSON.
2. The agent (or the server, for a server source) sends it to the server at once. While the server can't be
   reached, an agent keeps up to 4096 messages or 16 MB in memory and sends them once it's back (past that the module
   waits: nothing is dropped, but it can't print more until there's room). Each says how long ago it was printed, so
   the server saves it at that time, and open widgets get it with that time as its `ts` (unless it has a `ts`, `time`
   or `t` of its own), so charts draw it where it belongs; one older than 7 days is dropped. A server from before
   this saves them at the time they arrive. Log, trace and profile modules' wait on disk and keep their own time (see
   [Log modules](#log-modules)).
3. The server keeps the last few (`keep`) for widgets that open later, saves it to the module's history table if it
   declares one, and sends it to every open dashboard with a widget for that feed.
4. In the browser, the widget's `push(data, feed)` draws it.

Buttons go the other way: a widget calls `this.act('shutdown')`, the server checks the viewer may press it, and runs
`run shutdown` where the feed lives. What it prints comes back as a notice.

Each machine only runs modules that root approved there (see
[Installing](#installing-approving-and-publishing)), so nothing in the web interface can add or change a script.
(`unidash module dev` runs a module without approval, but only in its own throwaway instance.)

## The run script

`run` can be any executable: a shell script, Python, a Go binary. It runs in its own folder.

- **Messages**: every line it prints on standard output is one message, sent on at once. Lines that aren't JSON
  become JSON strings. Keep messages small; the largest allowed is set in *Server settings → Rules*.
- **Running forever or not**: a script can loop forever, or print and exit. One that exits is run again after
  `interval` seconds, and at once when someone presses its widget's refresh button.
- **Errors**: if it exits with an error, the last lines it wrote to standard error show on its widgets, and it's
  started again after a pause.
- **Settings** arrive as environment variables: `SETTING_<KEY>`, like `SETTING_EVERY`. An empty setting means "use your
  default".
- **Actions**: `run <action>`, like `run shutdown`, should do it and exit within a minute. Data sent with it arrives as
  `ARG_<KEY>` variables, up to 16 of them and 4096 bytes each; a value may have line breaks (`\n`). What it prints goes back to the person who pressed the button.
- **Where it runs**: `$UNIDASH_ROLE` is `server` or `agent`, so one script can behave differently in each place, as
  the power module does:

```sh
case $UNIDASH_ROLE in
server) ... ;;
agent) ... ;;
esac
```

- **In a cluster** of UniDash instances, a server source runs on one of them at a time, and moves to another when that
  one stops or goes down (see [Running several instances](cluster.md#where-server-sources-run)). Stop within 3
  seconds of SIGTERM, or it may still be running when it starts elsewhere. Its feed and actions reach every instance,
  and its `$UNIDASH_STATE` folder goes with it (see [Keeping things](#keeping-things)).

It also gets `$UNIDASH_URL`, `$UNIDASH_TOKEN` and `$UNIDASH_BIN` to talk to UniDash, and `$UNIDASH_STATE`, a folder
to keep things in (see [Keeping things](#keeping-things)). `$UNIDASH_URL` is the address modules reach the server at,
often a local one; for links people open (in a notification, say), a server source also gets `$UNIDASH_PUBLIC_URL`
when the server has a public address (*Server settings → Login*). On an agent, `$UNIDASH_URL` may be a local proxy to
the server; `$UNIDASH_SERVERS` is the server's own address as the agent was given it (comma separated when several),
for a module that must know where the server really is, like the firewall's, which never blocks it.

A server source of an organization other than the main one gets `UNIDASH_OUTBOUND=restricted`, unless a server admin
ticked *May reach internal addresses* for it: the organization's admin chose where it connects, so it must not reach
the server itself (its own addresses, loopback) or link-local addresses, where clouds answer with their metadata
and credentials (`169.254.169.254`, `fd00:ec2::254`). A module that connects to addresses from its settings must
honour it: check every address it connects to after resolving the name (and after redirects), not the name. The
built-in `unidash probe`, `unidash load` and `unidash sql` do (see [docs/security.md](security.md#outbound-requests)).

## module.json

```json
{
  "api": 1,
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
  "tables": { "disks": { "from": "disks", "columns": { "name": "text", "used": "int" } } },
  "history": { "key": ["disks/name"] }
}
```

| Field | |
|---|---|
| `api` | the format of `module.json`: `1` is this one. Without it, a module is read as before formats had numbers (`check` says to add it); one written for a newer format than this UniDash reads is refused, saying it needs a newer UniDash |
| `name`, `version`, `description` | shown when installing and in the widget list (two modules of the same name show their folder and version in *Add source*) |
| `capabilities` | what it does, shown before installing (below) |
| `requires` | programs it needs on the PATH; missing ones block it, saying which |
| `depends` | modules it needs on the same machine |
| `runs` | `["server"]` or `["agent"]` to run in one place only; without it, both |
| `interval` | seconds between runs, for scripts that exit |
| `keep` | how many recent messages a widget gets when it opens: 1 for a status, hundreds for logs |
| `size`, `min`, `scale` | its widget's size and minimum in grid units, and how it scales (see [Sizes and scaling](#sizes-and-scaling)) |
| `widgets` | several widgets instead of one (see [Several widgets](#several-widgets)) |
| `settings` | what users fill in (below) |
| `actions` | its buttons (below) |
| `table`, `tables` | what its history saves; a table `from` an array saves a row per element (see [History tables](#history-tables)) |
| `backfill` | `true`: its messages may carry past points, saved to history at their own times (see [Backfill](#backfill)) |
| `history` | `{"key": ["check"]}`: text columns whose values keep points of their own as history is averaged, `disks/name` for one table's (see [Keys](#history-tables)) |
| `records` | tables of rows that are edited rather than appended, like a network map's devices, each feed with its own (see [Records](#records)) |
| `forms` | dialogs that edit a row of one of its records tables, field by field, opened by its layouts' buttons (see [Forms](#forms)) |
| `options`, `choices` | what a card's *Edit* dialog sets, and what each viewer picks, read by its layout as `opt.<key>` (see [Options and choices](#options-and-choices)); also on each of `widgets` |
| `logs` | its messages are log lines, kept in the log store (see [Log modules](#log-modules)); not with `table` |
| `traces`, `profiles` | it may print spans and profiles, kept in the log store too (see [Trace and profile modules](#trace-and-profile-modules)); not with `table` |
| `push` | its server sources take pushes from devices: `"message"` or `"stdin"` (see [Pushes from devices](#pushes-from-devices)) |
| `layout` | what its widget shows, on dashboards and in [reports](reports.md) (see [Layouts](#layouts)); also on each of `widgets`. `report` is its old name, still read |
| `elements` | layout elements of its own, for its layouts: templates of built-in ones, and script elements its `elements.js` draws (see [Custom elements](#custom-elements)) |

`capabilities` says what the module does, from this list: `read` (only reports data), `network` (contacts other hosts), `power` (wakes, shuts down or restarts machines), `control` (changes the machine: services, files, settings), `shell` (runs any command or opens a terminal) and `remote-desktop` (sees the screen or sends input). People see them before installing. Without the field, a module counts as `read`, or `control` if it has actions. `requires` lists programs it needs on the PATH; if one is missing, the module is blocked and says which. `depends` lists modules it needs on the same machine (see [Installing](#installing-approving-and-publishing)).

`keep`: after a restart, the kept messages come back from the module's history table, so keys that aren't columns
are missing until the next message.

**Settings**: `key` (lowercase letters, digits and `_`), `label`, `hint`, `required`, and `secret` (never sent back
to the browser), `options` (a list to choose from; empty means the first), `role` (`server` or `agent`: only shown,
and only passed to the script, in that place), `lines` (a box for several lines), `independent` (for a secret:
see below) and `moved` (a list that moved into a [records](#records) table: see *Moving a setting into records*).

A secret left blank when the source is saved keeps its saved value, but only while the other settings stay as they
were: one may be where the secret goes (a URL next to a token), and whoever may edit the source could otherwise send
the saved token to an address of their own. When another setting changes, the secret must be given again. Mark a
secret `"independent": true` when it never goes where the other settings say, to keep it then too.

**Actions**: `name`, `label`, `confirm` (asks first), `hidden` (no button; for other modules to call through the
API) and `returns: "json"` (its output is data for the widget, checked to be JSON, not a message to show: all of
standard output, up to 2 MB, with standard error kept apart for errors; printing `{"error": "…"}` and exiting non-zero
makes that text the error). `cache` (seconds, up to 3600) is for data actions that only read, like a data source's
`query`: an answer is reused that long for the same arguments, so a dashboard on many screens asks once per refresh,
and pressing it isn't written to the audit log, since panels run it on every refresh. Users can be allowed or denied each action one by one under *Server settings → Users*. Visitors of a public dashboard with its buttons on press only actions that aren't `hidden`, and without arguments ([Dashboards](dashboards.md#sharing)): a button that needs `ARG_…` to do its job works for logged-in users only.

**Terminals**: an action with `"terminal": true` opens an interactive terminal in the browser instead of running to
an end: its button opens a dialog with a terminal in it, where `run <action>` runs on a pseudo-terminal, on the server
or on the agent the feed is on, its `ARG_*` and `SETTING_*` as usual, `TERM=xterm-256color`, the browser's size (and
its changes, as `SIGWINCH`), what the user types as its input, and what it prints drawn as a terminal draws it (colors,
cursor movement, full-screen programs like `top` and `vi`). It ends when the program exits, the dialog closes, or the
browser goes away (an agent's ends 45 seconds after it last heard from the server). A terminal action needs the
`shell` capability and can't have `returns`; it can't be pressed as an ordinary action (from the API, a schedule or
another module), and works on Linux servers and agents only for now. Only logged-in users may open one, when they're
allowed the action, as for its button, and 8 at once each; a public dashboard's visitors and API tokens without a user
can't. Opening and closing it go into the audit log, with who, where, its arguments and how long it was open; what's
typed and shown isn't kept anywhere. Its program runs as the user UniDash or the agent runs as, so treat a terminal
action as giving a shell there (the `docker` module's opens one inside a container). In a `widget.js`,
`ui.terminalDialog(feed, action, args, title)` opens one, and `ui.terminal(feed, action, args, { onexit })` gives the
element to place yourself, with `close()`.

## Widgets

`widget.js` exports a [custom element](https://developer.mozilla.org/docs/Web/API/Web_components/Using_custom_elements)
class. UniDash defines it as a tag (`w-<module>`) and puts one in each card that shows the module. Without a
`widget.js`, the card draws the module's [layout](#layouts), or, without one, shows the latest message as a table. A
module with both uses `widget.js` on dashboards and its layout in reports; `ui.layout(spec, this)` draws a layout inside
a widget (see [Layouts](#layouts)).

### What a widget gets

UniDash sets these before the element is added to the page, so they're ready in `connectedCallback`:

| Property | |
|---|---|
| `this.feed` | the feed it shows: `server/weather`, `desk/system`, or `*/logs` for all machines (a feed made of [variables](dashboards.md#time-range-and-variables), like `$host/system`, comes with their values: `desk/system`) |
| `this.kind` | which of the module's widgets it is (see [Several widgets](#several-widgets)) |
| `this.manifest` | the module's `module.json`, with only the actions this viewer may press |
| `this.canControl` | whether the viewer may press buttons at all |
| `this.dashboard` | the dashboard's slug, for `ui.annotations(from, to, { dashboard: this.dashboard })` |
| `this.size` | its size: `{ w, h }` in grid units and `{ width, height }` in pixels (0 until it's laid out) |
| `this.act(name, args)` | presses one of the module's buttons (args, if any, arrive as `ARG_<KEY>`); asks first if the action has `confirm`. An action declared `"returns": "json"` gives its output back as data (a promise of it), with no notice: `const r = await this.act('query', { q, from, to })` |
| `this.refresh()` | asks for a fresh reading (runs a script that exits again, now) |
| `this.range` | the dashboard's time range: `{ from, to }` in milliseconds. For a range like *Last 6 hours* it moves on every minute |
| `this.vars` | the dashboard's variables: `{ host: 'desk' }`, an array for a variable with several values picked |
| `this.options` | the card's own options (`{}` if none), set in its *Edit* dialog with your [editor](#options) |
| `this.records` | the feed's [records](#records), to read and write as the viewer may: `list(table, { where })`, `put(table, key, cols)`, `remove(table, key)`, `batch(table, { upsert, delete })`, `canWrite(table)` and `onChange(table, fn)` (see [Records](#records)); not on `*/` feeds |

And calls these, if the class has them:

| Method | |
|---|---|
| `push(data, feed)` | a message arrived. When it opens, it gets the last `keep` messages first. `feed` says which machine for `*/` feeds |
| `resize(size)` | its card changed size, or was laid out for the first time; `size` is the same as `this.size` |
| `range(r)` | the time range changed: the viewer picked another, or a minute passed. `r` is the new `this.range` |
| `vars(v)` | a variable changed that its feed doesn't use (when its feed changes, the card starts again with a new widget) |
| `options(o)` | its options were changed in the *Edit* dialog |

`range`, `vars` and `options` are both: UniDash sets the property on the element, then calls the class's method of
the same name. The property hides the method on the element itself, so the method is only for UniDash to call.

A card shows *Offline* and dims the widget when its feed is offline, and shows the script's error under it when it
fails, so widgets don't need to.

```js
import * as ui from '/static/ui.js';

export default class extends HTMLElement {
  connectedCallback() {
    if (this.cpu) return; // it can be moved, and so connected again
    this.cpu = ui.bar(null, { label: 'CPU', warn: 70, bad: 90 });
    this.state = ui.indicator(null, { label: 'Unknown' });
    this.append(ui.col(this.state, this.cpu, ui.actions(this))); // a button per action the viewer may press
  }
  push(data) {
    this.cpu.set(data.cpu);
    this.state.set(data.online, data.online ? 'Online' : 'Offline');
  }
}
```

### Options

Each card can keep options for its widget, a JSON object of up to 16 KB: what to show, units, colors. They're saved
with the dashboard and travel with its export. Options declared in `module.json` get a form of their own in the
*Edit* dialog, with no JavaScript (see [Options and choices](#options-and-choices)). Or give the class a `static editor(options)` that returns an element
whose `value` is the new options; the card's *Edit* dialog shows it under the data, widget and title, and **Apply**
saves `value` and calls `options(o)`. For [several widgets](#several-widgets), each class has its own editor.

```js
export default class extends HTMLElement {
  static editor(o) {
    const unit = ui.select([['c', '°C'], ['f', '°F']], o.unit || 'c');
    return Object.defineProperty(ui.field('Unit', unit), 'value', { get: () => ({ ...o, unit: unit.value }) });
  }
  connectedCallback() { this.draw(); }
  options() { this.draw(); } // this.options is the new object
  range(r) { this.load(r.from, r.to); } // reload history for the dashboard's time range
}
```

**Styling**: build widgets from the [standard UI elements](#standard-ui-elements) and they follow the dashboard's
theme. For your own CSS, `addStyle(css)` from `/static/app.js` adds a stylesheet once; scope it with the widget's tag
(`w-load .big { … }`) and use the theme's variables (`var(--accent)`, `var(--muted)`; see [Themes](themes.md))
instead of fixed colors, so it works in light and dark themes. A widget is a block unless its CSS says otherwise.


Dashboards can also show built-in query panels (`"feed": "query"`): a `<w-panel>` from `/static/panel.js`, drawn from a LogQL query with these same elements, so it needs no module. It uses the same contract as any widget: `this.options`, `this.range` and `this.vars`, with `options(o)`, `range(r)` and `vars(v)` called when they change, and a static `editor(options)`. The other built-in widgets are kinds of the same feed: `"kind": "text"` is a query panel made with `{"viz": "text", "text": "…"}`, `"kind": "dashboards"` is a `<w-dashlist>`, the dashboard list, with options `{"tag": "home", "starred": true}`, and `"kind": "oncall"` is a `<w-oncall>` from `/static/oncall.js`, who's on call ([on-call](oncall.md)), with options `{"schedule": "platform"}`.

### Data sources

A server source becomes a choice in the query panel's *Source* when its module has a hidden action named `query` that
`returns: "json"`, best with `cache` too:

```json
"actions": [{ "name": "query", "label": "Query", "hidden": true, "returns": "json", "cache": 10 }]
```

The panel presses it with these arguments (as `ARG_Q`, `ARG_FROM`, `ARG_TO` and `ARG_STEP`):

| Argument | |
|---|---|
| `q` | the query, in the source's own language, with its line breaks, the dashboard's `$variables` filled in |
| `from`, `to` | Unix seconds, rounded to whole steps |
| `step` | seconds between points |

It prints what UniDash's own `/api/query` gives, times in nanoseconds: `{"kind": "series", "series": [{"labels": {…},
"points": [{"t": …, "v": …}]}]}`, `{"kind": "lines", "lines": [{"ts", "line", "labels"}]}`, or
`{"kind": "table", "columns": ["name", …], "rows": [["x", …]]}` for rows with no time; or `{"error": "…"}` and a
non-zero exit. Who may press `query` (*Server settings → Users*) is who may query that source. The prometheus, sql,
influxdb and jsonapi modules in UniDash-Modules are examples. `unidash sql` is the sql module's engine built into
UniDash: PostgreSQL through pgx, SQLite read-only, and MySQL/MariaDB through their protocol (`src/mysqlproto.go`). The
prometheus, influxdb, jsonapi and sql modules keep their queries as records edited with forms, and their polled values
in a history table keyed by query name (and series), so each query charts on its own.

### Several widgets

A module can offer several widgets for the same data, like the system module's overview and CPU chart. List them in
`module.json`:

```json
"size": [4, 3],
"widgets": [
  { "name": "overview", "label": "Overview", "description": "CPU, memory, disk and temperatures", "min": [3, 3], "scale": "zoom" },
  { "name": "history", "label": "CPU and memory", "description": "A live chart that fills its card", "size": [6, 3], "min": [3, 2] }
]
```

and export a class for each from `widget.js`, under its name:

```js
export default class extends HTMLElement { … }  // overview: it has no class of its own, so it uses this one
export class history extends HTMLElement { … }
```

- `name`: lowercase letters, digits and `_`, starting with a letter. It's the export's name. Up to 20 widgets.
- `label` and `description` show in *Add widget*, where each widget is a tile of its own, and in a card's *Edit*
  dialog, which can switch the card to another widget of the same module.
- `size`, `min` and `scale` default to the module's own, and so do `options` and `choices`.
- A widget without an export of its own uses the `default` class, which can tell them apart by `this.kind`. So one
  class can draw several widgets, and a module that adds a `widgets` list keeps working with its old class.
- Cards that don't name a widget (made before the module had several) show the first one, so list your original
  widget first.
- Tags are `w-<module>` for the default class and `w-<module>_<name>` for the others, like `w-system_history`. Use
  them to scope CSS.

## Sizes and scaling

A dashboard is a grid of columns (12 by default) and rows (80 pixels by default). Widget sizes are in those units:
`[3, 2]` is 3 columns wide and 2 rows tall.

- `size` is the size a widget starts at when it's added: up to 12 columns and 50 rows.
- `min` is the smallest it can be resized to. On a grid with fewer columns than its minimum, it can still be as
  narrow as the grid. Without it, the minimum is 1 × 1. A card made smaller before its module raised its minimum
  keeps its size, but can't be made smaller still.

Cards can be resized to anything from the minimum up, so widgets should look right at every size. There are three
ways, and a widget can mix them.

**Zoom** (`"scale": "zoom"`): the whole widget grows and shrinks with its card, text and all, like a picture. It's
drawn at its normal size when its card is its `size` (on a 12-column grid with 80-pixel rows), and zoomed by how much
bigger or smaller the card is, in whichever direction is tighter, from half to three times. Good for widgets with a
fixed layout, like a status, a gauge or a clock. Zoom is off on phones, where cards are always full width.

**Fill**: charts and graphs made with `height: 'fill'` take the height their card leaves free, and follow it as the
card is resized. The rest of the widget keeps its height. Several filling elements in one widget share the space,
and none gets less than 60 pixels. It works with `chart`, `worldMap`, `sankey`, `treemap`, `network`, `chart3d`, `stateTimeline`, `statusHistory`, `histogram`,
`waterfall`, `flame` and `logs`. Outside a widget, `'fill'` is the element's usual height.

```js
this.chart = ui.chart([], { x: 't', series: ['cpu', 'mem'], unit: '%', height: 'fill' });
```

**Your own layout**: each card's body is a CSS size container named `widget`, so a widget's CSS can change with the
space it has, and size things in container units (`cqw`, `cqh` and `cqmin`: percent of the card's width, height, or
the smaller of the two):

```css
w-load .value { font-size: clamp(20px, 18cqmin, 72px); }
@container widget (max-width: 260px) { w-load .details { display: none; } }
```

Or in JavaScript, with `this.size` and `resize(size)`:

```js
resize({ w, h }) {
  this.details.hidden = w < 4; // no details on narrow cards
}
```

On phones the cards stack in one column and grow with their content, so only the width is known there: container
queries on the width work, and `cqh` follows the screen.

## Standard UI elements

Every function in `/static/ui.js` returns a plain element that follows the dashboard's style, so all widgets look and work alike. Open `/static/ui.html` on your server to see them all, in every preset, with live data. Outputs have `set()` to update them in place as data arrives; inputs call back with the new value, and have `set()` and `value` too (`set()` doesn't call back). Colors come in tones: `accent`, `good`, `warn`, `bad`, `neutral` and `off`. `warn` and `bad` are levels: past them, a value takes that tone (higher is worse, unless `bad` is below `warn`, like a battery).

| | |
|---|---|
| Inputs | `button(text, onclick, { kind, icon, small, confirm })` (kind `primary`, `danger`, `soft`, `ghost`; busy while a returned promise runs) · `actions(widget)` (buttons for the module's actions, when the viewer may use them) · `toggle(text, on, cb)` · `checkbox(text, on, cb)` · `toggleButton(text, pressed, cb, { icon, on, round })` (stays pressed, like Mute; `on: { text, icon }` shows while pressed) · `radios(options, value, cb)` · `segmented(options, value, cb)` · `choice(options, value, cb, { round })` (separate buttons with icons, one pressed) · `select(options, value, cb)` · `input(value, cb, { type, unit, suggestions, live })` · `textarea(value, cb, { rows, mono, live })` · `slider(value, cb, { min, max, step, unit })` · `stepper(value, cb, { min, max, step, unit })` · `knob(value, cb, { min, max, step, unit, look })` (look `arc` or `dial`; steppers and knobs also turn with the mouse wheel, one step a notch) · `pad({ x, y }, cb, { x, y })` (a 2D area split in four, each axis with its own range, like `x: { min: -100, max: 100 }`; `curve: true` takes a list of points, like a fan curve) · `colorPicker('#rrggbb', cb, { swatches, inline })` · `upload(files => …, { accept, multiple, compact })` · `download(text, data, { filename })` |
| Pickers | `wheel(options, value, cb)` (like a phone's: swipe, drag, or one option a notch of the mouse wheel) · `timePicker('07:30', cb, { format, step })` (format `h:m`, `h:m:s` or `h`) · `datePicker('2026-11-12', cb)` · `weekPicker('2026-W46', cb)` (ISO weeks, Monday to Sunday) · `monthPicker('2026-11', cb)` · `yearPicker('2026', cb)` · `calendar(day, cb, { marks })` (laid out like a phone's date picker: the date picked on top, the month and the year with ‹ › and a list each, the days, and Today; `marks` puts dots under days) · `weekdays(['mon', 'fri'], cb, { format, multiple })` (format `narrow` M T W, `short` Mon Tue Wed, `long` Monday…) · `monthDays([1, 15, 'last'], cb)` (days of the month) |
| Menus and help | `menu(text, items)` (items `{ label, icon, onclick, checked, danger, disabled, items }`, `items` being a submenu, or `'-'`; no text makes a ⋯ button) · `splitButton(text, onclick, items)` · `tip(text)` (a ? button with an explanation, to put by a label: `field(['Every', tip('…')], control)`) · `tooltip(element, text)` (shown on hover and keyboard focus) |
| Outputs | `bar(value, { label, max, unit, detail, warn, bad })` (`null` shows it busy) · `stackedBar(parts, { size, vertical, share })` (thick with `size`, standing up with `vertical`, shares in the legend) · `gauge(value, { label, max, unit, warn, bad, zones })` (a thin ring shows the levels: fine, high, critical) · `indicator(state, { shape, icon, label, pulse })` (shape `dot`, `square`, `ring`, `led`, `bar` or `icon`; state a tone, or `true`/`false`) · `badge(text, tone, { icon })` · `stat(value, { label, unit, sub, trend })` · `sparkline(values)` (and `.push(v)`) · `columns(values, { labels })` · `chart(rows, options)` (below; `annotations` marks events on time charts, `ui.annotations(from, to)` loads them) · `keyValue(object)` · `table(columns, rows, { sort, striped })` (column `type: 'check'` shows ✓ Yes and ✕ No badges, only ✓ and ✕ when the table is narrow; `type: 'badge'` a badge, `href(row)` a link; a table that still doesn't fit scrolls sideways) · `list(items)` (rows of `{ label, sub, icon, tone, value, onclick }`) · `output(text)` (read-only text with copy and open-larger buttons; `.push(line)` adds a line) · `steps(names, current, { failed, running })` (how far a process has got; `set(i)` moves it on one step after another, and `running` turns a ring around the current step) · `image(url, { caption, ratio, refresh })` (a click opens it over the page, to zoom and move around) · `carousel(elements, { auto })` (goes round, after the last comes the first) · `browser(url)` (a web page inside the widget; many public sites refuse it, devices on your network usually don't) · `spinner(label, { kind, size })` (kind `ring`, `dots`, `scan` (a dot going back and forth along a row), `spokes`) · `empty(text)` |
| Panels | `stateTimeline(rows, { states, start, end, detail })` (states over time as colored bands, a row each: rows `{ label, points: [{ t, state }], end }`, each state lasting until the next point; `states: { online: 'good' }` gives tones or CSS colors, others take chart colors; hover shows the state, start, end and how long, and a legend lists them, or `legend: [[tone, text], …]` instead) · `statusHistory(rows, { buckets, warn, bad, colors, states })` (a grid of cells, rows by time, like uptime by day: rows `{ label, values }`, `buckets` the columns' times; numbers colored by `warn` and `bad` or a `colors` ramp, other values as states, `null` no data; `legend` as in `stateTimeline`) · `histogram(values, { buckets, min, max, marks, unit })` (values, or `{ value, weight }`, in bars of round widths, or `buckets` of them; `marks: [50, 95, 99]` draws those percentiles; bars past `warn` and `bad` take those tones) · `markdown(text, { links })` (headings, lists, code, tables, quotes and links; HTML stays text, only http, https and relative links work, `links: false` shows them as text) · `alertList(alerts, { group, empty })` (alerts `{ name, state, since, labels, value, severity }`, firing first, with how long and labels as chips; `group: 'host'` puts them under a heading per host) · `dashboardList(list, { search, starred })` (dashboards `{ slug, name, tags, starred }` linked to `/d/<slug>`, with search and tag chips, starred first; `onstar(d)` adds a star button to each, for you to save and `set()` again) |
| Maps and graphs | `worldMap(data, { links, flow, view, zoom, highlight, detail })` (countries lit up by value, or points at `{ lat, lon }`, with animated links between countries or points; zoom with the wheel, pinch or `zoomTo('europe' \| 'IT' \| [lon0, lat0, lon1, lat1])`, or keep it static; hover shows the value and its share of the total; [options below](#world-maps)) · `sankey(links, { nodes, columns })` (flows from sources to targets) · `treemap(items, { color, other })` (parts of a whole, nested in groups, or colored by value; click a group to open it) · `network({ nodes, links }, { layout, group, onclick, onmove })` (machines or services and the links between them, with stats and flowing dots; `layout: 'tree'` hangs a network top down from its ISP, router or busiest node; a node with many leaves shows them as one, "24 hosts", opened with a click; names and stats show as there's room, zoom in for more; search by name or IP, ⌂ fits it back; `lines` picks how links run, `'straight'`, `'curved'`, `'s'`, `'elbow'` or `'rounded'` (or by kind, `{ wifi: 'curved', link: 'elbow' }`); links of `kind` `cable` straight, `wifi` curved, `vpn` dashed, `virtual` dotted, fainter with `guess: true`, each kind's curve, dashes and dots set by the theme; quick with thousands of nodes; [as a layout element](#network-maps)) · `chart3d(data, { type })` (3D `bars`, `surface` or `scatter`; drag to turn) · `logs(lines, { numbers, wrap, filters, mark })` (a log viewer: colors by level, filters, search, follow, download, and a larger live view; `filters: false` leaves out the level buttons and the search, for lines filtered already; `mark` marks a text in them) |
| Traces and profiles | `waterfall(spans, { onSelect })` (a trace's spans as a tree on a time axis: a row each under its parent, bars colored by service with a legend, errors marked, events as marks on the bars, the durations and a time ruler; spans as `/api/spans/trace/<id>` gives them, `{ span_id, parent_id, start, dur, name, resource: { 'service.name' }, status, … }` with times in nanoseconds; ▸ or ← → fold, + unfolds all under a span and − folds it, a click or Enter calls `onSelect(span)`; only the rows in sight are drawn, so thousands of spans stay quick) · `flame(tree, { base, icicle, unit })` (a flame graph from `/api/profiles/merge`'s JSON, or `/diff`'s, or nested `{ name, self, total, children }`; click to zoom, a search box, hover for self, total and share; `base` (another tree) or a diff tree colors by change, red grew and green shrank; `icicle: true` hangs it from the top; `find(text)` searches and `functions()` lists self and total by function; drawn on a canvas) · `duration(ns)` (nanoseconds as `1.25 ms`) · `spanColor(service)` (the color a service's spans have on the page) |
| Messages | `toast(text, { tone, action })` (a few seconds at the bottom of the page, above everything) · `alert(text, { tone, title, actions, onclose })` (a box at the top of a widget or page) |
| Text and layout | `label(text, icon)` · `text(text, { size, tone, muted, mono })` · `field(label, control, hint)` · `tabs([{ label, icon, content }])` (one page at a time; anything outside the tabs stays on every page) · `col(...)` · `row(...)` · `spread(...)` (to both ends) · `grid(n, ...)` · `divider()` · `icon(name, size)` (names in `ICONS`: general ones, and devices like `router`, `switch`, `firewall`, `nas` or `smartphone`; most devices also have a `-net` variant drawn as network diagrams do, like `router-net`; the gallery shows them all) · `format(value, { unit, digits })` · `level(value, { warn, bad })` · `h(tag, attrs, ...children)` |

Each picker is a field that opens a grid, with `wheel: true` it opens wheels instead, and `inline: true` shows the grid or wheels themselves. Date, week, month and year pickers pick a period with `range: true`: the value is then `{ from, to }`, picked by clicking where it starts and where it ends (or on From and To wheels). `min` and `max` limit them; `header: false` and `today: false` leave out the top and the Today button. Saturdays and Sundays show in the weekend color (`--weekend`) in every calendar and in `weekdays`.

Options are values, `[value, text]` pairs or `{ value, label, icon }`. Widgets that build their own HTML still match: plain buttons, inputs, selects, checkboxes and radio buttons are styled already, and the colors are CSS variables (`--text`, `--muted`, `--accent`, `--good`, `--warn`, `--bad`, `--line`, `--control`, `--field`, and `--tone` under any `data-tone`). `h` and `addStyle` are also still exported from `/static/app.js`.

Text on the page can't be selected, except in text fields, output boxes, logs and code, so dragging and tapping never highlights labels; give your own element `user-select: text` to make its text selectable.

Menus, tips and pickers open in floating panels that show above everything, so a card's edge never cuts them off. Panels, dialogs and alerts fade in and out; `leave(element)` takes your own element away the same way.

### Charts

`chart(data, options)` draws a `line`, `area`, `bar`, `hbar` (sideways bars), `scatter`, `pie`, `donut`, `radar` or `heatmap` chart. `data` is a list of numbers, or of rows with an x value and one value per series; `set(data)` redraws it and `push(row)` adds a row.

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
| `gradient` | `true` fades areas and bars from their color to see-through towards the axis, and gives lines a faded fill under them; with `color: 'value'` the colors also blend into each other instead of changing at an edge. Also on a series |
| `annotations` | events on time charts (a `Date` x): `[{ t, end, text, tone }]` (t and end in ms or Dates), each a thin line, or a shaded band to `end`, behind the data, in its tone (default `neutral`), with a marker on top that shows the text on hover or keyboard focus; `setAnnotations(list)` replaces them. `ui.annotations(from, to, { tags, dashboard, feed })` returns a promise of the annotations the viewer may see: `chart.setAnnotations(await ui.annotations(from, to, { dashboard: slug }))` |
| `sync` | a name: charts sharing it show the same moment when one is pointed at, like panels of one dashboard |
| `values` | each value `over` the bar or point, `inside` the bar near its end, or `under` the chart; `true` on pies and heatmaps. Values that don't fit drop their unit, then are left to the hover readout |
| `grid` | gridlines at round values that follow the data's range and the chart's height (on by default) |
| `hover` | a crosshair (lines) or a highlight (bars, slices, cells) with every series' value under the pointer, or with the arrow keys once the chart is focused (on by default) |
| `detail` | a button that opens a larger view with a table of the data; a function returns other data for it, or a promise of it |
| `legend` | shown for two or more series or slices; clicking a key hides or shows its series. `'table'` lists the series with stats (`stats: ['mean', 'max', 'min']`, also `'last'` and `'sum'`); `'share'` shows each one's share of the total in big figures |
| others | `min`, `max`, `unit`, `digits`, `warn` and `bad` (bars past them take those tones), `height` (pixels, default 160, or `'fill'`), `label` (for screen readers and the larger view), `xFormat(x)`, `keep` (rows kept, default 1000) |

A chart has one value axis, plus one on the right for series with `axis: 'right'`; for more units, use separate charts with the same `sync`. One series is drawn in the accent color; several take eight chart colors in a fixed order chosen to stay distinguishable with color blindness.

### World maps

`worldMap(data, options)` lights up countries by value (`{ IT: 120 }`), or glows at points (`[{ lat, lon, value, label, set }]`, or `at: 'IT'`; a `set` per point colors it by the `sets` option, `{ Servers: 'good' }`, else the chart colors, with a legend button per set that hides or shows it), with arcs between places in `links: [{ from, to, value, label }]`. Colors are any CSS color or a tone (`accent`, `good`, `warn`, `bad`, `neutral`); anything left out follows the theme.

```js
ui.worldMap(cities, { view: { lat: 42, lon: 12.5, zoom: 7 }, zoom: false, pointColor: 'good', glow: 0.5 })
ui.worldMap(traffic, { links, flow: 'comet', linkColor: '#22d3ee', flowColor: '#fff', highlight: 'europe' })
```

| Option | |
|---|---|
| `links` | arcs `[{ from, to, value, color, label }]` from a country code or `[lat, lon]` to another, thicker and stronger by value |
| `linkColor` | the links' color (default the second chart color, `--s2`); a link's own `color` wins |
| `flow` | what runs along the links from → to: `'dashes'` (default), `'comet'` (a streak with a fading tail), `'pulse'` (a dot) or `'none'`; `flowColor` its color (default a lighter link color) and `flowSpeed` how fast (1 normal, 2 twice as fast). Still when the system asks for less motion |
| `pointColor` | the points' color (default `tone`, or the accent); a point's own `color` wins |
| `glow` | how strong the points' glow is, from 0 (only the dots) to 1 (default); a point's own `glow` wins |
| `view` | where it starts, and where ⌂ goes back to: a continent (`europe`, `asia`, `africa`, `north-america`, `south-america`, `oceania`), a country code, a box `[lon0, lat0, lon1, lat1]`, or `{ lat, lon, zoom }` (zoom 1 shows the whole world, up to 64). `zoomTo(target)` flies to one later |
| `zoom` | `false` makes it static: no zooming or dragging and no buttons, while hovering still shows values (`zoomTo` still works) |
| `highlight` | a continent or a country code, or a list of them: everything else is grayed out in the theme's `--land-dim`, data or not, and the map starts there unless `view` says otherwise. On the simplified map a country lights up its continent |
| `scale`, `colors`, `tone` | the color scale: `{ min, max }` (default 0 to the highest value), `[low, high]` colors, or `tone` for its high end |
| `field` | a grid of weather values, drawn as fields (below) |
| `layer` | the grid's key shown in colors: `temp`, `precip`, `clouds`, `pressure`, `wind`, `wave`, or any other (the accent, faint to full) |
| `particles` | `false` leaves out the moving wind |
| others | `detail` (a larger view), `legend` (`false`, or names: `{ points: 'Cities', links: 'Traffic' }`), `onclick(item)`, `unit`, `digits`, `height`, `label`, `shapes`, `note`, `antarctica` |

**Weather fields**: `field` is a grid of values over a region or the whole world, like the weather module's map:

```js
ui.worldMap({}, { layer: 'temp', field: {
  lat: [60, 57, 54], lon: [-5, 0, 5, 10], times: [1764500400, 1764504000],   // rows north to south, columns west to east; Unix seconds
  units: { temp: '°C', wind: 'km/h' }, place: { name: 'Home', lat: 55.7, lon: 4.2 },
  temp: [[/* 12 values, row by row */], [/* the next hour */]], wind: [[…], […]], windDir: [[…], […]],
} })
```

`layer` is drawn in smooth colors between the points, as meteorologists color it (temperature blue to red,
rain and snow see-through to purple, clouds in the theme's text color, pressure with isobars every 4 hPa), in any of
the units it knows (`°C`/`°F`, `mm`/`in`, `m/s`/`km/h`/`mph`/`kn`, `m`/`ft`), and the borders over them; the
see-through ones (rain and snow, clouds) go over the land instead. `wind` and `windDir` (where it comes from, in
degrees) move over it as particles in the theme's text color; on the `wave` layer, `wavePeriod` and `waveDir` do, at
sea only, and the land hides the colors. A list's `null` has no value (waves on land). The legend shows the layer's
colors over the values it has now (or says there are none, like waves inland), with a slider through `times`;
hovering shows the weather there. A region's map starts on its grid, and ⌂ goes back to it; the world's shows it all.
The particles stop while the map is off screen, and stay still as streaks when the system asks for less motion.
`set(data, { field, layer })` changes them. Reports draw the layer at the report's hour on the same map, as smooth as
on screen (an image in the PDF or PNG), with arrows where the wind blows (or the waves run).

### World map borders

`src/web/world.json` is `countries-110m.json` from the [world-atlas](https://github.com/topojson/world-atlas) package, made from [Natural Earth](https://www.naturalearthdata.com)'s public domain data. Replace it with any TopoJSON or GeoJSON of countries with ISO ids for more detail. Without it, `worldMap` falls back to a simplified hand-drawn world where regions are continents.

## Layouts

`module.json` says what a widget shows with `"layout"`: a list of elements, top to bottom in its card, named and set
like the [standard UI elements](#standard-ui-elements) (the same names and options, as JSON). The same layout draws
the widget on dashboards, live, with no JavaScript, and in [reports](reports.md), which UniDash draws itself without a
browser:

```json
"layout": [
  { "element": "bar", "label": "CPU", "value": "cpu", "detail": "{cpu|0}% · load {load.0}", "warn": 70, "bad": 90 },
  { "element": "bar", "label": "Memory", "value": "mem", "detail": "{memUsed|kb} / {memTotal|kb}" },
  { "element": "keyValue", "items": [["CPU", "{temps.cpu|0}°C"], ["GPU", "{temps.gpu|0}°C"]], "when": "temps" },
  { "element": "chart", "series": [{ "key": "cpu", "label": "CPU" }, { "key": "mem", "label": "Memory" }], "unit": "%", "min": 0, "max": 100 },
  { "element": "row", "items": [{ "element": "text", "text": "{host}", "muted": true }, { "element": "text", "text": "up {uptime|duration}", "muted": true }] }
]
```

With several widgets, each in `widgets` can have its own `"layout"`; one without uses the module's. A module without
any shows its latest message as a table, and a log module its kept lines. `"report"` is the old name of `"layout"`,
still read.

**Data** comes from the feed: on a dashboard as it arrives, for the dashboard's time range; in a report as the
report's dashboard has it, for the report's range.

- `"value"` is a path into the feed's latest message: `"cpu"`, `"temps.cpu"`, `"load.0"` (an array's first item). On a
  dashboard each message updates the values in place. `records:<table>/<key>.<column>` is one value of a
  [records](#records) row instead: `"records:intake/1-spans.rate"` is the `rate` of the `intake` row whose key is
  `1-spans` (a key with dots works too, unless a shorter part of it is another row's key).
- Text options (`text`, `label`, `detail`, `sub`, `unit`, `empty`, `title`, the values in `items` and a button's
  `args`, `confirm` and `feed`) fill in `{path}` from the latest message, with an optional format after `|`: a number of decimals
  (`{cpu|0}`), `bytes` or `kb` (a size in bytes or kibibytes, written as `1.5 GB`), `duration` (seconds, as `3d 4h`),
  `time` (Unix seconds or milliseconds, or ISO text, as a date and time: `Nov 16 09:00`), `day` (the same, as a
  weekday: `Mon`), `upper`, `series` (a series' labels as data sources name it: `name{host="desk"}`), `join` (a
  list's items, as `1.1.1.1, 8.8.8.8`; `—` when it's empty). A missing value
  is `—`. Numbers are written as in English (`1,234.5`), with one decimal below 100 unless they're whole; values
  without a format as JavaScript writes them (`1e+21`, `1.5e-7`), objects and lists as JSON with their keys in order.
- `chart`, `sparkline`, `statusHistory` and `histogram` read their keys from the feed's **history** over the range
  (the fields its `table` saves, like `cpu` or `temps.cpu`, as `/api/history` gives them in 300 points), or, without
  history, from the kept messages, at their `ts`, `time` or `t` (spread over the range when they have none);
  `stateTimeline` reads the kept messages, a state as long as it lasts. On a dashboard they follow its time range,
  and new messages join the history until it's loaded again (every minute for a range like *Last 6 hours*). Time
  charts show the dashboard's annotations, as query panels do; `"annotations": false` leaves them out.
- History split by a [key](#history-tables): a series (or a `sparkline`, `statusHistory` or `histogram`) with
  `"where": { "mount": "/home" }` draws one value's own history, and a series with `"each": "mount"` draws a series
  per value, labeled by `"label": "{mount}"` (the value, without one), in the values' order. The columns are those of
  the field's table: `mount` of `filesystems/used` is `filesystems/mount`, which must be one of `history.key`. A
  chart draws up to 32 series and says how many more it left out. These read the history only, not the kept
  messages.
- `"map"` turns a value into text and `"tones"` into a tone: `{ "true": "On", "false": "Off", "*": "Unknown" }`,
  a range of numbers as `"45-48"`, `*` for any other value (indicator, badge, stat, text, a table's column, a list
  item's `tones`).
- `"when": "path"` draws the element only when that value is there (not missing, `null`, empty text, an empty object
  or `false`; `0` and an empty list count as there). `"when": { "state": "up" }` draws it when the value is that one,
  `{ "state": ["up", "starting"] }` when it's one of those (a list's when it has one), `{ "down": { "not": 0 } }`
  when it's none of those, `{ "agent": null }` when it isn't there, and several paths must all match. On a dashboard
  elements come and go as it changes.
- Lists: `table` and `list` take `"rows": "containers"`, a path to an array of objects, or `"rows": "*"`: the kept
  messages, newest first (with `"unique": "labels"`, only the newest of each value there: each series); table
  columns are `{ "key", "label", "unit", "format", "type", "map" }` (`label` defaults to the key, `""` for no header; `format` as after `|` above; `type: "check"`,
  `"badge"`, or `"time"`, which is the `time` format), a list's
  `"item"` is `{ "label", "sub", "value", "tone" }` with `{key}` placeholders from each object. A table can instead
  take a path to an array for each column, `{ "label": "High", "value": "daily.max", "unit": "°" }`: row *i* has item
  *i* of each. On a dashboard, lists of kept messages grow as they come. `"rows": "records:elements"` lists the
  feed's rows of one of its module's [records](#records) tables; that path works wherever a list of rows does. A
  table without `columns` has a column for every key its rows have, in alphabetical order.
- `"where"` on a `table`, `list` or `alertList` keeps the rows whose paths have those values, as a `when` asks:
  `{ "state": ["down", "broken"], "group": "{opt.group}" }`, `{ "state": { "not": "up" } }`. An empty value, or an
  option without one, lets every row through, so a choice of `""` can mean *All*. `{ "port": { "ports": "{opt.ports}" } }`
  is a **port filter**: it keeps the rows whose value is one of those ports or in one of those ranges (`22`,
  `8000-8100`, `22, 80, 443, 8000-8100`), and lets every row through when it's empty; anything else lets none through. With `unique` it keeps the newest
  of each first, then those it lets through.
- A table column's `"link"` makes its cells links on a dashboard (reports show the text): a template like
  `"/explore?kind=traces&trace={trace_id}"`, each `{path}` from the row and each `{opt.key}` URL-encoded, or one
  `{path}` alone, a URL in the row as it is. Only paths on UniDash itself (`/…`) and `http`/`https` URLs become links; a cell whose link
  is anything else, or misses a value, is plain text. `http`/`https` links open in a new tab.
- On a `*/` feed, the kept messages are every machine's, each with its machine's name as `agent` (`server` for the
  server's), and `"rows": "*"` lists them by machine name, each machine's newest first: `"rows": "*", "unique":
  "agent"` is a row per machine, to compare places. Values and texts read the latest message of the first machine by
  name; `"when": "agent"` draws an element only on a `*/` card, `"when": { "agent": null }` only on one machine's.
- `logs` shows a log module's lines (`{ ts, line, level, labels }`), colored by level. `"source"` names the labels
  shown before each line, a label or a list (each one the line has; `"a|b"` the first of those it has), like
  `["agent", "identifier|unit"]`. `"where"` keeps the lines whose labels have those values (`{ "unit": "{opt.unit}" }`;
  an empty value or an option without one lets every line through), `"level"` the lowest level shown (`error`,
  `warn`, `info` or `debug`; a line of any other level counts as info), `"search"` the lines holding that text, in any
  case (marked in them), and `"limit"` the newest that many. `"style"` is `lines` (the default), `counts` (how many
  lines of each level came, as stacked bars over the range) or `both`. On a dashboard its lines and counts come from
  the log store, over the dashboard's range, as its filters pick them (`{feed="desk/logs", unit="nginx.service"} |~
  "(?i)timeout"`; a `*/` feed's `{module="logs", …}`), and new lines join as they come; reports and snapshots read the
  same from the log store, as their maker may, when they're taken; visitors of a public dashboard read the feed's kept
  lines. On a `*/` feed each line has its machine as its `agent` label (not the server's lines). Kept messages
  without a `line`, like a receiver's counts beside its lines, aren't lines.

**Elements**: `text`, `label`, `stat`, `bar`, `stackedBar` (`parts: [{ label, value, tone }]`, values as paths),
`gauge`, `indicator`, `badge`, `keyValue` (`items`: `[label, text]` pairs, in their order, or an object of them, in
alphabetical order; or `value`: a path to an object in the message, its keys in alphabetical order, its values with
`format` and `unit`), `table`, `list`,
`chart` (`series`, `type`, `stacked`, `unit`, `min`, `max`, `zones`, `warn`, `bad`, `curve`, `legend`; a series'
`where` and `each`, above, and `keys`, in [Options and choices](#options-and-choices); or `rows`, a path to an array
of rows like a forecast's, with `x` the key of each row's label and `xFormat` its format, and each series a key of
the rows; a series takes its `label`, `tone`, `unit` and `axis` (`right`), and on a dashboard its own `type`, like
`bar` under `line`s, in either kind), `sparkline`,
`columns` (`value` and `labels`: paths to arrays), `logs`, `markdown`, `stateTimeline` (`value` and `states`),
`statusHistory`, `histogram`, `worldMap` (`value`: a path to `{ "IT": 12 }`, to points `[{ lat, lon, value }]`, or
to a grid of the weather drawn as [fields](#world-maps), its `layer` in colors;
drawn simplified; or `rows`, a path to an array of rows, like a firewall's traffic by place: `where` filters them as
a table's, `value` names the key summed (default `value`), and each row is a point at its `lat` and `lon` labeled by
its `label`, or summed into squares of `area` degrees, or into countries by the code in the key `region` names;
`set` names a key whose value puts each point in a set, like `"set": "action"` for blocked and passed traffic: each
set has its own color (`"sets": { "blocked": "bad", "passed": "good" }`, else the chart colors in turn) and a button
in the legend that hides or shows it (reports draw the colors and their names);
`credit` and `creditLink` put a line in its corner saying where the places came from, like `"IP geolocation by
DB-IP"` and `"https://db-ip.com"`, which a map of [IP places](#ip-places) must show), `flame` (`value`: a path to a flame graph's JSON, as `/api/profiles/merge` gives it; with `rows`,
the path in a row instead: the first row its `where` lets through, like a records table's row of a service and profile
kind, `{ "rows": "records:flames", "where": { "service": "{opt.service}" }, "value": "tree" }`; `icicle: true` hangs it from the top, as reports draw it), `alertList` (`rows` of alerts, `{ name, state, since, value, severity, labels }`, `group` and `buttons`), `network` (below, in
[Network maps](#network-maps)), `divider`, `empty`, and `row`, `col` and `grid` (`n` columns) holding more in
`"items"`, and `tabs`, whose `items` are its pages, each one element (a `col` to hold several) named by its `label`,
one at a time on a dashboard and one after another in a report, each under its name:

```json
{ "element": "tabs", "items": [
  { "element": "table", "label": "Rules", "rows": "rules", "columns": [{ "key": "name", "label": "Rule" }] },
  { "element": "col", "label": "History ({count})", "items": [{ "element": "table", "rows": "history" }] }
] }
```

**Buttons and inputs** are drawn only on dashboards; reports leave them out, and tables their columns of buttons.

```json
{ "element": "row", "items": [
  { "element": "select", "arg": "mode", "options": ["fast", "quiet"], "value": "mode", "label": "Mode" },
  { "element": "input", "arg": "minutes", "type": "number", "value": "minutes" },
  { "element": "button", "label": "Apply to {host}", "action": "apply", "args": { "host": "{host}" }, "confirm": true, "tone": "bad" }
] }
```

- `button` presses one of the module's `actions` (`action`, by its name) with `args`, whose values may hold `{path}`
  like text options, as `ARG_<KEY>`. `confirm: true` asks first (or a text to ask; an action with `confirm` of its own
  asks once), `tone: "bad"` (or `kind: "danger"`) marks it dangerous, `tone: "accent"` (or `kind: "primary"`) the main
  one, `icon` and `small` as for `ui.button`. It shows only to viewers who may press that action, and never for a
  `hidden` one; pressing it is the same as the widget's other buttons, with the same permissions and audit log.
- `select` (`options`, as for `ui.select`) and `input` (`type`, `placeholder`, `unit`, `min`, `max`, `step`) each have
  an `arg`: their value goes with the buttons in the same `row`, `col` or `grid` (or anywhere in the layout, when
  they're at its top), under that name; a button's own `args` win. `"value"` is a path they start from and follow
  until the viewer changes them, like the current mode; `label` shows above them. They show only to viewers who may
  press buttons.
- A `button` with `form` or `remove` edits the module's records instead: it opens one of its [forms](#forms) on a
  row, or deletes a row, for viewers who may write that table.
- A `table` of objects can have a column of buttons, `{ "label": "", "buttons": [...] }`: each row's, read from the
  row, so `{path}` in their `label`, `args` and `confirm` and the paths in their `when` are the row's (`opt.<key>`
  is still the widget's options and choices). A button's `"feed"` presses its action on that feed instead of the
  widget's, only one of the widget's module (an agent's `<agent>/<module>`, a server source of the module; the
  dashboard leaves out any other, saying so on the browser's console, and the server refuses it), with the
  permissions and audit log of that feed. On a dashboard the rows follow the messages; a row's buttons are drawn
  again only when what they show changes, so one being pressed stays busy. `unidash module check` checks them as
  other buttons: their actions, their options, the row's paths, and that `feed` is a feed's id or `{path}`s making
  one. With `"menu": true` the column is a ⋯ menu of the row's buttons. An `alertList` takes `"buttons"` too, each
  alert's, and `"group"`: a label to put the alerts under a heading per value of (`rule` for their names). A module
  with a server source per PC and one listing them all, with an option of which buttons to show:

```json
{ "element": "table", "rows": "pcs", "columns": [
  { "key": "name", "label": "PC" },
  { "key": "state", "label": "State" },
  { "label": "", "buttons": [
    { "label": "Turn on", "action": "on", "feed": "{feed}", "small": true, "when": { "state": ["off", "unknown"] } },
    { "label": "Shut down", "action": "shutdown", "feed": "{feed}", "small": true, "tone": "bad", "confirm": "Shut down {name}?", "when": { "opt.buttons": "shutdown", "state": "on" } }
  ] }
] }
```

**In widget.js**: `ui.layout(spec, this)` draws a layout (a list of elements, or one) inside a widget, with the
widget's feed, manifest, permissions, range, options and choices. Pass it the widget's messages, range and options:

```js
connectedCallback() { this.view ||= this.appendChild(ui.layout(this.manifest.layout, this)); }
push(data, feed) { this.view.push(data, feed); }
range(r) { this.view.range(r); }
options(o) { this.view.options(o); }
```

`view.set({ msgs, history, records, from, to })` shows data of your own instead: messages oldest first, `history` as
`/api/history` answers, `records` as rows by table.

**One meaning, two renderers**: reports read layouts in Go (`src/report_module.go`), dashboards in JavaScript
(`src/web/layout-data.js`, drawn by `src/web/ui-layout.js`). The cases in `src/testdata/layouts` (a layout, a feed's
messages and history, the widget's options and choices with a card's values, and the elements they must make: names,
texts, values, tones, rows and series; and the options' values, their lists, the history keys and the records tables
read; a case's `records` are the feed's rows by table) run against
both, in `go test -run TestLayoutConformance ./src/` (which runs `node --test src/layout_conformance_test.mjs` too,
when node is installed). A change to what a layout means changes both renderers and adds a case there.

Where they still differ: times without a zone are the viewer's on a dashboard and the report's time zone in a report;
`upper` may change letters beyond A–Z differently; a value in two overlapping ranges of a `map` may take either; object
keys that are numbers (`{"10": …, "9": …}`) are in another order as text; impossible dates (`2026-02-31`) are read
as the next ones on a dashboard and not at all in a report; `search` lowers case as each language does beyond A–Z; a choice from
`*` sorts values beyond ASCII in another order.

**Sizes**: text, values, bars and gauges take the height they need; charts, tables, lists, logs, timelines,
histograms, maps, network maps and flame graphs share what's left of the card, unless `"height"` says how many pixels (at the
dashboard's scale). An element that doesn't fit is cut at the card's edge; a table or list says how many rows it left
out.

### Network maps

`network` draws nodes and the links between them, as `ui.network` does: devices, ports and links a scan found, or
services and their calls. Its nodes and links are rows, like a table's: a path to an array in the message
(`"nodes": "devices"`), or a module's records (`"nodes": "records:elements"`), each row read by templates. On a
dashboard it can be **edited** by hand, and it has **views**: the same graph laid out differently, like *Floor 1* and
*Rack*. Every option but `element` and `nodes` is optional:

```json
{
  "element": "network",
  "nodes": "records:elements", "links": "records:links", "positions": "records:views", "view": "{opt.view}",
  "node": { "id": "{id}", "label": "{name}", "sub": "{ip}", "icon": "{icon}", "kind": "{kind}", "tone": "{state}", "tones": { "down": "bad", "*": "" }, "hidden": "hidden" },
  "link": { "id": "{id}", "from": "{from}", "to": "{to}", "label": "{from_port}", "kind": "{kind}", "tone": "{tone}", "hidden": "hidden", "guess": "guess" },
  "nodeStats": "metrics.nodes",
  "nodeFields": [
    { "key": "rx", "label": "RX", "format": "bytes", "when": { "opt.fields": "rx" } },
    { "key": "loss", "label": "Loss", "unit": "%", "warn": 1, "bad": 5, "when": { "opt.fields": "loss" } }
  ],
  "linkStats": "metrics.links",
  "linkFields": [{ "key": "bps", "format": "bytes" }, { "key": "loss", "label": "Loss", "unit": "%", "warn": 1, "bad": 5 }],
  "flow": "bps",
  "layout": "tree", "group": 8, "edit": true, "label": "Office network", "height": 400
}
```

- `nodes`, `links`: paths to arrays of objects. `node` and `link` say what each row is, with `{path}` templates as a
  list's `item`; the values above are the defaults, but for `tone` (`{tone}`) and the link's `label` (none). A template
  that is one `{path}` alone takes the value as it is, so ids keep their digits (`12345`, not `12,345`). A row without
  an id, or whose link names an end that isn't there, is left out; of two rows with one id, the first counts.
- `node.kind`: `router`, `switch`, `ap`, `firewall`, `server`, `pc`, `laptop`, `printer`, `phone`, `iot`, `nas`,
  `camera`, `isp` or `unknown`. A node without an `icon` (one of [ui.js's icons](#standard-ui-elements)) gets its
  kind's; `isp` is a globe, an unknown kind a question mark. `link.kind`: `cable` (a straight line), `wifi` (a curve),
  `vpn` (dashed) or `virtual` (dotted); anything else is straight. The theme can change each kind's curve, dashes
  (and have them march along) and flowing dots. `tones` turns a node's or link's `tone` into a tone, as a list item's do.
- `hidden`: a path in the row; `true`, `1` or `"true"` there leaves the node (or link) out, and its links with it.
- `link.guess`: a path in the row too; `true`, `1` or `"true"` there draws the link fainter, as only likely (a
  medium guessed from a device's maker, say), and its readout says so. Themes set how faint (`--link-guess`), each
  kind's curve, dashes and dots, and a glow around the lines ([Themes](themes.md#the-variables)); a report draws them
  the same, but for the moving dots.
- `positions`, `view`: rows `{ id, view, element, x, y, hidden }` place the node whose id is `element` at `x`, `y`
  (0 to 1, left to right, top to bottom) in the view named `view`; `hidden: true` leaves it out of that view. `view`
  picks the view, usually a choice (`"{opt.view}"`); without one, or with an option that has no value yet, it's
  `Main`. Nodes without a place in the view are laid out automatically.
- `nodeStats`, `linkStats`: paths to arrays of rows by `id`, like `[{ "id": "router", "rx": 1200, "loss": 0.4 }]`
  (a link's id is its `id`, else `<from>|<to>`), usually metrics in the latest message while the nodes are records.
  `nodeFields` are the stat lines beside each node: a field's `key` is read from its row there, else from the node's
  own row; `format` as after `|` in texts, `unit`, `label`, and `warn` and `bad` give its value a tone (the node takes
  its worst, unless it has a tone of its own). A field with `when` shows only while it holds, so options or choices
  pick the fields (`"when": { "opt.fields": "loss" }`). `linkFields` are written on the link's line after its own
  label, with their labels, but those with `"tip": true` show only when the link is hovered, under its kind (a
  link's speed, say); `flow` is the key whose value sets how fast the dots flow along it.
- `layout`: `tree` (the default) hangs the graph top down from its ISP, else a firewall or router, else the node with
  the most links, whichever way links point; `flow` lays it out left to right along the links, for services and
  calls. `group`: a node with this many leaves (nodes linked to it alone) or more shows them as one node, "24 hosts",
  which a click opens; default 8 when there are more than 40 nodes, `0` never.
- `lines`: how links run, `straight`, `curved`, `s` (leaving and reaching nodes level, like a flow chart), `elbow`
  (right angles) or `rounded` (right angles, round corners); or by kind, `{ "wifi": "curved", "link": "elbow" }`
  (`link` for every other kind). Default the theme's (`--link-shape`), else
  curved Wi-Fi and straight the rest. Reports draw it too.
- On a dashboard, names, second lines and stats show as there's room for them: zoom in (the wheel, + and −) for more,
  ⌂ fits it back, the search button finds a node by name or IP (opening its group), and hovering or a tap shows a
  node's or link's readout. A viewer picks a view from the list over the graph when there are several, and picks the
  choice too when `view` is one. A report draws it still, as it starts on a dashboard: the view's places, the tree or
  flow layout for the rest, rings with their names and stats where there's room (no icons), lines curved and dashed by kind,
  guesses fainter, glowing as the theme says.
- `unidash module check` checks the paths into the message and the templates of what they hold; `records:` tables
  aren't in messages.

**Editing**: with `"edit": true`, a viewer who may write the records tables gets *Edit* over the graph (see
[Dashboards](dashboards.md#network-maps)). Writes go through the records, to the tables `nodes`, `links` and
`positions` name (`records:<table>`); a template that is one `{column}` (`"label": "{hostname}"`) is the column an
edit of it writes, else `name`, `kind`, `icon`, `ip` for nodes and `from`, `to`, `kind` for links, and the node's tied feed and the
link's ports by `node.feed` (default `{tied}`; records keep the name `feed` for their own) and `link.fromPort` and
`link.toPort` (default `{from_port}` and `{to_port}`).

| Action | What it writes |
|---|---|
| Move a node | `positions`: `put("<view>|<id>", { view, element: id, x, y, hidden: false })` |
| Add a node | `nodes`: `put(<new id>, { name, kind, icon, ip, tied, found: "manual", edited: [the columns given] })` |
| Edit a node | `nodes`: `put(id, { …its row, …the changed columns, edited: [its edited, and those] })` |
| Delete a node | found by a scan: `put(id, { …its row, hidden: true, edited: [… "hidden"] })`; added by hand: `remove` it, its links added by hand and its places, and show again the links it took over (those whose `edited` has `under:<id>`), a `batch` per table |
| Hide it in this view | `positions`: `put("<view>|<id>", { view, element: id, hidden: true })` |
| Show a hidden node | `put` it back with `hidden: false`, in `nodes` or in `positions` |
| Link two nodes | `links`: `put(<new id>, { from, to, from_port, to_port, kind, found: "manual", edited: […] })` (by the columns its templates name) |
| Edit a link, unlink | as editing and deleting a node (unlinking one added by hand also shows again the links it took over); changing a guessed link's kind also writes its `guess` column (`link.guess`, when it's one column) `false` |
| Confirm a guessed link | `links`: `put(id, { …its row, kind, guess: false, edited: [… "kind", "guess"] })` |
| Put devices behind it (a switch, access point, router or firewall) | `links`: one from it to each node picked (their old kind, still a guess if it was), and each one's links to this node's other neighbours unlinked, a scan's marked `under:<its id>`; unlinking the new link gives those back |
| Add a node between | `nodes`: a new node `{ name, kind, found: "manual", edited }`; `links`: one from the node clicked to it (`kind: "cable"`), one from it to each node picked (their old kind, still a guess if it was), and the old links unlinked, a scan's marked `under:<new id>` in their `edited`; a `batch` per table |
| New view | `positions`: a row for each node shown, where it is now, in one `batch` |
| Rename, delete a view | its rows moved to the new name, or removed, in one `batch` |

`edited` lists the columns a person changed, so the module's scans can leave them as they are: a scan that finds a
node again should only write the columns not in its `edited`, and leave a hidden one hidden. New ids start with `m-`.
Another viewer's edits, and a scan's, show as they're saved, without losing the zoom or an edit going on.

A network map widget: devices and links found by scans in records, its views a choice in the corner, and traffic
from the latest message:

```json
"choices": [
  { "key": "view", "label": "View", "show": "menu", "from": "records:views", "value": "view" },
  { "key": "fields", "label": "Show", "show": "menu", "multiple": true, "options": [["rx", "Traffic"], ["loss", "Loss"]], "default": ["rx", "loss"] }
],
"layout": [{
  "element": "network", "nodes": "records:elements", "links": "records:links", "positions": "records:views", "view": "{opt.view}",
  "nodeStats": "metrics.nodes", "linkStats": "metrics.links", "flow": "bps", "edit": true,
  "nodeFields": [
    { "key": "rx", "label": "RX", "format": "bytes", "when": { "opt.fields": "rx" } },
    { "key": "loss", "label": "Loss", "unit": "%", "warn": 1, "bad": 5, "when": { "opt.fields": "loss" } }
  ],
  "linkFields": [{ "key": "bps", "format": "bytes" }]
}]
```

### Options and choices

A widget can have **options**, set for each card in its *Edit* dialog and saved with the dashboard, and **choices**,
picked by each viewer and kept in their browser, never in the dashboard. Its layout reads both as `opt.<key>`, so a
setting can move from one to the other without touching the layout. Declare them in `module.json`, on each of
`widgets` (one without uses the module's `"options"` and `"choices"`):

```json
{ "key": "style", "label": "Style", "options": [["bars", "Bars"], ["gauges", "Gauges"]], "default": "bars" }
```

- `key`: lowercase letters, digits and `_`. `label` and `hint` show by it.
- What it is, one of: `"options"`, a list (values, or `[value, label]` pairs), with `"multiple": true` for several;
  `"type"`: `"number"`, `"text"` or `"bool"` (a switch); or `"from"`, a list from the feed's data (below).
- `default`: a value it can have (a list of them for `multiple`). Without it, a list starts at its first item, a
  multiple one at none, a number empty, text empty, a switch off.
- A choice also has `"show"`: `"bar"` (the default) draws it at the top of the widget, `"menu"` behind a small button
  in its corner, for tablets and small cards. In the bar, a choice of several is one button saying what's picked
  (`Values: CPU, Memory`), which opens its buttons, so a long list doesn't push the widget's content out of its card.
  On a phone or a card under 480 pixels wide, the bar's choices share rows, and a long picked value is cut short.
- **Lists from the data**: `"from": "filesystems"` is a path to an array in the latest message (or any path a layout
  reads, like `records:views`), each element an item:
  `"value": "mount"` is the path of its value in the element (without it, the element is the value), and
  `"text": "{mount} ({type})"` what it shows. `"from": "history:filesystems/mount"` lists the values a
  [history key](#history-tables) had over the dashboard's time range. Values from the data are text (an index `0` is
  `"0"`, which a path reads as well), and a saved value that's no longer in the list takes the default.
  `"from": "*"` lists the values of the kept messages (sorted), like `"value": "labels.unit"` for a log module's
  units. A list from the data can start with fixed items too: `"options": [["", "All units"]]` before it, with
  `"default": ""`. A choice from the data shows once the data has values of its own.

The *Edit* dialog shows a form of the options, its lists filled from the card's feed. A viewer's choices are kept per
card in their browser, also on public dashboards and wall screens, as they change only what that viewer sees. A
choice with the same key as an option starts from the card's option. Reports draw the card's options, and the
choices' defaults.

In a layout:

- In any text, path or key, `{opt.style}` is replaced by the value before it's read: `"text": "Style {opt.style}"`,
  `"value": "gpus.{opt.gpu}.busy"`, `"rows": "{opt.list}"`, a series' `"key": "{opt.metric}"` or `"where": { "mount":
  "{opt.disk}" }`. A list's values are joined by `, `; a format works as in texts (`{opt.limit|0}`); a missing one is
  `—`.
- As a path, `opt.<key>` is the value itself: `"when": "opt.details"` for a switch, `"value": "opt.limit"`, `"when":
  { "opt.style": ["gauges", "tiles"] }`.
- `"series": { "keys": "opt.metrics" }` (or such an object in the list of series) is a series of each key in that
  list, in its order, each labeled by `"labels": { "cpu": "CPU" }`, else by the option's list. Its other options
  (`unit`, `tone`, `where`…) go to each.
- `unidash module check` warns about an `opt.` that no option or choice declares.

A disk widget with a style set in the *Edit* dialog, a disk picked in the corner menu, and a chart of every disk:

```json
"tables": { "filesystems": { "from": "filesystems", "columns": { "mount": "text", "type": "text", "used": "int", "size": "int" } } },
"history": { "key": ["filesystems/mount"] },
"widgets": [{
  "name": "disks", "label": "Disks",
  "options": [{ "key": "style", "label": "Style", "options": [["list", "List"], ["table", "Table"]], "default": "list" }],
  "choices": [{ "key": "disk", "label": "Disk", "show": "menu", "from": "filesystems", "value": "mount", "text": "{mount} ({type})" }],
  "layout": [
    { "element": "list", "rows": "filesystems", "item": { "label": "{mount}", "value": "{used|bytes}" }, "when": { "opt.style": "list" } },
    { "element": "table", "rows": "filesystems", "columns": [{ "key": "mount" }, { "key": "used", "format": "bytes" }], "when": { "opt.style": "table" } },
    { "element": "chart", "series": [{ "key": "filesystems/used", "where": { "mount": "{opt.disk}" }, "label": "Used on {opt.disk}" }] },
    { "element": "chart", "series": [{ "key": "filesystems/used", "each": "mount", "label": "{mount}" }] }
  ]
}]
```

### Custom elements

A module can bring layout elements of its own in `"elements"`, and use them in its layouts like the built-in ones.
Their names have a dash (`stat-tile`, `load-ring`), which built-in names never will, and they're the module's own:
only its layouts (and its widgets') use them, so two modules can each have a `stat-tile`.

**Templates** are built-in elements (and other templates) with `{param.name}` where a use's values go:

```json
"elements": {
  "stat-tile": {
    "description": "A value as a big number over its sparkline",
    "params": { "label": null, "value": null, "sub": "" },
    "layout": [{ "element": "col", "items": [
      { "element": "stat", "label": "{param.label}", "value": "{param.value}", "unit": "%", "sub": "{param.sub}" },
      { "element": "sparkline", "value": "{param.value}" }
    ] }]
  }
},
"layout": [{ "element": "grid", "n": 2, "items": [
  { "element": "stat-tile", "label": "CPU", "value": "cpu", "sub": "load {load.0}" },
  { "element": "stat-tile", "label": "Memory", "value": "mem", "when": "mem" }
] }]
```

`params` names each parameter with its default; `null` means every use must give it. A use gives them as its keys,
beside `element` and `when` (which goes on what it becomes); a key that isn't one of its params is an error. A text
that's `{param.name}` alone takes the value as it is, a number or a list (`"warn": "{param.warn}"`); in other texts it
is written in, so `"{{param.value}|0}%"` becomes `"{cpu|0}%"`, read from the message as usual, and `{opt.…}` in a value
works as it does anywhere. A template of one element becomes that element, of several a `col` of them. Templates are
put in when the module loads, the same for dashboards, reports and `module check`; custom elements nest up to 8 deep,
never in themselves, and a layout's may make up to 1000 elements.

**Script elements** are drawn by the module's `elements.js` on dashboards. module.json declares each with
`"script": true`, its `params` (a use's values, as above) and a `fallback`: built-in elements or templates (with
`{param.…}`) that reports and previews draw instead, since they run no JavaScript. Without one, reports show a box
saying it's drawn on dashboards.

```json
"load-ring": {
  "script": true,
  "params": { "use": "{use}", "load": "{load}" },
  "fallback": [{ "element": "bar", "label": "1 minute", "value": "use.0" }]
}
```

```js
// elements.js
export default {
  'load-ring': {
    render(params, ctx) { … return element; },
    update(element, params, ctx) { … }, // optional: return false to render again
  },
};
```

Its params come filled in from the latest message as a form button's values are: `"{use}"` alone is the value there
(a list here), other texts are written in. `render` makes its element, and `update` follows new data in place (without
it, `render` runs again). `ctx` has `ui` (the [standard UI elements](#standard-ui-elements)), `feed`, `module`, `opts`
(the widget's options and choices), `message` (the latest) and `act(action, args)`. `elements.js` is loaded the first
time one of its elements is drawn; whatever `render` or `update` throws stays in that element's box, said there and on
the browser's console, so the rest of the card and the page carry on. It isn't sandboxed beyond that: like
`widget.js`, it runs in every viewer's browser with their permissions, so it shows as `elements.js high` before
installing, a catalog's signature and an approval's hash cover it as they cover every file, and a module that isn't
approved serves none. Only `elements.js` itself is served: put everything in it. `ui.layout(spec, this)` in a
`widget.js` puts the module's custom elements into a layout of its own too.

[`docs/examples/loadring`](examples/loadring) is a small module with both: a `load-bar` template and a `load-ring`
script element whose fallback is three `load-bar`s. The `system` module's overview tiles are a template.

## Talking to UniDash

A module can fetch any feed's latest data, or trigger a fresh reading, through the API. It gets `$UNIDASH_URL` and
`$UNIDASH_TOKEN` for this, and `"$UNIDASH_BIN" api METHOD PATH [BODY]` sends one request with them:

```sh
"$UNIDASH_BIN" api GET /api/feeds/gaming-pc/system
"$UNIDASH_BIN" api POST /api/feeds/server/weather/refresh
```

`GET /api/feeds` lists every feed; [the API](api.md) lists every endpoint. To run another module's action with data, send it as JSON (a body of `-` is read
from stdin); it arrives as `ARG_MAC` and so on:

```sh
"$UNIDASH_BIN" api POST /api/feeds/desk/power/actions/check '{"args":{"mac":"aa:bb:cc:dd:ee:ff"}}'
```

It prints the answer and exits 0 for a 2xx; otherwise it prints the status and answer on stderr and exits 3, 4 or 5
for a 3xx, 4xx or 5xx, and 1 when there's no answer. The path must start with `/`: the token goes only to
`$UNIDASH_URL`. **Don't put the token on a command line**, as `curl -H "Authorization: Bearer $UNIDASH_TOKEN"` does:
any user on the machine can read another's command lines (`ps`, `/proc/<pid>/cmdline`), and a server source's token
without *Runs as* has full access, an agent's module's is the agent's own. From another language, read the variables
from the environment and set the header in its HTTP client.

### Searching logs

A module can query the log store with LogQL, like a widget showing the errors of the last hour or a rule counting them: `GET $UNIDASH_URL/api/query?q=<query>&from=<time>&to=<time>` with the token. A log query (`{unit="nginx.service"} |= "error"`) returns `{"kind": "lines", "lines": [{"ts", "line", "labels", "stream"}]}`, newest first (`limit`, `direction=forward`); a metric query (`sum by (unit) (rate({module="logs"}[5m]))`) returns `{"kind": "series", "series": [{"labels", "points": [{"t", "v"}]}]}` every `step`. The README's [Searching logs](../README.md#searching-logs) lists the language and the other endpoints.

Rules in the scheduler module can watch such queries and alert on them, with routes, grouping, silences and quiet hours (the README's [The scheduler](../README.md#the-scheduler)), and send through the `notify` module: any module can too, by pressing its hidden `send` button with `{"args": {"title", "text", "severity", "link", "channels"}}`. [On-call](oncall.md) adds `to` (a person's address on the channels, or a channel URL of their own), `ack` and `resolve` (links that make buttons on ntfy and Telegram); a module of your own with a `send` action can be a contact route's source if it takes the same arguments.

### Following feeds live

instead of asking again and again, a module can follow feeds as they change. `$UNIDASH_BIN watch desk/system */logs` prints one JSON line per message (`{"f":"desk/system","m":"system","d":{...}}`), starting with each feed's current data, and reconnects by itself:

```sh
"$UNIDASH_BIN" watch desk/system | while read -r line; do
	# react to each reading here
done
```

It's the same as reading `$UNIDASH_URL/api/stream?feeds=desk/system,*/logs` with the token. Lines like `{"f":...,"off":true,"e":"..."}` say a feed went offline or started failing, and `{"f":...,"records":"elements"}` that one of its [records](#records) tables changed. `self/<module>` is the module's own feed, its source's or its agent's copy.

`watch -tick SECONDS desk/system` (1 to 3600 seconds) also prints `{"tick":<unix seconds>}` that often, on a line of its own, also while it reconnects, so a script can give up waiting without a timer of its own:

```sh
deadline=$(( $(date +%s) + 180 ))
"$UNIDASH_BIN" watch -tick 10 server/desk | while read -r line; do
	case $line in
	'{"tick":'*) t=${line#*:}; [ "${t%\}}" -ge "$deadline" ] && { echo "desk didn't come up" >&2; break; } ;;
	*'"state":"on"'*) echo "desk is up"; break ;;
	esac
done
```

### Keeping things

A module gets `$UNIDASH_STATE`, a private folder of its own, for whatever it keeps between runs (the scheduler keeps its last runs there, the journal where it stopped reading). A server source's is in the server's data directory; it lasts through restarts of the source and the server, and goes when the source is removed. In a cluster it moves with the source: the instance running it copies the folder to the database when its files change (it looks every second, and copies only the files that changed) and once the source has stopped, and the next instance writes it back before starting the source. So write it often enough that losing the last second is fine, and keep it under 64 MB (*Largest source folder copied* under Settings → Cluster): a bigger folder isn't copied, and an instance the source moves to starts with what it last got of it. On an agent it's in the agent's state folder (`/var/lib/unidash-agent/modules/<module>`), when the agent runs as a service; check that it's set before using it.

### IP places

With *Server settings → IP places* on (a server admin's choice, off by default), UniDash downloads DB-IP's free
city database (DB-IP Lite, CC BY 4.0, about 130 MB) into its data folder, and again each month, and tells where
addresses are: `GET $UNIDASH_URL/api/places?ip=203.0.113.9&ip=…` (up to 256) or `POST /api/places` with `{"ips":
[…]}` (up to 10,000) answers `{"places": {"203.0.113.9": {"country": "IT", "countryName": "Italy", "region":
"Lombardy", "city": "Milan", "lat": 45.46, "lon": 9.19, "known": true}}, "ready": true, "credit": "IP geolocation by
DB-IP", "link": "https://db-ip.com"}`; private and reserved addresses are `"local": true`, without the database too.
`ready` is false while it's off or downloading. Any user's or module's token may ask. Whatever shows the places must
credit DB-IP with a link to it, as its licence asks: world maps of rows do it with `credit` and `creditLink`
([Layouts](#layouts)). Turning it off deletes the database. The firewall module looks up its traffic's addresses this
way.

### Backfill

A module that fetches data a device or a cloud kept, like an inverter portal's past readings, can put it in its
history at the times it was measured. It declares `"backfill": true`, and prints past points as one message:

```json
{"backfill": [{"ts": "2026-12-01T10:05:00Z", "power": 1530}, {"ts": 1796119500, "power": 1544}]}
```

Each point is saved as a message printed at its `ts` (or `time` or `t`: RFC 3339, or seconds or milliseconds since
1970) would have been: in the module's tables, and compressed with the rest as it ages. Viewers don't get the points
live, and they aren't kept as the latest messages, so a year of them doesn't push the newest reading out; charts show
them once they load that range. At most 5000 points a message (send a long range in parts); points without a time or
in the future are left out, and so is a point at a time the feed has a row for already, so asking for a range twice
doesn't save it twice (once rows are compressed into averages, a repeat counts again, so a module should remember what
it sent). How long they stay is the history settings' choice, as for any other row. The `solarofthings` module loads
past data this way, on request through an action. `unidash module test` checks each point fits the tables.

### Reading history

`GET $UNIDASH_URL/api/history?feed=desk/system&from=<unix time>&to=<unix time>&points=300&fields=cpu` returns the feed's numbers in about that many points, each field as `[average, lowest, highest, readings]`, and `fields`: every number its recent rows have (rows of several shapes, like the probe's checks, each fill their own) and its averaged points. Without `fields=`, it gives all of them.

With `&keys=filesystems/mount` (up to 4 [history keys](#history-tables), comma separated) it gives the fields asked for split by the keys' values instead, each value's named as the history keeps it, `filesystems/used{"filesystems/mount":"/home"}`, and `keys`: every value each key had in the range, up to 256, `{"filesystems/mount": ["/", "/home"]}`. Without `fields=`, only `keys`.

### What a module may do

each server source gets its own `$UNIDASH_TOKEN`. With *Runs as* set to a user in the source's settings, it may read and press only what that user may; without it, it has full access. If that user is deleted, the source stops ("runs as a deleted user", which *Server sources* shows on its *stopped* badge) and its key reads nothing until an admin picks who it runs as; it never falls back to full access, nor passes to a new user of that name. Either way, what it presses is recorded in the audit log. With [organizations](organizations.md) on, a source and its token belong to the organization it was made in: it reads, queries, follows and presses only that organization's feeds, and *Runs as* must be one of its members (a server admin only when a server admin sets it). In an organization other than 1, a server source runs only if a server admin allowed its module for organizations (*Server settings → Organizations*), since it runs as the server's own user. Its queries count against the organization's [limits](organizations.md#limits); a query over one answers *429* (or *400* for its range) saying which. Agents' modules can read and refresh feeds as long as the *Rules* allow it, but not press buttons, and never read the audit feed `server/audit`. A module named `audit` is admin-only for the same reason. Either token reads and writes only its own feed's [records](#records), whoever the source runs as.

## History tables

A module that declares a `table` has every message saved, so it survives restarts and can be charted. Each column is a
key of its messages, or a path into them (`temps.cpu`, `load.0` for the first of a list), with its type: `int` (whole
numbers), `real` (decimals), `text` or `bool`. The time and the feed are added on their own.

- Every column can be empty: a message without that key leaves it so. A message with none of them isn't saved, as a
  panel source of a module whose other sources fill the table might send.
- Types are enforced: a message with `"load": "n/a"` is still shown but not saved, and the widget says why until a
  message is saved again.
- Keys that aren't columns are shown but not saved, so a module can send more than it keeps, like the weather forecast.
- A module without a table isn't saved at all.
- `tables` adds more tables, named `<module>/<name>` (`load/disks`); a message goes to one by naming it in its `"table"`
  key, and to `table` otherwise. Their fields are named apart in charts (`disks/used`) and queries (`disks_used`), so
  they never mix with the main table's.
- A table **from an array** saves a row for each element of an array in every message, its columns being paths into
  the element, while `table` still gets the message's own columns. So one message carries every disk, and stays the
  latest message that layouts read:

```json
"table": { "cpu": "real" },
"tables": { "filesystems": { "from": "filesystems", "columns": { "mount": "text", "used": "int", "size": "int" } } },
"history": { "key": ["filesystems/mount"] }
```

```json
{ "cpu": 12.5, "filesystems": [{ "mount": "/", "used": 41000000, "size": 98000000 }, { "mount": "/home", "used": 7, "size": 9 }] }
```

  A message saves up to 256 elements of each (`module test` warns about more), and an element of the wrong type keeps
  the whole message from being saved, saying which (`filesystems.1.used must be int`). Their rows don't come back
  into the kept messages after a restart, as other keys that aren't columns don't.
- A new version can add columns; columns it no longer declares keep their data. A column whose type changes loses its
  saved values (a migrator is planned), so update every machine together when a type changes.
- A module with `logs`, `traces` or `profiles` can't have a `table`, but can have `tables` from arrays, for figures
  about what it takes in, like the receivers' by service. A message naming one of them in its `"table"` key
  (`{"table": "services", "services": [ … ], "intake": [ … ]}`) fills all of them, and isn't a line or shown: its
  kept messages stay its lines. Counting its lines in queries leaves these rows out (`count_over_time`, `rate`);
  `unwrap` reads them.

**Keys**: as history ages, its rows are averaged into points, one per feed and field every 5 minutes, then every
hour. A module whose rows are about several things, like the probe's checks, names the text columns that tell them
apart, and each value keeps its own points:

```json
"history": { "key": ["check"] }
```

Up to 4 text columns for each table: `check` is that column of any table that has one, `filesystems/mount` only that
table's. Queries then filter and group on them for as long as history is kept (`{feed="desk/probe"} | check="site"`,
`… by (check)`, `sum by (check) (…)`), layouts draw one value's history or a series of each with `where` and `each`
([Layouts](#layouts)), and lists from `history:filesystems/mount` offer the values. `/api/history` averages them all
into each field, as it does the rows, unless asked with `keys` ([Reading history](#reading-history)). A manifest
without `history` leaves the keys as they were, so machines
still running an older version don't undo them; `"key": []` removes them. Points averaged before a key was declared
stay as they were.

How long history is kept, and how it's compressed as it ages, is set in *Server settings → History* (see the
[README](../README.md#history-and-backups)), or for an organization with settings of its own in *Organization
settings → History* (see [Organizations](organizations.md#history-and-deleting-log-lines)).

## Records

History tables keep what a module sends as it comes, to chart it over time. **Records** are for what's edited
instead: a network map's devices and links and where someone dragged them, an inventory. A module declares tables of
them, and each of its feeds (a server source, or an agent's copy of the module) has its own rows in each, which the
module, its widgets and the API read and change. A row stays until it's deleted, or until its source or agent is
removed, or the module is removed from the agent.

```json
"actions": [{ "name": "edit", "label": "Edit the map", "hidden": true }],
"records": {
  "elements": { "key": "id", "write": "edit", "columns": { "id": "text", "kind": "text", "name": "text", "ip": "text", "info": "json", "hidden": "bool", "first": "int", "x": "real" } },
  "views":    { "key": "id", "write": "edit", "columns": { "id": "text", "view": "text", "element": "text", "x": "real", "y": "real" } }
}
```

- Up to 10 tables, named with lowercase letters, digits and `_`, each with 1 to 32 columns named the same way (not
  `feed`, and `key` only for the key column). Types: `text` (up to 1 KB), `int`, `real`, `bool` and `json` (any JSON
  value, up to 8 KB as JSON).
- `key` names the text column that tells rows apart. A key is 1 to 1024 bytes, without `\u0000`. Keep the same key
  column in later versions.
- `write` names one of the module's actions: dashboard users who may press it on the feed may change the table (what
  *Server settings → Users* allows them, as for its button; a `hidden` action works, and shows no button). Without
  `write`, only the module changes it.
- A new version can add columns, and change a column's type: values that don't fit the new type read as empty, and
  come back if it changes back. Columns no longer declared keep their values, unread.
- `unidash module check` checks all of it, and warns about a layout reading a table the module doesn't declare.

**The API** is under `/api/feeds/<feed>/records/<table>`. A run script names its own feed `self/<module>` (its
source's on the server, its agent's copy on an agent), and sends requests with `"$UNIDASH_BIN" api` (see
[Talking to UniDash](#talking-to-unidash)):

```sh
"$UNIDASH_BIN" api PUT /api/feeds/self/netmap/records/elements/sw1 '{"kind": "switch", "name": "Core switch", "ip": "10.0.0.2", "info": {"ports": 24}}'
"$UNIDASH_BIN" api GET '/api/feeds/self/netmap/records/elements?where=kind:switch&limit=100'
"$UNIDASH_BIN" api POST /api/feeds/self/netmap/records/elements '{"upsert": [{"id": "ap1", "kind": "ap"}], "delete": ["old-pc"]}'
"$UNIDASH_BIN" api DELETE /api/feeds/self/netmap/records/elements/sw1
```

| Request | |
|---|---|
| `GET …/<table>?limit=&after=&where=` | `{"rows": [...], "next": "<key>"}`, in key order: up to `limit` rows (1000 by default, at most 5000), after the key `after`; `next` is the key to go on `after`, `null` at the end. `where=column:value` (up to 8, all must match) keeps the rows whose column has that value, as text after the `:` (a `json` column's as JSON) |
| `GET …/<table>/<key>` | the row, or *404* |
| `PUT …/<table>/<key>` | `{"column": value, …}`: sets those columns, making the row if it's new; `null` empties one, and the others stay as they were. It answers with the row |
| `DELETE …/<table>/<key>` | deletes the row: *204*, also when there was none |
| `POST …/<table>` | `{"upsert": [rows, each with its key], "delete": [keys]}`: up to 1000 of them, the upserts as `PUT`s and then the deletes, all or none. It answers `{"upserted": 3, "deleted": 1}` |

A row is `{"id": "sw1", "name": "Core switch", …}`: the key and every column with a value. A column the table
doesn't have, or a value of the wrong type, gets *400* saying which (`x must be real, not "far"`). Keys with `/` or
other special characters go in the path escaped (`a%2Fb`). A body is at most 1 MB for `PUT` and 16 MB for `POST`.

**On an agent**, the records are on the server, so a module that must carry on while the server can't be reached
keeps a copy of what it read in its `$UNIDASH_STATE`. The built-in probe does: it keeps the checks it read last in
`records.checks.json` there (readable by the agent's user only, at most 16 MB), runs those when it starts while the
server can't be reached, and reads the server's again, keeping them instead, once it's back.

**Who may**: a server source's own token reads and writes its own feed's records only, an agent's token its own
copies'. Users read a feed's records when they may see its module (in its organization, as for its data), and change
a table only with its `write` action; visitors of a public dashboard don't get records, as they don't get history.
Users' changes are in the audit log, like *Edited records of server/home: elements/sw1 (info changed, name="Core
switch")*, values as JSON, those over 40 bytes by their column alone; the module's own aren't.

**Limits**: each feed keeps up to *Records per feed and table* rows in each table (*Server settings → Rules*: 5,000
with the Small profile, 50,000 with Server, 500,000 with Cluster). A write that would make more answers *409*, saying
so; changing rows already there still works.

**Changes** reach the feed's dashboards, and `unidash watch` of it (`"$UNIDASH_BIN" watch self/netmap` from its own
run script), as `{"f": "server/home", "m": "netmap", "records": "elements"}`, after every write that changed
something, so they read the table again; the feed's kept messages stay as they were.

**In layouts**, `records:<table>` is the feed's rows of that table, wherever a list of rows goes: a table's or a
list's `rows`, a chart's rows, a `when`; `records:<table>/<key>.<column>` is one value of the row with that key,
wherever a value goes (a stat's `value`, a `when`). On a dashboard a widget loads the tables its layout reads, all their rows,
and loads one again when it changes; reports and snapshots draw the rows they hold, the first 5000 of each table. A
`widget.js` reads and writes them with `this.records`: `list(table, { where })` reads every row (`where` as
`{ kind: "switch" }`), `put`, `remove` and `batch(table, { upsert, delete })` write as the API does, `canWrite(table)`
says whether the viewer may, and `onChange(table, fn)` calls `fn` on each change, returning a function that stops
it:

```js
connectedCallback() {
  this.off ||= this.records.onChange('elements', () => this.load());
  this.load();
}
async load() { this.draw(await this.records.list('elements')); }
async moved(id, x, y) { if (this.records.canWrite('elements')) await this.records.put('elements', id, { x, y }); }
```

**Moving a setting into records**: a module whose list was a setting (checks, queries, channels) and is now a
records table keeps the setting in `module.json` with `"moved": "<table>"`. Settings dialogs leave it out and nobody
can set it any more; a source (or an agent's copy of the module) that still has a value keeps it, whatever a save
sends, and the module gets it as `SETTING_<KEY>` as before. Once the module has copied it into the table, it takes it
away, so it isn't copied again, and the source carries on without starting again:

```sh
"$UNIDASH_BIN" api DELETE /api/feeds/self/<module>/settings/<key>
```

Only the module itself may, for its own feed, and only a setting marked `moved`. A setting it can't read stays, so
nothing is lost: say what's wrong with it in the module's messages. Settings that arrive whole keep a moved setting
too: an agent's from the server, a provisioning file's (so a file can still give the list the old way, and the module
moves it each time it starts: copy by stable keys, so that's harmless) and `module dev`'s. A secret setting can move
and stays hidden as before: keep its secrets out of the records, which anyone who may see the module reads (the
notify module keeps them in its `$UNIDASH_STATE` and its rows refer to them by name). `unidash module test` keeps what a module took away
for its cases' `expect.deleted`.

**Where they're kept**: in the log database, `logdb.sqlite`, as a table per module table, `_rec/<module>/<table>`:
so backups hold them and restoring one brings them back, as for dashboard versions and annotations. With `-db`, and so
in a cluster, they're in PostgreSQL instead, as `unidash_rec/<module>/<table>`, which every instance reads and writes;
a backup copies them into its `logdb.sqlite`, and restoring it copies them back. Every column but the key holds its
value as JSON text, which is why a type can change without anything to migrate. `unidash module test` keeps a
module's records in memory for the run.

## Forms

A **form** edits one row of a [records](#records) table in a dialog, field by field, from what `module.json` says:
no JavaScript. A layout's button opens it; the table's `write` action says who may (the button shows only to them),
and the change is in the audit log as any other write.

```json
"forms": {
  "silence": { "table": "silences", "title": "Silence", "prefix": "s", "fields": [
    { "key": "match", "type": "matchers", "label": "Keeps in the notices that match", "required": true },
    { "key": "until", "type": "datetime", "label": "Until", "default": "now+1h", "presets": ["1h", "4h", "1d"] },
    { "key": "comment", "type": "text", "label": "Why" },
    { "key": "by", "type": "text", "label": "By", "default": "{user}" }
  ] }
}
```

```json
{ "element": "button", "label": "New silence", "form": "silence" }
{ "element": "button", "label": "Edit", "form": "silence", "key": "{id}" }
{ "element": "button", "label": "Duplicate", "form": "rule", "copy": "{id}", "values": { "enabled": false, "name": "{name} (copy)" } }
{ "element": "button", "label": "Silence", "form": "silence", "values": { "match": "{labels}" } }
{ "element": "button", "label": "Delete", "remove": "silences", "key": "{id}", "confirm": "Delete it?" }
```

- A button with `form` opens it on the row `key` names (a new row without one, with a key of the form's `prefix`
  and the time; `copy` starts from another row's values), with `values` over what the row has: a text that's one
  `{path}` alone takes the value there as it is (an object, a number), like a table row's labels. `remove` deletes
  the row `key` names from that table, after asking. In a table's rows, or an alert list's, the paths are the row's.
- The top fields' keys are the table's columns (not its key column); saving writes each, with what's empty left
  out, and `null` for a field left empty, so it's emptied. `new` gives a new row's values. *JSON* shows the row as
  JSON, to edit as it is.
- Each field has a `key` (in an object), a `type`, and `label`, `hint`, `placeholder`, `required` (the form says what
  it needs before saving, with where it is: *When › Feed*), `default` (`"{user}"` the viewer's name, `"now+1h"` a time
  an hour from now) and `show` (it shows only while a key of the object it's in is there, `"op"`, or isn't, `"!op"`,
  or has a value or one of several, `{ "unit": ["day", "week"] }`).

| `type` | edits | |
|---|---|---|
| `text` | a text | `lines` (a box of that many), `mono`, `typed` (`true`, `false` and numbers as what they say), `suggestions` |
| `number` | a number | `min`, `max`, `step`, `unit` |
| `bool` | `true` or `false` | a switch with its label |
| `select` | one of `options` (`[value, label]` pairs, or values) | `multi` (a list of them); `from`: `feeds` (filtered by `module`, `server`: server sources only, `buttons`: those with buttons), `actions` (the buttons of the feed in the key `feed` names, beside it), `chains` (on-call's escalation chains), after its own `options` |
| `time`, `date`, `datetime` | `07:30`, `2026-12-01`, `2026-12-01T07:30` | a datetime's `presets`: `["1h", "1d"]` from now |
| `duration` | `30s`, `15m`, `2h`, `1d`, `1w` | checked before saving |
| `days`, `monthDays` | `["mon", "fri"]`, `[1, 15, "last"]` | |
| `value` | `"<feed> <path>"`: a feed and a path in its latest message | offers the paths it has, and shows the value now |
| `map` | an object of texts | `keyLabel`, `valueLabel`, `typed` |
| `matchers` | label matchers, `{"unit": "=~nginx.*"}` | how each matches: `=`, `!=`, `=~` or `!~` |
| `place` | a place, `{"name": "Berlin, Germany", "lat": 52.52, "lon": 13.41, "tz": "Europe/Berlin"}` | found by name with `search`, typed as a latitude and longitude, or *Use my location* (below) |
| `group` | an object of `fields`; without a `key`, its fields are the object it's in | |
| `list` | a list of `item` (a field) | `add` (its button's label), `length` (exactly that many), `max`; items move up and down |
| `choice` | one of `variants`, told apart by the key each sets | below |
| `ref` | the form's `defs[ref]`: a field that can hold itself, like a condition of conditions | |
| `json` | any JSON | |

A `choice`'s variants are `{ "key", "label", "field", "fields" }`: the variant whose `key` the object has, with a value
its `field` takes (a text or an object under the same key make two variants), else the one without a `key` ("none
of these"). Picking one takes away every variant's keys and gives the new one's its field's default (`value` instead
makes it a constant, like `"changed": true`); `fields` are more fields beside it, in the same object. A choice with a
`key` edits the object under it, one without the object it's in. A trigger that's a time, a repeat or a feed:

```json
{ "key": "when", "type": "choice", "label": "When", "variants": [
  { "key": "once", "label": "Once", "field": { "type": "datetime", "required": true } },
  { "key": "every", "label": "Repeat", "field": { "type": "group", "fields": [
    { "key": "n", "type": "number", "min": 1, "default": 1 },
    { "key": "unit", "type": "select", "options": ["minute", "hour", "day"], "default": "day" },
    { "key": "at", "type": "list", "item": { "type": "time" }, "show": { "unit": "day" } }] } },
  { "key": "data", "label": "When data changes", "field": { "type": "select", "from": "feeds", "required": true },
    "fields": [{ "key": "again", "type": "duration", "label": "Again every" }] }
] }
```

A `place` field finds a place three ways. `search` names one of the module's actions that returns json: the form
presses it on its own feed with `{"args": {"q": "Berlin"}}` and offers what it answers, a list of `{ name, lat, lon,
tz }`. So the search runs on the server, with the module's network and the viewer's permission to press it, and its
`cache` keeps the answers. A latitude and longitude typed in take away the name and time zone of a place found. *Use
my location* asks the browser for its position (only on HTTPS) and gives its time zone. Saving needs a latitude from
-90 to 90 and a longitude from -180 to 180. The weather module's places are an example.

`unidash module check` checks a form: its table and its `write` action, each field's type and what that type needs,
that its `ref`s are in `defs`, that a place field's `search` is an action that returns json, and that its top fields'
keys are columns. The scheduler module's forms are a full
example (rules with nested conditions and lists of actions).

## Log modules

A module that declares `logs` writes log lines. They go to the log store instead of a history table: grouped into
streams by their labels, compressed, kept for *Keep log lines for* (30 days by default), and searchable later.

```json
"logs": {
  "line": "MESSAGE",
  "level": "PRIORITY",
  "time": "__REALTIME_TIMESTAMP",
  "labels": { "unit": "_SYSTEMD_UNIT", "identifier": "SYSLOG_IDENTIFIER" },
  "fields": ["_PID"]
}
```

`logs` says where each part of a message is, so a module can print whatever its program gives, like the journal's
JSON, with no converting. Each is a key, or a dotted path into objects (`http.status`):

| Key | |
|---|---|
| `line` | the text (default `line`). A message without it is kept whole, as JSON, as the line |
| `time` | when it happened (default `ts`): RFC 3339 (`2026-11-14T10:00:00.5Z`), or seconds, milliseconds, microseconds or nanoseconds since 1970, as a number or a string; they're told apart by size. Without one, the time it arrived. Times more than 10 minutes ahead are taken as now |
| `level` | default `level`: a name (`error`, `WARNING`, `notice`…), its first letter, or a syslog priority 0 to 7. Without one, it's read from the text (`level=warn`, `"level":"debug"`, or `ERROR` and `[WARN]` in capitals). Levels become `critical`, `error`, `warn`, `info`, `debug`, `trace` or `unknown` |
| `labels` | the module's labels, up to 15: label → path. An empty path takes the message's `labels.<label>`, else its `<label>` key |
| `fields` | more paths kept with each line; `"*"` keeps every other key. A message's `fields` object is always kept |
| `anyLabels` | `true` takes every key of a message's `labels` object as a label (up to 15), for sources whose labels aren't known ahead, like a receiver passing its senders' labels on; without it, undeclared labels become fields |

The simplest log module prints plain text, one line per line, and declares `"logs": {}`: each line is kept as it
is, with its level read from it and the time it arrived. A module printing its own format declares where things are:

```sh
echo '{"ts":"2026-11-14T10:00:00Z","line":"backup done","level":"info","labels":{"job":"nightly"},"fields":{"files":1204}}'
```

with `"logs": { "labels": { "job": "" } }`. Several lines can go in one message, `{"lines": [ … ]}`, which is
quicker for busy sources.

**Labels** choose a line's stream, and later find it quickly; `feed`, `module`, `agent` and `level` are added to
every line. Keep them few and with few values, like a unit, a container or a host; never ids that change per line,
like a request id or a user (those are fields). A feed can have 5,000 label combinations by default (*Server
settings → Rules → Logs*); past that, lines with new combinations keep their labels as fields, and the widget says
so. Label values over 128 bytes become fields too.

**Widgets** get every line in the same shape, whatever the module printed:
`{"ts": "2026-11-14T10:00:00.123Z", "line": "…", "level": "error", "labels": {"unit": "ssh.service"}, "fields": {…}}`.
`keep` sets how many recent lines a widget gets when it opens.

**Limits**: lines longer than *Longest line* (64 KB) are cut, and a feed over *Lines a second per feed* (20,000) is
slowed down rather than losing lines. The same line twice (same time, text and fields) is kept once, so a module
restarting from an earlier point doesn't repeat itself. Lines can arrive out of order.

**Nothing is lost on the way**: on an agent, every line a log module prints goes to a queue on the agent's disk first,
is sent from there, and is deleted only once the server says it has saved it. When the server is away, restarting or
stopped abruptly, or the network drops, the agent sends what wasn't confirmed again once it's back, in order (the server
drops the repeats). The queue holds 256 MB by default (*Server settings → Rules → Logs*); past that the oldest lines
go first. The agent also stamps each line with the time it was printed, so lines keep their time however late they
arrive; lines a module prints with their own time keep that.

**Ready-made readers**: `$UNIDASH_BIN tail [-state DIR] [-multiline REGEX] [-from end|start] GLOB...` follows log files for a module: globs with `**`, new files within 5 seconds, rotation by rename or copy-truncate, and multi-line entries (a line matching REGEX starts one; it's sent on the next start or after 2 seconds with nothing new). It prints `{"ts", "line", "labels": {"file": …}}` per entry and keeps each file's position in DIR/positions.json (default `$UNIDASH_STATE`). `$UNIDASH_BIN docker-logs [-socket PATH] [-state DIR] [-since 1h]` follows every running Docker or Podman container through the API socket (default `$DOCKER_HOST`, else the first that exists of `/var/run/docker.sock`, `$XDG_RUNTIME_DIR/docker.sock`, `~/.docker/run/docker.sock`, `~/.docker/desktop/docker.sock`, `$XDG_RUNTIME_DIR/podman/podman.sock` and `/run/podman/podman.sock`), picking up ones that start, even ones already gone by then, and prints `{"ts", "line", "labels": {"container", "image", "compose_project", "compose_service", "stream"}}` with Docker's own times, keeping each container's last time in DIR/containers.json until it's removed, so restarts neither repeat lines nor miss ones written meanwhile, even by containers that stopped meanwhile. `docker-logs` stops at once when `-socket` names a socket that isn't there (the module is started again after a pause), sends again the lines of the whole second it stopped in when the engine writes whole seconds (Podman), for the log store to keep once, and takes podman-compose's labels for `compose_project` and `compose_service`. `$UNIDASH_BIN docker watch [-socket PATH] [-state DIR] [-since 1h] [-every 15s] [-logs=false]` does what `docker-logs` does and also follows the engine's events as log lines labeled `stream=events`, and every `-every` reads the containers, images, volumes, networks, compose projects and the engine into the module's records (through `$UNIDASH_URL`) and prints the running containers' stats for its history tables; `$UNIDASH_BIN docker <action>` runs one of the `docker` module's actions on the socket of `$SETTING_SOCKET` with its `ARG_*` (see its README). The `files` and `docker` modules wrap them. `$UNIDASH_BIN kubernetes watch [-kubeconfig PATH] [-context NAME] [-namespaces a,b] [-logs '*'|a,b] [-state DIR] [-since 1h] [-every 15s]` reads a Kubernetes cluster through its API server (a kubeconfig with client certificates, tokens or an exec plugin, `in-cluster`, or `kubectl proxy`'s address; the standard library only) into the `kubernetes` module's records, prints its totals and metrics-server's CPU and memory per node and pod for its history tables, writes its events as log lines labeled `stream=events`, and follows the chosen namespaces' pods' logs (`stream=pods`); `$UNIDASH_BIN kubernetes <action>` restarts or scales a workload, deletes a pod, cordons a node, or runs a command or a shell in a pod over the API server's websocket exec (see that module's README). `$UNIDASH_BIN firewall watch` and `$UNIDASH_BIN firewall <action>` are the `firewall` module's engine: a firewall's traffic, counters and rules from Linux (nftables, iptables, ufw), OPNsense, pfSense, MikroTik, OpenWrt or syslog, with its settings as `SETTING_*` (see its README).

**Receivers**: `$UNIDASH_BIN receive syslog|loki|otlp|zipkin|jaeger|pyroscope` listens on its own ports and prints what it gets as log lines, spans as `{"spans": […]}` or profiles as `{"profiles": […]}`, for server sources that take logs, traces and profiles pushed from elsewhere (the `syslog`, `loki`, `otlp`, `zipkin`, `jaeger` and `pyroscope` modules). `syslog` takes RFC 5424 and BSD syslog over UDP and TCP (`:5514`); `loki` takes Loki pushes, JSON or protobuf (`POST /loki/api/v1/push`, `:3100`), so Promtail, Alloy, Fluent Bit, Vector and Docker's Loki driver can send to it; `otlp` takes OpenTelemetry logs and traces over HTTP, protobuf or JSON (`POST /v1/logs`, `POST /v1/traces`, `:4318`), and over gRPC (`-grpc :4317`), and profiles (`POST /v1development/profiles` and `/v1/profiles`, and gRPC; see [docs/profiles.md](profiles.md#getting-profiles-in)); `zipkin` takes Zipkin spans (`POST /api/v2/spans`, JSON or protobuf, and `/api/v1/spans`, JSON, `:9411`); `jaeger` takes Jaeger's Thrift over HTTP (`POST /api/traces`, `:14268`) and from clients over UDP (`-compact :6831`, `-binary :6832`), and agents' gRPC (`-grpc :14250`); `pyroscope` takes Pyroscope's pushes (`POST /ingest`, pprof, Java Flight Recorder recordings or folded stacks, and Connect's `push.v1.PusherService/Push` from Alloy, `:4040`). `off` turns one of those extra ports off. Bodies may be gzipped, and OTLP ones snappy too; gRPC messages gzipped. Flags: `-listen ADDR`, `-labels a,b,c` (log labels kept; the rest become fields), `-key KEY` (or `$SETTING_KEY`: HTTP and gRPC clients must send it as a bearer token or basic-auth password) and `-tls-cert`/`-tls-key` (HTTP and gRPC alike). Syslog and Jaeger's UDP ports have no key: limit who can send with a firewall or the listen address. **What one push may cost** is bounded, as anyone who can reach a port without a key may push, by flags a module's settings can pass (the defaults are the server profile's [rules for pushes](../README.md#searching-logs) to UniDash's own port): a body is 10 MB at most once unpacked and must arrive within `-body-time` (30s) of its headers, `-reading` (16) bodies read at once and `-decoding` (4) of them decoded; one request holds at most `-max-items` (100,000) lines, spans or profiles, and 5 times as many attributes, JSON objects and arrays, or Thrift structs and list elements; and what it prints is `-max-output` MB (64) at most, the labels, fields and resource attributes its lines or spans share counted for each (they're made once and shared, not copied). Past those a push is refused (spans: the ones past the output, as a partial success), saying to send smaller batches. Syslog over TCP takes 256 senders at once, `-host-conns` (32) from one address, and lets one go that sends nothing for `-idle` (5m), or takes longer for a message or its TLS handshake. The default addresses are all the machine's: senders in containers on Docker Engine come from the bridge (`host.docker.internal` with `--add-host=host.docker.internal:host-gateway`), so `-listen 127.0.0.1:…` shuts them out. `unidash receive test syslog|loki [-listen ADDR] [-key KEY]` sends one test line to such a receiver on this machine (syslog over TCP, Loki with the key; an address of every network is reached on loopback), for the modules' *Send a test line*.

Run as their modules (with `$UNIDASH_URL` and `$UNIDASH_TOKEN`), `otlp`, `zipkin`, `jaeger` and `pyroscope` also keep what they take in for their widgets. Every 15 seconds they write it into their module's own records (`intake`, `services`, `minutes`, `slowest`, `failing`, `traces`, `functions`, `flames`, `refused`, as its module.json declares them): spans, log lines and profiles a second by service, with errors and p95; the slowest and failing operations; the latest traces; the hottest functions of profiles, and once a minute a flame graph of each service's and kind's profiles lately (`flames`: `id` is `<service> · <kind>`, `tree` the graph as `/api/profiles/merge` gives it, with its `unit`, cut to fit 8 KB); and the requests they refused, with why. A table the module doesn't declare is left out. Once a minute (the first time 15 seconds after they start) they also print what came in that minute for their module's history tables from arrays, when its module.json has them: `services` (a row for each service, as the `services` records have it: `rate`, `errors`, `error_pct`, `p95`, `lines`, `profiles`; `p95` only when spans came) and `intake` (one row: how many `spans`, `errors`, `lines`, `profiles` and `refused` requests came), keyed by `services/service`, so charts follow them over a dashboard's range (`{ "key": "services/rate", "each": "service" }`) and queries by service (`avg_over_time({feed="server/otlp"} | services_service="shop" | unwrap services_rate [5m])`). A message saves up to 256 services, so up to 500 and *(other services)* take two.

**Shaping lines on the machine**: `$UNIDASH_BIN pipe [-config FILE | -stages JSON]` (default `$SETTING_PIPELINE`; empty passes lines through) reads entries, `{"lines": […]}` batches or text on stdin, runs them through a list of stages in order and prints what's left at once; unchanged entries go out as they came. Parse into fields with `{"json": {}}` (or `{"fields": ["a", "b.c"]}`; nested keys joined with `_`), `{"logfmt": {}}` or `{"regex": "(?P<status>\\d{3})"}`; set the level and time from a field with `{"level": "lvl"}` and `{"time": {"field": "t", "format": "rfc3339|unix|unixms|2006-01-02 15:04:05"}}`; `{"labels": ["service"]}` moves fields to labels (declare them in `logs.labels` too, or they're stored as fields). `{"drop": M}`, `{"keep": M}` and `{"sample": {"rate": 0.1, "match": M}}` filter, with M as `{"line": "regex", "field": {"level": "debug|trace"}}`. `{"redact": {"builtin": true, "patterns": […], "replace": "***", "emails": true}}` hides passwords, tokens, API and AWS keys, Authorization headers, private keys and card numbers. `{"limit": {"rate": 1000, "burst": 2000, "by": "labels.service"}}` drops lines over the rate and warns `pipe: dropped N lines over the limit` once a minute. `{"template": "{{.fields.method}} {{.fields.path}}"}` rewrites the line, and `{"multiline": {"start": "^\\d{4}-", "wait": "2s"}}` joins continuation lines. A bad config stops it at start, naming the stage:

```sh
"$UNIDASH_BIN" tail /var/log/myapp/*.log | "$UNIDASH_BIN" pipe -stages "$SETTING_PIPELINE"
```

with a `pipeline` setting (`"lines": true`) such as `[{"logfmt": {}}, {"labels": ["service"]}, {"drop": {"field": {"level": "debug"}}}, {"redact": {"builtin": true}}]`.

**Keeping its place**: a module that reads from a source with a position, like the journal or a file, should save it
in `$UNIDASH_STATE` and carry on from there when it starts again (the `logs` module's collector saves the cursor of the
last line it printed), so a restart neither repeats nor misses lines.

## Trace and profile modules

A module that declares `traces` may print spans, and one that declares `profiles` may print profiles. Both go to the
log store, in streams of their own that log searches never see (see [docs/traces.md](traces.md#storage-and-retention)).
A module can declare `logs`, `traces` and `profiles` together, like a receiver taking all three:

```json
"traces": { "labels": { "k8s_namespace": "k8s.namespace.name" } },
"profiles": { "labels": { "region": "" } }
```

**Spans** come as `{"spans": [ … ]}`, each one a span with its `start` (nanoseconds since 1970 as a number, or RFC 3339)
and `name`:

```json
{"spans": [{"start": 1763200000000000000, "name": "GET /api/users", "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736",
  "span_id": "00f067aa0ba902b7", "parent_id": "", "dur": 1500000, "kind": "server", "status": "error",
  "status_message": "timeout", "scope_name": "net/http", "scope_version": "1.0",
  "span": {"http.status_code": 504}, "resource": {"service.name": "api", "deployment.environment": "prod"},
  "events": [{"t": 1763200000001000000, "name": "exception", "attrs": {"exception.type": "Timeout"}}],
  "links": [{"trace_id": "…", "span_id": "…"}]}]}
```

Ids are lower-case hex: 32 digits for a trace (not all zeros), 16 for a span. `dur` is nanoseconds, `kind` is
`server`, `client`, `producer`, `consumer`, `internal` or left out, and `status` is `ok`, `error` or left out. `span`
and `resource` hold attributes by their dotted names. A span that doesn't fit these is refused and the feed says how
many were; the others are kept.

Each span's stream is labelled `service_name` (from the resource's `service.name`), `feed`, `module` and `agent`, and
the labels `traces.labels` names: label → attribute, the resource's first, else the span's (an empty one is the label
with `_` as `.`). Without any, `service_namespace` and `deployment_environment`; most modules declare just
`"traces": {}`. `service_name` is always added, so it can't be declared, nor `feed`, `module`, `agent`, `level` or a
label starting with `__`. As for log labels, keep them few, with few values.

**Profiles** come as `{"profiles": [ … ]}`, each one `{"ts", "labels", "pprof"}`: when it was taken (as a log line's
time; without one, when it arrived), the labels its sender gave (`service_name`, Pyroscope's `__name__` and others),
and the pprof profile, gzipped as Go writes it, in base64. A pprof with several sample types (CPU time and samples,
say) is kept as one profile per type, labelled `__type__` with Pyroscope's type id, like
`process_cpu:cpu:nanoseconds:cpu:nanoseconds`. Its stream is labelled `service_name`, `feed`, `module`, `agent` and
the sender's labels `profiles.labels` keeps: label → the sender's label (an empty one is the same name; dots may be
`_`). Without any, `service_namespace` and `deployment_environment`; the same names can't be declared as for spans.

**Limits**: a feed over *Spans a second per feed* (50,000; 2,000 with the Small profile) is slowed down, and a profile
over *Longest profile* (4 MB uncompressed; 1 MB on Small) is refused, with that reason (*Server settings → Rules →
Traces and profiles*). Organizations and users may have limits of *Spans a second* and *Profile bytes a second* too.
Widgets don't get spans or profiles, only how many came in each message: `{"spans": 12, "t": <unix ms>}` or `{"profiles": 1, "t": …}` (not a module that's a log module too, like otlp, whose kept messages are its lines). Ask `/api/spans/search?feed=<feed>` for a source's traces (see [traces.md](traces.md)). The receivers keep their figures in records instead (see *Receivers*), which layouts read as `records:<table>`: a feed's kept messages are its lines and these counts, so a message of figures wouldn't stay the latest. Their figures over time go to history tables from arrays (see [History tables](#history-tables)).

**Nothing is lost on the way**: agents keep the messages of modules with `traces` or `profiles` on their disk until the
server says they're saved, as they do log lines. (Agents older than the server's traces and profiles keep only log
modules' messages that way; update them too.)

## Pushes from devices

Devices that can't run an agent, like an inverter, a smart plug, a sensor or a script on a router, can send their
readings to UniDash's own address instead, for a server source whose module declares `push`:

```sh
curl -H "Authorization: Bearer udk_…" -d '{"temp": 21.5}' https://unidash:8080/api/push/garden
curl "https://unidash:8080/api/push/garden?key=udk_…&temp=21.5"
```

`POST /api/push/<source>` takes JSON, or a form; `GET /api/push/<source>` is for devices that can only call a URL,
with the readings as fields of it. *Server settings → Server sources → Push key* shows a source's push address and
makes its key, shown once. *Replace key* makes a new one, and the old one stops working at once; *Remove key* leaves
it none, so it takes no pushes. A key pushes to its own source and nothing else. Devices send it as
`Authorization: Bearer <key>`, as the password of basic auth (any user name), or as `?key=` in the URL, for those
that can't set a header; a URL can end up in logs on the way, so use the header when the device can.

A module takes pushes one of two ways:

- `"push": "message"`: each push is a message of the source, as if the run script had printed it. A JSON body is
  the message as it is, whatever its content type says; a form's or a GET's fields become a JSON object, numbers as numbers: `?temp=21.5&zip=007`
  is `{"temp": 21.5, "zip": "007"}`. `key` is left out. The run script can just exit, with a long `interval`.
- `"push": "stdin"`: each push reaches the run script as one JSON line on its standard input, so it can turn a
  vendor's format into messages and print them as usual. The script reads its input line by line for as long as it
  runs:

```json
{"method": "POST", "query": {"id": "plug-1"}, "type": "application/json", "headers": {"X-Device": "plug-1"},
  "body": {"w": 5}, "from": "192.168.1.20", "time": 1763373600123}
```

`query` is the URL's fields (as text, without `key`), `type` the body's content type, `headers` the request's other
headers (the first value of each; never `Authorization`, cookies, or what UniDash's instances add when they pass a
push on), `from` the sender's address
and `time` when it came, in unix milliseconds. A JSON body comes as JSON, a text body as a string, and any other in
`base64` instead of `body`. A script that exited is started again for a push, at once. If it doesn't read as fast as
pushes come, up to 64 of them wait for it (16 MB at most), and after that the device gets *503*; lines it hasn't read when it exits
are lost.

A module that takes pushes as its standard input, for an inverter that posts its own JSON:

```json
{ "api": 1, "name": "Inverter", "version": "1.0.0", "capabilities": ["read"], "requires": ["jq"],
  "runs": ["server"], "push": "stdin", "keep": 1, "table": { "watts": "real", "today": "real" } }
```

```sh
#!/bin/sh
exec jq -c --unbuffered '{watts: .body.Data.PAC.Value, today: .body.Data.DAY_ENERGY.Value}'
```

**Answers** a device gets: *204* when the push is taken (for a log module, once its lines are safe, as other pushes
are); *400* for a body that isn't JSON or a form; *401* without the source's key (after 5 wrong keys from an address,
*429* for a while, as for logins); *404* when the source's module doesn't take pushes; *413* over *Largest message*
(*Server settings → Rules*); *429* with `Retry-After` past *Pushes from devices a second per source* (*Rules →
Pushes*: 10 on Small, 50 on Server, 200 on Cluster) or, for a log module, past its organization's lines or bytes a
second; and *503* with `Retry-After` when the source doesn't run (its module blocked, or the source stopped, as
*Server sources* shows) or its script doesn't keep up. In a [cluster](cluster.md#where-server-sources-run), any instance takes a push and passes
it on to the one running the source. Pushes aren't written to the audit log; making, replacing and removing keys are.

`unidash module new NAME -kind push` starts such a module. `unidash module dev` gives a push module's source a key
of its own and prints the `curl` line that pushes to it, so you can push as a device would while you change it. In
`test.json`, a case's `pushes` are sent as it starts: each a `body` (JSON), or the `query` fields of a GET, which a
`"message"` module takes as messages and a `"stdin"` module's script reads, as the server would hand them over:

```json
{ "name": "converts a reading", "pushes": [{ "body": { "w": 5 } }, { "query": { "w": "6" } }], "expect": { "values": { "w": 6 } } }
```

## Talking to devices

Smart plugs, meters, inverters, UPSes, switches and printers can't run an agent, but they speak MQTT, Modbus or SNMP,
and so does `$UNIDASH_BIN`: a module can read and control them with a shell script and nothing else installed. Each
command prints JSON, one line per message or value, which the module prints on as its messages (with a `table`, and
`history.key` when lines are about several things, to keep them).

Secrets never go on the command line, where any user on the machine can read them (see
[Talking to UniDash](#talking-to-unidash)): passwords and communities come from the source's settings, as
`$SETTING_PASSWORD`, `$SETTING_COMMUNITY` and the like, or from files. For an organization's sources
(`UNIDASH_OUTBOUND=restricted`), the commands that connect out refuse the server's own and internal addresses, as the
probe does ([Security](security.md#outbound-requests)).

### MQTT

`$UNIDASH_BIN receive mqtt` prints every message it gets as one line:

```json
{"time": "2026-11-17T10:00:00.123Z", "topic": "shellies/plug1/relay/0/power", "qos": 0, "retain": false, "payload": 12.5}
```

`payload` is the message as JSON when it is JSON (`12.5`, `{"on": true}`), else as text (`on`); a message that isn't
text comes as `payload_base64` instead. `retain` says the broker kept it from before. `-topic` chooses the topics
printed, with `+` for one level and `#` for the rest (`shellies/+/relay/#`); repeat it for more. The default is `#`,
every topic but those starting with `$`.

It works in two ways:

- **With a broker of your own** (Mosquitto, Home Assistant's, EMQX): `-broker mqtt://host:1883`, or
  `mqtts://host:8883` for TLS, subscribes to the `-topic`s and follows them, connecting again when the broker goes
  away: after a second, then longer, up to a minute. `-username` (default `$SETTING_USERNAME`) with its password in
  `$SETTING_PASSWORD` logs in; a password in the URL is refused. `-client-id` (default `unidash-` and random letters),
  `-clean=false` (the broker keeps QoS 1 and 2 messages while UniDash is away; needs `-client-id`), `-qos` (the highest
  QoS taken, default 1) and `-keepalive` (1m). For TLS, `-ca FILE` trusts a broker's own certificate authority,
  `-insecure` doesn't check its certificate, and `-tls-cert`/`-tls-key` give a client certificate to brokers that ask.
- **As the broker** devices connect to: without `-broker` it listens on `-listen` (`:1883`) as a small but complete
  MQTT 3.1.1 broker (3.1 too; MQTT 5 clients are told to use 3.1.1, and do). Devices publish to it, and can subscribe
  to it for commands: QoS 0, 1 and 2, retained messages, wills (a device's last word when it drops off without saying
  goodbye), and sessions kept for clients that come back with a clean session off, with the QoS 1 and 2 messages
  they missed, and those they hadn't acknowledged sent again. A client connecting with the id of one connected takes
  its place, without the old connection's will; a session another user made isn't taken (the client is refused, as
  for an id it may not have). Users who may connect are `name:password` lines in `$SETTING_USERS`
  (a setting with `"lines": true` and `"secret": true`), or in a file given with `-users`; without any, anyone who
  reaches the port may connect, so limit that with a firewall or the listen address. `-tls-cert`/`-tls-key` serve
  TLS on the port. Everything is kept in memory, as Mosquitto does by default: retained messages and kept sessions are
  gone after a restart.

**What clients may cost the broker** is bounded, as anyone who reaches its port may connect: `-max-conns` (1024)
clients at once, and as many sessions kept for clients away (the oldest go first); `-host-conns` (64) from one
address; `-max-size` (1024 KB) a message, past which the connection is closed; `-idle` (5m) without a packet, or the
client's keepalive and a half if shorter, and to connect in (30 seconds at most); `-max-subs` (1000) subscriptions of a
client; `-inflight` (32) QoS 1 and 2 messages to or from a client not yet acknowledged; `-queue` (1000) messages
waiting for a slow client or one away, past which new ones to it are dropped; and `-max-memory` (128 MB) for all
messages kept, retained or waiting, each counted once however many clients wait for it. A client that doesn't take
what's sent to it within 30 seconds is let go. What goes over says so in the source's log, once a minute.

`$UNIDASH_BIN mqtt publish [-broker URL] [-qos 0|1|2] [-retain] TOPIC MESSAGE` sends one message and, for QoS 1 and 2,
waits until the broker has it: a module's action, like switching a plug. A MESSAGE of `-` is read from stdin. It takes
the same `-username`, `$SETTING_PASSWORD`, `-client-id`, `-ca`, `-insecure` and `-tls-cert`/`-tls-key`, and `-timeout`
(10s). The broker defaults to `mqtt://localhost:1883`, a `receive mqtt` broker on the same machine. When the broker
refuses or doesn't answer, it says why and exits 1.

```sh
"$UNIDASH_BIN" mqtt publish -broker "$SETTING_BROKER" -qos 1 "shellies/$ARG_PLUG/relay/0/command" "$ARG_STATE"
```

### Modbus TCP

`$UNIDASH_BIN modbus read [flags] HOST[:502]` reads coils, discrete inputs, holding or input registers (`-kind coil`,
`discrete`, `holding` or `input`; default `holding`) from `-address` and prints one line per value:

```json
{"address": 100, "value": 230.1}
```

`-address` is 0 to 65535, as sent: manuals often count from 1, or from 40001 for holding registers, so register 40001
is address 0. `-count` is how many values (default 1). Registers hold `-type` values: `u16` (default), `s16`, `u32`,
`s32`, `u64`, `s64`, `f32`, `f64`, or `string` (`-count` registers, 2 characters each, trailing spaces and zeros cut).
Values over 16 bits take 2 or 4 registers, high word first unless `-word-order little`, and each register has its high
byte first unless `-byte-order little`; the device's manual says which (floats with their words swapped are common).
`-scale 0.1` multiplies what's read, so a register of 2301 decivolts reads `230.1`. A float a meter sends as NaN, for
a reading it doesn't have, is `null`. Coils and discrete inputs are `true` or `false`. A read takes up to 125 registers
or 2000 bits, as Modbus allows.

`$UNIDASH_BIN modbus write [flags] HOST[:502] VALUE...` writes coils (`-kind coil`: `1`, `0`, `on`, `off`, `true` or
`false`) or holding registers (the default: values of `-type`, divided by `-scale`) from `-address`: one with the
function for one, several with the function for several, and `-multiple` writes one with the function for several,
which some devices insist on. It prints nothing and exits 0 once the device confirms the write.

Both take `-unit` (1: the device behind a gateway), `-timeout` (3s to connect, and for each answer) and `-retries` (1:
asked again on a new connection when no answer comes). A device's refusal shows as its exception, explained, like
`the device answered exception 2, illegal data address: …`, and isn't asked again.

### SNMP

`$UNIDASH_BIN snmp get|walk|set [flags] HOST[:161] …` asks an SNMP agent: `get OID…` the values of numeric OIDs,
`walk [OID]` every value below one (default `1.3.6.1.2.1`, all of MIB-2), and `set OID TYPE VALUE…` changes values
and prints what the agent answers. Set's types are `int`, `uint`, `counter`, `timeticks`, `ip`, `oid`, `string` and
`hex`, or Net-SNMP's letters `i`, `u`, `c`, `t`, `a`, `o`, `s` and `x`. Each value is a line, with its type:

```json
{"oid": "1.3.6.1.2.1.1.3.0", "type": "timeticks", "value": 123456}
{"oid": "1.3.6.1.2.1.2.2.1.6.1", "type": "octets", "hex": "001122334455"}
```

Types are `int`, `octets` (text as `value`, or `hex` when it isn't text, like a MAC address), `oid`, `ip`,
`counter32`, `gauge32`, `timeticks` (hundredths of a second), `counter64`, `opaque` (as `hex`), `null`, and
`nosuchobject`, `nosuchinstance` or `endofmibview` for what the agent doesn't have. With `table` columns `oid` and
`value`, and `"history": {"key": ["oid"]}`, each OID keeps its own history.

`-v` is `1`, `2c` (default) or `3`. v1 and v2c send the community in `$SETTING_COMMUNITY` (default `public`). v3 logs in
as `-user` (default `$SETTING_USER`) with the passwords in `$SETTING_AUTH_PASSWORD` and `$SETTING_PRIV_PASSWORD`, 8
characters at least: `-auth` is `MD5`, `SHA` (default), `SHA224`, `SHA256`, `SHA384` or `SHA512`, `-priv` is `DES` or
`AES` (default; AES-128), and `-level` is `noAuthNoPriv`, `authNoPriv` or `authPriv`, by default as the passwords
given. It finds the agent's engine id and clock by itself; `-context` names a context. A walk asks `-max-repetitions`
(10) values at once on v2c and v3, one at a time on v1. `-timeout` (2s) and `-retries` (1) bound each request. What
goes wrong is said plainly: the agent's error (`noSuchName for 1.3.6.1…`, `notWritable`), a v3 user it doesn't know,
a wrong digest (check the auth protocol and password) or what it couldn't decrypt (the privacy ones).

`$UNIDASH_BIN receive snmptrap [-listen :1162]` prints the traps sent to it, one line each:

```json
{"time": "2026-11-17T10:00:00Z", "from": "10.0.0.9", "version": "2c", "type": "trap", "trap_oid": "1.3.6.1.6.3.1.1.5.3",
 "uptime": 4200, "vars": [{"oid": "1.3.6.1.2.1.2.2.1.1.3", "type": "int", "value": 3}]}
```

v1 traps add `enterprise`, `agent`, `generic` and `specific`, with their `trap_oid` made as for v2 (RFC 3584). v2c
informs print with `"type": "inform"` and are answered, so the sender stops sending them again. It takes every
community, or only those in `$SETTING_COMMUNITY`, separated by commas. v3 traps come from the users in
`$SETTING_USERS` or a file given with `-users`, one a line: the name, then the auth protocol and password, then the
privacy protocol and password (passwords without spaces), like `nms SHA256 auth-password AES priv-password`. Each
must send at its level; its traps are checked and decrypted with its keys for the sender's engine id, and one older
than the latest from that engine is refused as a replay. v3 informs aren't taken. Port 162, the usual one, needs root:
point devices at 1162, or forward the port. What it can't take is said in the source's log, at most once a minute;
who may send is up to a firewall or the listen address.

## Checking and testing

`unidash module check [-strict] DIR...` reads each module without running it, by the rules the server loads modules
with (a module with an error there doesn't load) and an author's: keys `module.json` doesn't have (errors from
`"api": 1` on, warnings before), texts and sizes the server would cut, layout options and paths (what a chart draws
should be a number column of its tables, a button's action one of its actions, an `opt.` one of the widget's options
or choices, a `where` or `each` one of the history's keys), options and choices, tables from arrays, `run`'s `#!` line (no carriage
return, an interpreter that's there and listed in `requires`) and the scripts it names, what `widget.js` exports and
imports (only `widget.js` itself is served), custom elements (their names, params and uses, that `elements.js` exports
the script ones and imports nothing, and that each is used), and `module.sig` when there is one. Each line names the file and the key;
it exits with 1 on an error, and with `-strict` on a warning too.

`unidash module test DIR` runs the module as the server or an agent would: its settings as `SETTING_*`,
`UNIDASH_ROLE`, a fresh `UNIDASH_STATE`, and `UNIDASH_URL` and `UNIDASH_TOKEN` pointing at a small stand-in for the
API with its own feed (what it printed so far), its own actions, empty history and query answers, and a stream with
nothing new; other feeds answer 404. It checks what it printed: messages fit its tables, or are log lines with a time
and level UniDash reads, or spans and profiles the log store takes; its layouts' paths are in them; it stops within 3
seconds of SIGTERM. It lists the API calls it made, draws its widgets into `preview.png` as a report would (with
their options' and choices' defaults, and the history of each key's values), and runs the cases in `test.json`.

| Flag | |
|---|---|
| `-settings k=v,...` | its settings; a comma not followed by `key=` stays in the value |
| `-for 5s` | how long it runs; a script that exits ends sooner |
| `-action NAME -args k=v,...` | presses an action after its first message, and shows its answer |
| `-role server` or `agent` | where it runs; by default the server, unless it runs on agents only |
| `-preview FILE`, `-pdf` | where the preview goes (default `preview.png` in the current folder, `''` for none), and a PDF beside it |
| `-v`, `-strict` | print every message; fail on warnings too |

`test.json` holds cases:

```json
{
  "cases": [
    { "name": "prints the load", "settings": { "every": "1" }, "for": "5s",
      "expect": { "fields": ["load5"], "values": { "state": "ok" }, "match": { "load": "^[0-9.]+$" } } },
    { "name": "says hello", "action": "hello", "args": { "name": "test" }, "expect": { "output": "^Hello, test!$" } },
    { "name": "refuses a bad address", "role": "agent", "action": "check", "args": { "mac": "nope" }, "expect": { "error": "bad MAC" } }
  ]
}
```

A top-level `"settings"` in `test.json` is what the run before the cases, and the preview, use when `-settings` gives
none, for a module that can't run without some (a city to forecast).

Each case runs the module afresh with its own `settings` (the flags' don't apply), `role` and `action`, pressed with
`args` after its first message, `pushes` sent to it as devices would ([Pushes from devices](#pushes-from-devices)),
and `records`, rows of its records tables as it starts (`{"checks": [{"id": "c1", "url": "https://example.com"}]}`). It passes once its expectations hold, and fails if they don't within `for` (default
10s): `fields` are paths some message has, `values` paths some message has with that value, `match` paths whose value,
as text, matches a regular expression; with an action that returns json, they look at its answer instead. `output` is
a regular expression the action's output matches, and `error` one its error matches: the action's, or in a case
without one the run's, which must then fail. `records` is how many rows each of its tables has (`{"checks": 2}`), and
`deleted` the moved settings it took away (`["checks"]`). A failed run or action, or a message the server wouldn't save, fails the
case unless `error` expects it. Unknown keys are errors, so a misspelled expectation can't pass unnoticed.

**A stand-in socket**: for a module that talks to a local API on a unix socket, like Docker's, `"socket"` (top-level,
for every case and the run before them, or a case's own) maps `"METHOD /path"` to the JSON it answers with 200, or
`null` for 204; a `*` in the path stands for one part of it (`"GET /containers/*/json"`), the query is ignored, and
anything else gets 404 with `{"message"}`. `{socket}` in settings is the socket's path:
`{ "settings": { "socket": "{socket}" }, "socket": { "GET /containers/json": [] } }`. See the `docker` module's
`test.json`.

## Installing, approving and publishing

On each machine that should run it, as root:

```bash
sudo unidash module install ./load
```

It copies the module first, then shows what it can do and needs, asks, moves the copy into
`/usr/local/lib/unidash/modules`, approves it and restarts UniDash there. The approval records a hash of the copy's
files: a module whose files change afterwards is blocked until it's installed again (or approved again with
`sudo unidash policy update`). A module may hold only folders and plain files: **a symlink is refused**, since an
approval couldn't pin the file it points to. A `widget.js` shows as `can: widget.js high`: it runs in every viewer's
browser with their permissions, whatever the capabilities say; an `elements.js` likewise. The README's
[Installing modules](../README.md#installing-modules) has the details.

If the module has the `power` capability and runs on agents, installing it adds the agent's sudo rule for shutting down
and restarting; if it requires `journalctl`, the service's user joins the `systemd-journal` group. Neither exists
otherwise. A module a catalog or a roll-out installs gets them once root runs `sudo unidash policy privileges` there.

Or, without logging in to each machine: publish modules in a **catalog** (a git repository with a `catalog.json`),
sign them with `unidash catalog sign`, install them on the server from *Server settings → Modules*, and roll them
out to agents from the *Fleet* page. Each machine still decides: it runs a module only if root approved its files
there or trusts the key it's signed with (`unidash policy trust`). Agents take roll-outs only over HTTPS, and not a
version older than the one they run (unless `sudo unidash policy downgrades allow`). On a machine whose policy is off,
nothing is checked: it runs what the server sends. *Uninstall…* takes a catalog's module off the server again, and an
uninstall roll-out off agents; what root installed on a machine stays. See [catalog.md](catalog.md).

`widget.js` and report layouts are served by the server, from its own copy of the module. So a module that only runs
on agents still needs installing on the server (by root, or from a catalog) for its widget to show; the server doesn't
run it. Without it, its cards show the latest message as a table.

Before publishing a module:

- Declare honest `capabilities`: people decide whether to install it from them.
- Call the API with `"$UNIDASH_BIN" api`, never with the token on a command line.
- List every program it needs in `requires`.
- Give each setting a hint that says what an empty value means.
- Give buttons that are hard to undo `"confirm": true`.
- Check its widgets at their `min` size, at a large size, on a phone, and in a light theme (Daylight).
- Bump `version` when anything changes, and sign it again if you publish it in a catalog: a signature covers the
  version and every file.

The [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) repository has complete examples: `system` (a
stdlib Go collector in the module, options and choices, history by key), `power` (actions, a panel source), `weather`
(a Go collector that keeps the last forecast through network failures, places as records with a place field, the
layout choices bar), `logs` (the shared log view, all machines in
one card), `netmap` (records, a network graph edited on the dashboard), `scheduler` (records edited with forms, tabs,
an engine built into `unidash`), `notify` (channels as records, secrets kept apart, a moved setting), `prometheus`,
`influxdb` and `jsonapi` (queries as records, polled into history), `sql` (an engine built into `unidash`, MySQL's
protocol by hand), `otlp`, `zipkin`, `jaeger` and `pyroscope` (receivers that keep what they take in as records),
`probe` (records edited with a form whose choice picks the kind of check, read live) and `load` (scenarios as records,
live charts from a timeline in each message, past runs kept as records; both engines are built into `unidash`, see
[docs/checks.md](checks.md)).
