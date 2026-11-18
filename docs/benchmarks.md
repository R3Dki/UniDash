# Benchmarks: the log store against Grafana Loki

How UniDash's log store compares with Grafana Loki on one machine: pushing lines, storing them, querying them, following
them live, and sitting idle. Both run in containers with the same CPU and memory limits, get the same generated lines
from the same client through Loki's push API, and answer the same LogQL through Loki's query API. The harness is
`scripts/bench`; [How to rerun](#how-to-rerun) is at the end.

## Results

Measured on 2026-11-17, in three runs: the first (the tables under each class, with Loki), one after the [first round
of changes](#changes-made-from-the-profiles), and one after the [second](#second-round-the-ranked-changes-built), whose
tables follow the first run's. Loki ran once; its numbers are the same throughout.

In short, after both rounds:

| | UniDash | Loki |
|---|---|---|
| lines a second taken, server class | 600,000 *fast*; 300,000 *safe*, each push on disk before it's answered; at 2 to 2.8 GB | 160,000 at 4 GB; killed for memory at 200,000 |
| lines a second taken, Pi-class | 160,000 *fast*, 130,000 *safe*, at 420 to 460 MB | 30,000 at 1 GB; fails at 40,000 |
| an hour's lines pushed at once (the fill), server / Pi-class | 1.3 million / 470,000 *fast*, 860,000 / 370,000 *safe* | 930,000 / 360,000 |
| disk for the same lines, server / Pi-class | 1,245 / 467 MB while all of it is under a day old (LZ4); about 950 / 360 MB estimated once it's rewritten | 955 / 354 MB |
| live tails, 50 viewers | every line, p99 6 ms (Pi-class 14 ms) | about half the lines, p99 500 ms (Pi-class: none) |
| text and regex searches over a day | 0.2 to 0.65 s (Pi-class 0.2 to 0.9 s) | 0.5 to 4.9 s (Pi-class 1.1 to 9.3 s) |
| one rare id over a day (reads everything) | 0.17 to 0.23 s (Pi-class too): the token filters skip the chunks without it | 2 to 5 s (Pi-class 3 to 8 s) |
| metric queries over a day, first run / again | 0.8 to 1.9 s / 0.13 to 0.29 s (Pi-class 1 to 2.5 s / 0.4 to 0.85 s) | 5 to 9 s / 1 to 10 ms (Pi-class 6 to 12 s / 1 to 10 ms) |
| idle, empty | 11 MB, 0.001 cores | 48 MB, 0.005 cores |
| clean stop after the fill | 1 s | 80 to 120 s |

Where Loki was still ahead after the second round: a query asked again (its results cache answered in a
millisecond, UniDash counted again), CPU per pushed line, and disk for lines under a day old, which UniDash kept in a
faster, bigger format for a day. All three were then built, and clusters got the single-server query gains (the
[third round](#third-round-queries-asked-again-and-clusters) and [what's next](#where-loki-is-still-ahead-and-whats-next)).
[Quick runs on 2026-11-18](#the-server-round-measured-quick-runs) measured them: UniDash now takes less disk than
Loki (318 against 321 MB on the server class), answers a count asked again in 3 ms (Loki 380 ms), and pushes 30%
more lines a second than before; a metric query asked for the first time got slower (0.9 s instead of 0.5 on the
server class, against Loki's 5.6 s), as chunks older than two hours are now deflate.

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

### Server class after both rounds

UniDash alone (Loki's numbers are in the first run's tables above). The fill's *memory MB max* reads 0 where the once-a-second sampler missed the fill, which now takes a few seconds.

#### Ingest

| | sustained lines/s | MB/s | push p50 / p99 ms | CPU cores | memory MB, max (anonymous) | first step that fell behind |
|---|---|---|---|---|---|---|
| unidash-fast | 593,083 | 150.1 | 40 / 530 | 3.36 | 2831 (2044) | asked 800,000, got 606,274, p99 677 ms, 0 errors, drain 0 s |
| unidash-safe | 301,451 | 76.3 | 63 / 543 | 1.87 | 2057 (1399) | asked 400,000, got 366,925, p99 744 ms, 0 errors, drain 1 s |

#### Storage

| | raw GB pushed | lines | burst push, an hour's lines at a time (lines/s, MB/s) | memory MB max | flush and stop s | on disk MB | raw ÷ disk | on disk by part (MB) |
|---|---|---|---|---|---|---|---|---|
| unidash-fast | 3.01 | 11,873,264 | 1,331,342, 337.0 | 0 | 1 | 1245 | 2.4 | logs.sqlite 1245, logs.sqlite used 1245 |
| unidash-safe | 3.01 | 11,873,264 | 855,629, 216.6 | 468 | 1 | 1245 | 2.4 | logs.sqlite 1245, logs.sqlite used 1245 |

#### Queries

ms, cold (first run after a restart) / warm (median of the next three). For queries that read over 100 MB, MB/s is the lines in the query's range (the smallest count the servers give: Loki counts lines it reads twice where a chunk spans two parts) divided by the cold time.

| query | unidash-fast | unidash-safe | results |
|---|---|---|---|
| `selector 1h` | 15 / 12 | 15 / 10 | 1000 / 1000 |
| `selector 24h` | 26 / 14 | 16 / 15 | 1000 / 1000 |
| `|= "error" 1h` | 181 / 145 | 180 / 138 | 1000 / 1000 |
| `|= "error" 24h` | 266 / 206 | 235 / 207 | 1000 / 1000 |
| `regex 1h` | 591 / 551 | 610 / 540 | 1000 / 1000 |
| `regex 24h` | 656 / 615 | 648 / 599 | 1000 / 1000 |
| `json status>=500 1h` | 30 / 18 | 39 / 19 | 103 / 103 |
| `json status>=500 24h` | 158 / 119 | 170 / 125 | 1000 / 1000 |
| `needle 1h` | 106 / 74 | 106 / 74 | 0 / 0 |
| `needle 24h (full scan)` | 170 / 140 | 175 / 133 | 9 / 9 |
| `count by level 24h` | 1,623 / 264 (1711 MB/s) | 1,602 / 256 (1733 MB/s) | 4 / 4 |
| `topk rate 24h` | 1,598 / 275 (1741 MB/s) | 1,524 / 263 (1826 MB/s) | 13 / 13 |
| `count |= "error" 24h` | 1,859 / 276 (1498 MB/s) | 1,858 / 286 (1498 MB/s) | 1 / 1 |
| `count by service, info 24h` | 863 / 156 (2311 MB/s) | 877 / 155 (2275 MB/s) | 50 / 50 |
| `topk rate, info 24h` | 835 / 135 (2397 MB/s) | 834 / 134 (2398 MB/s) | 12 / 12 |

#### Live tails

| | tails | delivered / expected (said dropped) | latency p50 / p99 / max ms | CPU cores |
|---|---|---|---|---|
| unidash-fast | 1 | 5,689 / 5,689 (0) | 1 / 2 / 4 | 0.04 |
| unidash-fast | 10 | 56,890 / 56,890 (0) | 1 / 2 / 4 | 0.06 |
| unidash-fast | 50 | 284,450 / 284,450 (0) | 3 / 6 / 9 | 0.19 |
| unidash-safe | 1 | 5,674 / 5,674 (0) | 1 / 2 / 4 | 0.05 |
| unidash-safe | 10 | 56,740 / 56,740 (0) | 1 / 3 / 5 | 0.07 |
| unidash-safe | 50 | 283,700 / 283,700 (0) | 3 / 6 / 9 | 0.19 |

#### Idle

Anonymous memory is the process's own (≈ RSS less shared files); memory is as `docker stats` shows it, with the file cache it uses.

| | empty: CPU cores, anonymous MB, memory MB | with the data: CPU cores, anonymous MB, memory MB |
|---|---|---|
| unidash-fast | 0.001, 11, 28 | 0.001, 223, 238 |
| unidash-safe | 0.001, 11, 29 | 0.001, 224, 241 |

### Pi-class after both rounds

#### Ingest

| | sustained lines/s | MB/s | push p50 / p99 ms | CPU cores | memory MB, max (anonymous) | first step that fell behind |
|---|---|---|---|---|---|---|
| unidash-fast | 161,026 | 40.7 | 24 / 258 | 0.80 | 419 (277) | asked 200,000, got 172,076, p99 1262 ms, 0 errors, drain 0 s |
| unidash-safe | 130,388 | 33.0 | 66 / 195 | 0.72 | 462 (335) | asked 160,000, got 134,464, p99 1014 ms, 0 errors, drain 0 s |

#### Storage

| | raw GB pushed | lines | burst push, an hour's lines at a time (lines/s, MB/s) | memory MB max | flush and stop s | on disk MB | raw ÷ disk | on disk by part (MB) |
|---|---|---|---|---|---|---|---|---|
| unidash-fast | 1.00 | 3,957,616 | 472,639, 119.6 | 0 | 1 | 466 | 2.1 | logs.sqlite 466, logs.sqlite used 466 |
| unidash-safe | 1.00 | 3,957,616 | 367,638, 93.1 | 0 | 1 | 468 | 2.1 | logs.sqlite 468, logs.sqlite used 468 |

#### Queries

ms, cold (first run after a restart) / warm (median of the next three). For queries that read over 100 MB, MB/s is the lines in the query's range (the smallest count the servers give: Loki counts lines it reads twice where a chunk spans two parts) divided by the cold time.

| query | unidash-fast | unidash-safe | results |
|---|---|---|---|
| `selector 1h` | 15 / 9 | 14 / 12 | 1000 / 1000 |
| `selector 24h` | 17 / 14 | 22 / 12 | 1000 / 1000 |
| `|= "error" 1h` | 178 / 186 | 229 / 185 | 1000 / 1000 |
| `|= "error" 24h` | 225 / 268 | 266 / 228 | 1000 / 1000 |
| `regex 1h` | 834 / 794 | 703 / 696 | 1000 / 1000 |
| `regex 24h` | 872 / 816 | 827 / 784 | 1000 / 1000 |
| `json status>=500 1h` | 22 / 19 | 25 / 17 | 43 / 43 |
| `json status>=500 24h` | 422 / 382 | 415 / 387 | 791 / 791 |
| `needle 1h` | 103 / 88 | 115 / 89 | 0 / 0 |
| `needle 24h (full scan)` | 230 / 145 | 176 / 139 | 9 / 9 |
| `count by level 24h` | 1,983 / 722 (467 MB/s) | 2,019 / 736 (458 MB/s) | 4 / 4 |
| `topk rate 24h` | 2,017 / 781 (460 MB/s) | 1,945 / 771 (477 MB/s) | 13 / 13 |
| `count |= "error" 24h` | 2,353 / 846 (394 MB/s) | 2,461 / 828 (377 MB/s) | 1 / 1 |
| `count by service, info 24h` | 1,124 / 400 (592 MB/s) | 1,079 / 401 (617 MB/s) | 50 / 50 |
| `topk rate, info 24h` | 1,034 / 390 (645 MB/s) | 1,136 / 393 (588 MB/s) | 15 / 15 |

#### Live tails

| | tails | delivered / expected (said dropped) | latency p50 / p99 / max ms | CPU cores |
|---|---|---|---|---|
| unidash-fast | 1 | 5,689 / 5,689 (0) | 1 / 3 / 5 | 0.03 |
| unidash-fast | 10 | 56,890 / 56,890 (0) | 2 / 4 / 11 | 0.06 |
| unidash-fast | 50 | 284,450 / 284,450 (0) | 4 / 12 / 23 | 0.16 |
| unidash-safe | 1 | 5,679 / 5,679 (0) | 1 / 3 / 4 | 0.04 |
| unidash-safe | 10 | 56,740 / 56,740 (0) | 2 / 4 / 6 | 0.07 |
| unidash-safe | 50 | 283,700 / 283,700 (0) | 5 / 14 / 46 | 0.17 |

#### Idle

Anonymous memory is the process's own (≈ RSS less shared files); memory is as `docker stats` shows it, with the file cache it uses.

| | empty: CPU cores, anonymous MB, memory MB | with the data: CPU cores, anonymous MB, memory MB |
|---|---|---|
| unidash-fast | 0.001, 11, 29 | 0.001, 171, 186 |
| unidash-safe | 0.001, 11, 30 | 0.001, 150, 209 |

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

## Second round: the ranked changes, built

The eight bigger changes the first round ranked were built on 2026-11-17, each on its own and then merged, under the
same rule: what's stored and what queries answer stay the same. Go benchmarks (`go test -bench`, numbers below each)
measured each one alone, on the same desktop with other work running; the Docker runs in [Before and
after](#before-and-after) measure them together.

11. **Token filters per chunk.** Each log chunk's filter column holds a Bloom filter of its lines' tokens
    (`tokenFilter` in `logtokens.go`): runs of letters and digits, compared without case as `(?i)` folds them. Short
    tokens are kept whole; long ones (ids) as the 8-grams winnowing picks, so a search for an id, which may be a piece of
    a longer token, still finds it. Searches skip chunks whose filter can't hold their leading `|=`, `|~` or `|>`
    literals, here, in shared storage and on other ingesters; a filter only ever says "maybe" (`TestTokenFilterNoMisses`
    and `FuzzTokenFilter` cut literals at every byte). It's 10 bits a key, at most 2% of the lines' bytes, and costs
    about 6 ms a MB when a chunk is made. A 6-hour search for one id over 400 streams went from 133 to 9 ms.
12. **Each chunk read once, with bounded memory.** Outside a cluster, a log query isn't split into parts any more: it
    reads chunks newest first, as many at once as a query's parts, into a heap of the best lines, and stops when no
    remaining chunk can beat them (`queryLinesLocal`). A metric query reads chunk by chunk in any order, and the parts of
    a split query that aren't cached share one read (`rangeMemo`), so chunks across part boundaries and lookback windows
    aren't decompressed twice. Peak heap per query went from about 130 MB to 4 to 22 MB on 400 streams; 1000 lines of
    `{job="bench"}` from 85 to 20 ms. `TestQueryReadsLikeBefore` holds answers to the old path byte for byte over random
    stores and queries.
13. **Counts by bin.** `count_over_time`, `rate`, `bytes_over_time`, `bytes_rate`, `present_over_time` and
    `absent_over_time` without `unwrap` add each line to its series' bin between window ends (`rangeRun`) instead of
    keeping 16 bytes a line: memory goes from lines to series × steps, with the same numbers to the bit.
14. **LZ4 for the newest day.** A chunk whose newest line is under a day old is written as LZ4 blocks of 128 KB, each
    with its oldest and newest time (`encodeChunkFast` in `chunkcodec.go`, encoder and decoder written here, no new
    dependency). Every 10 minutes a job rewrites those over 25 hours old as deflate (`recompact`; with shared storage the
    compact holder does it). On these lines LZ4 reads at about 3 GB/s a core against deflate's 420 MB/s, writes about as
    fast (150 MB/s), and takes 1.35 times deflate's space; `decodeChunkIn` decompresses only the blocks in its range.
    Old chunks read as before: an LZ4 chunk starts with a byte deflate reserves (block type 3).
15. **A write-ahead log for *safe*.** Lines go to `logs.wal` (checksummed records in 8 MB segments) instead of a row of
    the head table each, a batch at a time with one `fsync`: at once when a push waits, within a second otherwise. A
    push is answered once its batch is on disk, and pushes waiting together share the sync. Segments go once their lines
    are in chunks; a start reads the log back, dropping a torn last record and skipping a damaged older one loudly, and a
    seq per stream saved with its chunks keeps lines a chunk holds from coming back. An older store's head table is
    moved into the log once. In the Go push benchmark on 4 CPUs *safe* takes 640,000 lines a second, syncing, where it
    took 314,000 without; *fast* 786,000.
16. **Chunk age is a rule.** *Chunk age* (30 minutes with the Small profile, an hour on a server, two on a cluster node)
    replaces the fixed 15 minutes; a stream counts as quiet after a third of it. With *fast* it stays at most 15
    minutes, since a crash loses what's in memory.
17. **Flushes don't hold queries back.** Heads are copied for a chunk, compressed and saved without the store's write
    lock; lines leave their heads only as their chunks commit, under it, so a query sees each line once
    (`TestLogFlushWindow`). The longest query during a flush of 256 heads went from 350 to 20 ms.
18. **The rest of the push path.** A push counts each entry's bytes for the quota from its fields' lengths instead of
    printing it as JSON (`rcvEntry.jsonLen`, with the escape widths asked of `json.Marshal` at start), decoders keep
    times as numbers, a stream's lines share one labels map, Loki's protobuf is decompressed into a reused buffer, a
    body is read once, and frames of lines without fields are printed directly. A 1 MiB push of the benchmark's lines
    takes 1,250 ns a line instead of 2,770 with Loki's protobuf, with 2.5 allocations a line instead of 24
    (`BenchmarkPush`). `TestRcvEntryLen` and `FuzzRcvEntryLen` hold the count to `json.Marshal`.

Also: label rules for keeping log lines (*Keep log lines by label*, README), which aren't about speed.

## Third round: queries asked again, and clusters

Built on 2026-11-17 for two gaps the second round left (items 1 and 4 of [what's
next](#where-loki-is-still-ahead-and-whats-next)), under the same rule, and measured with Go benchmarks on 4 CPUs of
the same desktop; the Docker runs haven't been repeated since.

19. **The newest part of a chart is kept.** The results cache keeps the parts of a chart wholly in the past; the
    newest part, where lines still arrive, was counted again on every refresh. For the counting functions
    (`count_over_time`, `rate`, `bytes_over_time`, `bytes_rate`, `present_over_time`, `absent_over_time`) its counts
    by bin are kept now (`logrecent.go`), by who asks, the function and its steps, and the same chart asked again adds
    only what's new: the chunks made since (SQLite numbers them in order) and each stream's head lines after the last
    one counted (a head that has become a chunk meanwhile has what it gave taken back out, and is counted whole).
    The bins are every window start and end of the chart's step, from its first window on to 10 minutes past now, so
    a dashboard's chart that moves on, on whole steps, finds its windows there, and late lines just add to their bins.
    Deletes and retention (by feed and by label) drop the counts; so does a chunk deleted without a mark, as the
    chunks counted are counted again each time by an index, and the newest one counted must still be there, since
    SQLite gives its id again once it's gone. Its memory is a rule, *Newest counts* (4 MB on a Pi, 64 MB on a
    server, 256 MB on a cluster node). A part the chart's start cuts (its first hour, on a dashboard) is counted whole
    and kept in the results cache, as it would be counted again on every refresh otherwise. `sum by (level)
    (count_over_time({job="bench"}[1m]))` over 24 hours of 400 streams (1.07 million lines), asked again: 25 ms
    before, 0.8 ms after; 0.9 ms with 100 new lines between asks (`BenchmarkRepeatedQuery`). `TestRecentCounts` holds
    the kept counts to counting anew over random stores, queries and changes between asks (lines new, late, out of
    order, dated ahead and in new streams, heads becoming chunks, deletes, retention, the chart moving on).
20. **Clusters read on each instance.** A cluster's queries merged every line of every copy on the querier, in time
    order. Each ingester now runs its part on its own store, with the single server's gains (token filters, each
    chunk read once, counts by bin), and sends back only its best lines, or its counts by bin (`cluster_reduce.go`).
    A search runs whole, not in hourly parts. Each stream is counted on one of its copies, the one whose lines cover
    the chart's time best; the others sum the lines that pass (how many, and a check of each that's the same on every
    instance), and a stream whose copies with lines differ has its count taken back out and its lines merged as
    before. Charts of values (`unwrap`) and charts in shared storage, where the bucket may hold a line twice, still
    merge every line. On 3 instances in one process keeping each stream on 2, 6 hours of 200 streams (273,000 lines):
    a needle search 11 → 5 ms, 1000 lines of `{job="bench"}` 61 → 15 ms, `count by level` 138 → 95 ms and `rate by
    service` with a filter 149 → 108 ms, with 40% less allocated (`BenchmarkClusterQueries`; "before" with change 21,
    which helped the merge too: 13, 80, 146 and 160 ms without). `TestClusterReadsLikeBefore` holds the answers to the
    merge's over random lines (some kept by one copy only) and queries; `TestClusterReadsShared` and
    `TestClusterReadsOlderInstance` the same with shared storage and with an instance from before.
21. **SQLite connections are kept.** A query reads as many chunks at once as *Parts of a query at once* (8 on a
    server), but Go's database pool kept 2 idle connections, so every read past those opened a new one (18% of a
    cluster query's CPU). The log store keeps as many as a query reads at once.

## The server round, measured: quick runs

Measured on 2026-11-18 with the [quick run](#how-to-rerun) (a third of the data, one ingest step pushing as fast as
the server takes lines), after the third round and the [disk and CPU changes](#where-loki-is-still-ahead-and-whats-next)
were built. Quick runs use less data than the tables above, so their numbers only compare with each other. *Before*
is the same quick run on the code before this round (it shared the machine with other work; the load stayed under
6).

**UniDash, before and after** (cold / warm ms for queries):

| | server class, before | after | Pi-class, before | after |
|---|---|---|---|---|
| ingest *safe*, lines/s | 359,000 | 414,000 | 140,000 | 160,000 |
| ingest *fast*, lines/s | 646,000 | 844,000 | 166,000 | 214,000 |
| an hour's lines at a time (the fill), lines/s | 813,000 | 962,000 | 342,000 | 442,000 |
| on disk | 416 MB | 318 MB | 139 MB | 107 MB |
| `\|= "error"` over a day | 165 / 124 | 136 / 97 | 158 / 175 | 155 / 115 |
| regex over a day | 640 / 629 | 579 / 543 | 817 / 801 | 668 / 687 |
| one rare id over a day | 83 / 85 | 74 / 46 | 78 / 71 | 73 / 69 |
| count by level over a day | 509 / 131 | **907 / 4** | 630 / 266 | **1,361 / 3** |
| topk rate over a day | 532 / 124 | **900 / 3** | 651 / 270 | **1,386 / 2** |

A metric query asked again now answers from its kept counts in 2 to 4 ms. Asked for the first time it got slower:
chunks older than *Fast chunks for* (two hours on a server, one on a Pi) are deflate now, which reads at about a
third of LZ4's speed, so counting every line of the day takes 0.9 s instead of 0.5 (Pi-class 1.4 s instead of 0.6).
A longer *Fast chunks for* trades disk back for that speed.

**UniDash against Loki** (the latest quick runs, cold / warm ms for queries):

| | UniDash, server class | Loki | UniDash, Pi-class | Loki |
|---|---|---|---|---|
| ingest for 20 s, lines/s | 498,000 *safe*, 844,000 *fast*, at 2.2 to 2.6 GB | 863,000, holding it all in memory: 4,065 MB of its 4 GB | 157,000 *safe*, 212,000 *fast*, at 440 to 600 MB | 63,000 with 166 errors, then killed for memory |
| the fill, lines/s | 992,000 | 883,000 | 464,000 | 355,000 |
| on disk | 318 MB | 321 MB | 107 MB | 109 MB |
| clean stop after the fill | 1 s | 7 s | 1 s | 9 s |
| `\|= "error"` over a day | 143 / 103 | 512 / 2,244 | 140 / 158 | 5,718 / 1,802 |
| regex over a day | 582 / 552 | 2,293 / 4,078 | 709 / 692 | 8,006 / 9,079 |
| json `status >= 500` over a day | 129 / 94 | 176 / 161 | 89 / 162 | 197 / 204 |
| one rare id over a day | 75 / 54 | 4,345 / 2,125 | 76 / 70 | 5,226 / 2,231 |
| count by level over a day | 940 / 3 | 5,599 / 378 | 1,383 / 3 | 6,073 / 200 |
| topk rate over a day | 907 / 3 | 5,307 / 403 | 1,384 / 3 | 6,332 / 204 |
| 10 live tails | every line, p99 3 ms | 89% of lines, p99 497 ms | every line, p99 5 ms | 79% of lines, p99 498 ms |
| idle with the data, the process's own memory | 125 MB | 475 MB | 66 MB | 486 MB |

On these runs Loki is ahead on nothing measured. Its 20 seconds of server-class ingest look as fast as UniDash's
*fast*, but it took them by holding every line in memory, at its limit; the long run's ramp, which pushes for
minutes, shows where that ends (killed at 200,000 lines a second). UniDash wrote them to disk as they came (with
*safe*, synced before each push was answered).

## Before and after

UniDash's numbers before any change, after both rounds, and after the first round alone (for the classes and modes that
were rerun then; *fast* on the Pi-class wasn't).

### unidash-fast/server, before and after both rounds

| | before | after both rounds |
|---|---|---|
| sustained ingest, lines/s | 250,000 | 600,000 |
| most taken in a step, lines/s | 258,150 (3.71 cores) | 606,274 (3.42 cores) |
| burst push, lines/s | 344,814 | 1,331,342 |
| on disk MB | 888 | 1245 |
| `selector 1h`, cold / warm ms | 30 / 16 | 15 / 12 |
| `selector 24h`, cold / warm ms | 108 / 90 | 26 / 14 |
| `|= "error" 1h`, cold / warm ms | 585 / 527 | 181 / 145 |
| `|= "error" 24h`, cold / warm ms | 2,393 / 2,352 | 266 / 206 |
| `regex 1h`, cold / warm ms | 836 / 789 | 591 / 551 |
| `regex 24h`, cold / warm ms | 2,997 / 2,983 | 656 / 615 |
| `json status>=500 1h`, cold / warm ms | 71 / 46 | 30 / 18 |
| `json status>=500 24h`, cold / warm ms | 356 / 341 | 158 / 119 |
| `needle 1h`, cold / warm ms | 806 / 763 | 106 / 74 |
| `needle 24h (full scan)`, cold / warm ms | 10,046 / 10,167 | 170 / 140 |
| `count by level 24h`, cold / warm ms | refused: 1499 series / refused: 1499 series | 1,623 / 264 |
| `topk rate 24h`, cold / warm ms | refused: 1569 series / refused: 1569 series | 1,598 / 275 |
| `count |= "error" 24h`, cold / warm ms | refused: 1102 series / refused: 1080 series | 1,859 / 276 |
| `count by service, info 24h`, cold / warm ms | 6,806 / 639 | 863 / 156 |
| `topk rate, info 24h`, cold / warm ms | 5,454 / 610 | 835 / 135 |

### unidash-safe/server, before and after both rounds

| | before | after both rounds |
|---|---|---|
| sustained ingest, lines/s | 60,000 | 300,000 |
| most taken in a step, lines/s | 75,917 (1.38 cores) | 366,925 (2.28 cores) |
| burst push, lines/s | 267,835 | 855,629 |
| on disk MB | 989 | 1245 |
| `selector 1h`, cold / warm ms | 32 / 18 | 15 / 10 |
| `selector 24h`, cold / warm ms | 78 / 56 | 16 / 15 |
| `|= "error" 1h`, cold / warm ms | 572 / 535 | 180 / 138 |
| `|= "error" 24h`, cold / warm ms | 1,411 / 1,430 | 235 / 207 |
| `regex 1h`, cold / warm ms | 819 / 792 | 610 / 540 |
| `regex 24h`, cold / warm ms | 2,004 / 2,293 | 648 / 599 |
| `json status>=500 1h`, cold / warm ms | 73 / 42 | 39 / 19 |
| `json status>=500 24h`, cold / warm ms | 346 / 328 | 170 / 125 |
| `needle 1h`, cold / warm ms | 811 / 769 | 106 / 74 |
| `needle 24h (full scan)`, cold / warm ms | 10,892 / 10,535 | 175 / 133 |
| `count by level 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 1,602 / 256 |
| `topk rate 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 1,524 / 263 |
| `count |= "error" 24h`, cold / warm ms | refused: 1075 series / refused: 1075 series | 1,858 / 286 |
| `count by service, info 24h`, cold / warm ms | 6,950 / 713 | 877 / 155 |
| `topk rate, info 24h`, cold / warm ms | 6,750 / 703 | 834 / 134 |

### unidash-fast/pi, before and after both rounds

| | before | after both rounds |
|---|---|---|
| sustained ingest, lines/s | 60,000 | 160,000 |
| most taken in a step, lines/s | 73,516 (1.00 cores) | 172,076 (0.86 cores) |
| burst push, lines/s | 94,914 | 472,639 |
| on disk MB | 342 | 466 |
| `selector 1h`, cold / warm ms | 20 / 15 | 15 / 9 |
| `selector 24h`, cold / warm ms | 20 / 18 | 17 / 14 |
| `|= "error" 1h`, cold / warm ms | 387 / 377 | 178 / 186 |
| `|= "error" 24h`, cold / warm ms | 665 / 689 | 225 / 268 |
| `regex 1h`, cold / warm ms | 685 / 681 | 834 / 794 |
| `regex 24h`, cold / warm ms | 1,217 / 1,194 | 872 / 816 |
| `json status>=500 1h`, cold / warm ms | 37 / 32 | 22 / 19 |
| `json status>=500 24h`, cold / warm ms | 529 / 562 | 422 / 382 |
| `needle 1h`, cold / warm ms | 430 / 431 | 103 / 88 |
| `needle 24h (full scan)`, cold / warm ms | server killed / server killed | 230 / 145 |
| `count by level 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 1,983 / 722 |
| `topk rate 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 2,017 / 781 |
| `count |= "error" 24h`, cold / warm ms | refused: 1058 series / refused: 1058 series | 2,353 / 846 |
| `count by service, info 24h`, cold / warm ms | 6,594 / 1,789 | 1,124 / 400 |
| `topk rate, info 24h`, cold / warm ms | 6,602 / 1,779 | 1,034 / 390 |

### unidash-safe/pi, before and after both rounds

| | before | after both rounds |
|---|---|---|
| sustained ingest, lines/s | 40,000 | 130,000 |
| most taken in a step, lines/s | 49,241 (0.87 cores) | 134,464 (0.75 cores) |
| burst push, lines/s | 81,319 | 367,638 |
| on disk MB | 369 | 468 |
| `selector 1h`, cold / warm ms | 20 / 15 | 14 / 12 |
| `selector 24h`, cold / warm ms | 38 / 17 | 22 / 12 |
| `|= "error" 1h`, cold / warm ms | 383 / 375 | 229 / 185 |
| `|= "error" 24h`, cold / warm ms | 892 / 848 | 266 / 228 |
| `regex 1h`, cold / warm ms | 679 / 657 | 703 / 696 |
| `regex 24h`, cold / warm ms | 1,448 / 1,418 | 827 / 784 |
| `json status>=500 1h`, cold / warm ms | 39 / 25 | 25 / 17 |
| `json status>=500 24h`, cold / warm ms | 553 / 526 | 415 / 387 |
| `needle 1h`, cold / warm ms | 460 / 432 | 115 / 89 |
| `needle 24h (full scan)`, cold / warm ms | server killed / server killed | 176 / 139 |
| `count by level 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 2,019 / 736 |
| `topk rate 24h`, cold / warm ms | refused: 1600 series / refused: 1600 series | 1,945 / 771 |
| `count |= "error" 24h`, cold / warm ms | refused: 1082 series / refused: 1082 series | 2,461 / 828 |
| `count by service, info 24h`, cold / warm ms | 6,745 / 1,829 | 1,079 / 401 |
| `topk rate, info 24h`, cold / warm ms | 6,373 / 1,651 | 1,136 / 393 |

The first round alone:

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

## Where Loki is still ahead, and what's next

Items 1 to 3 below were measured in [quick runs](#the-server-round-measured-quick-runs) on 2026-11-18: on them Loki
is ahead on nothing. What's left to make faster is UniDash's own: metric queries asked for the first time, which read
deflate chunks at about a third of LZ4's speed now (a faster decoder, or *Fast chunks for* chosen per stream), charts
of values (`unwrap`) asked again, and the kept counts in clusters.

The eight changes the first round ranked are built (above). What the last run still shows:

1. **Queries asked again.** Loki answers a repeated metric query from its results cache in 1 to 10 ms; UniDash counted
   the newest part again each time (0.13 to 0.29 s on the server class). Built in the [third
   round](#third-round-queries-asked-again-and-clusters) for counts (0.8 ms in the Go benchmark), still to be measured
   in Docker. Charts of values (`unwrap`, like `quantile_over_time`) still count their newest part each time: keeping
   it would mean keeping its lines' values.
2. **Disk for the newest day.** LZ4 and the token filters made lines under a day old take 1.3 times Loki's space until
   they were rewritten as deflate. Since built, measured with Go benchmarks (the Docker run hasn't been repeated):
   *Fast chunks for* is a rule (an hour with the Small profile, two on a server, six on a cluster node; 0 writes
   deflate at once), and a token filter takes at most 1% of its lines' bytes instead of 2%. In 1 MB chunks of
   benchmark-like lines (`BenchmarkChunkDisk`) a line takes 90.0 bytes as LZ4 and 65.7 as deflate, plus 2.4 for its
   filter (4.9 at 2%). A day with two hours fast comes to about 70 bytes a line instead of 95, which puts the server
   class's 1,245 MB at about 925 (Loki 955) and the Pi-class's 467 at about 340 with an hour fast (Loki 354). A search
   for a random 32-digit id reads 0.96% of the chunks without it, instead of 0.015%. In `BenchmarkQueries` (6 hours,
   400 streams, 4 of the hours deflate now) the id search went from 7.6 to 11.6 ms, a regexp search from 45 to 54 ms,
   and counting every line by level from 58 to 77 ms: over a day, a rare id should stay near 0.2 s against Loki's 2 to
   5 s, and metric queries read most chunks at deflate's speed again. Denser filters wouldn't buy much: at 2.3 bits a
   key a Bloom filter is within about 1.5 times of the best any filter can do, and a long id is checked by about five
   keys at once.
3. **CPU per pushed line.** Loki took a line with about a third of UniDash's CPU. Since built: the token filter, half
   of a line's CPU, counts each key once (a small hash table instead of two passes over every word's key), reads ASCII
   tokens without making runes of them and finds each run's smallest n-gram without looking at all eight again; SQLite's
   checkpoint runs after a flush's commit, not inside it under the lock queries take (held 0.6 to 2.7 ms instead of 4
   to 5.6 per round of 256 chunks); a line's labels are compared by pointer first; the live feed's frames are made
   once, and only for the lines a feed keeps of a whole push, not of each 512 KB part of it; and the log's batches are
   reused. `BenchmarkPushCPU` (1 MiB Loki protobuf pushes through the handler until every line is in a chunk, counting
   the process's CPU time) went from 4,420 to 2,640 ns of CPU a line with *fast* and from 4,590 to 2,790 with *safe*,
   with 1.8 allocations a line instead of 2.5 (1.3 KB instead of 4); the handler alone (`BenchmarkPush`) from 1,220 to
   970 ns a line.
4. **Clusters.** Built in the third round for searches and counts: each instance does its part and sends back the
   result. Still merged line by line: charts of values (each instance could send its lines' values instead of the
   lines), and charts in shared storage, where the bucket may hold a line twice (the querier could drop the repeats
   per stream as it counts). Every copy of a stream still reads its lines to check it keeps the same as the one that
   counts it, so a chart costs CPU once per copy, as the merge did; and the newest part's counts aren't kept in a
   cluster yet.

## What this doesn't measure

- **Real hardware.** Everything ran in Docker Desktop's VM on one fast desktop: one x86 core is not a Raspberry Pi
  core, and the VM's virtual disk on NVMe is not an SD card, so the Pi-class shows what one core and 1 GB do, not a Pi.
  `fsync` in the VM may be cheaper than on real disks.
- **Long-running behaviour.** The day of data was pushed in about a minute, in hourly slices with chunks cut between
  them; live, chunks are cut by time (UniDash after its *Chunk age*, an hour on a server; Loki after 2 hours), which
  changes chunk sizes, disk and query cost. Retention, compaction (Loki's compactor never ran over the data), UniDash's
  rewriting of day-old chunks as deflate (so disk after both rounds is measured with every chunk still LZ4) and object
  storage weren't exercised.
- **Durability under failure.** No crashes or power cuts were tested here (the store's tests cut its log at every kind
  of record). In the first run *safe* answered a push before writing it; after the second round it answers once the
  push's lines are synced to its log. Loki answers after its WAL write, which it doesn't `fsync`.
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
100,000, *disk space* unlimited. *Durability* is *safe* (lines in a log on disk before a push of them is answered; in the first run, written to a table within a second) or *fast*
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
  The last run's steps went on to 500,000, 600,000 and 800,000 lines a second on the server class and
  130,000, 160,000 and 200,000 on the Pi-class, which *fast* had outgrown.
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
go run ./scripts/bench run                       # the quick run: UniDash, both classes, under 10 minutes
go run ./scripts/bench run -targets loki         # Loki the same way, to compare with (rerun when its image changes)
go run ./scripts/bench report                     # the tables, from ~/.cache/unidash-bench/quick.json
go run ./scripts/bench run -full                  # the long run the tables above came from: about 4 hours
go run ./scripts/bench report -full               # its tables, from ~/.cache/unidash-bench/results.json
```

**The quick run** is for checking a change: it measures `unidash-safe` and `unidash-fast` on both classes with a
third of the data (1 GB for the server class, 0.3 GB for the Pi class), cut in 6 parts instead of 26 (Loki splits
even a day-long query by the hour, and each hour reads every chunk that overlaps it, so chunks a whole day long would
make it read the day many times over). Loki checks for flushed chunks to free every 2 seconds instead of 30, so a
part's flush doesn't wait for its next check; it only changes when Loki frees memory. Instead of the ramp, ingest is one 20-second step with every sender pushing its next batch as soon as the
last is answered; the lines it took are counted over those 20 seconds plus the time the server then took to finish
writing them, so a server that only buffers doesn't look faster than it is, and a push still out 10 seconds after
the step counts as an error, so a server that stalls doesn't stretch it. `unidash-fast` only runs that step, since
the two differ only in how pushes are written. The empty server's idle use is measured before the step. Queries are
one of each kind over the whole day (`|= "error"`, regex, json, needle, count by level, topk rate), each after a
restart, 3 runs; live tails are one step of 10 clients for 15 seconds; idle use is measured over 10 seconds after 10
of quiet. Loki's disk leaves out its WAL, which by then holds only lines already in its chunks, instead of waiting
for a checkpoint to empty it. It doesn't wait for the host to be quiet: it says when the load was high, and the
results keep it. Its numbers are on less data than the long run's, so compare quick runs with quick runs.

`-targets` takes `unidash-safe`, `unidash-fast` and `loki`; `-classes` `server` and `pi`; `-phases` `ingest`,
`fill`, `query`, `tail`, `profile` and `idle` (query, tail and profile use the data fill left on the volume). `-gb`
changes the data's size, `-rates` the ingest steps (a ramp, as the long run does), `-step` their length, and
`-label` keeps a run's results apart from earlier ones. Containers are named `ubench-*` and the volume
`ubench-data`; the run removes and remakes them.

To profile UniDash yourself, start it with `-pprof 127.0.0.1:6060` (left out of `unidash serve -h`: it has no login,
so keep it on loopback) and take `go tool pprof http://127.0.0.1:6060/debug/pprof/profile?seconds=30`. The `profile`
phase does this under the heaviest queries and pushes, into `~/.cache/unidash-bench/profiles`.
