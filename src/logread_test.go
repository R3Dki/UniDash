package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// testLogStore is a log store at a temporary path with the server profile's rules, changed by set.
func testLogStore(t *testing.T, set func(r *Rules)) *logStore {
	t.Helper()
	var rules atomic.Pointer[Rules]
	r := defaultRules
	r.LogDurability, r.MaxLogMemory, r.LogChunk = "fast", 2<<30, 64<<20
	set(&r)
	rules.Store(&r)
	ls, err := newLogStore(filepath.Join(t.TempDir(), "logs.sqlite"), &rules)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ls.close)
	return ls
}

// randLine is a line of one of the kinds queries look into: an access or application line with ids, JSON with a
// latency, logfmt, or random text with runes of other cases and invalid bytes.
func randLine(r *rand.Rand, app, level string) string {
	switch r.IntN(5) {
	case 0, 1:
		return genLine(r, app, level)
	case 2:
		return fmt.Sprintf(`{"level":%q,"msg":"%s %s","latency":"%d","id":"%s"}`, level, genWord(r), genWord(r), r.IntN(500), randHex(1+r.IntN(20)))
	case 3:
		return fmt.Sprintf(`level=%s dur=%dms msg="%s %s" user=u%d`, level, r.IntN(900), genWord(r), genWord(r), r.IntN(30))
	}
	return randText(r)
}

// randStore fills a log store with random lines of up to 25 streams over the 6 hours before now, in batches, each cut
// into chunks or (the last, sometimes) left in the heads: chunks cross query parts and, with late lines, overlap. Lines
// of different streams often share a time, on an hour (a part's edge) too; a stream's lines share one only within a
// batch, which puts them in one chunk or head, where their order is set (between a stream's chunks it isn't). Its rules
// split queries, run parts at once and cache results at random.
func randStore(t *testing.T, r *rand.Rand, now int64) (*logStore, []string) {
	ls := testLogStore(t, func(rl *Rules) {
		rl.QuerySplit, rl.QueryParallel = []int64{0, 600, 1800, 3600}[r.IntN(4)], 1+r.IntN(4)
		rl.QueryCache = []int64{0, 1 << 20}[r.IntN(2)]
	})
	streams := 1 + r.IntN(25)
	grid := []int64{1, 7, 60, 600}[r.IntN(4)] * 1e9
	span := 6 * int64(time.Hour)
	used := map[[2]int64]int{} // stream and time → the batch using it
	var texts []string
	batches := 1 + r.IntN(6)
	for b := range batches {
		var lines []parsedLine
		for range r.IntN(400) {
			si := r.IntN(streams)
			ts := now - span + r.Int64N(span/grid)*grid
			if r.IntN(15) == 0 {
				ts = now - span + r.Int64N(7)*int64(time.Hour)
			}
			if r.IntN(10) == 0 { // a nanosecond either side of a step
				ts += r.Int64N(3) - 1
			}
			if k := [2]int64{int64(si), ts}; used[k] != 0 && used[k] != b+1 {
				continue
			} else {
				used[k] = b + 1
			}
			labels := map[string]string{"job": "j", "app": fmt.Sprint("a", si%4), "level": []string{"info", "warn", "error"}[si%3], "inst": fmt.Sprint(si)}
			l := parsedLine{labels: labels, ts: ts, line: randLine(r, labels["app"], labels["level"])}
			if r.IntN(6) == 0 {
				l.fields = fmt.Appendf(nil, `{"user":"u%d","dur":%d}`, r.IntN(5), r.IntN(100))
			}
			texts = append(texts, l.line)
			lines = append(lines, l)
		}
		if _, err := ls.appendLocal(1, "server/push", "push", lines, 0); err != nil {
			t.Fatal(err)
		}
		ls.sync()
		if b < batches-1 || r.IntN(2) == 0 {
			ls.flushDue(true)
		}
	}
	return ls, texts
}

