package unidash

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// sharedSetup shortens the cluster's timings and leases, and stops the instances' own rounds after their first so
// tests run them; covered held chunks go at the next round. It returns the test database's URL, a connection to it,
// and a bucket (newTestS3).
func sharedSetup(t *testing.T) (string, *sql.DB, *fakeS3) {
	t.Helper()
	u := pgURL(t)
	fastGossip(t)
	noStreamCache(t)
	oldFor, oldEvery, oldShared, oldDelay := leaseFor, leaseEvery, sharedEvery, coverDelay
	leaseFor, leaseEvery, sharedEvery, coverDelay = time.Second, 100*time.Millisecond, time.Hour, 0
	t.Cleanup(func() { leaseFor, leaseEvery, sharedEvery, coverDelay = oldFor, oldEvery, oldShared, oldDelay })
	pg, err := sql.Open("pgx", u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	return u, pg, newTestS3(t)
}

// sharedLogNode is logNode with its storage setting, its own connection to the database at u, and the bucket f.
func sharedLogNode(t *testing.T, name, u string, f *fakeS3, storage string, o nodeOpts) *node {
	t.Helper()
	db, err := sql.Open("pgx", u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	o.pg = db
	n := newNode(t, name, o)
	n.s.st.update(func(st *State) error {
		st.Cluster.Replicas, st.Cluster.Storage, st.ObjStore = 2, storage, f.settings()
		st.History.Logs = 86400
		st.Users["viewer"] = &User{Modules: []string{"logs"}}
		st.Logins[hashToken("vsess")] = &Login{User: "viewer"}
		return nil
	})
	n.s.openLogStore()
	for _, id := range []string{"logs", "other"} {
		n.s.hub.logs.Load().define(id, &Manifest{Logs: journalSpec})
	}
	t.Cleanup(func() {
		n.stop()
		n.s.closeLogStore()
	})
	return n
}

func indexCount(t *testing.T, pg *sql.DB, query string) (n int64) {
	t.Helper()
	if err := pg.QueryRow(pgQuery(query)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// sharedUp is clusterUp for instances on shared storage, and waits until each one's loop has done its first round, at
// start: the next is sharedEvery away, so meanwhile only the test's own settle uploads, with every member alive.
func sharedUp(t *testing.T, nodes ...*node) {
	t.Helper()
	clusterUp(t, nodes...)
	waitForT(t, "the first shared rounds", func() bool {
		for _, n := range nodes {
			if n.s.hub.logs.Load().cluster.sh.looped.Load() == 0 {
				return false
			}
		}
		return true
	})
}

// settle runs two upload rounds on each of nodes, as their loops would: owners upload, then every instance drops the
// held chunks the index covers.
func settle(t *testing.T, nodes ...*node) {
	t.Helper()
	for range 2 {
		for _, n := range nodes {
			ls := n.s.hub.logs.Load()
			ls.cluster.moveLogs(ls) // its loop did at start: quietly done
			if err := ls.cluster.uploadShared(ls); err != nil {
				t.Fatalf("%s: %v", n.s.cluster.name, err)
			}
		}
	}
}

// stored counts the lines in the chunks the index lists, read through n's cache.
func stored(t *testing.T, n *node, pg *sql.DB) map[string]int {
	t.Helper()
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
	out := map[string]int{}
	for _, k := range keys {
		data, err := n.s.hub.logs.Load().objectData(t.Context(), k)
		if err != nil {
			t.Fatal(err)
		}
		entries, _ := decodeChunk(data)
		for _, e := range entries {
			out[e.line]++
		}
	}
	return out
}

// heldCount is how many held chunks n has.
func heldCount(n *node) (k int) {
	n.s.hub.logs.Load().sql.QueryRow("SELECT count(*) FROM chunks").Scan(&k)
	return k
}

// writer is the instance that wrote the one chunk of the stream whose unit is unit.
func writer(t *testing.T, pg *sql.DB, unit string) (w string) {
	t.Helper()
	err := pg.QueryRow(pgQuery("SELECT c.writer FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE s.labels LIKE $1"), "%"+unit+"%").Scan(&w)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// appendTo adds lines of desk/logs to some instances alone, as a quorum write that missed the others would.
func appendTo(t *testing.T, msgs [][]byte, nodes ...*node) {
	t.Helper()
	var lines []parsedLine
	for _, m := range msgs {
		lines = append(lines, journalSpec.parse(m, time.Now().UnixNano(), 0)...)
	}
	for _, n := range nodes {
		ls := n.s.hub.logs.Load()
		if _, err := ls.appendLocal(1, "desk/logs", "logs", lines, 0); err != nil {
			t.Fatal(err)
		}
		ls.sync()
	}
}

// ownersOf is the instances keeping the stream of desk/logs whose unit is unit, in ring order.
func ownersOf(t *testing.T, unit string, nodes ...*node) []*node {
	t.Helper()
	ls := nodes[0].s.hub.logs.Load()
	st := ls.localStreams(func(l map[string]string) bool { return l["unit"] == unit })
	if len(st) != 1 {
		t.Fatalf("%d streams of %s", len(st), unit)
	}
	var out []*node
	for _, name := range nodes[0].s.cluster.owners(ringKey(st[0]), len(nodes)) {
		for _, n := range nodes {
			if n.s.cluster.name == name {
				out = append(out, n)
			}
		}
	}
	return out
}

// compactAt runs n's compact work at now, as its loop would.
func compactAt(t *testing.T, n *node, now int64, retain bool) {
	t.Helper()
	ls := n.s.hub.logs.Load()
	if err := ls.cluster.compactShared(ls, now, retain); err != nil {
		t.Fatal(err)
	}
}

// compactHolder waits for one of nodes to hold the compact lease, and returns it and the others.
func compactHolder(t *testing.T, nodes ...*node) (*node, []*node) {
	t.Helper()
	var holder *node
	var others []*node
	waitForT(t, "one instance to hold the compact lease", func() bool {
		holder, others = nil, nil
		for _, n := range nodes {
			if n.s.holds("compact") {
				if holder != nil {
					return false
				}
				holder = n
			} else {
				others = append(others, n)
			}
		}
		return holder != nil
	})
	return holder, others
}

// tailOf starts a tail of q on n and returns the lines it gets, and how to end it.
func tailOf(t *testing.T, n *node, q string) (<-chan string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", n.url+"/api/query/tail?q="+url.QueryEscape(q), nil)
	req.Header.Set("Cookie", "session=sess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("tail: %v %v", err, resp)
	}
	got := make(chan string, 100)
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			var l foundLine
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok && json.Unmarshal([]byte(data), &l) == nil {
				got <- l.Line
			}
		}
	}()
	return got, cancel
}

func postDelete(t *testing.T, n *node, q string, from, to int64) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"query": q, "from": from, "to": to})
	code, body := n.post(t, "/api/query/delete", string(b))
	if code != http.StatusOK {
		t.Fatalf("delete on %s: %d %s", n.s.cluster.name, code, body)
	}
	return body
}

