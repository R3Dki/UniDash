package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// liveTimings shrinks the timings of live data between instances for a test. Call it before making nodes.
func liveTimings(t *testing.T) {
	oldEvery, oldFor := liveEvery, mirrorFor
	liveEvery, mirrorFor = 50*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() { liveEvery, mirrorFor = oldEvery, oldFor })
}

// tailModule writes the agent module "tail", which sends each line added to the file it returns and answers the
// action ping with "pong $ARG_X". It returns the modules' folder too.
func tailModule(t *testing.T) (mods, lines string) {
	dir := t.TempDir()
	lines, mods = filepath.Join(dir, "lines"), filepath.Join(dir, "mods")
	os.WriteFile(lines, nil, 0o644)
	writeModule(t, mods, "tail", `{"name":"Tail","keep":10,"actions":[{"name":"ping","label":"Ping"}]}`)
	os.WriteFile(filepath.Join(mods, "tail", "run"), []byte("#!/bin/sh\nif [ \"$1\" = ping ]; then echo \"pong $ARG_X\"; exit 0; fi\nexec tail -n +1 -f '"+lines+"'\n"), 0o755)
	return mods, lines
}

func addLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		fmt.Fprintln(f, l)
	}
	f.Close()
}

// startAgent runs an agent with the modules in mods until the test ends, or until stop.
func startAgent(t *testing.T, url, token, mods string) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	a := newAgent(ctx, url, token, loadModules(mods))
	var wg sync.WaitGroup
	wg.Go(a.run)
	stop = func() {
		cancel()
		wg.Wait()
	}
	t.Cleanup(stop)
	return stop
}

func startLive(ns ...*node) {
	for _, n := range ns {
		n.s.startLive()
	}
}

func meet(t *testing.T, ns ...*node) {
	t.Helper()
	waitForT(t, "the instances to know each other", func() bool {
		for _, n := range ns {
			for _, o := range ns {
				if n.state(o.s.cluster.name) != "alive" {
					return false
				}
			}
		}
		return true
	})
}

func keeps(n *node, id string) int {
	f := n.s.hub.lookup(id)
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.msgs)
}

func offline(n *node, id string) bool {
	f := n.s.hub.lookup(id)
	if f == nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.off
}

// says is what n heard from member of the feed.
func says(n *node, id, member string) (liveStatus, bool) {
	l := n.s.cluster.live
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.says[id][member]
	return st, ok
}

// sends says whether n's stream to member follows the feed.
func sends(n *node, member, id string) bool {
	l := n.s.cluster.live
	l.mu.Lock()
	ps := l.streams[member]
	l.mu.Unlock()
	if ps == nil {
		return false
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return slices.ContainsFunc(ps.c.feeds, func(f *feed) bool { return f.id == id })
}

func connected(n *node, agent string) bool {
	n.s.mu.Lock()
	defer n.s.mu.Unlock()
	return n.s.agents[agent] != nil
}

func (n *node) post(t *testing.T, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", n.url+path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A viewer reads a live stream as the admin: a dashboard's events, or /api/stream.
type viewer struct {
	mu     sync.Mutex
	frames []struct {
		F   string
		D   json.RawMessage
		Off *bool
	}
	stop func()
}

func watchLive(t *testing.T, n *node, path string) *viewer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", n.url+path, nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s: %s %s", path, resp.Status, b)
	}
	v := &viewer{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			var f struct {
				F   string
				D   json.RawMessage
				Off *bool
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(sc.Text(), "data: ")), &f) == nil && f.F != "" {
				v.mu.Lock()
				v.frames = append(v.frames, f)
				v.mu.Unlock()
			}
		}
	}()
	v.stop = func() {
		cancel()
		resp.Body.Close()
		<-done
	}
	t.Cleanup(v.stop)
	return v
}

// data is the messages the viewer got from the feed, in order.
func (v *viewer) data(id string) (out []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, f := range v.frames {
		if f.F == id && f.D != nil {
			out = append(out, string(f.D))
		}
	}
	return out
}

