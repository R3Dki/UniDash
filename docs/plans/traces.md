# Plan: traces and profiles (phase 10)

Phase 10 of [logs-and-grafana.md](logs-and-grafana.md), items 81–87: what Grafana Tempo and Pyroscope do, in
UniDash, from a Raspberry Pi to a cluster. Started on 2026-11-15.

- [Decisions](#decisions)
- [Spans in the store](#spans-in-the-store)
- [Profiles in the store](#profiles-in-the-store)
- [Getting them in](#getting-them-in)
- [Tail sampling](#tail-sampling)
- [TraceQL](#traceql)
- [Service graph and span metrics](#service-graph-and-span-metrics)
- [API](#api)
- [Web](#web)
- [Cluster, limits and settings](#cluster-limits-and-settings)
- [Building it](#building-it)

## Decisions

Asked on 2026-11-15:

- **Profiles are kept raw, then merged**: each profile as it came for a while (*Raw profiles*, 1 day by default),
  then compaction merges them into one per stream and minute, like chart history's stages, until *Profiles* runs out.
- **Grafana compatibility**: UniDash answers the Tempo and the Pyroscope APIs, as it answers Loki's, so Grafana's
  Tempo and Pyroscope data sources work against it.
- **Tail sampling is optional**, off by default: when on, a trace is kept whole if it has an error or is slow, plus a
  share of the rest. In a cluster, spans are routed by trace id to the one instance that decides.

Decided without asking (the obvious ones):

- **Spans and profiles live in the log store**, in streams of their own (label `__kind`), so replication, shared
  storage, object storage, retention, quotas, backups and organizations work for them as they do for log lines.
  LogQL never sees those streams.
- **A trace id filter per chunk** (a Bloom filter, as Tempo has) finds a trace's spans without an index of every id.
- **No new dependencies**: protobuf, Thrift, pprof and gRPC framing are written by hand, as OTLP's protobuf already is.
  gRPC runs on Go's own HTTP/2, unencrypted (`http.Protocols`), or over TLS.
- **Receivers are modules first**, as for logs: the otlp module also takes traces and profiles (and gRPC), and new
  zipkin, jaeger and pyroscope modules. The main port takes the same pushes with API tokens.
- **TraceQL**, the part of it Grafana's Tempo data source and people use; its metrics queries give the same series as
  LogQL metric queries, so charts, alerts and recording rules take them.

## Spans in the store

A span is a `traceSpan` (span.go): trace and span ids (hex), parent id, start (ns), name, duration (ns), kind
(server, client, producer, consumer, internal), status (ok, error, unset) and its message, the scope's name and
version, span attributes, resource attributes, events and links.

- **Streams**: labels `__kind="span"`, `feed`, `module`, `agent` (as log streams), `service_name`, and the attributes
  the span labels setting names (default `service_namespace`, `deployment_environment`; dots as `_`). A service is
  usually one stream, so a span stream holds many traces.
- **Entries**: time = the span's start, line = its name, fields = the rest as JSON (`traceSpan.entry`, `spanOf`).
  shortcut: JSON fields cost a decode per span read, a few microseconds; a binary or columnar encoding if searches
  over millions of spans get slow.
- **Trace id filter**: a span chunk's `filter` holds a Bloom filter of its trace ids (about 10 bits each, 1 % false
  positives). Shared storage's `_log_chunks` gets the column too. Finding a trace reads only the chunks of span
  streams, in the time range (default: as far back as spans are kept), whose filter may hold its id.
- **LogQL and the Loki API** skip streams with a `__kind` label (an implicit `__kind=""`), and label lists never show
  labels starting with `__`.
- **Retention**: history settings gain *Traces* (seconds spans are kept; 7 days, 3 on the Small profile), with rules by
  module or feed and an organization's own settings, as *Logs* has. Spans count toward the log store's size limit
  and stored-bytes quotas.

## Profiles in the store

A profile is a pprof `Profile` (protobuf): samples with stacks of locations, functions, sample types and units.

- **Streams**: labels `__kind="profile"`, `feed`, `module`, `agent`, `service_name`, `__type__` (Pyroscope's profile
  type id, `name:sample_type:sample_unit:period_type:period_unit`, like
  `process_cpu:cpu:nanoseconds:cpu:nanoseconds`), and the labels the sender gives that the profile labels setting
  keeps. A pprof with several sample types is split into one entry per type.
- **Entries**: time = the profile's time, line = the pprof protobuf, uncompressed (the chunk compresses it; lines are
  binary-safe end to end), fields = `{"merged": n}` once merged (n profiles in it), its time the minute's start and
  its pprof's time and duration the span its profiles cover.
- **Merging**: entries older than *Raw profiles* are merged per stream and minute: samples with the same stack (by
  function names, files and lines) add up; samples' labels go. The compaction runs with the history's, on each
  ingester's own copies with local storage, on the compact lease holder in shared storage; a chunk is read only while
  it holds more entries than minutes. With local storage, replicas that missed a profile merge differently, so
  queries read each stream's minute from the replica with the most profiles (profiles.go, readReplicas).
- **Retention**: history settings gain *Raw profiles* (1 day; 6 hours on Small) and *Profiles* (30 days; 7 on Small).
- **Size**: a profile over *Longest profile* (4 MB; 1 MB on Small) is refused with that reason.

## Getting them in

- **Module messages**: a module prints `{"spans":[…]}` and `{"profiles":[…]}` as it prints `{"lines":[…]}`, and its
  `module.json` declares `"traces": {"labels": {…}}` and `"profiles": {"labels": {…}}` as `"logs"` does. A span is the
  `traceSpan` JSON with `"start"` and `"name"`; a profile is `{"ts", "labels", "pprof"}` with the pprof gzipped and
  base64. Agents spool them like log lines.
- **unidash receive** (receive.go) gains:
  - `otlp`: `POST /v1/traces` and `POST /v1development/profiles` (and `/v1/profiles`) besides `/v1/logs`, protobuf or
    JSON; and OTLP over gRPC on a second port (`-grpc :4317`) for logs, traces and profiles.
  - `zipkin`: `POST /api/v2/spans` (JSON and protobuf), `POST /api/v1/spans` (JSON), on :9411.
  - `jaeger`: `POST /api/traces` (Thrift, binary protocol) on :14268, UDP agent ports :6831 (compact Thrift) and
    :6832 (binary Thrift), and gRPC `jaeger.api_v2.CollectorService/PostSpans` on :14250.
  - `pyroscope`: `POST /ingest` (pprof, collapsed/folded text with `?format=folded`, and JFR recordings with the
    Java agent's labels, jfr.go) and Connect `push.v1.PusherService/Push`, on :4040.
- **Modules** (UniDash-Modules): otlp becomes *OpenTelemetry* (logs, traces, profiles; a gRPC port setting); new
  zipkin, jaeger and pyroscope modules. Each has the push key setting the others have.
- **Main port**: `/v1/traces`, `/v1/profiles` (and `/v1development/profiles`), `/api/v2/spans`, `POST /api/traces`,
  `/ingest`, with API tokens that may push, into the feed `server/push`, as `/v1/logs` today.

## Tail sampling

Off by default (*Settings → Traces*). When on:

- **Policy**: keep a trace when any span has status error (on by default), when the trace lasts longer than *Slower
  than* (1 s), or by chance, *Share of the rest* (10 %, decided by its trace id, so every instance agrees). Per-service
  shares may override it.
- **Waiting**: spans of a trace wait in memory (and in a journal on disk, read back after a crash) until *Wait* (10 s)
  after its last span, then the trace is decided whole. Late spans of a decided trace follow the decision (ids
  remembered for 10 minutes). When *Memory* (32 MB Small, 512 MB server) is full, the oldest traces are decided early.
- **Where**: after receiving, before the store. In a cluster, spans go to the owner of `trace:<id>` on the ring
  (ingest members) over the signed cluster API, which waits and decides, then writes the kept spans to their
  streams as usual.
- **Counted**: traces kept and dropped show in `server/unidash`.

## TraceQL

- **Spansets**: `{ conditions }` over intrinsics (`name`, `status`, `statusMessage`, `kind`, `duration`, `rootName`,
  `rootServiceName`, `traceDuration`, `trace:id`, `span:id`), scoped attributes (`span.http.status_code`,
  `resource.service.name`, `.x` for either), `= != > >= < <= =~ !~`, `&&`, `||`, parentheses; values are strings,
  numbers, durations (`500ms`, `1.5s`), `true`, `false`, `nil`, status and kind names. `{}` is every span.
- **Between spansets**: `&&`, `||`, and structural `>` (child), `>>` (descendant), `<`, `<<`, `~` (sibling).
- **Pipelines**: `| count() > 2`, `| avg(duration) > 1s` (also `min`, `max`, `sum`), `| select(span.x, …)`,
  `| by(resource.service.name)`.
- **Metrics**: `{…} | rate()`, `count_over_time()`, `avg_over_time(duration)`, `min_over_time`, `max_over_time`,
  `quantile_over_time(duration, 0.5, 0.99)`, `histogram_over_time(duration)`, each with `by (…)`. They give the
  numeric series LogQL metric queries give.
- **Running**: label conditions (service_name and the span labels) pick the streams; their chunks in the range are
  read and their spans filtered; spans group by trace. Structural operators and trace-level intrinsics fetch whole
  traces by id. Limits as for LogQL (lines read becomes spans read), plus results (20 traces by default).

## Service graph and span metrics

- **Service graph**: from pairs of a client span and its server child in another service (and producer and consumer),
  in the range: nodes are services (rate, error share, p50 and p95 duration), edges are calls (rate, errors, p95).
  Computed at query time from at most *Spans read* (sampled evenly past that).
- **Span metrics**: TraceQL metrics in recording rules. *Settings → Recording rules* offers *Span metrics*, which makes
  the three per service: request rate, errors, and duration quantiles, so alerts and dashboards use them.

## API

UniDash's own (sessions and API tokens, organizations as for logs):

- `GET /api/spans/search?q=&from=&to=&limit=`: traces matching, with their matched spans.
- `GET /api/spans/trace/{id}?from=&to=`: every span of a trace.
- `GET /api/spans/query?q=&from=&to=&step=`: TraceQL metrics, shaped like `/api/query`'s.
- `GET /api/spans/tags`, `GET /api/spans/tags/{name}/values`: attribute names and values seen in the range.
- `GET /api/spans/servicegraph?from=&to=`: nodes and edges.
- `GET /api/profiles/types`, `/api/profiles/labels`, `/api/profiles/labels/{name}/values`.
- `GET /api/profiles/merge?type=&q={…}&from=&to=`: a flame graph tree, or pprof with `&format=pprof`.
- `GET /api/profiles/series?type=&q=&from=&to=&step=`: a profile's total over time.
- `GET /api/profiles/diff?type=&q=&from=&to=&from2=&to2=`: two ranges for a comparison.

Tempo's, for Grafana: `/api/echo`, `/api/status/buildinfo`, `/api/search`, `/api/search/tags`,
`/api/v2/search/tags`, `/api/search/tag/{name}/values`, `/api/v2/search/tag/{name}/values`, `GET /api/traces/{id}`
and `/api/v2/traces/{id}` (OTLP JSON, or protobuf when asked), `/api/metrics/query_range`, `/api/metrics/query`.

Pyroscope's, for Grafana (Connect, JSON or protobuf): `querier.v1.QuerierService/ProfileTypes`, `LabelNames`,
`LabelValues`, `Series`, `SelectMergeStacktraces`, `SelectMergeProfile`, `SelectSeries`, `Diff`; and
`/ingest` and `push.v1.PusherService/Push` for pushes.

## Web

- **Explore** switches between Logs, Traces and Profiles.
  - **Traces**: a builder (service, span name, status, duration range, attribute conditions) that writes TraceQL, and
    the text; results as a list (root service and name, services, start, duration, spans). A trace opens its view.
  - **Trace view**: a waterfall (`ui.waterfall`): spans on a time axis, as a tree that folds, colored by service,
    errors marked; span details (attributes, resource, events, links); *Logs for this span* opens Explore's logs
    with the trace id. Log lines with a `trace_id` field link to their trace.
  - **Service graph**: the `network` element, services as nodes, calls as edges.
  - **Profiles**: type, labels and range; a flame graph (`ui.flame`), a table of functions (self and total), the
    total over time, and *Compare* for two ranges (a diff flame graph).
- **Query panels** take TraceQL: metrics chart like LogQL's; searches show a traces table; new visualizations
  *Service graph* and *Flame graph* (profiles).
- `ui.waterfall` and `ui.flame` are ui.js elements, documented for module widgets, with gallery demos.

## Cluster, limits and settings

- Spans and profiles replicate and share as log lines do, in both storage modes. Finding a trace asks every source,
  each using its chunks' filters. Tail sampling routes by trace id.
- Profiles (Rules): *Spans a second per feed* (2,000 Small, 50,000 server), *Longest profile*, *Spans read* per
  search (100,000 Small, 5,000,000 server).
- Organization and user limits gain *Spans a second* and *Profile bytes a second*; stored bytes count spans and
  profiles.
- History: *Traces*, *Raw profiles*, *Profiles*. Traces: tail sampling. Recording rules: span metrics.

## Building it

1. **Store and receivers**: `__kind` streams hidden from LogQL, span entries, trace id filters (both storage modes),
   retention, module messages, OTLP traces (HTTP and gRPC), Zipkin, Jaeger, main-port pushes, the modules.
2. **TraceQL and the trace APIs**: parser and evaluation, search, trace lookup, tags, metrics, recording rules and
   span metrics, service graph, Tempo's API.
3. **Profiles**: pprof decoding, merging and encoding, pyroscope and OTLP profile receivers, storage, compaction,
   the profile API, Pyroscope's API.
4. **Web**: `ui.waterfall`, `ui.flame`, Explore's traces and profiles, query panel visualizations.
5. **Tail sampling**: done on 2026-11-16, with the spans waiting journaled on disk (`tailsample.go`, `tailjournal.go`,
   `cluster_traces.go`; [docs/traces.md](../traces.md#tail-sampling)).
6. **Real programs**: the OpenTelemetry collector and Alloy sending traces and profiles, a Jaeger and a Zipkin
   client, Grafana's Tempo and Pyroscope data sources against UniDash.
