package unidash

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rulesStoreT is a store with only rules: the server profile's, LogFastFor seconds fast.
func rulesStoreT(fastFor int64) *logStore {
	rules := new(atomic.Pointer[Rules])
	r := defaultRules
	r.LogFastFor = fastFor
	rules.Store(&r)
	return &logStore{rules: rules}
}

// codecLinesT makes about size bytes of one stream's lines, like scripts/bench's: access, JSON and application lines
// with random ids, words drawn from a Zipf distribution, a line every 200 ms or so from ts on.
func codecLinesT(seed uint64, ts int64, size int) []logEntry {
	r := rand.New(rand.NewPCG(seed, 7))
	words := strings.Fields("order payment user session cart item invoice request token account product shipment customer job " +
		"batch record event message file image report cache connection query transaction refund coupon review price stock")
	verbs := strings.Fields("created updated deleted processed received sent fetched stored loaded validated rejected queued")
	zipf := rand.NewZipf(r, 1.1, 2, uint64(len(words)-1))
	word := func() string { return words[zipf.Uint64()] }
	var out []logEntry
	for n := 0; n < size; {
		ts += int64(r.ExpFloat64() * 2e8)
		t := time.Unix(0, ts).UTC()
		var line string
		switch r.IntN(3) {
		case 0:
			line = fmt.Sprintf(`10.4.%d.%d - - [%s] "GET /api/v1/%ss/%d HTTP/1.1" %d %d "-" "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 `+
				`(KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36" rt=%.3f req_id=%016x%016x`, r.IntN(256), r.IntN(256),
				t.Format("02/Jan/2006:15:04:05 -0700"), word(), r.IntN(1e6), []int{200, 200, 200, 201, 304, 404}[r.IntN(6)],
				200+r.IntN(40000), r.ExpFloat64()*0.05, r.Uint64(), r.Uint64())
		case 1:
			line = fmt.Sprintf(`{"ts":"%s","level":"info","logger":"checkout.%s","msg":"%s %s %d in %dms","request_id":"%016x%016x",`+
				`"trace_id":"%016x","user_id":%d,"method":"POST","path":"/api/v2/%ss/%d","status":200,"duration_ms":%d}`,
				t.Format(time.RFC3339Nano), word(), verbs[r.IntN(len(verbs))], word(), r.IntN(1e6), int(r.ExpFloat64()*30),
				r.Uint64(), r.Uint64(), r.Uint64(), r.IntN(500000), word(), r.IntN(1e6), int(r.ExpFloat64()*40))
		default:
			line = fmt.Sprintf(`%s INFO  [http-nio-8080-exec-3] com.example.checkout.%sService - %s %s ord_%08x for %s %d in %dms `+
				`(user=%d, req=%016x%016x)`, t.Format("2006-01-02T15:04:05.000Z07:00"), word(), verbs[r.IntN(len(verbs))], word(),
				r.Uint32(), word(), r.IntN(100000), int(r.ExpFloat64()*30), r.IntN(500000), r.Uint64(), r.Uint64())
		}
		out = append(out, logEntry{ts: ts, line: line})
		n += len(line) + 10
	}
	return out
}

// chunkRawT is lines as chunks lay them out before compressing them, written here on their own.
func chunkRawT(entries []logEntry) []byte {
	var raw []byte
	var prev int64
	for _, e := range entries {
		raw = binary.AppendVarint(raw, e.ts-prev)
		prev = e.ts
		raw = binary.AppendUvarint(raw, uint64(len(e.line)))
		raw = append(raw, e.line...)
		raw = binary.AppendUvarint(raw, uint64(len(e.fields)))
		raw = append(raw, e.fields...)
	}
	return raw
}

// legacyChunkT is a chunk as encodeChunk wrote every one before LZ4.
func legacyChunkT(entries []logEntry) []byte {
	var out bytes.Buffer
	w, _ := flate.NewWriter(&out, flate.DefaultCompression)
	w.Write(chunkRawT(entries))
	w.Close()
	return out.Bytes()
}

