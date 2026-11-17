package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// recentAnswer is a query's JSON as the API would give it, without stats, and its stats; ref counts the old way (a
// time-ordered merge, a sample a line), and who "" caches nothing.
func recentAnswer(ls *logStore, e lqExpr, ref bool, who string, see func(*logStream) bool, from, to, step int64) (string, queryStats) {
	ls.refReads = ref
	defer func() { ls.refReads = false }()
	rq := &runQuery{ls: ls, see: see, who: who, from: from, to: to, step: step}
	res, err := rq.run(context.Background(), e)
	if err != nil {
		return "error: " + err.Error(), queryStats{}
	}
	st := res.Stats
	res.Stats = queryStats{}
	b, err := json.Marshal(res)
	if err != nil {
		return "error: " + err.Error(), st
	}
	return string(b), st
}

func everyStream(*logStream) bool { return true }

// recentLogQL is a random counting range function (the ones whose newest part is kept), maybe aggregated. Its line
// filters' values are for withValues to fill.
func recentLogQL(r *rand.Rand) string {
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	log := pick(`{job="j"}`, `{job="j", level="error"}`, `{app=~"a[01]"}`, `{feed="desk/logs"}`, `{job="j", level!="info"}`)
	for range r.IntN(3) {
		log += pick(` |= "x"`, ` != "x"`, ` |~ "x"`, ` |= "x" or "x"`)
	}
	log += pick("", "", " | json", " | logfmt", ` | line_format "{{.level}}: {{__line__}}"`, ` | level="error"`, ` | json |= "x"`)
	fn := pick("count_over_time", "rate", "bytes_over_time", "bytes_rate", "present_over_time", "absent_over_time")
	q := fn + "(" + log + " [" + pick("30s", "1m", "5m", "17m", "1h") + "]" + pick("", "", " offset 5m", " offset 1h") + ")"
	return pick(q, q, "sum by (level) ("+q+")", "sum("+q+")", "max by (app) ("+q+")", "topk(2, sum by (app) ("+q+"))", q+" / 2")
}

