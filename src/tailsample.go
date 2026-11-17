package unidash

// tailsample.go: tail sampling (docs/traces.md, Tail sampling), off by default (Settings → Traces). While it's on,
// appendSpans hands spans to the sampler instead of the store: each trace's spans wait until Wait after its last one
// came, then the trace is decided whole. It's kept when a span failed, when it lasted longer than Slower than, or by
// chance: its trace id picks it, so every instance agrees. Kept spans then go to the store as appendSpans would have
// sent them. Decided ids are remembered for a while, so late spans follow the decision. Waiting spans are in memory
// and in a journal on disk (tailjournal.go), read back after a crash. In a cluster, spans go to their trace's owner
// first, which waits and decides (cluster_traces.go).

import (
	"container/list"
	"errors"
	"log"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	decidedFor = 10 * time.Minute       // how long a decided trace's late spans follow its decision
	tailTries  = 10                     // times a kept trace's spans are written before they're given up on
	tailTick   = 250 * time.Millisecond // how often traces whose wait is over are decided
)

// spanMeta is what tail sampling decides a trace by, of one span; spanLines makes them. Gob between instances.
type spanMeta struct {
	Trace      string
	Root, Err  bool  // it has no parent; its status is error
	Start, End int64 // unix ns
	Service    string
}

type tailSampler struct {
	s   *Server
	now func() time.Time              // a test's clock
	cfg atomic.Pointer[TraceSettings] // as saved, read again every tailTick, so spans coming in don't take the state's lock

	mu      sync.Mutex
	traces  map[string]*tailTrace // waiting, by trace id
	order   *list.List            // of them, the one whose last span came longest ago first
	mem     int64                 // bytes of their spans
	waiting int64                 // their spans
	decided map[string]bool       // trace id → kept, for late spans
	dorder  *list.List            // of tailDecided, the oldest first
	j       *tailJournal          // the spans waiting, on disk; nil without one
	held    []tailHeld            // kept traces the store hasn't saved yet: journaled as decided once it has
	stopped bool                  // the server is stopping: spans are decided as they come

	save func(org int, feed, module string, lines []parsedLine) (seq int64, local bool, err error) // write; a test's

	kept, dropped, spansDropped atomic.Int64 // since the server started
	said                        atomic.Int64 // unix ns a failure was last logged; not under mu, which callers may hold
}

type tailTrace struct {
	id         string
	el         *list.Element
	last       time.Time // when its last span came
	groups     []tailGroup
	size       int64
	spans      int
	start, end int64
	err, root  bool   // a span failed; its root span came
	service    string // its root span's service, else its first span's
	keep       bool   // as decided
	tries      int    // writes of its spans that failed
}

// A tailGroup is spans of a trace that came from the same organization's feed.
type tailGroup struct {
	org          int
	feed, module string
	lines        []parsedLine
}

type tailDecided struct {
	id string
	at time.Time
}

// tailHeld is kept traces written to the store, until it has saved them up to seq.
type tailHeld struct {
	seq    int64
	local  bool // in this instance's store, not the cluster's (while stopping)
	traces []*tailTrace
}

// tailSampler makes the log store's sampler, with its journal in the data directory, which decides traces until the
// server stops.
func (s *Server) tailSampler() *tailSampler {
	t := newTailSampler(s, filepath.Join(s.st.dir, "tailsample"))
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		t.loop()
	}()
	return t
}

