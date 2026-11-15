package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// logNode is a test cluster instance with a log store, keeping each stream on 2 ingesters, where the modules
// logs and other write journal lines. viewer (session vsess) may see logs only.
func logNode(t *testing.T, name string, o nodeOpts) *node {
	t.Helper()
	n := newNode(t, name, o)
	n.s.st.update(func(st *State) error {
		st.Cluster.Replicas = 2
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

// noStreamCache makes queriers ask for the cluster's streams every time, so a test sees what it just wrote.
func noStreamCache(t *testing.T) {
	old := streamListTTL
	streamListTTL = 0
	t.Cleanup(func() { streamListTTL = old })
}

func clusterUp(t *testing.T, nodes ...*node) {
	t.Helper()
	waitForT(t, "every instance to know every other", func() bool {
		for _, n := range nodes {
			for _, m := range nodes {
				if n.state(m.s.cluster.name) != "alive" {
					return false
				}
			}
		}
		return true
	})
}

// sendLogs publishes messages on a feed of n and waits until a quorum keeps them.
func sendLogs(t *testing.T, n *node, feed string, msgs ...[]byte) {
	t.Helper()
	_, module, _ := strings.Cut(feed, "/")
	f := n.s.hub.ensure(feed, module, false)
	var seq int64
	for _, m := range msgs {
		seq = n.s.hub.publish(f, m)
	}
	ls := n.s.hub.logs.Load()
	waitForT(t, "the lines to be saved", func() bool {
		c, failed := ls.saved()
		return c >= seq && (failed == nil || !failed(seq))
	})
}

type apiResult struct {
	Kind   string
	Lines  []foundLine
	Series []metricSeries
}

// query runs q on n's /api/query, over the last hour, as the session's user.
func query(t *testing.T, n *node, session, q string) apiResult {
	t.Helper()
	v := url.Values{"q": {q}, "limit": {"1000"}, "from": {fmt.Sprint(time.Now().Unix() - 3600)}, "to": {fmt.Sprint(time.Now().Unix() + 60)}}
	code, body := n.get(t, "/api/query?"+v.Encode(), map[string]string{"Cookie": "session=" + session})
	if code != http.StatusOK {
		t.Fatalf("%s on %s: %d %s", q, n.s.cluster.name, code, body)
	}
	var res apiResult
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func lineTexts(lines []foundLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Line)
	}
	return out
}

// localLines are the lines n keeps itself.
func localLines(t *testing.T, n *node) []string {
	ls := n.s.hub.logs.Load()
	var out []string
	err := ls.localLines(t.Context(), ls.localStreams(func(map[string]string) bool { return true }), 0, math.MaxInt64, false, func(_ *logStream, e *logEntry) bool {
		out = append(out, e.line)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClusterLogs(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b, c)
	sess := map[string]string{"Cookie": "session=sess"}
	now := time.Now().Unix()
	var msgs [][]byte
	for i := range 30 {
		msgs = append(msgs, journal(now-100+int64(i), "6", fmt.Sprintf("u%d.service", i%6), fmt.Sprint("line ", i)))
	}
	sendLogs(t, a, "desk/logs", msgs...)

	kept := 0
	for _, n := range []*node{a, b, c} {
		kept += len(n.s.hub.logs.Load().localStreams(func(l map[string]string) bool { return l["feed"] == "desk/logs" }))
	}
	if kept != 12 {
		t.Errorf("the 6 streams are kept %d times, want twice each", kept)
	}

	// Asked on another instance: every line, once, newest first.
	res := query(t, c, "sess", `{feed="desk/logs"}`)
	if got := lineTexts(res.Lines); len(got) != 30 || got[0] != "line 29" || got[29] != "line 0" || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 30 {
		t.Fatalf("queried on c: %v", got)
	}
	if code, body := b.get(t, "/api/query/labels/unit/values", sess); code != http.StatusOK || strings.Count(body, ".service") != 6 {
		t.Errorf("label values: %d %s", code, body)
	}
	if code, body := b.get(t, "/loki/api/v1/series?match[]="+url.QueryEscape(`{feed="desk/logs"}`), sess); code != http.StatusOK || strings.Count(body, `"unit"`) != 6 {
		t.Errorf("series: %d %s", code, body)
	}
	v := url.Values{"stream": {fmt.Sprint(res.Lines[0].Stream)}, "ts": {fmt.Sprint(res.Lines[0].TS)}, "before": {"2"}, "after": {"1"}}
	if code, body := a.get(t, "/api/query/context?"+v.Encode(), sess); code != http.StatusOK || strings.Count(body, `"line"`) != 3 {
		t.Errorf("context of a line, by the id c gave: %d %s", code, body)
	}
	for _, n := range []*node{a, b, c} {
		n.s.hub.logs.Load().flushDue(true)
	}
	if code, body := b.get(t, "/loki/api/v1/index/stats?query="+url.QueryEscape(`{feed="desk/logs"}`), sess); code != http.StatusOK || !strings.Contains(body, `"entries":30`) {
		t.Errorf("index stats count each line once: %d %s", code, body)
	}

	// A delete reaches every copy.
	del := fmt.Sprintf(`{"query":"{feed=\"desk/logs\"} |= \"line 1\"","from":%d,"to":%d}`, now-3600, now+60)
	req, _ := http.NewRequest("POST", b.url+"/api/query/delete", strings.NewReader(del))
	req.Header.Set("Cookie", "session=sess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"deleted":22`) { // line 1 and 10 to 19, twice each
		t.Fatalf("delete: %s %s", resp.Status, body)
	}
	for _, n := range []*node{a, b, c} {
		for _, l := range localLines(t, n) {
			if strings.HasPrefix(l, "line 1") {
				t.Errorf("%s still keeps %q", n.s.cluster.name, l)
			}
		}
	}

	// An ingester goes: the other copies of its streams answer, once each.
	c.stop()
	waitForT(t, "c to be gone", func() bool { return a.state("c") != "alive" && b.state("c") != "alive" })
	if got := lineTexts(query(t, a, "sess", `{feed="desk/logs"}`).Lines); len(got) != 19 || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 19 {
		t.Errorf("with c down: %v", got)
	}
	sendLogs(t, b, "desk/logs", journal(now, "3", "u0.service", "after c went"))
	if got := lineTexts(query(t, a, "sess", `{feed="desk/logs"} |= "after"`).Lines); len(got) != 1 {
		t.Errorf("written with c down: %v", got)
	}

	// Chunks moved to a bucket go under the instance's own folder.
	a.s.st.update(func(st *State) error {
		st.ObjStore = ObjectStoreSettings{Endpoint: "http://127.0.0.1:1", Bucket: "logs", Prefix: "unidash/", After: 3600}
		return nil
	})
	a.s.applyObjectStore(a.s.hub.logs.Load())
	if k := a.s.hub.logs.Load().obj.cur.Load().chunkKey(1, 2, 0, nil); !strings.HasPrefix(k, "unidash/members/a/chunks/") {
		t.Errorf("chunk key %s", k)
	}
}

// agentSession is an agent connected to a node by hand, with the module logs.
type agentSession struct {
	n     *node
	acks  chan int64
	ended chan struct{}
}

func connectAgent(t *testing.T, n *node) *agentSession {
	t.Helper()
	spec, _ := json.Marshal(journalSpec)
	req, _ := http.NewRequest("POST", n.url+"/api/agent/connect", strings.NewReader(`{"modules":{"logs":{"keep":10,"logs":`+string(spec)+`}}}`))
	req.Header.Set("Authorization", "Bearer pc-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("connecting: %v %v", err, resp)
	}
	t.Cleanup(func() { resp.Body.Close() })
	a := &agentSession{n: n, acks: make(chan int64, 100), ended: make(chan struct{})}
	go func() {
		defer close(a.ended)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			var cmd struct{ Ack int64 }
			if json.Unmarshal(sc.Bytes(), &cmd) == nil && cmd.Ack > 0 {
				a.acks <- cmd.Ack
			}
		}
	}()
	return a
}

func (a *agentSession) upload(t *testing.T, msgs ...[]byte) {
	t.Helper()
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString("logs\t" + string(m) + "\n")
	}
	req, _ := http.NewRequest("POST", a.n.url+"/api/agent/upload", strings.NewReader(b.String()))
	req.Header.Set("Authorization", "Bearer pc-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("uploading: %v %v", err, resp)
	}
	resp.Body.Close()
}

func TestClusterLogsQuorum(t *testing.T) {
	fastGossip(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b)
	ag := connectAgent(t, a)
	now := time.Now().Unix()
	ag.upload(t, journal(now, "6", "a.service", "kept by both"))
	select {
	case n := <-ag.acks:
		if n != 1 {
			t.Fatalf("ack %d", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no ack for a line both ingesters wrote")
	}

	// b stays in the cluster but can't write: a line reaches 1 of the 2 it needs.
	b.s.hub.logs.Load().close()
	ag.upload(t, journal(now+1, "6", "a.service", "kept by a alone"))
	select {
	case n := <-ag.acks:
		t.Fatalf("ack %d for a line only one ingester has", n)
	case <-ag.ended: // the agent sends it again from its spool
	case <-time.After(10 * time.Second):
		t.Fatal("the session went on without the line being saved")
	}
}

// TestClusterLogsSameAnswers checks a cluster answers as one instance does on the same lines, with the parts
// of long queries run by another querier.
func TestClusterLogsSameAnswers(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	var parts atomic.Int64
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}, seen: func(r *http.Request) {
		if r.URL.Path == "/api/cluster/query" {
			parts.Add(1)
		}
	}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}, roles: "ingest"})
	clusterUp(t, a, b, c)
	one := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() {
		one.closeLogStore()
		one.closeLogDB()
	})
	for _, s := range []*Server{a.s, b.s, one} {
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
	f := one.hub.ensure("desk/logs", "logs", false)
	for i := range first {
		one.hub.publish(f, first[i])
		one.hub.publish(f, second[i])
	}
	one.hub.logs.Load().sync()

	run := func(ls *logStore, q string) *queryResult {
		t.Helper()
		e, err := parseLogQL(q)
		if err != nil {
			t.Fatal(err)
		}
		from, to := (now-1900)*1e9, (now+10)*1e9
		rq := &runQuery{ls: ls, see: func(*logStream) bool { return true }, peerAs: "*", from: from, to: to, step: 30e9, limit: 1000}
		res, err := rq.run(t.Context(), e)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return res
	}
	for _, q := range []string{
		`{feed="desk/logs"} |= "took"`,
		`sum by (level) (count_over_time({feed="desk/logs"}[2m]))`,
		`avg_over_time({feed="desk/logs"} | regexp "took (?P<ms>\\d+)ms" | unwrap ms [5m])`,
	} {
		want, got := run(one.hub.logs.Load(), q), run(a.s.hub.logs.Load(), q)
		for _, r := range []*queryResult{want, got} {
			for i := range r.Lines {
				r.Lines[i].Stream = 0 // each store numbers its streams its own way
			}
			r.Stats = queryStats{}
		}
		if len(want.Lines)+len(want.Series) == 0 || !reflect.DeepEqual(want, got) {
			t.Errorf("%s:\n one instance: %d lines %v\n the cluster:  %d lines %v", q, len(want.Lines), want.Series, len(got.Lines), got.Series)
		}
	}
	if parts.Load() == 0 {
		t.Error("no query part went to b")
	}
}