// TestRecentCounts holds the newest parts' kept counts to counting anew the old way, over random stores, queries and
// changes between asking: lines new, late, out of order, dated ahead and in new streams, heads becoming chunks,
// deletes, retention by feed and by label, and the chart moving on.
func TestRecentCounts(t *testing.T) {
	r := rand.New(rand.NewPCG(31, 32))
	const hour = int64(time.Hour)
	hits, misses, compared := 0, 0, 0
	for store := range 16 {
		ls := testLogStore(t, func(rl *Rules) {
			rl.QuerySplit, rl.QueryParallel = []int64{0, 600, 1800, 3600}[r.IntN(4)], 1+r.IntN(4)
			rl.QueryCache, rl.QueryRecent = 1<<20, []int64{4 << 20, 4 << 20, 8 << 10}[r.IntN(3)]
		})
		now := time.Now().UnixNano()
		var texts []string
		streams := 2 + r.IntN(10)
		add := func(k int, lo, hi int64, extra int) { // k lines dated in [lo, hi), some in up to extra new streams
			var push, desk []parsedLine
			for range k {
				si := r.IntN(streams + extra)
				labels := map[string]string{"job": "j", "app": fmt.Sprint("a", si%4), "level": []string{"info", "warn", "error"}[si%3], "inst": fmt.Sprint(si)}
				l := parsedLine{labels: labels, ts: lo + r.Int64N(hi-lo), line: randLine(r, labels["app"], labels["level"])}
				if r.IntN(6) == 0 {
					l.fields = fmt.Appendf(nil, `{"user":"u%d","dur":%d}`, r.IntN(5), r.IntN(100))
				}
				texts = append(texts, l.line)
				if si%5 == 4 {
					desk = append(desk, l)
				} else {
					push = append(push, l)
				}
			}
			ls.appendLocal(1, "server/push", "push", push, 0)
			ls.appendLocal(1, "desk/logs", "logs", desk, 0)
			ls.sync()
			streams += extra
		}
		flushSome := func(all bool) {
			var pick []*logStream
			for _, s := range ls.localStreams(func(map[string]string) bool { return true }) {
				if all || r.IntN(2) == 0 {
					pick = append(pick, s)
				}
			}
			ls.fmu.Lock()
			ls.writeStreams()
			ls.flushStreams(pick)
			ls.fmu.Unlock()
		}
		for range 1 + r.IntN(4) { // the past 3 hours, in chunks that overlap
			add(r.IntN(300), now-3*hour, now, 0)
			flushSome(r.IntN(3) == 0)
		}
		type chart struct {
			e              lqExpr
			from, to, step int64
		}
		var charts []*chart
		for range 3 {
			e, err := parseLogQL(recentLogQL(r))
			if err != nil {
				t.Fatal(err)
			}
			withValues(r, e, texts)
			step := []int64{15e9, 60e9, 300e9}[r.IntN(3)]
			from := (now - []int64{hour / 3, hour, 3 * hour}[r.IntN(3)]) / step * step
			charts = append(charts, &chart{e, from, now + r.Int64N(2*step), step})
		}
		for round := range 14 {
			for range 1 + r.IntN(2) {
				switch r.IntN(9) {
				case 0, 1: // new lines
					add(1+r.IntN(80), time.Now().UnixNano()-int64(time.Minute), time.Now().UnixNano(), r.IntN(2))
				case 2: // late and out of order
					add(1+r.IntN(80), now-3*hour, now, r.IntN(2))
				case 3: // dated ahead, past where any is dated
					add(1+r.IntN(5), now, now+3*int64(futureLog), 0)
				case 4, 5:
					flushSome(r.IntN(4) == 0)
				case 6:
					from := now - r.Int64N(3*hour)
					to := from + r.Int64N(hour)
					pick := ls.localStreams(func(l map[string]string) bool { return l["inst"] != fmt.Sprint(r.IntN(streams)) })
					ls.deleteLines(context.Background(), pick, from, to, func(line string) bool { return strings.Contains(line, "e") })
					ls.cacheDeleted(from, to)
				case 7: // retention by feed and by label, as historyLoop runs it
					sec := time.Now().Unix()
					keep := func(_ int, feed, _, _ string) int64 {
						if feed == "desk/logs" {
							return 2*3600 - r.Int64N(3600)
						}
						return 0
					}
					byLabels := func(_ int, l map[string]string) (int64, bool) { return 5400, l["level"] == "error" }
					shortest, err := retainLogs(ls, sec, keep, byLabels)
					if err != nil {
						t.Fatal(err)
					}
					ls.retain(sec, func(string, string) int64 { return 0 })
					ls.refreshTimes()
					ls.cacheRetained(sec, func(feed, _ string) int64 { return shortest[feed] })
				case 8: // nothing new
				}
			}
			for _, c := range charts {
				move := int64(r.IntN(3)) * c.step
				c.from, c.to = c.from+move, c.to+move
				got, st := recentAnswer(ls, c.e, false, "u", everyStream, c.from, c.to, c.step)
				want, _ := recentAnswer(ls, c.e, true, "", everyStream, c.from, c.to, c.step)
				if got != want {
					t.Fatalf("store %d round %d (rules %+v), %s over [%d, %d) step %d:\n kept  %.2000s\n anew  %.2000s",
						store, round, *ls.rules.Load(), c.e, c.from, c.to, c.step, got, want)
				}
				hits += st.RecentHits
				misses += st.RecentMisses
				compared++
			}
		}
	}
	t.Logf("%d answers compared: %d from kept counts, %d counted anew", compared, hits, misses)
	if hits < compared/3 || misses == 0 {
		t.Errorf("%d answers from kept counts and %d counted anew, of %d", hits, misses, compared)
	}
}

