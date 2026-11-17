package unidash

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var journalSpec = &LogSpec{Line: "MESSAGE", Level: "PRIORITY", Time: "__REALTIME_TIMESTAMP",
	Labels: map[string]string{"unit": "_SYSTEMD_UNIT", "identifier": "SYSLOG_IDENTIFIER"}}

func TestLogParse(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC).UnixNano()
	one := func(sp *LogSpec, msg string) parsedLine {
		t.Helper()
		l := sp.parse([]byte(msg), now, 20)
		if len(l) != 1 {
			t.Fatalf("%s: %d lines", msg, len(l))
		}
		return l[0]
	}
	l := one(journalSpec, `{"__REALTIME_TIMESTAMP":"1731150000000000","PRIORITY":"3","SYSLOG_IDENTIFIER":"sshd","MESSAGE":"Failed password","_SYSTEMD_UNIT":"sshd.service","_PID":"12"}`)
	if l.line != "Failed password" || l.ts != 1731150000e9 || l.labels["level"] != "error" || l.labels["unit"] != "sshd.service" || l.labels["identifier"] != "sshd" || l.fields != nil {
		t.Errorf("journal: %+v", l)
	}
	def := &LogSpec{Labels: map[string]string{"container": ""}, Fields: []string{"*"}}
	l = one(def, `{"ts":"2026-11-14T11:59:00Z","line":"started","level":"WARNING","labels":{"container":"web","pod":"x"},"fields":{"req":7},"user":"ann"}`)
	if l.ts != now-60e9 || l.labels["level"] != "warn" || l.labels["container"] != "web" || len(l.labels) != 2 {
		t.Errorf("entry: %+v", l)
	}
	var f map[string]any
	json.Unmarshal(l.fields, &f)
	if f["pod"] != "x" || f["req"] != float64(7) || f["user"] != "ann" || len(f) != 3 {
		t.Errorf("fields: %s", l.fields) // an undeclared label, the fields, and every other key
	}
	if l := one(def, `plain text with ERROR in it and more than twenty bytes`); l.line != "plain text with ERRO…" || l.labels["level"] != "error" || l.ts != now {
		t.Errorf("text: %+v", l)
	}
	if l := one(def, `{"msg":"no line key","ts":1731150000123}`); l.line != `{"msg":"no line key","ts":1731150000123}`[:20]+"…" || l.ts != 1731150000123e6 {
		t.Errorf("no line: %+v", l)
	}
	if l := one(def, `{"line":"x","ts":"2099-01-01T00:00:00Z"}`); l.ts != now+int64(futureLog) {
		t.Errorf("a time far ahead is held to now plus a little: %d", l.ts-now)
	}
	if l := one(def, `{"line":"x","labels":{"container":"`+strings.Repeat("c", 129)+`"}}`); l.labels["container"] != "" || !strings.Contains(string(l.fields), "ccc") {
		t.Errorf("a label too long goes to the fields: %+v %s", l.labels, l.fields)
	}
	if l := def.parse([]byte(`{"lines":[{"line":"a"},{"line":"b","level":"d"},"c"]}`), now, 0); len(l) != 3 || l[1].labels["level"] != "debug" || l[2].line != "c" {
		t.Errorf("batch: %+v", l)
	}
	for in, want := range map[string]string{"0": "critical", "4": "warn", "6": "info", "notice": "info", "E": "error", "Verbose": "trace", "audit": "unknown", "": ""} {
		if got := normLevel(in); got != want {
			t.Errorf("normLevel(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"level=warn msg=x": "warn", `{"level": "debug"}`: "debug", "[INFO] up": "info",
		"2026-11-14 FATAL disk": "critical", "no error here": "unknown", "Error: lowercase start": "unknown"} {
		if got := detectLevel(in); got != want {
			t.Errorf("detectLevel(%q) = %q, want %q", in, got, want)
		}
	}
	for _, v := range []any{json.Number("1731150000"), json.Number("1731150000.5"), "1731150000000000", json.Number("1731150000000"),
		json.Number("1731150000000000000"), "2024-11-09T11:00:00Z"} {
		if got, ok := parseLogTime(v); !ok || got < 1731150000e9 || got > 1731150000e9+5e8 {
			t.Errorf("parseLogTime(%v) = %d", v, got)
		}
	}
	if _, ok := parseLogTime("yesterday"); ok {
		t.Error("read a time from yesterday")
	}
}

func TestLogSpecCheck(t *testing.T) {
	for _, bad := range []Manifest{
		{Logs: &LogSpec{}, Table: Columns{"a": "text"}},
		{Logs: &LogSpec{Labels: map[string]string{"Bad": ""}}},
		{Logs: &LogSpec{Labels: map[string]string{"level": ""}}},
	} {
		if bad.check("x") == nil {
			t.Errorf("accepted %+v", bad.Logs)
		}
	}
	if m := (Manifest{Logs: journalSpec}); m.check("logs") != nil {
		t.Error("refused the journal's spec")
	}
}

// newLogTestServer makes a server whose "logs" module writes logs as the journal module does.
func newLogTestServer(t *testing.T, dir string) *Server {
	t.Helper()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	logs := &Module{ID: "logs", Manifest: Manifest{Keep: 3, Logs: journalSpec}}
	s := newServer(t.Context(), st, map[string]*Module{"logs": logs}, "")
	sharedForTest(t, s)
	s.openLogDB()
	s.openLogStore()
	return s
}

func journal(sec int64, prio, unit, msg string) []byte {
	b, _ := json.Marshal(map[string]string{"__REALTIME_TIMESTAMP": fmt.Sprint(sec * 1e6), "PRIORITY": prio, "_SYSTEMD_UNIT": unit, "MESSAGE": msg})
	return b
}

func TestLogStore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	now := time.Now().Unix()
	f := s.hub.ensure("desk/logs", "logs", false)
	f.setKeep(3)
	for i := range 5 {
		s.hub.publish(f, journal(now-int64(10-i), "6", "a.service", fmt.Sprint("line ", i)))
	}
	s.hub.publish(f, journal(now-5, "3", "b.service", "broke"))
	s.hub.publish(f, journal(now-5, "3", "b.service", "broke")) // the same line again
	if got := kept(s, "desk/logs"); !strings.Contains(got, `"line":"broke","level":"error","labels":{"unit":"b.service"}`) || strings.Count(got, `"ts"`) != 3 {
		t.Errorf("widgets get lines in one shape: %s", got)
	}
	ls := s.hub.logs.Load()
	ls.sync()
	var streams, head int64
	ls.sql.QueryRow("SELECT count(*) FROM streams").Scan(&streams)
	if logged := walLines(t, ls.path); streams != 2 || len(logged) != 6 {
		t.Errorf("%d streams and %d lines in the log, want 2 and 6 (the repeat dropped)", streams, len(logged))
	}
	var labels int64
	ls.sql.QueryRow("SELECT count(*) FROM stream_labels WHERE name = 'agent' AND value = 'desk'").Scan(&labels)
	if labels != 2 {
		t.Errorf("%d streams labeled agent=desk", labels)
	}

	// After a restart the head comes back from disk, and the feed keeps its newest lines.
	s.closeLogStore()
	s.closeLogDB()
	s.st.lock.Close()
	s = newLogTestServer(t, dir)
	ls = s.hub.logs.Load()
	if got := kept(s, "desk/logs"); !strings.HasPrefix(got, `{"ts"`) || !strings.Contains(got, `"line":"line 4"`) || !strings.Contains(got, "broke") || strings.Count(got, `"ts"`) != 3 {
		t.Errorf("replayed: %s", got)
	}

	// Heads become chunks; lines read back the same, oldest first.
	ls.flushDue(true)
	var chunks int64
	ls.sql.QueryRow("SELECT count(*) FROM head").Scan(&head)
	ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&chunks)
	if head != 0 || chunks != 2 {
		t.Errorf("after flushing: %d head rows, %d chunks", head, chunks)
	}
	lines, err := ls.recent("desk/logs", 100)
	if err != nil || len(lines) != 6 || lines[0].line != "line 0" || lines[5].line != "broke" || lines[5].labels["unit"] != "b.service" {
		t.Errorf("recent: %v %+v", err, lines)
	}

	// Retention: old chunks go, then streams left empty for an hour.
	ls.retain(now+40*86400, func(string, string) int64 { return 30 * 86400 })
	ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&chunks)
	if chunks != 0 {
		t.Errorf("%d chunks left past their time", chunks)
	}
	ls.mu.Lock()
	for _, st := range ls.byID {
		st.last = time.Now().Add(-2 * time.Hour)
	}
	ls.mu.Unlock()
	ls.retain(now, func(string, string) int64 { return 0 })
	ls.sql.QueryRow("SELECT count(*) FROM streams").Scan(&streams)
	if streams != 0 || len(ls.feeds()) != 0 {
		t.Errorf("%d streams left with no lines", streams)
	}
	s.closeLogStore()
	s.closeLogDB()
}

