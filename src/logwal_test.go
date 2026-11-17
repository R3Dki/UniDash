package unidash

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// openTestLogStore opens a store at path with the server profile's rules and the durability given.
func openTestLogStore(t *testing.T, path, durability string) *logStore {
	t.Helper()
	rules := new(atomic.Pointer[Rules])
	r := defaultRules
	r.LogDurability = durability
	rules.Store(&r)
	ls, err := newLogStore(path, rules)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ls.close)
	return ls
}

// testLines are lines "<prefix><i>" of a stream unit, dated base+i seconds, for i in [from, to).
func testLines(unit, prefix string, from, to int) []parsedLine {
	base := time.Now().Add(-time.Hour).Unix()
	var out []parsedLine
	for i := from; i < to; i++ {
		out = append(out, parsedLine{labels: map[string]string{"unit": unit, "level": "info"}, ts: (base + int64(i)) * 1e9, line: fmt.Sprint(prefix, i)})
	}
	return out
}

func appendTest(t *testing.T, ls *logStore, lines []parsedLine) int64 {
	t.Helper()
	seq, err := ls.appendLocal(1, "desk/logs", "logs", lines, 0)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// storedLines is every line of the store, read as a query does, sorted; repeats stay, to be caught.
func storedLines(t *testing.T, ls *logStore) []string {
	t.Helper()
	var out []string
	err := ls.lines(t.Context(), ls.streamsWhere(func(map[string]string) bool { return true }), 0, math.MaxInt64, false, func(_ *logStream, e *logEntry) bool {
		out = append(out, e.line)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func wantLines(t *testing.T, what string, got []string, want ...[]parsedLine) {
	t.Helper()
	var w []string
	for _, ls := range want {
		for _, l := range ls {
			w = append(w, l.line)
		}
	}
	slices.Sort(w)
	if !slices.Equal(got, w) {
		t.Errorf("%s: %d lines %v, want %d", what, len(got), got, len(w))
	}
}

// crashCopy copies a store's files as a crash would leave them, into a new folder, and returns the copy's path. The
// store must be quiet (nothing appended since a sync); fmu holds its writer meanwhile.
func crashCopy(t *testing.T, ls *logStore) string {
	t.Helper()
	ls.fmu.Lock()
	defer ls.fmu.Unlock()
	return copyStore(t, ls)
}

// copyStore is crashCopy for a caller holding fmu.
func copyStore(t *testing.T, ls *logStore) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "logs.sqlite")
	for _, ext := range []string{"", "-wal"} {
		if err := copyFile(ls.path+ext, path+ext); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if err := copyTree(walDir(ls.path), walDir(path)); err != nil {
		t.Fatal(err)
	}
	return path
}

// walLines is the lines a start would read back from the store's log, read from a copy of it.
func walLines(t *testing.T, path string) []string {
	t.Helper()
	out, err := loggedLines(t.TempDir(), path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func loggedLines(tmp, path string) ([]string, error) {
	dir := filepath.Join(tmp, "copy.wal")
	if err := copyTree(walDir(path), dir); err != nil {
		return nil, err
	}
	w, err := openWAL(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	w.replay(func(*logStream) {}, func(_ int64, e logEntry) { out = append(out, e.line) }, func(int64) {})
	return out, nil
}

func walSegments(t *testing.T, path string) []string {
	t.Helper()
	ents, _ := os.ReadDir(walDir(path))
	var out []string
	for _, e := range ents {
		out = append(out, filepath.Join(walDir(path), e.Name()))
	}
	return out
}

// TestLogWALCrash crashes a store at each point of a line's way from the log into a chunk: read back, the lines are
// all there, once, however often it's read back.
func TestLogWALCrash(t *testing.T) {
	old := walSegment
	t.Cleanup(func() { walSegment = old })
	walSegment = 300 // a few records a segment
	ls := openTestLogStore(t, filepath.Join(t.TempDir(), "logs.sqlite"), "safe")
	a, b := testLines("a", "a", 0, 100), testLines("b", "b", 0, 50)
	for i := 0; i < 100; i += 10 { // a record each
		appendTest(t, ls, a[i:i+10])
		ls.sync()
	}
	appendTest(t, ls, b)
	ls.sync()
	if n := len(walSegments(t, ls.path)); n < 3 {
		t.Fatalf("%d segments", n)
	}

	// In the log only, read back twice: the second start crashes before anything happened.
	c := openTestLogStore(t, crashCopy(t, ls), "safe")
	wantLines(t, "read back", storedLines(t, c), a, b)
	c.sync()
	c = openTestLogStore(t, crashCopy(t, c), "safe")
	wantLines(t, "read back twice", storedLines(t, c), a, b)
	if c.nextSeq != ls.nextSeq {
		t.Errorf("seqs go on from %d, not %d", c.nextSeq, ls.nextSeq)
	}

	// Some deleted, then all in chunks while the log still has them: a crash before the segments go.
	drop := func(l string) bool { return l < "b2" } // b0, b1, b10…b19
	if n, err := ls.deleteLines(t.Context(), ls.streamsWhere(func(l map[string]string) bool { return l["unit"] == "b" }), 0, math.MaxInt64, drop); err != nil || n != 12 {
		t.Fatalf("deleted %d: %v", n, err)
	}
	b = slices.DeleteFunc(b, func(l parsedLine) bool { return drop(l.line) })
	ls.sync()
	ls.fmu.Lock() // the writer mustn't trim the log before the copy
	ls.flushDueLocked(true)
	var chunks int64
	ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&chunks)
	logged := walLines(t, ls.path)
	path := copyStore(t, ls)
	ls.fmu.Unlock()
	if chunks != 2 || len(logged) != 150 {
		t.Fatalf("%d chunks, %d lines in the log", chunks, len(logged))
	}
	c = openTestLogStore(t, path, "safe")
	wantLines(t, "in chunks and the log", storedLines(t, c), a, b)

	// The segments gone: a crash after.
	ls.fmu.Lock()
	ls.trimWAL()
	ls.fmu.Unlock()
	if segs := walSegments(t, ls.path); len(segs) > 1 {
		t.Errorf("segments left: %v", segs) // the open one, if it isn't full
	}
	more := testLines("a", "c", 0, 5)
	appendTest(t, ls, more)
	ls.sync()
	c = openTestLogStore(t, crashCopy(t, ls), "safe")
	wantLines(t, "after the segments went", storedLines(t, c), a, b, more)
	if got := walLines(t, ls.path); len(got) != 5 {
		t.Errorf("the log holds %v", got)
	}

	// A clean stop leaves no log.
	ls.close()
	if _, err := os.Stat(walDir(ls.path)); !os.IsNotExist(err) {
		t.Errorf("the log after a clean stop: %v", err)
	}
	c = openTestLogStore(t, ls.path, "safe")
	wantLines(t, "after a clean stop", storedLines(t, c), a, b, more)
}

// TestLogWALDamage reads back a log whose last record a crash cut short, one with a bad checksum, and one damaged in
// an older segment.
func TestLogWALDamage(t *testing.T) {
	old := walSegment
	t.Cleanup(func() { walSegment = old })
	walSegment = 1 // a segment a record
	ls := openTestLogStore(t, filepath.Join(t.TempDir(), "logs.sqlite"), "safe")
	var batches [][]parsedLine
	for i := range 4 {
		batches = append(batches, testLines("a", "a", i*10, i*10+10))
		appendTest(t, ls, batches[i])
		ls.sync()
	}
	segs := walSegments(t, ls.path)
	if len(segs) != 4 {
		t.Fatalf("segments %v", segs)
	}
	damage := func(seg int, fn func(b []byte) []byte) *logStore {
		t.Helper()
		path := crashCopy(t, ls)
		name := walSegments(t, path)[seg]
		b, _ := os.ReadFile(name)
		os.WriteFile(name, fn(b), 0o600)
		return openTestLogStore(t, path, "safe")
	}

	// Cut short: the last batch wasn't answered, and goes. The file is cut, so it reads whole from then on.
	c := damage(3, func(b []byte) []byte { return b[:len(b)-5] })
	wantLines(t, "a last record cut short", storedLines(t, c), batches[:3]...)
	more := testLines("a", "b", 0, 3)
	appendTest(t, c, more)
	c.sync()
	c2 := openTestLogStore(t, crashCopy(t, c), "safe")
	wantLines(t, "cut, then more", storedLines(t, c2), append(batches[:3:3], more)...)

	// A bad checksum in the last segment: the rest of it goes.
	c = damage(3, func(b []byte) []byte { b[len(b)-3] ^= 1; return b })
	wantLines(t, "a bad checksum at the end", storedLines(t, c), batches[:3]...)

	// Only a header: removed.
	c = damage(3, func(b []byte) []byte { return b[:4] })
	wantLines(t, "a segment cut in its header", storedLines(t, c), batches[:3]...)

	// Damage in an older segment: that segment's lines are lost, and the others read.
	c = damage(1, func(b []byte) []byte { b[len(walMagic)+10] ^= 0xff; return b })
	wantLines(t, "an older segment damaged", storedLines(t, c), batches[0], batches[2], batches[3])
}

// TestLogHeadTableMigration opens a store a version before the log left lines in its head table: they're read,
// moved into the log, and out of the table.
func TestLogHeadTableMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs.sqlite")
	schema := strings.Replace(logSchema, "CREATE TABLE IF NOT EXISTS chunked (stream INTEGER PRIMARY KEY, seq INTEGER NOT NULL);", "", 1)
	db, err := openSQLite(path, schema)
	if err != nil {
		t.Fatal(err)
	}
	labels := `{"agent":"desk","feed":"desk/logs","level":"info","module":"logs","unit":"a"}`
	db.Exec("INSERT INTO streams (id, org, feed, module, labels) VALUES (7, 1, 'desk/logs', 'logs', ?)", labels)
	old := testLines("a", "old", 0, 5)
	for i, l := range old {
		db.Exec("INSERT INTO head (seq, stream, t, entry) VALUES (?, 7, ?, ?)", 100+i, l.ts, appendEntry(nil, &logEntry{line: l.line}))
	}
	db.Close()

	ls := openTestLogStore(t, path, "safe")
	wantLines(t, "the head table's lines", storedLines(t, ls), old)
	var head int64
	ls.sql.QueryRow("SELECT count(*) FROM head").Scan(&head)
	if got := walLines(t, path); head != 0 || len(got) != 5 {
		t.Errorf("%d rows left in the head table, the log has %v", head, got)
	}
	if seq := appendTest(t, ls, testLines("a", "new", 0, 1)); seq != 105 {
		t.Errorf("a new line's seq: %d, want 105", seq)
	}
	ls.sync()
	c := openTestLogStore(t, crashCopy(t, ls), "safe")
	wantLines(t, "after a crash", storedLines(t, c), old, testLines("a", "new", 0, 1))
	ls.close()
	c = openTestLogStore(t, path, "safe")
	wantLines(t, "after a clean stop", storedLines(t, c), old, testLines("a", "new", 0, 1))
}

// TestLogSnapshotHeads snapshots a store with lines not in chunks yet: the copy has them in its head table, once,
// even a line a flush put in a chunk as well.
func TestLogSnapshotHeads(t *testing.T) {
	ls := openTestLogStore(t, filepath.Join(t.TempDir(), "logs.sqlite"), "safe")
	chunked, headed := testLines("a", "c", 0, 20), testLines("a", "h", 0, 20)
	appendTest(t, ls, chunked)
	ls.sync()
	ls.flushDue(true)
	appendTest(t, ls, headed)
	ls.sync()
	dst := filepath.Join(t.TempDir(), "logs.sqlite")
	if err := ls.snapshot(dst); err != nil {
		t.Fatal(err)
	}
	c := openTestLogStore(t, dst, "safe")
	wantLines(t, "the snapshot", storedLines(t, c), chunked, headed)

	// A line both in a chunk and in the head table (a flush between copying the heads and logs.sqlite) comes once.
	dst2 := filepath.Join(t.TempDir(), "logs.sqlite")
	if err := ls.snapshot(dst2); err != nil {
		t.Fatal(err)
	}
	db, err := openSQLite(dst2, logSchema)
	if err != nil {
		t.Fatal(err)
	}
	var seq, stream, ts int64
	var entry []byte
	db.QueryRow("SELECT seq, stream, t, entry FROM head ORDER BY seq LIMIT 1").Scan(&seq, &stream, &ts, &entry)
	db.Exec("INSERT INTO head (seq, stream, t, entry) VALUES (?, ?, ?, ?)", seq-20, stream, ts-1e9, appendEntry(nil, &logEntry{line: "c19"}))
	db.Close()
	c = openTestLogStore(t, dst2, "safe")
	wantLines(t, "a line in a chunk and the head table", storedLines(t, c), chunked, headed)
}

// TestLogWALCarry keeps one quiet stream's line while a busy one's lines go into chunks: past walMin the quiet line
// is written again and the old segments go, and a crash reads it back once.
func TestLogWALCarry(t *testing.T) {
	oldSeg, oldMin := walSegment, walMin
	t.Cleanup(func() { walSegment, walMin = oldSeg, oldMin })
	walSegment, walMin = 4<<10, 0 // past twice the memory for recent lines (1 MB)
	ls := openTestLogStore(t, filepath.Join(t.TempDir(), "logs.sqlite"), "safe")
	r := *ls.rules.Load()
	r.MaxLogMemory = 1 << 20
	ls.rules.Store(&r)
	quiet := testLines("q", "q", 0, 1)
	appendTest(t, ls, quiet)
	var busy []parsedLine
	for i := range 40 { // about 2.6 MB of lines in the log
		lines := testLines("b", strings.Repeat("x", 600)+"-", i*100, i*100+100)
		busy = append(busy, lines...)
		appendTest(t, ls, lines)
		ls.sync()
		ls.fmu.Lock()
		ls.flush(ls.streamsWhere(func(l map[string]string) bool { return l["unit"] == "b" })[0])
		ls.trimWAL()
		ls.fmu.Unlock()
	}
	if size := ls.wal.size(); size > 2<<20+128<<10 { // the limit and a record

		t.Errorf("the log is %d bytes", size)
	}
	if got := walLines(t, ls.path); !slices.Contains(got, "q0") {
		t.Errorf("the quiet line isn't in the log: %d lines", len(got))
	}
	c := openTestLogStore(t, crashCopy(t, ls), "safe")
	wantLines(t, "after carrying", storedLines(t, c), quiet, busy)
}

// TestLogGroupCommit pushes from many senders at once while each fsync takes a while: every push is answered only
// once its lines are on disk, and pushes waiting at the same time share a sync.
func TestLogGroupCommit(t *testing.T) {
	var syncs atomic.Int64
	t.Cleanup(func() { walSync = (*os.File).Sync })
	walSync = func(f *os.File) error {
		time.Sleep(5 * time.Millisecond)
		syncs.Add(1)
		return f.Sync()
	}
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	s := newServer(t.Context(), st, nil, "")
	s.openLogDB()
	s.openLogStore()
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "test", User: "admin", Scope: "full"}
		return nil
	})
	ls := s.hub.logs.Load()
	push := s.pushHandler("loki")
	const senders, pushes = 16, 5
	var wg sync.WaitGroup
	var mu sync.Mutex
	var missing []string
	for g := range senders {
		wg.Go(func() {
			for p := range pushes {
				line := fmt.Sprintf("sender %d push %d", g, p)
				body := fmt.Sprintf(`{"streams":[{"stream":{"job":"j%d"},"values":[["%d",%q]]}]}`, g, time.Now().UnixNano(), line)
				req := httptest.NewRequest("POST", "/loki/api/v1/push", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.SetBasicAuth("x", "udt_push")
				w := httptest.NewRecorder()
				push(w, req)
				if w.Code != 204 {
					t.Errorf("push: %d %s", w.Code, w.Body)
					return
				}
				// Answered: on disk already. The log is read from a copy, which a record being written may end.
				if logged, err := loggedLines(t.TempDir(), ls.path); err != nil || !slices.Contains(logged, line) {
					mu.Lock()
					missing = append(missing, line)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if len(missing) > 0 {
		t.Errorf("answered before on disk: %v", missing)
	}
	if n := syncs.Load(); n >= senders*pushes {
		t.Errorf("%d syncs for %d pushes", n, senders*pushes)
	}
	t.Logf("%d syncs for %d pushes", syncs.Load(), senders*pushes)

	// An agent's lines: nobody waits for them, so they're in the log within a second, a sync for all (two if a
	// second's tick falls between them).
	before := syncs.Load()
	var seq int64
	for i := range 5 {
		seq = appendTest(t, ls, testLines("g", fmt.Sprint("g", i, "-"), 0, 3))
	}
	time.Sleep(1500 * time.Millisecond)
	if ls.committed.Load() < seq || syncs.Load()-before > 2 {
		t.Errorf("lines nobody waits for: committed %d of %d, %d syncs", ls.committed.Load(), seq, syncs.Load()-before)
	}

	// With "fast", nothing is synced, and a push doesn't wait.
	r := *s.rule()
	r.LogDurability = "fast"
	s.rules.Store(&r)
	before = syncs.Load()
	if err := ls.waitSaved(context.Background(), math.MaxInt64); err != nil {
		t.Errorf("fast waited: %v", err)
	}
	appendTest(t, ls, testLines("f", "f", 0, 10))
	ls.sync()
	if syncs.Load() != before {
		t.Error("fast durability synced the log")
	}
}

// TestLogFlushWindow queries while lines come and heads become chunks as fast as they can: a query never misses a
// line that was in before it began, and never sees one twice.
func TestLogFlushWindow(t *testing.T) {
	ls := openTestLogStore(t, filepath.Join(t.TempDir(), "logs.sqlite"), "safe")
	var in atomic.Int64 // lines 0 to in-1 are in
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i += 10 {
			select {
			case <-stop:
				return
			default:
			}
			for _, unit := range []string{"a", "b", "c"} {
				lines := testLines(unit, unit, i, i+10)
				seq, err := ls.appendLocal(1, "desk/logs", "logs", lines, 0)
				if err == nil {
					err = ls.waitCommitted(t.Context(), seq) // as a push does: in the log at once, so flushes can take them
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
			in.Store(int64(i + 10))
			time.Sleep(time.Millisecond)
		}
	})
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			ls.flushDue(true)
			time.Sleep(time.Millisecond)
		}
	})
	all := func(map[string]string) bool { return true }
	deadline := time.Now().Add(2 * time.Second)
	queries := 0
	for ; time.Now().Before(deadline) || queries < 20; queries++ {
		n := int(in.Load())
		seen := map[string]bool{}
		err := ls.lines(t.Context(), ls.streamsWhere(all), 0, math.MaxInt64, queries%2 == 0, func(_ *logStream, e *logEntry) bool {
			if seen[e.line] {
				t.Fatalf("query %d: %s twice", queries, e.line)
			}
			seen[e.line] = true
			return true
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, unit := range []string{"a", "b", "c"} {
			for i := range n {
				if l := fmt.Sprint(unit, i); !seen[l] {
					t.Fatalf("query %d: %s missing (%d lines in before it began)", queries, l, 3*n)
				}
			}
		}
	}
	close(stop)
	wg.Wait()
	var chunks int64
	ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&chunks)
	t.Logf("%d queries, %d lines, %d chunks", queries, 3*in.Load(), chunks)
	if chunks < 10 {
		t.Errorf("only %d chunks: the flushes didn't race the queries", chunks)
	}
}

// Flushes checkpoint logs.sqlite's WAL themselves, after their commits instead of in them (under wmu), so it stays
// short however many chunks they write. With "fast" nothing else checkpoints it here.
func TestLogCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs.sqlite")
	ls := openTestLogStore(t, path, "fast")
	most, want := int64(0), 0
	for round := range 24 {
		var lines []parsedLine
		for i := range 4000 { // 1 MB of hex, which LZ4 can't make much smaller
			lines = append(lines, parsedLine{labels: map[string]string{"unit": "u"}, ts: time.Now().UnixNano() + int64(i), line: fmt.Sprint(round, " ", randHex(250))})
		}
		appendTest(t, ls, lines)
		want += len(lines)
		ls.flushDue(true)
		if fi, err := os.Stat(path + "-wal"); err == nil {
			most = max(most, fi.Size())
		}
	}
	var written, n int64
	ls.sql.QueryRow("SELECT sum(length(data)), sum(lines) FROM chunks").Scan(&written, &n)
	if n != int64(want) || written < 12<<20 || most > 8<<20 {
		t.Errorf("%d of %d lines in %d MB of chunks; the WAL reached %d MB", n, want, written>>20, most>>20)
	}
}

// TestLogChunkAge cuts a head by the age rule with "safe", at 15 minutes at most with "fast", and a quiet one after
// a third of it.
func TestLogChunkAge(t *testing.T) {
	ls := openTestLogStore(t, filepath.Join(t.TempDir(), "logs.sqlite"), "safe")
	appendTest(t, ls, testLines("a", "a", 0, 3))
	ls.sync()
	chunks := func() (n int64) {
		ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&n)
		return n
	}
	age := func(since, last time.Duration) {
		ls.mu.Lock()
		for _, s := range ls.byID {
			s.since, s.last = time.Now().Add(-since), time.Now().Add(-last)
		}
		ls.mu.Unlock()
	}
	age(20*time.Minute, time.Minute) // under the server profile's hour
	ls.flushDue(false)
	if n := chunks(); n != 0 {
		t.Errorf("safe: a 20-minute head cut: %d chunks", n)
	}
	age(20*time.Minute, 21*time.Minute) // quiet for over a third of it
	ls.flushDue(false)
	if n := chunks(); n != 1 {
		t.Errorf("safe: a quiet head not cut: %d chunks", n)
	}
	r := *ls.rules.Load()
	r.LogDurability = "fast"
	ls.rules.Store(&r)
	appendTest(t, ls, testLines("a", "b", 0, 3))
	ls.sync()
	age(16*time.Minute, time.Minute)
	ls.flushDue(false)
	if n := chunks(); n != 2 {
		t.Errorf("fast: a 16-minute head not cut: %d chunks", n)
	}
	for _, bad := range []int64{0, 59, 24*3600 + 1} {
		r := defaultRules
		r.LogChunkAge = bad
		if r.check() == nil {
			t.Errorf("chunk age %d accepted", bad)
		}
	}
	for name, p := range logProfiles {
		p.MaxMessage = 1 << 20
		if err := p.check(); err != nil {
			t.Errorf("profile %s: %v", name, err)
		}
	}
	// Rules saved before the chunk age take their profile's.
	if st, err := parseState([]byte(`{"rules":{"profile":"small","maxLogMemory":33554432}}`)); err != nil || st.Rules.LogChunkAge != 1800 {
		t.Errorf("an older state's small profile: %d %v", st.Rules.LogChunkAge, err)
	}
	if st, _ := parseState([]byte(`{"rules":{"profile":"small","logChunkAge":600}}`)); st.Rules.LogChunkAge != 600 {
		t.Errorf("a saved chunk age: %d", st.Rules.LogChunkAge)
	}
}

// How long chunks stay fast is a rule: 0 to 7 days, a profile's, and rules saved before it take their profile's.
func TestLogFastForRule(t *testing.T) {
	for v, ok := range map[int64]bool{-1: false, 0: true, 3600: true, 7 * 86400: true, 7*86400 + 1: false} {
		r := defaultRules
		r.LogFastFor = v
		if err := r.check(); (err == nil) != ok {
			t.Errorf("fast for %d s: %v", v, err)
		}
	}
	for state, want := range map[string]int64{
		`{"rules":{"profile":"small","logChunkAge":600}}`: 3600, // saved before the rule
		`{"rules":{"profile":"cluster"}}`:                 6 * 3600,
		`{"rules":{"profile":"server","logFastFor":0}}`:   0,
		`{}`: 7200,
	} {
		if st, err := parseState([]byte(state)); err != nil || st.Rules.LogFastFor != want {
			t.Errorf("%s: fast for %d s, want %d (%v)", state, st.Rules.LogFastFor, want, err)
		}
	}
}

// BenchmarkPushToStore pushes Loki JSON batches of about 1000 lines over 64 streams through the push handler,
// GOMAXPROCS at once, until every line is as safe as the durability promises: with "safe" on disk, with "fast"
// counted (written once compressed).
func BenchmarkPushToStore(b *testing.B) {
	for _, durability := range []string{"safe", "fast"} {
		b.Run(durability, func(b *testing.B) {
			var syncs atomic.Int64
			defer func() { walSync = (*os.File).Sync }()
			walSync = func(f *os.File) error { syncs.Add(1); return f.Sync() }
			st, err := openStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer st.lock.Close()
			s := newServer(b.Context(), st, nil, "")
			s.openLogDB()
			s.openLogStore()
			defer s.closeLogDB()
			defer s.closeLogStore()
			r := *s.rule()
			r.LogDurability, r.MaxLogRate, r.MaxStreams = durability, 0, 100_000
			s.rules.Store(&r)
			s.st.update(func(st *State) error {
				st.Users["admin"] = &User{Admin: true}
				st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "bench", User: "admin", Scope: "full"}
				return nil
			})
			push := s.pushHandler("loki")
			var n atomic.Int64
			body := func() []byte {
				var sb strings.Builder
				sb.WriteString(`{"streams":[`)
				const per = 1000 / 64
				base, now := n.Add(64*per)-64*per, time.Now().UnixNano()
				for st := range 64 {
					if st > 0 {
						sb.WriteByte(',')
					}
					fmt.Fprintf(&sb, `{"stream":{"job":"bench","host":"h%d","service_name":"s%d"},"values":[`, st%8, st)
					for i := range per {
						if i > 0 {
							sb.WriteByte(',')
						}
						fmt.Fprintf(&sb, `["%d","GET /api/v1/items/%d?user=%x status=200 bytes=%d took=%dms request_id=%016x%016x"]`,
							now+int64(i), base+int64(st*per+i), base*7+int64(i), 100+i, i%50, base, st*1000+i)
					}
					sb.WriteString("]}")
				}
				sb.WriteString("]}")
				return []byte(sb.String())
			}
			b.SetParallelism(max(1, 16/runtime.GOMAXPROCS(0))) // 16 senders, as scripts/bench has
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					req := httptest.NewRequest("POST", "/loki/api/v1/push", bytes.NewReader(body()))
					req.Header.Set("Content-Type", "application/json")
					req.SetBasicAuth("x", "udt_push")
					w := httptest.NewRecorder()
					push(w, req)
					if w.Code != 204 {
						b.Errorf("push: %d %s", w.Code, w.Body)
					}
				}
			})
			s.hub.logs.Load().sync()
			b.StopTimer()
			b.ReportMetric(float64(n.Load())/b.Elapsed().Seconds(), "lines/s")
			b.ReportMetric(float64(syncs.Load()), "syncs")
		})
	}
}