// TestRecentCountsChunkIDAgain: a newest chunk deleted without a mark, its id given to the next chunk, doesn't leave
// the kept counts wrong.
func TestRecentCountsChunkIDAgain(t *testing.T) {
	ls := testLogStore(t, func(r *Rules) { r.QuerySplit, r.QueryCache, r.QueryRecent = 0, 1<<20, 1<<20 })
	now := time.Now().UnixNano()
	add := func(n int, inst string) {
		var lines []parsedLine
		for i := range n {
			lines = append(lines, parsedLine{labels: map[string]string{"job": "j", "inst": inst}, ts: now - int64(i+1)*int64(time.Minute), line: fmt.Sprint("line ", i, " of ", inst)})
		}
		ls.appendLocal(1, "server/push", "push", lines, 0)
		ls.sync()
		ls.flushDue(true)
	}
	add(30, "a")
	add(20, "b")
	e, _ := parseLogQL(`sum by (inst) (count_over_time({job="j"}[5m]))`)
	step := int64(time.Minute)
	from := (now - int64(time.Hour)) / step * step
	ask := func(what string, wantHit bool) {
		t.Helper()
		got, st := recentAnswer(ls, e, false, "u", everyStream, from, now, step)
		want, _ := recentAnswer(ls, e, true, "", everyStream, from, now, step)
		if got != want || (st.RecentHits == 1) != wantHit || st.RecentHits+st.RecentMisses != 1 {
			t.Fatalf("%s: %+v\n kept %s\n anew %s", what, st, got, want)
		}
	}
	ask("first", false)
	ask("again", true)
	var id int64
	ls.sql.QueryRow("SELECT max(id) FROM chunks").Scan(&id)
	ls.sql.Exec("DELETE FROM chunks WHERE id = ?", id)
	add(10, "c")
	var again int64
	if ls.sql.QueryRow("SELECT max(id) FROM chunks").Scan(&again); again != id {
		t.Fatalf("the new chunk is %d, not %d again", again, id)
	}
	ask("its id given again", false)
	ask("then", true)
	ls.sql.Exec("DELETE FROM chunks WHERE id = (SELECT min(id) FROM chunks)")
	ask("an older one deleted", false)
}

// TestRecentCountsAhead: a line dated past the kept bins, there before the chart moves on to its time, is counted in
// its window.
func TestRecentCountsAhead(t *testing.T) {
	ls := testLogStore(t, func(r *Rules) { r.QuerySplit, r.QueryCache, r.QueryRecent = 0, 1<<20, 1<<20 })
	now := time.Now().UnixNano()
	ls.appendLocal(1, "server/push", "push", []parsedLine{
		{labels: map[string]string{"job": "j"}, ts: now - int64(time.Minute), line: "now"},
		{labels: map[string]string{"job": "j"}, ts: now + 3*int64(futureLog), line: "ahead"},
	}, 0)
	ls.sync()
	e, _ := parseLogQL(`count_over_time({job="j"}[1m])`)
	step := int64(time.Minute)
	from := (now - int64(time.Hour)) / step * step
	for i, to := range []int64{now, now + 4*int64(futureLog)} {
		got, st := recentAnswer(ls, e, false, "u", everyStream, from, to, step)
		want, _ := recentAnswer(ls, e, true, "", everyStream, from, to, step)
		if got != want || st.RecentMisses != 1 || i == 1 && !strings.Contains(want, fmt.Sprint(now/step*step+3*int64(futureLog)/step*step+step)) {
			t.Fatalf("up to %d: %+v\n kept %s\n anew %s", to, st, got, want)
		}
	}
}

// TestRecentCountsOrgs: organizations' counts are kept apart, each its own streams'.
func TestRecentCountsOrgs(t *testing.T) {
	ls := testLogStore(t, func(r *Rules) { r.QuerySplit, r.QueryCache, r.QueryRecent = 0, 1<<20, 1<<20 })
	now := time.Now().UnixNano()
	add := func(org, n int) {
		var lines []parsedLine
		for i := range n {
			lines = append(lines, parsedLine{labels: map[string]string{"job": "j"}, ts: now - int64(i)*int64(time.Second) - int64(org), line: fmt.Sprint("line ", i)})
		}
		ls.appendLocal(org, "server/push", "push", lines, 0)
		ls.sync()
	}
	e, _ := parseLogQL(`sum(count_over_time({job="j"}[10m]))`)
	step := int64(time.Minute)
	from := (now - int64(time.Hour)) / step * step
	for round := range 4 {
		add(1, 10+round)
		add(2, 100+round)
		answers := map[string]bool{}
		for _, org := range []int{1, 2, 1} {
			see := func(s *logStream) bool { return s.org == org }
			got, _ := recentAnswer(ls, e, false, fmt.Sprintf("org %d all", org), see, from, now, step)
			want, _ := recentAnswer(ls, e, true, "", see, from, now, step)
			if got != want {
				t.Fatalf("round %d, organization %d:\n kept %s\n anew %s", round, org, got, want)
			}
			answers[got] = true
		}
		if len(answers) != 2 {
			t.Fatalf("round %d: the organizations' answers are %v", round, answers)
		}
		if round == 1 {
			ls.flushDue(true)
		}
	}
}