func TestLogStoreLimits(t *testing.T) {
	t.Parallel()
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	r := *s.rule()
	r.MaxStreams, r.LogDurability = 2, "fast"
	s.rules.Store(&r)
	f := s.hub.ensure("desk/logs", "logs", false)
	for i := range 4 {
		s.hub.publish(f, journal(time.Now().Unix(), "6", fmt.Sprint("u", i), "x"))
	}
	f.mu.Lock()
	status := f.err
	f.mu.Unlock()
	if status != "over 2 label combinations: lines with new ones are saved with their labels as fields" {
		t.Errorf("status: %q", status)
	}
	ls := s.hub.logs.Load()
	ls.sync()
	if _, err := os.Stat(walDir(ls.path)); !os.IsNotExist(err) {
		t.Errorf("fast durability wrote a log: %v", err)
	}
	lines, _ := ls.recent("desk/logs", 10)
	if len(lines) != 4 || !slices.ContainsFunc(lines, func(l parsedLine) bool { return string(l.fields) == `{"unit":"u3"}` && len(l.labels) == 1 }) {
		t.Errorf("lines over the limit keep their labels as fields: %+v", lines)
	}
	// Closing with fast durability writes the heads as chunks, so a clean stop loses nothing.
	s.closeLogStore()
	ls2, err := newLogStore(s.logStorePath(), &s.rules)
	if err != nil {
		t.Fatal(err)
	}
	defer ls2.close()
	if lines, _ := ls2.recent("desk/logs", 10); len(lines) != 4 {
		t.Errorf("%d lines after a clean stop, want 4", len(lines))
	}

	// The lines-a-second limit slows a feed down rather than dropping lines.
	g, start := &rateGate{}, time.Now()
	for range 4 {
		g.wait(100, 1000) // the first second's worth is free
	}
	g.wait(1100, 1000)
	if d := time.Since(start); d < 400*time.Millisecond || d > 2*time.Second {
		t.Errorf("1500 lines at 1000 a second, the first second's worth free, took %s", d)
	}
}

