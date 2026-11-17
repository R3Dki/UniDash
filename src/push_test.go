package unidash

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// pushEntriesT makes n entries as decoders might, whatever they hold: invalid UTF-8, NUL bytes and every character
// JSON escapes, labels too long to be labels, undeclared labels, fields of every JSON type and number form, levels in
// every form or none, times as text, as numbers (ns) or none, some in the future past futureLog, lines past the
// longest; and runs of entries sharing their labels, fields and level, as a stream's do.
func pushEntriesT(r *rand.Rand, n int, now int64) []rcvEntry {
	pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
	text := func() string {
		return pick("GET /api 200", "level=error boom", `{"level":"warn","msg":"x"}`, "ERROR failed", "bad \xff\xfe utf8 \xed\xa0\x80",
			"nul\x00byte", "<b>&amp;</b>", "\u2028sep\u2029", "\ufffd valid replacement", strings.Repeat("long ", 300), "", "plain",
			"ctl \x01\x1f\x7f \b\f\n\r\t \"q\" \\ /", "日本語 ü 😀", "cut \xe2\x80", "[WARN] x")
	}
	floats := []float64{0, math.Copysign(0, -1), 1e-7, -1.5e-7, 1e-6, 0.1, 123.456, 1e20, 1e21, -1.2345e21, 1e-300, 5e-324,
		math.MaxFloat64, 1e100, 1 << 53, 0.000001234, 12345678901234567890}
	c := rcvConfig{kind: "loki", labels: map[string]bool{}}
	for _, l := range strings.Split(rcvDefaults["loki"][1], ",") {
		c.labels[l] = true
	}
	var es []rcvEntry
	for range n {
		e := rcvEntry{Line: text(), Labels: map[string]string{}}
		if len(es) > 0 && r.IntN(3) == 0 { // the stream of the entry before
			p := es[len(es)-1]
			e.Labels, e.Fields, e.Level = p.Labels, p.Fields, p.Level
		} else {
			for _, k := range []string{"service_name", "job", "host", "container", "level", "detected_level", "pod", "team", "<k>\xff"} {
				if r.IntN(3) == 0 {
					e.Labels[k] = pick("api", "", "e", "WARNING", "4", " Info ", strings.Repeat("x", 129), "a\x00b", "\xff", "db-1", "a&b")
				}
			}
			if r.IntN(3) == 0 {
				e.Fields = map[string]any{"n": r.IntN(1000) - 500, "f": floats[r.IntN(len(floats))], "g": r.NormFloat64() * math.Pow(10, float64(r.IntN(60)-30)),
					"b": r.IntN(2) == 0, "s": text(), "nil": nil, "m": map[string]any{"k": []any{1, "two", nil, []any{}, map[string]any{}}, text(): text()},
					"pod": "from fields", "big": int64(1) << 60, "neg": -r.Int64()}
			}
			c.keep(&e)
		}
		switch r.IntN(5) {
		case 1, 2:
			e.TS = rcvNanos(now - r.Int64N(1e12) + r.Int64N(2e12))
		case 3:
			e.ns = now - r.Int64N(1e12) + r.Int64N(2e12)
			if r.IntN(10) == 0 {
				e.ns = -r.Int64N(10) // before 1970: no time
			}
		case 4:
			e.TS = pick("1731150000", "1731150000123", "1731150000.5", "-5", "x", "2026-11-17T10:00:00+02:00")
		}
		es = append(es, e)
	}
	return es
}

// printedT is e as json.Marshal prints it, dated.
func printedT(e rcvEntry) ([]byte, error) {
	e.dated()
	return json.Marshal(e)
}