// TestRecentCacheLimit: the kept counts stay within their bytes, the least recently used going first, and an entry over
// a quarter of them isn't kept.
func TestRecentCacheLimit(t *testing.T) {
	var c recentCache
	es := make([]*recentEntry, 5)
	for i := range es {
		es[i] = c.entry(fmt.Sprint(i))
		c.done(es[i], 300, 1200)
	}
	if c.used != 1200 || c.ll.Len() != 4 || c.items["0"] != nil {
		t.Fatalf("used %d by %d entries, the first kept: %v", c.used, c.ll.Len(), c.items["0"] != nil)
	}
	c.entry("1") // now the most recently used
	c.done(c.entry("5"), 300, 1200)
	if c.items["1"] == nil || c.items["2"] != nil {
		t.Errorf("the least recently used didn't go first")
	}
	c.done(c.entry("big"), 301, 1200)
	if c.items["big"] != nil || c.used != 1200 {
		t.Errorf("an entry over a quarter was kept: used %d", c.used)
	}
	c.forget(es[3])
	if c.used != 900 || c.entry("3") == es[3] {
		t.Errorf("forgotten: used %d", c.used)
	}
}

// BenchmarkRepeatedQuery asks sum by (level) (count_over_time({job="bench"}[1m])) over the last 24 hours again and
// again, as a dashboard does, on 400 streams (about 270 MB of lines), the last hour in the heads. The first run fills
// the results cache with the hours wholly past; newLines adds 100 lines before each run.
func BenchmarkRepeatedQuery(b *testing.B) {
	now := time.Now().UnixNano()
	ls := genStore(b, b.TempDir(), 50, 2, 24, 500, now, true)
	r := *ls.rules.Load()
	r.QueryCache = 256 << 20
	ls.rules.Store(&r)
	e, err := parseLogQL(`sum by (level) (count_over_time({job="bench"}[1m]))`)
	if err != nil {
		b.Fatal(err)
	}
	step := int64(time.Minute)
	from := (now - 24*int64(time.Hour)) / step * step
	run := func(b *testing.B) queryStats {
		rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, who: "bench", from: from, to: time.Now().UnixNano(), step: step}
		res, err := rq.run(context.Background(), e)
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Series) != 4 {
			b.Fatalf("%d series", len(res.Series))
		}
		return res.Stats
	}
	b.Logf("first run: %+v", run(b))
	b.Run("again", func(b *testing.B) {
		for range b.N {
			run(b)
		}
	})
	rnd := rand.New(rand.NewPCG(7, 8))
	b.Run("newLines", func(b *testing.B) {
		for range b.N {
			b.StopTimer()
			var lines []parsedLine
			for range 100 {
				sv, level := rnd.IntN(50), []string{"info", "debug", "warn", "error"}[rnd.IntN(4)]
				labels := map[string]string{"job": "bench", "service_name": fmt.Sprintf("svc%d", sv), "host": fmt.Sprintf("h%d", rnd.IntN(2)), "level": level}
				lines = append(lines, parsedLine{labels: labels, ts: time.Now().UnixNano(), line: genLine(rnd, labels["service_name"], level)})
			}
			ls.appendLocal(1, "server/push", "push", lines, 0)
			b.StartTimer()
			run(b)
		}
	})
}