// newTailSampler makes a sampler journaling in dir ("": none), with the traces a crash left there waiting again: for
// what's left of their wait, or decided at the first tick if it's over.
func newTailSampler(s *Server, dir string) *tailSampler {
	t := &tailSampler{s: s, now: time.Now, traces: map[string]*tailTrace{}, order: list.New(), decided: map[string]bool{}, dorder: list.New()}
	t.save = t.write
	t.refresh()
	if dir == "" {
		return t
	}
	t.j = &tailJournal{dir: dir}
	for _, r := range t.j.read() {
		for _, id := range r.Decided {
			if tr := t.traces[id]; tr != nil {
				t.drop(tr)
			}
		}
		t.put(r.Org, r.Feed, r.Module, parsedLines(r.Lines), r.Spans, time.Unix(0, r.At))
	}
	if t.j.gen > 0 { // this run's records go to a file of their own, after a snapshot of what was read back
		if len(t.traces) > 0 {
			log.Printf("tail sampling: %d traces (%d spans) wait again, from before UniDash stopped", len(t.traces), t.waiting)
		}
		if rot, err := t.rotate(); err != nil {
			log.Printf("tail sampling: the journal: %v", err)
		} else {
			rot()
			t.j.rotating = false
		}
	}
	return t
}

// refresh reads the settings again.
func (t *tailSampler) refresh() {
	var cfg TraceSettings
	t.s.st.view(func(st *State) { cfg = st.Traces })
	cfg.Services = maps.Clone(cfg.Services)
	t.cfg.Store(&cfg)
}

// on says whether spans coming in wait to be decided.
func (t *tailSampler) on() bool { return t.cfg.Load().TailSampling }

// loop decides the traces whose wait is over, and all of them when the server stops.
func (t *tailSampler) loop() {
	tick := time.NewTicker(tailTick)
	defer tick.Stop()
	for {
		select {
		case <-t.s.ctx.Done():
			t.mu.Lock()
			t.stopped = true
			t.mu.Unlock()
			t.tick()
			t.closeJournal()
			return
		case <-tick.C:
			t.refresh()
			t.tick()
		}
	}
}

// take has spans wait to be decided: here, or in a cluster on their traces' owners (cluster_traces.go). It returns
// once they're waiting where they'll be decided, journaled as the durability says, or with why they aren't.
func (t *tailSampler) take(ls *logStore, org int, feed, module string, lines []parsedLine, metas []spanMeta) error {
	t.mu.Lock()
	stopped := t.stopped
	t.mu.Unlock()
	if ls.cluster != nil && !stopped {
		return t.route(ls, org, feed, module, lines, metas)
	}
	return t.add(org, feed, module, lines, metas)
}

// add has spans wait with their traces (a decided trace's late ones follow its decision), journaled first; with "safe"
// durability it returns once they're on disk. Past Memory, the traces whose last span came longest ago are decided
// early.
func (t *tailSampler) add(org int, feed, module string, lines []parsedLine, metas []spanMeta) error {
	cfg := t.cfg.Load()
	now := t.now()
	var late, wait []parsedLine
	var waitMetas []spanMeta
	var lateDropped int64
	var jf *journalFile
	var off int64
	var err error
	t.mu.Lock()
	for i, l := range lines {
		if keep, ok := t.decided[metas[i].Trace]; !ok {
			wait, waitMetas = append(wait, l), append(waitMetas, metas[i])
		} else if keep {
			late = append(late, l)
		} else {
			lateDropped++
		}
	}
	if len(wait) > 0 && t.j != nil && !t.stopped {
		jf, off, err = t.journal(&tailRecord{At: now.UnixNano(), Org: org, Feed: feed, Module: module, Lines: pushLines(wait), Spans: waitMetas})
	}
	if err == nil {
		t.put(org, feed, module, wait, waitMetas, now)
	}
	done := t.due(cfg, now, false)
	t.mu.Unlock()
	t.spansDropped.Add(lateDropped)
	var lateErr error
	if len(late) > 0 { // a kept trace's: no waiting, so a failure goes back to the sender, who sends them again
		_, _, lateErr = t.save(org, feed, module, late)
	}
	t.finish(done)
	if lateErr != nil {
		return errors.New("late spans of a kept trace weren't saved: " + lateErr.Error())
	}
	if jf != nil && err == nil && t.s.rule().LogDurability != "fast" {
		err = jf.syncTo(off)
	}
	if err != nil {
		t.complain("spans not journaled: %v", err)
		return errors.New("the spans couldn't be kept waiting: " + err.Error())
	}
	return nil
}