// randPiece is a piece of one of the lines, cut at any byte (so not always valid UTF-8), or a word.
func randPiece(r *rand.Rand, texts []string) string {
	if len(texts) == 0 || r.IntN(5) == 0 {
		return genWord(r)
	}
	s := texts[r.IntN(len(texts))]
	i := r.IntN(len(s) + 1)
	return s[i : i+r.IntN(min(len(s)-i, 40)+1)]
}

// randLogQL is a random query: a log query, or a range function of one, maybe aggregated. Its line filters' values
// are placeholders, "@0", "@1", …, that withValues fills.
func randLogQL(r *rand.Rand) string {
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	n := 0
	value := func() string { n++; return fmt.Sprintf(`"@%d"`, n-1) }
	log := pick(`{job="j"}`, `{job="j", level="error"}`, `{app=~"a[01]"}`, `{job="j", level!="info"}`, `{inst="3"}`)
	for range r.IntN(4) {
		switch r.IntN(6) {
		case 0, 1:
			log += " |= " + value()
		case 2:
			log += " != " + value()
		case 3:
			log += " |~ " + value()
		case 4:
			log += " |= " + value() + " or " + value()
		case 5:
			log += " !~ " + value()
		}
	}
	unwrap := r.IntN(4) == 0
	if unwrap {
		log += pick(" | json | unwrap latency", " | unwrap dur", " | logfmt | unwrap duration(dur)")
	} else {
		log += pick("", "", "", " | json", " | logfmt", ` | line_format "{{.level}}: {{__line__}}"`, ` | level="error"`, ` | json |= `+value())
	}
	if !unwrap && r.IntN(3) == 0 {
		return log
	}
	rng := pick("30s", "1m", "5m", "17m", "1h", "2h")
	offset := pick("", "", " offset 30m", " offset 1h")
	var fn string
	if unwrap {
		fn = pick("sum_over_time(", "avg_over_time(", "max_over_time(", "quantile_over_time(0.5, ", "first_over_time(", "last_over_time(", "stddev_over_time(", "rate(")
	} else {
		fn = pick("count_over_time(", "rate(", "bytes_over_time(", "bytes_rate(", "present_over_time(", "absent_over_time(")
	}
	q := fn + log + " [" + rng + "]" + offset + ")"
	return pick(q, q, "sum by (level) ("+q+")", "sum("+q+")", "max by (app) ("+q+")", "topk(2, sum by (app) ("+q+"))", q+" / 2")
}

// withValues fills a query's placeholders with values made from pieces of lines: literals for |= and !=, regexps
// matching them for |~ and !~.
func withValues(r *rand.Rand, e lqExpr, texts []string) {
	fill := func(le *lqLogExpr) {
		for _, st := range le.Pipeline {
			f, ok := st.(*lqLineFilter)
			if !ok {
				continue
			}
			for i := range f.Values {
				piece := randPiece(r, texts)
				if f.Op[1] != '~' {
					f.Values[i] = piece
					continue
				}
				for !utf8.ValidString(piece) {
					piece = randPiece(r, texts)
				}
				pat := regexp.QuoteMeta(piece)
				switch rs := []rune(piece); r.IntN(4) {
				case 1:
					pat = "(?i)" + regexp.QuoteMeta(swapCase(r, piece))
				case 2:
					if len(rs) > 2 {
						k := 1 + r.IntN(len(rs)-2)
						pat = regexp.QuoteMeta(string(rs[:k])) + ".*" + regexp.QuoteMeta(string(rs[k+1:]))
					}
				case 3:
					pat = "nothing here|" + pat
				}
				f.Values[i], f.Res[i] = pat, regexp.MustCompile(pat)
			}
		}
	}
	walkExpr(e, func(x lqExpr) {
		switch x := x.(type) {
		case *lqLogExpr:
			fill(x)
		case *lqRangeAgg:
			fill(x.Log)
		}
	})
}

