package unidash

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestClusterReadsLikeBefore holds reads done on each instance to merging every line on the querier, as before, over
// random lines and queries on 3 instances keeping each stream on 2: some lines kept by only one of a stream's
// holders, and some streams also held, for their older lines, by an instance not their owner (as after a move).
func TestClusterReadsLikeBefore(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	var tops, counts, merged atomic.Int64
	seen := func(r *http.Request) {
		switch r.URL.Path {
		case "/api/cluster/top":
			tops.Add(1)
		case "/api/cluster/count":
			counts.Add(1)
		case "/api/cluster/lines":
			merged.Add(1)
		}
	}
	a := logNode(t, "a", nodeOpts{seen: seen})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}, seen: seen})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}, seen: seen})
	nodes := []*node{a, b, c}
	clusterUp(t, nodes...)
	ls := a.s.hub.logs.Load()
	r := rand.New(rand.NewPCG(41, 42))
	now := time.Now().UnixNano()
	const span = 6 * int64(time.Hour)
	var texts []string
	n := int64(0)
	line := func(si int, ts int64) parsedLine {
		labels := map[string]string{"job": "j", "app": fmt.Sprint("a", si%4), "level": []string{"info", "warn", "error"}[si%3], "inst": fmt.Sprint(si)}
		n++ // no two lines share a time, so their order is set
		l := parsedLine{labels: labels, ts: ts/1e9*1e9 + n, line: randLine(r, labels["app"], labels["level"])}
		if r.IntN(6) == 0 {
			l.fields = fmt.Appendf(nil, `{"user":"u%d","dur":%d}`, r.IntN(5), r.IntN(100))
		}
		texts = append(texts, l.line)
		return l
	}
	for batch := range 4 {
		var lines []parsedLine
		for range 300 {
			lines = append(lines, line(r.IntN(12), now-span+r.Int64N(span)))
		}
		seq, err := ls.appendLines(1, "server/push", "push", lines, false)
		if err != nil {
			t.Fatal(err)
		}
		waitForT(t, "the lines to be saved", func() bool { c, _ := ls.saved(); return c >= seq })
		if batch < 3 {
			for _, m := range nodes {
				m.s.hub.logs.Load().flushDue(true)
			}
		}
	}
	for range 30 { // kept by one instance only: a write that missed the others, or older lines of a stream moved off it
		var lines []parsedLine
		si, ts := r.IntN(14), now-span+r.Int64N(span)
		for range 1 + r.IntN(5) {
			lines = append(lines, line(si, ts+r.Int64N(int64(time.Minute))))
		}
		nodes[r.IntN(3)].s.hub.logs.Load().appendLocal(1, "server/push", "push", lines, 0)
	}
	for _, m := range nodes {
		m.s.hub.logs.Load().sync()
	}
	queries, before := 0, merged.Load()
	for range 120 {
		text := randLogQL(r)
		e, err := parseLogQL(text)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		withValues(r, e, texts)
		from := now - span - int64(time.Hour)/2 + r.Int64N(span)
		to := from + r.Int64N(span)
		step := []int64{0, 15e9, 60e9, 420e9, 1800e9}[r.IntN(5)]
		limit, forward := []int{1, 3, 10, 100, 5000}[r.IntN(5)], r.IntN(2) == 0
		want := queryAnswer(ls, e, true, "", from, to, step, limit, forward)
		m := merged.Load()
		got := queryAnswer(ls, e, false, "", from, to, step, limit, forward)
		if before += merged.Load() - m; got != want {
			t.Fatalf("%s over [%d, %d) step %d limit %d forward %v:\n each  %.2000s\n merged %.2000s", e, from, to, step, limit, forward, got, want)
		}
		queries++
	}
	t.Logf("%d queries; %d parts of searches and %d of counts asked of other instances, %d merges of lines meanwhile", queries, tops.Load(), counts.Load(), before)
	if tops.Load() == 0 || counts.Load() == 0 {
		t.Error("no reads done on other instances")
	}
}