func sameEntriesT(t *testing.T, what string, got, want []logEntry) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d lines, want %d", what, len(got), len(want))
	}
	for i := range want {
		if got[i].ts != want[i].ts || got[i].line != want[i].line || !bytes.Equal(got[i].fields, want[i].fields) {
			t.Fatalf("%s: line %d is %d %q %q, want %d %q %q", what, i, got[i].ts, got[i].line, got[i].fields, want[i].ts, want[i].line, want[i].fields)
		}
	}
}

func inRangeT(entries []logEntry, from, to int64) []logEntry {
	return slices.DeleteFunc(slices.Clone(entries), func(e logEntry) bool { return e.ts < from || e.ts >= to })
}

// Every format reads back what it was given, whole and by range: edge cases and blocks of every kind.
func TestChunkCodecs(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4))
	noise := make([]byte, 300<<10)
	for i := range noise {
		noise[i] = byte(r.Uint32())
	}
	now := time.Now().UnixNano()
	huge := strings.Repeat("a long line, repeated past LZ4's window; ", 30000) // 1.2 MB: one block on its own
	var spread []logEntry                                                      // past the window: matches can't reach
	for i := range 3 {
		spread = append(spread, logEntry{ts: now + int64(i), line: string(noise[:70<<10])})
	}
	cases := map[string][]logEntry{
		"empty":        nil,
		"one line":     {{ts: now, line: "hello"}},
		"empty line":   {{ts: now}, {ts: now + 1, fields: []byte(`{}`)}},
		"huge line":    {{ts: now - 5, line: "before"}, {ts: now, line: huge}, {ts: now + 5, line: "after"}},
		"invalid utf8": {{ts: now, line: "\xff\xfe\xfd broken \xc3"}, {ts: now + 1, line: "ok", fields: []byte("\xff")}},
		"nul bytes":    {{ts: now, line: "a\x00b\x00\x00c", fields: []byte("{\x00}")}, {ts: now + 1, line: "\x00"}},
		"noise":        {{ts: now, line: string(noise[:100<<10])}, {ts: now + 1, line: string(noise[100<<10:])}},
		"repeats":      {{ts: now, line: strings.Repeat("a", 100000)}, {ts: now + 1, line: strings.Repeat("abc", 30000)}},
		"spread":       spread,
		"unsorted":     {{ts: now + 50, line: "late"}, {ts: now, line: "early"}, {ts: math.MinInt64 + 1, line: "ancient"}, {ts: 0, line: "zero"}},
		"many blocks":  codecLinesT(1, now, 1<<20),
	}
	codecs := map[string]func([]logEntry) ([]byte, error){
		"lz4":     func(es []logEntry) ([]byte, error) { return encodeChunkFast(es), nil },
		"deflate": encodeChunkDeflate,
		"chosen":  rulesStoreT(3600).encodeChunk,
	}
	for name, entries := range cases {
		for cname, enc := range codecs {
			data, err := enc(entries)
			if err != nil {
				t.Fatal(name, cname, err)
			}
			got, err := decodeChunk(data)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, cname, err)
			}
			sameEntriesT(t, name+", "+cname, got, entries)
			ts := []int64{math.MinInt64, now - 1, now, now + 1, now + 2, now + 51, math.MaxInt64}
			if len(entries) > 0 {
				mid := entries[len(entries)/2].ts
				ts = append(ts, mid, mid+1, entries[len(entries)-1].ts)
			}
			for _, from := range ts {
				for _, to := range ts {
					got, err := decodeChunkIn(data, from, to)
					if err != nil {
						t.Fatalf("%s, %s: %v", name, cname, err)
					}
					sameEntriesT(t, fmt.Sprintf("%s, %s in [%d, %d)", name, cname, from, to), got, inRangeT(entries, from, to))
				}
			}
		}
	}
	if data := encodeChunkFast(cases["many blocks"]); len(data) > 1<<20/2 {
		t.Errorf("1 MB of lines took %d bytes as LZ4", len(data))
	}
	// encodeChunk takes LZ4 for lines younger than the rule's time in the fast format, else deflate; with 0, never.
	for _, c := range []struct {
		fastFor, ts int64
		fast        bool
	}{{3600, now, true}, {3600, now - int64(59*time.Minute), true}, {3600, now - int64(61*time.Minute), false}, {3600, 1, false},
		{86400, now - int64(23*time.Hour), true}, {0, now, false}, {0, now + int64(time.Hour), false}} {
		data, _ := rulesStoreT(c.fastFor).encodeChunk([]logEntry{{ts: c.ts - 5, line: "x"}, {ts: c.ts, line: "y"}})
		if (data[0] == chunkLZ4) != c.fast {
			t.Errorf("fast for %ds, lines %v old: LZ4 %v", c.fastFor, time.Duration(now-c.ts), data[0] == chunkLZ4)
		}
	}
}

