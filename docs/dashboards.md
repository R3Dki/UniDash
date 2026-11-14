# Dashboards

A dashboard is a page of widgets on a grid. Each widget shows one feed, live, through one of its module's widgets.
UniDash can have any number of dashboards, each with its own layout, look and sharing.

- [The pieces](#the-pieces)
- [Getting around](#getting-around)
- [Editing](#editing)
- [The grid](#the-grid)
- [Settings and look](#settings-and-look)
- [Sharing](#sharing)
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

The dashboard list is the home page. On a dashboard, move the mouse (or tap) and the menu button shows at the bottom
left: it lists your dashboards and has *Edit this dashboard*, *Dashboard settings*, *Export this dashboard*,
*Explore logs*, *Server settings* (for admins) and your account.

Widgets work like any page: buttons, menus and charts respond to the mouse, touch and keyboard. Charts, graphs and
logs can have a ⤢ button that opens a larger view. A refresh button on a widget's title asks its module for a new reading, for
modules that read on a schedule.

## Editing

*Edit this dashboard* shows the grid's cells and a bar at the top. Nothing is saved until **Done**; **Cancel** throws
the changes away.

- **Add widget** opens the module list: every feed you may see, grouped by machine, with one tile per widget for
  modules with several. Drag a tile onto the grid, or press its **+** to put it in the first free spot. A tile's
  tooltip says what the widget shows.
- **Move** a widget by dragging it, and **resize** it by dragging its bottom right corner. It snaps to the cells and
  never overlaps another. With the keyboard: Tab to a widget, then the arrow keys move it and Shift+arrows resize it.
- **Edit** (the pencil on a widget) changes which feed it shows, which of the module's widgets shows it, and its
  title. Without a title it shows the widget's or the module's name.
- **Remove** (the × on a widget) takes it off the dashboard.

Widgets can't be made smaller than their module allows (its minimum size), so they always have room to show their
data. Bigger is always fine: widgets adapt, by zooming, by charts filling the card, or by changing their layout,
depending on how the module made them.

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

- **General**: the name; *Anyone can view it without logging in*; *Viewers can use its buttons too*; and, for its
  owner and admins, *Who can see it*.
- **Grid**: above.
- **Background**: a solid color, a gradient, an animated shader (three built in, or your own GLSL), an image, or a
  video. Uploaded images and videos can be up to 20 MB.
- **Style**: a preset (Midnight, Daylight, Ember, Forest, Mono), a theme file (*Import…*, *Export*, *Template*: see
  [Themes](themes.md)), the accent color, card opacity, corner radius, card blur and font.
- **Advanced**: the text and card colors, custom CSS for this dashboard, and *Delete dashboard*.

## Sharing

Who sees a dashboard depends on the user and the dashboard (the README's
[Users and logging in](../README.md#users-and-logging-in) has the details):

- **Admins** see and change every dashboard.
- **Shared dashboards** (made by an admin, with no owner) are seen by users allowed all shared dashboards, with *view*
  or *view and change* access.
- **Owned dashboards** belong to the user who made them. Only they and admins see them, unless they share them in
  *Who can see it*.
- **Public** dashboards can be viewed by anyone without logging in, read-only, unless *Viewers can use its buttons
  too* is on.
- Within a dashboard, each user only sees the widgets of modules they're allowed, and only the buttons they may press.

Only its owner or an admin can delete a dashboard; changing it doesn't allow that.

## Export and import

*Menu → Export this dashboard* saves it as a `.unidash.json` file: its name, look (theme, custom CSS and an uploaded
background) and widgets. Its sharing and owner stay behind.

*Import a dashboard* (in the menu and on the dashboard list) makes a new dashboard from such a file, on this server or
another. It belongs to whoever imports it, or is shared if an admin does. Widgets keep their feeds by name: a widget for `desk/system` shows nothing
until a machine called `desk` with the system module connects. Change its feed with the widget's *Edit*.

To move only the look, export a [theme](themes.md) instead.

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

*Explore logs* in the menu opens `/explore`, a page for searching the log store with LogQL (see the README's
[Searching logs](../README.md#searching-logs)). It only shows the feeds you may see.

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
- **Metric queries**, like `sum by (level) (rate({module="logs"} [5m]))`, show a chart with last, mean and max per
  series, and the numbers in a table. A query that returns one number shows it large.
- The address holds the query and time range, so **Copy link** shares exactly this view.

## Where it's kept

Dashboards are saved in the server's state file, in its data folder (`/var/lib/unidash`), with uploaded backgrounds
next to it, and the data widgets show in `logdb.sqlite` (history) and `logs.sqlite` (log lines). Backups include them
all (*Server settings → Backups*). The module code for widgets comes from the modules
installed on the server.