// offline is the feed's statuses as the viewer got them: true for offline.
func (v *viewer) offline(id string) (out []bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, f := range v.frames {
		if f.F == id && f.Off != nil {
			out = append(out, *f.Off)
		}
	}
	return out
}

// TestClusterLiveMirror: a viewer on b gets the feed of an agent connected to a, starting with what a kept, and
// b lets the mirror go a while after its last viewer.
func TestClusterLiveMirror(t *testing.T) {
	fastGossip(t)
	liveTimings(t)
	mods, lines := tailModule(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	b.s.st.update(func(st *State) error {
		st.Dashboards["d"] = &Dashboard{Slug: "d", Name: "D", Widgets: []*Widget{{ID: "w", Feed: "pc/tail", W: 4, H: 3}}}
		return nil
	})
	startLive(a, b)
	meet(t, a, b)
	addLines(t, lines, `{"n":1}`, `{"n":2}`, `{"n":3}`)
	startAgent(t, a.url, "pc-token", mods)
	waitForT(t, "a to keep three messages", func() bool { return keeps(a, "pc/tail") == 3 })

	v := watchLive(t, b, "/api/dashboards/d/events")
	waitForT(t, "the viewer on b to get what a kept", func() bool { return len(v.data("pc/tail")) >= 3 })
	addLines(t, lines, `{"n":4}`)
	waitForT(t, "the viewer on b to get a new message", func() bool { return len(v.data("pc/tail")) >= 4 })
	if got := strings.Join(v.data("pc/tail"), " "); got != `{"n":1} {"n":2} {"n":3} {"n":4}` {
		t.Errorf("the viewer on b got %s", got)
	}
	if offline(b, "pc/tail") || keeps(b, "pc/tail") != 4 {
		t.Errorf("b's mirror: offline %v, keeps %d", offline(b, "pc/tail"), keeps(b, "pc/tail"))
	}
	if code, body := b.get(t, "/api/feeds/pc/tail", map[string]string{"Cookie": "session=sess"}); code != http.StatusOK || !strings.Contains(body, `"connected":true`) {
		t.Errorf("the feed's API on b: %d %s", code, body)
	}

	v.stop()
	waitForT(t, "b to let the mirror go", func() bool { return keeps(b, "pc/tail") == 0 && offline(b, "pc/tail") })
	waitForT(t, "a to stop sending it", func() bool { return !sends(a, "b", "pc/tail") })
	b.s.cluster.live.lmu.Lock()
	_, own := b.s.cluster.live.local["pc/tail"]
	b.s.cluster.live.lmu.Unlock()
	if own {
		t.Error("b took a's status of the feed as its own")
	}
}

// TestClusterLiveModules: "*/tail" on either instance gets the tail feeds of the agents on both.
func TestClusterLiveModules(t *testing.T) {
	fastGossip(t)
	liveTimings(t)
	mods, lines := tailModule(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	for _, n := range []*node{a, b} {
		n.s.st.update(func(st *State) error {
			st.Agents["pc2"] = &AgentInfo{Token: hashToken("pc2-token")}
			return nil
		})
	}
	startLive(a, b)
	meet(t, a, b)
	addLines(t, lines, `{"n":1}`)
	startAgent(t, a.url, "pc-token", mods)
	startAgent(t, b.url, "pc2-token", mods)
	for _, n := range []*node{a, b} {
		v := watchLive(t, n, "/api/stream?feeds=*/tail")
		waitForT(t, "both agents' feeds on "+n.s.cluster.name, func() bool {
			return len(v.data("pc/tail")) > 0 && len(v.data("pc2/tail")) > 0
		})
		if got := v.offline("pc/tail"); len(got) == 0 || got[len(got)-1] {
			t.Errorf("on %s, pc/tail went %v", n.s.cluster.name, got)
		}
	}
}

// TestClusterLiveMove: an agent moves from a to b while a viewer on c watches: the viewer never sees it offline.
func TestClusterLiveMove(t *testing.T) {
	fastGossip(t)
	liveTimings(t)
	mods, lines := tailModule(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := newNode(t, "c", nodeOpts{peers: []string{a.host()}})
	c.s.st.update(func(st *State) error {
		st.Dashboards["d"] = &Dashboard{Slug: "d", Name: "D", Widgets: []*Widget{{ID: "w", Feed: "pc/tail", W: 4, H: 3}}}
		return nil
	})
	startLive(a, b, c)
	meet(t, a, b, c)
	addLines(t, lines, `{"n":1}`)
	stopA := startAgent(t, a.url, "pc-token", mods)
	v := watchLive(t, c, "/api/dashboards/d/events")
	waitForT(t, "the viewer on c to get the feed", func() bool { return len(v.data("pc/tail")) > 0 })
	waitForT(t, "b to send c the feed once it has it", func() bool { return sends(b, "c", "pc/tail") })

	// The agent connects to b before a notices it's gone.
	stopB := startAgent(t, b.url, "pc-token", mods)
	waitForT(t, "c to hear pc is on b", func() bool { st, ok := says(c, "pc/tail", "b"); return ok && !st.Off })
	stopA()
	waitForT(t, "c to hear pc left a", func() bool { st, ok := says(c, "pc/tail", "a"); return ok && st.Off })
	addLines(t, lines, `{"n":2}`)
	waitForT(t, "the viewer on c to get b's messages", func() bool { return slices.Contains(v.data("pc/tail"), `{"n":2}`) })
	got := v.offline("pc/tail")
	if i := slices.Index(got, false); i < 0 || slices.Contains(got[i:], true) {
		t.Errorf("the viewer on c saw pc go %v", got)
	}

	stopB()
	waitForT(t, "the viewer on c to see pc offline once it's gone from b too", func() bool {
		got := v.offline("pc/tail")
		return got[len(got)-1]
	})
}

// TestClusterLiveForward: actions on an agent's feed go to the instance it's connected to, and their answers and
// errors come back; the instance the user called audits them, once.
func TestClusterLiveForward(t *testing.T) {
	fastGossip(t)
	liveTimings(t)
	mods, _ := tailModule(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := newNode(t, "c", nodeOpts{peers: []string{a.host()}})
	for _, n := range []*node{a, b, c} {
		n.s.st.update(func(st *State) error {
			st.Agents["pc2"] = &AgentInfo{Token: hashToken("pc2-token")}
			st.Dashboards["d"] = &Dashboard{Slug: "d", Name: "D", Widgets: []*Widget{{ID: "w", Feed: "pc/tail", W: 4, H: 3}}}
			return nil
		})
	}
	startLive(a, b, c)
	meet(t, a, b, c)
	startAgent(t, a.url, "pc-token", mods)
	waitForT(t, "the agent to connect to a", func() bool { return connected(a, "pc") })

	if code, body := c.post(t, "/api/feeds/pc/tail/actions/ping", `{"args":{"x":"hi"}}`); code != http.StatusOK || strings.TrimSpace(body) != "pong hi" {
		t.Errorf("an action through c: %d %s", code, body)
	}
	if code, body := c.post(t, "/api/dashboards/d/widgets/w/actions/ping", `{"args":{"x":"there"}}`); code != http.StatusOK || strings.TrimSpace(body) != "pong there" {
		t.Errorf("a widget's action through c: %d %s", code, body)
	}
	if code, body := b.post(t, "/api/feeds/pc/tail/actions/nope", ""); code != http.StatusNotFound {
		t.Errorf("an unknown action through b: %d %s", code, body)
	}
	if code, body := c.post(t, "/api/feeds/pc2/tail/actions/ping", ""); code != http.StatusConflict {
		t.Errorf("an action on an agent connected nowhere: %d %s", code, body)
	}

	audit := func(n *node) string {
		_, body := n.get(t, "/api/audit", map[string]string{"Cookie": "session=sess"})
		return body
	}
	waitForT(t, "c to audit the action", func() bool { return strings.Count(audit(c), "Pressed ping on pc/tail") == 2 })
	if body := audit(a); strings.Contains(body, "Pressed") {
		t.Errorf("a audited the actions c passed on: %s", body)
	}
}

// TestClusterLiveStreamAuth: only members of the cluster open and steer streams.
func TestClusterLiveStreamAuth(t *testing.T) {
	a := newNode(t, "a", nodeOpts{})
	send := func(method, path, key string, sig string) int {
		t.Helper()
		req, _ := http.NewRequest(method, a.url+path, strings.NewReader("{}"))
		if key != "" || sig != "" {
			now := time.Now().Unix()
			req.Header.Set("X-Unidash-Peer", "x")
			req.Header.Set("X-Unidash-Time", strconv.FormatInt(now, 10))
			if sig == "" {
				sig = peerSig(key, method, path, now, []byte("{}"))
			}
			req.Header.Set("X-Unidash-Sig", sig)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct{ what, method, path, key, sig string }{
		{"an unsigned stream", "GET", "/api/cluster/stream", "", ""},
		{"a forged stream", "GET", "/api/cluster/stream", "", "00"},
		{"a stream signed with another key", "GET", "/api/cluster/stream", "wrong-key", ""},
		{"an unsigned change of a stream", "PUT", "/api/cluster/stream", "", ""},
		{"a change of a stream signed with another key", "PUT", "/api/cluster/stream", "wrong-key", ""},
		{"an unsigned question", "POST", "/api/cluster/who?agent=pc", "", ""},
	} {
		if code := send(c.method, c.path, c.key, c.sig); code != http.StatusUnauthorized {
			t.Errorf("%s: %d", c.what, code)
		}
	}
	if code := send("GET", "/api/cluster/stream", "test-key", ""); code != http.StatusOK {
		t.Errorf("a signed stream: %d", code)
	}
	if code := send("POST", "/api/cluster/who?agent=pc", "test-key", ""); code != http.StatusNotFound {
		t.Errorf("asking for an agent that isn't here: %d", code)
	}
}

// TestClusterLiveServerModule: a server source runs on one instance of the cluster, its feed and actions reach
// the others, and it moves when that instance stops.
func TestClusterLiveServerModule(t *testing.T) {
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
	oldSave := sourceSaveEvery
	leaseFor, leaseEvery, sourceSaveEvery = time.Second, 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { leaseFor, leaseEvery, sourceSaveEvery = oldFor, oldEvery, oldSave })
	fastGossip(t)
	liveTimings(t)
	dir := t.TempDir()
	starts, mods := filepath.Join(dir, "starts"), filepath.Join(dir, "mods")
	writeModule(t, mods, "job", `{"name":"Job","keep":5,"actions":[{"name":"where","label":"Where"}]}`)
	os.WriteFile(filepath.Join(mods, "job", "run"), []byte("#!/bin/sh\nif [ \"$1\" = where ]; then echo \"$UNIDASH_STATE\"; exit 0; fi\n"+
		"echo \"$UNIDASH_STATE\" >> '"+starts+"'\necho started >> \"$UNIDASH_STATE/runs\"\n"+
		"trap 'echo stopped >> \"$UNIDASH_STATE/runs\"; exit 0' TERM\nwhile :; do echo '{\"up\":1}'; sleep 0.05; done\n"), 0o755)
	jobNode := func(name string, peers ...string) *node {
		n := newNode(t, name, nodeOpts{pg: open(), peers: peers, mods: loadModules(mods)})
		n.s.st.update(func(st *State) error {
			st.Instances["job"] = &Instance{Module: "job", Settings: map[string]string{}}
			return nil
		})
		return n
	}
	a := jobNode("a")
	b := jobNode("b", a.host())
	nodes := []*node{a, b}
	var stopped atomic.Pointer[node] // its runners stay listed, but they're gone
	running := func(n *node) bool {
		if stopped.Load() == n {
			return false
		}
		n.s.mu.Lock()
		defer n.s.mu.Unlock()
		return n.s.runners["job"] != nil
	}
	done, both := make(chan struct{}), atomic.Bool{}
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
				if n := slices.IndexFunc(nodes, running); n >= 0 && slices.ContainsFunc(nodes[n+1:], running) {
					both.Store(true)
				}
			}
		}
	}()
	t.Cleanup(func() { close(done) })
	meet(t, a, b)
	startLive(a, b)
	waitForT(t, "one instance to run the source", func() bool { return running(a) != running(b) })
	holder, other := a, b
	if running(b) {
		holder, other = b, a
	}
	if !holder.s.holds("module:job") || other.s.holds("module:job") {
		t.Error("the source doesn't run on the holder of its lease")
	}
	time.Sleep(3 * leaseFor)
	if b, _ := os.ReadFile(starts); strings.Count(string(b), "\n") != 1 {
		t.Errorf("the source started:\n%s", b)
	}

	v := watchLive(t, other, "/api/stream?feeds=server/job")
	waitForT(t, "the source's messages on the other instance", func() bool { return len(v.data("server/job")) > 0 })
	if code, body := other.post(t, "/api/feeds/server/job/actions/where", ""); code != http.StatusOK || strings.TrimSpace(body) != holder.s.stateDir("job") {
		t.Errorf("an action through the other instance: %d %s, not %s", code, body, holder.s.stateDir("job"))
	}

	holder.stop()
	stopped.Store(holder)
	waitForT(t, "the source to move", func() bool { return running(other) })
	// The runner is there before its script writes the line, which takes a while under load.
	waitForT(t, "the source's second start", func() bool { b, _ := os.ReadFile(starts); return strings.Count(string(b), "\n") >= 2 })
	if b, _ := os.ReadFile(starts); strings.Count(string(b), "\n") != 2 || !strings.HasSuffix(string(b), other.s.stateDir("job")+"\n") {
		t.Errorf("the source started:\n%s", b)
	}
	if both.Load() {
		t.Error("the source ran on both instances at once")
	}
	// Its folder came along: what the first instance wrote, also as it stopped, then the second's start.
	runs := filepath.Join(other.s.stateDir("job"), "runs")
	waitForT(t, "the source to start on the other instance", func() bool {
		b, _ := os.ReadFile(runs)
		return strings.HasSuffix(string(b), "started\n")
	})
	if b, _ := os.ReadFile(runs); string(b) != "started\nstopped\nstarted\n" {
		t.Errorf("the other instance's runs file:\n%s", b)
	}
}

// TestClusterSourceMovesBack: a server source goes back to its first choice once that instance is back and has been
// up for settleFor; is handed to an incarnation of it only once, so one that doesn't take it doesn't get it again; and
// never goes to an instance without its module, even one the hash puts first.
func TestClusterSourceMovesBack(t *testing.T) {
	u := pgURL(t)
	oldFor, oldEvery, oldSave, oldSettle := leaseFor, leaseEvery, sourceSaveEvery, settleFor
	leaseFor, leaseEvery, sourceSaveEvery, settleFor = time.Second, 100*time.Millisecond, 100*time.Millisecond, time.Second
	t.Cleanup(func() { leaseFor, leaseEvery, sourceSaveEvery, settleFor = oldFor, oldEvery, oldSave, oldSettle })
	fastGossip(t)
	liveTimings(t)
	dir := t.TempDir()
	starts, mods := filepath.Join(dir, "starts"), filepath.Join(dir, "mods")
	writeModule(t, mods, "job", `{"name":"Job"}`)
	os.WriteFile(filepath.Join(mods, "job", "run"), []byte("#!/bin/sh\necho \"$UNIDASH_STATE\" >> '"+starts+"'\n"+
		"while :; do echo '{\"up\":1}'; sleep 0.05; done\n"), 0o755)
	src := "" // c is its first choice among all three, a among those with the module
	for i := 0; src == ""; i++ {
		n := fmt.Sprintf("job-%d", i)
		if rendezvous([]member{{Name: "a"}, {Name: "b"}, {Name: "c"}}, "module:"+n) == "c" && rendezvous([]member{{Name: "a"}, {Name: "b"}}, "module:"+n) == "a" {
			src = n
		}
	}
	var nodes []*node
	var mu sync.Mutex
	start := func(name string, withModule, withPG bool, peers ...string) *node {
		o := nodeOpts{peers: peers}
		if withModule {
			o.mods = loadModules(mods)
		}
		if withPG {
			db, err := sql.Open("pgx", u)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			o.pg = db
		}
		n := newNode(t, name, o)
		n.s.st.update(func(st *State) error {
			st.Instances[src] = &Instance{Module: "job", Settings: map[string]string{}}
			return nil
		})
		mu.Lock()
		nodes = append(nodes, n)
		mu.Unlock()
		return n
	}
	gone := map[*node]bool{}
	stop := func(n *node) {
		n.stop()
		mu.Lock()
		gone[n] = true
		mu.Unlock()
	}
	running := func() (out []*node) {
		mu.Lock()
		defer mu.Unlock()
		for _, n := range nodes {
			n.s.mu.Lock()
			if !gone[n] && n.s.runners[src] != nil {
				out = append(out, n)
			}
			n.s.mu.Unlock()
		}
		return out
	}
	done, both := make(chan struct{}), atomic.Bool{}
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Millisecond):
				if len(running()) > 1 {
					both.Store(true)
				}
			}
		}
	}()
	t.Cleanup(func() { close(done) })
	runsOn := func(n *node) func() bool {
		return func() bool { r := running(); return len(r) == 1 && r[0] == n }
	}
	startsOn := func(want ...*node) {
		t.Helper()
		var lines []string
		for _, n := range want {
			lines = append(lines, n.s.stateDir(src))
		}
		wanted := strings.Join(lines, "\n") + "\n"
		waitForT(t, "the source's starts", func() bool { b, _ := os.ReadFile(starts); return len(b) >= len(wanted) })
		if b, _ := os.ReadFile(starts); string(b) != wanted {
			t.Fatalf("the source started in:\n%s\nnot in:\n%s", b, wanted)
		}
	}

	a := start("a", true, true)
	b := start("b", true, true, a.host())
	c := start("c", false, true, a.host())
	meet(t, a, b, c)
	startLive(a, b, c)
	waitForT(t, "the source to run on a", runsOn(a))
	time.Sleep(2 * settleFor)
	startsOn(a)

	stop(a)
	waitForT(t, "the source to move to b", runsOn(b))
	startsOn(a, b)

	// a comes back without a database, so it can't take the lease: b hands it over once, then takes it back.
	a2 := start("a", true, false, b.host())
	meet(t, a2, b, c)
	startLive(a2)
	waitForT(t, "b to hand the source over and take it back", func() bool { b, _ := os.ReadFile(starts); return strings.Count(string(b), "\n") == 3 })
	time.Sleep(3 * settleFor)
	startsOn(a, b, b)

	// a comes back for real: the source returns to it once it's been up for settleFor.
	stop(a2)
	a3 := start("a", true, true, b.host())
	back := time.Now()
	meet(t, a3, b, c)
	startLive(a3)
	waitForT(t, "the source to return to a", runsOn(a3))
	if d := time.Since(back); d < settleFor {
		t.Errorf("the source returned %s after a came back, before it settled", d)
	}
	startsOn(a, b, b, a3)
	if both.Load() {
		t.Error("the source ran on two instances at once")
	}
}