func TestClusterLogsShared(t *testing.T) {
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
	b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}, roles: "web,query,rules,compact"})
	sharedUp(t, a, b)
	sess := map[string]string{"Cookie": "session=sess"}

	// Tailed on b: lines come from a's heads.
	tail, endTail := tailOf(t, b, `{feed="desk/logs"}`)
	time.Sleep(300 * time.Millisecond) // the tail reaches a
	now := time.Now().Unix()
	var msgs [][]byte
	for i := range 30 {
		msgs = append(msgs, journal(now-100+int64(i), "6", fmt.Sprintf("u%d.service", i%6), fmt.Sprint("line ", i)))
	}
	sendLogs(t, a, "desk/logs", msgs...)
	sendLogs(t, a, "desk/other", journal(now-50, "6", "x", "secret"))
	tailed := map[string]int{}
	for end := time.After(5 * time.Second); len(tailed) < 30; {
		select {
		case l := <-tail:
			tailed[l]++
		case <-end:
			t.Fatalf("tailed %d lines of 30", len(tailed))
		}
	}
	endTail() // else stopping a waits for b's tail of it

	// Flushed and uploaded: chunks in the bucket, rows in the index, and nothing left in a's logs.sqlite but streams.
	a.s.hub.logs.Load().flushDue(true)
	settle(t, a)
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); n != 7 {
		t.Errorf("%d chunks in the index, want one for each of the 7 streams", n)
	}
	for _, k := range f.keys() {
		if !strings.HasPrefix(k, "unidash/shared/chunks/1/") {
			t.Errorf("object %s", k)
		}
	}
	var local int64
	a.s.hub.logs.Load().sql.QueryRow("SELECT (SELECT count(*) FROM chunks) + (SELECT count(*) FROM head)").Scan(&local)
	if local != 0 || len(f.keys()) != 7 {
		t.Errorf("%d chunks and head lines in logs.sqlite, %d objects", local, len(f.keys()))
	}

	// With a gone, b answers from shared storage alone.
	a.stop()
	waitForT(t, "a to be gone", func() bool { return b.state("a") != "alive" })
	res := query(t, b, "sess", `{feed="desk/logs"}`)
	if got := lineTexts(res.Lines); len(got) != 30 || got[0] != "line 29" || got[29] != "line 0" {
		t.Fatalf("queried on b: %v", got)
	}
	if code, body := b.get(t, "/api/query/labels/unit/values", sess); code != http.StatusOK || strings.Count(body, ".service") != 6 {
		t.Errorf("label values: %d %s", code, body)
	}
	if code, body := b.get(t, "/loki/api/v1/series?match[]="+url.QueryEscape(`{feed="desk/logs"}`), sess); code != http.StatusOK || strings.Count(body, `"unit"`) != 6 {
		t.Errorf("series: %d %s", code, body)
	}
	v := url.Values{"stream": {fmt.Sprint(res.Lines[0].Stream)}, "ts": {fmt.Sprint(res.Lines[0].TS)}, "before": {"2"}, "after": {"1"}}
	if code, body := b.get(t, "/api/query/context?"+v.Encode(), sess); code != http.StatusOK || strings.Count(body, `"line"`) != 3 {
		t.Errorf("context: %d %s", code, body)
	}
	if code, body := b.get(t, "/loki/api/v1/index/stats?query="+url.QueryEscape(`{feed="desk/logs"}`), sess); code != http.StatusOK || !strings.Contains(body, `"entries":30`) {
		t.Errorf("index stats: %d %s", code, body)
	}
	span := url.Values{"q": {`{feed="desk/logs"}`}, "from": {fmt.Sprint(now - 3600)}, "to": {fmt.Sprint(now + 60)}}
	if code, body := b.get(t, "/api/query/volume?"+span.Encode(), sess); code != http.StatusOK || !strings.Contains(body, `"level":"info"`) {
		t.Errorf("volume: %d %s", code, body)
	}
	if code, body := b.get(t, "/api/query/patterns?"+span.Encode(), sess); code != http.StatusOK || !strings.Contains(body, `"lines":30`) {
		t.Errorf("patterns: %d %s", code, body)
	}
	res = query(t, b, "sess", `sum(count_over_time({feed="desk/logs"}[1h]))`)
	if len(res.Series) != 1 || res.Series[0].Points[len(res.Series[0].Points)-1].V != 30 {
		t.Errorf("counted: %+v", res.Series)
	}

	// The querier applies permissions: viewer sees logs only.
	if got := lineTexts(query(t, b, "vsess", `{agent="desk"}`).Lines); len(got) != 30 || slices.Contains(got, "secret") {
		t.Errorf("viewer sees: %v", got)
	}
	if got := lineTexts(query(t, b, "sess", `{agent="desk"}`).Lines); len(got) != 31 {
		t.Errorf("the admin sees %d lines", len(got))
	}
	if code, body := b.get(t, "/loki/api/v1/label/feed/values", map[string]string{"Cookie": "session=vsess"}); code != http.StatusOK || strings.Contains(body, "other") {
		t.Errorf("viewer's feeds: %d %s", code, body)
	}
}