// LZ4's block format as its specification has it, and the encoder's output for what's hard for it.
func TestChunkLZ4Blocks(t *testing.T) {
	// "abc", a match of 9 three back, then the last 5 bytes as literals.
	block := []byte{0x35, 'a', 'b', 'c', 3, 0, 0x50, 'x', 'y', 'z', 'x', 'y'}
	dst := make([]byte, 17)
	if err := lz4Decode(dst, block); err != nil || string(dst) != "abcabcabcabcxyzxy" {
		t.Errorf("decoded %q: %v", dst, err)
	}
	// A match length of 15 + 255 + 3 + 4.
	block = []byte{0x1f, 'z', 1, 0, 255, 3, 0x00}
	dst = make([]byte, 1+15+255+3+4)
	if err := lz4Decode(dst, block[:len(block)-1]); err != nil || string(dst) != strings.Repeat("z", len(dst)) {
		t.Errorf("decoded %q: %v", dst, err)
	}
	for _, bad := range [][]byte{{0x10}, {0x00, 0, 0}, {0x00, 1, 0}, {0xf0, 255}, {0x0f, 'a', 1, 0, 255}, {0x10, 'a', 2, 0}} {
		if lz4Decode(make([]byte, 64), bad) == nil {
			t.Errorf("%x decoded", bad)
		}
	}
	if lz4Decode(make([]byte, 16), block[:len(block)-1]) == nil {
		t.Error("decoded into too small a buffer")
	}

	r := rand.New(rand.NewPCG(5, 6))
	noise := make([]byte, 200<<10)
	for i := range noise {
		noise[i] = byte(r.Uint32())
	}
	var srcs [][]byte
	for n := range 40 {
		srcs = append(srcs, bytes.Repeat([]byte("ab"), n)[:n], noise[:n])
	}
	srcs = append(srcs, make([]byte, 100000), noise, append(slices.Clone(noise[:70<<10]), noise[:70<<10]...),
		bytes.Repeat([]byte("0123456789abcdefghijklmnopqrstuv"), 5000))
	z := new(lz4Encoder)
	for _, src := range srcs {
		c := z.compress(nil, src)
		dst := make([]byte, len(src))
		if err := lz4Decode(dst, c); err != nil || !bytes.Equal(dst, src) {
			t.Fatalf("%d bytes: round trip failed: %v", len(src), err)
		}
		if len(c) > len(src)+len(src)/255+16 {
			t.Errorf("%d bytes became %d", len(src), len(c))
		}
	}
}