// TestCountHere: a source counts the streams it's asked to and sums the lines that pass of those it checks, each
// once, with checks every instance makes the same.
func TestCountHere(t *testing.T) {
	if got := lineCheck(&logEntry{ts: 1, line: "a line of text", fields: []byte(`{"k":1}`)}); got != 0x413346e1cfe6c3c8 {
		t.Errorf("lineCheck is %#x: it must be the same on every instance, run to run", got)
	}
	ls := testLogStore(t, func(*Rules) {})
	now := time.Now().UnixNano()
	var lines []parsedLine
	for i := range 90 {
		lines = append(lines, parsedLine{labels: map[string]string{"job": "j", "s": fmt.Sprint(i % 3)}, ts: now - int64(i)*int64(time.Second), line: fmt.Sprint("line ", i, map[bool]string{true: " x"}[i%2 == 0])})
	}
	ls.appendLocal(1, "server/push", "push", lines[:60], 0)
	ls.sync()
	ls.flushDue(true)
	ls.appendLocal(1, "server/push", "push", lines[60:], 0)
	ls.sync()
	streams := ls.localStreams(func(map[string]string) bool { return true })
	at := steps((now-int64(time.Hour))/60e9*60e9, now, 60e9)
	in := countRequest{Log: pipelineText([]lqStage{&lqLineFilter{Op: "|=", Values: []string{"x"}}}), Fn: "count_over_time", Range: int64(time.Minute),
		At: at, Count: []bool{true, false, true}, Check: []bool{true, true, false}}
	for _, s := range streams {
		in.IDs = append(in.IDs, s.id)
	}
	out, err := ls.countHere(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	for k, s := range streams {
		var want lineSums
		for i := range lines {
			e := logEntry{ts: lines[i].ts, line: lines[i].line}
			if in.Check[k] && lines[i].labels["s"] == s.labels["s"] && strings.Contains(e.line, "x") && e.ts > at[0]-in.Range && e.ts <= at[len(at)-1] {
				want.N++
				want.Sum += lineCheck(&e)
			}
		}
		if out.Sums[k] != want {
			t.Errorf("stream %s: sums %+v, want %+v", s.labels["s"], out.Sums[k], want)
		}
	}
	var counted, want int64
	for i := range lines {
		if s := lines[i].labels["s"]; s != streams[1].labels["s"] && strings.Contains(lines[i].line, "x") && lines[i].ts > at[0]-in.Range && lines[i].ts <= at[len(at)-1] {
			want++
		}
	}
	for _, cs := range out.Series {
		if cs.Labels["s"] == streams[1].labels["s"] {
			t.Errorf("counted a stream only summed: %v", cs.Labels)
		}
		for _, n := range cs.N {
			counted += n
		}
	}
	if counted != want || want < 10 {
		t.Errorf("counted %d lines, want the %d with x of two streams", counted, want)
	}
}

// TestClusterReadsOlderInstance: an instance that doesn't do its part of reads yet sends its lines, as before.
func TestClusterReadsOlderInstance(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	var lines atomic.Int64
	old := func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/cluster/lines" {
			lines.Add(1)
		}
		if r.URL.Path == "/api/cluster/top" || r.URL.Path == "/api/cluster/count" {
			http.NotFound(w, r)
			return true
		}
		return false
	}
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}, serve: old})
	clusterUp(t, a, b)
	now := time.Now().Unix()
	var msgs [][]byte
	for i := range 40 {
		msgs = append(msgs, journal(now-500+int64(i)*10, "6", fmt.Sprintf("u%d.service", i%5), fmt.Sprint("line ", i)))
	}
	sendLogs(t, a, "desk/logs", msgs...)
	ls := a.s.hub.logs.Load()
	for _, q := range []string{`{feed="desk/logs"} |= "line 1"`, `sum by (unit) (count_over_time({feed="desk/logs"}[1m]))`} {
		e, _ := parseLogQL(q)
		want := queryAnswer(ls, e, true, "", (now-600)*1e9, (now+10)*1e9, 30e9, 100, false)
		k := lines.Load()
		if got := queryAnswer(ls, e, false, "", (now-600)*1e9, (now+10)*1e9, 30e9, 100, false); got != want || lines.Load() == k {
			t.Errorf("%s (%d reads of b's lines):\n each  %.500s\n merged %.500s", q, lines.Load()-k, got, want)
		}
	}
}

