package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// fastGossip shrinks the cluster's timings for a test.
func fastGossip(t *testing.T) {
	old := clusterTiming
	clusterTiming = clusterTimes{20 * time.Millisecond, 300 * time.Millisecond, 800 * time.Millisecond, 2 * time.Second, old.resolveEvery}
	t.Cleanup(func() { clusterTiming = old })
}

type nodeOpts struct {
	roles string
	tls   bool
	pg    *sql.DB
	peers []string // host:port of others
	mods  map[string]*Module
	seen  func(r *http.Request) // if set, called with each request the node gets
}

// A node is an instance of a test cluster on an httptest server.
type node struct {
	s    *Server
	url  string
	ts   *httptest.Server
	hits atomic.Int64 // requests it was sent
	stop func()
}

func newNode(t *testing.T, name string, o nodeOpts) *node {
	t.Helper()
	dir := t.TempDir()
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.update(func(s *State) error {
		s.Users["admin"] = &User{Admin: true}
		s.Logins[hashToken("sess")] = &Login{User: "admin"}
		s.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token")}
		s.Cluster.Key = "test-key"
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	n := &node{s: newServer(ctx, st, o.mods, ""), ts: httptest.NewUnstartedServer(nil)}
	n.s.pg = o.pg
	n.url = "http://" + n.ts.Listener.Addr().String()
	if o.tls {
		if n.ts.TLS, n.s.pin, err = serverTLS(dir); err != nil {
			t.Fatal(err)
		}
		n.url = "https://" + n.ts.Listener.Addr().String()
	}
	if err := n.s.startCluster(strings.Join(o.peers, ","), o.roles, n.url, name, n.ts.Listener.Addr()); err != nil {
		t.Fatal(err)
	}
	h := n.s.handler()
	n.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.hits.Add(1)
		if o.seen != nil {
			o.seen(r)
		}
		h.ServeHTTP(w, r)
	})
	if o.tls {
		n.ts.StartTLS()
	} else {
		n.ts.Start()
	}
	var once sync.Once
	n.stop = func() {
		once.Do(func() {
			cancel()
			n.s.wg.Wait()
			n.ts.Close()
		})
	}
	t.Cleanup(n.stop)
	return n
}

func (n *node) host() string { return n.ts.Listener.Addr().String() }

// state is what n thinks of the member called name: alive, suspect, dead, left, or "" if it doesn't know it.
func (n *node) state(name string) string {
	for _, m := range n.s.cluster.list() {
		if m.Name == name {
			return m.State
		}
	}
	return ""
}

func (n *node) get(t *testing.T, path string, header map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", n.url+path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func meUser(t *testing.T, body string) string {
	t.Helper()
	var me struct{ User string }
	if err := json.Unmarshal([]byte(body), &me); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return me.User
}

func TestClusterGossip(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := newNode(t, "c", nodeOpts{peers: []string{a.host()}})
	waitForT(t, "everyone to know everyone", func() bool {
		for _, n := range []*node{a, b, c} {
			for _, m := range []string{"a", "b", "c"} {
				if n.state(m) != "alive" {
					return false
				}
			}
		}
		return true
	})
	if got := c.s.cluster.alive("query"); len(got) != 3 || got[0].Name != "a" || got[0].Addr != a.url {
		t.Fatalf("alive: %+v", got)
	}

	start := time.Now()
	b.stop()
	waitForT(t, "b to have left", func() bool { return a.state("b") == "left" && c.state("b") == "left" })
	if d := time.Since(start); d >= clusterTiming.deadAfter {
		t.Errorf("hearing that b left took %s, as long as noticing a death", d)
	}

	// c dies: it stops answering, and what it sends isn't signed with the cluster's key any more.
	c.s.st.update(func(st *State) error { st.Cluster.Key = "another-key"; return nil })
	c.ts.Close()
	waitForT(t, "a to suspect c", func() bool { return a.state("c") == "suspect" })
	waitForT(t, "a to think c dead", func() bool { return a.state("c") == "dead" })
	if got := a.s.cluster.owners("1\x00{app=\"x\"}", 3); len(got) != 1 || got[0] != "a" {
		t.Errorf("only a is left on the ring, got %v", got)
	}
	waitForT(t, "a to forget b and c", func() bool { return a.state("b") == "" && a.state("c") == "" })
}

