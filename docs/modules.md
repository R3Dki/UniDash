# Making modules

Everything a dashboard shows comes from a module: a small program that prints JSON, with an optional widget that
draws it. This guide covers how modules work, how to write one, and how to give it widgets.

- [How a module works](#how-a-module-works)
- [A first module](#a-first-module)
- [The run script](#the-run-script)
- [module.json](#modulejson)
- [Widgets](#widgets)
- [Sizes and scaling](#sizes-and-scaling)
- [Standard UI elements](#standard-ui-elements)
- [Report layouts](#report-layouts)
- [Talking to UniDash](#talking-to-unidash)
- [History tables](#history-tables)
- [Log modules](#log-modules)
- [Installing, approving and publishing](#installing-approving-and-publishing)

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
  *Server settings → Agents → Configure*.

Each running copy is a **feed**: `server/<source>` or `<agent>/<module>`. `*/<module>` is every machine's copy
merged, for widgets like the logs that show all machines together.

What happens to a message:

1. `run` prints a line of JSON.
2. The agent (or the server, for a server source) sends it to the server at once.
3. The server keeps the last few (`keep`) for widgets that open later, saves it to the module's history table if it
   declares one, and sends it to every open dashboard with a widget for that feed.
4. In the browser, the widget's `push(data, feed)` draws it.

Buttons go the other way: a widget calls `this.act('shutdown')`, the server checks the viewer may press it, and runs
`run shutdown` where the feed lives. What it prints comes back as a notice.

Each machine only runs modules that root approved there (see
[Installing](#installing-approving-and-publishing)), so nothing in the web interface can add or change a script.

## A first module

A module that reports the load average every few seconds, with a widget that shows it as a gauge.

`modules/load/run` (make it executable with `chmod +x run`):

```sh
#!/bin/sh
while :; do
	echo "{\"load\": $(cut -d' ' -f1 /proc/loadavg)}"
	sleep "${SETTING_EVERY:-5}"
done
```

`modules/load/module.json`:

```json
{
  "name": "Load",
  "version": "1.0.0",
  "capabilities": ["read"],
  "size": [3, 2],
  "min": [2, 2],
  "scale": "zoom",
  "settings": [{ "key": "every", "label": "Seconds between updates", "hint": "Default 5" }],
  "table": { "load": "real" }
}
```

`modules/load/widget.js`:

```js
import * as ui from '/static/ui.js';

export default class extends HTMLElement {
  connectedCallback() {
    this.gauge ||= ui.gauge(null, { label: 'Load', max: 8, warn: 4, bad: 6 });
    this.replaceChildren(this.gauge);
  }
  push(data) {
    this.gauge.set(data.load);
  }
}
```

To try it, point a local server at the folder that holds it. Without a policy file, modules aren't checked:

```bash
echo 'a-password' | unidash passwd -data ./data
```

```bash
unidash serve -data ./data -modules ./modules -policy ./no-policy.json -tls=false
```

Open it, log in as `admin`, add a server source with the Load module, then put its widget on a dashboard. Changes to
`widget.js` show when you reload the page; changes to `run` or `module.json` need the server restarted (or the agent,
for an agent's modules).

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
when the server has a public address (*Server settings → Login*).

## module.json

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

| Field | |
|---|---|
| `name`, `version`, `description` | shown when installing and in the widget list |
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
| `table`, `tables` | what its history saves (see [History tables](#history-tables)) |
| `history` | `{"key": ["check"]}`: text columns whose values keep points of their own as history is averaged (see [Keys](#history-tables)) |
| `logs` | its messages are log lines, kept in the log store (see [Log modules](#log-modules)); not with `table` |
| `traces`, `profiles` | it may print spans and profiles, kept in the log store too (see [Trace and profile modules](#trace-and-profile-modules)); not with `table` |
| `report` | what its widget shows in [reports](reports.md), drawn without a browser (see [Report layouts](#report-layouts)); also on each of `widgets` |

`capabilities` says what the module does, from this list: `read` (only reports data), `network` (contacts other hosts), `power` (wakes, shuts down or restarts machines), `control` (changes the machine: services, files, settings), `shell` (runs any command or opens a terminal) and `remote-desktop` (sees the screen or sends input). People see them before installing. Without the field, a module counts as `read`, or `control` if it has actions. `requires` lists programs it needs on the PATH; if one is missing, the module is blocked and says which. `depends` lists modules it needs on the same machine (see [Installing](#installing-approving-and-publishing)).

`keep`: after a restart, the kept messages come back from the module's history table, so keys that aren't columns
are missing until the next message.

**Settings**: `key` (lowercase letters, digits and `_`), `label`, `hint`, `required`, and `secret` (never sent back
to the browser), `options` (a list to choose from; empty means the first), `role` (`server` or `agent`: only shown,
and only passed to the script, in that place) and `lines` (a box for several lines).

**Actions**: `name`, `label`, `confirm` (asks first), `hidden` (no button; for other modules to call through the
API) and `returns: "json"` (its output is data for the widget, checked to be JSON, not a message to show: all of
standard output, up to 2 MB, with standard error kept apart for errors; printing `{"error": "…"}` and exiting non-zero
makes that text the error). `cache` (seconds, up to 3600) is for data actions that only read, like a data source's
`query`: an answer is reused that long for the same arguments, so a dashboard on many screens asks once per refresh,
and pressing it isn't written to the audit log, since panels run it on every refresh. Users can be allowed or denied each action one by one under *Server settings → Users*.

## Widgets

`widget.js` exports a [custom element](https://developer.mozilla.org/docs/Web/API/Web_components/Using_custom_elements)
class. UniDash defines it as a tag (`w-<module>`) and puts one in each card that shows the module. Without a
`widget.js`, the card shows the latest message as a table.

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
with the dashboard and travel with its export. Give the class a `static editor(options)` that returns an element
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
influxdb and jsonapi modules in UniDash-Modules are examples.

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
- `size`, `min` and `scale` default to the module's own.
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
| Maps and graphs | `worldMap(data, { links, flow, view, zoom, highlight, detail })` (countries lit up by value, or points at `{ lat, lon }`, with animated links between countries or points; zoom with the wheel, pinch or `zoomTo('europe' \| 'IT' \| [lon0, lat0, lon1, lat1])`, or keep it static; hover shows the value and its share of the total; [options below](#world-maps)) · `sankey(links, { nodes, columns })` (flows from sources to targets) · `treemap(items, { color, other })` (parts of a whole, nested in groups, or colored by value; click a group to open it) · `network({ nodes, links })` (services and the calls between them, with stats and flowing dots) · `chart3d(data, { type })` (3D `bars`, `surface` or `scatter`; drag to turn) · `logs(lines, { numbers, wrap })` (a log viewer: colors by level, filters, search, follow, download, and a larger live view) |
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

`worldMap(data, options)` lights up countries by value (`{ IT: 120 }`), or glows at points (`[{ lat, lon, value, label }]`, or `at: 'IT'`), with arcs between places in `links: [{ from, to, value, label }]`. Colors are any CSS color or a tone (`accent`, `good`, `warn`, `bad`, `neutral`); anything left out follows the theme.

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
| others | `detail` (a larger view), `legend` (`false`, or names: `{ points: 'Cities', links: 'Traffic' }`), `onclick(item)`, `unit`, `digits`, `height`, `label`, `shapes`, `note`, `antarctica` |

### World map borders

`web/world.json` is `countries-110m.json` from the [world-atlas](https://github.com/topojson/world-atlas) package, made from [Natural Earth](https://www.naturalearthdata.com)'s public domain data. Replace it with any TopoJSON or GeoJSON of countries with ISO ids for more detail. Without it, `worldMap` falls back to a simplified hand-drawn world where regions are continents.

## Report layouts

[Reports](reports.md) are drawn by UniDash itself, without a browser, so a `widget.js` can't draw them. Instead,
`module.json` says what the widget shows with `"report"`: a list of elements, top to bottom in its card, named and
set like the [standard UI elements](#standard-ui-elements) (the same names and options, as JSON):

```json
"report": [
  { "element": "bar", "label": "CPU", "value": "cpu", "detail": "{cpu|0}% · load {load.0}", "warn": 70, "bad": 90 },
  { "element": "bar", "label": "Memory", "value": "mem", "detail": "{memUsed|kb} / {memTotal|kb}" },
  { "element": "keyValue", "items": [["CPU", "{temps.cpu|0}°C"], ["GPU", "{temps.gpu|0}°C"]], "when": "temps" },
  { "element": "chart", "series": [{ "key": "cpu", "label": "CPU" }, { "key": "mem", "label": "Memory" }], "unit": "%", "min": 0, "max": 100 },
  { "element": "row", "items": [{ "element": "text", "text": "{host}", "muted": true }, { "element": "text", "text": "up {uptime|duration}", "muted": true }] }
]
```

With several widgets, each in `widgets` can have its own `"report"`; one without uses the module's. A module without
any shows its latest message as a table, and a log module its kept lines.

**Data** comes from the feed as the report's dashboard has it, for the report's time range:

- `"value"` is a path into the feed's latest message: `"cpu"`, `"temps.cpu"`, `"load.0"` (an array's first item).
- Text options (`text`, `label`, `detail`, `sub`, `unit` and the values in `items`) fill in `{path}` from the latest
  message, with an optional format after `|`: a number of decimals (`{cpu|0}`), `bytes` or `kb` (a size in bytes or
  kibibytes, written as `1.5 GB`), `duration` (seconds, as `3d 4h`), `time` (Unix seconds or milliseconds, or ISO
  text, as a date and time), `day` (the same, as a weekday: `Mon`), `upper`, `series` (a series' labels as data
  sources name it: `name{host="desk"}`). A missing value is `—`.
- `chart`, `sparkline`, `statusHistory` and `histogram` read their keys from the feed's **history** over the range
  (the fields its `table` saves, like `cpu` or `temps.cpu`), or, without history, from the kept messages;
  `stateTimeline` reads the kept messages, a state as long as it lasts.
- `"map"` turns a value into text and `"tones"` into a tone: `{ "true": "On", "false": "Off", "*": "Unknown" }`,
  a range of numbers as `"45-48"`, `*` for any other value (indicator, badge, stat, text, a table's column, a list
  item's `tones`).
- `"when": "path"` draws the element only when that value is there (not missing, empty or `false`).
- Lists: `table` and `list` take `"rows": "containers"`, a path to an array of objects, or `"rows": "*"`: the kept
  messages, newest first (with `"unique": "labels"`, only the newest of each value there: each series); table
  columns are `{ "key", "label", "unit", "format", "type", "map" }` (`format` as after `|` above; `type: "check"` or `"badge"`), a list's
  `"item"` is `{ "label", "sub", "value", "tone" }` with `{key}` placeholders from each object. A table can instead
  take a path to an array for each column, `{ "label": "High", "value": "daily.max", "unit": "°" }`: row *i* has item
  *i* of each.
- `logs` shows the kept log lines (`{ ts, line, level, labels }`), with `"source"` naming the label shown before each
  line, like `"container"`.

**Elements**: `text`, `label`, `stat`, `bar`, `stackedBar` (`parts: [{ label, value, tone }]`, values as paths),
`gauge`, `indicator`, `badge`, `keyValue` (`items`: `[label, text]` pairs, in their order, or an object of them, in
alphabetical order; or `value`: a path to an object in the message, its keys in alphabetical order, its values with
`format` and `unit`), `table`, `list`,
`chart` (`series`, `type`, `stacked`, `unit`, `min`, `max`, `zones`, `warn`, `bad`, `curve`, `legend`), `sparkline`,
`columns` (`value` and `labels`: paths to arrays), `logs`, `markdown`, `stateTimeline` (`value` and `states`),
`statusHistory`, `histogram`, `worldMap` (`value`: a path to `{ "IT": 12 }` or to points `[{ lat, lon, value }]`;
drawn simplified), `flame` (`value`: a path to a flame graph's JSON), `alertList` (`rows`), `divider`, `empty`, and
`row`, `col` and `grid` (`n` columns) holding more in `"items"`.

**Sizes**: text, values, bars and gauges take the height they need; charts, tables, lists, logs, timelines,
histograms, maps and flame graphs share what's left of the card, unless `"height"` says how many pixels (at the
dashboard's scale). An element that doesn't fit is cut at the card's edge; a table or list says how many rows it left
out.

## Talking to UniDash

A module can fetch any feed's latest data, or trigger a fresh reading, through the API. It gets `$UNIDASH_URL` and `$UNIDASH_TOKEN` for this:

```sh
curl -H "Authorization: Bearer $UNIDASH_TOKEN" "$UNIDASH_URL/api/feeds/gaming-pc/system"
curl -X POST -H "Authorization: Bearer $UNIDASH_TOKEN" "$UNIDASH_URL/api/feeds/server/weather/refresh"
```

`GET $UNIDASH_URL/api/feeds` lists every feed. To run another module's action with data, send it as JSON; it arrives as `ARG_MAC` and so on:

```sh
curl -X POST -H "Authorization: Bearer $UNIDASH_TOKEN" -H 'Content-Type: application/json' \
  -d '{"args":{"mac":"aa:bb:cc:dd:ee:ff"}}' "$UNIDASH_URL/api/feeds/desk/power/actions/check"
```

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

It's the same as reading `$UNIDASH_URL/api/stream?feeds=desk/system,*/logs` with the token. Lines like `{"f":...,"off":true,"e":"..."}` say a feed went offline or started failing.

### Keeping things

A module gets `$UNIDASH_STATE`, a private folder of its own, for whatever it keeps between runs (the scheduler keeps its last runs there, the journal where it stopped reading). A server source's is in the server's data directory; it lasts through restarts of the source and the server, and goes when the source is removed. In a cluster it moves with the source: the instance running it copies the folder to the database when its files change (it looks every second, and copies only the files that changed) and once the source has stopped, and the next instance writes it back before starting the source. So write it often enough that losing the last second is fine, and keep it under 64 MB (*Largest source folder copied* under Settings → Cluster): a bigger folder isn't copied, and an instance the source moves to starts with what it last got of it. On an agent it's in the agent's state folder (`/var/lib/unidash-agent/modules/<module>`), when the agent runs as a service; check that it's set before using it.

### Reading history

`GET $UNIDASH_URL/api/history?feed=desk/system&from=<unix time>&to=<unix time>&points=300&fields=cpu` returns the feed's numbers in about that many points, each field as `[average, lowest, highest, readings]`, and `fields`: every number its recent rows have (rows of several shapes, like the probe's checks, each fill their own) and its averaged points. Without `fields=`, it gives all of them.

### What a module may do

each server source gets its own `$UNIDASH_TOKEN`. With *Runs as* set to a user in the source's settings, it may read and press only what that user may; without it, it has full access. Either way, what it presses is recorded in the audit log. With [organizations](organizations.md) on, a source and its token belong to the organization it was made in: it reads, queries, follows and presses only that organization's feeds, and *Runs as* must be one of its members. Its queries count against the organization's [limits](organizations.md#limits); a query over one answers *429* (or *400* for its range) saying which. Agents' modules can read and refresh feeds as long as the *Rules* allow it, but not press buttons, and never read the audit feed `server/audit`. A module named `audit` is admin-only for the same reason.

## History tables

A module that declares a `table` has every message saved, so it survives restarts and can be charted. Each column is a
key of its messages, or a path into them (`temps.cpu`, `load.0` for the first of a list), with its type: `int` (whole
numbers), `real` (decimals), `text` or `bool`. The time and the feed are added on their own.

- Every column can be empty: a message without that key leaves it so.
- Types are enforced: a message with `"load": "n/a"` is still shown but not saved, and the widget says why until a
  message is saved again.
- Keys that aren't columns are shown but not saved, so a module can send more than it keeps, like the weather forecast.
- A module without a table isn't saved at all.
- `tables` adds more tables, named `<module>/<name>` (`load/disks`); a message goes to one by naming it in its `"table"`
  key, and to `table` otherwise. Their fields are named apart in charts (`disks/used`) and queries (`disks_used`), so
  they never mix with the main table's.
- A new version can add columns; columns it no longer declares keep their data. A column whose type changes loses its
  saved values (a migrator is planned), so update every machine together when a type changes.

**Keys**: as history ages, its rows are averaged into points, one per feed and field every 5 minutes, then every
hour. A module whose rows are about several things, like the probe's checks, names the text columns that tell them
apart, and each value keeps its own points:

```json
"history": { "key": ["check"] }
```

Up to 4 text columns of its tables (a table without one ignores it). Queries then filter and group on them for as long
as history is kept (`{feed="desk/probe"} | check="site"`, `… by (check)`, `sum by (check) (…)`), while `/api/history` still averages all of
them into each field, as it does the rows. A manifest without `history` leaves the keys as they were, so machines
still running an older version don't undo them; `"key": []` removes them. Points averaged before a key was declared
stay as they were.

How long history is kept, and how it's compressed as it ages, is set in *Server settings → History* (see the
[README](../README.md#history-and-backups)), or for an organization with settings of its own in *Organization
settings → History* (see [Organizations](organizations.md#history-and-deleting-log-lines)).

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

**Ready-made readers**: `$UNIDASH_BIN tail [-state DIR] [-multiline REGEX] [-from end|start] GLOB...` follows log files for a module: globs with `**`, new files within 5 seconds, rotation by rename or copy-truncate, and multi-line entries (a line matching REGEX starts one; it's sent on the next start or after 2 seconds with nothing new). It prints `{"ts", "line", "labels": {"file": …}}` per entry and keeps each file's position in DIR/positions.json (default `$UNIDASH_STATE`). `$UNIDASH_BIN docker-logs [-socket PATH] [-state DIR] [-since 1h]` follows every running Docker or Podman container through the API socket (default `$DOCKER_HOST`, else the first that exists of `/var/run/docker.sock`, `$XDG_RUNTIME_DIR/docker.sock`, `~/.docker/run/docker.sock`, `~/.docker/desktop/docker.sock`, `$XDG_RUNTIME_DIR/podman/podman.sock` and `/run/podman/podman.sock`), picking up ones that start, even ones already gone by then, and prints `{"ts", "line", "labels": {"container", "image", "compose_project", "compose_service", "stream"}}` with Docker's own times, keeping each container's last time in DIR/containers.json until it's removed, so restarts neither repeat lines nor miss ones written meanwhile, even by containers that stopped meanwhile. The `files` and `docker` modules wrap them.

**Receivers**: `$UNIDASH_BIN receive syslog|loki|otlp|zipkin|jaeger|pyroscope` listens on its own ports and prints what it gets as log lines, spans as `{"spans": […]}` or profiles as `{"profiles": […]}`, for server sources that take logs, traces and profiles pushed from elsewhere (the `syslog`, `loki`, `otlp`, `zipkin`, `jaeger` and `pyroscope` modules). `syslog` takes RFC 5424 and BSD syslog over UDP and TCP (`:5514`); `loki` takes Loki pushes, JSON or protobuf (`POST /loki/api/v1/push`, `:3100`), so Promtail, Alloy, Fluent Bit, Vector and Docker's Loki driver can send to it; `otlp` takes OpenTelemetry logs and traces over HTTP, protobuf or JSON (`POST /v1/logs`, `POST /v1/traces`, `:4318`), and over gRPC (`-grpc :4317`), and profiles (`POST /v1development/profiles` and `/v1/profiles`, and gRPC; see [docs/profiles.md](profiles.md#getting-profiles-in)); `zipkin` takes Zipkin spans (`POST /api/v2/spans`, JSON or protobuf, and `/api/v1/spans`, JSON, `:9411`); `jaeger` takes Jaeger's Thrift over HTTP (`POST /api/traces`, `:14268`) and from clients over UDP (`-compact :6831`, `-binary :6832`), and agents' gRPC (`-grpc :14250`); `pyroscope` takes Pyroscope's pushes (`POST /ingest`, pprof, Java Flight Recorder recordings or folded stacks, and Connect's `push.v1.PusherService/Push` from Alloy, `:4040`). `off` turns one of those extra ports off. Bodies may be gzipped, and OTLP ones snappy too; gRPC messages gzipped. Flags: `-listen ADDR`, `-labels a,b,c` (log labels kept; the rest become fields), `-key KEY` (or `$SETTING_KEY`: HTTP and gRPC clients must send it as a bearer token or basic-auth password) and `-tls-cert`/`-tls-key` (HTTP and gRPC alike). Syslog and Jaeger's UDP ports have no key: limit who can send with a firewall or the listen address. The default addresses are all the machine's: senders in containers on Docker Engine come from the bridge (`host.docker.internal` with `--add-host=host.docker.internal:host-gateway`), so `-listen 127.0.0.1:…` shuts them out.

**Shaping lines on the machine**: `$UNIDASH_BIN pipe [-config FILE | -stages JSON]` (default `$SETTING_PIPELINE`; empty passes lines through) reads entries, `{"lines": […]}` batches or text on stdin, runs them through a list of stages in order and prints what's left at once; unchanged entries go out as they came. Parse into fields with `{"json": {}}` (or `{"fields": ["a", "b.c"]}`; nested keys joined with `_`), `{"logfmt": {}}` or `{"regex": "(?P<status>\\d{3})"}`; set the level and time from a field with `{"level": "lvl"}` and `{"time": {"field": "t", "format": "rfc3339|unix|unixms|2006-01-02 15:04:05"}}`; `{"labels": ["service"]}` moves fields to labels (declare them in `logs.labels` too, or they're stored as fields). `{"drop": M}`, `{"keep": M}` and `{"sample": {"rate": 0.1, "match": M}}` filter, with M as `{"line": "regex", "field": {"level": "debug|trace"}}`. `{"redact": {"builtin": true, "patterns": […], "replace": "***", "emails": true}}` hides passwords, tokens, API and AWS keys, Authorization headers, private keys and card numbers. `{"limit": {"rate": 1000, "burst": 2000, "by": "labels.service"}}` drops lines over the rate and warns `pipe: dropped N lines over the limit` once a minute. `{"template": "{{.fields.method}} {{.fields.path}}"}` rewrites the line, and `{"multiline": {"start": "^\\d{4}-", "wait": "2s"}}` joins continuation lines. A bad config stops it at start, naming the stage:

```sh
"$UNIDASH_BIN" tail /var/log/myapp/*.log | "$UNIDASH_BIN" pipe -stages "$SETTING_PIPELINE"
```

with a `pipeline` setting (`"lines": true`) such as `[{"logfmt": {}}, {"labels": ["service"]}, {"drop": {"field": {"level": "debug"}}}, {"redact": {"builtin": true}}]`.

**Keeping its place**: a module that reads from a source with a position, like the journal or a file, should save it
in `$UNIDASH_STATE` and carry on from there when it starts again (the `logs` module uses `journalctl --cursor-file`),
so a restart neither repeats nor misses lines.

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
Widgets don't get spans or profiles, only how many came in each message: `{"spans": 12, "t": <unix ms>}` or `{"profiles": 1, "t": …}`. Ask `/api/spans/search?feed=<feed>` for a source's traces (see [traces.md](traces.md)).

**Nothing is lost on the way**: agents keep the messages of modules with `traces` or `profiles` on their disk until the
server says they're saved, as they do log lines. (Agents older than the server's traces and profiles keep only log
modules' messages that way; update them too.)

## Installing, approving and publishing

On each machine that should run it, as root:

```bash
sudo unidash module install ./load
```

It shows what the module can do and needs, asks, copies it into `/usr/local/lib/unidash/modules`, approves it and
restarts UniDash there. The approval records a hash of the module's files: a module whose files change afterwards is
blocked until it's installed again (or approved again with `sudo unidash policy update`). The README's
[Installing modules](../README.md#installing-modules) has the details.

Or, without logging in to each machine: publish modules in a **catalog** (a git repository with a `catalog.json`),
sign them with `unidash catalog sign`, install them on the server from *Server settings → Modules*, and roll them
out to agents from the *Fleet* page. Each machine still decides: it runs a module only if root approved its files
there or trusts the key it's signed with (`unidash policy trust`). See [catalog.md](catalog.md).

`widget.js` and report layouts are served by the server, from its own copy of the module. So a module that only runs
on agents still needs installing on the server (by root, or from a catalog) for its widget to show; the server doesn't
run it. Without it, its cards show the latest message as a table.

Before publishing a module:

- Declare honest `capabilities`: people decide whether to install it from them.
- List every program it needs in `requires`.
- Give each setting a hint that says what an empty value means.
- Give buttons that are hard to undo `"confirm": true`.
- Check its widgets at their `min` size, at a large size, on a phone, and in a light theme (Daylight).
- Bump `version` when anything changes, and sign it again if you publish it in a catalog: a signature covers the
  version and every file.

The [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) repository has complete examples: `system` (two
widgets, zoom and fill), `power` (actions), `logs` (all machines in one widget), `weather` (a script that exits) and
`scheduler` (an editor in the widget), `probe` (a widget comparing several machines) and `load` (actions that
start and stop a run of its long-running script; both run engines built into `unidash`, see [docs/checks.md](checks.md)).
