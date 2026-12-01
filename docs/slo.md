# SLOs

An **SLO** (service level objective) says how good a service should be: *99.9 % of requests answered without an
error over 30 days*. UniDash counts the good and the total events, works out how much of the **error budget** (the
0.1 % allowed to go wrong) is left and how fast it's burning, and alerts when it burns too fast, as Grafana SLO does.

It's part of the server: open **SLOs** in the menu. Each organization has its own.

- [Making one](#making-one)
- [Good and total](#good-and-total)
- [The error budget](#the-error-budget)
- [Burn-rate alerts](#burn-rate-alerts)
- [The page and the widget](#the-page-and-the-widget)
- [Who may do what](#who-may-do-what)
- [Provisioning](#provisioning)
- [In a cluster](#in-a-cluster)
- [The API](#the-api)

## Making one

Admins press **New SLO** and give:

- **ID**: lowercase letters, digits and dashes, up to 28, unique on the server. It names the SLO's recording rules
  and alerts, so it can't change later.
- **Name** and an optional **description**.
- **Objective**: the percent of events that should be good, like `99.9`.
- **Over**: the window the objective is about: the last 7, 28 or 30 days, or the calendar month so far (in the
  server's time zone).
- **Good and total**: how they're counted (below).
- **Burn-rate alerts**: optional, which scheduler source runs them and where they go ([below](#burn-rate-alerts)).

## Good and total

Three ways to count them; each SLO uses one:

- **Queries**: two metric queries, LogQL or TraceQL metrics, each counting the events of 5 minutes:

  ```
  good:  sum(count_over_time({app="api"} | json | status < 500 [5m]))
  total: sum(count_over_time({app="api"} [5m]))
  ```

  or, from traces: `{ kind = server && status != error } | count_over_time()` and `{ kind = server } | count_over_time()`.
  Rates work too, as long as both are the same kind: only good divided by total counts.
- **Recording rules**: two of the organization's recording rules (*Settings → Recording rules*), whose values are
  summed the same way. Use them when the counts already exist, like the *Span metrics* preset's.
- **A feed's field**: a feed, a field and a condition, like the probe module's `up == 1` or a sensor's
  `duration < 0.5`. Each reading counts once: good when the condition holds. It reads the feed's history, or its log
  lines' fields for a log feed. Any numeric field of any feed works.

For queries and feeds, UniDash makes the recording rules itself: every 5 minutes, on the minute (at :00, :05 and so
on), it records the good and total of the 5 minutes just past into `server/recorded`, labeled
`rule="slo:<id>:good"` and `rule="slo:<id>:total"`. They don't show under *Recording rules*: they belong to the SLO,
change with it and stop when it's deleted. Explore can read them, like
`sum_over_time({feed="server/recorded", rule="slo:api:good"} | unwrap value [1h])`.

**Filling in the past**: when an SLO is made, or its window or queries change, UniDash fills in its window's past at
once, from what there is: it evaluates the good and total queries for each past 5 minutes, from the log lines, spans
and feed history still kept (older history is kept as averages, each counting as one reading), and records them in
place of anything recorded for those marks before. It goes a day at a time in the background (less after a query that
took too long): days with little in them one after another, for up to a second every 5 seconds, busier ones one every
5 seconds, so a new SLO fills its window at once and a busy server isn't loaded by it. It runs on the rules lease, and
carries on where it was after a restart or on another instance. The SLO's page
shows how far it is, and what went wrong if a part failed (that part is tried again a minute later). Until it's done
the SLO isn't recorded live: the fill takes the marks as they come, then hands over. An SLO counting recording rules
(`goodRule`, `totalRule`) reads their own past, so it needs no filling in.

When an agent comes back after losing the server, the results it kept are saved at the time they ran, often in 5
minutes already recorded. SLOs then fill in again from the earliest of them, the same way, so those results count in
their own 5 minutes. In a cluster this happens when the instance the agent came back to holds the rules lease.

## The error budget

- **SLI**: the percent of good events over the window, from the recorded counts.
- **Error budget left**: 100 % is untouched, 0 % is spent, below 0 is overspent. With a 99.9 % objective and 99.95 %
  good so far, half the budget is left.
- **Burn rate**: how fast the budget goes, over the last hour, 6 hours, day and 3 days. 1× spends it exactly by the
  window's end; 14.4× over an hour spends 2 % of a 30-day budget in that hour.

A minute without events counts as nothing; a window with total events but no good ones is all bad.

## Burn-rate alerts

With *Burn-rate alerts* on, the SLO has three alerts, as the SRE workbook suggests: both a long and a short window must
burn faster than a factor, so a spike that's over doesn't fire and a real one fires fast.

| Alert | Long window | Short window | Burn rate | Checked every | Severity |
|---|---|---|---|---|---|
| fast | 1 hour | 5 minutes | 14.4× | minute | critical |
| medium | 6 hours | 30 minutes | 6× | 5 minutes | critical |
| slow | 3 days | 6 hours | 1× | 15 minutes | warning (a ticket, not a page) |

They're query rules of the [scheduler](../README.md#the-scheduler) source the SLO names (*Run by*), with ids
`slo-<id>-fast`, `slo-<id>-medium` and `slo-<id>-slow`. UniDash adds them to the rules that source starts with: they
aren't among its records, the scheduler's widget doesn't edit them, and saving the SLO starts the scheduler again with
them (it keeps its alerts' states). They show in the scheduler's widget and its *Alerts* widget
like any rule, and fire, resolve, repeat and stay silent the same way. Their series carry the label `slo=<id>`, and
like every alert `rule` and `severity`, for routes and silences:

```json
"routes": [{ "match": { "slo": "=~.+", "severity": "critical" }, "chain": "platform" }]
```

- **Send**: *Through its routes* (the default) sends them through the scheduler's routes, so on-call routes page
  people for them; or pick a notify source, and its channels.
- **Fast and medium burns open an incident**: they also open an [incident](incidents.md) (critical for a fast burn,
  major for a medium one), which later firings of the same alert join while it's open; **Page** names an [escalation chain](oncall.md) that incident pages.

The scheduler's rules must be JSON (anything saved by its editor is): the old one-rule-per-line format can't take
them. A scheduler with a *Runs as* user needs that user to see the *Recorded* module, where the counts are. Each SLO with alerts counts as 3 alert rules against its organization's [limit](organizations.md#limits).

## The page and the widget

The **SLOs** page lists the organization's SLOs, each with its SLI, its budget as a bar, how fast it burned over the
last hour, and how many of its alerts fire. Open one for:

- its SLI, budget left and burn rates;
- the SLI over the window, against the objective;
- the budget burning down over the window;
- its alerts as the scheduler reports them, firing or not;
- how it counts.

The **SLO** widget (*Add widget → Built in → SLO*) shows one SLO on a dashboard: its SLI, its budget as a bar and a
sparkline, and a *burning* badge while an alert fires. Its options pick the SLO. A [snapshot](dashboards.md#snapshots)
keeps it as it was.

## Who may do what

Everyone in the organization who is logged in sees its SLOs. Its admins make, change and delete them; making one with
alerts needs the scheduler source to exist in the organization. Saving and deleting go to the audit log.

## Provisioning

SLOs can come from files in the provisioning folder's `slos/` subfolder: each the fields above, with its `id`, `org`
(none is 1) and `editable`. See [provisioning](provisioning.md#slos).

## In a cluster

The instance holding the rules lease records good and total and fills in the past, so each mark is recorded once; a
fill's progress is in the shared state. The scheduler source
that runs the alerts gets them wherever it runs, and starts again on every instance when an SLO changes.

## The API

```
GET    /api/slos          every SLO of the organization, with its status
GET    /api/slos/{id}     one, with its status and the steps of its window (points)
PUT    /api/slos/{id}     make or change one (admins)
DELETE /api/slos/{id}     delete one, its alerts with it (admins)
```

An SLO is `{name, description, target, window, good, total}` (or `goodRule, totalRule`, or `feed, field, op, value`)
and `alerts: {source, send, channels, incident, page}`. Its `status` is `{sli, good, total, remaining, burn: {1h, 6h,
1d, 3d}, from, to, points: [{t, sli, remaining}], alerts: [{id, name, state, alerts}], fill: {done, progress,
problem}, problem}`, times in unix milliseconds, `sli` in percent and `remaining` a fraction of the budget; `fill` is
there while its past is being filled in.