// TestClusterLogsSharedReplicas checks replicas' chunks give each line once, the cluster answers as one instance
// does, and deletes and retention run on the compact holder alone and show everywhere.
func TestClusterLogsSharedReplicas(t *testing.T) {
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
	b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}})
	c := sharedLogNode(t, "c", u, f, "shared", nodeOpts{peers: []string{a.host()}})
	sharedUp(t, a, b, c)
	one := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() {
		one.closeLogStore()
		one.closeLogDB()
	})
	for _, s := range []*Server{a.s, b.s, c.s, one} {
		r := *s.rule()
		r.QuerySplit, r.QueryParallel = 300, 4
		s.rules.Store(&r)
	}
	now := time.Now().Unix()
	var first, second [][]byte
	for i := range 200 {
		m := journal(now-1800+int64(i)*9, fmt.Sprint(i%7), fmt.Sprintf("u%d", i%4), fmt.Sprintf("request %d took %dms", i, i*13%500))
		if i%2 == 0 {
			first = append(first, m)
		} else {
			second = append(second, m)
		}
	}
	sendLogs(t, a, "desk/logs", first...)
	sendLogs(t, c, "desk/logs", second...)
	fo := one.hub.ensure("desk/logs", "logs", false)
	for i := range first {
		one.hub.publish(fo, first[i])
		one.hub.publish(fo, second[i])
	}
	one.hub.logs.Load().sync()
	for _, n := range []*node{a, b, c} {
		n.s.hub.logs.Load().flushDue(true)
	}
	settle(t, a, b, c)
	if streams, chunks := indexCount(t, pg, "SELECT count(*) FROM _log_streams"), indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); chunks != streams || streams == 0 {
		t.Fatalf("%d chunks of %d streams, want one each, from its owner", chunks, streams)
	}

	run := func(ls *logStore, q string) *queryResult {
		t.Helper()
		e, err := parseLogQL(q)
		if err != nil {
			t.Fatal(err)
		}
		rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, peerAs: "*", from: (now - 1900) * 1e9, to: (now + 10) * 1e9, step: 30e9, limit: 1000}
		res, err := rq.run(t.Context(), e)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		for i := range res.Lines {
			res.Lines[i].Stream = 0 // each store numbers its streams its own way
		}
		res.Stats = queryStats{}
		return res
	}
	for _, q := range []string{
		`{feed="desk/logs"} |= "took"`,
		`sum by (level) (count_over_time({feed="desk/logs"}[2m]))`,
		`avg_over_time({feed="desk/logs"} | regexp "took (?P<ms>\\d+)ms" | unwrap ms [5m])`,
	} {
		want, got := run(one.hub.logs.Load(), q), run(b.s.hub.logs.Load(), q)
		if len(want.Lines)+len(want.Series) == 0 || !reflect.DeepEqual(want, got) {
			t.Errorf("%s:\n one instance: %d lines %v\n the cluster:  %d lines %v", q, len(want.Lines), want.Series, len(got.Lines), got.Series)
		}
	}

	// A delete: queriers drop its lines at once; the compact holder alone rewrites the chunks.
	holder, others := compactHolder(t, a, b, c)
	q := `{feed="desk/logs"} |= "request 1"` // 1, 10 to 19 and 100 to 199
	if body := postDelete(t, others[0], q, now-3600, now+60); !strings.Contains(body, `"deleted":0`) {
		t.Errorf("the heads were empty: %s", body)
	}
	if got := lineTexts(query(t, others[1], "sess", q).Lines); len(got) != 0 {
		t.Errorf("before it's applied, %s finds %d lines", others[1].s.cluster.name, len(got))
	}
	before := f.keys()
	for _, n := range others {
		compactAt(t, n, now, false)
	}
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_deletes"); n != 1 || !slices.Equal(f.keys(), before) {
		t.Errorf("an instance without the lease applied the delete: %d left", n)
	}
	compactAt(t, holder, now, false)
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_deletes"); n != 0 {
		t.Errorf("the holder left %d deletes", n)
	}
	if objects, rows := len(f.keys()), indexCount(t, pg, "SELECT count(DISTINCT key) FROM _log_chunks"); int64(objects) != rows || slices.Equal(f.keys(), before) {
		t.Errorf("%d objects for %d keys", objects, rows)
	}
	for _, n := range []*node{a, b, c} {
		if got := lineTexts(query(t, n, "sess", `{feed="desk/logs"}`).Lines); len(got) != 89 || slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "request 1") }) {
			t.Errorf("after the delete, %s finds %d lines", n.s.cluster.name, len(got))
		}
	}

	// Retention, a day after the lines: on the holder alone.
	later := now + 2*86400
	for _, n := range others {
		compactAt(t, n, later, true)
	}
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); n == 0 {
		t.Error("an instance without the lease ran retention")
	}
	// A label rule keeps u1's lines forever: retention leaves its chunks, and only its.
	holder.s.st.update(func(st *State) error { st.History.Streams = []StreamKeep{{Match: `{unit="u1"}`}}; return nil })
	compactAt(t, holder, later, true)
	u1 := `SELECT count(*) FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE s.labels LIKE '%"unit":"u1"%'`
	if kept, all := indexCount(t, pg, u1), indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); kept == 0 || kept != all {
		t.Errorf("with u1 kept forever: %d of its chunks, %d in all", kept, all)
	}
	holder.s.st.update(func(st *State) error { st.History.Streams = nil; return nil })
	compactAt(t, holder, later, true)
	if chunks, streams := indexCount(t, pg, "SELECT count(*) FROM _log_chunks"), indexCount(t, pg, "SELECT count(*) FROM _log_streams"); chunks+streams != 0 || len(f.keys()) != 0 {
		t.Errorf("after retention: %d chunks, %d streams, %d objects", chunks, streams, len(f.keys()))
	}
	for _, n := range []*node{a, b, c} {
		if got := query(t, n, "sess", `{feed="desk/logs"}`).Lines; len(got) != 0 {
			t.Errorf("after retention, %s finds %d lines", n.s.cluster.name, len(got))
		}
	}
}