func TestLogStoreSizeLimit(t *testing.T) {
	t.Parallel()
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now().Unix()
	rnd := rand.New(rand.NewPCG(1, 2))
	for c := range 20 { // 20 chunks of lines that hardly compress
		for i := range 50 {
			b := make([]byte, 200)
			for j := range b {
				b[j] = byte(rnd.Uint32())
			}
			s.hub.publish(f, journal(now-int64(1000-c*50-i), "6", "a", fmt.Sprintf("%x", b)))
		}
		ls.sync()
		ls.flushDue(true)
	}
	used := ls.used()
	r := *s.rule()
	r.MaxLogStore = used / 2
	s.rules.Store(&r)
	if err := ls.retain(now, func(string, string) int64 { return 0 }); err != nil {
		t.Fatal(err)
	}
	if ls.used() > used/2 {
		t.Errorf("used %d of a %d limit", ls.used(), used/2)
	}
	lines, _ := ls.recent("desk/logs", 2000)
	if len(lines) == 0 || len(lines) >= 1000 {
		t.Fatalf("%d lines left", len(lines))
	}
	if first := lines[0].ts; first < (now-1000+500)*1e9 { // the oldest went first
		t.Errorf("oldest kept line is %d s old", now-first/1e9)
	}
}

func TestLogTableMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := &Module{ID: "logs", Manifest: Manifest{Keep: 3, Table: Columns{"MESSAGE": "text", "PRIORITY": "text", "_SYSTEMD_UNIT": "text"}}}
	s := newServer(t.Context(), st, map[string]*Module{"logs": old}, "")
	s.openLogDB()
	now := time.Now().Unix()
	insert(t, s, now, 60, "desk/logs", "logs", `{"MESSAGE":"from before","PRIORITY":"4","_SYSTEMD_UNIT":"x.service"}`)
	s.closeLogDB()
	st.lock.Close()

	s = newLogTestServer(t, dir) // the module now writes logs
	defer s.closeLogDB()
	defer s.closeLogStore()
	if tabs := s.hub.db.Load().tablesOf("logs"); len(tabs) != 0 {
		t.Errorf("old table still there: %v", tabs)
	}
	lines, _ := s.hub.logs.Load().recent("desk/logs", 10)
	if len(lines) != 1 || lines[0].line != "from before" || lines[0].labels["level"] != "warn" || lines[0].labels["unit"] != "x.service" || lines[0].ts/1e9 != now-60 {
		t.Errorf("moved: %+v", lines)
	}
}