// put adds spans to their traces, as come at at. The caller holds mu.
func (t *tailSampler) put(org int, feed, module string, lines []parsedLine, metas []spanMeta, at time.Time) {
	for i, l := range lines {
		m := &metas[i]
		tr := t.traces[m.Trace]
		if tr == nil {
			tr = &tailTrace{id: m.Trace, start: m.Start, end: m.End, service: m.Service, last: at}
			tr.el = t.order.PushBack(tr)
			t.traces[m.Trace] = tr
		} else if at.After(tr.last) {
			tr.last = at
			t.order.MoveToBack(tr.el)
		}
		tr.start, tr.end, tr.err = min(tr.start, m.Start), max(tr.end, m.End), tr.err || m.Err
		if m.Root && !tr.root {
			tr.root, tr.service = true, m.Service
		}
		if n := len(tr.groups); n > 0 && tr.groups[n-1].org == org && tr.groups[n-1].feed == feed && tr.groups[n-1].module == module {
			tr.groups[n-1].lines = append(tr.groups[n-1].lines, l)
		} else {
			tr.groups = append(tr.groups, tailGroup{org, feed, module, []parsedLine{l}})
		}
		size := int64(len(l.line) + len(l.fields) + 256) // with its labels and the rest
		tr.size += size
		tr.spans++
		t.mem += size
		t.waiting++
	}
}

// drop takes a trace out of those waiting. The caller holds mu.
func (t *tailSampler) drop(tr *tailTrace) {
	t.order.Remove(tr.el)
	delete(t.traces, tr.id)
	t.mem -= tr.size
	t.waiting -= int64(tr.spans)
}

// tick decides the traces whose wait is over, journals the decisions of kept traces the store has saved, forgets
// decisions older than decidedFor (keeping at most about a tenth of Memory of them), and starts a new generation of
// the journal once it's outgrown what waits.
func (t *tailSampler) tick() {
	cfg := t.cfg.Load()
	now := t.now()
	var rot func() error
	t.mu.Lock()
	done := t.due(cfg, now, true)
	maxIDs := int(cfg.Memory / 1000) // about 100 bytes an id
	for e := t.dorder.Front(); e != nil && (t.dorder.Len() > maxIDs || now.Sub(e.Value.(tailDecided).at) > decidedFor); e = t.dorder.Front() {
		delete(t.decided, e.Value.(tailDecided).id)
		t.dorder.Remove(e)
	}
	t.settleHeld()
	var err error
	if j := t.j; j != nil && j.cur != nil && !j.rotating && !t.stopped && j.cur.size.Load() > max(t.mem, tailJournalMin) {
		rot, err = t.rotate()
	}
	t.mu.Unlock()
	if err != nil {
		t.complain("the journal: %v", err)
	}
	if rot != nil {
		rot() // without mu: spans keep coming in meanwhile, to the new file
		t.mu.Lock()
		t.j.rotating = false
		t.mu.Unlock()
	}
	t.finish(done)
}

// due settles the traces that are done waiting: with expired those whose wait is over, those past Memory, and every
// one while stopping or with tail sampling off. Dropped ones are journaled as decided at once. The caller holds mu.
func (t *tailSampler) due(cfg *TraceSettings, now time.Time, expired bool) []*tailTrace {
	wait := time.Duration(cfg.Wait) * time.Second
	var done []*tailTrace
	var dropped []string
	for e := t.order.Front(); e != nil; e = t.order.Front() {
		tr := e.Value.(*tailTrace)
		if cfg.TailSampling && !t.stopped && t.mem <= cfg.Memory && !(expired && now.Sub(tr.last) >= wait) {
			break
		}
		t.drop(tr)
		tr.keep = cfg.keep(tr)
		t.decided[tr.id] = tr.keep
		t.dorder.PushBack(tailDecided{tr.id, now})
		if done = append(done, tr); !tr.keep {
			dropped = append(dropped, tr.id)
		}
	}
	t.journalDecided(dropped)
	return done
}