func TestClusterLogsPermissions(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b)
	for _, s := range []*Server{a.s, b.s} { // so parts of the query run on both, each for viewer
		r := *s.rule()
		r.QuerySplit = 300
		s.rules.Store(&r)
	}
	now := time.Now().Unix()
	sendLogs(t, a, "desk/logs", journal(now-1000, "6", "x", "seen"), journal(now-10, "6", "y", "seen too"))
	sendLogs(t, b, "desk/other", journal(now-900, "6", "x", "secret"), journal(now-20, "6", "y", "secret too"))
	if got := lineTexts(query(t, a, "sess", `{agent="desk"}`).Lines); len(got) != 4 {
		t.Fatalf("the admin sees: %v", got)
	}
	if got := lineTexts(query(t, a, "vsess", `{agent="desk"}`).Lines); !slices.Equal(got, []string{"seen too", "seen"}) {
		t.Errorf("viewer sees: %v", got)
	}
	res := query(t, b, "vsess", `sum(count_over_time({agent="desk"}[1h]))`)
	if total := func() (n float64) {
		for _, s := range res.Series {
			n = max(n, s.Points[len(s.Points)-1].V)
		}
		return n
	}(); total != 2 {
		t.Errorf("viewer counts %v lines: %+v", total, res.Series)
	}
	if code, body := b.get(t, "/loki/api/v1/label/feed/values", map[string]string{"Cookie": "session=vsess"}); code != http.StatusOK || strings.Contains(body, "other") {
		t.Errorf("viewer's feeds: %d %s", code, body)
	}
}