// TestClusterLogsSharedMove checks switching to shared storage copies an instance's chunks in once, and that
// switching back is refused while shared storage holds chunks.
func TestClusterLogsSharedMove(t *testing.T) {
	u, pg, f := sharedSetup(t)
	sharedEvery = 50 * time.Millisecond // so the instance sees the switch soon
	a := sharedLogNode(t, "a", u, f, "local", nodeOpts{})
	clusterUp(t, a)
	ls := a.s.hub.logs.Load()
	now := time.Now().Unix()
	sendLogs(t, a, "desk/logs", journal(now-70, "6", "u1", "local one"), journal(now-60, "6", "u3", "local two"))
	ls.flushDue(true)
	sendLogs(t, a, "desk/logs", journal(now-90, "6", "u1", "old one"), journal(now-80, "3", "u2", "old two"))
	ls.flushDue(true)
	if err := ls.moveOld(t.Context(), ls.obj.cur.Load(), time.Unix(now-75+86400, 0)); err != nil { // the old ones to the bucket
		t.Fatal(err)
	}
	var chunks, moved int64
	ls.sql.QueryRow("SELECT count(*), count(key) FROM chunks").Scan(&chunks, &moved)
	if chunks != 4 || moved != 2 {
		t.Fatalf("%d chunks, %d of them in the bucket", chunks, moved)
	}
	all := func() []string {
		t.Helper()
		got := lineTexts(query(t, a, "sess", `{feed="desk/logs"}`).Lines)
		slices.Sort(got)
		return got
	}
	want := []string{"local one", "local two", "old one", "old two"}

	// The bucket fails: the copy is left for the next start, and a still answers from logs.sqlite.
	f.fail.Store(true)
	a.s.st.update(func(st *State) error { st.Cluster.Storage = "shared"; return nil })
	waitForT(t, "the copy to start", func() bool { // its first chunk is local, so its stream is added before the upload fails
		var n int64
		return pg.QueryRow("SELECT count(*) FROM unidash_log_streams").Scan(&n) == nil && n > 0
	})
	time.Sleep(200 * time.Millisecond)
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_moved"); n != 0 {
		t.Error("the copy failed but is marked done")
	}
	f.fail.Store(false)
	if got := all(); !slices.Equal(got, want) {
		t.Errorf("while the copy waits: %v", got)
	}

	// The next start copies them.
	ls.cluster.moveLogs(ls)
	var left int64
	ls.sql.QueryRow("SELECT count(*) FROM chunks").Scan(&left)
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); n != 4 || left != 0 || indexCount(t, pg, "SELECT count(*) FROM _log_moved WHERE instance = 'a'") != 1 {
		t.Errorf("%d chunks copied, %d left in logs.sqlite", n, left)
	}
	if got := all(); !slices.Equal(got, want) {
		t.Errorf("after the copy: %v", got)
	}
	if n, err := ls.cluster.copyLogs(ls); n != -1 || err != nil {
		t.Errorf("copied again: %d %v", n, err)
	}
	sendLogs(t, a, "desk/logs", journal(now-10, "6", "u1", "shared one"))
	ls.flushDue(true)
	waitForT(t, "its loop to upload the new chunk", func() bool {
		return indexCount(t, pg, "SELECT count(*) FROM _log_chunks") == 5 && heldCount(a) == 0
	})

	// Back to local only once shared storage is empty.
	put := func() (int, string) {
		req, _ := http.NewRequest("PUT", a.url+"/api/cluster/settings", strings.NewReader(`{"replicas":2,"storage":"local"}`))
		req.Header.Set("Cookie", "session=sess")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if code, body := put(); code != http.StatusBadRequest || !strings.Contains(body, "5 log chunks are in shared storage") {
		t.Errorf("switching back with chunks in shared storage: %d %s", code, body)
	}
	waitForT(t, "the compact lease", func() bool { return a.s.holds("compact") })
	compactAt(t, a, now+2*86400, true)
	if code, body := put(); code != http.StatusOK || indexCount(t, pg, "SELECT count(*) FROM _log_moved") != 0 {
		t.Errorf("switching back once it's empty: %d %s", code, body)
	}
}