// journal appends a record to the journal, starting it with its first. A record that fails leaves the file's gob
// stream unreadable from there, so the next one starts a new generation, whose snapshot holds what waits. The caller
// holds mu.
func (t *tailSampler) journal(r *tailRecord) (*journalFile, int64, error) {
	if t.j.cur == nil && !t.j.rotating {
		rot, err := t.rotate()
		if err != nil {
			return nil, 0, err
		}
		err = rot() // the first, or after a failure: a small snapshot, mostly
		t.j.rotating = false
		if err != nil {
			t.j.cur = nil
			return nil, 0, err
		}
	}
	if t.j.cur == nil {
		return nil, 0, errors.New("the journal is starting again")
	}
	jf := t.j.cur
	off, err := jf.append(r)
	if err != nil && !t.j.rotating {
		jf.close()
		t.j.cur = nil
	}
	return jf, off, err
}

// journalDecided journals traces as decided; losing it only has them decided again after a crash. The caller holds mu.
func (t *tailSampler) journalDecided(ids []string) {
	if len(ids) > 0 && t.j != nil && t.j.cur != nil {
		if _, _, err := t.journal(&tailRecord{Decided: ids}); err != nil {
			t.complain("decisions not journaled: %v", err)
		}
	}
}

// rotate starts a new generation of the journal, and returns what writes its snapshot of the traces waiting (and
// the kept ones the store hasn't saved), to run without mu if it may be big; then j.rotating goes back to false. The
// caller holds mu.
func (t *tailSampler) rotate() (func() error, error) {
	old, err := t.j.rotate()
	if err != nil {
		return nil, err
	}
	var snaps []tailSnap
	add := func(tr *tailTrace) {
		for _, g := range tr.groups {
			snaps = append(snaps, tailSnap{tr.last.UnixNano(), g.org, g.feed, g.module, g.lines, spanMeta{tr.id, tr.root, tr.err, tr.start, tr.end, tr.service}})
		}
	}
	for e := t.order.Front(); e != nil; e = e.Next() {
		add(e.Value.(*tailTrace))
	}
	for _, h := range t.held {
		for _, tr := range h.traces {
			add(tr)
		}
	}
	j, gen := t.j, t.j.gen
	return func() error {
		err := j.finish(old, gen, snaps)
		if err != nil {
			t.complain("the journal's snapshot: %v; the older files stay", err)
		}
		return err
	}, nil
}

// settleHeld journals the kept traces the store has saved as decided. The caller holds mu.
func (t *tailSampler) settleHeld() {
	ls := t.s.hub.logs.Load()
	if len(t.held) == 0 || ls == nil {
		return
	}
	saved, failed := ls.saved() // the cluster's writes, which settle once enough owners wrote them
	var ids []string
	for len(t.held) > 0 {
		h := t.held[0]
		upTo := saved
		if h.local {
			upTo = ls.committed.Load()
		}
		if h.seq > upTo && (h.local || failed == nil || !failed(h.seq)) {
			break
		}
		if !h.local && failed != nil && failed(h.seq) { // too few owners wrote them: again
			t.retry(h.traces)
		} else {
			for _, tr := range h.traces {
				ids = append(ids, tr.id)
			}
		}
		t.held = t.held[1:]
	}
	t.journalDecided(ids)
}

// closeJournal, on a clean stop, waits a while for the store to save what was kept, then closes the journal, and
// removes it when nothing's left in it to read back.
func (t *tailSampler) closeJournal() {
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		t.mu.Lock()
		t.settleHeld()
		if len(t.held) == 0 || time.Now().After(end) {
			j, empty := t.j, len(t.held) == 0 && t.order.Len() == 0
			t.j = nil
			t.mu.Unlock()
			if j != nil {
				j.close(empty)
			}
			return
		}
		t.mu.Unlock()
	}
}

