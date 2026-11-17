package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// usageOf reads an organization's usage from GET /api/orgs, as a server admin sees it.
func usageOf(t *testing.T, do func(method, path, auth, body string, hdr ...string) (int, string), org int) Usage {
	t.Helper()
	_, b := do("GET", "/api/orgs", "admin", "")
	var v struct{ Orgs []orgView }
	json.Unmarshal([]byte(b), &v)
	for _, o := range v.Orgs {
		if o.ID == org {
			return o.Usage
		}
	}
	t.Fatalf("no organization %d: %s", org, b)
	return Usage{}
}

func setLimits(t *testing.T, do func(method, path, auth, body string, hdr ...string) (int, string), org int, name, limits string) {
	t.Helper()
	if code, b := do("PUT", fmt.Sprint("/api/orgs/", org), "admin", fmt.Sprintf(`{"name":%q,"limits":%s}`, name, limits)); code != 204 {
		t.Fatalf("limits of %d: %d %s", org, code, b)
	}
}

func TestQuotaCounts(t *testing.T) {
	s, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"dashboards":1,"agents":1,"users":2}`)
	for _, c := range []struct{ method, path, body, limit string }{
		{"POST", "/api/dashboards", `{"name":"More"}`, "limit of 1 dashboards"},
		{"POST", "/api/dashboards/import", `{"unidash":"dashboard","version":1,"name":"More","widgets":[]}`, "limit of 1 dashboards"},
		{"POST", "/api/agents", `{"name":"pc9"}`, "limit of 1 agents"},
	} {
		if code, b := do(c.method, c.path, "bob", c.body); code != 429 || !strings.Contains(b, "the organization's "+c.limit) {
			t.Errorf("%s %s over organization 2's limits: %d %s", c.method, c.path, code, b)
		}
	}
	// A server admin adds a member directly (its admin invites, and the limit holds when they accept: authreview_test.go).
	if code, b := do("PUT", "/api/org/members/alice", "admin", `{"modules":["*"]}`, "Cookie", "2"); code != 429 || !strings.Contains(b, "limit of 2 users") {
		t.Errorf("a member over organization 2's limit: %d %s", code, b)
	}
	if u := usageOf(t, do, 2); u.Dashboards != 1 || u.Agents != 1 || u.Users != 2 {
		t.Errorf("organization 2's usage: %+v", u)
	}
	if _, b := do("GET", "/api/org", "bob", ""); !strings.Contains(b, `"dashboards":1`) {
		t.Errorf("organization 2's usage for its admin: %s", b)
	}
	// Organization 1 still makes them, and its users limit holds for new users too (they're in 1).
	if code, b := do("POST", "/api/agents", "dave", `{"name":"pc9"}`); code != 200 {
		t.Errorf("organization 1 adds an agent: %d %s", code, b)
	}
	setLimits(t, do, 1, "Main", `{"users":4}`)
	if code, b := do("PUT", "/api/users/zed", "admin", `{"password":"12345678"}`); code != 429 || !strings.Contains(b, "limit of 4 users") {
		t.Errorf("a fifth user in organization 1: %d %s", code, b)
	}
	// A user's own limit on the dashboards they own.
	if code, b := do("PUT", "/api/users/alice/limits", "admin", `{"dashboards":1,"streams":5}`); code != 204 {
		t.Fatalf("alice's limits: %d %s", code, b)
	}
	if code, b := do("POST", "/api/dashboards", "alice", `{"name":"A1"}`); code != 200 {
		t.Fatalf("alice's first dashboard: %d %s", code, b)
	}
	if code, b := do("POST", "/api/dashboards", "alice", `{"name":"A2"}`); code != 429 || !strings.Contains(b, "your limit of 1 dashboards") {
		t.Errorf("alice's second dashboard: %d %s", code, b)
	}
	if _, b := do("GET", "/api/users/alice/limits", "admin", ""); !strings.Contains(b, `"limits":{"dashboards":1}`) || !strings.Contains(b, `"dashboards":1`) {
		t.Errorf("alice's limits and usage (streams are organizations' only): %s", b)
	}
	// Alert rules: the rules of an organization's scheduler sources.
	rule := `{"id":"%s","when":{"week":{"mon":["07:00"]}},"do":[{"notify":"hi"}]}`
	two := `[` + fmt.Sprintf(rule, "a") + `,` + fmt.Sprintf(rule, "b") + `]`
	s.st.update(func(st *State) error {
		st.Orgs["2"].Limits.AlertRules = 2
		st.Instances["sched"] = &Instance{Module: "scheduler", Settings: map[string]string{"rules": two}, Org: 2}
		return nil
	})
	s.st.view(func(st *State) {
		if n := alertRules(st, 2); n != 2 {
			t.Errorf("organization 2's alert rules: %d", n)
		}
		more := &Instance{Module: "scheduler", Settings: map[string]string{"rules": `[` + fmt.Sprintf(rule, "c") + `]`}}
		if err := alertRulesQuota(st, 2, "sched2", more); err == nil || !strings.Contains(err.Error(), "limit of 2 alert rules") {
			t.Errorf("a third alert rule: %v", err)
		}
		if err := alertRulesQuota(st, 2, "sched", &Instance{Module: "scheduler", Settings: map[string]string{"rules": two}}); err != nil {
			t.Errorf("saving the same two again: %v", err)
		}
		if err := alertRulesQuota(st, 1, "sched2", more); err != nil {
			t.Errorf("organization 1 has no limit: %v", err)
		}
	})
}

func TestQuotaQueries(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	now := time.Now().Unix()
	query := func(who string, from int64, hdr ...string) (int, string) {
		return do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", url.QueryEscape(`{module="logs"}`), from, now), who, "", hdr...)
	}
	setLimits(t, do, 1, "Main", `{"queriesPerMin":2}`)
	for i, want := range []int{200, 200, 429} {
		if code, b := query("alice", now-60); code != want || want == 429 && !strings.Contains(b, "the organization's limit of 2 queries a minute") {
			t.Errorf("query %d: %d %s", i+1, code, b)
		}
	}
	if code, _ := do("GET", "/api/query/labels", "alice", ""); code != 200 {
		t.Errorf("label lists aren't queries: %d", code)
	}
	if code, _ := query("bob", now-60); code != 200 {
		t.Errorf("organization 2 has its own count: %d", code)
	}
	if _, b := do("GET", "/api/org", "dave", ""); !strings.Contains(b, `"queriesPerMin":2`) {
		t.Errorf("organization 1's usage: %s", b)
	}
	setLimits(t, do, 2, "Customers", `{"queryRange":3600}`)
	if code, b := query("bob", now-7200); code != 400 || !strings.Contains(b, "limit of 3600 seconds a query may span") {
		t.Errorf("a query over organization 2's range: %d %s", code, b)
	}
	if code, b := do("GET", fmt.Sprintf("/loki/api/v1/query_range?query=%s&start=%d&end=%d", url.QueryEscape(`{module="logs"}`), now-7200, now), "udt_bob", ""); code != 400 {
		t.Errorf("a Loki query over organization 2's range: %d %s", code, b)
	}
	if code, b := query("bob", now-1800); code != 200 {
		t.Errorf("a query within the range: %d %s", code, b)
	}
	// At once: the organization's and the user's own.
	do("PUT", "/api/users/carol/limits", "admin", `{"queries":1}`)
	req := func(session string) *http.Request { // in organization 2, whose queries a minute have no limit
		r := httptest.NewRequest("GET", "/api/query", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		r.AddCookie(&http.Cookie{Name: "org", Value: "2"})
		return r
	}
	end, err := s.queryQuota(req("carol"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.queryQuota(req("carol")); err == nil || err.Error() != "over your limit of 1 queries at once" {
		t.Errorf("carol's second query at once: %v", err)
	}
	for _, p := range []string{"/querier.v1.QuerierService/SelectMergeStacktraces", "/api/profiles/merge", "/api/spans/search"} {
		r := req("carol")
		r.URL.Path = p
		if _, err := s.queryQuota(r); err == nil {
			t.Errorf("carol's %s while a query runs: no limit", p)
		}
	}
	if r := req("carol"); true {
		r.URL.Path = "/querier.v1.QuerierService/LabelNames" // a label list isn't a query
		if end, err := s.queryQuota(r); err != nil {
			t.Errorf("carol's label list: %v", err)
		} else {
			end()
		}
	}
	end()
	if end, err := s.queryQuota(req("carol")); err != nil {
		t.Errorf("carol's query once the first ended: %v", err)
	} else {
		end()
	}
	setLimits(t, do, 2, "Customers", `{"queries":1}`)
	end, err = s.queryQuota(req("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if u := usageOf(t, do, 2); u.Queries != 1 {
		t.Errorf("organization 2's queries running: %+v", u)
	}
	if _, err := s.queryQuota(req("bob")); err == nil || !strings.Contains(err.Error(), "the organization's limit of 1 queries at once") {
		t.Errorf("organization 2's second query at once: %v", err)
	}
	end()
}

func TestQuotaIngest(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	push := func(token string, lines int, text string) (int, string) {
		var vals []string
		for i := range lines {
			vals = append(vals, fmt.Sprintf(`["%d","%s %d"]`, time.Now().UnixNano()+int64(i), text, i))
		}
		return do("POST", "/loki/api/v1/push", token, `{"streams":[{"stream":{"job":"x"},"values":[`+strings.Join(vals, ",")+`]}]}`, "Content-Type", "application/json")
	}
	setLimits(t, do, 2, "Customers", `{"linesPerSec":10}`)
	if code, b := push("udt_bob", 20, "burst"); code != 204 {
		t.Fatalf("a burst: %d %s", code, b)
	}
	if code, b := push("udt_bob", 1, "more"); code != 429 || !strings.Contains(b, "the organization's limit of 10 lines a second") {
		t.Errorf("pushing on while over organization 2's rate: %d %s", code, b)
	}
	if code, b := push("udt_alice", 5, "other"); code != 204 {
		t.Errorf("organization 1 pushes meanwhile: %d %s", code, b)
	}
	if u := usageOf(t, do, 2); u.LinesPerSec <= 0 {
		t.Errorf("organization 2's lines a second: %+v", u)
	}
	// An agent's lines over the rate wait instead.
	f := s.hub.ensure("pc2/logs", "logs", false)
	start := time.Now()
	s.hub.publish(f, journal(time.Now().Unix(), "6", "app.service", "waits"))
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Errorf("an agent's line over organization 2's rate went in after %v", d)
	}
	// A user's own rate.
	do("PUT", "/api/users/alice/limits", "admin", `{"bytesPerSec":10}`)
	if code, b := push("udt_alice", 1, strings.Repeat("x", 50)); code != 204 {
		t.Fatalf("alice's first push: %d %s", code, b)
	}
	if code, b := push("udt_alice", 1, "y"); code != 429 || !strings.Contains(b, "your limit of 10 bytes a second") {
		t.Errorf("alice over her own rate: %d %s", code, b)
	}
	if _, b := do("GET", "/api/users/alice/limits", "admin", ""); !strings.Contains(b, `"bytesPerSec":`) || strings.Contains(b, `"bytesPerSec":0}`) {
		t.Errorf("alice's usage: %s", b)
	}
}

func TestQuotaStreams(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"streams":2}`)
	f := s.hub.ensure("pc2/logs", "logs", false)
	for i := range 4 {
		s.hub.publish(f, journal(time.Now().Unix(), "6", fmt.Sprintf("u%d.service", i), "line"))
	}
	if _, b := do("GET", "/api/feeds/pc2/logs", "bob", ""); !strings.Contains(b, "over the organization's limit of 2 streams") {
		t.Errorf("organization 2 over its streams: %s", b)
	}
	ls := s.hub.logs.Load()
	ls.mu.Lock()
	n := ls.perOrg[2]
	ls.mu.Unlock()
	if n != 3 { // its two, and the one lines over it go to with their labels as fields
		t.Errorf("organization 2 has %d streams", n)
	}
	if u := usageOf(t, do, 2); u.Streams != n {
		t.Errorf("organization 2's streams in its usage: %+v", u)
	}
	f1 := s.hub.ensure("pc1/logs", "logs", false)
	for i := range 4 {
		s.hub.publish(f1, journal(time.Now().Unix(), "6", fmt.Sprintf("u%d.service", i), "line"))
	}
	if _, b := do("GET", "/api/feeds/pc1/logs", "alice", ""); strings.Contains(b, "limit") {
		t.Errorf("organization 1 has no limit: %s", b)
	}
}