// BenchmarkQueryDuringFlush times queries of one stream while a round of flushes writes 256 heads of 2000 lines as
// chunks: the longest a query waited, and the round's time.
func BenchmarkQueryDuringFlush(b *testing.B) {
	rules := new(atomic.Pointer[Rules])
	r := defaultRules
	r.MaxLogMemory, r.LogChunk = 4<<30, 64<<20
	rules.Store(&r)
	ls, err := newLogStore(filepath.Join(b.TempDir(), "logs.sqlite"), rules)
	if err != nil {
		b.Fatal(err)
	}
	defer ls.close()
	var worst, round time.Duration
	queries := 0
	for op := range b.N {
		b.StopTimer()
		base := time.Now().Add(-time.Hour).UnixNano()
		for st := range 256 {
			lines := make([]parsedLine, 2000)
			for i := range lines {
				lines[i] = parsedLine{labels: map[string]string{"unit": fmt.Sprint("u", st), "level": "info"}, ts: base + int64(op*2000+i)*1e6,
					line: fmt.Sprintf("GET /api/v1/items/%d?user=%x status=200 bytes=%d request_id=%016x%016x", i, st*i, i*7, op, st*100000+i)}
			}
			ls.appendLocal(1, "desk/logs", "logs", lines, 0)
		}
		ls.sync()
		one := ls.streamsWhere(func(l map[string]string) bool { return l["unit"] == "u7" })
		b.StartTimer()
		start := time.Now()
		done := make(chan struct{})
		go func() { ls.flushDue(true); close(done) }()
		for running := true; running; {
			select {
			case <-done:
				running = false
			default:
			}
			t := time.Now()
			n := 0
			ls.lines(context.Background(), one, 0, math.MaxInt64, true, func(*logStream, *logEntry) bool { n++; return n < 100 })
			worst = max(worst, time.Since(t))
			queries++
		}
		round += time.Since(start)
	}
	b.ReportMetric(float64(worst.Microseconds())/1000, "worst-query-ms")
	b.ReportMetric(float64(round.Milliseconds())/float64(b.N), "flush-ms")
	b.ReportMetric(float64(queries)/float64(b.N), "queries/flush")
}