// keep decides a trace: kept when a span failed (with KeepErrors), when it lasted longer than SlowerThan, or by
// chance, at its service's share (its root span's, else its first span's), else at Share.
func (c *TraceSettings) keep(tr *tailTrace) bool {
	if c.KeepErrors && tr.err || c.SlowerThan > 0 && float64(tr.end-tr.start) > c.SlowerThan*1e9 {
		return true
	}
	share, ok := c.Services[tr.service]
	if !ok {
		share = c.Share
	}
	return traceChance(tr.id) < share/100
}

// traceChance is a number from 0 to 1 a trace id always gives, on every instance and in every version: whether a
// share keeps the trace.
func traceChance(id string) float64 {
	h, _ := traceHash(id) // spanstore.go
	return float64(h>>11) / (1 << 53)
}

// finish sends the kept traces' spans to the store, a write per feed, and counts the rest. Kept traces are held
// until the store has saved them, then journaled as decided.
func (t *tailSampler) finish(done []*tailTrace) {
	type feedKey struct {
		org          int
		feed, module string
	}
	out := map[feedKey][]parsedLine{}
	var order []feedKey
	var kept []*tailTrace
	for _, tr := range done {
		if !tr.keep {
			t.dropped.Add(1)
			t.spansDropped.Add(int64(tr.spans))
			continue
		}
		t.kept.Add(1)
		kept = append(kept, tr)
		for _, g := range tr.groups {
			k := feedKey{g.org, g.feed, g.module}
			if out[k] == nil {
				order = append(order, k)
			}
			out[k] = append(out[k], g.lines...)
		}
	}
	h := tailHeld{}
	failed := map[feedKey]bool{}
	for _, k := range order {
		seq, local, err := t.save(k.org, k.feed, k.module, out[k])
		h.seq, h.local = max(h.seq, seq), local
		failed[k] = err != nil
	}
	var again []*tailTrace
	for _, tr := range kept {
		if slices.ContainsFunc(tr.groups, func(g tailGroup) bool { return failed[feedKey{g.org, g.feed, g.module}] }) {
			again = append(again, tr) // all its spans again: those saved are dropped as repeats
		} else {
			h.traces = append(h.traces, tr)
		}
	}
	t.mu.Lock()
	if len(h.traces) > 0 && t.j != nil {
		t.held = append(t.held, h)
	}
	t.retry(again)
	t.mu.Unlock()
}

// retry has kept traces whose spans weren't saved wait again, to be written once their wait is over anew, and gives
// up on those that failed tailTries times. They stay in the journal meanwhile, and a clean stop leaves it there while
// they wait. The caller holds mu.
func (t *tailSampler) retry(trs []*tailTrace) {
	var gone []string
	for _, tr := range trs {
		t.kept.Add(-1)  // counted when it's written
		if !t.stopped { // while stopping it stays in the journal, read back at the next start
			tr.tries++
		}
		if tr.tries >= tailTries {
			t.dropped.Add(1)
			t.spansDropped.Add(int64(tr.spans))
			t.complain("trace %s was kept but its %d spans couldn't be saved after %d tries", tr.id, tr.spans, tr.tries)
			gone = append(gone, tr.id)
			continue
		}
		if old := t.traces[tr.id]; old != nil { // late spans came meanwhile: they go with it
			t.drop(old)
			for _, g := range old.groups {
				tr.groups = append(tr.groups, g)
			}
			tr.size, tr.spans = tr.size+old.size, tr.spans+old.spans
		}
		tr.last = t.now()
		tr.el = t.order.PushBack(tr)
		t.traces[tr.id] = tr
		delete(t.decided, tr.id) // late spans wait with it, rather than being written alone
		t.mem += tr.size
		t.waiting += int64(tr.spans)
	}
	t.journalDecided(gone)
}

