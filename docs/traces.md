# Traces and profiles

UniDash keeps **traces** (the spans OpenTelemetry, Zipkin and Jaeger clients send, each one a step of a request
through your services) and **profiles** (where programs spend their CPU time and memory, as Pyroscope and
OpenTelemetry profilers send them), next to its logs, from a Raspberry Pi to a cluster. Grafana's Tempo and Pyroscope
data sources can read them, as its Loki data source reads the logs.

## Storage and retention

Spans and profiles are kept in the log store (`/var/lib/unidash/logs.sqlite`), in streams of their own, so everything
the log store does works for them too: compression, object storage, a cluster's copies and shared storage, backups,
organizations, limits and deleting an organization's data. Log searches (LogQL, Explore's logs, Grafana's Loki data
source, alerts and recording rules) never see them, and label lists never show their labels.

- **Spans**: a stream per service and source: labelled `service_name`, `feed`, `module` and `agent`, and the span
  labels the module names (by default `service_namespace` and `deployment_environment`, from the resource's
  attributes). A service is usually one stream, holding many traces. Each span keeps its trace and span ids, parent,
  name, start and duration, kind, status, attributes, events and links.
- **Finding a trace**: each chunk of spans (a stream's spans compressed together, written every few minutes) keeps a
  small filter of the trace ids in it, about 10 bits each. Finding a trace reads only the chunks whose filter may hold
  it, about 1 in 100 of the others by chance, and the spans not written to a chunk yet. In a cluster, every instance
  answers from its own filters, and shared storage keeps them in its index.
- **Profiles**: a stream per service, profile type and source: labelled `service_name`, `__type__` (Pyroscope's
  profile type id, like `process_cpu:cpu:nanoseconds:cpu:nanoseconds` or `memory:inuse_space:bytes:space:bytes`),
  `feed`, `module`, `agent`, and the sender's labels the module keeps. A profile with several types is kept as one
  per type, as it came, uncompressed in its chunk. How they're merged, sent and looked at, their API and Grafana's
  Pyroscope data source: [docs/profiles.md](profiles.md).

*Server settings → History* sets how long they're kept, as it does for log lines:

| | Default | With the Small profile |
|---|---|---|
| *Keep spans for* | 7 days | 3 days |
| *Keep raw profiles for*: each profile as it came, before they're merged into one a minute | 1 day | 6 hours |
| *Keep profiles for* | 30 days | 7 days |

Picking a profile under *Server settings → Rules* sets these three to its times. 0 keeps them until the log store is
full. *Exceptions* take them too, for a module (`otlp`: spans 14 days) or a feed, and an organization with settings of
its own has its own times. The log store's size limit counts spans and profiles with the log lines, the oldest going
first whatever they are, and so do an organization's *Stored log bytes* and *Longest retention*.

*Server settings → Rules → Traces and profiles* holds their limits, which the profile fills in:

| | Small | Server | Cluster node |
|---|---|---|---|
| *Spans a second per feed*: faster sources are slowed down, not cut off | 2,000 | 50,000 | 200,000 |
| *Longest profile*, uncompressed: bigger ones are refused, saying so | 1 MB | 4 MB | 4 MB |
| *Spans read per search*: a search that would read more shows the traces found so far, marked partial; a metrics query stops with an error | 100,000 | 5,000,000 | 20,000,000 |

Organizations and users may also have limits of *Spans a second* and *Profile bytes a second* (Settings →
Organizations, Settings → Users), held for the whole cluster as the lines a second are.

They come in from modules (see [Trace and profile modules](modules.md#trace-and-profile-modules)), and on UniDash's
own port with an API token of full access whose user may see pushed logs, into the feed `server/push`, as
`/v1/logs` takes logs: spans at `POST /v1/traces` (OpenTelemetry, protobuf or JSON), `POST /api/v2/spans` and
`/api/v1/spans` (Zipkin) and `POST /api/traces` (Jaeger's Thrift over HTTP), and profiles at
`POST /v1development/profiles` and `/v1/profiles` (OpenTelemetry), and Pyroscope's `POST /ingest` and
`POST /push.v1.PusherService/Push` (Connect, JSON or protobuf, as Grafana Alloy's `pyroscope.write` sends; not gRPC). Pushes over a limit get 429, refused spans are counted in
OpenTelemetry's answer, and a profile over *Longest profile* gets 400 saying so. As with logs, *safe* durability
(under *Rules*) answers a push once its spans and profiles are in the log store's log on disk.

## Getting traces in

Three modules from UniDash-Modules take traces on ports of their own, as a collector would, so programs and
collectors already set up for OpenTelemetry, Zipkin or Jaeger only need a new address. Add one under *Server
settings → Server sources*; its README shows how to point an OpenTelemetry Collector, Grafana Alloy, an SDK or a
client at it. Each runs `unidash receive` (see [Receivers](modules.md#log-modules)). Their cards show what comes
in, by service, the slowest and failing operations, the latest traces and what they refused; their *Over time* card
charts spans a second, the error rate and p95 by service over the dashboard's time range, from the receiver's
history.

| Module | Takes | Ports |
|---|---|---|
| `otlp` (*OpenTelemetry*) | OTLP logs, traces and profiles: over HTTP, protobuf or JSON (`POST /v1/logs`, `/v1/traces`, `/v1development/profiles`), and over gRPC | `:4318` HTTP, `:4317` gRPC |
| `zipkin` | Zipkin spans: v2 JSON and protobuf (`POST /api/v2/spans`), v1 JSON (`POST /api/v1/spans`) | `:9411` |
| `jaeger` | Jaeger clients' Thrift over UDP (compact and binary) and HTTP (`POST /api/traces`), Jaeger agents' gRPC (`PostSpans`) | `:6831` and `:6832` UDP, `:14268` HTTP, `:14250` gRPC |

- **Push key**: each module's *Push key*, when set, is what senders must send as `Authorization: Bearer KEY` (over
  gRPC, the `authorization` header) or as a basic auth password. Jaeger's UDP ports can't carry one: limit who can
  reach them with a firewall, or turn them off. Without a key, anyone who can reach the ports can push.
- **gRPC** is HTTP/2 without TLS (what exporters call `insecure`), or TLS with `-tls-cert` and `-tls-key` when the
  receiver is run by hand. Messages may be gzipped; zstd isn't taken. Either OpenTelemetry port takes either
  protocol.
- **Bodies** may be gzipped, up to 10 MB each once unpacked. By default one request holds at most 100,000 spans
  (and the `otlp` module's logs: 100,000 records), 500,000 attributes, and a JSON body at most 500,000 objects and
  arrays (a Thrift one 500,000 structs and list elements); past those it's refused, saying to send smaller batches.
  A body must arrive within 30 seconds of its headers: 16 are read at once and 4 decoded, so slow senders can't
  hold up the others. The receivers' flags change these (see [Receivers](modules.md#log-modules)), and *Rules →
  Pushes* for UniDash's own port, with the profile.
- **What a span keeps**: its ids (lower-case hex; Zipkin's 64-bit trace ids get zeros in front), parent, trace state
  and flags, name, start, duration, kind, status and message, the instrumentation scope (name, version and
  attributes), its attributes, the resource's (`service.name` among them, which names its stream), events and links.
  Zipkin's endpoints and Jaeger's process become the resource's `service.name` and attributes; their tags become
  attributes, except the ones that say the kind and the status (`span.kind`, `error`, `otel.status_code`,
  `otel.status_description`), the trace state (`w3c.tracestate`) and the scope (`otel.scope.name`). Jaeger's flags
  are kept as they are (1 sampled, 2 debug). Zipkin's annotations and Jaeger's logs become events, and Jaeger's
  references the parent and links. A Zipkin span shared by a client and a server gets a second id for the server's
  half, so the trace stays a tree.
- **Huge spans are cut** so one always fits: a name, status message, attribute name or text value over 32 KB is cut
  there and ends in `…`; past 128 attributes in a set (the span's, the resource's, the scope's, an event's or a
  link's), 128 values in a list, 128 events or 128 links, the rest go; and past 512 KB of text in the whole span, so
  do its remaining attributes, events and links. Such a span is still kept, and counted as cut. The resource's and
  the scope's attributes, which a batch's spans share, are cut once, each to 128 KB of text, and stay shared. A
  request's spans may print as 64 MB at most by default, what they share counted for each: the spans past that are
  refused.
- **Refused spans**: a span with a bad trace or span id, or without a start time, is left out and the rest are kept.
  OpenTelemetry senders are told how many were refused or cut in the reply (OTLP's partial success); the others'
  are noted in the module's log, at most once a minute.
- **A busy port**: if an extra port (OpenTelemetry's or Jaeger's gRPC, Jaeger's UDP ports) is taken, say by a
  collector on the same machine, the module says so in its log once and runs without it; set that port to `off` or
  to a free one. Only the main port (*Listen on*) being taken stops it.

## Tail sampling

Busy services send far more traces than anyone looks at. **Tail sampling** keeps the ones worth keeping whole, and
drops the rest whole, so a kept trace never misses spans to sampling. It's off by default: every span is kept. Turn
it on under *Server settings → Traces*:

| Setting | Default | |
|---|---|---|
| *Tail sampling* | off | |
| *Keep every trace with an error* | on | a trace with any span whose status is error is kept |
| *Keep every trace slower than* | 1 second | from its first span's start to its last one's end; 0 keeps none for being slow |
| *Share of the rest kept* | 10 % | picked by trace id, so every instance picks the same traces |
| *Shares by service* | none | a share of its own for the traces a service starts, instead of the one above |
| *Wait after a trace's last span* | 10 seconds | 1 to 600 |
| *Memory for waiting spans* | 512 MB, 32 MB with the Small profile | picking a profile under *Rules* sets it |

- **Waiting.** Spans come in as usual (receivers, modules, pushes to UniDash's port, agents), and are checked and
  held to *Spans a second per feed* then. Each trace's spans then wait, in memory and on disk, until no span of it
  has come for *Wait*, and the trace is decided: kept if it has an error or is slow, else by chance. A trace's service, for its
  share, is its root span's (the one without a parent), or its first span's while the root hasn't come. Kept spans
  go to their streams as if sampling were off.
- **Late spans** of a decided trace follow its decision for 10 minutes: kept straight away, or dropped. Past that
  (or past about a tenth of *Memory* of remembered traces), a late span starts a trace of its own.
- **Memory full.** When the spans waiting reach *Memory*, the traces that have waited longest are decided early, so
  a slow trace may be decided before its last spans come; those then follow its decision.
- **On disk.** Spans waiting are also written to a journal, `tailsample/` in the data folder, so a crash doesn't lose
  them: on the next start they wait again for what's left of their wait, or are decided at once if it's over. It
  follows *Durability* under *Rules*: with *safe* (the default), a sender is answered once its spans are on disk on
  the instance that decides (one sync for every batch waiting on it); with *fast*, once they're written, which
  outlives UniDash crashing but not the machine losing power. A trace's decision is noted there too, a kept one's
  once the log store has saved its spans, so a trace isn't decided twice and kept spans aren't lost between the two.
  When the log store doesn't take a kept trace's spans (a full disk, too few ingesters), the trace waits again and is
  written once its wait is over, up to 10 times; late spans of a kept trace that can't be saved are refused, so their
  sender sends them again.
  The journal holds about what waits, plus at least 4 MB of decisions: past that it's written again with only what
  still waits. On a clean stop, every trace waiting is decided at once, its kept spans stored and the journal
  removed; spans coming in while it stops are decided as they come. Turning sampling off decides the traces waiting
  at once.
- **Counted.** The feed `server/unidash` says, every 10 seconds, the traces kept and dropped and the spans dropped
  in those 10 seconds (`traces.kept`, `traces.dropped`, `traces.spansDropped`), and the spans waiting now
  (`traces.spansWaiting`), so they can be charted and alerted on. *Server settings → Traces* shows the totals since
  UniDash started, every instance's added up in a cluster.
- **In a cluster**, a trace is decided by one instance, its owner: the first live instance with the `ingest` role
  for `trace:<id>` on the ring. The instance spans come in on sends them there (batched, over the signed cluster
  API, to up to 8 owners at once) and answers the sender once the owner has them waiting, in its journal as above.
  If the owner doesn't answer, the next owner on the ring takes them. So a trace whose spans come in while its owner goes down, or while an instance joins, may be split
  and decided twice, a part on each: by chance the parts agree, as the trace id decides, but a part without the
  error or without the slow span may be dropped while the other is kept. On a clean stop, the kept spans of the
  traces it decides are stored on the stopping instance, as one copy. After a crash, an instance decides the traces
  its journal held, even those another instance owns by then. See [docs/cluster.md](cluster.md#logs).
- **Provisioning**: the setting `traces` of a [settings file](provisioning.md#server-settings): `tailSampling`,
  `keepErrors`, `slowerThan` (seconds), `share` (percent), `services` (service → percent), `wait` (seconds) and
  `memory` (bytes).

## Searching traces

Traces are searched with **TraceQL**, the query language of Grafana Tempo (see [TraceQL](#traceql)):

```
{ resource.service.name = "checkout" && status = error }
{ span.http.status_code >= 500 } | by(resource.service.name) | count() > 2
{ kind = server } | quantile_over_time(duration, 0.5, 0.99) by (resource.service.name)
```

A search gives the traces that match, newest first: each with its id, root service and name, start, duration, number
of spans, each service's spans and errors, and the spans that matched (the first few of each set, and how many there
are). A metrics query gives series, as a LogQL metric query does, so query panels chart them and recording rules
record them.

- **How a search runs**: conditions on `resource.service.name` (and on the attributes the span labels hold, like
  `resource.deployment.environment`) pick the streams; their spans are read newest first; each trace a span may
  belong to is fetched whole by its id (through the chunks' trace id filters), and the query decides on the whole
  trace, so structural operators and `rootName`, `rootServiceName` and `traceDuration` see every span. It stops at
  the number of traces asked for.
- **Limits**: a search that reaches *Spans read per search* (under *Rules*) gives the traces it found so far, marked
  `"partial": true`, as does one with a trace of more spans (it holds that many of them); a metrics query over
  either fails, saying so. Each stops after a minute, even in the middle of a
  huge trace: structural operators take time in proportion to a trace's spans, not its spans squared. Searches and
  metrics queries count as queries for an organization's or user's *Queries at once*, *Queries a minute* and
  *Longest query range*, as log searches do.
- **What each sees**: only the spans of feeds the caller may read, in their organization, as log searches.

The API (sessions or API tokens, as `/api/query`):

- `GET /api/spans/search?q=…&from=…&to=…`: traces matching (`q` defaults to `{}`, every trace), `limit` traces
  (20), `spss` matched spans given per set (3). Times are unix seconds, nanoseconds or RFC 3339; the range defaults to
  the last hour.
- `GET /api/spans/trace/<id>`: every span of a trace, oldest first; `from` and `to` default to as far back as spans
  are kept. 404 when there's none.
- `GET /api/spans/query?q=…&from=…&to=…&step=…`: a TraceQL metrics query, answered as `/api/query` answers, each
  series with its `exemplars` (`[{"traceId", "spanId", "t", "v"}]`). `step` is seconds or a duration, a millisecond
  at least, and 11,000 steps at most.
- `GET /api/spans/tags`: the attribute names spans have in the range, by scope (`span`, `resource`, `event`, `link`,
  `instrumentation`), and the intrinsics. `GET /api/spans/tags/<field>/values` (`resource.service.name`, `span.http.method`, `name`, `status`,
  …): the values it has, with their types (string, int, float, bool, duration, keyword). Both take `q` to look only at
  the spans it matches, and look at the range's newest 100,000 spans (fewer with a lower *Spans read per search*).
- `GET /api/spans/servicegraph?from=…&to=…`: the [service graph](#service-graph).

Each of them but the trace lookup takes `feed=<source>/<name>` (like `feed=server/otel`) to look only at that feed's
spans; a feed the caller may not read gives nothing.

## TraceQL

A query is a **spanset** in braces, the spans whose conditions hold: `{ name = "GET /cart" && duration > 500ms }`.
`{}` is every span.

- **Fields** are intrinsics or attributes:

  | Intrinsic | Is | Compares with |
  |---|---|---|
  | `name` | the span's name | a string |
  | `status` | `ok`, `error` or `unset` | `=`, `!=` and a status |
  | `statusMessage` | the status's message | a string |
  | `kind` | `server`, `client`, `producer`, `consumer`, `internal` or `unspecified` | `=`, `!=` and a kind |
  | `duration` | how long the span took | a duration |
  | `rootName`, `rootServiceName` | the trace's root span's name and service | a string |
  | `traceDuration` | from the trace's first span's start to its last one's end | a duration |
  | `trace:id`, `span:id` | the ids, lower-case hex | a string |
  | `event:name`, `event:timeSinceStart` | an event's name, and its time after the span's start | a string, a duration |
  | `link:traceID`, `link:spanID` | a link's ids | a string |
  | `instrumentation:name`, `instrumentation:version` | the instrumentation scope's name and version | a string |
  | `span:parentID` | the parent span's id; `span:parentID = nil` finds roots | a string, or `nil` |
  | `span:childCount` | how many spans it called | a number |

  Tempo's other spellings work too: `span:name`, `span:status`, `span:statusMessage`, `span:kind`,
  `span:duration`, `trace:rootName`, `trace:rootService`, `trace:duration`.
- **Attributes** have a scope: `span.http.status_code` (the span's), `resource.service.name` (its resource's),
  `event.exception.type` (its events'), `link.kind` (its links'), `instrumentation.x` (its instrumentation scope's),
  or `.http.method` (the span's, else the resource's). A name with spaces or operators is quoted: `span."my attr"`.
- **Events and links**: a condition on events' fields holds for a span when it holds for one of its events, the same
  one for every event field in the braces: `{ event:name = "exception" && event.exception.type = "Timeout" }`. Links
  likewise.
- **Comparisons**: `=`, `!=`, `>`, `>=`, `<`, `<=`, and `=~`, `!~` for regular expressions, which match the whole
  value (`=~ "GET.*"`, not `=~ "GET"`). Values are strings (`"x"` or `` `x` ``), numbers, durations (`500ms`, `1.5s`,
  `1m30s`), `true`, `false`, `nil`, statuses and kinds. An attribute a span doesn't have matches nothing, `!=`
  included; `span.x = nil` finds spans without it and `span.x != nil` those with it. A number and a string never
  match: `span.http.status_code = 500` and `span.http.status_code = "500"` find different spans. A list attribute
  matches when one of its items does: `span.tags = "beta"`; with `!=` and `!~`, when none of them does.
- **Arithmetic**: `+`, `-`, `*`, `/`, `%` and `^` on numbers, durations (in nanoseconds) and number attributes, with
  parentheses, and fields on both sides: `{ span.http.response_size / span.http.request_size > 10 }`,
  `{ (duration - 10ms) * 2 > 1s }`, `{ span.retries >= span.max_retries }`. Put spaces around the operators, as an
  attribute's name may hold `-` and `/`. Dividing by 0, or a missing attribute, matches nothing.
- **Conditions** join with `&&` and `||`, `!` negates one, and parentheses group them.
- **Between spansets**, in the same trace:
  - `A && B`: traces with spans of both; it gives both's spans. `A || B`: either's.
  - `A > B`: B's spans that are children of A's spans; `A >> B`: descendants; `A < B`: B's spans that are parents of
    A's; `A << B`: ancestors; `A ~ B`: siblings (the same parent). With `!` in front (`!>`, `!>>`, `!<`, `!<<`,
    `!~`), B's spans that aren't: `{ kind = server } !> {}` finds the spans not called by a server span. With `&`
    in front (`&>`, `&>>`, `&<`, `&<<`, `&~`), those of B's spans and the spans of A they're related to:
    `{ kind = server } &> { status = error }` gives the failed spans and the server spans that called them.
  - `||` binds loosest, then `&&`, then the structural ones; parentheses group spansets and pipelines.
- **Pipelines** work on each trace's set of spans, or each set `by` made:
  - `| count() > 2`, `| avg(duration) > 1s`, `| min(…)`, `| max(…)`, `| sum(…)` keep the sets that compare.
  - `| { … }` keeps the spans of each set that match.
  - `| by(resource.service.name)` splits each set by the fields' values; `| coalesce()` joins them back.
  - `| select(span.db.statement, …)`: search results show these fields of the matched spans, besides the ones the
    conditions use.
- **Metrics** end a query: `| rate()` (spans a second), `| count_over_time()`, `| avg_over_time(duration)`,
  `min_over_time`, `max_over_time`, `sum_over_time` (of `duration`, `traceDuration` or a number attribute),
  `| quantile_over_time(duration, 0.5, 0.95, 0.99)` and `| histogram_over_time(duration)`, each with
  `by (field, …)`. Each step's point counts the spans that started in the step before it; durations are in seconds.
  A series is labelled with the `by` fields as written (`resource.service.name`), quantiles with `p`
  (`p="0.99"`), and histograms with `__bucket`, each bucket's upper bound in seconds (powers of 2 of nanoseconds).
  Each series comes with **exemplars**, a few spans behind it (the first in each tenth of the range, at most 10), with
  their trace and span ids, so a chart can open a trace from a point: shown at the point's value for counts and
  rates, at the span's own value (its duration, say) otherwise.
- `| compare({ status = error })` sets the spans the braces take (the selection) against the rest (the baseline):
  for each attribute (`span.…`, `resource.…`) and `name`, `kind` and `status`, how many spans of each have each value,
  in series labelled `__meta_type` (`selection` or `baseline`) and the attribute, its 10 most frequent values each
  (`compare({…}, 20)` for 20), and the counts of spans with the attribute at all (`selection_total`,
  `baseline_total`). `compare({…}, 10, <start>, <end>)` takes the selection from that time only (unix nanoseconds).
- `| topk(5)` and `| bottomk(5)` after a metrics function keep, at each step, the 5 series with the biggest or
  smallest values: `{} | rate() by (resource.service.name) | topk(5)`.
- **Hints** end a query: `with (sample=true)` counts from a share of the traces (picked by trace id, halved as often as
  needed to keep about 100,000 values), `with (sample=0.1)` from a tenth; counts, rates and sums are scaled up to
  match, averages and quantiles aren't changed. It saves the decoding of most spans, not reading them. Other hints
  Tempo takes are accepted and ignored.


**Recording rules** take TraceQL metrics queries as they take LogQL's (*Server settings → Recording rules*). A
series' labels with dots get `_` (`resource_service_name`), as labels can't have dots. *Span metrics* adds three rules
that record, every minute, each service's requests and errors a second and its duration quantiles, from the server
and consumer spans it served:

| Rule | Query |
|---|---|
| `span_requests` | `{ kind = server \|\| kind = consumer } \| rate() by (resource.service.name)` |
| `span_errors` | `{ (kind = server \|\| kind = consumer) && status = error } \| rate() by (resource.service.name)` |
| `span_duration` | `{ kind = server \|\| kind = consumer } \| quantile_over_time(duration, 0.5, 0.95, 0.99) by (resource.service.name)` |

Alerts and charts then read them like any recorded value:
`last_over_time({feed="server/recorded", rule="span_errors"} | unwrap value [5m]) by (resource_service_name)`.
`GET /api/recording` lists the preset under `presets`.

## Service graph

The service graph shows which services call which, from the spans of a time range, worked out when it's asked for.
A call is a client span with a server span as its child in another service, or a producer span and its consumer, or
any span right under a span of another service, whatever their kinds (as Jaeger's dependencies count them): so a
program that sends its database client's spans under a service name of their own, as Jaeger's HotROD demo does
(`mysql`, `redis-manual`), shows calling it.

- **Services** (nodes): the requests a second each served (its server and consumer spans, the roots of its traces,
  and its spans right under another service's), the share that failed (status error), and their median and 95th
  percentile duration, in seconds.
- **Calls** (edges): calls a second from one service to another, those a second where either side failed, and their
  95th percentile duration as the caller saw it (as the callee saw it when the caller sent no client span).
- **Virtual services**: a client or producer span that no server or consumer span answers called something that
  sends no spans of its own, like a database or an outside API. It's named by the span's `peer.service` (or
  `service.peer.name`, its newer name), else `db.name` (`db.namespace`), `db.system` (`db.system.name`),
  `server.address` or `net.peer.name` (the first it has), as Tempo names virtual nodes, and shown with what its
  callers saw of it: calls a second, failures and duration. A call without any of those attributes, or named as its
  own service, isn't shown.
- **Limits**: it's worked out from at most *Spans read per search* spans. Past that, it uses a share of the traces,
  picked by their ids so both spans of a call are kept or left out together, halved as often as needed; `sampled`
  says the share, and the rates are scaled up to match.

`GET /api/spans/servicegraph?from=…&to=…` gives `{"nodes": [{"id", "virtual", "rate", "errorShare", "p50", "p95"}],
"edges": [{"source", "target", "rate", "errors", "p95"}], "spans", "sampled"}` (`virtual` only on virtual services).

## Looking at traces

*Explore* (in the menu) switches between Logs, Traces and Profiles at the top.

- **Search**: pick a service, a span name, a status, how long spans last (like `100ms` or `2s`) and attributes (like
  `span.http.status_code` `>=` `500`; a name without a scope matches span and resource attributes). The builder writes
  the TraceQL into the box below it, which takes any query; Enter runs it. Typing in the box changes the builder too,
  while the query is conditions joined by `&&`; for more (`||`, pipelines, structural operators) the builder says it
  can't show it. The time range is 5 minutes to 7 days, or *Custom* days and times. The traces found are listed newest first:
  the root service and name, the services in the trace, when it started, how long it took (with a bar against the
  longest), its spans and its errors.
- **A trace**: click one to open its waterfall. Each span is a row under the span that called it, with its bar on the
  trace's time axis, colored by service (the chart colors, then more hues, so each service keeps one); spans with
  errors are striped red, with a **!** by the name, and span events are marks on the bar (red for exceptions) that
  show their name, time and attributes when pointed at. **▸** (or **←**
  and **→**) folds and unfolds a span's children, **+** unfolds everything under it and **−** folds it; **↑** and
  **↓** move, and a click or Enter picks a span. A picked span shows its kind, status, duration, ids and scope, its
  attributes, resource, events (with their time in the trace) and links (to the linked traces). Traces of thousands
  of spans stay quick: only the rows in sight are drawn.
- **Profiles**: a span's *Profile* tab and *Profile for this trace* (traces of up to 500 spans) show the CPU profile
  of its time as a flame graph: the samples the profiler labelled with the span's id (Pyroscope's OpenTelemetry
  integration does), while profiles are kept raw (a day by default; see [Profiles](profiles.md)).
- **Logs**: *Logs for this trace* and *Logs for this span* open Explore's logs filtered by `trace_id` (and `span_id`),
  a few minutes around it. The other way, a log line with a `trace_id` (OpenTelemetry's logs have one) has *Open
  trace*.
- **Service graph**: the services of the time range and the calls between them, with their requests a second, error
  share and median and 95th percentile duration; those with errors in red.
- The address holds the query, the range and the open trace, so *Copy link* shares the view; *Add to dashboard* puts
  the search on a dashboard as a query panel. Query panels also chart TraceQL metrics and show the service graph:
  see [Query panels](dashboards.md#query-panels).

## Grafana's Tempo data source

UniDash answers Tempo's API, so Grafana's *Tempo* data source searches its traces, opens them, and charts TraceQL
metrics:

1. In Grafana, add a *Tempo* data source with UniDash's address as the URL (`https://dash.example.com`).
2. Under *Authentication*, basic auth with any user name and an API token as the password (or a custom HTTP header
   `Authorization: Bearer udt_…`); a read token is enough. With organizations, add the header `X-Scope-OrgID` with
   the organization's name, as for the [Loki data source](organizations.md#programs-and-grafana).
3. *Streaming* can stay on: UniDash answers Tempo's streaming search and metrics over gRPC on its own port, HTTP/2
   over TLS for an `https://` URL (or without TLS for an `http://` one, when UniDash runs without HTTPS), with either
   way of sending the token. UniDash's certificate is its own: give Grafana its `tls.crt` under *TLS settings → Add
   self-signed certificate*, which streaming uses too, and when Grafana reaches UniDash by an address the certificate
   doesn't hold (like `host.docker.internal` from a container), set *TLS settings → ServerName* to one it does
   (`localhost`, its host name or an address of its machine). Tested with Grafana 13.3.
4. To go from a span to its logs, set *Trace to logs* to the Loki data source pointed at UniDash, with a query that
   filters on the trace id, like `{service_name="${__span.tags["service.name"]}"} | trace_id="${__trace.traceId}"`.

What it answers: `GET /api/echo`, `/api/status/buildinfo`, `/api/search` (TraceQL in `q`, or the older `tags`,
`minDuration` and `maxDuration`, which compare with the trace's duration; `limit`, `spss`, `start` and `end`),
`/api/search/tags` and `/api/v2/search/tags` (`scope`), `/api/search/tag/<name>/values` and
`/api/v2/search/tag/<field>/values` (`q`), `GET /api/traces/<id>` and `/api/v2/traces/<id>` (OTLP JSON, or
protobuf with `Accept: application/protobuf`), and `/api/metrics/query_range` (with exemplars labelled `trace:id` and
`span:id`, so Grafana links a point to its trace) and `/api/metrics/query`; and over
gRPC, `tempopb.StreamingQuerier`'s `Search`, `MetricsQueryRange` and `MetricsQueryInstant`, each answered in one
message (its tag methods say they aren't there: Grafana asks for tags over HTTP). They answer in Tempo's shapes, with
the same rules for who sees what as UniDash's own API.