// pushedLines makes the lines that parse makes of pushHandler's JSON message (pushEntriesT's entries printed).
func TestPushedLines(t *testing.T) {
	now := time.Now().UnixNano()
	es := pushEntriesT(rand.New(rand.NewPCG(1, 2)), 5000, now)
	js := make([][]byte, len(es))
	for i := range es {
		js[i], _ = printedT(es[i])
	}
	msg := append(append([]byte(`{"lines":[`), bytes.Join(js, []byte(","))...), "]}"...)
	want := pushManifest.Logs.parse(msg, now, 1000)
	got := pushedLines(es, now, 1000)
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("entry %d %+v:\n got %+v %s\nwant %+v %s", i, es[i], got[i], got[i].fields, want[i], want[i].fields)
		}
	}
}

// An entry's bytes for the quota, counted, are those json.Marshal prints it as: over pushEntriesT's entries, and
// values of other kinds, too deep or that can't be printed.
func TestRcvEntryLen(t *testing.T) {
	check := func(e rcvEntry) { t.Helper(); countedT(t, []rcvEntry{e}) }
	countedT(t, pushEntriesT(rand.New(rand.NewPCG(3, 4)), 30000, time.Now().UnixNano()))
	deep := func(n int) any {
		var v any = "x"
		for i := range n {
			if i%2 == 0 {
				v = []any{v}
			} else {
				v = map[string]any{"k": v}
			}
		}
		return v
	}
	for _, v := range []any{math.NaN(), math.Inf(-1), float32(1.5), json.Number("12"), json.Number("x"), map[string]string{"a": "<"},
		[]string{"a"}, uint64(1 << 63), int8(-3), struct{ A int }{1}, deep(63), deep(64), deep(65), deep(200), deep(10_001), []any{math.NaN()},
		map[string]any{"k": func() {}}, []any(nil), map[string]any(nil)} {
		check(rcvEntry{Line: "x", Fields: map[string]any{"v": v}})
	}
	check(rcvEntry{})
	check(rcvEntry{Labels: map[string]string{}, Fields: map[string]any{}, ns: 1})
	r := rand.New(rand.NewPCG(5, 6))
	for _, ns := range []int64{-1, 0, 1, 10, 1e9, 1e9 + 1, 1700000000123456789, 1700000000100000000, math.MaxInt64} {
		if rcvNanosLen(ns) != len(rcvNanos(ns)) {
			t.Errorf("%d: %d, want %d", ns, rcvNanosLen(ns), len(rcvNanos(ns)))
		}
	}
	for range 100_000 {
		ns := r.Int64() >> r.IntN(64)
		if r.IntN(2) == 0 {
			ns -= ns % int64(math.Pow10(r.IntN(10)))
		}
		if rcvNanosLen(ns) != len(rcvNanos(ns)) {
			t.Fatalf("%d: %d, want %d", ns, rcvNanosLen(ns), len(rcvNanos(ns)))
		}
	}
}

