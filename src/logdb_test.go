package unidash

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newTestServer makes a server on a fresh data directory with a "logs" module that keeps 3
// messages and saves n (text), i (int) and pad (text).
func newTestServer(t *testing.T) *Server {
	t.Helper()
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	logs := &Module{ID: "logs", Manifest: Manifest{Keep: 3, Table: Columns{"n": "text", "i": "int", "pad": "text"}}}
	s := newServer(t.Context(), st, map[string]*Module{"logs": logs}, "")
	sharedForTest(t, s)
	return s
}

// kept returns the messages a feed keeps, separated by spaces.
func kept(s *Server, id string) string {
	f := s.hub.lookup(id)
	if f == nil {
		return "no feed"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.msgs {
		out = append(out, string(f.payload(m)))
	}
	return strings.Join(out, " ")
}

// count runs a query returning one number on the history, its tables named as in SQLite.
func count(t *testing.T, s *Server, query string, args ...any) int64 {
	t.Helper()
	var n int64
	db := s.hub.db.Load()
	if err := db.hist.QueryRow(histSQL(db, query), args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// define gives a module tables, as its manifest would.
func define(t *testing.T, s *Server, module string, m Manifest) {
	t.Helper()
	if err := m.check(module); err != nil {
		t.Fatal(err)
	}
	if err := s.hub.db.Load().define(module, &m); err != nil {
		t.Fatal(err)
	}
}

// insert puts a message straight into the log database, as if it came age seconds before now.
func insert(t *testing.T, s *Server, now, age int64, feed, mod, msg string) {
	t.Helper()
	db := s.hub.db.Load()
	recs, err := db.rows(mod, []byte(msg))
	if len(recs) == 0 || err != nil {
		t.Fatalf("%s: %v", msg, err)
	}
	for _, r := range recs {
		r.args[0], r.args[1] = (now-age)*1e9, feed
	}
	if err := db.write(recs); err != nil {
		t.Fatal(err)
	}
}

func TestLogDBReplay(t *testing.T) {
	s := newTestServer(t)
	s.openLogDB()
	logs := s.hub.ensure("pc/logs", "logs", false)
	logs.setKeep(3)
	plain := s.hub.ensure("server/plain", "plain", false) // no table: shown, not saved
	plain.setKeep(1000)
	for i := range 5 {
		s.hub.publish(logs, fmt.Appendf(nil, `{"n":"%d","extra":"not a column"}`, i))
		s.hub.publish(plain, fmt.Appendf(nil, `{"n":%d}`, i))
	}
	s.closeLogDB()
	s.hub.publish(logs, []byte(`{"n":"after close"}`))

	s2 := newServer(t.Context(), s.st, s.modules(), "")
	sharedForTest(t, s2)
	s2.openLogDB()
	defer s2.closeLogDB()
	if got, want := kept(s2, "pc/logs"), `{"n":"2"} {"n":"3"} {"n":"4"}`; got != want {
		t.Errorf("pc/logs: got %s, want %s (rebuilt from the columns)", got, want)
	}
	if got := kept(s2, "server/plain"); got != "no feed" {
		t.Errorf("a module without a table saves nothing: %s", got)
	}
	if f := s2.hub.lookup("pc/logs"); !f.off || f.keep != 3 {
		t.Errorf("pc/logs: off %v keep %d, want an offline agent feed keeping 3", f.off, f.keep)
	}
	if n := count(t, s2, "SELECT count(*) FROM logs"); n != 5 {
		t.Errorf("%d rows saved, want 5: every message, none after closing", n)
	}
}

func TestLogDBTables(t *testing.T) {
	s := newTestServer(t)
	s.openLogDB()
	defer s.closeLogDB()
	db := s.hub.db.Load()
	define(t, s, "pc", Manifest{
		Table:  Columns{"uptime": "int", "status": "text", "temps.cpu": "real", "load.0": "real", "load.1": "real", "ok": "bool"},
		Tables: map[string]TableSpec{"disks": {Columns: Columns{"name": "text", "used": "real"}}},
	})
	f := s.hub.ensure("desk/pc", "pc", false)
	f.setKeep(10)
	ok := []string{
		`{"uptime":5,"status":"up","temps":{"cpu":61.5,"gpu":40},"load":[0.5,1],"ok":true}`,
		`{"uptime":6.0}`, // a whole number is an int, however it's written; the rest stay empty
		`{"table":"disks","name":"nvme0","used":12}`,
		`{"status":null,"temps":{"cpu":62}}`,
	}
	for _, m := range ok {
		if err := db.append(f, []byte(m)); err != nil {
			t.Errorf("%s: %v", m, err)
		}
	}
	for _, m := range []string{`{"uptime":"n/a"}`, `{"uptime":1.5}`, `{"temps":{"cpu":"hot"}}`, `{"ok":1}`, `"plain text"`, `[1]`} {
		if err := db.append(f, []byte(m)); err == nil {
			t.Errorf("%s should be refused", m)
		}
	}
	db.flush()
	if n := count(t, s, `SELECT count(*) FROM pc`); n != 3 {
		t.Errorf("%d rows in pc, want 3", n)
	}
	if n := count(t, s, `SELECT count(*) FROM pc WHERE uptime IS NULL AND status IS NULL AND "temps.cpu" = 62`); n != 1 {
		t.Error("missing and null fields should be NULL")
	}
	if n := count(t, s, `SELECT count(*) FROM "pc/disks" WHERE name = 'nvme0' AND used = 12`); n != 1 {
		t.Error(`a message naming a table in "table" goes there`)
	}

	// The feed says why a message wasn't saved, until one is.
	s.hub.publish(f, []byte(`{"uptime":"n/a"}`))
	if f.err != `not saved: uptime must be int, not "n/a"` {
		t.Errorf("feed error: %q", f.err)
	}
	s.hub.publish(f, []byte(`{"uptime":7}`))
	if f.err != "" {
		t.Errorf("a message saved should clear the error: %q", f.err)
	}

	// Replay rebuilds messages from all tables, nested as they came, oldest first.
	s.closeLogDB()
	s2 := newServer(t.Context(), s.st, s.modules(), "")
	sharedForTest(t, s2)
	s2.openLogDB()
	defer s2.closeLogDB()
	s2.hub.lookup("desk/pc").setKeep(10)
	s2.hub.forgetHistory()
	s2.replay()
	want := `{"load":[0.5,1],"ok":true,"status":"up","temps":{"cpu":61.5},"uptime":5} {"uptime":6} ` +
		`{"name":"nvme0","table":"disks","used":12} {"temps":{"cpu":62}} {"uptime":7}`
	if got := kept(s2, "desk/pc"); got != want {
		t.Errorf("replay:\n got %s\nwant %s", got, want)
	}

	// A new version adds a column, keeps one no longer declared, and changes a type.
	db = s2.hub.db.Load()
	define(t, s2, "pc", Manifest{Table: Columns{"uptime": "real", "status": "text", "fan": "int"}})
	td := db.tablesOf("pc")
	cols := map[string]string{}
	for _, x := range td {
		if x.extra == "" {
			for i, c := range x.cols {
				cols[c] = x.types[i]
			}
		}
	}
	if cols["fan"] != "int" || cols["uptime"] != "real" || cols["temps.cpu"] != "real" {
		t.Errorf("columns after the update: %v", cols)
	}
	if n := count(t, s2, "SELECT count(*) FROM pc WHERE uptime IS NOT NULL"); n != 0 {
		t.Errorf("the retyped column should have lost its values: %d left", n)
	}
	if n := count(t, s2, `SELECT count(*) FROM pc WHERE "temps.cpu" IS NOT NULL`); n != 2 {
		t.Errorf("other columns keep theirs: %d", n)
	}
	if err := db.append(s2.hub.lookup("desk/pc"), []byte(`{"uptime":1.5,"fan":900}`)); err != nil {
		t.Error(err)
	}

	for _, bad := range []Manifest{{Table: Columns{"t": "int"}}, {Table: Columns{"x": "float"}}, {Table: Columns{`a"b`: "int"}},
		{Tables: map[string]TableSpec{"Bad-Name": {Columns: Columns{"x": "int"}}}}, {Table: Columns{"table": "text"}, Tables: map[string]TableSpec{"x": {Columns: Columns{"y": "int"}}}}} {
		if bad.check("pc") == nil {
			t.Errorf("manifest %+v should be refused", bad)
		}
	}
}

// TestShippedTables checks that the modules in ./modules load, and that messages like theirs fit
// their tables.
func TestShippedTables(t *testing.T) {
	mods := loadModules(modulesRepo(t))
	s := newTestServer(t)
	s.setModules(mods, nil)
	s.openLogDB()
	defer s.closeLogDB()
	db := s.hub.db.Load()
	for mod, msg := range map[string]string{
		"system": `{"host":"desk","cpu":4.9,"mem":16.9,"memUsed":10754684,"memTotal":63331916,"disk":30.1,"diskUsed":293796916,` +
			`"diskTotal":974049280,"load":[1.48,1.48,1.23],"uptime":16016,"temps":{"gpu":48.0,"disk":73.8,"cpu":54.6},` +
			`"procs":512,"threads":2400,"users":2,"memory":{"available":50248577024,"cached":50260590592},"swap":{"used":0,"use":0}}`,
		"weather": `{"place":"Berlin","forecast":{"current_units":{"temperature_2m":"°C"},"current":{"time":"2026-11-09T12:00",` +
			`"temperature_2m":8.4,"apparent_temperature":5.1,"relative_humidity_2m":81,"weather_code":3,"wind_speed_10m":12.2,"is_day":1},` +
			`"daily":{"time":["2026-11-09"],"weather_code":[3],"temperature_2m_max":[9.1],"temperature_2m_min":[2.0]}}}`,
		"power": `{"online":true,"state":"on","since":1,"for":5,"ips":["192.168.1.5/24"]}`,
	} {
		if mods[mod] == nil {
			t.Fatalf("module %s didn't load", mod)
		}
		recs, err := db.rows(mod, []byte(msg))
		if len(recs) == 0 || err != nil {
			t.Errorf("%s: %v", mod, err)
			continue
		}
		filled := 0
		for _, v := range recs[0].args[2:] {
			if v != nil {
				filled++
			}
		}
		if filled != len(recs[0].td.cols) {
			t.Errorf("%s: %d of %d columns filled", mod, filled, len(recs[0].td.cols))
		}
	}
}

// TestShippedLogs reads a journal entry with the logs module as shipped.
func TestShippedLogs(t *testing.T) {
	m := loadModules(modulesRepo(t))["logs"]
	if m == nil || m.Logs == nil {
		t.Fatal("the logs module didn't load as a log module")
	}
	l := m.Logs.parse([]byte(`{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1731150000000000","PRIORITY":"6","SYSLOG_IDENTIFIER":"sshd",`+
		`"MESSAGE":"Accepted publickey","_SYSTEMD_UNIT":"sshd.service"}`), time.Now().UnixNano(), 1000)
	if len(l) != 1 || l[0].line != "Accepted publickey" || l[0].ts != 1731150000e9 || l[0].labels["level"] != "info" ||
		l[0].labels["unit"] != "sshd.service" || l[0].labels["identifier"] != "sshd" {
		t.Errorf("%+v", l)
	}
}

func TestLogDBOldFormat(t *testing.T) {
	s := newTestServer(t)
	db, err := openSQLite(s.logDBPath(), "CREATE TABLE messages (t INTEGER, feed TEXT, module TEXT, data BLOB)")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	s.openLogDB()
	if s.hub.db.Load() != nil {
		t.Error("a log database from before module tables should be refused")
	}
}

func TestLogDBRetention(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const limit = 8 << 20
	s.rules.Store(&Rules{MaxKeep: 16 << 20, MaxLogDB: limit})
	s.openLogDB()
	f := s.hub.ensure("pc/logs", "logs", false)
	pad := strings.Repeat("x", 1000)
	const n = 30_000 // about 30 MB
	db := s.hub.db.Load()
	for i := range n {
		db.append(f, fmt.Appendf(nil, `{"i":%d,"pad":"%s"}`, i, pad))
	}
	db.flush()
	if db.used() < 3*limit {
		t.Fatalf("only %d bytes written", db.used())
	}
	if err := s.compactHistory(time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if used := db.used(); used > limit {
		t.Errorf("the database uses %d bytes, more than its 8 MiB limit", used)
	}
	if count(t, s, "SELECT count(*) FROM _points WHERE every = 300 AND field = 'i'") == 0 {
		t.Error("the pushed-out rows' numbers should be kept as 5-minute points")
	}
	// What's left is an unbroken run of the newest messages.
	rows, err := db.sql.Query("SELECT i FROM logs ORDER BY t, rowid")
	if err != nil {
		t.Fatal(err)
	}
	var left []int
	for rows.Next() {
		var x int
		rows.Scan(&x)
		left = append(left, x)
	}
	rows.Close()
	for i, x := range left {
		if x != n-len(left)+i {
			t.Fatalf("row %d of %d is number %d", i, len(left), x)
		}
	}
	if len(left) < 5000 || len(left) == n {
		t.Errorf("%d of %d rows kept", len(left), n)
	}
	s.closeLogDB()
}

// TestLogDBThroughput appends from several goroutines for a moment and checks nothing was lost.
func TestLogDBThroughput(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.rules.Store(&Rules{MaxKeep: 16 << 20}) // no size limit, so every message stays to be counted
	s.openLogDB()
	msg := []byte(`{"t":"2026-11-08T12:00:00Z","unit":"sshd.service","host":"desk","i":42,"n":"` + strings.Repeat("x", 150) + `"}`)
	var sent atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	db := s.hub.db.Load()
	for g := range 8 {
		f := s.hub.ensure(fmt.Sprintf("pc%d/logs", g), "logs", false)
		wg.Go(func() {
			for time.Since(start) < 300*time.Millisecond {
				for range 100 {
					db.append(f, msg)
				}
				sent.Add(100)
			}
		})
	}
	wg.Wait()
	db.flush()
	took := time.Since(start)
	n := sent.Load()
	t.Logf("saved %d messages (%d MB) in %v: %.0f messages/s", n, n*int64(len(msg))/1e6, took.Round(time.Millisecond), float64(n)/took.Seconds())
	if got := count(t, s, "SELECT count(*) FROM logs"); got != n {
		t.Fatalf("%d rows saved, want %d", got, n)
	}
	s.closeLogDB()
}
