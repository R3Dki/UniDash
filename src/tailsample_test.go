package unidash

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSamplingPolicy(t *testing.T) {
	t.Parallel()
	c := TraceSettings{KeepErrors: true, SlowerThan: 1, Share: 0, Services: map[string]float64{"checkout": 100}}
	tr := func(err bool, dur time.Duration, svc string) *tailTrace {
		return &tailTrace{id: randHex(32), err: err, start: 1e9, end: 1e9 + int64(dur), service: svc}
	}
	if !c.keep(tr(true, time.Millisecond, "api")) || !c.keep(tr(false, 2*time.Second, "api")) {
		t.Error("errors and slow traces are kept")
	}
	if c.keep(tr(false, time.Second, "api")) {
		t.Error("a trace of exactly Slower than isn't slow, and a share of 0 keeps nothing")
	}
	if !c.keep(tr(false, time.Millisecond, "checkout")) {
		t.Error("a service's share wins over the share of the rest")
	}
	c.KeepErrors, c.SlowerThan = false, 0
	if c.keep(tr(true, time.Hour, "api")) {
		t.Error("with both off, errors and slow traces are left to chance")
	}

	// By chance: the same id always gives the same answer, a bigger share keeps what a smaller one does, and about
	// the share is kept.
	c.Services = nil
	kept10, kept20 := 0, 0
	for range 20000 {
		x := tr(false, 0, "api")
		c.Share = 10
		k10 := c.keep(x)
		if k10 != c.keep(x) {
			t.Fatal("the same trace was decided two ways")
		}
		c.Share = 20
		k20 := c.keep(x)
		if k10 && !k20 {
			t.Fatal("20 % dropped a trace 10 % kept")
		}
		kept10, kept20 = kept10+b2i(k10), kept20+b2i(k20)
	}
	if kept10 < 1800 || kept10 > 2200 || kept20 < 3700 || kept20 > 4300 {
		t.Errorf("10 %% kept %d of 20000, 20 %% kept %d", kept10, kept20)
	}
	if got := traceChance("4bf92f3577b34da6a3ce929d0e0e4736"); got != traceChance("4bf92f3577b34da6a3ce929d0e0e4736") || got < 0 || got >= 1 {
		t.Errorf("chance %v", got)
	}

	// Per service: the root span's, else the first span's while the root hasn't come.
	s, ts, _ := tailRig(t, func(c *TraceSettings) {
		c.KeepErrors, c.SlowerThan, c.Share, c.Services = false, 0, 0, map[string]float64{"checkout": 100}
	})
	now := time.Now().UnixNano()
	rootless, rooted := randHex(32), randHex(32)
	a, b := testSpan(rootless, "checkout", now), testSpan(rootless, "api", now)
	a.ParentID, b.ParentID = randHex(16), randHex(16)
	r, child := testSpan(rooted, "api", now), testSpan(rooted, "checkout", now)
	child.ParentID = r.SpanID
	appendSpans(t, s, a, b, child, r)
	ts.mu.Lock()
	got := ts.traces[rootless].service + " " + ts.traces[rooted].service
	ts.mu.Unlock()
	if got != "checkout api" {
		t.Errorf("services decided by: %s", got)
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// tailRig is a span test server with tail sampling on, as set says, whose sampler journals in a folder of its own
// and runs on a clock the test moves.
func tailRig(t *testing.T, set func(*TraceSettings)) (*Server, *tailSampler, *time.Time) {
	t.Helper()
	return tailRigIn(t, t.TempDir(), set)
}

func tailRigIn(t *testing.T, dir string, set func(*TraceSettings)) (*Server, *tailSampler, *time.Time) {
	t.Helper()
	s := newSpanTestServer(t)
	s.st.update(func(st *State) error {
		st.Traces.TailSampling = true
		set(&st.Traces)
		return nil
	})
	clock := time.Unix(2e9, 0)
	ts := newTailSampler(s, dir)
	ts.now = func() time.Time { return clock }
	s.hub.logs.Load().sampler = ts // instead of the one running on time.Now
	return s, ts, &clock
}

func appendSpans(t *testing.T, s *Server, spans ...traceSpan) {
	t.Helper()
	if seq, err := s.hub.logs.Load().appendSpans(1, "desk/otel", "otel", spans, nil); err != nil || seq != 0 {
		t.Fatalf("waiting spans: seq %d, %v", seq, err)
	}
}

// storedSpans is how many spans of a trace the store has.
func storedSpans(t *testing.T, s *Server, id string) int {
	t.Helper()
	sps, err := s.hub.logs.Load().traceSpans(t.Context(), 1, id, 0, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	return len(sps)
}

func TestSamplingWait(t *testing.T) {
	t.Parallel()
	s, ts, clock := tailRig(t, func(c *TraceSettings) { c.Share, c.Wait = 0, 10 })
	now := time.Now().UnixNano()
	failed, fine := randHex(32), randHex(32)
	e := testSpan(failed, "api", now)
	e.Status = "error"
	appendSpans(t, s, e, testSpan(fine, "api", now), testSpan(fine, "db", now))
	if c := ts.counts(); c["spansWaiting"] != 3 || storedSpans(t, s, failed)+storedSpans(t, s, fine) != 0 {
		t.Fatalf("spans should wait, not be stored: %v", c)
	}
	*clock = clock.Add(5 * time.Second)
	appendSpans(t, s, testSpan(failed, "db", now)) // its wait starts again
	*clock = clock.Add(6 * time.Second)
	ts.tick()
	if c := ts.counts(); c["dropped"] != 1 || c["kept"] != 0 || c["spansDropped"] != 2 || c["spansWaiting"] != 2 {
		t.Fatalf("after 11 s the fine trace is dropped, the failed one waits: %v", c)
	}
	*clock = clock.Add(4 * time.Second)
	ts.tick()
	if c := ts.counts(); c["kept"] != 1 || c["spansWaiting"] != 0 || storedSpans(t, s, failed) != 2 || storedSpans(t, s, fine) != 0 {
		t.Fatalf("10 s after its last span the failed trace is kept whole: %v, %d stored", c, storedSpans(t, s, failed))
	}

	// Late spans follow the decision, for decidedFor.
	appendSpans(t, s, testSpan(failed, "web", now), testSpan(fine, "web", now))
	if c := ts.counts(); storedSpans(t, s, failed) != 3 || storedSpans(t, s, fine) != 0 || c["spansDropped"] != 3 || c["kept"] != 1 || c["dropped"] != 1 {
		t.Fatalf("late spans: %v", c)
	}
	*clock = clock.Add(decidedFor + time.Second)
	ts.tick()
	ts.mu.Lock()
	n := len(ts.decided) + ts.dorder.Len()
	ts.mu.Unlock()
	if n != 0 {
		t.Errorf("decisions are forgotten after %v", decidedFor)
	}

	// Turned off, the traces waiting are decided at once, and spans go straight to the store.
	other := randHex(32)
	appendSpans(t, s, testSpan(other, "api", now))
	s.st.update(func(st *State) error {
		st.Traces.TailSampling = false
		return nil
	})
	ts.refresh()
	ts.tick()
	if c := ts.counts(); c["dropped"] != 2 || c["spansWaiting"] != 0 {
		t.Errorf("turned off: %v", c)
	}
	if seq, err := s.hub.logs.Load().appendSpans(1, "desk/otel", "otel", []traceSpan{testSpan(other, "api", now+1)}, nil); err != nil || seq == 0 || storedSpans(t, s, other) != 1 {
		t.Errorf("off, spans are stored as they come: %d %v", seq, err)
	}
}

func TestSamplingMemory(t *testing.T) {
	t.Parallel()
	s, ts, clock := tailRig(t, func(c *TraceSettings) { c.Share, c.Memory = 100, 1<<20 })
	now := time.Now().UnixNano()
	var ids []string
	for i := range 600 { // about 2.5 KB each: 1.5 MB in all
		ids = append(ids, randHex(32))
		sp := testSpan(ids[i], "api", now+int64(i))
		sp.Attrs["blob"] = strings.Repeat("x", 2000)
		appendSpans(t, s, sp)
		*clock = clock.Add(time.Millisecond)
	}
	ts.mu.Lock()
	mem := ts.mem
	ts.mu.Unlock()
	c := ts.counts()
	if mem > 1<<20 || c["kept"] == 0 || c["kept"]+c["spansWaiting"] != 600 {
		t.Fatalf("over Memory, traces are decided early: %d bytes waiting, %v", mem, c)
	}
	if storedSpans(t, s, ids[0]) != 1 || storedSpans(t, s, ids[599]) != 0 {
		t.Error("the trace that waited longest goes first")
	}
}

func TestSamplingShutdown(t *testing.T) {
	t.Parallel()
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	st.update(func(s *State) error {
		s.Traces.TailSampling, s.Traces.Share, s.Traces.Wait = true, 100, 600
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newServer(ctx, st, nil, "")
	s.openLogStore()
	defer s.closeLogStore()
	now := time.Now().UnixNano()
	waiting, after := randHex(32), randHex(32)
	appendSpans(t, s, testSpan(waiting, "api", now), testSpan(waiting, "db", now))
	if storedSpans(t, s, waiting) != 0 {
		t.Fatal("spans should wait")
	}
	cancel()
	s.wg.Wait()
	if c := s.hub.logs.Load().sampler.counts(); storedSpans(t, s, waiting) != 2 || c["kept"] != 1 || c["spansWaiting"] != 0 {
		t.Fatalf("a clean stop decides the traces waiting: %v", c)
	}
	if _, err := os.Stat(filepath.Join(st.dir, "tailsample")); !os.IsNotExist(err) {
		t.Errorf("with nothing waiting, the journal goes: %v", err)
	}
	appendSpans(t, s, testSpan(after, "api", now)) // a module's last words, while stopping
	if storedSpans(t, s, after) != 1 {
		t.Error("spans coming in while stopping are decided at once")
	}
}

func TestSamplingSettings(t *testing.T) {
	def, _ := parseState(nil)
	if tr := def.Traces; tr.TailSampling || !tr.KeepErrors || tr.SlowerThan != 1 || tr.Share != 10 || tr.Wait != 10 || tr.Memory != 512<<20 || tr.check() != nil {
		t.Errorf("defaults: %+v", tr)
	}
	tr := def.Traces
	tr.useProfile("small")
	if tr.Memory != 32<<20 {
		t.Error("the Small profile has 32 MB for waiting spans")
	}
	for _, bad := range []func(*TraceSettings){
		func(c *TraceSettings) { c.Share = 101 },
		func(c *TraceSettings) { c.Wait = 0 },
		func(c *TraceSettings) { c.Memory = 1000 },
		func(c *TraceSettings) { c.SlowerThan = -1 },
		func(c *TraceSettings) { c.Services = map[string]float64{"": 5} },
		func(c *TraceSettings) { c.Services = map[string]float64{"api": -1} },
	} {
		c := def.Traces
		bad(&c)
		if c.check() == nil {
			t.Errorf("took %+v", c)
		}
	}

	// The API: what's left out stays, services are replaced whole, and a bad one is refused.
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
	})
	h := s.handler()
	do := func(method, body string) (int, string) {
		req := httptest.NewRequest(method, "/api/sampling", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	if code, body := do("PUT", `{"tailSampling":true,"services":{"api":50,"db":5}}`); code != http.StatusNoContent {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := do("PUT", `{"share":200}`); code != http.StatusBadRequest {
		t.Errorf("a share of 200 %%: %d", code)
	}
	do("PUT", `{"services":{"db":1}}`)
	if code, body := do("GET", ""); code != http.StatusOK || !strings.Contains(body, `"tailSampling":true`) || !strings.Contains(body, `"services":{"db":1}`) ||
		!strings.Contains(body, `"counts":{`) {
		t.Errorf("%d %s", code, body)
	}
}

// TestSamplingCluster: spans of a trace come in on different instances, go to its owner, and it's decided there once;
// with the owner down, the next owner decides.
func TestSamplingCluster(t *testing.T) {
	t.Parallel()
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}})
	clusterUp(t, a, b, c)
	nodes := []*node{a, b, c}
	for _, n := range nodes { // each test instance has a state of its own
		n.s.st.update(func(st *State) error {
			st.Traces.TailSampling, st.Traces.Share, st.Traces.Wait = true, 0, 1
			return nil
		})
		n.s.hub.logs.Load().sampler.refresh()
	}
	send := func(n *node, spans ...traceSpan) {
		t.Helper()
		if _, err := n.s.hub.logs.Load().appendSpans(1, "desk/otel", "otel", spans, nil); err != nil {
			t.Fatal(err)
		}
	}
	count := func(k string, ns ...*node) (sum int64, on []string) {
		for _, n := range ns {
			if v := n.s.hub.logs.Load().sampler.counts()[k]; v > 0 {
				sum += v
				on = append(on, n.s.cluster.name)
			}
		}
		return sum, on
	}
	now := time.Now().UnixNano()
	failed, fine := randHex(32), randHex(32)
	e := testSpan(failed, "db", now)
	e.Status = "error"
	send(a, testSpan(failed, "api", now), testSpan(fine, "api", now))
	send(b, testSpan(failed, "web", now), testSpan(fine, "web", now))
	send(c, e)
	waitForT(t, "both traces to be decided", func() bool {
		k, _ := count("kept", nodes...)
		d, _ := count("dropped", nodes...)
		return k == 1 && d == 1
	})
	owner := a.s.cluster.owners("trace:"+failed, 1)
	if _, on := count("kept", nodes...); len(on) != 1 || on[0] != owner[0] {
		t.Errorf("the failed trace was decided on %v, its owner is %v", on, owner)
	}
	waitForT(t, "the kept spans to be stored", func() bool { return storedSpans(t, a.s, failed) == 3 })
	for _, n := range nodes {
		if got := storedSpans(t, n.s, failed); got != 3 || storedSpans(t, n.s, fine) != 0 {
			t.Errorf("%s finds %d spans of the failed trace, %d of the fine one", n.s.cluster.name, got, storedSpans(t, n.s, fine))
		}
	}
	waitForT(t, "the counts to be gossiped", func() bool { got := b.s.tailCounts(); return got["kept"] == 1 && got["dropped"] == 1 })

	// The owner down: the next owner takes the trace.
	var gone string
	for gone = randHex(32); a.s.cluster.owners("trace:"+gone, 1)[0] != "c"; gone = randHex(32) {
	}
	before := []int64{a.s.hub.logs.Load().sampler.kept.Load(), b.s.hub.logs.Load().sampler.kept.Load()}
	c.stop()
	waitForT(t, "c to be down", func() bool { return a.state("c") != "alive" && b.state("c") != "alive" })
	g := testSpan(gone, "api", now)
	g.Status = "error"
	send(a, g)
	send(b, testSpan(gone, "db", now))
	var next string // c may be off the ring by now, or not yet
	for _, o := range a.s.cluster.owners("trace:"+gone, 3) {
		if next == "" && o != "c" {
			next = o
		}
	}
	waitForT(t, "the next owner to decide", func() bool { k, _ := count("kept", a, b); return k == before[0]+before[1]+1 })
	for i, n := range []*node{a, b} {
		if more := n.s.hub.logs.Load().sampler.kept.Load() - before[i]; more != map[bool]int64{true: 1}[n.s.cluster.name == next] {
			t.Errorf("%s kept %d more, the next owner is %s", n.s.cluster.name, more, next)
		}
	}
}

// TestSamplingCrash: spans waiting when UniDash stops without its clean path wait again after the restart, for what's
// left of their wait; traces decided before (dropped, or kept and saved) aren't decided again.
func TestSamplingCrash(t *testing.T) {
	old := tailJournalMin
	tailJournalMin = 1 // a new generation at every tick: snapshots must hold what waits
	t.Cleanup(func() { tailJournalMin = old })
	dir := t.TempDir()
	set := func(c *TraceSettings) { c.Share, c.Wait = 0, 10 }
	s, ts, clock := tailRigIn(t, dir, set)
	t0 := *clock
	now := time.Now().UnixNano()
	fine, saved, failed, later := randHex(32), randHex(32), randHex(32), randHex(32)
	k, f := testSpan(saved, "api", now), testSpan(failed, "api", now)
	k.Status, f.Status = "error", "error"
	appendSpans(t, s, k, testSpan(fine, "api", now))
	*clock = t0.Add(5 * time.Second)
	appendSpans(t, s, f)
	*clock = t0.Add(11 * time.Second)
	waitForT(t, "the kept trace to be saved, and journaled as decided", func() bool {
		ts.tick()
		ts.mu.Lock()
		defer ts.mu.Unlock()
		return len(ts.held) == 0
	})
	*clock = t0.Add(12 * time.Second)
	appendSpans(t, s, testSpan(later, "api", now), testSpan(later, "db", now))
	ts.tick()
	if c := ts.counts(); c["kept"] != 1 || c["dropped"] != 1 || c["spansWaiting"] != 3 || storedSpans(t, s, saved) != 1 {
		t.Fatalf("before the crash: %v", c)
	}
	ts.mu.Lock()
	gen := ts.j.gen
	ts.mu.Unlock()
	if gen < 2 {
		t.Fatalf("the journal never started a new generation (%d)", gen)
	}

	// The crash: no clean stop. A new server reads the journal back.
	s2, ts2, clock2 := tailRigIn(t, dir, set)
	if c := ts2.counts(); c["spansWaiting"] != 3 || len(ts2.traces) != 2 || ts2.traces[failed] == nil || ts2.traces[later] == nil {
		t.Fatalf("after the restart, the traces that waited wait again: %v", c)
	}
	*clock2 = t0.Add(16 * time.Second)
	ts2.tick()
	if c := ts2.counts(); c["kept"] != 1 || c["dropped"] != 0 || storedSpans(t, s2, failed) != 1 || storedSpans(t, s2, saved) != 0 {
		t.Fatalf("a trace whose wait is over is decided at once, the other waits on: %v", c)
	}
	*clock2 = t0.Add(22 * time.Second)
	ts2.tick()
	if c := ts2.counts(); c["dropped"] != 1 || c["spansWaiting"] != 0 || storedSpans(t, s2, later) != 0 {
		t.Errorf("then it's decided 10 s after its last span came: %v", c)
	}
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if len(names) != 2 {
		t.Errorf("the journal keeps one generation: %v", names)
	}
}

// TestSamplingRetry: a kept trace whose spans the store doesn't take waits and is written again, its late spans
// with it, and is given up on after tailTries failures.
func TestSamplingRetry(t *testing.T) {
	t.Parallel()
	s, ts, clock := tailRig(t, func(c *TraceSettings) { c.Share, c.Wait = 0, 10 })
	now := time.Now().UnixNano()
	failing := 2
	ts.save = func(org int, feed, module string, lines []parsedLine) (int64, bool, error) {
		if failing > 0 {
			failing--
			return 0, false, errors.New("disk full")
		}
		return ts.write(org, feed, module, lines)
	}
	id := randHex(32)
	e := testSpan(id, "api", now)
	e.Status = "error"
	appendSpans(t, s, e)
	*clock = clock.Add(11 * time.Second)
	ts.tick() // kept, the write fails: it waits again
	if c := ts.counts(); c["kept"] != 0 || c["spansWaiting"] != 1 || storedSpans(t, s, id) != 0 {
		t.Fatalf("after a failed write the trace waits again: %v", c)
	}
	appendSpans(t, s, testSpan(id, "db", now)) // a late span waits with it
	*clock = clock.Add(11 * time.Second)
	ts.tick() // fails again
	*clock = clock.Add(11 * time.Second)
	ts.tick()
	if c := ts.counts(); c["kept"] != 1 || c["spansWaiting"] != 0 || storedSpans(t, s, id) != 2 {
		t.Fatalf("written on the third try, with its late span: %v, %d stored", c, storedSpans(t, s, id))
	}

	failing = 1 << 30
	lost := randHex(32)
	e = testSpan(lost, "api", now)
	e.Status = "error"
	appendSpans(t, s, e)
	for range tailTries {
		*clock = clock.Add(11 * time.Second)
		ts.tick()
	}
	if c := ts.counts(); c["dropped"] != 1 || c["spansWaiting"] != 0 || c["spansDropped"] != 1 {
		t.Errorf("given up on after %d tries: %v", tailTries, c)
	}
}
