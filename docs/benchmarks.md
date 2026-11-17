# Benchmarks: the log store against Grafana Loki

How UniDash's log store compares with Grafana Loki on one machine: pushing lines, storing them, querying them, following
them live, and sitting idle. Both run in containers with the same CPU and memory limits, get the same generated lines
from the same client through Loki's push API, and answer the same LogQL through Loki's query API. The harness is
`scripts/bench`; [How to rerun](#how-to-rerun) is at the end.

## Results

Measured on 2026-11-17. The tables under each class are the first full run, before the [changes made from the
profiles](#changes-made-from-the-profiles); [Before and after](#before-and-after) has UniDash's numbers after them.
Loki's numbers are the same in both.

In short, after the changes:

| | UniDash | Loki |
|---|---|---|
| lines a second taken, server class | 400,000 *fast*, 160,000 *safe*, at 1.7 GB | 160,000 at 4 GB; killed for memory at 200,000 |
| lines a second taken, Pi-class | 80,000 *safe* | 30,000 at 1 GB; fails at 40,000 |
| disk for the same lines, server class | 888 MB | 955 MB |
| live tails, 50 viewers | every line, p99 9 ms | about half the lines, p99 500 ms (Pi-class: none) |
| text and regex searches over a day | 1.1 to 2.5 s (Pi-class 0.6 to 1.1 s) | 0.5 to 4.9 s (Pi-class 1.1 to 9.3 s) |
| one rare id over a day (reads everything) | 7 s | 2 to 5 s |
| metric queries over a day, first run / again | 4 to 6.5 s / 0.5 to 1 s | 5 to 9 s / 1 to 10 ms (its results cache) |
| idle, empty | 11 MB, 0.001 cores | 48 MB, 0.005 cores |
| clean stop after the fill | 1 to 5 s | 80 to 120 s |

Where Loki is ahead: searches that read the whole day (it reads 32 parts at once), queries asked again (its results
cache answers the same query in a millisecond), and CPU per pushed line (it uses less, but memory stops it first).
`sum(count_over_time({job="bench"} |= "error" [5m]))`, a `sum` with no `by`, was refused in these runs (over 1000
series); it's counted the same way as `sum by` since, but not measured. Other aggregations over more than 1000 streams
still are refused.

### Server class: 4 CPUs, 4 GB, 3 GB of lines

#### Ingest

| | sustained lines/s | MB/s | push p50 / p99 ms | CPU cores | memory MB, max (anonymous) | first step that fell behind |
|---|---|---|---|---|---|---|
| loki | 161,304 | 40.8 | 21 / 144 | 0.75 | 4049 (3976) | asked 200,000, got 71,050, p99 8002 ms, 55 errors, drain 0 s |
| unidash-fast | 250,301 | 63.3 | 101 / 232 | 3.52 | 2583 (1613) | asked 300,000, got 258,150, p99 1039 ms, 0 errors, drain 2 s |
| unidash-safe | 61,555 | 15.6 | 120 / 855 | 1.07 | 1425 (999) | asked 80,000, got 75,917, p99 2414 ms, 0 errors, drain 0 s |

#### Storage

| | raw GB pushed | lines | burst push, an hour's lines at a time (lines/s, MB/s) | memory MB max | flush and stop s | on disk MB | raw ÷ disk | on disk by part (MB) |
|---|---|---|---|---|---|---|---|---|
| loki | 3.01 | 11,873,264 | 933,903, 236.4 | 1494 | 99 | 955 | 3.1 | chunks 954, tsdb-shipper-active 1 |
| unidash-fast | 3.01 | 11,873,264 | 344,814, 87.3 | 533 | 2 | 888 | 3.4 | logs.sqlite 888, logs.sqlite used 888 |
| unidash-safe | 3.01 | 11,873,264 | 267,835, 67.8 | 562 | 5 | 989 | 3.0 | logs.sqlite 989, logs.sqlite used 888 |

#### Queries

ms, cold (first run after a restart) / warm (median of the next three). For queries that read over 100 MB, MB/s is the lines in the query's range (the smallest count the servers give: Loki counts lines it reads twice where a chunk spans two parts) divided by the cold time.

| query | loki | unidash-fast | unidash-safe | results |
|---|---|---|---|---|
| `selector 1h` | 40 / 15 | 30 / 16 | 32 / 18 | 1000 / 1000 / 1000 |
| `selector 24h` | 19 / 16 | 108 / 90 | 78 / 56 | 1000 / 1000 / 1000 |
| `|= "error" 1h` | 374 / 348 | 585 / 527 | 572 / 535 | 1000 / 1000 / 1000 |
| `|= "error" 24h` | 532 / 2,174 | 2,393 / 2,352 | 1,411 / 1,430 | 1000 / 1000 / 1000 |
| `regex 1h` | 1,884 / 1,866 | 836 / 789 | 819 / 792 | 1000 / 1000 / 1000 |
| `regex 24h` | 2,077 / 3,850 (54 MB/s) | 2,997 / 2,983 (37 MB/s) | 2,004 / 2,293 (56 MB/s) | 1000 / 1000 / 1000 |
| `json status>=500 1h` | 28 / 16 | 71 / 46 | 73 / 42 | 103 / 103 / 103 |
| `json status>=500 24h` | 212 / 208 | 356 / 341 | 346 / 328 | 1000 / 1000 / 1000 |
| `needle 1h` | 375 / 0 (308 MB/s) | 806 / 763 (143 MB/s) | 811 / 769 (142 MB/s) | 0 / 0 / 0 |
| `needle 24h (full scan)` | 4,974 / 2,217 (558 MB/s) | 10,046 / 10,167 (276 MB/s) | 10,892 / 10,535 (255 MB/s) | 9 / 9 / 9 |
| `count by level 24h` | 8,854 / 1 (616 MB/s) | refused: 1499 series / refused: 1499 series | refused: 1600 series / refused: 1600 series | 4 / 0 / 0 |
| `topk rate 24h` | 8,813 / 1 (608 MB/s) | refused: 1569 series / refused: 1569 series | refused: 1600 series / refused: 1600 series | 12 / 0 / 0 |
| `count |= "error" 24h` | 5,520 / 1 (1072 MB/s) | refused: 1102 series / refused: 1080 series | refused: 1075 series / refused: 1075 series | 1 / 0 / 0 |
| `count by service, info 24h` | 4,978 / 10 (401 MB/s) | 6,806 / 639 (293 MB/s) | 6,950 / 713 (287 MB/s) | 50 / 50 / 50 |
| `topk rate, info 24h` | 5,075 / 1 (394 MB/s) | 5,454 / 610 (367 MB/s) | 6,750 / 703 (296 MB/s) | 12 / 12 / 12 |

#### Live tails

| | tails | delivered / expected (said dropped) | latency p50 / p99 / max ms | CPU cores |
|---|---|---|---|---|
| loki | 1 | 2,398 / 5,689 (1,000) | 257 / 497 / 498 | 0.06 |
| loki | 10 | 33,165 / 56,890 (9,600) | 249 / 497 / 502 | 0.08 |
| loki | 50 | 148,157 / 284,450 (50,000) | 252 / 498 / 510 | 0.12 |
| unidash-fast | 1 | 5,689 / 5,689 (0) | 2 / 3 / 5 | 0.06 |
| unidash-fast | 10 | 56,890 / 56,890 (0) | 2 / 4 / 5 | 0.09 |
| unidash-fast | 50 | 284,450 / 284,450 (0) | 3 / 9 / 15 | 0.21 |
| unidash-safe | 1 | 5,689 / 5,689 (0) | 2 / 4 / 5 | 0.07 |
| unidash-safe | 10 | 56,890 / 56,890 (0) | 2 / 4 / 6 | 0.11 |
| unidash-safe | 50 | 284,450 / 284,450 (0) | 3 / 9 / 12 | 0.23 |

#### Idle

Anonymous memory is the process's own (≈ RSS less shared files); memory is as `docker stats` shows it, with the file cache it uses.

| | empty: CPU cores, anonymous MB, memory MB | with the data: CPU cores, anonymous MB, memory MB |
|---|---|---|
| loki | 0.005, 48, 51 | 0.009, 545, 1335 |
| unidash-fast | 0.001, 11, 29 | 0.001, 296, 512 |
| unidash-safe | 0.001, 12, 29 | 0.001, 288, 506 |

- Loki was killed for its memory (exit 137) at the 200,000 lines/s step.

### Pi-class: 1 CPU, 1 GB, 1 GB of lines

#### Ingest

| | sustained lines/s | MB/s | push p50 / p99 ms | CPU cores | memory MB, max (anonymous) | first step that fell behind |
|---|---|---|---|---|---|---|
| loki | 30,873 | 7.8 | 57 / 321 | 0.18 | 1014 (1007) | asked 40,000, got 3,606, p99 8005 ms, 76 errors, drain 0 s |
| unidash-fast | 60,672 | 15.4 | 326 / 705 | 0.87 | 339 (208) | asked 80,000, got 73,516, p99 2782 ms, 0 errors, drain 0 s |
| unidash-safe | 40,736 | 10.3 | 232 / 473 | 0.79 | 309 (179) | asked 60,000, got 49,241, p99 4288 ms, 0 errors, drain 1 s |

#### Storage

| | raw GB pushed | lines | burst push, an hour's lines at a time (lines/s, MB/s) | memory MB max | flush and stop s | on disk MB | raw ÷ disk | on disk by part (MB) |
|---|---|---|---|---|---|---|---|---|
| loki | 1.00 | 3,957,616 | 358,862, 90.8 | 916 | 81 | 354 | 2.8 | chunks 352, tsdb-shipper-active 1 |
| unidash-fast | 1.00 | 3,957,616 | 94,914, 24.0 | 232 | 2 | 342 | 2.9 | logs.sqlite 342, logs.sqlite used 342 |
| unidash-safe | 1.00 | 3,957,616 | 81,319, 20.6 | 242 | 2 | 369 | 2.7 | logs.sqlite 369, logs.sqlite used 343 |

#### Queries

ms, cold (first run after a restart) / warm (median of the next three). For queries that read over 100 MB, MB/s is the lines in the query's range (the smallest count the servers give: Loki counts lines it reads twice where a chunk spans two parts) divided by the cold time.

| query | loki | unidash-fast | unidash-safe | results |
|---|---|---|---|---|
| `selector 1h` | 30 / 15 | 20 / 15 | 20 / 15 | 1000 / 1000 / 1000 |
| `selector 24h` | 16 / 14 | 20 / 18 | 38 / 17 | 1000 / 1000 / 1000 |
| `|= "error" 1h` | 413 / 330 | 387 / 377 | 383 / 375 | 1000 / 1000 / 1000 |
| `|= "error" 24h` | 1,077 / 2,004 | 665 / 689 | 892 / 848 | 1000 / 1000 / 1000 |
| `regex 1h` | 1,620 / 1,541 | 685 / 681 | 679 / 657 | 1000 / 1000 / 1000 |
| `regex 24h` | 9,323 / 7,516 | 1,217 / 1,194 | 1,448 / 1,418 | 1000 / 1000 / 1000 |
| `json status>=500 1h` | 15 / 11 | 37 / 32 | 39 / 25 | 43 / 43 / 43 |
| `json status>=500 24h` | 323 / 287 | 529 / 562 | 553 / 526 | 791 / 791 / 791 |
| `needle 1h` | 311 / 0 | 430 / 431 | 460 / 432 | 0 / 0 / 0 |
| `needle 24h (full scan)` | 8,317 / 3,036 (268 MB/s) | server killed / server killed | server killed / server killed | 9 / 0 / 0 |
| `count by level 24h` | 12,090 / 1 (136 MB/s) | refused: 1600 series / refused: 1600 series | refused: 1600 series / refused: 1600 series | 4 / 0 / 0 |
| `topk rate 24h` | 12,350 / 2 (127 MB/s) | refused: 1600 series / refused: 1600 series | refused: 1600 series / refused: 1600 series | 13 / 0 / 0 |
| `count |= "error" 24h` | 8,703 / 1 (234 MB/s) | refused: 1058 series / refused: 1058 series | refused: 1082 series / refused: 1082 series | 1 / 0 / 0 |
| `count by service, info 24h` | 6,293 / 9 (106 MB/s) | 6,594 / 1,789 (101 MB/s) | 6,745 / 1,829 (99 MB/s) | 50 / 50 / 50 |
| `topk rate, info 24h` | 6,092 / 1 (110 MB/s) | 6,602 / 1,779 (101 MB/s) | 6,373 / 1,651 (105 MB/s) | 13 / 15 / 15 |

#### Live tails

| | tails | delivered / expected (said dropped) | latency p50 / p99 / max ms | CPU cores |
|---|---|---|---|---|
| loki | 1 | 5,172 / 5,689 (200) | 250 / 499 / 503 | 0.05 |
| loki | 10 | 38,447 / 56,890 (9,500) | 253 / 498 / 503 | 0.07 |
| loki | 50 | 0 / 3,250 (0) | 0 / 0 / 0 | 0.00 |
| unidash-fast | 1 | 5,689 / 5,689 (0) | 2 / 5 / 6 | 0.06 |
| unidash-fast | 10 | 56,890 / 56,890 (0) | 3 / 6 / 8 | 0.08 |
| unidash-fast | 50 | 284,450 / 284,450 (0) | 5 / 14 / 25 | 0.18 |
| unidash-safe | 1 | 5,689 / 5,689 (0) | 2 / 6 / 7 | 0.07 |
| unidash-safe | 10 | 56,890 / 56,890 (0) | 3 / 7 / 10 | 0.10 |
| unidash-safe | 50 | 284,450 / 284,450 (0) | 5 / 15 / 20 | 0.21 |

#### Idle

Anonymous memory is the process's own (≈ RSS less shared files); memory is as `docker stats` shows it, with the file cache it uses.

| | empty: CPU cores, anonymous MB, memory MB | with the data: CPU cores, anonymous MB, memory MB |
|---|---|---|
| loki | 0.005, 47, 49 | not measured (killed) |
| unidash-fast | 0.001, 11, 29 | 0.001, 171, 319 |
| unidash-safe | 0.001, 11, 29 | 0.001, 240, 393 |

- Loki was killed for its memory (exit 137) at the 40,000 lines/s step.

- *fast*'s query profile: the server was killed for its memory during the 24-hour search (fixed by change 9).

## What the profiles showed

CPU profiles of UniDash (the `profile` phase: 30 s under the heaviest pushes, 60 s under the heaviest queries, server
class, 3 GB of data), and a heap profile of the Pi-class search that ran out of memory. Shares are of all samples.

- **Pushes, safe durability**: the server used 1.8 of its 4 cores at its most; one goroutine, the store's writer, was
  the limit. It spent its time in SQLite: one `INSERT INTO head` per line (`writeHead`, 16%), one transaction per chunk
  (`saveChunk`, 5%) whose commits ran WAL checkpoints with an `fsync` each (a goroutine dump caught it there), and
  deflate (`encodeChunk`, 8%), all one after the other. Meanwhile pushes waited: the dump showed the 4 decoding slots
  waiting in `appendLocal` for the writer and 12 more pushes waiting for a slot.
- **Pushes, fast durability** (3.65 cores busy, the CPU is the limit): the push handler printed each line as JSON and
  the log feed read it back (`LogSpec.parse` 27%, JSON printing 22%: once to count a line's bytes for the quota, once
  for the message, once more per line as the frame live viewers get, 11%, of which the feed keeps its last 500),
  deflate in the writer (12%), a label key built and sorted for every line (`streamFor` 6%), and garbage collection (8%).
- **Queries**: decompressing chunks (`decodeChunk` 52%, flate itself 40%), then copying each line's labels into a map
  and building its series key for metric queries (`newLineCtx` 10%, `labelKey` 9%), garbage collection (6%), one SQL
  lookup per chunk (`chunkData` 5%) and the time-ordered merge of all streams (3 to 5%). Chunks that cross a part's
  boundary (queries run in one-hour parts) are decompressed once for each part.
- **Memory, Pi-class**: the 24-hour needle search was killed for its memory (1 GB) with *safe* and *fast* alike. The
  merge holds one decompressed chunk per stream: about 110 MB live for a 6-hour part over 1600 streams, two parts at
  once. With no memory limit Go lets the heap grow to twice what's live before collecting, past 1 GB.

## Changes made from the profiles

Each keeps what's stored and what queries answer the same (the related tests pass, and new ones hold the new paths to
the old), and each is measured below.

1. **Chunks are saved together.** A round of due heads is compressed in parallel (one goroutine a CPU) and saved 256
   chunks to a transaction, instead of one by one with a commit each (`flushStreams`, `saveChunks` in `logstore.go`).
   A failed save still puts every line back in its head.
2. **Head rows go in 64 to a statement** (`writeHead`).
3. **Pushes skip the JSON in between.** The push handler hands its decoded entries to the store as lines
   (`pushedLines` in `push.go`) instead of printing them as JSON for the feed to read back; each entry is printed once,
   for the bytes quota. `TestPushedLines` holds it to the old path over entries with invalid UTF-8, NUL bytes,
   labels too long to be labels, fields of every JSON type, levels in every form and times past the future limit.
4. **Frames only for viewers.** A push of thousands of lines made a frame (JSON for live widgets) for each, though the
   feed keeps 500 and nobody was watching; now only the frames a viewer could get are made (`hub.unseen`).
5. **A push's lines find their stream once.** Lines come stream by stream; a line with the same labels as the one
   before reuses its stream instead of building and sorting its label key (`appendLocal`).
6. **Decompression reuses its decompressors and buffers** and doesn't copy out lines outside the query's range
   (`decodeChunkIn`).
7. **Line filters before labels.** A query's leading line filters (`|=`, `|~`, …) look at the line before its labels
   are copied into a map, so the lines they drop cost no copy; a metric query with only line filters finds each
   stream's series once instead of building a series key per line (`leadingFilters`, `queryRange`).
8. **`sum by` counts by group.** `sum by (…)` of `count_over_time`, `rate`, `bytes_over_time` or `bytes_rate` counts
   each group's lines as it reads (`sumOfGroups` in `logeval.go`) instead of making a series per stream first. That's
   less work, and it removes a failure: a range function may give at most 1000 series, so over the benchmark's 1600
   streams `sum by (level) (count_over_time({job="bench"}[1m]))` (and Grafana's log volume, which is the same query)
   was refused. A `sum` with no `by` is counted the same way. Other aggregations over more than 1000 streams still
   are refused. `TestQuerySumByManyStreams`.
9. **A soft memory limit.** Unless `GOMEMLIMIT` says otherwise, `serve` gives Go's garbage collector a limit of 85%
   of what the process may use: its cgroup's limit (Docker's `--memory`, systemd's `MemoryMax`) or the machine's memory
   (`memoryLimit` in `cli.go`). The collector then works harder near the limit instead of letting the heap reach twice
   what's live. That fixed the Pi-class search that was killed: it now answers in 6 s at 700 MB.
10. **`-pprof ADDR`** on `serve` (left out of `-h`) serves Go's profiles, for this.

## Before and after

The same runs after the changes, for the classes and modes that were rerun (*fast* on the Pi-class wasn't).

### unidash-fast/server, before and after

| | before | after |
|---|---|---|
| sustained ingest, lines/s | 250,000 | 400,000 |
| most taken in a step, lines/s | 258,150 (3.71 cores) | 401,102 (2.85 cores) |
| burst push, lines/s | 344,814 | 771,229 |
| on disk MB | 888 | 888 |
| `selector 1h`, cold / warm ms | 30 / 16 | 29 / 17 |
| `selector 24h`, cold / warm ms | 108 / 90 | 76 / 49 |
| `|= "error" 1h`, cold / warm ms | 585 / 527 | 504 / 474 |
| `|= "error" 24h`, cold / warm ms | 2,393 / 2,352 | 1,215 / 1,231 |
| `regex 1h`, cold / warm ms | 836 / 789 | 776 / 758 |
| `regex 24h`, cold / warm ms | 2,997 / 2,983 | 1,802 / 1,839 |
| `json status>=500 1h`, cold / warm ms | 71 / 46 | 64 / 42 |
| `json status>=500 24h`, cold / warm ms | 356 / 341 | 319 / 288 |
| `needle 1h`, cold / warm ms | 806 / 763 | 645 / 613 |
| `needle 24h (full scan)`, cold / warm ms | 10,046 / 10,167 | 7,038 / 7,097 |
| `count by level 24h`, cold / warm ms | refused: 1499 series / refused: 1499 series | 6,483 / 1,001 |
| `topk rate 24h`, cold / warm ms | refused: 1569 series / refused: 1569 series | 6,471 / 979 |
| `count |= "error" 24h`, cold / warm ms | refused: 1102 series / refused: 1080 series | refused: 1073 series / refused: 1073 series |
| `count by service, info 24h`, cold / warm ms | 6,806 / 639 | 4,126 / 585 |
| `topk rate, info 24h`, cold / warm ms | 5,454 / 610 | 3,953 / 570 |

### unidash-safe/pi, before and after

| | before | after |
|---|---|---|
| sustained ingest, lines/s | 40,000 | 80,000 |
| most taken in a step, lines/s | 49,241 (0.87 cores) | 87,889 (0.91 cores) |
| burst push, lines/s | 81,319 | 192,131 |
| on disk MB | 369 | 369 |
| `selector 1h`, cold / warm ms | 20 / 15 | 18 / 13 |
| `selector 24h`, cold / warm ms | 38 / 17 | 20 / 18 |
| `|= "error" 1h`, cold / warm ms | 383 / 375 | 312 / 303 |
| `|= "error" 24h`, cold / warm ms | 892 / 848 | 583 / 524 |
| `regex 1h`, cold / warm ms | 679 / 657 | 609 / 592 |
| `regex 24h`, cold / warm ms | 1,448 / 1,418 | 1,079 / 1,059 |
| `json status>=500 1h`, cold / warm ms | 39 / 25 | 34 / 36 |
| `json status>=500 24h`, cold / warm ms | 553 / 526 | 512 / 505 |
| `needle 1h`, cold / warm ms | 460 / 432 | 378 / 351 |
| `needle 24h (full scan)`, cold / warm ms | server killed / server killed | 6,398 / 6,227 |
| `count by level 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 5,649 / 1,609 |
| `topk rate 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 5,827 / 1,740 |
| `count |= "error" 24h`, cold / warm ms | refused: 1082 series / refused: 1082 series | refused: 1269 series / refused: 1269 series |
| `count by service, info 24h`, cold / warm ms | 6,745 / 1,829 | 3,657 / 1,044 |
| `topk rate, info 24h`, cold / warm ms | 6,373 / 1,651 | 3,457 / 1,010 |

### unidash-safe/server, before and after

| | before | after |
|---|---|---|
| sustained ingest, lines/s | 60,000 | 160,000 |
| most taken in a step, lines/s | 75,917 (1.38 cores) | 161,443 (1.72 cores) |
| burst push, lines/s | 267,835 | 384,700 |
| on disk MB | 989 | 989 |
| `selector 1h`, cold / warm ms | 32 / 18 | 29 / 16 |
| `selector 24h`, cold / warm ms | 78 / 56 | 73 / 48 |
| `|= "error" 1h`, cold / warm ms | 572 / 535 | 530 / 496 |
| `|= "error" 24h`, cold / warm ms | 1,411 / 1,430 | 1,190 / 1,113 |
| `regex 1h`, cold / warm ms | 819 / 792 | 792 / 739 |
| `regex 24h`, cold / warm ms | 2,004 / 2,293 | 2,487 / 2,463 |
| `json status>=500 1h`, cold / warm ms | 73 / 42 | 67 / 43 |
| `json status>=500 24h`, cold / warm ms | 346 / 328 | 377 / 309 |
| `needle 1h`, cold / warm ms | 811 / 769 | 647 / 619 |
| `needle 24h (full scan)`, cold / warm ms | 10,892 / 10,535 | 7,009 / 7,017 |
| `count by level 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 6,314 / 768 |
| `topk rate 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 6,509 / 796 |
| `count |= "error" 24h`, cold / warm ms | refused: 1075 series / refused: 1075 series | refused: 1094 series / refused: 1091 series |
| `count by service, info 24h`, cold / warm ms | 6,950 / 713 | 4,000 / 520 |
| `topk rate, info 24h`, cold / warm ms | 6,750 / 703 | 4,045 / 506 |

## Bigger changes, ranked

Not built; each with what the measurements say it would bring, what it costs and what could go wrong. Ranked by
gain for the cost.

1. **Token filters per chunk for searches.** The 24-hour needle search reads every line of the day (2.8 GB on the
   server class) to find 9. A small filter per chunk of the tokens in its lines (split on what isn't a letter or digit,
   hashed into a bloom filter of 1 to 2% of the chunk), checked before a chunk is read, lets `|= "<id>"` skip the chunks
   that can't hold it. The store already does this for spans: a trace id filter per chunk (`chunkFilter`, `filterHas`).
   *Gain*: searches for ids, request ids, IPs and rare words 10 to 100 times faster; nothing for common words. *Cost*:
   building the filter at flush (now in parallel), 1 to 3% more disk, deciding which literals are tokens. *Risk*: low;
   a false positive only costs a read.
2. **A real write-ahead log instead of the head table.** *Safe* writes every line as a row of the head table and
   deletes it when its chunk is written: two SQLite writes a line, by one goroutine, which caps *safe* at 60,000 lines
   a second on 4 cores while *fast* takes 250,000. And a push is answered before its lines are written: under load
   they can wait in memory for more than the promised second. An append-only log (checksummed records, a segment file
   per few MB, one `fsync` per batch of pushes, answered once their batch is synced, truncated by segment once its
   lines are in chunks) makes *safe* nearly as fast as *fast*, with "answered" meaning "on disk". *Cost*: a file
   format, replay on start, truncation, tests for every crash point (about 500 lines). *Risk*: recovery bugs lose
   lines; checksums and the existing durability tests limit that.
3. **Read each chunk once a query, with bounded memory.** A query runs in one-hour parts and every part decompresses
   the chunks it overlaps, so a chunk across a boundary is decompressed twice (more where chunks are longer than an
   hour), and each part's time-ordered merge holds one decompressed chunk per stream (110 MB for 6 hours of 1600
   streams on the Pi data). Metric queries don't need lines in order across streams (each series' samples are sorted
   afterwards anyway): they can read stream by stream, several at once, giving each chunk to the part its first line is
   in. Log queries with a limit can read newest chunks first with a heap of only the best lines so far. *Gain*: up to
   half the decompression on this data, memory per part from streams × chunk to workers × chunk, metric queries that
   use every core within a part. *Cost*: moderate, in `logscan.go` and `logquery.go`. *Risk*: ordering mistakes; the
   tests that hold split queries to whole ones catch most.
4. **A faster chunk codec for recent data.** Decompression is half of query CPU. Go's deflate reads these lines at 330
   to 430 MB/s per core (measured on chunks of 16 KB to 1 MB); snappy or LZ4 read several times faster, for about 30%
   more disk on this data (snappy 2.0 to 2.3 times against deflate's 3.3 to 3.9 in the same test). Keep deflate for
   chunks older than a day (rewritten by the compactor) and use the fast one for the newest, which most queries read;
   a version byte at the front of each chunk tells them apart. LZ4 and zstd aren't in Go's library: write the decoder
   (LZ4's is about 100 lines) or take a dependency. Splitting chunks into blocks of about 64 KB with their own times
   would also let a query decompress only the blocks in its range. *Risk*: format migration, two codecs to keep.
5. **Fewer, bigger chunks for quiet streams.** A live stream's chunk is cut after 15 minutes (or 5 quiet ones); Loki
   cuts after 2 hours or 1.5 MB. At this benchmark's volume (3 GB a day over 1600 streams) live chunks would hold
   about 20 KB, deflated 3.0 to 3.3 times instead of 3.6 to 3.9 for 64 KB and up, and 96 chunk rows a stream a day for
   queries to look up. Making the age a rule (an hour or two on servers), still bounded by *memory for recent lines*,
   saves about 10 to 15% of disk on this data and some per-chunk work in queries. *Risk*: with *fast*, a crash loses
   more; tie it to *safe* or the log above.
6. **The rest of the push path.** After the changes above a push still prints each line as JSON once, to count its
   bytes for the quota, and decodes into a map per stream and a string per line. Loki takes a line with about a third
   of UniDash's CPU. Counting the bytes from the fields' lengths (the same number, without printing) and decoding
   protobuf into reused buffers would take 20 to 30% more off. *Risk*: the quota count must stay exactly what it is.
7. **Metric queries without a sample per line.** `queryRange` keeps 16 bytes per matching line until the end, then
   walks them per step; counts, rates and byte counts can add into per-step buckets as lines come. *Gain*: memory from
   lines to series × steps, some CPU. *Cost*: small, in `logquery.go`/`logmetrics.go`.
8. **Don't hold queries back while chunks are written.** The writer holds the store's write lock while it compresses
   and saves a round of chunks, and queries wait for it. Compressing outside the lock (taking the lines under it,
   swapping the chunk in under it again) keeps query latency steady during heavy pushes. *Risk*: the lock is what keeps
   a reader from seeing a line in neither the head nor a chunk; it needs care and a test for that window.

## What this doesn't measure

- **Real hardware.** Everything ran in Docker Desktop's VM on one fast desktop: one x86 core is not a Raspberry Pi
  core, and the VM's virtual disk on NVMe is not an SD card, so the Pi-class shows what one core and 1 GB do, not a Pi.
  `fsync` in the VM may be cheaper than on real disks.
- **Long-running behaviour.** The day of data was pushed in about a minute, in hourly slices with chunks cut between
  them; live, chunks are cut by time (UniDash every 15 minutes, Loki every 2 hours), which changes chunk sizes, disk
  and query cost (see idea 5). Retention, compaction (Loki's compactor never ran over the data) and object storage
  weren't exercised.
- **Durability under failure.** No crashes or power cuts were tested. *Safe* answers a push before writing it, and
  SQLite runs with `synchronous=NORMAL`, so a power cut can lose the last moments; Loki answers after its WAL write,
  which it doesn't `fsync` either.
- **Clusters**: UniDash's cluster mode and Loki's microservices weren't measured, only one process each.
- **Grafana and Alloy**: their memory is taken idle, not under load.
- **Data**: one kind of data. Lines with fewer random ids compress better (real logs often 5 to 10 times), which favours
  deflate (UniDash) over snappy (Loki) on disk.
- **Push latency** is the client's time for a 1 MiB batch, not a line's time to be searchable.
- **Loki's tails** delivered only part of the lines (it reports some as dropped); its settings for tails weren't tuned.

## Method

### Machine and versions

- AMD Ryzen 7 9700X (8 cores, 16 threads), 60 GB of memory, Samsung 990 PRO NVMe; Fedora 45, Linux 7.2.15.
- Docker Desktop 29.9.2: containers run in its VM (16 virtual CPUs, 7.75 GB, Linux 7.0.14), on its virtual disk.
- UniDash from this tree (2026-11-17), built with Go 1.27.4 as `CGO_ENABLED=0 go build -trimpath`.
- Grafana Loki 3.7.10 (`grafana/loki:latest`, built with Go 1.26.10).
- Another program (a light browser-check helper) ran on the machine throughout. The harness waits for the host's
  1-minute load average to be under 6 before each measured step; the loads it saw are kept in `results.json`.

### Two resource classes

Each server runs alone in a container limited with `--cpus` and `--memory` (and `--memory-swap` the same, so no swap):

| class | limits | UniDash's rules profile | data for storage and queries |
|---|---|---|---|
| server | 4 CPUs, 4 GB | *server* | 3 GB of lines |
| Pi-class | 1 CPU, 1 GB | *Small* | 1 GB of lines |

The Pi-class is an approximation: one fast x86 core is several times a Raspberry Pi 4's core, and the disk is an NVMe
drive, not an SD card. Read it as "one core and 1 GB", not as a Pi.

### How each is set up

**UniDash**: the static binary in `alpine:3.22`, data on a Docker volume, `unidash serve -tls=false` (plain HTTP on
the Docker network), an admin and a full API token made through the API. Rules: the class's profile, with three limits
lifted so the benchmark measures capacity, not limits: *lines a second per feed* off (0), *label combinations per feed*
100,000, *disk space* unlimited. *Durability* is *safe* (lines written to the head table within a second) or *fast*
(written only as chunks); both are measured. Everything else is the profile's: memory for recent lines (256 MB /
32 MB), chunk size (1 MB / 256 KB), query split (1 h / 6 h) and parts at once (8 / 2), results cache (256 MB / 16 MB).
Lines arrive through `POST /loki/api/v1/push` into the feed `server/push`; `service_name`, `job`, `host` stay labels
and `level` becomes the line's level label.

**Loki**: single binary (`-target=all`), filesystem storage, TSDB index (schema v13), no auth, WAL on, replication 1
(`scripts/bench/loki.yaml`). Limits raised: ingestion rate and burst, per-stream rate, streams per tenant (no limit),
query length, entries per query, series per query, tail connections, query timeout (10 min); old lines accepted. Its
results cache is the same size as UniDash's (256 MB / 16 MB, embedded). Two settings differ from its defaults, both
for the backfill: `query_ingesters_within: 0` (a backfilled day can still sit in the ingester, so always ask it) and a
WAL checkpoint every minute instead of five (so the WAL is truncated soon after the backfill is flushed). Everything
else is Loki's default: 1 h query splits, 32 parts at once, 4 concurrent queries per querier, chunk target 1.5 MB,
snappy chunks.

**The client** is `scripts/bench` itself, run in a third container on the same Docker network (no CPU limit), so no
traffic goes through Docker Desktop's port forwarding. It pushes protobuf `PushRequest`s compressed with snappy, as
Promtail and Alloy do, from 16 senders that each own a sixteenth of the streams (by volume), like 16 shippers. Batches
are at most 1 MiB of lines or one second's worth, Alloy's defaults. A push that fails is counted, not retried, except
when filling the store.

### The data

1600 streams: 50 services × 8 hosts × 4 levels, labeled `{job="bench", service_name, host, level}`. Services get lines
by a Zipf-like weight (the busiest about 10 times the quietest), levels 72% info, 15% debug, 9% warn, 4% error. Lines
are nginx-style access lines, JSON lines and plain application lines (the mix depends on the service), 150 to 400
bytes, 254 on average, with random request ids (32 hex digits), trace ids, user ids and numbers, and words drawn from
a Zipf distribution. JSON lines carry `status` (5xx for errors) for `| json | status >= 500`. About ten lines in the
day carry a fixed "needle" id, for a search that must read everything. The same seed gives the same lines, so both
systems store the same bytes. These lines are harder to compress than many real logs (the random ids are a third of
each line): deflate gets 3.3 to 3.9 times on them.

### What each measure does

- **Ingest**: steps of 30 seconds at rising rates (lines a second; MB/s counts the lines' bytes), lines dated when
  sent. A step keeps up when the client pushed at least 95% of the asked rate with no errors, a p99 push latency under
  2 s, and the server's CPU fell back under a quarter of a core within 10 s of the step (nothing left over). The ramp
  stops at the first step that doesn't. CPU and memory come from the Docker API every second: cores used over the step,
  and memory as `docker stats` shows it (usage less inactive file cache) and as anonymous memory (≈ RSS).
- **Storage**: 3 GB (1 GB) of lines dated over 26 hours, pushed as fast as the server takes them, in 26 slices of
  one hour each. After each slice the server cuts its chunks, as it would running live: UniDash by a clean restart (a
  clean stop writes every head as a chunk), Loki by `POST /flush`. Without that, a day pushed in a minute makes
  chunks a day long, which every one-hour part of a query reads again (24 times the work, for both). Then Loki is
  flushed again and waits for a WAL checkpoint, UniDash is stopped cleanly, and the volume is measured with `du`. For
  UniDash the SQLite file's free pages (left by the head table, reused later) are counted apart.
- **Queries**: each query after a restart of the server (nothing cached in the process; the VM's page cache stays
  warm, so "cold" is cold for the program, not for the disk), then three more times: cold is the first run, warm the
  median of the others. Log queries ask for 1000 lines, newest first, as Grafana's Explore does; metric queries use a
  60 s or 300 s step. "1h" is the last hour of the data, "24h" the last day. MB/s is the server's own count of line
  bytes it processed divided by the time to the response's last byte. Time to first byte is in `results.json`; both
  send a query's answer in one piece, so it's within a few ms of the total.
- **Live**: 1, 10 and 50 tails of `{service_name=~"search|inventory|shipping"}` (about 9% of lines) while 2000 lines
  a second arrive in batches of a tenth of a second, dated when sent. Latency is from the push being sent to the line
  reaching the tail. Loki is tailed through its websocket (`/loki/api/v1/tail`); UniDash has no websocket tail, so
  through its own `/api/query/tail` (server-sent events).
- **Idle**: CPU and memory over 30 s after 30 s of quiet, empty and with the stored data.

## How to rerun

Needs Docker with `alpine:3.22` and `grafana/loki:latest`, and Go. From the repository's folder:

```bash
go run ./scripts/bench run                       # everything: about 4 hours
go run ./scripts/bench run -targets loki -classes pi -phases ingest   # a part
go run ./scripts/bench report                     # the tables, from ~/.cache/unidash-bench/results.json
```

`-targets` takes `unidash-safe`, `unidash-fast` and `loki`; `-classes` `server` and `pi`; `-phases` `ingest`,
`fill`, `query`, `tail`, `profile` and `idle` (query, tail and profile use the data fill left on the volume). `-gb`
changes the data's size, `-rates` the ingest steps, `-step` their length, and `-label` keeps a run's results apart
from earlier ones. Containers are named `ubench-*` and the volume `ubench-data`; the run removes and remakes them.

To profile UniDash yourself, start it with `-pprof 127.0.0.1:6060` (left out of `unidash serve -h`: it has no login,
so keep it on loopback) and take `go tool pprof http://127.0.0.1:6060/debug/pprof/profile?seconds=30`. The `profile`
phase does this under the heaviest queries and pushes, into `~/.cache/unidash-bench/profiles`.
