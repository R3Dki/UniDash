# Reports

A report is a dashboard drawn as a PDF or a PNG, for a time range, made now or on a schedule and sent through the
notify module: the files attached where the channel takes them, and a link to a snapshot of the same data for the
others. UniDash draws them itself, without a browser, so a Raspberry Pi can send them as well as a cluster.

- [Making a report](#making-a-report)
- [What's drawn](#whats-drawn)
- [Sending](#sending)
- [Schedules](#schedules)
- [Who may](#who-may)
- [The API](#the-api)
- [Limits](#limits)

## Making a report

*Menu → Reports → New report* (for admins and users who may create dashboards):

- **Dashboard**, its **time range** (the dashboard's own, or the last hour, day, 7 or 30 days, up to the moment it
  runs) and its **variables** (`host=desk`, `|` between several values; left out, their defaults).
- **Files**: a **PDF** (A4 or Letter, upright or landscape) and/or a **PNG** (1200 pixels wide unless you say).
  **Colors**: the dashboard's own, or one of the [themes that come with UniDash](themes.md#using-themes) by name;
  *Daylight* prints well. Reports draw a theme's colors, cards and corners, not its fonts or wallpaper.
- **When**: only by hand, or daily, weekly (a day) or monthly (a day from 1 to 28, or the last), at a time of day in
  a time zone. A report can be paused.
- **Send**: through a notify source, to its default channels or the ones you name, with a message. Without one, the
  report is only made, for its link and its files.
- **Keep**: how many days its files and its snapshot stay (30 unless you say).

*Preview* draws it as it would be sent, without sending it: a PDF in a frame (kept 10 minutes for that), a PNG as an
image, each to download. *Report now* makes and sends it at once. The
list shows each report's schedule, its last run (when, what came of it, and its snapshot) and its next.

## What's drawn

The page has the dashboard's name (or the report's), its time range and time zone, its variables and when it was
made, then the widgets where the dashboard's grid has them, in its colors. PDF pages are filled from the top; a
widget never splits between two pages (one taller than a page is cut at its bottom), and each page says which it is.

- **Query panels**, as they show on the dashboard: time series (lines, areas, stacked and as shares, with thresholds as
  bands, overrides, a right axis, legends and the dashboard's annotations), bars (over time, or one per series), stat,
  gauge, bar gauge, table, logs, heatmap, pie and donut, state timeline, status history, histogram, text (Markdown),
  TraceQL searches (a table of traces), the service graph (a table of the calls) and flame graphs, after their
  transformations, mappings and thresholds.
- **Built-in widgets**: text, the dashboard list, an SLO (its SLI, the error budget left and how it went), incidents
  (a table), as the report's snapshot recorded them, and who's on call (a list) as the report is made; the assistant
  isn't in reports.
- **Module widgets** are drawn from their module's layout (see [Making modules](modules.md#layouts)), as on
  dashboards but without its buttons and inputs: the same elements as the widgets use (bars, gauges, stats, charts,
  tables, lists, logs, maps…), filled with the feed's latest message, kept messages and history for the range. A
  logs element shows the log store's lines and counts for the range, as on the dashboard. A module without one shows
  its latest message as a table, a log module its lines.

The data is the same a snapshot takes: each feed's kept messages, its history for the range, each query panel's
answer, its log cards' lines and counts from the log store, and the annotations, as the report's owner gets them.

### Fonts and scripts

Text is in the Go fonts (regular, bold and mono), for Latin, Greek and Cyrillic: drawn on PNGs, and embedded in PDFs,
cut down to the letters used, so every PDF reader shows the same text (none relies on the reader's own fonts, which
some haven't) and a report stays small.

Characters the Go fonts don't have (Chinese, Japanese, Korean, Arabic, Hebrew, Thai, emoji…) come from fonts installed
on the server: UniDash looks in `$UNIDASH_FONTS` (folders, separated by colons) first, then `/usr/share/fonts`,
`/usr/local/share/fonts`, `~/.local/share/fonts` and `~/.fonts` (and macOS's font folders), preferring Noto Sans,
DejaVu Sans and Droid Sans faces, regular before bold or mono. TrueType and OpenType files and collections work, as
long as their outlines are TrueType or CFF (not variable CFF2, like the variable Noto Sans CJK); a font with only
color pictures (color emoji) doesn't count, a black and white one (Noto Emoji, Symbola) does. In PDFs their letters
are embedded as outlines (Type 3 fonts, which text search and copying still read). On Debian or Raspberry Pi OS,
`apt install fonts-noto-core fonts-noto-cjk fonts-symbola` covers most of the world;
fonts are looked for when a report first needs them, so install them before, or restart UniDash after.

A character no installed font has is drawn as a box, and the report's foot says which (`No font on this server has
U+…`).

Hebrew and Arabic read right to left: each line is put in visual order by Unicode's bidirectional algorithm (numbers
and Latin words among them stay left to right), and Arabic letters are joined into their initial, medial and final
forms (with lam-alef), for Arabic, Persian and Urdu's common letters. Marks' positions and other ligatures follow the
font's simplest forms. Copied from a PDF (or searched), the text comes back in logical order with the letters as
typed: PDFs keep right-to-left text in visual order, and readers (Acrobat, Chrome, Firefox, poppler) turn it round.

Scripts that need a font's own shaping rules, like Devanagari, Bengali, Tamil or Thai's marks, are drawn letter by
letter, so their conjuncts and vowel signs aren't joined or placed as they should be.

## Sending

The report goes through the notify source's *Send*, with the report's name as the title, its message and time range as
the text, the files, and the snapshot's link (with the server's public address set, *Server settings → Login → Public address*, so the link works for
the people it reaches). How each channel takes the files:

| Channel | Files |
|---|---|
| Email (`smtp`, `smtps`) | attached to the message |
| Telegram | sent after the message, as documents |
| Discord | sent after the message, each in a message of its own |
| ntfy | sent after the message, as attachments (ntfy.sh takes up to 15 MB) |
| Slack with a bot token (`slack://xoxb-…@C0123456789`) | uploaded to the channel after the message |
| Slack webhooks, Gotify, Matrix, Pushover, webhooks | the link only |

The notify module fetches the files from UniDash at a link with a random key of its own, which works without logging
in until the report's files expire. See the notify module's README for the channels.

## Schedules

A scheduled report runs at its time in its time zone, on the instance holding the *rules* lease in a
[cluster](cluster.md) (one runs it, never two), one report at a time. If the server was down when one was due, it
runs when the server comes back within 6 hours; later than that, it waits for its next time. A schedule changed (or
a report unpaused) starts from then, not from the runs it would have had. Every run, by schedule or by hand, goes to
the audit log under the report's owner, as `Sent report …`.

## Who may

A report runs as its **owner**, the user who made it (an admin can hand it to someone else), in its organization, so
it shows only what they may see, as a snapshot they took would, and sends only through a notify source they may
press *Send* on. Both are checked when it's saved and every time it runs: an owner who loses the dashboard or the
action makes the next run fail, saying why. Makers see and change their own reports; the organization's admins all
of them, and hand one over under *Owner* in its editor (to a member; only a server admin to a server admin). When
its owner is deleted, a report runs as nobody ("runs as a deleted user"): its schedule stops, and the list shows no
next run, until an admin picks a new owner; a new user with the old name doesn't get it. Reports can be [provisioned](provisioning.md#reports) too.

As it runs with the owner's rights, someone else who may edit the dashboard could otherwise add a panel of what only
the owner may see and have the report carry it to its channels. So when someone other than the owner saves the
dashboard after the report was last saved, runs fail ("… changed the dashboard since the report was saved") until
the report is saved again, which confirms the dashboard as it is then.

## The API

| | |
|---|---|
| `GET /api/reports` | the reports you may change, with `run` (the last: `t`, `ok`, `result`, `by`, `link`) and `next` |
| `POST /api/reports` | make one: `{ "name", "dashboard", "vars", "time": { "from", "to" }, "formats": ["pdf", "png"], "paper", "landscape", "width", "theme", "every", "day", "at", "tz", "send", "channels", "message", "keep", "paused" }` |
| `PUT /api/reports/{id}`, `DELETE /api/reports/{id}` | change or delete one; an admin may set `owner` |
| `POST /api/reports/{id}/run` | Report now: makes and sends it, and answers how it went |
| `POST /api/reports/preview` | the settings and `"format"`: the file, made as you see the dashboard, not sent; with `"link": true`, kept 10 minutes and answered with its `{"url"}` |
| `GET /api/reports/files/{key}/{name}` | a report's file, by its key, without logging in, until it expires |

## Limits

- A report takes its data as a snapshot does: up to 16 MB and a minute. A PNG is up to 20,000 pixels tall.
- Report now and previews count with snapshots: 6 a minute per user. An organization has up to 200 reports.
- Charts draw what the dashboard shows, simplified: no hover readouts, no data links, no 3D, sankey, treemap or network
  graphs in module layouts, and world maps without zoom, links or glow. Flame graphs draw diffs red and green, as
  the page does.
- Who's on call is the state when the report runs, not for its range.