func TestClusterLogsTail(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}, roles: "web,query"})
	clusterUp(t, a, b, c)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.url+"/api/query/tail?q="+url.QueryEscape(`{feed="desk/logs"}`), nil)
	req.Header.Set("Cookie", "session=sess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("tail: %v %v", err, resp)
	}
	defer resp.Body.Close()
	got := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			var l foundLine
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok && json.Unmarshal([]byte(data), &l) == nil {
				got <- l.Line
			}
		}
	}()
	time.Sleep(300 * time.Millisecond) // the tail reaches both ingesters
	now := time.Now().Unix()
	sendLogs(t, a, "desk/logs", journal(now, "6", "u1", "one"), journal(now, "6", "u2", "two"), journal(now+1, "6", "u1", "three"))
	sendLogs(t, a, "desk/other", journal(now, "6", "u1", "not this"))
	seen := map[string]int{}
	for end := time.After(3 * time.Second); ; {
		select {
		case l := <-got:
			seen[l]++
			continue
		case <-end:
		}
		break
	}
	if want := map[string]int{"one": 1, "two": 1, "three": 1}; !maps.Equal(seen, want) {
		t.Errorf("tailed %v, want each line once", seen)
	}
}

func TestClusterLogsSigning(t *testing.T) {
	a := logNode(t, "a", nodeOpts{})
	for _, p := range []string{"push", "streams", "lines", "tail", "stats", "delete", "mark", "query"} {
		for _, key := range []string{"", "wrong-key"} {
			req, _ := http.NewRequest("POST", a.url+"/api/cluster/"+p, strings.NewReader("x"))
			if key != "" {
				now := time.Now().Unix()
				req.Header.Set("X-Unidash-Peer", "x")
				req.Header.Set("X-Unidash-Time", strconv.FormatInt(now, 10))
				req.Header.Set("X-Unidash-Sig", peerSig(key, "POST", "/api/cluster/"+p, now, []byte("x")))
				req.Header.Set("X-Unidash-As", "admin")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s signed with %q: %s", p, key, resp.Status)
			}
		}
	}
}
