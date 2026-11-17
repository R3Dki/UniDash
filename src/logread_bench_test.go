package unidash

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// genWords are the words generated lines are made of, the first ones far more often (genWord).
var genWords = strings.Fields(`the a request user order cart payment search inventory shipping started finished failed
	timeout retry connection database cache query handler upstream served accepted rejected token session login logout
	queue worker job batch item price stock warehouse carrier label invoice refund email notify webhook scheduler`)

func genWord(r *rand.Rand) string { return genWords[min(len(genWords)-1, int(r.ExpFloat64()*8))] }

// genLine is a line like scripts/bench's: an access line, a JSON line or a plain one, with random ids.
func genLine(r *rand.Rand, service, level string) string {
	id := fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64())
	switch r.IntN(3) {
	case 0:
		status := []int{200, 200, 200, 201, 304, 404, 500}[r.IntN(7)]
		return fmt.Sprintf(`10.%d.%d.%d - - "GET /api/%s/%s/%d HTTP/1.1" %d %d %dms request_id=%s`,
			r.IntN(256), r.IntN(256), r.IntN(256), service, genWord(r), r.IntN(100000), status, r.IntN(50000), r.IntN(900), id)
	case 1:
		return fmt.Sprintf(`{"level":%q,"service":%q,"msg":"%s %s %s","status":%d,"user_id":%d,"trace_id":"%s","duration_ms":%d}`,
			level, service, genWord(r), genWord(r), genWord(r), []int{200, 200, 201, 500}[r.IntN(4)], r.IntN(1e6), id, r.IntN(2000))
	}
	return fmt.Sprintf("%s %s %s %s %s for user %d in %dms (request %s)", level, genWord(r), genWord(r), genWord(r), genWord(r), r.IntN(1e6), r.IntN(900), id)
}

const genNeedle = "c0ffee00deadbeef51d3c0ffee00feed"

// genStore fills a log store at dir with services × hosts × 4 levels streams of generated lines over hours ending
// at now (unix ns), perHour lines a stream an hour, each hour cut into chunks, the last hour left in the heads with
// keepHead. A few lines carry genNeedle.
func genStore(tb testing.TB, dir string, services, hosts, hours, perHour int, now int64, keepHead bool) *logStore {
	tb.Helper()
	var rules atomic.Pointer[Rules]
	r := defaultRules
	r.LogDurability, r.MaxLogMemory, r.LogChunk, r.QueryCache = "fast", 2<<30, 64<<20, 0
	rules.Store(&r)
	ls, err := newLogStore(filepath.Join(dir, "logs.sqlite"), &rules)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(ls.close)
	rnd := rand.New(rand.NewPCG(1, 2))
	levels := []string{"info", "info", "info", "debug", "warn", "error"}
	start := now - int64(hours)*int64(time.Hour)
	needles := 0
	for h := range hours {
		var lines []parsedLine
		for sv := range services {
			for host := range hosts {
				for _, level := range []string{"info", "debug", "warn", "error"} {
					n := perHour * (services - sv) / services // busier services first
					if level != "info" {
						n /= 4
					}
					labels := map[string]string{"job": "bench", "service_name": fmt.Sprintf("svc%d", sv), "host": fmt.Sprintf("h%d", host), "level": level}
					for range max(n, 1) {
						ts := start + int64(h)*int64(time.Hour) + int64(rnd.Int64N(int64(time.Hour)))
						line := genLine(rnd, labels["service_name"], levels[rnd.IntN(len(levels))])
						if needles < 10 && rnd.IntN(services*hosts*perHour/2) == 0 {
							line += " needle " + genNeedle
							needles++
						}
						lines = append(lines, parsedLine{labels: labels, ts: ts, line: line})
					}
				}
			}
		}
		if _, err := ls.appendLocal(1, "server/push", "push", lines, 0); err != nil {
			tb.Fatal(err)
		}
		ls.sync()
		if h < hours-1 || !keepHead {
			ls.flushDue(true)
		}
	}
	return ls
}

// peakHeap runs f and returns the most heap its objects took while it ran (garbage not yet collected too), above what
// they took before, sampled every millisecond.
func peakHeap(f func()) uint64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	base, peak := sample[0].Value.Uint64(), uint64(0)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				metrics.Read(sample)
				peak = max(peak, sample[0].Value.Uint64())
			}
		}
	})
	f()
	close(done)
	wg.Wait()
	return max(peak, base) - base
}

// BenchmarkChunkFilter makes a 1 MB chunk's token filter, against compressing it.
func BenchmarkChunkFilter(b *testing.B) {
	r := rand.New(rand.NewPCG(3, 4))
	var es []logEntry
	for size := 0; size < 1<<20; size += len(es[len(es)-1].line) {
		es = append(es, logEntry{line: genLine(r, "svc3", "info")})
	}
	b.Run("filter", func(b *testing.B) {
		b.SetBytes(1 << 20)
		for range b.N {
			tokenFilter(es)
		}
	})
	b.Run("deflate", func(b *testing.B) {
		b.SetBytes(1 << 20)
		for range b.N {
			encodeChunkDeflate(es)
		}
	})
}

// BenchmarkQueries runs searches and a metric query over genStore's 6 hours of 400 streams (about 100 MB of lines),
// split in hours, 8 parts at once (the server profile's), nothing cached.
func BenchmarkQueries(b *testing.B) {
	now := time.Now().Truncate(time.Hour).UnixNano()
	ls := genStore(b, b.TempDir(), 50, 2, 6, 1000, now, false)
	var chunks, lines, bytes, disk int64
	ls.sql.QueryRow("SELECT count(*), sum(lines), sum(bytes), sum(length(data) + length(filter)) FROM chunks").Scan(&chunks, &lines, &bytes, &disk)
	b.Logf("%d chunks, %d lines, %d MB, %.1f bytes a line on disk", chunks, lines, bytes>>20, float64(disk)/float64(lines))
	for _, c := range []struct {
		name, q string
		step    int64
	}{
		{"needle", `{job="bench"} |= "` + genNeedle + `"`, 0},
		{"needleRegexpI", `{job="bench"} |~ "(?i)` + strings.ToUpper(genNeedle) + `"`, 0},
		{"regex", `{job="bench"} |~ "time(out)? .*(retry|failed)"`, 0},
		{"selector", `{job="bench"}`, 0},
		{"countByLevel", `sum by (level) (count_over_time({job="bench"}[1m]))`, 60e9},
		{"rateByService", `sum by (service_name) (rate({job="bench"} |= "error" [5m]))`, 60e9},
	} {
		e, err := parseLogQL(c.q)
		if err != nil {
			b.Fatal(err)
		}
		run := func(b *testing.B) {
			rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, from: now - 6*int64(time.Hour), to: now, step: c.step, limit: 1000}
			res, err := rq.run(context.Background(), e)
			if err != nil {
				b.Fatal(err)
			}
			if len(res.Lines) == 0 && len(res.Series) == 0 {
				b.Fatal("nothing found")
			}
		}
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				run(b)
			}
			b.StopTimer()
			b.ReportMetric(float64(peakHeap(func() { run(b) }))/1e6, "peak-MB")
		})
	}
}
