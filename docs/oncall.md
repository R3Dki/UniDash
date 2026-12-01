# On-call

UniDash pages people when something breaks, as Grafana OnCall and PagerDuty do: **schedules** say who is on call
when, **escalation chains** say who is notified, in what order, until someone acknowledges, and **contact routes**
say how each person is reached. Notifications go out through the [notify module](http://192.168.1.51:3000/tony/UniDash-Modules)'s
channels (ntfy, Telegram, email, Discord, Slack, Matrix, Pushover, Gotify, webhooks), with a link back to UniDash
that acknowledges or resolves the page, and buttons where the channel has them. There are no SMS or phone calls.

It's part of the server: open **On-call** in the menu. Each organization has its own schedules, chains and pages.

- [Contact routes](#contact-routes)
- [Schedules](#schedules)
- [Escalation chains](#escalation-chains)
- [Paging](#paging)
- [Acknowledging and resolving](#acknowledging-and-resolving)
  - [ntfy](#ntfy)
  - [Telegram](#telegram)
  - [Slack and Discord](#slack-and-discord)
- [The widget](#the-widget)
- [People leaving](#people-leaving)
- [Resolved pages](#resolved-pages)
- [In a cluster](#in-a-cluster)
- [Who may do what](#who-may-do-what)
- [The API](#the-api)

## Contact routes

People are UniDash's users. Under *On-call → Your contact routes* each one sets how a page reaches them; admins can
set anyone's. A route is a notify source (a server source of the `notify` module, like `notify`), one of its channels
(empty: its default ones) and an **address** on it:

| Channel type | The address |
|---|---|
| Email | an email address, instead of the channel's *To* |
| Telegram | a chat id (`987654321`) or `@channelname`; the bot is the channel's |
| ntfy | a topic, on the channel's server |
| Pushover | the person's user key; the app token is the channel's |
| Matrix | a room, `#alerts:example.org` or `!AbCdEf:example.org` |

So an admin sets up one email server and one Telegram bot as channels, and each person only gives their address.
Empty, the route uses the channel as it is.

A route can also give a whole **channel URL of the person's own**, like `ntfy://ntfy.example/my-topic` or
`discord://<id>/<token>`, written as the notify module's README shows under *On-call* (the URLs its version 1 used). Since UniDash then sends from the server to
an address someone typed, the notify source only takes them when its *Own channels* setting is `yes`. Such a URL is a
secret: it's never shown again (the page shows `ntfy://…`), and saving the routes keeps it.

*Save and send a test* sends "UniDash on-call test" through each route and shows how each went. People without a
route show as *can't be paged* to admins, and a page that reaches nobody says so in its log.

## Schedules

A schedule is one or more **layers**, each a rotation:

- **People, in turn**: user names, in the order they take over.
- **First hand-over**: a date and time, like `2026-11-16 09:00`. Turns count from it; before it the layer has nobody.
- **Each turn**: a day, a week, two weeks, or any number of days.
- **Only at these times**: optional hours on chosen days, like Monday to Friday 09:00–17:00. Outside them the layer
  has nobody, so a layer below shows through. Hours past midnight belong to the day they start.

The **last** layer with someone on call wins. A common setup: a weekly layer of everyone, and on top of it an
office-hours layer for the day team. **Overrides** beat every layer: someone covers a span (a holiday, a swap).
Admins and the schedule's own people add and remove overrides; admins edit the rest.

Times are in the schedule's **time zone** (empty: the server's). Hand-overs keep their time of day across daylight
saving time: a 09:00 hand-over is at 09:00 before and after the clocks change. One the clock skips in spring
(02:30) happens when it jumps (03:00); one that happens twice in autumn happens once.

Each schedule shows who's on call **now** (until when, and through which layer or an override) and **next**, and
the page has a **calendar** of the next week to eight weeks, a row per schedule.

## Escalation chains

A chain is a list of **steps**. Each step notifies:

- **who's on call** on a schedule at that moment,
- some **people**, and/or
- **everyone in a group** of the organization,

then **waits** (default 5 minutes, from 1 minute to 24 hours) before the next step. After the last step's wait it
**starts over** as many times as it says (0 to 10), then stops, saying nobody acknowledged. Everyone is notified
through all their contact routes at once.

For example *platform*: who's on call on *platform*, then 10 minutes; the team lead, then 30 minutes; everyone in
*ops*, then 30 minutes; start over once.

A schedule a chain uses can't be deleted. A chain deleted while it pages ends its pages at their next step.

## Paging

- **From alerts**: a route of the scheduler module can page a chain instead of sending to a notify source:
  `{"match": {"severity": "critical"}, "chain": "platform"}` (in the widget: *Send to → Escalation chain platform*).
  Each alert gets a page of its own, keyed by the rule and the alert's labels, so the same alert again joins its open
  page instead of paging again. With *Also run the actions when it's resolved* on the rule, the alert's end
  resolves the page. Quiet hours don't hold pages, since the schedule already says who's awake. Grouping only
  delays pages; each alert is still its own. See the scheduler module's README.
- **By hand**: *Page* on the on-call page, for whoever may page.
- **From incidents** and other parts of the server, through the function documented at the top of `src/oncall.go`.

A page opens **triggered** and runs its chain's first step at once. Its log on the on-call page says each step, who
was notified through which route and how it went.

## Acknowledging and resolving

**Acknowledged** stops the escalation; **resolved** closes the page. Both go in the audit log with who did it and
how, and in the page's log.

Every notification has a **link** (in the text, or what tapping it opens). It opens UniDash, logs you in if needed,
and shows the page with *Acknowledge* and *Resolve*: one click. The link is signed and works for 7 days; it says
who it was sent to, and acts as whoever is logged in to the page's organization; someone logged in to another
organization acts by the link's own right, as the person it was sent to.

For links that work from a phone, set the server's public address (*Server settings → Login → Public address*),
like `https://dash.example.com`; without it links use the address the server's modules reach it on, which
usually only works on the server itself.

The on-call page has the same buttons on every open page, and the widget links to it.

### ntfy

Notifications have **Acknowledge** and **Resolve** buttons. They're sent by the ntfy app straight to UniDash (the
phone must reach UniDash's public address), with the link's own right, so they need no login, and they act as the
person the notification was sent to.

### Telegram

By default a message has an **Acknowledge or resolve** button that opens the link (when the public address is
`https://`: Telegram refuses some other links, and the whole message with them).

For buttons that answer inside Telegram, without a browser:

1. Add `?callbacks=1` to the channel: `tg: telegram://123456:AAH…@987654321?callbacks=1`.
2. Point the bot's webhook at UniDash, once (UniDash must be reachable from the internet over HTTPS, on port 443,
   80, 88 or 8443):

   ```sh
   curl "https://api.telegram.org/bot<token>/setWebhook?url=https://dash.example.com/api/oncall/telegram"
   ```

Messages then have **Acknowledge** and **Resolve** buttons; pressing one acts as the person the message was sent to
(the log adds the Telegram user who pressed it), and Telegram shows the answer. With a webhook set, `getUpdates`
stops working, so find chat ids before (the notify module's README says how); `deleteWebhook` undoes it.

### Slack and Discord

Their incoming webhooks can't carry buttons that call back: that needs a Slack app with *Interactivity* or a Discord
application with an interactions endpoint, both reachable from the internet and verified by their signatures, which
UniDash doesn't do (yet). Slack and Discord notifications have the link, which works the same.

## The widget

*Built in → Who's on call* shows each schedule's person on call now, until when and who's next, and how many pages
are open, linking to the on-call page. Its options pick one schedule. It's for logged-in viewers.

## People leaving

When a user is deleted (or leaves an organization, for that organization):

- their contact routes go;
- they leave every rotation, and the layers go on with the others (a layer left with nobody shows the ones below
  it); overrides for them go;
- they leave chains' steps, and a step left with nobody to notify goes, so escalation doesn't wait for nothing;
- schedules and chains they were taken out of are flagged on the on-call page ("amy was removed from it…") until
  an admin checks and saves them;
- pages they had acknowledged go back to triggered and escalate again from the first step, since nobody has them
  now; the page's log says why;
- links sent to them only work for someone logged in.

Deleting an organization deletes its schedules, chains and pages, so their links stop working, and its contact
routes. Provisioned ones are refused, as for its other provisioned items.

## Resolved pages

Resolved pages are kept for 30 days, then forgotten (looked at every hour), with at most 500 pages in all.
Server admins change how long under the sliders button on *Paged now* (or the `oncall` setting of
[provisioning](provisioning.md#server-settings)).

## In a cluster

Schedules, chains, contact routes and pages are in the shared state (PostgreSQL). Escalation runs on the instance
holding the `rules` lease, looking every 5 seconds, up to 8 pages side by side. A page keeps which step comes next and when, so when that
instance goes away, the next one carries on from there. A step is saved after its notifications went out, so one cut
short by a failover runs again rather than not at all. Links are signed with a key in the shared state, so any
instance takes them.

## Who may do what

| | |
|---|---|
| see schedules, chains and pages; acknowledge and resolve | every member of the organization |
| add and remove overrides on a schedule | admins and the schedule's people |
| create, edit and delete schedules and chains | the organization's admins |
| page a chain | admins, users given *On-call → Page an escalation chain* under Users, and server sources without *Runs as* |
| see and change contact routes | the person, and admins |

Schedules and chains can come from [provisioning](provisioning.md#on-call) files; they're read-only in the UI
then, except their overrides.

## The API

All under `/api/oncall`, as the logged-in user or an API token:

| | |
|---|---|
| `GET /api/oncall` | schedules (with `now` and `next`), chains, open pages and those resolved in the last week, people (with `reachable`), groups and notify sources (with their channels' names) |
| `GET /api/oncall/schedules/{name}/shifts?from=&to=` | who's on call when: `[{user, from, to, layer}]`, RFC 3339 times, at most 92 days; 14 days from now by default |
| `PUT /api/oncall/schedules/{name}` | `{"zone": "Europe/Rome", "layers": [{"name": "Primary", "people": ["amy", "tony"], "start": "2026-11-16T09:00", "days": 7, "only": [{"days": ["mon", "fri"], "from": "09:00", "to": "17:00"}]}], "overrides": [...]}` |
| `DELETE /api/oncall/schedules/{name}` | |
| `POST /api/oncall/schedules/{name}/overrides` | `{"user": "ben", "from": "2026-11-20T18:00", "to": "2026-11-21T08:00"}` |
| `DELETE /api/oncall/schedules/{name}/overrides/{id}` | |
| `PUT /api/oncall/chains/{name}` | `{"steps": [{"schedule": "platform", "wait": "10m"}, {"users": ["tony"], "group": "ops", "wait": "30m"}], "repeat": 1}` |
| `DELETE /api/oncall/chains/{name}` | |
| `POST /api/oncall/chains/{name}/page` | `{"title", "text", "severity", "link", "key"}` → `{"id", "state"}`; an open page with the same `key` takes it. With `"state": "resolved"` (and the key) it resolves that page instead |
| `GET`/`PUT /api/oncall/contacts/{user}` | `[{"source": "notify", "channel": "mail", "to": "amy@example.com"}]` |
| `POST /api/oncall/contacts/{user}/test` | sends a test through each route |
| `POST /api/oncall/pages/{id}/ack`, `…/resolve` | |
| `GET /api/oncall/link/{token}` | the page a link is for, and who it was sent to (logged in) |
| `POST /api/oncall/ack/{token}`, `…/resolve/{token}` | with the link's own right; what ntfy's buttons call |
| `POST /api/oncall/telegram` | Telegram's webhook |
| `PUT /api/oncall/settings` | `{"keepDays": 30}`, server admins |

Names of schedules and chains are lowercase letters, digits and dashes, and unique on the server, as groups' are.
