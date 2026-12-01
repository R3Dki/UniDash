# Profiles

A **profile** says where a program spends its time and memory: which functions were on the CPU, which allocated
the most, which waited on locks. UniDash keeps the profiles programs send all the time (continuous profiling, as
Grafana Pyroscope does), next to their logs and traces, and shows them as flame graphs. Grafana's *Pyroscope* data
source reads them too.

- [How they're kept](#how-theyre-kept)
- [Getting profiles in](#getting-profiles-in)
- [Looking at them](#looking-at-them)
- [The API](#the-api)
- [Grafana's Pyroscope data source](#grafanas-pyroscope-data-source)

## How they're kept

A profile is a [pprof](https://github.com/google/pprof) profile: samples, each a stack of functions (where the
program was) and a value (CPU time, bytes, objects, waits). UniDash keeps them in the log store, as it does spans
(see [docs/traces.md](traces.md#storage-and-retention)): a stream per service, profile type and source, labelled
`service_name`, `__type__` and the sender's labels the module keeps.

- **Types** are named as Pyroscope names them, `name:sample_type:sample_unit:period_type:period_unit`:
  `process_cpu:cpu:nanoseconds:cpu:nanoseconds` (CPU time), `memory:alloc_space:bytes:space:bytes` (bytes
  allocated), `memory:inuse_space:bytes:space:bytes` (bytes in use), `goroutines:goroutine:count:goroutine:count`,
  `mutex:delay:nanoseconds:contentions:count`, `block:contentions:count:contentions:count`, and so on. A profile with
  several (Go's heap profile has four) is kept as one per type. The name comes from the sender when it gives one
  (Pyroscope's `__name__` label, or the end of `/ingest`'s `name`, like `app.cpu`), else from the sample types:
  `process_cpu` for CPU time, `memory` for allocations, `goroutines`, `block` (Go's mutex profiles look the same:
  send them named `mutex`), `wall`. Alloy's `pyroscope.scrape` names Go's goroutine profiles `goroutine`, so theirs
  are `goroutine:goroutine:count:goroutine:count`, as in Pyroscope.
- **Raw, then merged**: each profile is kept as it came for *Keep raw profiles for* (1 day; 6 hours with the Small
  profile), then the profiles of each stream and minute are merged into one, until *Keep profiles for* (30 days; 7 on
  Small) runs out. Both are under *Server settings → History*, with exceptions by module or feed and an organization's
  own settings. Merging adds up the samples with the same stack, by function names, files and lines: a flame graph
  of a merged minute is the same as of its profiles, but the labels on single samples (pprof labels, like a span id)
  go, and so does the address of each frame. A merged profile says how many it holds (`{"merged": 6}`) and covers
  the whole minute. 0 for raw profiles keeps them as they came.
- **When**: merging runs with the history's compaction, every 10 minutes, on the chunks old enough. In a cluster with
  local storage each instance merges the copies it keeps; a query then counts each stream's minute once, from the
  instance that has the most profiles of it, so a copy that missed one never counts twice. With shared storage, the
  holder of the *compact* lease merges the bucket's chunks.
- **Limits**: a profile over *Longest profile* (4 MB uncompressed; 1 MB on Small, under *Server settings → Rules →
  Traces and profiles*) is refused with that reason, and organizations and users may have *Profile bytes a second*.
  Profiles come from anyone who can reach a receiver without a push key, so their size is checked by what they would
  turn into, not only by the bytes that came:
  - A gzipped profile is unzipped no further than *Longest profile* on UniDash's own port (before it's decoded), and
    16 MB on a receiver, which has no rules; a JFR recording no further than 16 MB either way.
  - One push's profiles together may come to 256 times the push's own size and 1 MB more, unzipped (and in the store,
    split by sample type), but no more than 32 × *Longest profile* or 128 MB. Past that the rest are refused: send
    fewer at a time. Real profiles zip about 5 to 1, so this only stops ones made to blow up.
  - A pprof has at most 16 sample types, a million samples, 4096 locations in a sample and 64 lines (functions
    inlined into each other) in a location, and at most 8 frames per byte past the first 64K: a frame is a line of a
    sample's location, as a flame graph draws it. A profile past one of these is refused with the reason. Stored
    profiles are held to the same when read, so one that's past them is left out of flame graphs and merges.
  - OTLP profiles: a stack has at most 4096 locations, and what a request's samples make as pprofs counts against
    the push (a stack shared by many samples is one copy per sample in a pprof).
  - JFR recordings: a chunk decodes to at most twice as many values as it has bytes, and a constant pool entry is
    followed at most 8 deep, so one that refers to itself is only text that's empty.
  - Flame graphs (and Pyroscope's trees) are built with at most a million nodes, and draw a stack at most 4096 frames
    deep: past either, the rest of a stack goes into an `other` node. `max_nodes` then holds even when many nodes are
    the same size, keeping callers first.

## Getting profiles in

| Where | Takes | Port |
|---|---|---|
| The `pyroscope` module | Pyroscope's pushes: `POST /ingest` (pprof, or folded stacks) from Pyroscope's SDKs, and `push.v1.PusherService/Push` from Grafana Alloy | `:4040` |
| The `otlp` module (*OpenTelemetry*) | OTLP profiles over HTTP (`POST /v1development/profiles` and `/v1/profiles`, protobuf or JSON) and gRPC | `:4318`, `:4317` |
| UniDash's own port | `POST /ingest`, `push.v1.PusherService/Push`, `POST /v1development/profiles` and `/v1/profiles`, with an API token, into the feed `server/push`, keeping the labels `env`, `region`, `namespace` and `instance` (as the `pyroscope` module does) and `service_namespace` and `deployment_environment` (`service.namespace`, `deployment.environment`) | yours |

Add the modules from UniDash-Modules under *Server settings → Server sources*; each one's *Push key*, when set, is
what senders must send as `Authorization: Bearer KEY` or as a basic auth password. Each runs `unidash receive`
(`pyroscope` or `otlp`), which prints what it gets as `{"profiles": [{"ts", "labels", "pprof"}]}` (see
[Trace and profile modules](modules.md#trace-and-profile-modules)). In the examples, replace `192.168.1.10` with
UniDash's address and `KEY` with the push key.

**Go**, with Pyroscope's SDK (`github.com/grafana/pyroscope-go`), which sends CPU, allocations, goroutines, mutex
and block profiles:

```go
pyroscope.Start(pyroscope.Config{
	ApplicationName:   "checkout",
	ServerAddress:     "http://192.168.1.10:4040",
	BasicAuthUser:     "unidash",
	BasicAuthPassword: "KEY",
	Tags:              map[string]string{"env": "prod"},
})
```

Or, without touching the program, let Grafana Alloy scrape its `net/http/pprof` endpoints and push them:

```
pyroscope.scrape "apps" {
  targets    = [{"__address__" = "localhost:6060", "service_name" = "checkout"}]
  forward_to = [pyroscope.write.unidash.receiver]
}

pyroscope.write "unidash" {
  endpoint {
    url = "http://192.168.1.10:4040"
    basic_auth {
      username = "unidash"
      password = "KEY"
    }
  }
}
```

Alloy sends Go's allocations, mutex and block profiles whole (as counted since the program started, labelled
`__delta__="false"`); UniDash keeps the difference from the one before of the same series, as Pyroscope does, so the
first one of each series only starts the count. On UniDash's own port each organization's series are its own, even
with the same labels, and in a cluster each series' last profile is kept on one instance, whichever instance a load
balancer sends its pushes to (see [docs/cluster.md](cluster.md#logs)). A profile whose counts went down (the program
restarted) is kept whole. It remembers the last one of up to 1,000 series (48 MB at most, the oldest going first), and saves them every
30 seconds (`profile-bases` in the data folder, or in the module's state folder), so a restart of UniDash or the
module carries on. After up to an hour without one, the next one holds everything counted meanwhile, at its own
time; after a longer gap it only starts the count again, as the first one does.

**Any Linux program**, with Alloy's eBPF profiler (`pyroscope.ebpf`, forwarding to the same `pyroscope.write`), or
OpenTelemetry's eBPF profiler sending OTLP to the `otlp` module.

**Python and Ruby**, with Pyroscope's SDKs (`pyroscope-io`, `pyroscope` gem), set to the module's address: they send
CPU time as folded stacks, which UniDash turns into pprof (each sample worth `1/sampleRate` seconds).

**Java**, with Pyroscope's Java agent (`-javaagent:pyroscope.jar`, `PYROSCOPE_SERVER_ADDRESS=http://192.168.1.10:4040`,
`PYROSCOPE_APPLICATION_NAME=checkout`, `PYROSCOPE_BASIC_AUTH_PASSWORD=KEY`), which sends Java Flight Recorder
recordings (JFR) made by async-profiler. UniDash reads them into a profile per kind of event:

| Event | Profile type |
|---|---|
| `jdk.ExecutionSample` | `process_cpu:cpu:nanoseconds:cpu:nanoseconds` (each sample worth the recording's sampling period, else `1/sampleRate`); `wall:wall:nanoseconds:wall:nanoseconds` for an app named `….wall` |
| `profiler.WallClockSample` | `wall:wall:nanoseconds:wall:nanoseconds` |
| `jdk.ObjectAllocationInNewTLAB` | `memory:alloc_in_new_tlab_objects:count:space:bytes`, `memory:alloc_in_new_tlab_bytes:bytes:space:bytes` (the TLAB's size) |
| `jdk.ObjectAllocationOutsideTLAB` | `memory:alloc_outside_tlab_objects:count:space:bytes`, `memory:alloc_outside_tlab_bytes:bytes:space:bytes` |
| `jdk.ObjectAllocationSample` | `memory:alloc_sample_objects:count:space:bytes`, `memory:alloc_sample_bytes:bytes:space:bytes` (the weight) |
| `jdk.JavaMonitorEnter` | `mutex:contentions:count:contentions:count`, `mutex:delay:nanoseconds:contentions:count` |
| `jdk.ThreadPark` | `block:contentions:count:contentions:count`, `block:delay:nanoseconds:contentions:count` |
| `profiler.LiveObject` (async-profiler's `live` option) | `memory:inuse_objects:count:space:bytes`, `memory:inuse_space:bytes:space:bytes`: what was still alive when the recording ended, averaged over time as snapshots are |
| `jdk.SocketRead`, `jdk.SocketWrite`, `jdk.FileRead`, `jdk.FileWrite` | `io:socket_read_time:nanoseconds:io:count` and `io:socket_read_bytes:bytes:io:count`, and the same for `socket_write`, `file_read` and `file_write`: where the program waited on I/O, and how much it moved |

Frames are `package/Class.method`, with their line numbers. The agent's `labels` (each sample's context: its span
id and the labels set in the program) become the samples' labels. The JDK's own recordings (`java
-XX:StartFlightRecording:filename=rec.jfr`) read the same way. Pyroscope has no type for I/O, so those are UniDash's
`io` ones; the JDK records only I/O slower than a threshold (20 ms, 10 ms with its `profile` settings), so they show
the slow calls, not all of them. Events without a stack to draw (garbage collections, class loading, compilation…)
aren't read, nor recordings written without compressed integers (a JDK setting nobody changes).

**OpenTelemetry Collector**, with profiles turned on (`--feature-gates=service.profilesSupport`; collectors before
0.144 call the `otlp_http` exporter `otlphttp`, which later ones still take):

```yaml
exporters:
  otlp_http/unidash:
    endpoint: http://192.168.1.10:4318
    headers:
      Authorization: "Bearer KEY"
service:
  pipelines:
    profiles:
      receivers: [otlp]
      exporters: [otlp_http/unidash]
```

**By hand**, any pprof (gzipped or not), JFR recording or folded stacks (`main;work;spin 120` a line, root first):

```bash
curl -H 'Authorization: Bearer KEY' --data-binary @cpu.pb.gz \
  'http://192.168.1.10:4040/ingest?name=checkout.cpu{env=prod}&format=pprof&from=1763200000&until=1763200010'
```

`/ingest` reads `name` (the app, which is the service, an optional ending that names the profile: `.cpu`, `.wall`,
`.alloc_objects`, `.alloc_space`, `.inuse_objects`, `.inuse_space`, `.goroutines`, `.mutex_count`,
`.mutex_duration`, `.block_count`, `.block_duration`, and `{label=value,…}`), `from` and `until` (unix seconds, or
milliseconds, microseconds or nanoseconds, RFC 3339, `now` or `now-1h`: when given, the profile's time and duration,
as Pyroscope has it; else the profile's own time, else when it came), `format` (`pprof`, `jfr`, or `folded`, the default for a body that isn't gzipped),
`sampleRate` (100) and `units` for folded stacks and JFR. A multipart body takes `profile`, `prev_profile` (the
profile before: cumulative types are kept as the difference) and `sample_type_config` (per sample type: whether it's
`cumulative`, its `display-name` and `units`, which rename it, and its `aggregation`), or `jfr` and `labels`.
`aggregationType=average` (or a type's `"aggregation": "average"`) is for snapshots like memory in use: such
profiles count as each stream's average over the range, not their sum, in flame graphs, merges and each step of the
total over time.

**OTLP profiles**: the profiles protocol of OTLP 1.8 (`v1development`, with its shared dictionary and stack table).
Each profile becomes one pprof of its sample type, one per `service.name` its samples carry; the resource's, scope's
and profile's string attributes are its labels (`service.name` is `service_name`), the samples' attributes pprof
labels. A profile that carries its original pprof (`original_payload_format` `pprof`) is kept as that.

## Looking at them

*Explore* (in the menu) has a Profiles view: pick a profile type (CPU, memory…), labels (like
`{service_name="shop"}`, or add one from the label and value lists) and a time range (5 minutes to 7 days, or
*Custom* days and times).

- **Total over time**: the profiles' total each step (CPU time in seconds, memory in megabytes).
- **Flame graph**: click a bar to zoom into it; the path above it, *Reset* or Esc go back out. *Find a function*
  lights up its bars and says their share of the total. Once it's focused, the arrow keys move between bars and
  Enter zooms.
- **Functions**: each function's self and total, and their share of the total (a function calling itself counts
  once in its total). Click one to find it in the flame graph.
- **Compare with** the time just before, a day earlier or a week earlier: the flame graph becomes a diff, red where a
  function takes a bigger share of the total now, green where it takes a smaller one, and the functions get the
  change in their self share.
- The address holds the view, so *Copy link* shares it; *Add to dashboard* puts the flame graph on a dashboard as a
  query panel with the *Flame graph* visualization (see [Query panels](dashboards.md#query-panels)).

Both use the API below.

A **flame graph** draws each function as a bar as wide as the time (or bytes…) spent in it and in what it called,
over the functions that called it: the widest bars at the top of a stack are where the time goes. *Self* is what the
function spent itself, *total* that plus what it called.

**On dashboards**, the `pyroscope` and `otlp` modules' cards show what comes in, by service, and the hottest
functions lately. Their *Flame graph* card draws a service's profiles of one kind lately (picked in its *Edit*
dialog): the receiver keeps a merged tree of each service's and kind's profiles, faded by half every 5 minutes, and
writes it once a minute into its records, cut to its biggest functions to fit 8 KB (names to 120 bytes). Their *Over
time* card charts profiles a minute by service over the dashboard's time range, from the receiver's history.

## The API

With a session or an API token, as `/api/query`, and organizations as for logs; merges, series and diffs count as
queries for an organization's or user's *Queries at once* and *Queries a minute*. Times are unix seconds,
nanoseconds or RFC 3339; the range defaults to the last hour. `q` is a label selector, as LogQL's
(`{service_name="checkout", env=~"prod|stage"}`); empty or `{}` takes every stream.

- `GET /api/profiles/types`: the types of the caller's streams with profiles in the range, `{"types": [{"id",
  "name", "sampleType", "sampleUnit", "periodType", "periodUnit"}]}`. A stream counts when its oldest and newest
  profiles span the range, which the log store keeps with each stream, so listing reads no profiles.
- `GET /api/profiles/labels` (`type`, `q`): `{"labels": [...]}` of the streams with profiles in the range, without
  the hidden ones (starting with `__`). `GET /api/profiles/labels/<name>/values`: `{"label", "values"}`.
- `GET /api/profiles/merge?type=…&q=…&from=…&to=…`: the profiles merged into a flame graph tree, cut to `max_nodes`
  nodes (16384; the smallest are put together in an `other` node under their parent). With `format=pprof`, the
  merged pprof instead, gzipped, as `go tool pprof` reads (`go tool pprof 'https://…/api/profiles/merge?…'`).
  `spans=id1,id2` (span ids in hex) takes only the samples of those spans, for a trace view's *Profile for this span*;
  `type` then defaults to CPU's. Pyroscope's SDKs label samples with their span (`span_id`) when their OpenTelemetry
  integration is on; merging a minute's profiles drops those labels, so a span's profile is there while its profiles
  are raw (*Keep raw profiles for*, 1 day).
- `GET /api/profiles/series?type=…&q=…&from=…&to=…&step=…`: the profiles' total over time, as `/api/query` gives
  series: `{"kind": "series", "series": [{"labels", "points": [{"t", "v"}]}]}`, `t` in nanoseconds. `step` is seconds
  or a duration like `1m` (a 250th of the range, at least 10 s); `by=service_name,env` gives a series per value;
  `agg=avg` the average profile's total instead of the sum.
- `GET /api/profiles/diff?type=…&q=…&from=…&to=…&from2=…&to2=…`: two ranges (and `q2`, default `q`) as one tree,
  for a diff flame graph.

The tree comes as

```json
{"type": "process_cpu:cpu:nanoseconds:cpu:nanoseconds", "unit": "nanoseconds", "total": 1200, "profiles": 6,
 "names": ["total", "main.main", "main.work", "runtime.mallocgc"],
 "nodes": [[0, 0, 0, 1200], [1, 1, 0, 1200], [2, 2, 1000, 1100], [3, 3, 100, 100]]}
```

Each node is `[name, depth, self, total]`, `names[name]` its function, depth first: a node's children come right
after it, sorted by name, so each starts where its parent starts plus the totals of the siblings before it. The root
is `total`. A diff has `"diff": true`, `"total2"`, `"profiles2"`, and nodes `[name, depth, self, total, self2,
total2]`, the first range then the second.

## Grafana's Pyroscope data source

UniDash answers Pyroscope's query API, so Grafana's *Pyroscope* data source (and the Profiles Drilldown app) shows its
profiles:

1. In Grafana, add a *Grafana Pyroscope* data source with UniDash's address as the URL (`https://dash.example.com`),
   with no path after it.
2. Under *Authentication*, basic auth with any user name and an API token as the password; a read token is enough
   (its queries are Connect POSTs, which a read token may make here). With organizations, add the header
   `X-Scope-OrgID` with the organization's name, as for the [Loki data source](organizations.md#programs-and-grafana).

It answers `querier.v1.QuerierService`'s `ProfileTypes`, `LabelNames`, `LabelValues`, `Series`,
`SelectMergeStacktraces` (the flame graph, as `flamegraph` or in Pyroscope's `tree` format), `SelectMergeSpanProfile`
(the samples of some spans, for *Traces to profiles* from the Tempo data source), `SelectMergeProfile` (pprof),
`SelectSeries` (with `groupBy`, `step`, the average aggregation and `limit`), `Diff` and `GetProfileStats`, over
Connect, protobuf or JSON. `SelectMergeProfile` and `SelectSeries` take stack trace selectors: a call site (the
stacks that start with those functions, root first), or Go's PGO (each stack's leaf-most `keep_locations`
locations, and with `aggregate_callees` the leaf's lines dropped). A series has Pyroscope's labels:
`__profile_type__` (the whole type id), `__name__`, `__type__`, `__unit__`, `__period_type__`, `__period_unit__`,
and the stream's. `ProfileTypes`, `LabelNames`, `LabelValues` and `Series` list what has profiles in the range
(`start`, `end`; the last hour without them).
