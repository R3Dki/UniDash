# Synthetic checks and load tests

Two modules from [UniDash-Modules](http://192.168.1.51:3000/tony/UniDash-Modules) test your services from the outside,
as Grafana's synthetic monitoring and k6 do: `probe` checks that things answer, on a schedule, and `load` sends many
requests at once to see how they hold up. Both are UniDash's own code (`unidash probe` and `unidash load`), so they need
no other programs, and both run on the server or on any agent.

- [Probes](#probes)
  - [Checks](#checks)
  - [What a run reports](#what-a-run-reports)
  - [Charts, alerts and SLOs](#charts-alerts-and-slos)
  - [From several places](#from-several-places)
- [Load tests](#load-tests)
  - [Scenarios](#scenarios)
  - [Starting and stopping](#starting-and-stopping)
  - [What a run reports](#what-a-load-test-reports)
- [Running them by hand](#running-them-by-hand)

## Probes

Install the `probe` module where the checks should run from (`sudo unidash module install modules/probe`), then on
the server add it as a source (*Server settings → Server sources → Add*), or for an agent fill in its settings under
*Server settings → Agents → Configure*. Put its widget on a dashboard: a row per check with its state, group, target,
latency, certificate days left and last error, *Run now* and *New check*, filters by group or failing ones, and
charts of latency, uptime over the range and HTTP's phases (its card options pick which).

| Setting | |
|---|---|
| Checks | not a setting any more: rows of the module's `checks` records, made and edited in its widget (*New check*); the module's *Edit checks* button (*Server settings → Users*) says who may. Changes apply live. A version-1 *Checks* setting moves into rows once by itself |
| *Secrets* | `name=value` lines, used as `${name}` in the checks, for tokens and passwords; secret, so never shown again, and hidden as `***` in errors and notes (values of 4 characters or more) |
| *Seconds between runs* | for checks that don't set their own `every`; default 60 |

As a server source of an organization other than the main one, probes and load tests may not reach the server
itself, loopback or link-local addresses (cloud metadata): such a check fails with "… is internal to the server",
unless a server admin ticks *May reach internal addresses* for the source ([security](security.md#outbound-requests)).
Whoever may edit checks can point one at an address of their own with a secret in it: give *Edit checks* only to
those you'd trust with the secrets.

### Checks

A check's row holds `name` (unique: rules read `checks.<name>`), `group`, `enabled`, `every`, `timeout`, and its
kind's options as an object in that kind's column (`http`, `steps`, `tcp`, `ping`, `dns` or `cert`): the same options
as below, which the form in the widget fills in. The lines and the JSON below are what `unidash probe -checks` takes
when run by hand, and what a version-1 *Checks* setting held.

The quick way is one check per line, `name: target`:

```
site: https://example.com/health
nas: tcp nas.lan:445
gateway: ping 192.168.1.1
mail: dns example.com MX @1.1.1.1
shop: cert shop.example.com
```

Names are letters, digits, `_` and `-`. Each line takes the defaults below; for anything more, write the checks as a
JSON list instead:

```json
[
  {"name": "site", "url": "https://example.com/health", "match": "ok", "every": 30},
  {"name": "api", "type": "http", "method": "POST", "url": "https://api.example.com/v1/ping",
   "headers": {"Authorization": "Bearer ${api_token}", "Content-Type": "application/json"}, "body": "{\"hello\": 1}",
   "status": "200-299", "regex": "\"status\":\\s*\"up\"", "timeout": 5},
  {"name": "redis", "type": "tcp", "host": "redis.lan:6379", "send": "PING\r\n", "expect": "PONG"},
  {"name": "gateway", "type": "ping", "host": "192.168.1.1", "count": 5},
  {"name": "mail", "type": "dns", "host": "example.com", "record": "MX", "answers": ["mail.example.com"], "server": "1.1.1.1"},
  {"name": "shop", "type": "cert", "host": "shop.example.com:443", "days": 14},
  {"name": "login", "type": "steps", "steps": [
    {"name": "sign in", "method": "POST", "url": "https://app.example.com/api/login",
     "body": "{\"user\": \"probe\", \"password\": \"${password}\"}", "extract": {"token": "json:data.token"}},
    {"name": "profile", "url": "https://app.example.com/api/me", "headers": {"Authorization": "Bearer ${token}"},
     "match": "probe", "extract": {"id": "json:user.id"}},
    {"name": "orders", "url": "https://app.example.com/api/users/${id}/orders"}
  ]}
]
```

Every check takes `name`, `type`, `every` (seconds between runs, at least 1) and `timeout` (seconds a run may take,
default 10, at most 120). `type` can be left out for an HTTP check with a `url`, or a steps check with `steps`.

| Type | Options |
|---|---|
| `http` | `url`; `method` (default GET), `headers`, `body`; `status`: the codes that pass, like `200`, `200-299,301` or `2xx` (default 200-399); `match`: text the answer must contain; `regex`: a regular expression it must match ([Go's syntax](https://pkg.go.dev/regexp/syntax)); `redirects`: how many to follow (default 10; 0 takes the redirect itself as the answer); `insecure`: true skips checking the certificate |
| `steps` | `steps`: up to 20 HTTP requests in order, each with the options of `http` (and a `name`), plus `extract`; cookies carry from one to the next, as in a browser. The check fails at the first step that fails, saying which. `redirects` and `insecure` go on the check |
| `tcp` | `host` as `host:port`; `send`: text sent once connected; `expect`: text the answer must contain |
| `ping` | `host`; `count`: echoes (default 3); `port`: the TCP port tried when ICMP isn't allowed (default 80) |
| `dns` | `host`: the name to look up; `record`: `A`, `AAAA`, `CNAME`, `MX`, `TXT`, `NS` or `SRV` (default A); `answers`: each must be among the answers (case doesn't matter, nor the final dot); `server`: the resolver to ask, `host` or `host:port` (default the machine's) |
| `cert` | `host` as `host:port` (default port 443); `days`: fewer days left than this fails (default 7); `insecure`: true checks only the dates, not the chain and the name |

**Values from one answer into the next**: a step's `extract` names values and where to find them, and later steps
use them as `${name}` in their `url`, `headers`, `body` and `match`:

- `"json:data.items[0].id"`: a path into a JSON answer, keys and list indexes (`data.items.0.id` is the same; a leading
  `$.` is fine);
- `"regex:token=([a-z0-9]+)"`: the first group of a regular expression, or the whole match without one;
- `"header:Location"`: a header of the answer.

A value that isn't there fails the step. Secrets are `${name}` values too, in every check. A `${name}` with no value
stays as it is, so the mistake shows in the answer.

**Ping without root**: Linux lets a user send pings only when its group is in `net.ipv4.ping_group_range`; many
systems allow every group (`0 2147483647`), some none. Where it isn't allowed and UniDash isn't root, a ping check
connects to a TCP port instead (`port`, default 80): a host that answers, even by refusing the connection, is up. Its
runs then say so in their `note`. To allow real pings for the service's user:

```bash
echo 'net.ipv4.ping_group_range = 0 2147483647' | sudo tee /etc/sysctl.d/90-ping.conf && sudo sysctl --system
```

**Certificates**: an HTTPS check reports its certificate's days left too, and fails when the certificate isn't valid
for the name or isn't signed by an authority the machine trusts (unless `insecure`). A `cert` check is for when the
expiry is all you want, or for ports that aren't HTTP (mail servers' 465 and 993, say). Both take the soonest expiry of
the certificates the server sends, so an intermediate about to expire shows too.

### What a run reports

Each run of each check is one message, saved in the module's history:

```json
{"check": "site", "type": "http", "target": "https://example.com/health", "up": 1, "duration": 0.231, "dns": 0.012,
 "connect": 0.02, "tls": 0.045, "ttfb": 0.18, "status": 200, "days_left": 63.2, "down": 0, "checks": {"site": 1, "nas": 1}}
```

| Field | |
|---|---|
| `check`, `type`, `target` | which check, its type, and what it checks |
| `up` | 1 if it passed, 0 if not |
| `duration` | seconds the run took; for ping, the average round trip |
| `dns`, `connect`, `tls`, `ttfb` | HTTP's phases, in seconds: looking up the name, connecting, the TLS handshake, and the first byte of the answer from the start (of the last answer, when it followed redirects). TCP has `connect`, a cert check `tls`. Each is left out when it didn't happen, like `dns` for an address |
| `status` | HTTP's status code (the last step's, for steps) |
| `days_left` | days until the first certificate expires |
| `loss` | for ping, the share of echoes with no answer, 0 to 1 |
| `answers` | for DNS, what came back |
| `steps` | for steps, each one's `name`, `status`, `duration` and `error` |
| `error` | why it failed, in words: `status 503, expected 200-399`, `timed out after 10s`, `the answer doesn't contain "ok"` |
| `note` | what it did instead, like a TCP connection for a ping |
| `down`, `checks` | how many of this machine's checks fail now, and each one's latest `up` |
| `uptime` | 100 if it passed, 0 if not, so its average over a range is the uptime in % |
| each check's state | for the widget: every check's latest state, group, latency and error, the failing ones and the groups |

### Charts, alerts and SLOs

Every run is a row of the feed's history, with its fields as labels, so LogQL charts and alerts on them like any
reading ([Searching logs](../README.md#searching-logs)). A check is the label filter `| check="site"`:

```
avg_over_time({feed="desk/probe"} | check="site" | unwrap duration [5m])           the site's time, from desk
min_over_time({module="probe"} | unwrap up [5m]) by (agent, check)                  every check from every place
min_over_time({module="probe"} | type="cert" | unwrap days_left [1h]) by (check)    certificates' days left
sum by (check) (count_over_time({feed="desk/probe"} | up == 0 [1h]))                failed runs per check
```

A run's fields are labels of the series only when something groups by them, the range function (`… by (check)`)
or the aggregation around it (`sum by (check) (…)`): otherwise each run's own duration would make a series of its own.

- **Alerts**: a scheduler rule on a query, like `min_over_time({module="probe"} | unwrap up [3m]) by (agent, check) < 1
  for 3m`, fires once for each check that fails for three minutes, from each place, and resolves when it passes
  again. Or a rule on live data: `desk/probe down` above 0 (any check failing), or `desk/probe checks.site` below 1
  (one check).
- **SLOs**: an objective on `up = 1`, or on `duration < 0.5` for speed. For one check of several, give its good and
  total as queries: `sum(count_over_time({feed="desk/probe"} | check="site" | up == 1 [5m]))` and the same without
  `| up == 1`.
- **History**: rows stay as they came for *Keep as received for* (*Server settings → History*, 7 days by
  default), then are averaged into points, every 5 minutes and later every hour, as all history is. The probe's
  history key keeps each check's points apart (see [History tables](modules.md#history-tables)), so `| check="site"`
  works for as long as history is kept, and an SLO over 30 days per check reads its own points.

### From several places

Install the probe on several agents with the same checks, and each one is a feed of its own: `home/probe`,
`office/probe`, `vps/probe`. Put a card per place on a dashboard to see them side by side; queries tell them apart by
`agent`, as `min_over_time({module="probe"} | unwrap up [5m]) by (agent, check)` does. On the server, add the module several times to
check different things under different names (`server/probe-public`, `server/probe-lan`).

An agent keeps the checks it read last in its state folder and runs those when it starts while the server can't be
reached; it takes the server's again once it's back. Results from while it was away are sent then (up to 4096
messages or 16 MB; past that the checks wait) and saved at the time they ran, so charts and uptime show them then, not
as a burst when it comes back, and SLOs fill in those 5 minutes again so the results count there. A result older than
7 days is dropped.

## Load tests

Install the `load` module where the requests should come from, add it as a source on the server or configure it on an
agent, and put its widget on a dashboard: *Start* and *Stop*, live requests a second, users and p95 latency, and at the
end the summary with each threshold passed or failed.

Only test servers you run, or have permission to test: a load test is, to its target, a small denial-of-service.

| Setting | |
|---|---|
| Scenarios | not a setting any more: rows of the module's `scenarios` records (one per scenario: the JSON below, plus `note`), made and edited in its widget; the module's *Edit scenarios* button says who may. A version-1 *Scenario* setting moves into the row `s1` once by itself |
| *Secrets* | `name=value` lines, used as `${name}` in the scenarios; hidden as `***` in `last_error`. Only scenarios in the records get them: a scenario given as JSON with the press (below) runs without them |
| *Most users* | the most virtual users a run may have on this machine: 50 by default |
| *Longest run* | seconds a run may last: 600 by default |

The two limits keep a small machine (or a mistyped scenario) from flattening itself: a scenario past them is refused
before it starts, saying which. Raise them on machines that can take more.

### Scenarios

```json
{
  "name": "shop",
  "stages": [
    {"duration": 30, "target": 20},
    {"duration": 120, "target": 20},
    {"duration": 15, "target": 0}
  ],
  "think": 1,
  "requests": [
    {"name": "home", "url": "https://shop.example.com/", "match": "Welcome",
     "extract": {"csrf": "regex:name=\"csrf\" value=\"([^\"]+)\""}},
    {"name": "sign in", "method": "POST", "url": "https://shop.example.com/login",
     "headers": {"Content-Type": "application/x-www-form-urlencoded"}, "body": "csrf=${csrf}&user=load&password=${password}"},
    {"name": "basket", "url": "https://shop.example.com/basket", "status": 200, "think": 3}
  ],
  "thresholds": {"p95": 0.5, "errors": 0.01, "checks": 0.99}
}
```

Each **virtual user** makes the requests in order, again and again, waiting `think` seconds after each, with its own
cookies and its own extracted values, as a person in a browser would.

| Field | |
|---|---|
| `name` | shown in the widget and saved with the run |
| `stages` | up to 20: each moves the users evenly from where the last one left them (or from `vus`) to `target` over `duration` seconds. The same target twice holds; 0 ramps down |
| `vus`, `duration` | instead of stages: that many users from the start, for that many seconds |
| `requests` | up to 50, each with the options of a probe's HTTP check (`url`, `method`, `headers`, `body`, `status`, `match`, `regex`, `extract`) and its own `think` |
| `think` | seconds each user waits after each request, 0 to 60; default 1. 0 sends requests back to back, as fast as the server answers |
| `timeout` | seconds a request may take; default 10 |
| `insecure` | true skips checking certificates |
| `thresholds` | what makes the run pass (below); without any, a run with requests passes |

A request **fails** (an error) when it gets no answer or a status outside its `status` (default 200-399). Its **checks**
are `match`, `regex` and `extract`, looked at when an answer comes; requests without them have no checks.

| Threshold | Passes when |
|---|---|
| `avg`, `p50`, `p90`, `p95`, `p99`, `max` | the requests' time (seconds) is at most the limit: `"p95": 0.5` is 95 % of requests within half a second |
| `errors` | the share of failed requests is at most the limit, 0 to 1: `"errors": 0.01` is 1 %, `0` is none |
| `checks` | the share of checks passed is at least the limit, 0 to 1 |
| `rps` | the requests a second, over the whole run, are at least the limit |

Quantiles are counted in buckets 5 % wide, so they can read up to 5 % high; a run of hours takes as little memory as
one of seconds.

### Starting and stopping

- **The widget**: each scenario's *Start* runs it (it asks first), *Stop* ends the run. Who may press them is set
  per user under *Server settings → Users*, like any button.
- **A rule**: a scheduler step pressing a load source's button, `{"press": "server/load", "button": "start"}`, with
  `"args": {"scenario": "shop"}`: a scenario's name or key (none: the only one), like a nightly test before the
  office opens. JSON there (up to 4 KB) runs a scenario of its own: anyone who may press *Start* can give one, so it
  runs without the *Secrets* setting's values (its `${name}` stay as written); put a scenario that needs them in the
  records.
- **The API**:

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"args": {"scenario": "{\"vus\": 5, \"duration\": 60, \"requests\": [{\"url\": \"https://example.com/\"}]}"}}' \
  "https://unidash.lan:8080/api/feeds/office/load/actions/start"
```

One run at a time per machine: *Start* while one runs says so. To load a service from several places at once, start
the module on each agent, from a card each or through the API. Saving the module's settings restarts it, which ends a
run; editing scenarios doesn't.

### What a load test reports

Every second while it runs:

```json
{"state": "running", "run": 1763200000000, "scenario": "shop", "elapsed": 12, "planned": 165, "users": 8,
 "rps": 7.9, "errors": 0, "p50": 0.021, "p95": 0.06, "p99": 0.09, "checks": 1}
```

`run` is when it started (Unix milliseconds), `elapsed` and `planned` its seconds so far and in all, `rps` the requests
answered that second, `errors` how many of them failed, and `last_error` the last failure's reason. For the widget's
live charts each second also carries `progress` (0 to 1), `thresholds` (how each stands so far), `must` (which ones
fail the run) and `timeline` (the run so far, up to 120 points, merged as it grows); the last 50 runs' summaries are
kept in the module's `results` records too, newest first. When it ends, a
summary of the whole run:

```json
{"table": "runs", "state": "passed", "run": 1763200000000, "scenario": "shop", "duration": 165, "users": 20,
 "requests": 2490, "errors": 3, "error_share": 0.0012, "rps": 15.1, "avg": 0.03, "p50": 0.021, "p90": 0.05,
 "p95": 0.06, "p99": 0.09, "max": 0.4, "checks": 0.998, "passed": true,
 "thresholds": [{"name": "checks", "limit": 0.99, "value": 0.998, "ok": true}, {"name": "errors", "limit": 0.01,
 "value": 0.0012, "ok": true}, {"name": "p95", "limit": 0.5, "value": 0.06, "ok": true}]}
```

`state` is `passed` or `failed` by the thresholds, or `stopped` when it was stopped early (`passed` still says how its
thresholds came out); `users` is the most there were at once. The seconds are saved in the module's history, with
their scenario, and the summaries in its `runs` table (`load/runs`), whose fields are named apart (`runs/p95`, a label
`runs_p95` in queries), so charts of the seconds never mix in a run's totals. Both chart:
`max_over_time({feed="office/load"} | scenario="shop" | unwrap p95 [1m])` for a run's latency, or
`last_over_time({feed="office/load"} | unwrap runs_rps [1d]) by (runs_scenario)` for each scenario's last run of the
day. The seconds and the runs are kept apart by scenario as they're averaged, too.

## Running them by hand

Both run outside UniDash too, printing their messages, which is handy for trying checks and scenarios:

```bash
unidash probe -once -checks 'site: https://example.com
gw: ping 192.168.1.1'
```

```bash
unidash load -run shop.json    # exits 0 if the run passed, 1 if not: usable in a deploy script
```

`-once` runs each check once and exits; without it, they run on their schedule until stopped. Secrets come from
`$SETTING_SECRETS`, and the limits from `$SETTING_MAX_USERS` and `$SETTING_MAX_DURATION`.