// queryAnswer is a query's JSON as the API would give it, without stats, or its error.
func queryAnswer(ls *logStore, e lqExpr, ref bool, who string, from, to, step int64, limit int, forward bool) string {
	ls.refReads = ref
	defer func() { ls.refReads = false }()
	rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, who: who, from: from, to: to, step: step, limit: limit, forward: forward}
	res, err := rq.run(context.Background(), e)
	if err != nil {
		return "error: " + err.Error()
	}
	res.Stats = queryStats{}
	b, err := json.Marshal(res)
	if err != nil {
		return "error: " + err.Error()
	}
	return string(b)
}

// TestQueryReadsLikeBefore holds the new ways of reading (each chunk once, several at once, the best lines in a heap,
// counts by bin, token filters) to the old (a time-ordered merge a part, a sample a line, every chunk) over random
// stores and queries: the same answers, to the byte.
func TestQueryReadsLikeBefore(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(11, 12))
	now := time.Now().Truncate(time.Hour).Add(-2 * time.Hour).UnixNano()
	queries, lines, series := 0, 0, 0
	for store := range 30 {
		ls, texts := randStore(t, r, now)
		for range 40 {
			text := randLogQL(r)
			e, err := parseLogQL(text)
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			withValues(r, e, texts)
			from := now - 6*int64(time.Hour) - int64(time.Hour)/2 + r.Int64N(5*int64(time.Hour))
			if r.IntN(3) == 0 {
				from = from / int64(time.Hour) * int64(time.Hour)
			}
			to := from + r.Int64N(7*int64(time.Hour))
			step := []int64{0, 15e9, 60e9, 420e9, 1800e9, 3600e9}[r.IntN(6)]
			limit, forward := []int{1, 3, 10, 100, 5000}[r.IntN(5)], r.IntN(2) == 0
			got := queryAnswer(ls, e, false, "new", from, to, step, limit, forward)
			want := queryAnswer(ls, e, true, "ref", from, to, step, limit, forward)
			again := queryAnswer(ls, e, false, "new", from, to, step, limit, forward) // from the results cache, if on
			if got != want || again != want {
				t.Fatalf("store %d (rules %+v), %s over [%d, %d) step %d limit %d forward %v:\n new  %.2000s\n old  %.2000s\n again %.300s",
					store, *ls.rules.Load(), e, from, to, step, limit, forward, got, want, again)
			}
			queries++
			lines += strings.Count(got, `"line":`)
			series += strings.Count(got, `"points":`)
		}
	}
	t.Logf("%d queries, %d lines and %d series in their answers", queries, lines, series)
}

// queryStatsOf runs a query and returns its answer and how much it read.
func queryStatsOf(t *testing.T, ls *logStore, q string, ref bool, from, to, step int64, limit int) (string, queryStats) {
	t.Helper()
	e, err := parseLogQL(q)
	if err != nil {
		t.Fatal(err)
	}
	ls.refReads = ref
	defer func() { ls.refReads = false }()
	rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, from: from, to: to, step: step, limit: limit}
	res, err := rq.run(context.Background(), e)
	if err != nil {
		return "error: " + err.Error(), queryStats{}
	}
	st := res.Stats
	res.Stats = queryStats{}
	b, _ := json.Marshal(res)
	return string(b), st
}