// TestClusterSourceFolderParts: a source's folder goes to the database in parts, so a big file follows it to another
// instance; a file that didn't change isn't copied again; a folder over the cluster's limit isn't copied; and a table
// made before parts gets them.
func TestClusterSourceFolderParts(t *testing.T) {
	u := pgURL(t)
	open := func() *sql.DB {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open()
	if _, err := db.Exec(`CREATE TABLE unidash_source_files (source text NOT NULL, path text NOT NULL, data bytea NOT NULL,
		PRIMARY KEY (source, path)); INSERT INTO unidash_source_files VALUES ('old', 'state', 'kept')`); err != nil {
		t.Fatal(err)
	}
	a := newNode(t, "a", nodeOpts{pg: open()})
	waitForT(t, "a to hold the rules lease, its tables made", func() bool { return a.s.holds("rules") })
	if err := a.s.loadSource("old"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(a.s.stateDir("old"), "state")); string(b) != "kept" {
		t.Errorf("a copy from before parts: %q", b)
	}

	a.s.st.update(func(st *State) error { // a source of a module no instance has, so it runs nowhere; its folder is copied
		if st.Instances == nil {
			st.Instances = map[string]*Instance{}
		}
		st.Instances["job"] = &Instance{Module: "nowhere"}
		return nil
	})
	dir := a.s.stateDir("job")
	big, small := filepath.Join(dir, "big"), filepath.Join(dir, "sub", "small")
	data := make([]byte, 2*sourcePart+5)
	rand.Read(data)
	os.MkdirAll(filepath.Dir(small), 0o700)
	os.WriteFile(big, data, 0o600)
	os.WriteFile(small, []byte("one"), 0o600)
	a.s.saveSource(t.Context(), "job")
	rows := func(p string) (n int, xmins string) {
		t.Helper()
		if err := db.QueryRow(`SELECT count(*), coalesce(string_agg(xmin::text, ',' ORDER BY part), '') FROM unidash_source_files
			WHERE source = 'job' AND path = $1`, p).Scan(&n, &xmins); err != nil {
			t.Fatal(err)
		}
		return n, xmins
	}
	n, before := rows("big")
	if n != 3 {
		t.Errorf("the big file is in %d rows, not 3", n)
	}
	os.WriteFile(small, []byte("two!"), 0o600)
	a.s.saveSource(t.Context(), "job")
	if _, after := rows("big"); after != before {
		t.Error("the big file was copied again, though it didn't change")
	}

	b := newNode(t, "b", nodeOpts{pg: open()})
	if err := b.s.loadSource("job"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.s.stateDir("job"), "big")); !bytes.Equal(got, data) {
		t.Errorf("the big file came back as %d bytes, not the %d written", len(got), len(data))
	}
	if got, _ := os.ReadFile(filepath.Join(b.s.stateDir("job"), "sub", "small")); string(got) != "two!" {
		t.Errorf("the small file came back as %q", got)
	}

	// Shrunk to one part, then the folder is over the cluster's limit, so it stays as last copied.
	os.WriteFile(big, data[:10], 0o600)
	a.s.saveSource(t.Context(), "job")
	if n, _ := rows("big"); n != 1 {
		t.Errorf("the shrunk file is in %d rows", n)
	}
	a.s.st.update(func(st *State) error { st.Cluster.FolderMax = 8; return nil })
	os.WriteFile(small, []byte("three"), 0o600)
	a.s.saveSource(t.Context(), "job")
	var got []byte
	db.QueryRow(`SELECT data FROM unidash_source_files WHERE source = 'job' AND path = 'sub/small'`).Scan(&got)
	if string(got) != "two!" {
		t.Errorf("a folder over the limit was copied: %q", got)
	}
}

