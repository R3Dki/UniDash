# Incidents

When something goes wrong and people work on it together, an **incident** keeps it in one place: what's wrong, how
bad, who leads, what everyone found and did, and the alerts that came with it, as Grafana Incident does. At the end
it gives a Markdown summary to start the postmortem from.

It's part of the server: open **Incidents** in the menu. Each organization has its own.

- [Opening one](#opening-one)
- [Working on it](#working-on-it)
- [The timeline](#the-timeline)
- [Alerts](#alerts)
- [Paging](#paging)
- [Resolving it](#resolving-it)
- [The summary](#the-summary)
- [The widget](#the-widget)
- [Who may do what](#who-may-do-what)
- [Provisioning and clusters](#provisioning-and-clusters)
- [The API](#the-api)

## Opening one

Three ways:

- **By hand**: *Open an incident* on the Incidents page, with a title, a severity, optionally an escalation chain to
  page, and what's happening.
- **From an alert**: a firing alert in the scheduler's widgets (*Scheduler* and *Alerts*) has an **Incident** button. It opens an incident named
  after the alert's rule, with the alert on its timeline; if that alert is already in an open incident, it opens that
  one instead.
- **By a rule**: a scheduler rule's `incident` step (*Open an incident* in its editor) opens one when the rule fires:

  ```json
  { "id": "api-down", "name": "API down",
    "when": { "query": "sum(rate({app=\"api\"} | status >= 500 [5m])) / sum(rate({app=\"api\"} [5m]))", "op": ">", "value": 0.05, "for": "5m" },
    "do": [ { "incident": { "title": "API errors at {{printf \"%.0f\" .value}}", "severity": "critical", "page": "platform" } },
            { "notify": "API errors: {{.value}}", "tone": "bad", "send": "route" } ] }
  ```

  `title` is a template like a notice's (default the rule's name), `severity` is `critical` (the default), `major` or
  `minor`, and `page` is an [escalation chain](oncall.md) to page. While the incident is open, the rule firing again
  for the same series joins it instead of opening another; its resolution opens nothing. An [SLO](slo.md)'s fast and
  medium burn-rate alerts can open one the same way.

## Working on it

An incident has:

- a **title** and a **severity**: critical, major or minor;
- a **status**: *investigating*, *identified* (the cause is known), *monitoring* (fixed, watching) and *resolved*;
- **roles**: the **commander**, who leads, and any others you name (*scribe*, *communications*…), each a UniDash user
  of the organization;
- a **summary**: what happened, its impact, the cause and what follows, in Markdown, for the postmortem.

Change them on its page; each change goes on the timeline with who made it.

## The timeline

The timeline is everything that happened, in order, with who did it:

- **notes**: write what you found or did in the note box (Ctrl+Enter adds it);
- changes of status, severity, title, roles and summary;
- the **alerts** that joined it, firing and resolved;
- **pages** to escalation chains, and whether they went out;
- the **annotations** in its time (deploys, reboots, notes on charts), as you may see them;
- the **buttons pressed** meanwhile in the organization (*Pressed Restart on server/web*), from the audit log, on feeds
  you may read: the actions run, with who ran them.

A timeline keeps up to 2000 events; past that, its oldest alert events make room.

## Alerts

An alert that joined an incident (it opened it, or was added from the alert's button) stays in it: while the incident
is open, each time that alert fires or resolves again it goes on the timeline. An alert is a scheduler rule and the
series' labels, so another series of the same rule (another `unit`, say) is another alert. UniDash reads it from the
scheduler's messages every 10 seconds.

## Paging

An incident can page an [escalation chain](oncall.md): give it when opening, or use *Page* on its page. The chain
notifies people step by step until someone acknowledges; the incident's page shows the page's state, who acknowledged
and who it notified, with a link back to the incident in each notification. Paging the same chain again takes the
same page. Resolving the incident resolves its page.

## Resolving it

Setting the status to *resolved* closes it: it records its end, and writes an **annotation** over its time, tagged
`incident` (*Incident 12: API errors (critical)*), so charts show it. Setting another status opens it again, and its
annotation goes until it's resolved once more.

## The summary

*Export summary* downloads the incident as Markdown: title, severity, status, times and how long it lasted, roles, who
opened it and who was paged, the summary, and the whole timeline as a table. Paste it into a postmortem document or a
wiki and fill in the rest.

## The widget

The **Incidents** widget (*Add widget → Built in → Incidents*) lists the open incidents with their severity, status
and how long they've been open, each a link to its page; its options can show resolved ones too. A
[snapshot](dashboards.md#snapshots) keeps it as it was.

## Who may do what

| What | Who |
|---|---|
| see incidents, open them, write notes, change status, severity, roles and summary | every member of the organization who is logged in |
| page an escalation chain | who may page ([on-call](oncall.md#who-may-do-what)) |
| open them from a rule | the scheduler source (its *Runs as* user, or full access without one) |
| delete one | the organization's admins |

Everything but reading goes to the audit log.

## Provisioning and clusters

Incidents aren't provisioned: they happen. They're kept in the log database (`logdb.sqlite` in the data folder), so
backups carry them, or with `-db` in PostgreSQL, so a cluster's instances share them; the instance holding the rules
lease joins alerts to them. Incidents from before they had a table of their own move into it when the server starts.
A deleted organization's incidents go with it.

## The API

```
GET    /api/incidents?status=open|closed&q=words&limit=100   the organization's, open ones first, without timelines
POST   /api/incidents                  {title, severity, page, commander, text, alert: {source, rule, name, labels, value, state}}
                                       → {id, joined}: joined when the alert is already in an open incident
GET    /api/incidents/{id}             one, with its whole timeline and its page (paged: {state, ackBy, people})
PUT    /api/incidents/{id}             {title, severity, status, summary, roles: {role: user, or "" to clear}}: what's given
POST   /api/incidents/{id}/notes       {text}
POST   /api/incidents/{id}/page        {chain} → {result}
GET    /api/incidents/{id}/summary     the Markdown summary
DELETE /api/incidents/{id}             admins
```

Times are unix milliseconds. Timeline events are `{t, kind, by, text}`, `kind` being opened, note, status, severity,
title, role, summary, alert (with `labels` and `state`), page, annotation or action.