// An LZ4 chunk can't be taken for a deflate one, and chunks written before LZ4 read as they did.
func TestChunkFormats(t *testing.T) {
	for _, rest := range [][]byte{nil, {0}, {0xff, 0xff, 0xff}, []byte("anything at all")} {
		if _, err := flate.NewReader(bytes.NewReader(append([]byte{chunkLZ4}, rest...))).Read(make([]byte, 10)); err == nil {
			t.Errorf("deflate read a stream that starts with chunkLZ4 then %x", rest)
		}
	}
	r := rand.New(rand.NewPCG(1, 1))
	for i := range 300 {
		var entries []logEntry
		for j := range r.IntN(50) {
			b := make([]byte, r.IntN(400))
			for k := range b {
				b[k] = byte(r.IntN(1 + i))
			}
			entries = append(entries, logEntry{ts: int64(j), line: string(b)})
		}
		data, _ := encodeChunkDeflate(entries)
		if data[0]&6 == 6 || data[0] == chunkLZ4 {
			t.Fatalf("a deflate chunk starts with %x", data[0])
		}
	}
	entries := codecLinesT(2, time.Now().Add(-time.Hour).UnixNano(), 300<<10)
	entries[3].fields = []byte(`{"a":1}`)
	old := legacyChunkT(entries)
	got, err := decodeChunk(old)
	if err != nil {
		t.Fatal(err)
	}
	sameEntriesT(t, "an old chunk", got, entries)
	if now, _ := encodeChunkDeflate(entries); !bytes.Equal(now, old) {
		t.Error("deflate chunks aren't written as before")
	}
	if d, changed, err := deflated(old); err != nil || changed || !bytes.Equal(d, old) {
		t.Errorf("deflated changed a deflate chunk: %v %v", changed, err)
	}
	if d, changed, err := deflated(encodeChunkFast(entries)); err != nil || !changed || !bytes.Equal(d, old) {
		t.Errorf("deflated: %v %v", changed, err)
	}
}