// TestClusterReadsShared: with shared storage, searches done on each ingester and in the index answer as merging
// every line did, held, uploaded and in heads; counts merge, as a line may be stored twice there.
func TestClusterReadsShared(t *testing.T) {
	_, _, nodes, now := sharedTrio(t)
	settle(t, nodes...)
	var msgs [][]byte
	for i := range 20 {
		msgs = append(msgs, journal(now-50+int64(i), "6", fmt.Sprintf("u%d.service", i%3), fmt.Sprint("later ", i)))
	}
	sendLogs(t, nodes[1], "desk/logs", msgs...)
	ls := nodes[0].s.hub.logs.Load()
	from, to := (now-200)*1e9, (now+10)*1e9
	for _, q := range []string{`{feed="desk/logs"}`, `{feed="desk/logs"} |= "line 1"`, `{feed="desk/logs", unit="u1.service"} != "later"`,
		`sum by (unit) (count_over_time({feed="desk/logs"}[1m]))`, `rate({feed="desk/logs"} |= "later" [30s])`} {
		e, err := parseLogQL(q)
		if err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{3, 25, 1000} {
			for _, forward := range []bool{false, true} {
				want := queryAnswer(ls, e, true, "", from, to, 10e9, limit, forward)
				if got := queryAnswer(ls, e, false, "", from, to, 10e9, limit, forward); got != want || strings.Contains(got, "error") {
					t.Fatalf("%s limit %d forward %v:\n each  %.1000s\n merged %.1000s", q, limit, forward, got, want)
				}
			}
		}
	}
}

// clusterFill writes services × hosts × 4 levels streams of generated lines over hours ending at now through n (to
// their ingesters), perHour lines a stream an hour, and cuts every instance's heads into chunks each hour.
func clusterFill(tb testing.TB, n *node, all []*node, services, hosts, hours, perHour int, now int64) int {
	tb.Helper()
	rnd := rand.New(rand.NewPCG(5, 6))
	levels := []string{"info", "info", "info", "debug", "warn", "error"}
	start := now - int64(hours)*int64(time.Hour)
	total := 0
	for h := range hours {
		var lines []parsedLine
		for sv := range services {
			for host := range hosts {
				for _, level := range []string{"info", "debug", "warn", "error"} {
					k := perHour * (services - sv) / services
					if level != "info" {
						k /= 4
					}
					labels := map[string]string{"job": "bench", "service_name": fmt.Sprintf("svc%d", sv), "host": fmt.Sprintf("h%d", host), "level": level}
					for range max(k, 1) {
						ts := start + int64(h)*int64(time.Hour) + rnd.Int64N(int64(time.Hour))
						line := genLine(rnd, labels["service_name"], levels[rnd.IntN(len(levels))])
						if rnd.IntN(20000) == 0 {
							line += " needle " + genNeedle
						}
						lines = append(lines, parsedLine{labels: labels, ts: ts, line: line})
					}
				}
			}
		}
		total += len(lines)
		ls := n.s.hub.logs.Load()
		for len(lines) > 0 {
			k := min(len(lines), 20000)
			seq, err := ls.appendLines(1, "server/push", "push", lines[:k], false)
			if err != nil {
				tb.Fatal(err)
			}
			waitForT(tb, "the lines to be saved", func() bool {
				c, failed := ls.saved()
				return c >= seq && (failed == nil || !failed(seq))
			})
			lines = lines[k:]
		}
		for _, m := range all {
			m.s.hub.logs.Load().flushDue(true)
		}
	}
	return total
}

// BenchmarkClusterQueries runs searches and metric queries on a querier of 3 instances keeping each stream on 2,
// over 6 hours of 200 streams (about 70 MB of lines), split in hours, nothing cached.
func BenchmarkClusterQueries(b *testing.B) {
	fastGossip(b)
	a := logNode(b, "a", nodeOpts{})
	bn := logNode(b, "b", nodeOpts{peers: []string{a.host()}})
	cn := logNode(b, "c", nodeOpts{peers: []string{a.host()}})
	clusterUp(b, a, bn, cn)
	now := time.Now().Truncate(time.Hour).UnixNano()
	b.Logf("%d lines", clusterFill(b, a, []*node{a, bn, cn}, 25, 2, 6, 1000, now))
	ls := a.s.hub.logs.Load()
	for _, c := range []struct {
		name, q string
		step    int64
	}{
		{"needle", `{job="bench"} |= "` + genNeedle + `"`, 0},
		{"selector", `{job="bench"}`, 0},
		{"countByLevel", `sum by (level) (count_over_time({job="bench"}[1m]))`, 60e9},
		{"rateByService", `sum by (service_name) (rate({job="bench"} |= "error" [5m]))`, 60e9},
	} {
		e, err := parseLogQL(c.q)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, from: now - 6*int64(time.Hour), to: now, step: c.step, limit: 1000}
				res, err := rq.run(context.Background(), e)
				if err != nil {
					b.Fatal(err)
				}
				if len(res.Lines) == 0 && len(res.Series) == 0 || strings.Contains(c.name, "needle") && len(res.Lines) > 100 {
					b.Fatalf("%d lines, %d series", len(res.Lines), len(res.Series))
				}
			}
		})
	}
}