// rcvJSONString reads what json.Unmarshal reads, and refuses what it refuses.
func TestRcvJSONString(t *testing.T) {
	raws := []string{`""`, `"plain"`, `"aA"`, `"q\"q"`, `"back\\slash"`, "\"tab\there\"", "\"bad \xff\"", "\"del \x7f\"", `"日本"`,
		`"\ud800"`, `123`, `null`, `"unterminated`, `"`, `true`, `["x"]`, ` "x"`, `"a\/b"`, `"\b\f\n\r\t"`, `"x\\"`, `"\"`, `"\x"`,
		`"é\n"`, `"\\\""`, `"a"b"`, `"\`, "\"\\\xff\"", `"\\u0041"`}
	for _, e := range pushEntriesT(rand.New(rand.NewPCG(7, 8)), 300, 1) {
		b, _ := json.Marshal(e.Line)
		raws = append(raws, string(b), `"`+e.Line+`"`)
	}
	for _, raw := range raws {
		var got, want string
		errGot, errWant := rcvJSONString([]byte(raw), &got), json.Unmarshal([]byte(raw), &want)
		if got != want || (errGot == nil) != (errWant == nil) {
			t.Errorf("%q: %q %v, want %q %v", raw, got, errGot, want, errWant)
		}
	}
}

// A line's frame is what json.Marshal printed: over pushEntriesT's lines, label names json escapes or sorts oddly, and
// times from before 1970 to 2262.
func TestFrame(t *testing.T) {
	marshaled := func(l parsedLine) []byte {
		labels := maps.Clone(l.labels)
		delete(labels, "level")
		b, _ := json.Marshal(struct {
			TS     string            `json:"ts"`
			Line   string            `json:"line"`
			Level  string            `json:"level"`
			Labels map[string]string `json:"labels,omitempty"`
			Fields json.RawMessage   `json:"fields,omitempty"`
		}{time.Unix(0, l.ts).UTC().Format(time.RFC3339Nano), l.line, l.labels["level"], labels, l.fields})
		return b
	}
	r := rand.New(rand.NewPCG(11, 12))
	lines := pushedLines(pushEntriesT(r, 5000, time.Now().UnixNano()), time.Now().UnixNano(), 1000)
	for _, ts := range []int64{math.MinInt64, -1, 0, 1, 1e9, math.MaxInt64} {
		lines = append(lines, parsedLine{ts: ts, line: "x", labels: map[string]string{"level": "info"}})
	}
	keys := []string{"a", "B", "_", "a_b", "<k>", "\xff", "é", "日", "\u2028", "😀", "a\x00", "Z", "~", " "}
	for range 2000 {
		l := parsedLine{ts: r.Int64() - r.Int64(), line: "y", labels: map[string]string{}}
		for range r.IntN(6) {
			l.labels[keys[r.IntN(len(keys))]] = keys[r.IntN(len(keys))]
		}
		lines = append(lines, l)
	}
	prefix := []byte(`data: {"f":"server/push","m":"push","d":`)
	for _, l := range lines {
		if got, want := l.frame(), marshaled(l); !bytes.Equal(got, want) {
			t.Fatalf("%+v:\n got %s\nwant %s", l, got, want)
		}
		// A feed's frame is made in place after its prefix, which stays as it was.
		if got := l.appendFrame(prefix[:len(prefix):len(prefix)]); !bytes.Equal(got, append(slices.Clip(prefix), marshaled(l)...)) {
			t.Fatalf("%+v: frame after a prefix %s", l, got)
		}
	}
	if string(prefix) != `data: {"f":"server/push","m":"push","d":` {
		t.Fatalf("the prefix changed: %s", prefix)
	}
}

// A feed nobody watches gets frames only for the lines it keeps, of these and the push's later ones.
func TestUnseen(t *testing.T) {
	h := newHub(new(atomic.Pointer[Rules]))
	f := h.ensure("server/push", "push", false)
	f.setKeep(3)
	for _, c := range []struct{ n, later, want int }{{10, 0, 7}, {10, 1, 8}, {10, 3, 10}, {10, 50, 10}, {2, 0, 0}, {2, 2, 1}} {
		if got := h.unseen(f, c.n, c.later); got != c.want {
			t.Errorf("%d lines, %d later: %d unseen, want %d", c.n, c.later, got, c.want)
		}
	}
	h.subscribe(newClient(1<<20), "b", []*feed{f}, nil)
	if got := h.unseen(f, 10, 50); got != 0 {
		t.Errorf("a watched feed: %d unseen", got)
	}
}

// rcvUnmarshal counts the objects and arrays outside strings as it did byte by byte, whatever the input.
func TestRcvUnmarshalCount(t *testing.T) {
	was := rcvLimitsNow.Load()
	t.Cleanup(func() { rcvLimitsNow.Store(was) })
	lim := rcvDefaultLimits
	lim.Items = 1 // 5 objects and arrays
	rcvLimitsNow.Store(&lim)
	count := func(b []byte) (n int) { // as rcvUnmarshal counted before
		quoted := false
		for i := 0; i < len(b); i++ {
			switch c := b[i]; {
			case quoted && c == '\\':
				i++
			case c == '"':
				quoted = !quoted
			case !quoted && (c == '{' || c == '['):
				n++
			}
		}
		return n
	}
	r := rand.New(rand.NewPCG(9, 10))
	for range 200_000 {
		b := make([]byte, r.IntN(24))
		for i := range b {
			b[i] = `"\{[a]}`[r.IntN(7)]
		}
		err := rcvUnmarshal(b, new(any))
		if over := err != nil && strings.Contains(err.Error(), "JSON objects and arrays"); over != (count(b) > 5) {
			t.Fatalf("%q: %v, counted %d before", b, err, count(b))
		}
	}
}

// pushBenchLines makes about 1 MiB of lines like scripts/bench's: nginx-style access lines, JSON lines and application
// lines of 150 to 400 bytes with random ids, over 100 streams {job, service_name, host, level}, by stream as shippers
// send them.
func pushBenchLines() (streams []string, lines [][]string) {
	r := rand.New(rand.NewPCG(7, 8))
	words := []string{"order", "payment", "user", "session", "cart", "invoice", "request", "token", "shipment", "refund", "queue", "lease"}
	levels := []string{"info", "info", "info", "info", "debug", "warn", "error"}
	id := func() string { return fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64()) }
	w := func() string { return words[r.IntN(len(words))] }
	t := time.Date(2026, 11, 17, 10, 4, 5, 123456789, time.UTC)
	for len(streams) < 100 {
		streams = append(streams, fmt.Sprintf(`{job="bench", service_name="%s", host="ip-10-0-%d-%d", level="%s"}`,
			words[len(streams)%len(words)], len(streams)/12, len(streams)%12, levels[r.IntN(len(levels))]))
		lines = append(lines, nil)
	}
	for size := 0; size < 1<<20; {
		k := min(int(r.ExpFloat64()*20), 99) // some streams much busier than others
		var l string
		switch r.IntN(3) {
		case 0:
			l = fmt.Sprintf(`10.%d.%d.%d - - [%s] "GET /api/v1/%ss/%d HTTP/1.1" %d %d "https://shop.example.com/cart" "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36" rt=%.3f req_id=%s`,
				k, r.IntN(256), r.IntN(256), t.Format("02/Jan/2006:15:04:05 -0700"), w(), r.IntN(1e6), 200, 200+r.IntN(40000), r.ExpFloat64()*0.05, id())
		case 1:
			l = fmt.Sprintf(`{"ts":"%s","level":"info","logger":"checkout.%s","msg":"processed %s %d in %dms","request_id":"%s","trace_id":"%016x","user_id":%d,"method":"POST","path":"/api/v2/%ss/%d","status":201,"duration_ms":%d}`,
				t.Format(time.RFC3339Nano), w(), w(), r.IntN(1e6), r.IntN(300), id(), r.Uint64(), r.IntN(500000), w(), r.IntN(1e6), r.IntN(200))
		default:
			l = fmt.Sprintf(`%s INFO  [http-nio-8080-exec-3] com.example.checkout.%sService - updated pending %s ord_%08x for %s %d in %dms (user=%d, req=%s)`,
				t.Format("2006-01-02T15:04:05.000Z07:00"), w(), w(), r.Uint32(), w(), r.IntN(1e5), r.IntN(90), r.IntN(500000), id())
		}
		lines[k] = append(lines[k], l)
		size += len(l)
	}
	return streams, lines
}