// The job rewrites LZ4 chunks as deflate once they're older than the rule's time (the server profile's 2 hours) and a
// margin, and only those; queries read the same lines before and after, the mark follows the rule when it grows, and
// an old store opens and reads as it did.
func TestChunkRecompact(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now()
	for i := range 6 { // three days ago, deflate from the start; now, LZ4
		s.hub.publish(f, journal(now.Add(-72*time.Hour).Unix()+int64(i), "6", "old", fmt.Sprint("old line ", i)))
		s.hub.publish(f, journal(now.Unix()-10+int64(i), "6", "new", fmt.Sprint("new line ", i)))
	}
	ls.sync()
	ls.flushDue(true)
	formats := func() (lz4, deflate int) {
		rows, _ := ls.sql.Query("SELECT data FROM chunks")
		defer rows.Close()
		for rows.Next() {
			var data []byte
			rows.Scan(&data)
			if data[0] == chunkLZ4 {
				lz4++
			} else {
				deflate++
			}
		}
		return
	}
	mark := func() (upto int64) {
		ls.sql.QueryRow("SELECT upto FROM recompacted").Scan(&upto)
		return
	}
	lines := func() string {
		got, err := ls.recent("desk/logs", 100)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, l := range got {
			b.WriteString(l.line + ";")
		}
		return b.String()
	}
	want := lines()
	if l, d := formats(); l != 1 || d != 1 || strings.Count(want, ";") != 12 {
		t.Fatalf("%d LZ4 and %d deflate chunks, lines %s", l, d, want)
	}
	if m := time.Unix(0, mark()); now.Add(-markStart).Sub(m).Abs() > time.Minute {
		t.Errorf("a new store's mark is %v", m)
	}
	after := 2*time.Hour + fastMargin

	// Under 2 hours old, nothing changes; the mark moves on.
	if err := ls.recompact(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if l, _ := formats(); l != 1 || mark() != now.Add(-after).UnixNano() {
		t.Errorf("%d LZ4 chunks, mark %d", l, mark())
	}

	// Later the LZ4 chunk is deflate, the lines read the same, and the mark is the cutoff.
	later := now.Add(after + time.Minute)
	if err := ls.recompact(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if l, d := formats(); l != 0 || d != 2 || lines() != want || mark() != later.Add(-after).UnixNano() {
		t.Errorf("after recompacting: %d LZ4, %d deflate, mark %d, lines %s", l, d, mark(), lines())
	}

	// The rule grows to a day: a chunk 5 hours old is LZ4 again, behind the mark. The mark moves back, so the chunk is
	// rewritten once it's a day old, not left as LZ4.
	r := *ls.rules.Load()
	r.LogFastFor = 86400
	ls.rules.Store(&r)
	var stream int64
	ls.sql.QueryRow("SELECT stream FROM chunks LIMIT 1").Scan(&stream)
	t5 := later.Add(-5 * time.Hour).UnixNano()
	ls.sql.Exec("INSERT INTO chunks (stream, t0, t1, lines, bytes, data) VALUES (?, ?, ?, 1, 10, ?)", stream, t5, t5,
		encodeChunkFast([]logEntry{{ts: t5, line: "late"}}))
	if err := ls.recompact(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if l, _ := formats(); l != 1 || mark() != later.Add(-24*time.Hour-fastMargin).UnixNano() {
		t.Errorf("after the rule grew: %d LZ4, mark %v", l, time.Unix(0, mark()))
	}
	if err := ls.recompact(t.Context(), later.Add(20*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if l, _ := formats(); l != 0 {
		t.Errorf("a chunk older than the rule left as LZ4: %d", l)
	}
	ls.sql.Exec("DELETE FROM chunks WHERE t1 = ?", t5)
	r.LogFastFor = 7200
	ls.rules.Store(&r)

	// Many chunks with the same newest line, more than a page of the job's query, and a damaged one it leaves.
	ls.wmu.Lock()
	var id int64
	ls.sql.QueryRow("SELECT stream FROM chunks LIMIT 1").Scan(&id)
	t1 := later.Add(time.Hour).UnixNano()
	for i := range 250 {
		data := encodeChunkFast([]logEntry{{ts: t1 - 1, line: "a"}, {ts: t1, line: fmt.Sprint("same time ", i)}})
		if i == 7 {
			data = data[:len(data)-2]
		}
		ls.sql.Exec("INSERT INTO chunks (stream, t0, t1, lines, bytes, data) VALUES (?, ?, ?, 2, 100, ?)", id, t1-1, t1, data)
	}
	ls.wmu.Unlock()
	if err := ls.recompact(t.Context(), time.Unix(0, t1).Add(after+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if l, d := formats(); l != 1 || d != 251 {
		t.Errorf("after recompacting 250 at once: %d LZ4, %d deflate", l, d)
	}

	// An old store has no mark: it opens, its chunks read as they did, and its mark starts a day and an hour ago.
	ls.sql.Exec("DELETE FROM chunks WHERE t1 = ?", t1)
	ls.sql.Exec("DROP TABLE recompacted")
	s.closeLogStore()
	s.closeLogDB()
	s.st.lock.Close()
	s = newLogTestServer(t, dir)
	defer s.closeLogDB()
	defer s.closeLogStore()
	ls = s.hub.logs.Load()
	if got := lines(); got != want {
		t.Errorf("after reopening: %s", got)
	}
	if m := time.Unix(0, mark()); time.Now().Add(-markStart).Sub(m).Abs() > time.Minute {
		t.Errorf("an old store's mark is %v", m)
	}
}

// Chunks go to the bucket as deflate, whatever they were here.
func TestChunkRecompactBucket(t *testing.T) {
	t.Parallel()
	fs := newFakeS3(t)
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	defer s.closeLogDB()
	defer s.closeLogStore()
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/logs", "logs", false)
	for i := range 3 {
		s.hub.publish(f, journal(time.Now().Unix()-int64(i), "6", "a", fmt.Sprint("line ", i)))
	}
	ls.sync()
	ls.flushDue(true)
	b := newBucket(fs.settings(), dir+"/logs-cache")
	ls.obj.cur.Store(b)
	if err := ls.moveOld(t.Context(), b, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	for k, data := range fs.objects {
		if data[0] == chunkLZ4 {
			t.Errorf("%s went up as LZ4", k)
		}
	}
	n := len(fs.objects)
	fs.mu.Unlock()
	if got, err := ls.recent("desk/logs", 10); n != 1 || err != nil || len(got) != 3 || got[2].line != "line 0" {
		t.Errorf("%d objects; read back %v %+v", n, err, got)
	}
}

// decodeChunkIn takes any bytes: it reads them in memory and time bounded by their size, or says they're damaged. Run
// it with go test -run=NONE -fuzz=FuzzChunkDecode -fuzztime=60s ./src/
func FuzzChunkDecode(f *testing.F) {
	entries := codecLinesT(4, time.Now().UnixNano(), 3000)
	entries[1].fields = []byte(`{"k":"v"}`)
	d, _ := encodeChunkDeflate(entries)
	f.Add(encodeChunkFast(entries))
	f.Add(d)
	f.Add([]byte{chunkLZ4, 20, 7, 0, 0, 0x1f, 'z', 1, 0, 0})
	f.Add([]byte{chunkLZ4, 0xff, 0xff, 0xff, 0xff, 0x0f, 1, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) { // no range arguments: the fuzzer takes minutes making integers smaller
		// LZ4 makes at most 255 bytes of one, deflate about 1032; a line from 3 bytes of that costs about 100.
		boundedT(t, "chunk", 32<<20+48<<10*uint64(len(b)), rcvFuzzTime, func() {
			var from int64
			if es, _ := decodeChunk(b); len(es) > 0 {
				from = es[len(es)/2].ts
			}
			decodeChunkIn(b, from, math.MaxInt64)
		})
	})
}

// BenchmarkChunkCodecs compares deflate and LZ4 on 1 MB chunks of benchmark-like lines: MB/s of lines, and how many
// times smaller the chunk is (ratio).
func BenchmarkChunkCodecs(b *testing.B) {
	var chunks [][]logEntry
	raw := 0
	for i := range 8 {
		es := codecLinesT(uint64(i), time.Now().UnixNano(), 1<<20)
		chunks = append(chunks, es)
		raw += len(chunkRawT(es))
	}
	for _, c := range []struct {
		name string
		enc  func([]logEntry) ([]byte, error)
	}{{"deflate", encodeChunkDeflate}, {"lz4", func(es []logEntry) ([]byte, error) { return encodeChunkFast(es), nil }}} {
		var data [][]byte
		size := 0
		for _, es := range chunks {
			d, _ := c.enc(es)
			data = append(data, d)
			size += len(d)
		}
		b.Run(c.name+"/encode", func(b *testing.B) {
			b.SetBytes(int64(raw))
			for b.Loop() {
				for _, es := range chunks {
					c.enc(es)
				}
			}
			b.ReportMetric(float64(raw)/float64(size), "ratio")
		})
		b.Run(c.name+"/decode", func(b *testing.B) {
			b.SetBytes(int64(raw))
			for b.Loop() {
				for _, d := range data {
					decodeChunk(d)
				}
			}
		})
	}
}

// BenchmarkDecodeChunkIn reads the last 20 minutes of a 1 MB chunk an hour long, as a query's one-hour part does when
// the chunk crosses into it: LZ4 decompresses only the blocks in range.
func BenchmarkDecodeChunkIn(b *testing.B) {
	es := codecLinesT(9, time.Now().UnixNano(), 1<<20)
	t0, span := es[0].ts, es[len(es)-1].ts-es[0].ts
	for i := range es {
		es[i].ts = t0 + int64(float64(es[i].ts-t0)/float64(span)*float64(time.Hour))
	}
	from := t0 + int64(40*time.Minute)
	d, _ := encodeChunkDeflate(es)
	for _, c := range []struct {
		name string
		data []byte
	}{{"deflate", d}, {"lz4", encodeChunkFast(es)}} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				decodeChunkIn(c.data, from, math.MaxInt64)
			}
		})
	}
}

// BenchmarkChunkDisk is what a benchmark-like line takes on disk in 1 MB chunks, as LZ4 and as deflate, with its share
// of the token filter, and the share of chunks without a random 32-digit id that a search for one still reads (the
// filters' false positives): the trade-off behind Rules.LogFastFor and the filters' size (docs/benchmarks.md).
func BenchmarkChunkDisk(b *testing.B) {
	var lz4, deflate, filter, lines int
	var fs [][]byte
	for i := range 32 {
		es := codecLinesT(uint64(100+i), time.Now().UnixNano(), 1<<20)
		d, _ := encodeChunkDeflate(es)
		f := tokenFilter(es)
		lz4, deflate, filter, lines = lz4+len(encodeChunkFast(es)), deflate+len(d), filter+len(f), lines+len(es)
		fs = append(fs, f)
	}
	reads, tries := 0, 0
	for b.Loop() {
		w := chunkWant{Tokens: lineTokens([]lqStage{lineFilterOf("|=", randHex(32))})}
		for _, f := range fs {
			if w.may(f) {
				reads++
			}
			tries++
		}
	}
	b.ReportMetric(float64(lz4)/float64(lines), "lz4-B/line")
	b.ReportMetric(float64(deflate)/float64(lines), "deflate-B/line")
	b.ReportMetric(float64(filter)/float64(lines), "filter-B/line")
	b.ReportMetric(100*float64(reads)/float64(tries), "%-read")
}

// In shared storage the compact holder rewrites LZ4 objects older than the rule's time (2 hours) and an hour as
// deflate, and a copy from local storage puts LZ4 chunks already that old in as deflate.
func TestClusterLogsSharedRecompact(t *testing.T) {
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "local", nodeOpts{})
	clusterUp(t, a)
	ls := a.s.hub.logs.Load()
	ctx := t.Context()
	now := time.Now().Unix()
	sendLogs(t, a, "desk/logs", journal(now-2*86400, "6", "u1", "two days old"))
	ls.flushDue(true)
	var id int64
	var data []byte
	ls.sql.QueryRow("SELECT id, data FROM chunks").Scan(&id, &data)
	entries, _ := decodeChunk(data)
	ls.sql.Exec("UPDATE chunks SET data = ? WHERE id = ?", encodeChunkFast(entries), id) // as if the job hadn't run yet

	a.s.st.update(func(st *State) error { st.Cluster.Storage = "shared"; return nil })
	ls.cluster.moveLogs(ls)
	sendLogs(t, a, "desk/logs", journal(now-10, "6", "u2", "new"))
	ls.flushDue(true)
	settle(t, a)
	formats := func() (lz4, deflate int) {
		rows, err := pg.Query(pgQuery("SELECT key FROM _log_chunks"))
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for rows.Next() {
			var k string
			rows.Scan(&k)
			keys = append(keys, k)
		}
		rows.Close()
		for _, k := range keys {
			data, err := ls.obj.cur.Load().store.get(ctx, k)
			if err != nil {
				t.Fatal(err)
			}
			if data[0] == chunkLZ4 {
				lz4++
			} else {
				deflate++
			}
		}
		return
	}
	all := func() []string { // in the index's chunks, whatever their age; and the new line answers a query
		var out []string
		for l := range stored(t, a, pg) {
			out = append(out, l)
		}
		slices.Sort(out)
		if got := lineTexts(query(t, a, "sess", `{feed="desk/logs"}`).Lines); !slices.Equal(got, []string{"new"}) {
			t.Errorf("queried the last hour: %v", got)
		}
		return out
	}
	want := []string{"new", "two days old"}
	if l, d := formats(); l != 1 || d != 1 || !slices.Equal(all(), want) {
		t.Fatalf("before: %d LZ4, %d deflate objects, lines %v", l, d, all())
	}

	compactHolder(t, a)
	after := 2*time.Hour + sharedMargin
	later := time.Now().Add(after + time.Hour)
	if err := ls.cluster.recompactShared(ls, later); err != nil {
		t.Fatal(err)
	}
	compactAt(t, a, now, false) // the old objects go
	if l, d := formats(); l != 0 || d != 2 || len(f.keys()) != 2 || !slices.Equal(all(), want) {
		t.Errorf("after: %d LZ4, %d deflate objects, %d in the bucket, lines %v", l, d, len(f.keys()), all())
	}
	if m := indexCount(t, pg, "SELECT upto FROM _log_recompacted"); m != later.Add(-after).UnixNano() {
		t.Errorf("mark %d", m)
	}
}