func TestQuotaStorage(t *testing.T) {
	t.Parallel()
	s, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"retention":3600}`)
	setLimits(t, do, 1, "Main", `{"storedBytes":1}`)
	now := time.Now().Unix()
	f2, f1 := s.hub.ensure("pc2/logs", "logs", false), s.hub.ensure("pc1/logs", "logs", false)
	ls := s.hub.logs.Load()
	s.hub.publish(f2, journal(now-7200, "6", "u0.service", "old in 2"))
	s.hub.publish(f1, journal(now-7200, "6", "u0.service", "old in 1"))
	ls.sync()
	ls.flushDue(true) // the old lines' chunks
	s.hub.publish(f2, journal(now, "6", "u0.service", "recent"))
	ls.sync()
	ls.flushDue(true)
	if u := usageOf(t, do, 1); u.StoredBytes == 0 {
		t.Errorf("organization 1 stores nothing: %+v", u)
	}
	s.retainOrgs(ls, now)
	query := func(who, feed string) string {
		_, b := do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&limit=1000", url.QueryEscape(`{feed="`+feed+`"}`), now-3*3600, now+60), who, "")
		return b
	}
	if b := query("bob", "pc2/logs"); !strings.Contains(b, "recent") || strings.Contains(b, "old in 2") {
		t.Errorf("organization 2 after its retention: %s", b)
	}
	if b := query("alice", "pc1/logs"); strings.Contains(b, "old in 1") {
		t.Errorf("organization 1 after its stored bytes: %s", b)
	}
	if u := usageOf(t, do, 1); u.StoredBytes > 1 {
		t.Errorf("organization 1's stored bytes after its limit: %+v", u)
	}
}

// clusterLimits sets organization 1's limits on each node, as the shared state would.
func clusterLimits(lim Limits, nodes ...*node) {
	for _, n := range nodes {
		n.s.st.update(func(st *State) error {
			st.Orgs = map[string]*Org{"1": {Name: "Main", Limits: lim}}
			return nil
		})
		n.s.quota.limitsChanged()
	}
}

func TestQuotaShare(t *testing.T) {
	s := &Server{}
	if r := s.share("lines org 1", 10); r != 10 {
		t.Errorf("alone: %d", r)
	}
	s.cluster = &cluster{}
	for _, c := range []struct {
		others  float64
		members int
		want    int64
	}{{0, 2, 10}, {3, 2, 7}, {8, 2, 5}, {30, 3, 3}, {30, 20, 1}} {
		s.cluster.use.Store(&clusterUse{sum: map[string][2]float64{"lines org 1": {c.others, 0}}, members: c.members})
		if r := s.share("lines org 1", 10); r != c.want {
			t.Errorf("of 10 a second, with the other %d members taking %v: %d, not %d", c.members-1, c.others, r, c.want)
		}
	}
	if r := s.share("lines org 1", 0); r != 0 {
		t.Errorf("no limit became %d", r)
	}
}

// TestClusterQuotas: queries running and started on one instance count against the organization's limits on
// another, also a query passed on for a user; lines taken in on one show in another's usage and share; and the
// counts of a member that stops go.
func TestClusterQuotas(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b)
	clusterLimits(Limits{Queries: 1, QueriesPerMin: 3}, a, b)
	req := func() *http.Request {
		r := httptest.NewRequest("GET", "/api/query", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
		return r
	}
	sees := func(n *node, key string, i int, v float64) func() bool {
		return func() bool { return n.s.others().sum[key][i] == v }
	}
	endA, err := a.s.queryQuota(req())
	if err != nil {
		t.Fatal(err)
	}
	waitForT(t, "b to hear of a's query", sees(b, "org 1", 0, 1))
	if _, err := b.s.queryQuota(req()); err == nil || err.Error() != "over the organization's limit of 1 queries at once" {
		t.Errorf("a second query at once, on b: %v", err)
	}
	if u := b.s.orgUsage(1); u.Queries != 1 || u.QueriesPerMin != 1 {
		t.Errorf("b's usage: %+v", u)
	}
	endA()
	waitForT(t, "b to hear a's query ended", sees(b, "org 1", 0, 0))
	endB, err := b.s.queryQuota(req())
	if err != nil {
		t.Fatalf("a query on b once a's ended: %v", err)
	}
	endB()
	if endA, err = a.s.queryQuota(req()); err != nil {
		t.Fatal(err)
	}
	endA()
	waitForT(t, "b to hear of a's second query", sees(b, "org 1", 1, 2))
	if _, err := b.s.queryQuota(req()); err == nil || !strings.Contains(err.Error(), "limit of 3 queries a minute") {
		t.Errorf("a fourth query in a minute, on b: %v", err)
	}
	passed := func(as string) *http.Request { // as roles.go's forward sends it, from b
		r := req()
		r.Header.Set("X-Unidash-As", as)
		return r.WithContext(context.WithValue(r.Context(), peerKey{}, "b"))
	}
	if _, err := a.s.queryQuota(passed("admin")); err == nil {
		t.Error("a query passed on for a user didn't count")
	}
	if _, err := a.s.queryQuota(passed("*")); err != nil {
		t.Errorf("an instance's own query counted: %v", err)
	}

	// Bytes taken in on a: b's usage and share show them.
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				a.s.intake(&feed{id: "server/push"}, 1, 1, 100)
			}
		}
	}()
	waitForT(t, "b to hear of a's bytes", func() bool {
		r := b.s.share("bytes org 1", 100000)
		return b.s.orgUsage(1).BytesPerSec > 0 && r < 100000 && r > 50000
	})
	close(stop)
	<-done
	waitForT(t, "b to hear a takes no more", sees(b, "bytes org 1", 0, 0))
	a.stop()
	waitForT(t, "b to stop counting a", func() bool { o := b.s.others(); return o.members == 1 && len(o.sum) == 0 })
}

// nodesKept is what nodes keep of organization 1 between them, each copy counted.
func nodesKept(t *testing.T, nodes ...*node) (streams int, bytes int64) {
	t.Helper()
	for _, n := range nodes {
		ls := n.s.hub.logs.Load()
		ls.mu.Lock()
		streams += ls.perOrg[1]
		ls.mu.Unlock()
		b, _, err := ownBytes(ls, 1)
		if err != nil {
			t.Fatal(err)
		}
		bytes += b
	}
	return streams, bytes
}

// TestClusterQuotaStorage: in local storage, an organization's streams and stored bytes are the cluster's, each line
// counted once though two instances keep it, and its stored bytes limit holds for the cluster.
func TestClusterQuotaStorage(t *testing.T) {
	t.Parallel()
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}})
	nodes := []*node{a, b, c}
	clusterUp(t, nodes...)
	now := time.Now().Unix()
	for batch := range 5 { // a chunk of each stream on each of its two instances, five times
		var msgs [][]byte
		for i := range 12 {
			msgs = append(msgs, journal(now-600+int64(batch*60+i), "6", fmt.Sprintf("u%d.service", i%6), fmt.Sprint(strings.Repeat("x", 200), batch, i)))
		}
		sendLogs(t, a, "desk/logs", msgs...)
		for _, n := range nodes {
			ls := n.s.hub.logs.Load()
			ls.sync()
			ls.flushDue(true)
		}
	}
	streams, bytes := nodesKept(t, nodes...)
	if u := b.s.orgUsage(1); u.Streams != 6 || streams != 12 || u.StoredBytes != bytes/2 || bytes == 0 {
		t.Errorf("usage on b: %+v; the instances keep %d streams and %d bytes between them", u, streams, bytes)
	}

	limit := bytes / 4 // half the cluster's
	clusterLimits(Limits{StoredBytes: limit}, nodes...)
	for _, n := range nodes { // each asks the others now, before any has trimmed
		n.s.orgKept(n.s.hub.logs.Load(), 1)
	}
	for _, n := range nodes {
		n.s.retainOrgs(n.s.hub.logs.Load(), now)
	}
	_, after := nodesKept(t, nodes...)
	if after/2 > limit || after == 0 {
		t.Errorf("the cluster keeps %d bytes of organization 1's lines, for a limit of %d", after/2, limit)
	}
}

// TestClusterQuotaStreams: an organization's streams limit counts the streams made through other instances; near it,
// lines of a stream that exists keep their labels on any instance, and a new stream's are kept as fields.
func TestClusterQuotaStreams(t *testing.T) {
	t.Parallel()
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b)
	clusterLimits(Limits{Streams: 4}, a, b)
	now := time.Now().Unix()
	send := func(n *node, units ...string) {
		var msgs [][]byte
		for i, u := range units {
			msgs = append(msgs, journal(now-60+int64(i), "6", u, "m "+u))
		}
		sendLogs(t, n, "desk/logs", msgs...)
	}
	units := func() map[string]bool { // the units of organization 1's streams in the cluster
		got := map[string]bool{}
		for _, st := range b.s.hub.logs.Load().cluster.allStreams() {
			got[st.labels["unit"]] = true
		}
		return got
	}
	send(a, "u0.service", "u1.service", "u2.service", "u3.service")
	waitForT(t, "b to count a's streams", func() bool {
		q := &b.s.quota
		q.smu.Lock()
		if !q.counting {
			q.streamsAt = time.Time{} // count again
		}
		q.smu.Unlock()
		return b.s.orgStreamsNow(1) == 4
	})
	send(b, "u1.service", "u9.service")
	got := units()
	if !got["u1.service"] || got["u9.service"] || len(got) != 5 { // the 4, and the one of lines kept without their labels
		t.Errorf("streams after b took a known one and a new one at the limit: %v", got)
	}
}

// TestClusterQuotaShared: in shared storage, usage comes from the index, and the holder of the compact lease alone
// applies an organization's retention and stored bytes to the chunks there, leaving their objects to be deleted.
func TestClusterQuotaShared(t *testing.T) {
	u, pg, f := sharedSetup(t)
	a := sharedLogNode(t, "a", u, f, "shared", nodeOpts{})
	b := sharedLogNode(t, "b", u, f, "shared", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b)
	holder, others := compactHolder(t, a, b)
	if err := holder.s.hub.logs.Load().cluster.tables(); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for i, org := range []int{1, 1, 2} { // streams with a chunk of 100 bytes two hours old and one a minute old
		var id int64
		if err := pg.QueryRow(pgQuery(`INSERT INTO _log_streams (org, key, labels, feed, module, seen) VALUES (?, ?, '{}', 'desk/logs', 'logs', ?)
			RETURNING id`), org, fmt.Sprint("s", i), now).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for _, age := range []int64{7200, 60} {
			if _, err := pg.Exec(pgQuery(`INSERT INTO _log_chunks (stream, key, t0, t1, lines, bytes, writer) VALUES (?, ?, ?, ?, 1, 100, 'a')`),
				id, fmt.Sprint("obj-", i, "-", age), (now-age)*1e9, (now-age)*1e9); err != nil {
				t.Fatal(err)
			}
		}
	}
	if us := b.s.orgUsage(1); us.Streams != 2 || us.StoredBytes != 400 {
		t.Errorf("organization 1's usage: %+v", us)
	}
	chunks := func(org int) int64 {
		return indexCount(t, pg, fmt.Sprint("SELECT count(*) FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE s.org = ", org))
	}

	clusterLimits(Limits{Retention: 3600}, a, b)
	others[0].s.retainOrgs(others[0].s.hub.logs.Load(), now)
	if n := chunks(1); n != 4 {
		t.Errorf("an instance without the compact lease deleted chunks: %d left of 4", n)
	}
	holder.s.retainOrgs(holder.s.hub.logs.Load(), now)
	if n, gone := chunks(1), indexCount(t, pg, "SELECT count(*) FROM _log_gone WHERE key IN ('obj-0-7200', 'obj-1-7200')"); n != 2 || gone != 2 {
		t.Errorf("after the retention: %d chunks left, %d of the old ones' objects to delete", n, gone)
	}

	clusterLimits(Limits{StoredBytes: 150}, a, b)
	holder.s.retainOrgs(holder.s.hub.logs.Load(), now)
	if n, other := chunks(1), chunks(2); n != 1 || other != 2 {
		t.Errorf("after the stored bytes: %d chunks left, and %d of organization 2's", n, other)
	}
}