func TestSpool(t *testing.T) {
	dir := t.TempDir()
	sp, err := newSpool(dir, 1<<20) // files of 128 KB
	if err != nil {
		t.Fatal(err)
	}
	frame := func(i int) []byte {
		return fmt.Appendf(nil, "logs\t{\"line\":\"%05d %s\"}\n", i, strings.Repeat("x", 1000))
	}
	num := func(f []byte) string { return string(f[14:19]) }
	for i := range 300 {
		sp.push(frame(i))
	}
	// Sent in order, in batches, across files.
	var got []string
	var ends []spoolPos
	for {
		fr, en, err := sp.take(64 << 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(fr) == 0 {
			break
		}
		for _, f := range fr {
			got = append(got, num(f))
		}
		ends = append(ends, en...)
	}
	if len(got) != 300 || got[0] != "00000" || got[299] != "00299" || !slices.IsSorted(got) || len(sp.segs) < 3 {
		t.Fatalf("took %d lines from %d files: %v…", len(got), len(sp.segs), got[:3])
	}
	// The server confirms 150; a new session starts again from the 151st.
	sp.confirm(ends[149])
	sp.rewind()
	fr, _, _ := sp.take(1500)
	if len(fr) == 0 || num(fr[0]) != "00150" {
		t.Errorf("after confirming 150, sending goes on from %s", num(fr[0]))
	}
	files := len(sp.segs)
	// A restarted agent starts from what was confirmed (spool.pos), and a torn last line is cut.
	sp.cur.Write([]byte("logs\t{\"line\":\"torn")) // a crash in the middle of a line
	sp.cur.Close()
	sp2, err := newSpool(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	fr, _, _ = sp2.take(1 << 30)
	if len(fr) != 150 || num(fr[0]) != "00150" || num(fr[149]) != "00299" || len(sp2.segs) > files {
		t.Errorf("after a restart: %d lines from %s", len(fr), num(fr[0]))
	}
	sp2.push(frame(300))
	fr, _, _ = sp2.take(1 << 30)
	if len(fr) != 1 || num(fr[0]) != "00300" {
		t.Errorf("a line after the torn one: %q", fr)
	}
	// Over the limit, the oldest files go and their unconfirmed lines count as dropped.
	small, _ := newSpool(t.TempDir(), 512<<10) // files of 64 KB
	for i := range 1000 {
		small.push(frame(i))
	}
	if small.total > 512<<10 || small.dropped == 0 {
		t.Errorf("%d bytes kept, %d dropped", small.total, small.dropped)
	}
	fr, _, _ = small.take(1 << 30)
	if len(fr) == 0 || num(fr[len(fr)-1]) != "00999" || num(fr[0]) == "00000" {
		t.Errorf("kept the newest: %d lines, %s to %s", len(fr), num(fr[0]), num(fr[len(fr)-1]))
	}
	// The old spool's file names (spool-0, spool-1) are read as the first files.
	old := t.TempDir()
	os.WriteFile(filepath.Join(old, "spool-0"), frame(1), 0o600)
	os.WriteFile(filepath.Join(old, "spool-1"), frame(2), 0o600)
	sp3, _ := newSpool(old, 1<<20)
	if fr, _, _ := sp3.take(1 << 30); len(fr) != 2 || num(fr[0]) != "00001" {
		t.Errorf("old files: %q", fr)
	}
}

func TestStampLog(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{
		`{"line":"a"}`:              `{"ts":"2026-11-14T12:00:00Z","line":"a"}`,
		`{}`:                        `{"ts":"2026-11-14T12:00:00Z"}`,
		`{"line":"a","ts":1}`:       `{"line":"a","ts":1}`,
		`plain text`:                `{"line":"plain text","ts":"2026-11-14T12:00:00Z"}`,
		`{"lines":[{"line":"a"}]}`:  `{"lines":[{"line":"a"}]}`,
		`"quoted text"`:             `{"line":"quoted text","ts":"2026-11-14T12:00:00Z"}`,
		`{not json`:                 `{"line":"{not json","ts":"2026-11-14T12:00:00Z"}`,
		`{"line":"a","x":{"ts":1}}`: `{"ts":"2026-11-14T12:00:00Z","line":"a","x":{"ts":1}}`,
	} {
		if got := string(stampLog([]byte(in), &LogSpec{}, now)); got != want {
			t.Errorf("stampLog(%s) = %s, want %s", in, got, want)
		}
	}
	if got := string(stampLog([]byte(`{"MESSAGE":"m"}`), journalSpec, now)); got != `{"__REALTIME_TIMESTAMP":"2026-11-14T12:00:00Z","MESSAGE":"m"}` {
		t.Errorf("journal: %s", got)
	}
	var v map[string]any
	if json.Unmarshal(stampLog([]byte("tab\there \"quoted\""), &LogSpec{}, now), &v) != nil || v["line"] != "tab\there \"quoted\"" {
		t.Errorf("text is quoted: %v", v)
	}
}

func TestLogStoreConcurrent(t *testing.T) {
	t.Parallel()
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	var n atomic.Int64
	done := make(chan bool)
	for w := range 4 {
		go func() {
			f := s.hub.ensure(fmt.Sprintf("m%d/logs", w), "logs", false)
			for i := range 2000 {
				s.hub.publish(f, journal(time.Now().Unix(), fmt.Sprint(i%8), fmt.Sprint("u", i%5), fmt.Sprint(w, " ", i)))
				n.Add(1)
			}
			done <- true
		}()
	}
	ls := s.hub.logs.Load()
	for range 4 {
		ls.flushDue(true)
		<-done
	}
	ls.sync()
	ls.flushDue(true)
	total := 0
	for w := range 4 {
		lines, err := ls.recent(fmt.Sprintf("m%d/logs", w), 10_000)
		if err != nil {
			t.Fatal(err)
		}
		total += len(lines)
	}
	if total != 8000 {
		t.Errorf("%d of 8000 lines read back", total)
	}
}

func TestLogScan(t *testing.T) {
	t.Parallel()
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/logs", "logs", false)
	base := time.Now().Unix() - 1000
	// Two units, interleaved, written as several chunks (some out of order) and a head.
	for round, secs := range [][]int64{{1, 3, 5}, {2, 4, 6}, {10, 7, 9}} {
		for _, sec := range secs {
			s.hub.publish(f, journal(base+sec, "6", fmt.Sprint("u", sec%2), fmt.Sprint(sec)))
		}
		ls.sync()
		if round < 2 {
			ls.flushDue(true)
		}
	}
	all := ls.streamsWhere(func(l map[string]string) bool { return l["feed"] == "desk/logs" })
	if len(all) != 2 {
		t.Fatalf("%d streams", len(all))
	}
	read := func(from, to int64, backward bool, stop int) string {
		var got []string
		ls.lines(t.Context(), all, (base+from)*1e9, (base+to)*1e9, backward, func(_ *logStream, e *logEntry) bool {
			got = append(got, e.line)
			return len(got) != stop
		})
		return strings.Join(got, " ")
	}
	if got := read(0, 100, false, -1); got != "1 2 3 4 5 6 7 9 10" {
		t.Errorf("forward: %s", got)
	}
	if got := read(0, 100, true, 4); got != "10 9 7 6" {
		t.Errorf("backward, first 4: %s", got)
	}
	if got := read(3, 7, false, -1); got != "3 4 5 6" {
		t.Errorf("from 3 up to 7: %s", got)
	}
	odd := ls.streamsWhere(func(l map[string]string) bool { return l["unit"] == "u1" })
	var got []string
	ls.lines(t.Context(), odd, 0, (base+100)*1e9, false, func(_ *logStream, e *logEntry) bool { got = append(got, e.line); return true })
	if strings.Join(got, " ") != "1 3 5 7 9" {
		t.Errorf("one stream: %v", got)
	}
}

func TestLogTailAndDelete(t *testing.T) {
	t.Parallel()
	s := newLogTestServer(t, t.TempDir())
	defer s.closeLogDB()
	defer s.closeLogStore()
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/logs", "logs", false)
	tl, stop := ls.tail(func(st *logStream) bool { return st.labels["unit"] == "b" })
	base := time.Now().Unix() - 100
	for i := range 6 {
		s.hub.publish(f, journal(base+int64(i), "6", []string{"a", "b"}[i%2], fmt.Sprint("password=hunter", i)))
	}
	stop()
	var tailed []string
	for l := range tl.ch {
		tailed = append(tailed, l.e.line)
	}
	if strings.Join(tailed, " ") != "password=hunter1 password=hunter3 password=hunter5" {
		t.Errorf("tailed: %v", tailed)
	}
	ls.sync()
	ls.flushDue(true)                                                 // some in chunks...
	s.hub.publish(f, journal(base+10, "6", "a", "password=hunter10")) // ...and one in a head
	ls.sync()
	all := ls.streamsWhere(func(map[string]string) bool { return true })
	n, err := ls.deleteLines(t.Context(), all, (base+2)*1e9, (base+20)*1e9, func(line string) bool { return strings.Contains(line, "hunter") })
	if err != nil || n != 5 {
		t.Errorf("deleted %d: %v", n, err)
	}
	lines, _ := ls.recent("desk/logs", 100)
	if len(lines) != 2 || lines[0].line != "password=hunter0" || lines[1].line != "password=hunter1" {
		t.Errorf("left: %+v", lines)
	}
	var head int64
	ls.sql.QueryRow("SELECT count(*) FROM head").Scan(&head)
	if head != 0 {
		t.Errorf("%d head rows left", head)
	}
}

// TestLogDeleteWaiting deletes a line still waiting to be written to the log (nobody waits for
// it, so it waits up to a second): the committer mustn't write it anyway (it came back after a
// restart, and flushing then crashed).
func TestLogDeleteWaiting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/logs", "logs", false)
	s.hub.publish(f, journal(time.Now().Unix(), "6", "a", "secret=1"))
	n, err := ls.deleteLines(t.Context(), ls.streamsWhere(func(map[string]string) bool { return true }), 0, math.MaxInt64, nil)
	if err != nil || n != 1 {
		t.Fatalf("deleted %d: %v", n, err)
	}
	s.hub.publish(f, journal(time.Now().Unix(), "6", "a", "fine"))
	ls.sync()
	ls.flushDue(true)
	s.closeLogStore()
	s.closeLogDB()
	s.st.lock.Close()
	s = newLogTestServer(t, dir)
	defer s.closeLogDB()
	defer s.closeLogStore()
	lines, _ := s.hub.logs.Load().recent("desk/logs", 10)
	if len(lines) != 1 || lines[0].line != "fine" {
		t.Errorf("after a restart: %+v", lines)
	}
}

func TestAckQueue(t *testing.T) {
	var q ackQueue
	for _, seq := range []int64{5, 0, 7, 9} { // 0: nothing new to save in that message
		q.add(seq)
	}
	for _, c := range []struct {
		committed, want int64
		news            bool
	}{{4, 0, false}, {5, 2, true}, {5, 2, false}, {8, 3, true}, {100, 4, true}} {
		if n, news := q.ready(c.committed); n != c.want || news != c.news {
			t.Errorf("committed %d: %d %v, want %d %v", c.committed, n, news, c.want, c.news)
		}
	}
}

// TestLogRepeatAfterCleanStop sends lines again after a clean stop wrote them as chunks, as an
// agent does with lines the server hadn't confirmed yet: they're kept once.
func TestLogRepeatAfterCleanStop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := newLogTestServer(t, dir)
	f := s.hub.ensure("desk/logs", "logs", false)
	now := time.Now().Unix()
	for i := range 3 {
		s.hub.publish(f, journal(now+int64(i), "6", "a", fmt.Sprint("line ", i)))
	}
	s.closeLogStore() // writes the head as chunks
	s.closeLogDB()
	s.st.lock.Close()
	s = newLogTestServer(t, dir)
	defer s.closeLogDB()
	defer s.closeLogStore()
	f = s.hub.ensure("desk/logs", "logs", false)
	for i := range 4 {
		s.hub.publish(f, journal(now+int64(i), "6", "a", fmt.Sprint("line ", i)))
	}
	lines, _ := s.hub.logs.Load().recent("desk/logs", 10)
	if len(lines) != 4 {
		t.Errorf("%d lines, want 4: %+v", len(lines), lines)
	}
}