func TestClusterRing(t *testing.T) {
	names := []string{"pi-1", "pi-2", "pi-3", "pi-4", "pi-5"}
	r := newRing(names)
	total := 0.0
	for name, share := range r.shares() {
		total += share
		if share < 0.6/5 || share > 1.4/5 {
			t.Errorf("%s has %.3f of the ring", name, share)
		}
	}
	if total < 0.999 || total > 1.001 {
		t.Errorf("the shares add up to %f", total)
	}
	keys := map[string][]string{}
	for i := range 2000 {
		k := fmt.Sprintf("1\x00{app=\"app-%d\"}", i)
		o := r.owners(k, 3)
		if len(o) != 3 || o[0] == o[1] || o[1] == o[2] || o[0] == o[2] {
			t.Fatalf("owners of %q: %v", k, o)
		}
		keys[k] = o
	}
	if o := r.owners("k", 10); len(o) != 5 {
		t.Errorf("asking for more owners than members: %v", o)
	}
	if o := newRing(names).owners("1\x00{app=\"app-7\"}", 3); fmt.Sprint(o) != fmt.Sprint(keys["1\x00{app=\"app-7\"}"]) {
		t.Errorf("the same members place a key differently: %v", o)
	}
	moved := 0
	more := newRing(append(names, "pi-6"))
	for k, o := range keys {
		if first := more.owners(k, 1)[0]; first != o[0] {
			if first != "pi-6" {
				t.Fatalf("%q moved from %s to %s, not to the new member", k, o[0], first)
			}
			moved++
		}
	}
	if moved < 2000/12 || moved > 2000/3 { // a sixth of them, ideally
		t.Errorf("%d of 2000 keys moved to the new member", moved)
	}
	if newRing(nil).owners("k", 3) != nil {
		t.Error("an empty ring has owners")
	}
}

func TestClusterSigning(t *testing.T) {
	a := newNode(t, "a", nodeOpts{})
	body := []byte(`[]`)
	const path = "/api/cluster/gossip"
	send := func(key, signPath string, at int64, signBody []byte) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("POST", a.url+path, bytes.NewReader(body))
		if key != "" {
			req.Header.Set("X-Unidash-Peer", "x")
			req.Header.Set("X-Unidash-Time", strconv.FormatInt(at, 10))
			req.Header.Set("X-Unidash-Sig", peerSig(key, "POST", signPath, at, signBody))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	now := time.Now().Unix()
	for _, c := range []struct {
		what, key, path string
		at              int64
		body            []byte
	}{
		{"unsigned", "", path, now, body},
		{"signed with another key", "wrong-key", path, now, body},
		{"signed a minute ago", "test-key", path, now - 60, body},
		{"signed a minute ahead", "test-key", path, now + 60, body},
		{"signed for another path", "test-key", "/api/cluster/other", now, body},
		{"signed for another body", "test-key", path, now, []byte(`[{"name":"evil"}]`)},
	} {
		if resp, b := send(c.key, c.path, c.at, c.body); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: %s %s", c.what, resp.Status, b)
		}
	}
	resp, b := send("test-key", path, now, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed: %s %s", resp.Status, b)
	}
	if from, err := a.s.cluster.check("REPLY", path, resp.Header, b); err != nil || from != "a" {
		t.Errorf("the reply: from %q, %v", from, err)
	}
}

func TestClusterActingAs(t *testing.T) {
	a := newNode(t, "a", nodeOpts{})
	signed := func(as string) map[string]string {
		h := http.Header{}
		a.s.cluster.sign(h, "GET", "/api/me", nil)
		out := map[string]string{"X-Unidash-As": as}
		for k := range h {
			out[k] = h.Get(k)
		}
		return out
	}
	if _, body := a.get(t, "/api/me", map[string]string{"X-Unidash-As": "admin"}); meUser(t, body) != "" {
		t.Errorf("an unsigned X-Unidash-As was believed: %s", body)
	}
	if code, body := a.get(t, "/api/me", map[string]string{"X-Unidash-As": "admin", "X-Unidash-Peer": "a", "X-Unidash-Time": "1", "X-Unidash-Sig": "00"}); code != http.StatusUnauthorized {
		t.Errorf("a badly signed request: %d %s", code, body)
	}
	if _, body := a.get(t, "/api/me", signed("admin")); meUser(t, body) != "admin" {
		t.Errorf("a signed request for admin: %s", body)
	}
	if _, body := a.get(t, "/api/me", signed("nobody")); meUser(t, body) != "" {
		t.Errorf("a signed request for an unknown user: %s", body)
	}
	req := httptest.NewRequest("GET", "/api/query", nil)
	req.Header.Set("X-Unidash-As", "*")
	if internal, _ := a.s.bearer(req); internal {
		t.Error("an unsigned X-Unidash-As: * got full access")
	}
}

