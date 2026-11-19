package unidash

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// testShared, with testPG, keeps the history of servers made by newTestServer and newLogTestServer in PostgreSQL.
var testShared bool

// sharedForTest puts s in a cluster of one with shared storage, holding the rules lease, when testShared is set.
func sharedForTest(t *testing.T, s *Server) {
	t.Helper()
	if !testShared {
		return
	}
	s.st.update(func(st *State) error { st.Cluster.Storage = "shared"; return nil })
	if err := s.startCluster("", "", "http://127.0.0.1:1", "solo", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}); err != nil {
		t.Fatal(err)
	}
	within(t, "the rules lease", func() bool { return s.holds("rules") })
}

var sqliteTableRe = regexp.MustCompile(`(FROM|INTO) ("[^"_][^"]*"|[a-z][a-z0-9-]*)`)

// histSQL is a query on the history, written for SQLite, for db's history: module tables are "unidash/…" in
// PostgreSQL.
func histSQL(db *logDB, query string) string {
	if !db.hist.pg {
		return query
	}
	return sqliteTableRe.ReplaceAllStringFunc(query, func(m string) string {
		kw, name, _ := strings.Cut(m, " ")
		return kw + " " + quote("unidash/"+strings.Trim(name, `"`))
	})
}

// TestPGSharedHistory runs the history tests with the history in PostgreSQL.
func TestPGSharedHistory(t *testing.T) {
	for name, test := range map[string]func(*testing.T){"compaction": TestHistoryCompaction, "off": TestHistoryOff,
		"replay": TestLogDBReplay, "tables": TestLogDBTables, "query": TestQueryHistory, "orgs": TestHistoryOrgs, "keys": TestHistoryKeys} {
		t.Run(name, func(t *testing.T) {
			testPG, testShared = pgURL(t), true
			defer func() { testPG, testShared = "", false }()
			test(t)
		})
	}
}

// historyOf asks n's history API for a feed, as session.
func historyOf(t *testing.T, n *node, session, query string) (int, historyAnswer) {
	t.Helper()
	code, body := n.get(t, "/api/history?"+query, map[string]string{"Cookie": "session=" + session})
	var h historyAnswer
	if code != 200 {
		t.Logf("%s: %d %s", query, code, body)
	} else if err := json.Unmarshal([]byte(body), &h); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return code, h
}

func TestClusterHistoryLocal(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	waitForT(t, "a and b to know each other", func() bool { return a.state("b") == "alive" && b.state("a") == "alive" })
	for _, n := range []*node{a, b} {
		n.s.openLogDB()
		n.s.openLogStore()
		t.Cleanup(func() { n.s.closeLogStore(); n.s.closeLogDB() })
		define(t, n.s, "system", Manifest{Table: Columns{"cpu": "real", "host": "text"}})
	}
	b.s.st.update(func(st *State) error {
		st.Users["ann"] = &User{Modules: []string{"weather"}}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		return nil
	})
	now := time.Now().Unix()
	now -= now % 600
	insert(t, a.s, now, 1200, "pc/system", "system", `{"cpu":5,"host":"pc"}`) // only ever on a
	// desk/system was on a, then moved to b within one 10-minute bucket.
	insert(t, a.s, now, 3000, "desk/system", "system", `{"cpu":10}`)
	insert(t, a.s, now, 2950, "desk/system", "system", `{"cpu":20}`)
	insert(t, b.s, now, 2900, "desk/system", "system", `{"cpu":60}`)

	q := fmt.Sprintf("from=%d&to=%d&points=6", now-3600, now)
	code, h := historyOf(t, b, "sess", "feed=pc/system&"+q)
	if code != 200 || fmt.Sprint(h.Fields) != "[cpu]" || len(h.Points) != 1 || h.Points[0].V["cpu"] != (stat{5, 5, 5, 1}) {
		t.Errorf("a's feed charted from b: %d %+v", code, h)
	}
	code, h = historyOf(t, b, "sess", "feed=desk/system&"+q)
	if code != 200 || len(h.Points) != 1 || h.Points[0].T != now-3000 || h.Points[0].V["cpu"] != (stat{30, 10, 60, 3}) {
		t.Errorf("a feed split across a and b, in one bucket: %d %+v", code, h)
	}
	if code, _ := historyOf(t, b, "ann", "feed=pc/system&"+q); code != 403 {
		t.Errorf("ann may not see system: %d", code)
	}

	query := func(lq, session string) string {
		_, body := b.get(t, fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=600", url.QueryEscape(lq), now-600, now),
			map[string]string{"Cookie": "session=" + session})
		return body
	}
	if body := query(`count_over_time({feed="pc/system"}[1h])`, "sess"); !strings.Contains(body, `"v":1}`) || !strings.Contains(body, `"feed":"pc/system"`) {
		t.Errorf("LogQL over a's history from b: %s", body)
	}
	if body := query(`sum(count_over_time({module="system", agent="desk"}[1h]))`, "sess"); !strings.Contains(body, `"v":3}`) {
		t.Errorf("LogQL over history split across a and b: %s", body)
	}
	if body := query(`min_over_time({feed="desk/system"} | unwrap cpu [1h])`, "sess"); !strings.Contains(body, `"v":10}`) {
		t.Errorf("unwrapping a's rows from b: %s", body)
	}
	if body := query(`count_over_time({feed="pc/system"}[1h])`, "ann"); strings.Contains(body, `"v":`) {
		t.Errorf("ann may not see a's system history through b: %s", body)
	}

	// The module log and availability log of both.
	a.s.moduleStatus(a.s.hub.ensure("desk/system", "system", false), false, "disk full")
	b.s.record(now-10, "desk", true, "")
	a.s.record(now-20, "desk", false, "connection lost")
	code, body := b.get(t, "/api/logs?agent=desk", map[string]string{"Cookie": "session=sess"})
	if code != 200 || !strings.Contains(body, `"text":"disk full"`) || !strings.Contains(body, `"text":"connected"`) || !strings.Contains(body, `"text":"connection lost"`) {
		t.Errorf("desk's log from b: %d %s", code, body)
	}
	code, body = b.get(t, "/api/availability", map[string]string{"Cookie": "session=sess"})
	var av struct {
		Machines []struct {
			Who string
			Up  bool
		}
		Events []availEvent
	}
	json.Unmarshal([]byte(body), &av)
	if code != 200 || len(av.Events) != 2 || av.Events[0].Who != "desk" || !av.Events[0].Up {
		t.Errorf("availability from b: %d %s", code, body)
	}
}