// sharedTrio is three instances keeping every stream, with 20 lines of desk/logs on each, of units u0 and u1.
func sharedTrio(t *testing.T) (pg *sql.DB, f *fakeS3, nodes []*node, now int64) {
	t.Helper()
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
	b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}})
	c := sharedLogNode(t, "c", u, f, "shared", nodeOpts{peers: []string{a.host()}})
	nodes = []*node{a, b, c}
	for _, n := range nodes {
		n.s.st.update(func(st *State) error { st.Cluster.Replicas = 3; return nil })
	}
	sharedUp(t, nodes...)
	now = time.Now().Unix()
	var msgs [][]byte
	for i := range 20 {
		msgs = append(msgs, journal(now-100+int64(i), "6", fmt.Sprintf("u%d.service", i%2), fmt.Sprint("line ", i)))
	}
	sendLogs(t, a, "desk/logs", msgs...)
	waitForT(t, "every instance to have every line", func() bool {
		for _, n := range nodes {
			if len(localLines(t, n)) != 20 {
				return false
			}
		}
		return true
	})
	return pg, f, nodes, now
}

// onceEach checks the bucket holds want lines, each once.
func onceEach(t *testing.T, n *node, pg *sql.DB, want int) {
	t.Helper()
	got := stored(t, n, pg)
	if len(got) != want {
		t.Errorf("%d lines stored, want %d", len(got), want)
	}
	for l, k := range got {
		if k != 1 {
			t.Errorf("%q stored %d times", l, k)
		}
	}
}