// pushBenchBodies encodes pushBenchLines dated from t0 as each kind of push: Loki's snappy protobuf, Loki's JSON and
// OTLP's protobuf.
func pushBenchBodies(streams []string, lines [][]string, t0 int64) map[string][]byte {
	var pb, otlp []byte
	js := []byte(`{"streams":[`)
	ts := t0
	for i, st := range streams {
		if len(lines[i]) == 0 {
			continue
		}
		if js[len(js)-1] != '[' {
			js = append(js, ',')
		}
		ls, _ := rcvParseLabels(st)
		lj, _ := json.Marshal(ls)
		js = fmt.Appendf(js, `{"stream":%s,"values":[`, lj)
		s, recs := pbStrT(1, st), []byte(nil)
		for j, l := range lines[i] {
			ts++
			s = append(s, pbLenT(2, catT(pbLenT(1, catT(pbVarT(1, uint64(ts/1e9)), pbVarT(2, uint64(ts%1e9)))), pbStrT(2, l)))...)
			lj, _ := json.Marshal(l)
			if j > 0 {
				js = append(js, ',')
			}
			js = fmt.Appendf(js, `["%d",%s]`, ts, lj)
			recs = append(recs, pbLenT(2, catT(pbFixT(1, uint64(ts)), pbVarT(2, 9), pbLenT(5, pbStrT(1, l))))...)
		}
		pb = append(pb, pbLenT(1, s)...)
		js = append(js, "]}"...)
		kv := func(k, v string) []byte { return pbLenT(1, catT(pbStrT(1, k), pbLenT(2, pbStrT(1, v)))) }
		res := pbLenT(1, catT(kv("service.name", ls["service_name"]), kv("host.name", ls["host"]), kv("job", "bench")))
		otlp = append(otlp, pbLenT(1, catT(res, pbLenT(2, recs)))...)
	}
	return map[string][]byte{"loki-proto": snappyT(pb), "loki-json": append(js, "]}"...), "otlp-proto": otlp}
}