func TestClusterSettings(t *testing.T) {
	a := newNode(t, "a", nodeOpts{})
	sess := map[string]string{"Cookie": "session=sess"}
	code, body := a.get(t, "/api/cluster/status", sess)
	if code != http.StatusOK || strings.Contains(body, "test-key") || !strings.Contains(body, `"replicas":3`) || !strings.Contains(body, `"folderMax":67108864`) {
		t.Fatalf("status: %d %s", code, body)
	}
	if code, _ := a.get(t, "/api/cluster/status", nil); code != http.StatusUnauthorized {
		t.Errorf("status without login: %d", code)
	}
	put := func(body string) (int, string) {
		req, _ := http.NewRequest("PUT", a.url+"/api/cluster/settings", strings.NewReader(body))
		req.Header.Set("Cookie", "session=sess")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := put(`{"replicas":2,"storage":"local","key":"mine"}`); code != http.StatusOK || strings.Contains(body, "key") {
		t.Fatalf("saving: %d %s", code, body)
	}
	if code, body := put(`{"replicas":2,"storage":"shared"}`); code != http.StatusBadRequest {
		t.Errorf("shared storage without object storage: %d %s", code, body)
	}
	if code, body := put(`{"replicas":2,"storage":"local","folderMax":-1}`); code != http.StatusBadRequest {
		t.Errorf("a negative folder size: %d %s", code, body)
	}
	a.s.st.view(func(st *State) {
		if st.Cluster != (ClusterSettings{Key: "test-key", Replicas: 2, Storage: "local"}) {
			t.Errorf("saved %+v", st.Cluster)
		}
	})
	if !(&Server{}).holds("rules") {
		t.Error("outside cluster mode every lease is held")
	}
}

func TestClusterForward(t *testing.T) {
	fastGossip(t)
	web := newNode(t, "web", nodeOpts{roles: "web"})
	back := logNode(t, "back", nodeOpts{roles: "ingest,query", peers: []string{web.host()}})
	waitForT(t, "the two to know each other", func() bool { return web.state("back") == "alive" && back.state("web") == "alive" })

	before := web.hits.Load()
	if _, body := back.get(t, "/api/me", map[string]string{"Cookie": "session=sess"}); meUser(t, body) != "admin" {
		t.Errorf("forwarded for the logged-in user: %s", body)
	}
	if web.hits.Load() == before {
		t.Error("an instance without the web role answered a web request")
	}
	if _, body := back.get(t, "/api/me", map[string]string{"X-Unidash-As": "admin"}); meUser(t, body) != "" {
		t.Errorf("a client's X-Unidash-As went through: %s", body)
	}

	// Trace and profile queries are the query role's, Tempo's streaming gRPC with its trailers too.
	for path, role := range map[string]string{"/api/spans/search": "query", "/api/profiles/merge": "query", "/api/search": "query",
		"/api/v2/search/tags": "query", "/api/traces/0af7651916cd43dd8448eb211c80319c": "query", "/api/metrics/query_range": "query",
		"/querier.v1.QuerierService/SelectSeries": "query", "/tempopb.StreamingQuerier/Search": "query",
		"/api/traces": "ingest", "/push.v1.PusherService/Push": "ingest", "/api/me": "web"} {
		if got := roleFor(path); got != role {
			t.Errorf("roleFor(%s) = %s, want %s", path, got, role)
		}
	}
	before = back.hits.Load()
	req, _ := http.NewRequest("POST", web.url+"/tempopb.StreamingQuerier/Search", bytes.NewReader([]byte{0, 0, 0, 0, 0}))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Cookie", "session=sess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if back.hits.Load() == before || resp.Trailer.Get("Grpc-Status") != "0" {
		t.Errorf("a streaming search through web: %d %v %v", resp.StatusCode, resp.Header, resp.Trailer)
	}

	// An agent sent to web learns of back, the ingester, and connects there.
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	ag := newAgent(ctx, web.url, "pc-token", nil)
	wg.Go(ag.run)
	waitForT(t, "the agent to connect to the ingester", func() bool { return ag.online.Load() && ag.target().url == back.url })
}

func TestClusterTLSPin(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{tls: true})
	b := newNode(t, "b", nodeOpts{tls: true, peers: []string{a.host()}})
	waitForT(t, "a and b to meet over HTTPS", func() bool { return a.state("b") == "alive" && b.state("a") == "alive" })
	if m := b.s.cluster.alive("web"); len(m) != 2 || m[0].Pin != a.s.pin || m[0].Pin == "" {
		t.Fatalf("b's members: %+v", m)
	}

	// Someone in between with a certificate of its own passes b's first contact on to a.
	target, _ := url.Parse(a.url)
	mitm := httptest.NewTLSServer(&httputil.ReverseProxy{
		Rewrite:   func(pr *httputil.ProxyRequest) { pr.SetURL(target) },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	})
	defer mitm.Close()
	body, _ := json.Marshal(b.s.cluster.list())
	if err := b.s.cluster.gossip(t.Context(), mitm.URL, "", true, body); !errors.Is(err, errNotPeer) {
		t.Errorf("through someone in between: %v", err)
	}
	if err := b.s.cluster.gossip(t.Context(), a.url, "", true, body); err != nil {
		t.Errorf("straight to a: %v", err)
	}
}