// TestClusterLogsSharedOwner checks each stream is uploaded once, by its owner, with a line a quorum write left it
// without, and the replicas then drop their held copies.
func TestClusterLogsSharedOwner(t *testing.T) {
	pg, f, nodes, now := sharedTrio(t)
	owners := ownersOf(t, "u0.service", nodes...)
	appendTo(t, [][]byte{journal(now-50, "6", "u0.service", "missed by the owner")}, owners[1:]...)
	for _, n := range nodes {
		n.s.hub.logs.Load().flushDue(true)
	}
	settle(t, nodes...)
	if streams, chunks := indexCount(t, pg, "SELECT count(*) FROM _log_streams"), indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); streams != 2 || chunks != 2 || len(f.keys()) != 2 {
		t.Errorf("%d chunks of %d streams, %d objects: want one each", chunks, streams, len(f.keys()))
	}
	if w := writer(t, pg, "u0.service"); w != owners[0].s.cluster.name {
		t.Errorf("written by %s, not the owner %s", w, owners[0].s.cluster.name)
	}
	onceEach(t, nodes[0], pg, 21)
	for _, n := range nodes {
		if k := heldCount(n); k != 0 {
			t.Errorf("%s still holds %d chunks", n.s.cluster.name, k)
		}
	}
	if got := lineTexts(query(t, nodes[1], "sess", `{feed="desk/logs"}`).Lines); len(got) != 21 {
		t.Errorf("queried %d lines: %v", len(got), got)
	}
}

// TestClusterLogsSharedOwnerStops checks the next live owner uploads a stream whose owner stopped before it did,
// with a line only the owner and the last replica kept.
func TestClusterLogsSharedOwnerStops(t *testing.T) {
	pg, _, nodes, now := sharedTrio(t)
	owners := ownersOf(t, "u0.service", nodes...)
	appendTo(t, [][]byte{journal(now-50, "6", "u0.service", "missed by the next")}, owners[0], owners[2])
	for _, n := range nodes {
		n.s.hub.logs.Load().flushDue(true)
	}
	gone := owners[0].s.cluster.name
	owners[0].stop()
	waitForT(t, "the owner to be gone", func() bool { return owners[1].state(gone) != "alive" && owners[2].state(gone) != "alive" })
	settle(t, owners[1:]...)
	if w := writer(t, pg, "u0.service"); w != owners[1].s.cluster.name {
		t.Errorf("written by %s, not the next owner %s", w, owners[1].s.cluster.name)
	}
	onceEach(t, owners[1], pg, 21)
	for _, n := range owners[1:] {
		if k := heldCount(n); k != 0 {
			t.Errorf("%s still holds %d chunks", n.s.cluster.name, k)
		}
	}
	if got := lineTexts(query(t, owners[2], "sess", `{feed="desk/logs"}`).Lines); len(got) != 21 {
		t.Errorf("queried %d lines: %v", len(got), got)
	}
}

