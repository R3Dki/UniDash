# Dashboards

A dashboard is a page of widgets on a grid. Each widget shows one feed, live, through one of its module's widgets.
UniDash can have any number of dashboards, each with its own layout, look and sharing.

- [The pieces](#the-pieces)
- [Getting around](#getting-around)
- [Editing](#editing)
- [The grid](#the-grid)
- [Settings and look](#settings-and-look)
- [Time range and variables](#time-range-and-variables)
- [Query panels](#query-panels)
- [Sharing](#sharing)
- [Versions](#versions)
- [Library widgets](#library-widgets)
- [Snapshots](#snapshots)
- [Playlists and wall screens](#playlists-and-wall-screens)
- [Export and import](#export-and-import)
- [Live data](#live-data)
- [On phones](#on-phones)
- [Exploring logs](#exploring-logs)
- [Where it's kept](#where-its-kept)

## The pieces

- **Module**: a program that makes data, installed on the server or on agents (see [Making modules](modules.md)).
- **Feed**: one running copy of a module. `server/<source>` runs on the server (*Server settings → Server sources*),
  `<agent>/<module>` runs on an agent, and `*/<module>` merges one module from every machine, like everyone's logs.
- **Widget**: a card on the grid that shows a feed. A module can offer several kinds of widget for the same data,
  like the system module's *Overview* and *CPU and memory* chart.
- **Dashboard**: a grid of widgets, with a name, a look and who may see it.

So a dashboard with a *CPU and memory* widget for `desk/system` shows the system module's chart, fed by the copy of
the system module running on the agent called `desk`.

## Getting around

The dashboard list is the home page, at `/` and always at `/dashboards`:

- **Folders**: dashboards are grouped by their folder (set in *Dashboard settings → General*), each with a heading
  that folds it away; the browser remembers which are folded. Those without a folder come last.
- **Search** by name, tag or folder (every word must match), and the **tag chips** narrow the list to dashboards with
  all the tags picked.
- **Stars**: the ☆ on a dashboard (it shows when you point at one) stars it for you: starred dashboards come first,
  under *Starred*, and first in the menu.
- **Home**: the ⌂ next to it makes it your home page: `/` then opens that dashboard instead of the list.
  *All dashboards and playlists* in the menu still opens the list; press ⌂ again to go back to the list as home.
- **Playlists** are listed below the dashboards (see [Playlists and wall screens](#playlists-and-wall-screens)).

Stars and home are per user, so visitors who aren't logged in don't get them.

On a dashboard, move the mouse (or tap) and the menu button shows at the bottom left: it lists your dashboards and
has *All dashboards and playlists*, *Edit this dashboard*, *Dashboard settings*, *Export this dashboard*,
*Explore*, *Assistant* (when it's [set up](assistant.md); Ctrl+/ on any page), *Server settings* (for admins; *Organization settings* for an organization's admins) and your
account. With [organizations](organizations.md) on, someone in several gets an *Organization* picker at the top.

Widgets work like any page: buttons, menus and charts respond to the mouse, touch and keyboard. Charts, graphs and
logs can have a ⤢ button that opens a larger view. A refresh button on a widget's title asks its module for a new reading, for
modules that read on a schedule.

Some widgets let each viewer choose what they show, like which disk or GPU: pickers at the widget's top, or behind
the small sliders button in its corner. Your choices are kept in this browser, for that card, and change nothing for
anyone else, so they work on public dashboards and wall screens too. They start from the card's options, which are
also what reports show.

## Editing

*Edit this dashboard* shows the grid's cells and a bar at the top. Nothing is saved until **Done**; **Cancel** throws
the changes away.

- **Add widget** opens the module list: every feed you may see, grouped by machine, with one tile per widget for
  modules with several. Drag a tile onto the grid, or press its **+** to put it in the first free spot. A tile's
  tooltip says what the widget shows. *Built in → Query panel* is a widget made from a query of the log store
  instead of a module, for anyone logged in. *Built in → Text* is a query panel that starts as
  [text](#query-panels), and *Built in → Dashboard list* links to the dashboards you may see, starred ones first,
  with a search box, tag chips and a star on each to star or unstar it; its options show only one tag's dashboards
  or only starred ones. Visitors who aren't logged in see a public dashboard's text and dashboard list (listing only
  public dashboards, without stars), but not its query panels. *Built in → Assistant* is a chat with the
  [assistant](assistant.md) about the dashboard, once a server admin has set it up. *Built in → Who's on call* shows who is on call
  now and next on each [on-call](oncall.md) schedule (or one its options pick) and how many pages are open. *Built in → SLO* shows one
  [SLO](slo.md): its SLI, its error budget left and whether it's burning; *Built in → Incidents* lists the open
  [incidents](incidents.md). *From the library* lists the [library widgets](#library-widgets) you may see.
- **Move** a widget by dragging it, and **resize** it by dragging its bottom right corner. It snaps to the cells and
  never overlaps another. With the keyboard: Tab to a widget, then the arrow keys move it and Shift+arrows resize it.
- **Edit** (the pencil on a widget) changes which feed it shows, which of the module's widgets shows it, and its
  title, and the widget's own options, if it has any: what it shows and how, like a style, the metrics in its chart
  or a disk picked from its feed's data. They're saved for this card only. Without a title it shows the widget's or the module's name.
  With [variables](#time-range-and-variables), the data can be one made of them, like `$host · System`, and the
  title can use them too (`CPU of $host`). **Apply and save to the library** also makes it a
  [library widget](#library-widgets), to use on other dashboards.
- **Remove** (the × on a widget) takes it off the dashboard.

Widgets can't be made smaller than their module allows (its minimum size), so they always have room to show their
data. Bigger is always fine: widgets adapt, by zooming, by charts filling the card, or by changing their layout,
depending on how the module made them.

## Network maps

A network map (a module's [network element](modules.md#network-maps), or anything drawn as one, like services and
their calls) is a graph of rings and lines you can move around in: the mouse wheel or **+** and **−** zoom, dragging
the empty space pans, **⌂** fits it all back, and the search button finds a node by its name or IP and zooms to it.
Names, addresses and numbers show as there's room for them, so zooming in shows more; pointing at a node or a link,
or tapping it, shows all it has. A switch with many hosts behind it shows them as one ring, "24 hosts", until you click
it; **Group again** closes them. Dragging a node moves it, for you only, until the page reloads.

Lines say how things are connected: a **straight** line is a cable, a **curved** one Wi-Fi, a dashed one a VPN, a
dotted one virtual. A **fainter** line is a guess: the module thinks it's a cable, or Wi-Fi, or that a device is behind
a switch, but nothing said so for sure. Pointing at a line says which, and whether it's a guess, and what's known of
it: the network map module adds the link's speed (a Wi-Fi link's sending rate) and its band (2.4 or 5 GHz) when something reports them
(a switch's port, or the machine itself through its agent). Dots run along the
busiest lines, faster for more traffic (still when your system asks for reduced motion). A theme sets how much
lines bend, their dashes, the dots and a glow ([Themes](themes.md#the-variables)).

**Views** are the same map laid out differently, like *Floor 1* and *Rack*: when there are several, pick one from the
list over the map (or in the widget's choices, when its module put the view there). Your pick is yours, like other
choices.

**Editing**, when the module allows it and you may change its records: press **Edit** over the map (it's a button, so
it works on touch screens too). While it's pressed:

- Drag a node to move it in this view; its place is saved for everyone.
- **Node** adds one (a name, its kind, an icon, an IP address and the feed it shows the data of). Click (or tap) a node
  to edit it, delete it, hide it in this view only, link it to another, or take away one of its links.
- **Link** joins two nodes, with the ports at each end and its kind (cable, Wi-Fi, VPN, virtual); for a network, put
  the node nearer the router *From* and the one plugged into it *To*. Click a link to change or remove it. A guessed link has **Confirm**, to say the guess is right; picking another kind and saving
  corrects it. Either way it's drawn as sure from then on, and the next scan leaves it so.
- **Put devices behind it…**, on a switch, access point, router or firewall, links the devices you tick to it, and
  their links to its gateway (and its other neighbours) move to it: for a switch the map found but can't see into.
  Unlinking one puts it back.
- **Add a node between…**, on a node with links, puts a new node in front of some of them: for a switch without an
  address (an unmanaged one, which no scan can find), click the router or switch it's plugged into, pick the devices
  plugged into it, and they move behind the new switch; deleting the switch puts them back. A device linked by hand
  loses the link the scan only guessed for it (to its gateway), so the map shows your wiring, not the guess.
- **Hidden** lists the nodes deleted or hidden in this view, to bring them back.
- The **⋯** menu makes a new view (starting from where the nodes are now), renames this one or deletes it (its nodes
  stay; their places in it go).

A node the module found by scanning stays deleted (it's kept, hidden, so the next scan doesn't bring it back), and what
you changed by hand stays as you set it. Others see your changes as you save them, and you see theirs, and a scan's,
without the map losing its zoom or what you're doing.

## The grid

The grid has 12 columns by default, as wide as the window, and rows 80 pixels tall, with 12 pixels between cells.
*Dashboard settings → Grid* changes them:

- **Columns**: 6, 8, 12, 16 or 24. Changing them scales every widget to keep its share of the width.
- **Row height** and **gap** in pixels.
- **Show the grid while editing**, the cells behind the widgets.

Sizes are in cells: a widget 4 × 3 is 4 columns wide and 3 rows tall. A module says how big its widgets start, and
how small they can go. Widgets that zoom with their card treat 12 columns and 80-pixel rows as normal, so on a
24-column grid they need twice as many columns to look the same.

## Settings and look

*Dashboard settings* (in the menu, or in the bar while editing) previews every change behind the panel. Outside edit
mode, **Done** saves at once; while editing, the settings are saved with the widgets.

- **Time and variables**: see [below](#time-range-and-variables).
- **General**: the name; *Anyone can view it without logging in*; *Viewers can use its buttons too*; for its
  owner and admins, *Who can see it*; its **folder** (up to 100 characters; it offers the folders already used) and
  its **tags** (up to 10, separated by commas, each up to 40 characters), which group and find it on the list.
- **Grid**: above.
- **Background**: a solid color, a gradient, an animated shader (twelve built in: aurora, waves, grain, silk, nebula,
  embers, fireflies, lava, caustics, topo, rain and synthwave, each from the two colors and the accent; or your own
  GLSL, which gets `u_time`, `u_res`, `u_seed` and the colors), an image, or a video. Uploaded images and videos can be
  up to 20 MB.
- **Style**: a theme that comes with UniDash (Midnight, the default, Daylight, Ember, Forest, Mono and more, some with
  moving wallpapers), a theme file (*Import…*, *Export*, *Template*: see [Themes](themes.md)), the accent color, *Widgets on cards* (off: widgets stand on the page's background, with no card behind them;
  while editing they still show a dashed outline to drag), card opacity, corner radius, card blur and font.
- **Versions**: its earlier versions, to compare and restore (see [below](#versions)).
- **Advanced**: the text and card colors, custom CSS for this dashboard, and *Delete dashboard*.

### Finding a setting

*Dashboard settings*, *Server settings* (or *Organization settings*) and the long forms (a source's or an agent's
module settings, a widget's options) have a search bar at the top. Type and only the sections, fields and list rows
that match stay; the matching words are marked. A section whose title matches stays whole. Case and accents don't
matter. `/` or Ctrl+F jumps to the bar, Esc clears it. Short forms have no bar.

## Time range and variables

The top of a dashboard has a picker for its **time range** (the last 15 minutes to 30 days, or *Custom…* from one date
and time to another), and one for each of its **variables**. Widgets that show history use the range, and those
showing *Last …* move on with the clock. Anyone viewing can pick; their choice goes in the address
(`/d/home?from=now-1h&to=now&var-host=desk`), so a link shows the same, and the dashboard itself doesn't change.
*Dashboard settings → Time and variables* sets what it opens with: the time range (or *As shown now*), and the
variables:

- **Agents**: the names of the agents.
- **Values of a label**: the values of a label in the log store, like `unit`, optionally only of the lines a log
  query matches in the time range (`{module="logs"}`).
- **A list**: values you type, separated by commas.
- **Text**: a box to type in.

Each has a name (lowercase letters, digits and `_`), a label, a default (else the first choice), and whether several
values can be picked. A widget's data can use one as `$name`: a widget for `$host/system` shows the system module of
whichever agent is picked (with several picked, the first), and its title can say `$host`. Picking another value
starts those widgets again; the server checks the feed it makes against the viewer's permissions as for any widget.
Visitors who aren't logged in can only pick a variable's own choices (agents, a list) or its default. Variables can't
be changed while editing.

## Query panels

A query panel is a widget made from a query instead of a module: LogQL on UniDash's own logs, TraceQL on its
[traces](traces.md), or a data source's language. Add it from *Add widget* (*Built in → Query
panel*) and write the query in its *Edit* dialog; **Run** (or Ctrl+Enter) shows it in the preview.

- **Visualization**: time series (lines or areas, stacked), bars (over time, or one per series), stat (with a
  sparkline), gauge, bar gauge, table, logs, heatmap, pie, state timeline, status history, histogram, text, traces,
  service graph or flame graph.
- **TraceQL**: set *Language* to TraceQL. A metrics query (ending in `| rate()`, `| quantile_over_time(duration, 0.95)`
  and the like) charts like a LogQL metric query, with every visualization above that takes series; a search shows
  the traces found as a table, whatever the visualization.
- **Traces**: a TraceQL search's traces (up to *Limit*, 20 by default): root service and name, services, start,
  duration, spans and errors, sortable; a click opens the trace in Explore.
- **Service graph**: the services and the calls between them in the dashboard's time range (see
  [Service graph](traces.md#service-graph)). It runs no query, so the editor hides it.
- **Flame graph**: a profile type (the editor lists those of the last week) and labels (the query, like
  `{service_name="shop"}`, or `{}` for all) merged over the
  time range, as in [Explore's profiles](profiles.md#looking-at-them): zoom, find a function, its share.
- **State timeline** and **status history**: each value becomes a state, a value mapping's text or else the number,
  colored by the mapping or the thresholds. The timeline draws a row of bands per series, each state lasting until
  the next point; the status history draws a cell per step. With thresholds, the legend lists their bands instead
  of every number. With an automatic step, status history cells are about 16 pixels wide.
- **Histogram**: every value of every series, in bars. It takes the unit, colors bars past the thresholds' warning
  and bad values, and min and max limit its range. *Buckets* is how many bars (empty: round widths), *Percentiles*
  marks some, like `50, 95, 99`.
- **Text**: Markdown (headings, lists, links, tables, code) with the dashboard's `$variables` filled in. It runs no
  query, so the editor hides the source and query for it.
- **Source**: *UniDash*, the server's own log store (LogQL or TraceQL), or a data-source module installed as a server source:
  [prometheus](../../UniDash-Modules/modules/prometheus) (PromQL), [sql](../../UniDash-Modules/modules/sql)
  (PostgreSQL, MySQL, MariaDB, SQLite), [influxdb](../../UniDash-Modules/modules/influxdb) (InfluxQL, Flux, SQL) or
  [jsonapi](../../UniDash-Modules/modules/jsonapi). The query is then in that source's language, keeping its lines
  (at most 4096 bytes). Rows without a time column show as a table, whatever the visualization. Any module with a
  hidden `query` action that `returns: "json"` is listed (see [Making modules](modules.md#data-sources)).
- **Query**: `$name` and `${name}` are the dashboard's variables. *Step* is the seconds between points (empty:
  automatic); *Limit* is the lines of a log query or the traces of a search. Traces, service graph and flame graph
  draw their own way, so the editor hides the display options, thresholds, mappings, overrides, transformations and
  data links for them.
- **Display**: unit, decimals, min and max; *One value per series* (last, mean, max, min, total, count) for stats,
  gauges, pies and tables; the legend (none, list, or a table with last, mean and max); a series name like
  `{{level}} on {{host}}`; *Annotations*: time series and bars over time show the
  [annotations](../README.md#searching-logs) of this dashboard and those for every dashboard, as lines or bands with
  their text on hover, unless set to *Hidden*. Only logged-in viewers see them, not visitors of a public dashboard.
- **Thresholds** color values from a number up (bands behind charts); **value mappings** show text instead of a number,
  like `0` → "Off" in gray.
- **Overrides** pick series by name, `/regex/` or labels (`level=error`) and change their color, unit or axis, or hide
  them.
- **Transformations** run in order: reduce, rename, filter by name, join by time (a table row per moment), calculate
  field (`errors / total * 100`), group by label, sort and limit.
- **Data links** open as a menu from a click on what the panel shows, or Enter on what the arrow keys picked.
  `${__series.name}`, `${__series.labels.host}`, `${__value}`, `${__value.time}`, `${__from}`, `${__to}` and
  `${__vars.host}` are filled in; links start with `/`, `http://` or `https://`. Where they open:
  - time series, bars over time and heatmap: a moment, with a submenu for each series that has a value there when
    there are several;
  - bars by series and pie: a bar or slice, its series' one value at its last point's time;
  - stat, gauge and bar gauge: a tile, gauge or bar, the same way;
  - state timeline: a band, with the value and time of the point it starts at;
  - status history: a cell, with its value and time;
  - histogram: a bar, of no one series (unless there's only one) or moment: `${__value}` is how many values it
    holds, and `${__bucket.from}` and `${__bucket.to}` are where it starts and ends;
  - table: the links button at the end of each row, also for log lines.

  The logs visualization has none (show the lines as a table for links), and text has no data to point at: write
  links in its Markdown instead.
- The ⋯ button shows the data as a table with a CSV download (not for the service graph or a flame graph), the query
  with its stats and timing, and opens it in Explore (logs, traces or profiles).
- It refreshes every step (at least every 10 seconds) while the page is in sight, and when the time range or variables
  change. Its times start on a whole step, so a log chart's refresh comes from what the server kept of it: the past
  from the results cache, and for counts the newest part with only the lines new since added
  ([README](../README.md), *Newest counts*).

## Sharing

Who sees a dashboard depends on the user and the dashboard (the README's
[Users and logging in](../README.md#users-and-logging-in) has the details):

- **Admins** see and change every dashboard.
- **Shared dashboards** (made by an admin, with no owner) are seen by users allowed all shared dashboards, with *view*
  or *view and change* access.
- **Owned dashboards** belong to the user who made them. Only they and admins see them, unless they share them in
  *Who can see it*, with users or with **groups** (listed after the users, marked *(group)*). A group's members get
  its access; a user with access of their own and through groups gets the best of them.
- **Public** dashboards can be viewed by anyone without logging in, read-only, unless *Viewers can use its buttons
  too* is on. Visitors get no more than **whoever saved it last**: the widgets of the modules that person may see,
  and the buttons they may press. So making your dashboard public never shows or presses more than you may; after
  someone else saves it, it's what they may, and if the last to save it loses a permission (or is removed), so do
  visitors, until someone saves it again. A dashboard from a provisioning file counts as a server admin's. Visitors
  press only the buttons a widget shows, as the module made them, never a hidden action and without choices of
  their own: a widget that passes something to its button (like the scheduler's rule) works only for people logged
  in. An *agent* variable lets visitors pick any of the organization's agents. A table's row buttons that press on
  another feed than the widget's (like the power module's list of PCs) don't show for visitors, and the server
  refuses them: open buttons are the widgets' own. Visitors don't get the history of charts, nor a module's
  [records](modules.md#records), like a network map's devices. Visitors aren't told who owns or saved it.
- Within a dashboard, each user only sees the widgets of modules they're allowed, and only the buttons they may press.
  Nobody can add a widget of a feed they may not see, by editing, importing or a library widget.

Only its owner or an admin can delete a dashboard; changing it doesn't allow that.

With [organizations](organizations.md) on, a dashboard belongs to the organization it was made in, and so do its
folder, versions, snapshots, library widgets and playlists: only that organization's members see it, can share it,
and see it listed, and its widgets only show that organization's agents and sources (`*/<module>` merges its
machines only). "Admins" above means the organization's administrators. A public dashboard can still be opened by
anyone with its link, but is listed only in its own organization (organization 1's, for visitors who aren't logged
in). Importing a dashboard puts it in the organization you're in; an export says nothing about organizations.

## Versions

Each save of a dashboard keeps the one it replaces as a version, with who saved that one and when: up to 50 per
dashboard, the oldest going first. A save that changes nothing keeps nothing. *Dashboard settings → Versions* lists
them, newest first, for whoever may change the dashboard:

- **Compare** shows what changed from that version to the dashboard as it is saved now: widgets added, removed,
  moved, resized or changed (data, title, kind, options), and settings changed (name, folder, tags, sharing, time
  range, variables, look, custom CSS).
- **Restore** makes that version the dashboard again, after asking. The dashboard as it was becomes a version first,
  so a restore can be undone the same way. Its owner and uploaded background stay as they are now.

Deleting a dashboard deletes its versions. They're kept in `logdb.sqlite`, not the state file, so backups carry them
and the state file stays small.

The API: `GET /api/dashboards/<slug>/versions` lists them (`n`, `time`, `user`, `name`, `widgets`), `GET
/api/dashboards/<slug>/versions/<n>` sends one as a dashboard (without the widgets you may not see), and `POST
/api/dashboards/<slug>/versions/<n>/restore` restores it.

## Library widgets

A library widget is one widget used on several dashboards: its feed (or a query panel's query and options), title,
kind of widget and options are shared, and changing it changes it everywhere. Each dashboard keeps its own place and
size for it.

- **Saving one**: in a widget's *Edit*, **Apply and save to the library**. That widget becomes the first to use it,
  and the size it has is the size it starts at elsewhere. Anyone logged in who may change a dashboard can do this.
- **Using one**: *Add widget → From the library* has a tile for each, with how many dashboards use it. Drag it or
  press **+**, like any tile.
- **Changing one**: *Edit* on any widget that uses it. The dialog says it's from the library, and **Apply** changes the
  library widget, so every dashboard that uses it changes too, each keeping a [version](#versions) of how it was, and
  their viewers see it at once. A change that would break a dashboard (a feed with a `$variable` that dashboard
  doesn't have) is refused. **Unlink** instead makes this dashboard's widget its own copy.
- **Deleting one**: the bin on its tile in *From the library*. When dashboards use it, it asks first; they keep their
  copy, no longer shared.
- **Who**: viewers only get a library widget if they may see its feed, like any widget. Those who may create
  dashboards, the user who saved it and admins may change or delete it, if they may see its feed.
- An [export](#export-and-import) holds library widgets as copies, so the file works anywhere; restoring a version
  shows the library widget as it is now, or the version's copy if it was deleted since.

They're kept in the state file. The API: `GET /api/library` lists those you may see (with `module`, `uses` and `edit`:
whether you may change it), `POST /api/library` saves one (`feed`, `title`, `kind`, `options`, `w`, `h`) and answers
with its `id`, which a dashboard widget names as `lib`; `PUT /api/library/<id>` changes it, and `DELETE
/api/library/<id>` deletes it (`?unlink=1` when dashboards use it).

## Snapshots

A snapshot is a dashboard frozen with its data for a time range, at a link anyone can open without logging in:
`/s/<key>`, where the key is long and random, so it can't be guessed. *Dashboard settings → Snapshots* takes one of
the time range and variables shown, and lists the dashboard's snapshots, for whoever may change it.

- **What it holds**: the dashboard as its maker sees it, with each widget's latest messages, each feed's history for
  the range, the [records](modules.md#records) its widgets' layouts read (the first 5000 rows of each table), each
  query panel's answer for the range, the lines and counts its log cards read from the log store for the range (as on
  the dashboard, more than the feed keeps), the [SLO](slo.md) and [Incidents](incidents.md) widgets'
  answers as they were, and the [annotations](../README.md#searching-logs) in the range
  its charts may show: this dashboard's and those for every dashboard, about none of its feeds or one of them,
  without who added them. It's taken as its maker, so it never holds more than they may see: widgets of modules they
  may not see aren't in it at all, and nor are annotations they may not see.
- **Opening it** shows the dashboard read-only, with a note of its time range and when it was taken; who took it is
  shown only in the dashboard's snapshot list, since the link needs no login. The page
  asks the server for nothing but the snapshot: no live updates, buttons or editing, and widgets show what was taken.
- **Expiry**: never, 1 hour, 1 day, 7 days (the default) or 30 days. An expired snapshot's link stops working and it
  goes from the list.
- **Deleting** one in the list stops its link working. Deleting the dashboard deletes its snapshots.
- **Links**: the list shows a snapshot's link only to its maker and admins, since it holds what its maker could see.
- **Limits**: a snapshot holds up to 16 MB (a shorter time range or fewer widgets make it smaller), and one user can
  take 6 a minute.

They're kept in `logdb.sqlite`, compressed, so backups carry them. The API: `POST /api/dashboards/<slug>/snapshots`
takes one (`from` and `to` in unix milliseconds, `vars` like `{"host": ["desk"]}`, `expires` in seconds: 0, 3600,
86400, 604800 or 2592000) and answers with its `id`, `key` and `url`; `GET /api/dashboards/<slug>/snapshots` lists them,
`DELETE /api/dashboards/<slug>/snapshots/<id>` deletes one, and `GET /api/snapshots/<key>` sends one to anyone.

To send a dashboard to people as a PDF or PNG, now or every day, week or month, make a [report](reports.md)
(*Menu → Reports*): it takes the same data as a snapshot, draws it, and sends it with a snapshot's link. Query panels
draw in reports as they do here; module widgets as their module's [layout](modules.md#layouts) says (a module with a `widget.js` draws
itself here, and from its layout in reports).

## Playlists and wall screens

A playlist shows dashboards in turn, each for a number of seconds, for a screen on a wall. They're listed under the
dashboards on the dashboard list; **New playlist** there makes one: its name, its dashboards in order (one can come
more than once), the seconds on each (5 seconds to a day), *Kiosk mode*, and *Anyone can play it without logging in*.

- **Who**: admins and users who may create dashboards make playlists. Whoever made one (or an admin) changes or
  deletes it; an admin's belong to no one, so only admins change those.
- **Playing** it opens `/play/<slug>`. Each dashboard opens with its own default time range and variables. A click,
  touch, scroll or key pauses it for 30 seconds; ← and → go back and on. The bar at the bottom right (it shows with
  the menu button) has the same buttons, a pause button, which dashboard of how many, and the time left.
- **Access**: anyone logged in may play any playlist, and sees only the dashboards they may see; the others are
  skipped. Visitors who aren't logged in may play public playlists, and see only their public dashboards.
- Deleting a dashboard takes it out of every playlist.

**Kiosk mode** hides the menu button, the bar at the top (time range and variables) and, after 3 seconds without
moving, the mouse cursor. Esc, or a long press (a finger or the mouse button held down for a second, for touch
screens), shows the menu button and bars for 10 seconds. Add `?kiosk` to any dashboard or playlist address for it
(`/d/home?kiosk`, `/play/wall?kiosk`); a playlist with *Kiosk mode* on always plays that way.

## Export and import

*Menu → Export this dashboard* saves it as a `.unidash.json` file: its name, look (theme, custom CSS and an uploaded
background), time range, variables, folder, tags and the widgets you're shown, with their options. Its sharing, owner,
versions and snapshots stay behind, widgets of modules you may not see too, and library widgets are copies in it.

*Import a dashboard* (in the menu and on the dashboard list) makes a new dashboard from such a file, on this server or
another. It belongs to whoever imports it, or is shared if an admin does. Widgets keep their feeds by name: a widget for `desk/system` shows nothing
until a machine called `desk` with the system module connects. Change its feed with the widget's *Edit*.

To move only the look, export a [theme](themes.md) instead.

An exported file can also go in the server's provisioning folder, to keep the dashboard in sync with the file and
read-only in the UI: see [Provisioning](provisioning.md).

## Live data

An open dashboard keeps one connection to the server, which sends every message of every feed it shows, as it
arrives. When a widget opens, it first gets its feed's latest messages (as many as the module keeps), so it never
starts empty.

- A widget dims and says *Offline* when its machine or source is offline, and shows its module's error when it fails.
- If a browser can't keep up with a fast feed, the server skips updates for it rather than slowing down, and the page
  says so.
- When the dashboard is changed elsewhere (by another user, or in another tab), it reloads by itself, unless you're
  editing it.

## On phones

On narrow screens (up to 700 pixels) the widgets stack in one column, in the grid's order (top to bottom, then left
to right), each as tall as its rows or its content, whichever is more. Widgets that zoom are shown at their normal
size. Dragging and resizing widgets needs a bigger screen; the settings work everywhere.

## Exploring logs

*Explore* in the menu opens `/explore`, a page for searching the log store with LogQL (see the README's
[Searching logs](../README.md#searching-logs)). It only shows the feeds you may see. The switch at the top goes to
[Traces](traces.md#looking-at-traces) and [Profiles](profiles.md#looking-at-them).

- **Query**: type a query and press Enter (Shift+Enter adds a line). Typing `{` suggests label names, and inside
  quotes a label's values; Ctrl+Space suggests at any point. **Labels** opens the label browser: pick labels and values
  and it writes the selector. **Recent** brings back your last 20 queries.
- **Time**: pick 5m to 7d, or **Custom** for days and times. Drag across the histogram to zoom in. **Live** adds new
  lines as they arrive; scroll away from the newest line to pause, and the *new lines* button jumps back.
- **Logs**: the histogram shows lines per level over time. Click a line (or press Enter on it) to see its labels and
  the fields found in it: **+** shows only lines with that value, **−** leaves them out. *Show context* shows the 20
  lines before and after it in the same stream. Options: local or UTC time, wrap, pretty JSON, dedupe repeated lines
  (exact or ignoring numbers), newest or oldest first, and 100 to 5,000 lines.
- **Patterns** groups the lines into patterns (`<_>` where they differ), each with a count and a sparkline. Click one
  to show only its lines (`|>`), or **−** to leave them out (`!>`).
- **Fields** lists the fields found in JSON and key=value lines, with their top values to filter by.
- A line with a `trace_id` label or field (OpenTelemetry's logs have one) has *Open trace*, which shows that trace.
- **Metric queries**, like `sum by (level) (rate({module="logs"} [5m]))`, show a chart with last, mean and max per
  series, and the numbers in a table. A query that returns one number shows it large.
- The address holds the query and time range, so **Copy link** shares exactly this view.

## Where it's kept

Dashboards, library widgets, playlists and each user's stars and home are saved in the server's state file, in its data folder
(`/var/lib/unidash`), with uploaded backgrounds next to it. Dashboards' versions and snapshots and the data widgets show are in
`logdb.sqlite` (history, and modules' [records](modules.md#records)) and `logs.sqlite` (log lines; with object
storage, older lines are in a bucket and only listed there). Backups include them all (*Server settings → Backups*), except the bucket's own contents. In a cluster
with shared storage, the history is in PostgreSQL instead: see [chart history](cluster.md#chart-history); records
are in PostgreSQL whenever the state is (`-db`).
The module code for widgets comes from the modules installed on the server.