// snappyT compresses src as scripts/bench does (wire.go): greedy matches of 4 bytes or more, in 64 KB blocks.
func snappyT(src []byte) []byte {
	lit := func(dst, lit []byte) []byte {
		for len(lit) > 0 {
			n := min(len(lit), 1<<16)
			dst = append(append(dst, 61<<2, byte(n-1), byte((n-1)>>8)), lit[:n]...)
			lit = lit[n:]
		}
		return dst
	}
	dst := binary.AppendUvarint(nil, uint64(len(src)))
	var table [1 << 14]int32
	for len(src) > 0 {
		blk := src[:min(len(src), 1<<16)]
		src = src[len(blk):]
		clear(table[:])
		from := 0
		for i := 0; i+4 <= len(blk); {
			v := binary.LittleEndian.Uint32(blk[i:])
			h := v * 0x1e35a7bd >> 18
			c := int(table[h]) - 1
			table[h] = int32(i + 1)
			if c < 0 || binary.LittleEndian.Uint32(blk[c:]) != v {
				i++
				continue
			}
			n := 4
			for i+n < len(blk) && blk[c+n] == blk[i+n] {
				n++
			}
			dst = lit(dst, blk[from:i])
			for off, left := i-c, n; left > 0; left -= 64 {
				k := min(left, 64)
				dst = append(dst, byte(k-1)<<2|2, byte(off), byte(off>>8))
			}
			i += n
			from = i
		}
		dst = lit(dst, blk[from:])
	}
	return dst
}

