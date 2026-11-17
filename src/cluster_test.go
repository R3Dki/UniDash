package unidash

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// fastGossip shrinks the cluster's timings for a test.
func fastGossip(t testing.TB) {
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
	seen  func(r *http.Request)                             // if set, called with each request the node gets
	serve func(w http.ResponseWriter, r *http.Request) bool // if set, answers the requests it returns true for
}

// A node is an instance of a test cluster on an httptest server.
type node struct {
	s    *Server
	url  string
	ts   *httptest.Server
	hits atomic.Int64 // requests it was sent
	stop func()
}

func newNode(t testing.TB, name string, o nodeOpts) *node {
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
		if o.serve != nil && o.serve(w, r) {
			return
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

	// c dies: it stops answering, and what it sends isn't signed with the cluster's key any more (at once: no handover
	// to the new key, which is for a key made on purpose).
	oldSwitch, oldGrace := keySwitch.Load(), keyGrace.Load()
	keySwitch.Store(0)
	keyGrace.Store(0)
	t.Cleanup(func() { keySwitch.Store(oldSwitch); keyGrace.Store(oldGrace) })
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
			signWith(req.Header, key, "POST", signPath, signBody)
			req.Header.Set("X-Unidash-Time", strconv.FormatInt(at, 10))
			req.Header.Set("X-Unidash-Sig", peerSig(key, "POST", signPath, req.Header))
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
	if from, err := a.s.cluster.check("REPLY", resp.Request.Header.Get("X-Unidash-Sig"), resp.Header); err != nil || from != "a" || bodySum(b) != resp.Header.Get("X-Unidash-Body") {
		t.Errorf("the reply: from %q, %v", from, err)
	}
}

// signWith signs h as an instance called x with key would.
func signWith(h http.Header, key, method, uri string, body []byte) {
	h.Set("X-Unidash-Peer", "x")
	h.Set("X-Unidash-Time", strconv.FormatInt(time.Now().Unix(), 10))
	h.Set("X-Unidash-Nonce", rand.Text())
	h.Set("X-Unidash-Body", bodySum(body))
	h.Set("X-Unidash-Sig", peerSig(key, method, uri, h))
}

func TestClusterActingAs(t *testing.T) {
	a := newNode(t, "a", nodeOpts{})
	signed := func(as string) map[string]string {
		h := http.Header{"X-Unidash-As": {as}}
		a.s.cluster.sign(h, "GET", "/api/me", nil)
		out := map[string]string{}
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
	if _, body := a.get(t, "/api/me", sess); !strings.Contains(body, `"cluster":true`) { // Settings shows Cluster
		t.Errorf("me: %s", body)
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
	if err := b.s.cluster.gossip(t.Context(), member{Addr: mitm.URL}, true, body); !errors.Is(err, errNotPeer) {
		t.Errorf("through someone in between: %v", err)
	}
	if err := b.s.cluster.gossip(t.Context(), member{Addr: a.url}, true, body); err != nil {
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

// TestClusterSignedHeaders: the headers saying who and what a request is for are signed, a signed request is taken
// in once, and it's for the member it names (security review: cluster M2, auth M2).
func TestClusterSignedHeaders(t *testing.T) {
	a := newNode(t, "a", nodeOpts{})
	a.s.st.update(func(st *State) error {
		st.Users["bob"] = &User{Modules: []string{}, Actions: []string{}, Dashboards: map[string]string{}}
		return nil
	})
	signed := func() map[string]string {
		h := http.Header{"X-Unidash-As": {"bob"}, "X-Unidash-Org": {"1"}, "X-Unidash-To": {"a"}}
		a.s.cluster.sign(h, "GET", "/api/me", nil)
		out := map[string]string{}
		for k := range h {
			out[k] = h.Get(k)
		}
		return out
	}
	for k, v := range map[string]string{"X-Unidash-As": "admin", "X-Unidash-Org": "0", "X-Unidash-Forwarded": "1",
		"X-Unidash-Client": "192.0.2.7", "X-Unidash-To": "b", "X-Unidash-Body": bodySum([]byte("x")), "X-Unidash-Peer": "b"} {
		h := signed()
		h[k] = v
		if code, body := a.get(t, "/api/me", h); code != http.StatusUnauthorized {
			t.Errorf("signed for bob, then %s set to %s: %d %s", k, v, code, body)
		}
	}
	h := signed()
	if _, body := a.get(t, "/api/me", h); meUser(t, body) != "bob" {
		t.Fatalf("signed for bob: %s", body)
	}
	if code, body := a.get(t, "/api/me", h); code != http.StatusUnauthorized {
		t.Errorf("the same request again: %d %s", code, body)
	}
	if _, body := a.get(t, "/api/me", signed()); meUser(t, body) != "bob" {
		t.Errorf("a second request for bob: %s", body)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// TestClusterVerifyBeforeBody: a signature is checked before the body is read, the body must be the signed one, and
// strangers' bodies passed on for a role are small (cluster M3, ingest M5). An older instance's signature is named
// on the cluster page.
func TestClusterVerifyBeforeBody(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{roles: "web"})
	var read atomic.Bool
	req := httptest.NewRequest("POST", "/api/cluster/gossip", readFunc(func([]byte) (int, error) { read.Store(true); return 0, io.EOF }))
	signWith(req.Header, "wrong-key", "POST", "/api/cluster/gossip", []byte("[]"))
	if _, err := a.s.cluster.verify(req); err == nil || read.Load() {
		t.Errorf("a wrong signature: %v, body read %v", err, read.Load())
	}
	req = httptest.NewRequest("POST", "/api/cluster/gossip", strings.NewReader(`[{"name":"evil"}]`))
	signWith(req.Header, "test-key", "POST", "/api/cluster/gossip", []byte("[]"))
	if _, err := a.s.cluster.verify(req); err == nil || !strings.Contains(err.Error(), "isn't the one signed") {
		t.Errorf("another body than the signed one: %v", err)
	}

	req = httptest.NewRequest("GET", "/api/cluster/kept", nil) // as UniDash before 2026.11.17 signed
	req.Header.Set("X-Unidash-Peer", "pi-old")
	req.Header.Set("X-Unidash-Time", strconv.FormatInt(time.Now().Unix(), 10))
	req.Header.Set("X-Unidash-Sig", "00")
	if _, err := a.s.cluster.verify(req); !errors.Is(err, errOldSig) {
		t.Errorf("an old signature: %v", err)
	}
	if _, body := a.get(t, "/api/cluster/status", map[string]string{"Cookie": "session=sess"}); !strings.Contains(body, `"oldSigners":["pi-old"]`) {
		t.Errorf("the cluster page doesn't name the old instance: %s", body)
	}

	back := logNode(t, "back", nodeOpts{roles: "ingest,query", peers: []string{a.host()}})
	waitForT(t, "the two to know each other", func() bool { return a.state("back") == "alive" && back.state("a") == "alive" })
	post := func(cookie string, n int) int {
		req, _ := http.NewRequest("POST", back.url+"/api/dashboards", bytes.NewReader(make([]byte, n)))
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("", 2<<20); code != http.StatusRequestEntityTooLarge {
		t.Errorf("2 MB without a login, passed on: %d", code)
	}
	if code := post("session=sess", 2<<20); code == http.StatusRequestEntityTooLarge {
		t.Errorf("2 MB with a login, passed on: %d", code)
	}
}

// TestClusterForwardProxyLogin: a proxy login is judged by the instance the client reached, never by the one it's
// passed on to, which sees the request come from that instance (cluster H1). The client's address goes along,
// signed, for audit entries and devices (cluster L10).
func TestClusterForwardProxyLogin(t *testing.T) {
	fastGossip(t)
	web := newNode(t, "web", nodeOpts{roles: "web"})
	back := logNode(t, "back", nodeOpts{roles: "ingest,query", peers: []string{web.host()}})
	waitForT(t, "the two to know each other", func() bool { return web.state("back") == "alive" && back.state("web") == "alive" })
	trust := func(n *node, trusted string) {
		n.s.st.update(func(st *State) error {
			st.Login.Proxy = ProxySettings{Header: "Remote-User", Trusted: []string{trusted}}
			return nil
		})
	}
	trust(web, "127.0.0.0/8") // back's address, as a proxy network covering the other instances
	trust(back, "192.0.2.1")  // not the client's
	if _, body := back.get(t, "/api/me", map[string]string{"Remote-User": "admin"}); meUser(t, body) != "" {
		t.Errorf("a stranger's proxy-login header, passed on: %s", body)
	}
	trust(back, "127.0.0.0/8") // now the client is back's trusted proxy: back logs them in and passes the user on
	if _, body := back.get(t, "/api/me", map[string]string{"Remote-User": "admin"}); meUser(t, body) != "admin" {
		t.Errorf("a trusted proxy's login, passed on: %s", body)
	}

	r := httptest.NewRequest("GET", "/api/me", nil)
	r.RemoteAddr = "127.0.0.1:1"
	r.Header.Set("Remote-User", "admin")
	r.Header.Set("X-Unidash-Client", "192.0.2.7")
	if remoteHost(r) == "192.0.2.7" {
		t.Error("an unsigned client address was believed")
	}
	r = r.WithContext(context.WithValue(r.Context(), peerKey{}, "back"))
	if _, _, ok := web.s.proxyUser(r); ok {
		t.Error("a request signed by another instance logged in by the proxy's header")
	}
	if h := remoteHost(r); h != "192.0.2.7" {
		t.Errorf("a passed-on request's client address: %s", h)
	}
}

// TestClusterNewKey: a server admin makes a new cluster key; the instances sign with it from then on (cluster info 12).
func TestClusterNewKey(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{})
	req, _ := http.NewRequest("POST", a.url+"/api/cluster/key", nil)
	req.Header.Set("Cookie", "session=sess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || a.s.cluster.key() == "test-key" || a.s.cluster.key() == "" {
		t.Fatalf("a new key: %s", resp.Status)
	}
	oldSigned := func() int {
		h := http.Header{}
		signWith(h, "test-key", "GET", "/api/me", nil)
		code, _ := a.get(t, "/api/me", map[string]string{"X-Unidash-Peer": "x", "X-Unidash-Time": h.Get("X-Unidash-Time"),
			"X-Unidash-Nonce": h.Get("X-Unidash-Nonce"), "X-Unidash-Body": h.Get("X-Unidash-Body"), "X-Unidash-Sig": h.Get("X-Unidash-Sig")})
		return code
	}
	// For a while after the change it still signs with the old key, and takes it, so no instance refuses a request
	// before it has the new one.
	if k := a.s.cluster.signKey(); k != "test-key" {
		t.Errorf("signs with %q right after the change, not the old key", k)
	}
	if code := oldSigned(); code == http.StatusUnauthorized {
		t.Errorf("signed with the old key during the grace: %d", code)
	}
	oldSwitch, oldGrace := keySwitch.Load(), keyGrace.Load()
	keySwitch.Store(0)
	keyGrace.Store(0)
	t.Cleanup(func() { keySwitch.Store(oldSwitch); keyGrace.Store(oldGrace) })
	if k := a.s.cluster.signKey(); k == "test-key" || k != a.s.cluster.key() {
		t.Errorf("signs with %q after the switch, not the new key", k)
	}
	if code := oldSigned(); code != http.StatusUnauthorized {
		t.Errorf("signed with the old key after the grace: %d", code)
	}
}

func TestDBFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "db")
	os.WriteFile(f, []byte("postgres://u:secret@db/unidash\n"), 0o600)
	if got := dbURL("", f); got != "postgres://u:secret@db/unidash" {
		t.Errorf("from the file: %q", got)
	}
	if got := dbURL("postgres://x", ""); got != "postgres://x" {
		t.Errorf("without a file: %q", got)
	}
}