// TestClusterSourceSlowCopy: a copy of one source's folder that's held up doesn't hold up starting another source.
func TestClusterSourceSlowCopy(t *testing.T) {
	u := pgURL(t)
	open := func() *sql.DB {
		db, err := sql.Open("pgx", u)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	oldFor, oldEvery, oldSave := leaseFor, leaseEvery, sourceSaveEvery
	leaseFor, leaseEvery, sourceSaveEvery = time.Second, 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { leaseFor, leaseEvery, sourceSaveEvery = oldFor, oldEvery, oldSave })
	fastGossip(t)
	liveTimings(t)
	mods := filepath.Join(t.TempDir(), "mods")
	writeModule(t, mods, "job", `{"name":"Job"}`)
	os.WriteFile(filepath.Join(mods, "job", "run"), []byte("#!/bin/sh\necho started >> \"$UNIDASH_STATE/runs\"\n"+
		"while :; do echo '{\"up\":1}'; sleep 0.05; done\n"), 0o755)
	a := newNode(t, "a", nodeOpts{pg: open(), mods: loadModules(mods)})
	a.s.st.update(func(st *State) error {
		st.Instances["slow"] = &Instance{Module: "job", Settings: map[string]string{}}
		return nil
	})
	startLive(a)
	running := func(name string) bool {
		a.s.mu.Lock()
		defer a.s.mu.Unlock()
		return a.s.runners[name] != nil
	}
	db := open()
	copied := func(want string) func() bool {
		return func() bool {
			var data []byte
			db.QueryRow(`SELECT data FROM unidash_source_files WHERE source = 'slow' AND path = 'runs'`).Scan(&data)
			return string(data) == want
		}
	}
	waitForT(t, "slow's folder in the database", copied("started\n"))

	// slow's next copy waits for this lock on its rows, as on a slow database.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT 1 FROM unidash_source_files WHERE source = 'slow' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(filepath.Join(a.s.stateDir("slow"), "runs"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("more\n")
	f.Close()
	time.Sleep(3 * sourceSaveEvery) // its copy is under way, and stuck

	a.s.st.update(func(st *State) error {
		st.Instances["fast"] = &Instance{Module: "job", Settings: map[string]string{}}
		return nil
	})
	waitForT(t, "fast to start while slow's copy is stuck", func() bool { return running("fast") })
	if copied("started\nmore\n")() {
		t.Error("slow's copy wasn't held up")
	}
	tx.Rollback()
	waitForT(t, "slow's copy to go through", copied("started\nmore\n"))
}