// BenchmarkPush pushes about 1 MiB of realistic lines a request through the push handler into a store with fast
// durability, for each kind of push; each request's lines are dated anew, so none is a repeat. Allocations are the
// handler's (the store's writer runs meanwhile and counts too).
// go test -run=^$ -bench=BenchmarkPush ./src/
func BenchmarkPush(b *testing.B) {
	streams, lines := pushBenchLines()
	n := 0
	for _, ls := range lines {
		n += len(ls)
	}
	for _, kind := range []string{"loki-proto", "loki-json", "otlp-proto"} {
		b.Run(kind, func(b *testing.B) {
			b.ReportAllocs()
			st, err := openStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer st.lock.Close()
			s := newServer(b.Context(), st, map[string]*Module{}, "")
			s.openLogDB()
			s.openLogStore()
			defer s.closeLogDB()
			defer s.closeLogStore()
			r := *s.rule()
			r.LogDurability, r.MaxLogRate = "fast", 0
			s.rules.Store(&r)
			s.st.update(func(st *State) error {
				st.Users["admin"] = &User{Admin: true}
				st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "promtail", User: "admin", Scope: "full"}
				return nil
			})
			path, ctype, h := "/loki/api/v1/push", "application/x-protobuf", s.pushHandler("loki")
			switch kind {
			case "loki-json":
				ctype = "application/json"
			case "otlp-proto":
				path, h = "/v1/logs", s.pushHandler("otlp")
			}
			t0 := time.Now().Add(-time.Hour).UnixNano()
			var ms0, ms1 runtime.MemStats
			var allocs, nbytes uint64
			b.ResetTimer()
			for i := range b.N {
				b.StopTimer()
				body := pushBenchBodies(streams, lines, t0+int64(i*n))[kind]
				req := httptest.NewRequest("POST", path, bytes.NewReader(body))
				req.Header.Set("Content-Type", ctype)
				req.SetBasicAuth("x", "udt_push")
				w := httptest.NewRecorder()
				runtime.ReadMemStats(&ms0)
				b.StartTimer()
				h(w, req)
				b.StopTimer()
				runtime.ReadMemStats(&ms1)
				allocs, nbytes = allocs+ms1.Mallocs-ms0.Mallocs, nbytes+ms1.TotalAlloc-ms0.TotalAlloc
				if w.Code/100 != 2 {
					b.Fatalf("%d %s", w.Code, w.Body)
				}
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/line")
			b.ReportMetric(float64(allocs)/float64(b.N*n), "allocs/line")
			b.ReportMetric(float64(nbytes)/float64(b.N*n), "B/line")
		})
	}
}

// BenchmarkPushCPU is a line's whole cost: Loki protobuf pushes of about 1 MiB through the push handler, one after
// another, until every line is in a chunk, with the store's writer (logs, chunks, token filters) counted too: the
// process's CPU time (user and system) and allocations a line, as the Docker benchmark's cores a line.
// go test -run=^$ -bench=BenchmarkPushCPU -benchtime=100x ./src/
func BenchmarkPushCPU(b *testing.B) {
	streams, lines := pushBenchLines()
	n := 0
	for _, ls := range lines {
		n += len(ls)
	}
	for _, durability := range []string{"fast", "safe"} {
		b.Run(durability, func(b *testing.B) {
			st, err := openStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer st.lock.Close()
			s := newServer(b.Context(), st, map[string]*Module{}, "")
			s.openLogDB()
			s.openLogStore()
			defer s.closeLogDB()
			defer s.closeLogStore()
			r := *s.rule()
			r.LogDurability, r.MaxLogRate = durability, 0
			s.rules.Store(&r)
			s.st.update(func(st *State) error {
				st.Users["admin"] = &User{Admin: true}
				st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "promtail", User: "admin", Scope: "full"}
				return nil
			})
			h := s.pushHandler("loki")
			t0 := time.Now().Add(-time.Hour).UnixNano()
			bodies := make([][]byte, b.N) // made before: each request's lines are dated anew, so none is a repeat
			for i := range bodies {
				bodies[i] = pushBenchBodies(streams, lines, t0+int64(i*n))["loki-proto"]
			}
			cpu := func() time.Duration {
				var ru syscall.Rusage
				syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
				return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
			}
			var ms0, ms1 runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&ms0)
			c0 := cpu()
			b.ResetTimer()
			for _, body := range bodies {
				req := httptest.NewRequest("POST", "/loki/api/v1/push", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/x-protobuf")
				req.SetBasicAuth("x", "udt_push")
				w := httptest.NewRecorder()
				h(w, req)
				if w.Code/100 != 2 {
					b.Fatalf("%d %s", w.Code, w.Body)
				}
			}
			s.hub.logs.Load().flushDue(true)
			b.StopTimer()
			c1 := cpu()
			runtime.ReadMemStats(&ms1)
			total := float64(b.N * n)
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/total, "ns/line")
			b.ReportMetric(float64((c1-c0).Nanoseconds())/total, "cpu-ns/line")
			b.ReportMetric(float64(ms1.Mallocs-ms0.Mallocs)/total, "allocs/line")
			b.ReportMetric(float64(ms1.TotalAlloc-ms0.TotalAlloc)/total, "B/line")
		})
	}
}