// TestQueryReadsOnce: a split metric query reads each line once, though its parts' windows reach into the part before
// and chunks cross parts; a search skips the chunks without what it looks for; a log query stops reading early.
func TestQueryReadsOnce(t *testing.T) {
	ls := testLogStore(t, func(r *Rules) { r.QuerySplit, r.QueryParallel, r.QueryCache = 3600, 3, 0 })
	now := time.Now().Truncate(time.Hour).Add(-time.Hour).UnixNano()
	start := now - 6*int64(time.Hour)
	var times []int64
	for m := range 6 * 60 {
		var lines []parsedLine
		for s := range 4 {
			ts := start + int64(m)*int64(time.Minute) + int64(s)
			line := fmt.Sprintf("minute %d of stream %d", m, s)
			if m == 100 && s == 2 {
				line += " needle " + genNeedle
			}
			lines = append(lines, parsedLine{labels: map[string]string{"job": "j", "s": fmt.Sprint(s)}, ts: ts, line: line})
			times = append(times, ts)
		}
		ls.appendLocal(1, "server/push", "push", lines, 0)
		if m%90 == 89 { // chunks of an hour and a half
			ls.sync()
			ls.flushDue(true)
		}
	}
	ls.sync()
	in := func(from, to int64) (n int) {
		for _, ts := range times {
			if ts >= from && ts < to {
				n++
			}
		}
		return n
	}

	q, step := `count_over_time({job="j"}[1h])`, int64(15*time.Minute)
	got, st := queryStatsOf(t, ls, q, false, start+int64(time.Hour), now, step, 0)
	want, old := queryStatsOf(t, ls, q, true, start+int64(time.Hour), now, step, 0)
	if got != want || len(got) < 100 {
		t.Fatalf("%s: %.300s, want %.300s", q, got, want)
	}
	at := steps(start+int64(time.Hour), now, step)
	if read := in(at[0]-int64(time.Hour)+1, at[len(at)-1]+1); st.Lines != read || old.Lines <= read {
		t.Errorf("%s read %d lines (before: %d), want each of the %d once", q, st.Lines, old.Lines, read)
	}

	q = `{job="j"} |= "` + genNeedle + `"`
	got, st = queryStatsOf(t, ls, q, false, start, now, 0, 100)
	if want, _ := queryStatsOf(t, ls, q, true, start, now, 0, 100); got != want || !strings.Contains(got, "needle") {
		t.Fatalf("%s: %.300s, want %.300s", q, got, want)
	}
	if st.Lines != 90 { // the needle's chunk; the heads are empty
		t.Errorf("%s read %d lines, want the 90 of its chunk", q, st.Lines)
	}

	got, st = queryStatsOf(t, ls, `{job="j"}`, false, start, now, 0, 5)
	if want, _ := queryStatsOf(t, ls, `{job="j"}`, true, start, now, 0, 5); got != want {
		t.Fatalf("newest 5: %.300s, want %.300s", got, want)
	}
	if st.Lines > 4*5 {
		t.Errorf("the newest 5 lines read %d, want at most 5 of each stream's newest chunk", st.Lines)
	}
}

// TestQueryManySeriesSameError: the series limit refuses split queries as it did, with the same message.
func TestQueryManySeriesSameError(t *testing.T) {
	t.Parallel()
	ls := testLogStore(t, func(r *Rules) { r.QuerySplit, r.QueryParallel, r.QueryCache = 3600, 3, 0 })
	now := time.Now().Truncate(time.Hour).Add(-time.Hour).UnixNano()
	var lines []parsedLine
	for s := range maxQuerySeries + 100 {
		for h := range 3 {
			lines = append(lines, parsedLine{labels: map[string]string{"job": "j", "s": fmt.Sprint(s)}, ts: now - int64(h)*int64(time.Hour) - 1, line: "x"})
		}
	}
	ls.appendLocal(1, "server/push", "push", lines, 0)
	ls.sync()
	ls.flushDue(true)
	from := now - 3*int64(time.Hour)
	for _, q := range []string{`count_over_time({job="j"}[1h])`, `max(count_over_time({job="j"}[1h]))`} {
		got, _ := queryStatsOf(t, ls, q, false, from, now, int64(time.Hour), 0)
		want, _ := queryStatsOf(t, ls, q, true, from, now, int64(time.Hour), 0)
		if got != want || !strings.Contains(got, fmt.Sprintf("gives %d series", maxQuerySeries+100)) {
			t.Errorf("%s: %.200s, want %.200s", q, got, want)
		}
	}
	q := `sum(count_over_time({job="j"}[1h]))`
	got, _ := queryStatsOf(t, ls, q, false, from, now, int64(time.Hour), 0)
	if want, _ := queryStatsOf(t, ls, q, true, from, now, int64(time.Hour), 0); got != want || strings.Contains(got, "error") {
		t.Errorf("%s: %.200s, want %.200s", q, got, want)
	}
}