func TestClusterHistoryShared(t *testing.T) {
	fastGossip(t)
	oldFor, oldEvery := leaseFor, leaseEvery
	leaseFor, leaseEvery = time.Second, 100*time.Millisecond
	t.Cleanup(func() { leaseFor, leaseEvery = oldFor, oldEvery })
	u := pgURL(t)
	pg, err := sql.Open("pgx", u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	if _, err := pg.Exec(pgSchema(dashSchema)); err != nil { // as -db makes them; backups copy them
		t.Fatal(err)
	}
	start := func(name, storage string, peers ...string) *node {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		n := newNode(t, name, nodeOpts{pg: db, peers: peers})
		n.s.st.update(func(st *State) error { st.Cluster.Storage = storage; return nil })
		return n
	}
	open := func(n *node) {
		n.s.openLogDB()
		t.Cleanup(n.s.closeLogDB)
	}
	pgCount := func(query string, args ...any) (n int64) {
		if err := pg.QueryRow(pgQuery(query), args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	a := start("a", "shared")
	b := start("b", "shared", a.host())
	open(a)

	// History written by a, read by b; module tables with every type of column, in PostgreSQL.
	define(t, a.s, "pc", Manifest{Table: Columns{"uptime": "int", "status": "text", "temps.cpu": "real", "ok": "bool"},
		Tables: map[string]TableSpec{"disks": {Columns: Columns{"used": "real"}}}})
	f := a.s.hub.ensure("desk/pc", "pc", false)
	f.setKeep(10)
	for _, m := range []string{`{"uptime":5,"status":"up","temps":{"cpu":61.5},"ok":true}`, `{"uptime":7,"ok":false}`, `{"table":"disks","used":12}`} {
		a.s.hub.publish(f, []byte(m))
	}
	a.s.hub.db.Load().flush()
	var types string
	pg.QueryRow(`SELECT string_agg(column_name || ' ' || data_type, ', ' ORDER BY column_name) FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'unidash/pc'`).Scan(&types)
	if types != "feed text, ok smallint, rowid bigint, status text, t bigint, temps.cpu double precision, uptime bigint" {
		t.Errorf("unidash/pc in PostgreSQL: %s", types)
	}
	open(b)
	if b.s.hub.db.Load().module("desk/pc") != "pc" {
		t.Error("b doesn't see the feed a saved")
	}
	now := time.Now().Unix()
	code, h := historyOf(t, b, "sess", fmt.Sprintf("feed=desk/pc&from=%d&to=%d&points=1", now-60, now+1))
	if code != 200 || fmt.Sprint(h.Fields) != "[disks/used temps.cpu uptime]" || len(h.Points) != 1 || h.Points[0].V["uptime"] != (stat{6, 5, 7, 2}) {
		t.Errorf("a.s history read by b: %d %+v", code, h)
	}
	b.s.hub.lookup("desk/pc").setKeep(10)
	b.s.hub.forgetHistory()
	b.s.replay()
	if got := kept(b.s, "desk/pc"); got != `{"ok":true,"status":"up","temps":{"cpu":61.5},"uptime":5} {"ok":false,"uptime":7} {"table":"disks","used":12}` {
		t.Errorf("b refilled desk/pc from PostgreSQL: %s", got)
	}

	// Compaction runs on the rules lease holder only.
	waitForT(t, "one instance to hold the rules lease", func() bool { return a.s.holds("rules") != b.s.holds("rules") })
	holder, other := a, b
	if b.s.holds("rules") {
		holder, other = b, a
	}
	define(t, holder.s, "system", Manifest{Table: Columns{"cpu": "real"}})
	define(t, other.s, "system", Manifest{Table: Columns{"cpu": "real"}})
	now -= now % 300
	insert(t, other.s, now, 10*day, "desk/system", "system", `{"cpu":10}`)
	insert(t, holder.s, now, 10*day-60, "desk/system", "system", `{"cpu":30}`)
	if err := other.s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	if n := pgCount(`SELECT count(*) FROM "unidash/system"`); n != 2 {
		t.Errorf("an instance without the lease compacted: %d rows left", n)
	}
	if err := holder.s.compactHistory(now); err != nil {
		t.Fatal(err)
	}
	var v stat
	pg.QueryRow(`SELECT avg, min, max, n FROM unidash_points WHERE feed = 'desk/system' AND every = 300 AND t = $1`, now-10*day).Scan(&v[0], &v[1], &v[2], &v[3])
	if n := pgCount(`SELECT count(*) FROM "unidash/system"`); n != 0 || v != (stat{20, 10, 30, 2}) {
		t.Errorf("the lease holder's compaction: %d rows left, point %v", n, v)
	}

	// Switching to shared copies an instance's history in, once, merging points; instances doing it at once take turns.
	var nodes []*node
	for i, name := range []string{"c", "d"} {
		n := start(name, "local", a.host())
		open(n)
		define(t, n.s, "system", Manifest{Table: Columns{"cpu": "real", "fan": "int"}})
		insert(t, n.s, now, 60, name+"/system", "system", `{"cpu":1,"fan":900}`)
		n.s.hub.db.Load().sql.Exec(`INSERT INTO _points VALUES ('desk/system', 'cpu', 300, ?, 40, 40, 40, 1)`, now-10*day)
		n.s.hub.db.Load().sql.Exec(`INSERT INTO _feeds VALUES ('desk/system', 'system')`)
		n.s.hub.db.Load().sql.Exec(`INSERT INTO _histkeys VALUES ('probe', 'check')`)
		if i == 0 { // c's db opens on PostgreSQL without copying, so both copy at once below
			n.s.closeLogDB()
			n.s.st.update(func(st *State) error { st.Cluster.Storage = "shared"; return nil })
			db, err := newLogDB(n.s.logDBPath(), &n.s.rules, n.s.historyPG())
			if err != nil {
				t.Fatal(err)
			}
			n.s.hub.db.Store(db)
		}
		nodes = append(nodes, n)
	}
	c, d := nodes[0], nodes[1]
	d.s.st.update(func(st *State) error { st.Cluster.Storage = "shared"; return nil })
	var wg sync.WaitGroup
	wg.Go(func() { c.s.moveHistory(c.s.hub.db.Load()) })
	wg.Go(d.s.applyHistoryStorage)
	wg.Wait()
	moved := func() string {
		pg.QueryRow(`SELECT avg, min, max, n FROM unidash_points WHERE feed = 'desk/system' AND every = 300 AND t = $1`, now-10*day).Scan(&v[0], &v[1], &v[2], &v[3])
		return fmt.Sprint(pgCount(`SELECT count(*) FROM "unidash/system" WHERE fan = 900`), pgCount(`SELECT count(*) FROM unidash_history_moved WHERE instance IN ('c', 'd')`),
			pgCount(`SELECT count(*) FROM unidash_feeds WHERE feed IN ('c/system', 'd/system')`), v)
	}
	if got := moved(); got != "2 2 2 [30 10 40 4]" || !d.s.hub.db.Load().hist.pg {
		t.Errorf("rows with fan 900, instances moved, feeds, desk's point: %s; d in PostgreSQL: %v", got, d.s.hub.db.Load().hist.pg)
	}
	if n := pgCount(`SELECT count(*) FROM unidash_histkeys WHERE module = 'probe' AND keys = 'check'`); n != 1 {
		t.Errorf("the history keys should have moved too: %d", n)
	}
	// Back to local and to shared again: nothing is copied twice.
	d.s.st.update(func(st *State) error { st.Cluster.Storage = "local"; return nil })
	d.s.applyHistoryStorage()
	if d.s.hub.db.Load().hist.pg {
		t.Error("d's history should be back in logdb.sqlite")
	}
	d.s.st.update(func(st *State) error { st.Cluster.Storage = "shared"; return nil })
	d.s.applyHistoryStorage()
	if got := moved(); got != "2 2 2 [30 10 40 4]" {
		t.Errorf("after switching again: %s", got)
	}

	// A backup and its restore leave the history in PostgreSQL alone.
	bk, err := d.s.backup("manual")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.s.restore(filepath.Join(d.s.backupDir(), bk.Name), false); err != nil {
		t.Fatal(err)
	}
	if got := moved(); got != "2 2 2 [30 10 40 4]" || !d.s.hub.db.Load().hist.pg {
		t.Errorf("after a restore: %s, d in PostgreSQL: %v", got, d.s.hub.db.Load().hist.pg)
	}
}