// write saves kept spans as appendSpans would have: to their streams, here or on their owners. It returns the seq to
// wait for, and whether it's this instance's store's rather than the cluster's.
func (t *tailSampler) write(org int, feed, module string, lines []parsedLine) (seq int64, local bool, err error) {
	ls := t.s.hub.logs.Load()
	if ls == nil {
		return 0, false, errors.New("there's no log store")
	}
	t.mu.Lock()
	stopped := t.stopped
	t.mu.Unlock()
	if local = stopped && ls.cluster != nil; local {
		// shortcut: while the server stops, a cluster's kept spans are written here, as one copy, since lines queued
		// for other ingesters are dropped then (cluster_logs.go's sender); deliver those queues before stopping and
		// send them to their owners instead if a copy each matters.
		seq, err = ls.appendLocal(org, feed, module, lines, 0)
	} else {
		seq, err = ls.appendLines(org, feed, module, lines, false)
	}
	var part partlySaved
	if err != nil && !errors.As(err, &part) {
		t.complain("%d kept spans of %s weren't saved, so they're tried again: %v", len(lines), feed, err)
		return seq, local, err
	}
	return seq, local, nil
}

func (t *tailSampler) complain(format string, args ...any) {
	now, last := time.Now().UnixNano(), t.said.Load()
	if now-last >= int64(10*time.Second) && t.said.CompareAndSwap(last, now) {
		log.Printf("tail sampling: "+format, args...)
	}
}

// tailCountNames are the counts the sampler keeps, as server/unidash, Settings → Traces and the gossip name them.
var tailCountNames = []string{"kept", "dropped", "spansWaiting", "spansDropped"}

// counts are the traces kept and dropped and the spans dropped since the server started, and the spans waiting now.
func (t *tailSampler) counts() map[string]int64 {
	t.mu.Lock()
	waiting := t.waiting
	t.mu.Unlock()
	return map[string]int64{"kept": t.kept.Load(), "dropped": t.dropped.Load(), "spansWaiting": waiting, "spansDropped": t.spansDropped.Load()}
}

// tailCounts are the counts of this instance's sampler, and in a cluster the other live members' added (gossiped).
func (s *Server) tailCounts() map[string]int64 {
	out := map[string]int64{}
	if ls := s.hub.logs.Load(); ls != nil && ls.sampler != nil {
		out = ls.sampler.counts()
	}
	o := s.others().sum // quota.go
	for _, k := range tailCountNames {
		out[k] += int64(o["tail "+k][0])
	}
	return out
}

// tailUse adds this instance's counts to what it gossips (cluster.go's round), for the others' Settings → Traces.
func (s *Server) tailUse(use map[string][2]float64) {
	if ls := s.hub.logs.Load(); ls != nil && ls.sampler != nil {
		for k, v := range ls.sampler.counts() {
			if v > 0 {
				use["tail "+k] = [2]float64{float64(v)}
			}
		}
	}
}

// ---- API

// tailRoutes registers Settings → Traces, and in a cluster where spans go to their trace's owner.
func (s *Server) tailRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sampling", s.serverAdmin(s.getSampling))
	mux.HandleFunc("PUT /api/sampling", s.serverAdmin(s.putSampling))
	if s.cluster != nil {
		mux.HandleFunc("POST /api/cluster/traces", s.postClusterTraces) // cluster_traces.go
	}
}

func (s *Server) getSampling(w http.ResponseWriter, r *http.Request) {
	var out struct {
		TraceSettings
		Counts map[string]int64 `json:"counts"`
	}
	s.st.view(func(st *State) { out.TraceSettings = st.Traces })
	out.Counts = s.tailCounts()
	writeJSON(w, out)
}

func (s *Server) putSampling(w http.ResponseWriter, r *http.Request) {
	var in TraceSettings
	s.st.view(func(st *State) { in = st.Traces }) // settings left out stay as they are
	old := in.Services
	in.Services = nil // decoded into a new map: {} clears them
	if !readJSON(w, r, &in) {
		return
	}
	if in.Services == nil {
		in.Services = old
	}
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.st.update(func(st *State) error {
		st.Traces = in
		return nil
	}); err != nil {
		httpError(w, err)
		return
	}
	if ls := s.hub.logs.Load(); ls != nil && ls.sampler != nil {
		ls.sampler.refresh() // at once here; other instances within tailTick
	}
	w.WriteHeader(http.StatusNoContent)
}