// TestClusterLogsSharedHeld checks a replica holds its copy while the owner hasn't uploaded, takes over once the
// copy waited heldGrace, and uploads its own as it is once its held chunks pass heldMax.
func TestClusterLogsSharedHeld(t *testing.T) {
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
	b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}})
	sharedUp(t, a, b)
	now := time.Now().Unix()
	send := func(from, to int) {
		t.Helper()
		var msgs [][]byte
		for i := from; i < to; i++ {
			msgs = append(msgs, journal(now-100+int64(i), "6", "u0.service", fmt.Sprint("line ", i)))
		}
		sendLogs(t, a, "desk/logs", msgs...) // both write them: 2 of 2
		a.s.hub.logs.Load().flushDue(true)
		b.s.hub.logs.Load().flushDue(true)
	}
	send(0, 10)
	owners := ownersOf(t, "u0.service", a, b)
	owner, replica := owners[0], owners[1]
	settle(t, replica)
	if n := indexCount(t, pg, "SELECT count(*) FROM _log_chunks"); n != 0 || heldCount(replica) != 1 {
		t.Fatalf("while the owner hasn't uploaded, the replica uploaded %d chunks and holds %d", n, heldCount(replica))
	}

	old := heldGrace
	t.Cleanup(func() { heldGrace = old })
	heldGrace = 0
	settle(t, replica)
	heldGrace = old
	settle(t, owner) // it drops its copy, covered by the replica's chunk
	if w := writer(t, pg, "u0.service"); w != replica.s.cluster.name {
		t.Errorf("past heldGrace, written by %s, not the replica %s", w, replica.s.cluster.name)
	}
	onceEach(t, replica, pg, 10)
	if k := heldCount(owner) + heldCount(replica); k != 0 {
		t.Errorf("%d chunks still held", k)
	}

	send(10, 15)
	r := *replica.s.rule()
	r.MaxLogStore = 4 // heldMax 1
	replica.s.rules.Store(&r)
	settle(t, replica)
	q := fmt.Sprintf("SELECT count(*) FROM _log_chunks WHERE writer = '%s'", replica.s.cluster.name)
	if n := indexCount(t, pg, q); n != 2 || heldCount(replica) != 0 || heldCount(owner) != 1 {
		t.Errorf("over heldMax: %d chunks from the replica, which holds %d and the owner %d", n, heldCount(replica), heldCount(owner))
	}
	onceEach(t, replica, pg, 15)
}

// TestClusterLogsSharedLate checks a line already in the bucket isn't uploaded again: a copy that reaches the last
// replica after the owner uploaded the stream, and a push of an older line sent again once its first copy went up.
func TestClusterLogsSharedLate(t *testing.T) {
	pg, _, nodes, now := sharedTrio(t)
	owners := ownersOf(t, "u0.service", nodes...)
	round := func() {
		t.Helper()
		for _, n := range nodes {
			n.s.hub.logs.Load().flushDue(true)
		}
		settle(t, nodes...)
	}
	late := [][]byte{journal(now-50, "6", "u0.service", "late to the last replica")}
	appendTo(t, late, owners[:2]...) // a quorum of 2 of 3
	round()
	appendTo(t, late, owners[2]) // its queue was behind
	round()
	onceEach(t, nodes[0], pg, 21)

	again := [][]byte{journal(now-90, "6", "u0.service", "sent again")}
	appendTo(t, again, nodes...)
	round()
	appendTo(t, [][]byte{journal(now-40, "6", "u0.service", "a later one")}, nodes...)
	round()
	appendTo(t, again, nodes...) // the push timed out, and its sender tried again
	round()
	onceEach(t, nodes[0], pg, 23)
	if got := lineTexts(query(t, nodes[1], "sess", `{feed="desk/logs"}`).Lines); len(got) != 23 {
		t.Errorf("queried %d lines: %v", len(got), got)
	}
}