// TestClusterLiveAgents: the agents list, an agent's settings and the feed list on b show an agent connected to a,
// with a's numbers and name. One instance alone names no instance.
func TestClusterLiveAgents(t *testing.T) {
	fastGossip(t)
	liveTimings(t)
	mods, _ := tailModule(t)
	a := newNode(t, "a", nodeOpts{})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	startLive(a, b)
	meet(t, a, b)
	startAgent(t, a.url, "pc-token", mods)
	waitForT(t, "the agent to connect to a", func() bool { return connected(a, "pc") })
	b.s.st.update(func(st *State) error { // as a saved it, in the state they'd share in PostgreSQL
		st.Agents["pc"].Modules = []string{"agent", "tail"}
		return nil
	})
	sess := map[string]string{"Cookie": "session=sess"}

	var agents []struct {
		Name, Address, Instance string
		Online                  bool
	}
	_, body := b.get(t, "/api/agents", sess)
	json.Unmarshal([]byte(body), &agents)
	if len(agents) != 1 || !agents[0].Online || agents[0].Instance != "a" || agents[0].Address == "" {
		t.Errorf("the agents on b: %s", body)
	}

	var feeds []struct {
		ID       string
		Online   bool
		Manifest *Manifest
	}
	_, body = b.get(t, "/api/feeds", sess)
	json.Unmarshal([]byte(body), &feeds)
	if i := slices.IndexFunc(feeds, func(f struct {
		ID       string
		Online   bool
		Manifest *Manifest
	}) bool {
		return f.ID == "pc/tail"
	}); i < 0 || !feeds[i].Online || feeds[i].Manifest == nil || feeds[i].Manifest.Name != "Tail" {
		t.Errorf("the feeds on b: %s", body)
	}

	var cfg struct {
		Online   bool
		Instance string
		Modules  map[string]struct{ Manifest *Manifest }
	}
	_, body = b.get(t, "/api/agents/pc/config", sess)
	json.Unmarshal([]byte(body), &cfg)
	if !cfg.Online || cfg.Instance != "a" || cfg.Modules["tail"].Manifest == nil {
		t.Errorf("pc's settings on b: %s", body)
	}

	g := newRig(t, nil)
	g.agent()
	waitForT(t, "the agent to connect", func() bool {
		g.s.mu.Lock()
		defer g.s.mu.Unlock()
		return g.s.agents["pc"] != nil
	})
	for _, path := range []string{"/api/agents", "/api/agents/pc/config"} {
		if _, body := g.call("GET", path, "sess", ""); strings.Contains(body, "instance") {
			t.Errorf("%s on one instance: %s", path, body)
		}
	}
}