func TestClusterLeases(t *testing.T) {
	base := os.Getenv("UNIDASH_TEST_PG")
	if base == "" {
		t.Skip("set UNIDASH_TEST_PG to a PostgreSQL URL to run this")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_leases_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		admin.Close()
	})
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	open := func() *sql.DB {
		db, err := sql.Open("pgx", base+sep+"search_path="+schema)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	oldFor, oldEvery := leaseFor, leaseEvery
	leaseFor, leaseEvery = time.Second, 100*time.Millisecond
	t.Cleanup(func() { leaseFor, leaseEvery = oldFor, oldEvery })

	a := newNode(t, "a", nodeOpts{roles: "rules", pg: open()})
	b := newNode(t, "b", nodeOpts{roles: "rules", pg: open()})
	nodes := []*node{a, b}
	holders := func() (h []*node) {
		for _, n := range nodes {
			if n.s.holds("rules") {
				h = append(h, n)
			}
		}
		return h
	}
	waitForT(t, "one instance to hold the rules lease", func() bool { return len(holders()) == 1 })
	first := holders()[0]
	other := a
	if first == a {
		other = b
	}

	// The holder loses its database: it stops counting on the lease, and only then the other takes it.
	done, both := make(chan struct{}), atomic.Bool{}
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
				if len(holders()) > 1 {
					both.Store(true)
				}
			}
		}
	}()
	first.s.pg.Close()
	waitForT(t, "the other instance to take the lease", func() bool { return other.s.holds("rules") })
	close(done)
	if first.s.holds("rules") || both.Load() {
		t.Error("both instances held the lease at once")
	}

	// A clean stop gives the lease up at once.
	c := newNode(t, "c", nodeOpts{roles: "rules", pg: open()})
	start := time.Now()
	other.stop()
	waitForT(t, "c to take the lease from the stopped instance", func() bool { return c.s.holds("rules") })
	if d := time.Since(start); d >= leaseFor {
		t.Errorf("taking a released lease took %s", d)
	}
	code, body := c.get(t, "/api/cluster/status", map[string]string{"Cookie": "session=sess"})
	if code != http.StatusOK || !strings.Contains(body, `"leases":[{"name":"rules","holder":"c"`) {
		t.Errorf("status: %d %s", code, body)
	}
}

// TestClusterLeaseAtExpiry: an instance waiting for a lease takes it the moment it runs out, not at its next try a
// renewal later.
func TestClusterLeaseAtExpiry(t *testing.T) {
	u := pgURL(t)
	open := func() *sql.DB {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	oldFor, oldEvery := leaseFor, leaseEvery
	leaseFor, leaseEvery = time.Second, 900*time.Millisecond
	t.Cleanup(func() { leaseFor, leaseEvery = oldFor, oldEvery })
	a := newNode(t, "a", nodeOpts{roles: "rules", pg: open()})
	waitForT(t, "a to hold the rules lease", func() bool { return a.s.holds("rules") })
	b := newNode(t, "b", nodeOpts{roles: "rules", pg: open()})
	time.Sleep(2 * leaseEvery) // b has asked, and knows when a's lease runs out
	a.s.pg.Close()
	lost := time.Now() // a renewed at most leaseEvery ago, so its lease runs out within leaseFor
	waitForT(t, "b to take the lease", func() bool { return b.s.holds("rules") })
	if d := time.Since(lost); d > leaseFor+200*time.Millisecond {
		t.Errorf("b took the lease %s after a lost its database", d)
	}
}
