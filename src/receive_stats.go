package unidash

// What a receiver took in, for its widgets. Run as one of its modules (otlp, zipkin, jaeger, pyroscope), a receiver
// counts what it prints and what it refuses, and every 15 seconds writes that into its module's own records
// (self/<module>, records.go), which the module's layouts read: what comes in, by service, the slowest and failing
// operations, the latest traces, the hottest functions of its profiles, the last hour by minute, and the latest
// refused requests, and a flame graph of each service's profiles lately. Records rather than messages: a log module's messages are all log lines, and a feed's kept
// messages are its lines and span counts, so a message of figures wouldn't stay the latest.
//
// Once a minute it also prints its services' figures and what came in, for its module's history tables from arrays
// (services and intake), which charts read over a dashboard's range: messages naming a table, which the server
// saves without showing them (hub.figures).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"math"
	"math/bits"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	statsEvery    = 15 * time.Second // between writes; the last minute is four of them
	statsHalfLife = 5 * time.Minute  // of the operations' and functions' figures, so the latest count most
	statsTop      = 20               // rows of the slowest, failing, traces and refused tables
	statsFuncRows = 50               // rows of the functions table, 10 at most for each service and profile
	statsServices = 500              // services listed; past them, new ones count as one
	statsOps      = 2000             // operations (service and span name) followed; past them, new ones aren't
	statsFuncsPer = 2000             // functions followed for each service and profile
	statsGroups   = 200              // services and profiles whose functions are followed
	statsForget   = 24 * time.Hour   // a service not seen for this long leaves the list
	statsMinutes  = 60               // rows of the minutes table: the last hour
	statsText     = 300              // bytes of a name, message or reason kept
	statsFlameFn  = 120              // bytes of a function's name in a flame graph
	statsFlameMax = 8000             // bytes of a flame graph's JSON, under the 8 KB a records json value holds
	statsOther    = "(other services)"
	statsNoName   = "(no service name)"
)

// The counters: what came in, and what didn't.
const (
	cSpans = iota
	cErrors
	cLines
	cProfiles
	cRefused
	cDropped
	nCounts
)

type statsCount [nCounts]int64

// rcvSignals are what each receiver with widgets takes in: spans, log lines and profiles.
var rcvSignals = map[string][3]bool{"otlp": {true, true, true}, "zipkin": {true, false, false}, "jaeger": {true, false, false}, "pyroscope": {false, false, true}}

type rcvStats struct {
	api                ownAPI
	spans, lines, prof bool          // what it takes in
	every              time.Duration // between writes
	now                func() time.Time

	mu      sync.Mutex
	start   time.Time
	cur     int
	win     [4]statsWindow // the last minute, win[cur] filling
	total   statsCount     // since it started
	last    [nCounts]int64 // unix ms of the latest of each
	why     [2]string      // the latest refused request's reason, and the latest left-out spans'
	svcs    map[string]*statsSvc
	ops     map[[2]string]*statsOp
	traces  []map[string]any // the latest roots, newest last
	refused []map[string]any // the latest refused requests, newest last
	funcs   map[[2]string]*statsFuncs
	minutes map[int64]*statsCount // by the minute's start, unix seconds

	// only the writing goroutine's
	written map[string]map[string]string // table → key → its row as last written (or read), as JSON
	missing map[string]bool              // tables the module doesn't declare
	warned  time.Time
	history bool        // its module has the history tables
	print   func(v any) // prints a message for UniDash; nil: nothing's printed
	ticks   int
	hist    []any // the history messages the latest tick made, for run to print
}

type statsWindow struct {
	all statsCount
	svc map[string]*statsCount
}

type statsSvc struct {
	first, last int64            // unix ms
	hist        statsHist        // its entry spans' durations: roots, server and consumer spans
	kinds       map[string]int64 // its profiles' kinds → when the latest came, unix ms
}

type statsOp struct {
	service, name, kind string
	n, errs             float64 // decayed
	hist                statsHist
	max, maxAt          int64 // ns, and unix ms
	maxTrace            string
	err, errTrace       string
	last                int64
}

type statsFuncs struct {
	total float64
	fn    map[string]*[2]float64 // self and total, decayed
	tree  statsFlame             // the samples' call tree, decayed too
	nodes int                    // in tree, under its root
	unit  string                 // the sample type's, like nanoseconds or bytes
}

// statsFlame is a function in a call tree, under the one that called it.
type statsFlame struct {
	self, total float64
	kids        map[string]*statsFlame
}

// newRcvStats keeps a receiver's figures when it runs as one of the modules with widgets, which gives it the API's
// address and its own key; nil otherwise, like by hand.
func newRcvStats(kind string) *rcvStats {
	base, token := os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN")
	if _, ok := rcvSignals[kind]; !ok || base == "" || token == "" {
		return nil
	}
	// shortcut: the module is named as the receiver is, as its folder in UniDash-Modules; pass its name in if one is ever installed under another
	s := newRcvStatsTo(ownAPI{base: strings.TrimRight(base, "/"), token: token, module: kind, client: &http.Client{Timeout: 10 * time.Second}}, kind)
	// Its run script runs in its module's folder. A module.json without the history tables (an older one) would take
	// their rows for log lines or messages to show.
	var mj struct{ Tables map[string]json.RawMessage }
	if b, err := os.ReadFile("module.json"); err == nil && json.Unmarshal(b, &mj) == nil {
		s.history = mj.Tables["services"] != nil
	}
	return s
}

func newRcvStatsTo(api ownAPI, kind string) *rcvStats {
	sig := rcvSignals[kind]
	s := &rcvStats{api: api, spans: sig[0], lines: sig[1], prof: sig[2], every: statsEvery, now: time.Now,
		svcs: map[string]*statsSvc{}, ops: map[[2]string]*statsOp{}, funcs: map[[2]string]*statsFuncs{}, minutes: map[int64]*statsCount{},
		written: map[string]map[string]string{}, missing: map[string]bool{}}
	s.start = s.now()
	for i := range s.win {
		s.win[i].svc = map[string]*statsCount{}
	}
	return s
}

// tables are the records tables it writes, and each one's key column.
func (s *rcvStats) tables() map[string]string {
	t := map[string]string{"intake": "id", "services": "service", "minutes": "minute", "refused": "rank"}
	if s.spans {
		t["slowest"], t["failing"], t["traces"] = "rank", "rank", "rank"
	}
	if s.prof {
		t["functions"], t["flames"] = "rank", "id"
	}
	return t
}

// ---- counting, from the receiver's goroutines

// add counts n of counter i, for svc too when it's given, at ms.
func (s *rcvStats) add(i int, n int64, svc string, ms int64) {
	w := &s.win[s.cur]
	w.all[i] += n
	if svc != "" {
		c := w.svc[svc]
		if c == nil {
			c = &statsCount{}
			w.svc[svc] = c
		}
		c[i] += n
	}
	s.total[i] += n
	s.last[i] = ms
	m := s.minutes[ms/60000*60]
	if m == nil {
		m = &statsCount{}
		s.minutes[ms/60000*60] = m
	}
	m[i] += n
}

// service is the service named, listed (seen at ms), or statsOther once the list is full.
func (s *rcvStats) service(name string, ms int64) (string, *statsSvc) {
	name = cutUTF8(cmp.Or(strings.TrimSpace(name), statsNoName), statsText)
	v := s.svcs[name]
	if v == nil {
		if len(s.svcs) >= statsServices {
			name = statsOther
			if v = s.svcs[name]; v != nil {
				v.last = ms
				return name, v
			}
		}
		v = &statsSvc{first: ms}
		s.svcs[name] = v
	}
	v.last = ms
	return name, v
}

// spansIn counts spans a decoder kept, and those it left out (d, which may be nil).
func (s *rcvStats) spansIn(ss []traceSpan, d *droppedSpans) {
	if s == nil || len(ss) == 0 && (d == nil || d.n == 0) {
		return
	}
	ms := s.now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range ss {
		sp := &ss[i]
		name, svc := s.service(spanService(sp), ms)
		failed := sp.Status == "error"
		s.add(cSpans, 1, name, ms)
		if failed {
			s.add(cErrors, 1, name, ms)
		}
		if sp.ParentID == "" || sp.Kind == "server" || sp.Kind == "consumer" {
			svc.hist.add(sp.Dur)
		}
		s.op(name, sp, failed, ms)
		if sp.ParentID == "" {
			s.traces = statsRing(s.traces, map[string]any{"trace": sp.TraceID, "service": name, "name": cutUTF8(sp.Name, statsText),
				"start": sp.Start / 1e6, "took": statsMs(float64(sp.Dur)), "error": failed, "status": statsNil(cutUTF8(sp.StatusMsg, statsText))})
		}
	}
	if d != nil && d.n > 0 {
		s.add(cDropped, int64(d.n), "", ms)
		if d.why != nil {
			s.why[1] = cutUTF8(d.why.Error(), statsText)
		}
	}
}

func spanService(sp *traceSpan) string {
	n, _ := sp.Resource["service.name"].(string)
	return n
}

// op follows one span's operation: how often, how long, and how it fails.
func (s *rcvStats) op(service string, sp *traceSpan, failed bool, ms int64) {
	k := [2]string{service, cutUTF8(sp.Name, statsText)}
	o := s.ops[k]
	if o == nil {
		if len(s.ops) >= statsOps {
			return
		}
		o = &statsOp{service: k[0], name: k[1]}
		s.ops[k] = o
	}
	o.kind, o.last = sp.Kind, ms
	o.n++
	o.hist.add(sp.Dur)
	if sp.Dur > o.max || ms-o.maxAt > statsHalfLife.Milliseconds() { // the slowest lately
		o.max, o.maxAt, o.maxTrace = sp.Dur, ms, sp.TraceID
	}
	if failed {
		o.errs++
		o.err, o.errTrace = cmp.Or(cutUTF8(sp.StatusMsg, statsText), "error"), sp.TraceID
	}
}

// linesIn counts log lines printed, by their service_name.
func (s *rcvStats) linesIn(es []rcvEntry) {
	if s == nil || len(es) == 0 {
		return
	}
	ms := s.now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range es {
		svc := es[i].Labels["service_name"]
		if svc == "" { // left out of the labels, so a field
			svc, _ = es[i].Fields["service_name"].(string)
		}
		name, _ := s.service(svc, ms)
		s.add(cLines, 1, name, ms)
	}
}

// profilesIn counts profiles printed, by their service_name, and adds up their functions.
func (s *rcvStats) profilesIn(ms []profileMsg) {
	if s == nil || len(ms) == 0 {
		return
	}
	at := s.now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range ms {
		m := &ms[i]
		name, svc := s.service(m.Labels["service_name"], at)
		s.add(cProfiles, 1, name, at)
		if m.p == nil {
			continue
		}
		kind := profileKind(m.p, m.Labels["__name__"])
		if svc.kinds == nil {
			svc.kinds = map[string]int64{}
		}
		svc.kinds[kind] = at
		s.functionsIn(name, kind, m.p)
	}
}

// profileKind is what a profile measures, in a word or two: CPU, Memory in use…
func profileKind(p *pprofProfile, name string) string {
	vi := p.valueIndex()
	if vi < 0 {
		return "Unknown"
	}
	name = cmp.Or(name, p.name())
	typ := p.strs[p.sampleType[vi].typ]
	switch {
	case name == "process_cpu" || typ == "cpu":
		return "CPU"
	case name == "wall" || typ == "wall":
		return "Wall clock"
	case typ == "alloc_space":
		return "Allocated memory"
	case typ == "alloc_objects":
		return "Allocations"
	case typ == "inuse_space":
		return "Memory in use"
	case typ == "inuse_objects":
		return "Objects in use"
	case typ == "goroutine" || typ == "goroutines":
		return "Goroutines"
	case name == "mutex" && typ == "delay":
		return "Mutex wait time"
	case name == "mutex":
		return "Mutex waits"
	case typ == "delay":
		return "Blocked time"
	case typ == "contentions":
		return "Blocking"
	}
	return cutUTF8(cmp.Or(typ, name), 64)
}

// functionsIn adds a profile's samples of the type a flame graph shows to its service's figures: the function each
// sample ended in (self), every one on its stack once (total), and its stack to the call tree.
func (s *rcvStats) functionsIn(service, kind string, p *pprofProfile) {
	vi := p.valueIndex()
	if vi < 0 || p.locAt == nil && p.check(0) != nil { // a built profile has its id maps; else they're made here
		return
	}
	k := [2]string{service, kind}
	g := s.funcs[k]
	if g == nil {
		if len(s.funcs) >= statsGroups {
			return
		}
		g = &statsFuncs{fn: map[string]*[2]float64{}}
		s.funcs[k] = g
	}
	g.unit = p.strs[p.sampleType[vi].unit]
	seen := map[string]int{} // function → the sample it was counted in last, plus one
	for i := range p.samples {
		sm := &p.samples[i]
		v := float64(sm.values[vi])
		if v <= 0 || len(sm.locs) == 0 {
			continue
		}
		g.total += v
		at := func(name string) *[2]float64 {
			f := g.fn[name]
			if f == nil && len(g.fn) < statsFuncsPer {
				f = &[2]float64{}
				g.fn[name] = f
			}
			return f
		}
		if leaf := p.frames(sm.locs[0]); len(leaf) > 0 {
			if f := at(leaf[len(leaf)-1]); f != nil {
				f[0] += v
			}
		}
		for _, l := range sm.locs {
			for _, name := range p.frames(l) {
				if seen[name] == i+1 {
					continue
				}
				seen[name] = i + 1
				if f := at(name); f != nil {
					f[1] += v
				}
			}
		}
		g.stack(p, sm.locs, v)
	}
}

// stack adds a sample's stack (leaf first) to the call tree; past statsFuncsPer functions, a new one goes into an
// "other" under its caller, with the rest of its stack.
func (g *statsFuncs) stack(p *pprofProfile, locs []uint64, v float64) {
	n := &g.tree
	n.total += v
	for j := len(locs) - 1; j >= 0; j-- {
		for _, name := range p.frames(locs[j]) {
			c := n.kids[name]
			cut := c == nil && g.nodes >= statsFuncsPer
			if cut {
				name, c = "other", n.kids["other"]
			}
			if c == nil {
				if n.kids == nil {
					n.kids = map[string]*statsFlame{}
				}
				c = &statsFlame{}
				n.kids[name] = c
				g.nodes++
			}
			n = c
			n.total += v
			if cut {
				n.self += v
				return
			}
		}
	}
	n.self += v
}

// fade fades the tree's figures by f, leaving out the functions now under least, and says how many are left under n.
func (n *statsFlame) fade(f, least float64) int {
	n.self *= f
	n.total *= f
	left := 0
	for name, c := range n.kids {
		if c.total*f < least {
			delete(n.kids, name)
			continue
		}
		left += 1 + c.fade(f, least)
	}
	return left
}

// into puts n's figures into node, rounded (reports read them as whole numbers), and its callees under it, for fb.
func (n *statsFlame) into(fb *flameBuilder, node *flameNode) {
	node.self[0], node.total[0] = int64(math.Round(n.self)), int64(math.Round(n.total))
	for name, c := range n.kids {
		name = cutUTF8(name, statsFlameFn)
		kid := &flameNode{name: name}
		fb.kids[flameKey{node, name}] = kid
		node.kids = append(node.kids, kid)
		c.into(fb, kid)
	}
}

// refuse keeps a request the receiver refused: how it came (HTTP, gRPC, UDP), from where, what it asked, its
// status (an HTTP or gRPC code; 0 for none) and why.
func (s *rcvStats) refuse(via, from, what string, status int, why, client string) {
	if s == nil {
		return
	}
	ms := s.now().UnixMilli()
	why = cutUTF8(strings.TrimSpace(why), statsText)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.add(cRefused, 1, "", ms)
	s.why[0] = why
	s.refused = statsRing(s.refused, map[string]any{"t": ms, "from": from, "via": via, "what": cutUTF8(what, statsText),
		"status": statsNil(int64(status)), "why": why, "client": statsNil(cutUTF8(client, statsText))})
}

// statsRing appends row, keeping the newest statsTop.
func statsRing(list []map[string]any, row map[string]any) []map[string]any {
	if list = append(list, row); len(list) > statsTop {
		list = slices.Delete(list, 0, len(list)-statsTop)
	}
	return list
}

// counted is h, keeping the requests it refuses: an HTTP status of 400 or more, or a gRPC status other than OK.
func (s *rcvStats) counted(h http.Handler) http.Handler {
	if s == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &statsWriter{ResponseWriter: w}
		h.ServeHTTP(cw, r)
		via := "HTTP"
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			via = "gRPC"
		}
		status, why := cw.status, strings.TrimSpace(string(cw.body))
		if cw.grpc != "" && cw.grpc != "0" {
			status, _ = strconv.Atoi(cw.grpc)
			why, _ = url.PathUnescape(cw.grpcMsg)
		} else if status < 400 {
			return
		}
		switch { // what the sender should change, where the answer doesn't say it
		case status == http.StatusUnauthorized || via == "gRPC" && status == grpcUnauthed:
			why = "no push key, or the wrong one"
		case status == http.StatusNotFound:
			why = "nothing here takes " + r.URL.Path + ": check the sender's address and path"
		case status == http.StatusMethodNotAllowed:
			why = "only POST is taken here"
		}
		from, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			from = r.RemoteAddr
		}
		s.refuse(via, from, r.Method+" "+r.URL.Path, status, why, r.UserAgent())
	})
}

// statsWriter is a ResponseWriter that notes the status, a gRPC status sent with the headers, and the start of an
// error's text.
type statsWriter struct {
	http.ResponseWriter
	status        int
	grpc, grpcMsg string
	body          []byte
}

func (w *statsWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.grpc, w.grpcMsg = w.Header().Get("Grpc-Status"), w.Header().Get("Grpc-Message")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statsWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.status >= 400 && len(w.body) < statsText {
		w.body = append(w.body, b[:min(len(b), statsText-len(w.body))]...)
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection, for the body's read deadline.
func (w *statsWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ---- the figures, every s.every

// statsTable is a table's rows as they are now. keep: while it has none, the rows written last stay, as the
// latest known (the latest traces of a receiver nobody sends to any more are still its latest).
type statsTable struct {
	rows []map[string]any
	keep bool
}

// run writes the figures at once, then every s.every, until ctx ends, after reading what an earlier run wrote.
func (s *rcvStats) run(ctx context.Context) {
	s.read(ctx)
	t := time.NewTicker(s.every)
	defer t.Stop()
	for ctx.Err() == nil {
		s.write(ctx, s.tick())
		for _, msg := range s.hist {
			s.print(msg)
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// tick is every table's rows now; then the last minute moves on, and the figures of lately fade.
func (s *rcvStats) tick() map[string]statsTable {
	now := s.now()
	ms := now.UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	secs := min(time.Minute, max(now.Sub(s.start), time.Second)).Seconds() // the last minute, or since it started
	var minute statsCount
	svcMin := map[string]*statsCount{}
	for _, w := range s.win {
		for i, n := range w.all {
			minute[i] += n
		}
		for name, c := range w.svc {
			m := svcMin[name]
			if m == nil {
				m = &statsCount{}
				svcMin[name] = m
			}
			for i, n := range c {
				m[i] += n
			}
		}
	}
	out := map[string]statsTable{
		"intake":   {rows: s.intakeRows(minute, secs)},
		"services": {rows: s.serviceRows(svcMin, secs, ms)},
		"minutes":  {rows: s.minuteRows(ms)},
		"refused":  {rows: statsRanked(s.refused), keep: true},
	}
	ticks := float64(time.Minute) / float64(s.every)
	fade := math.Pow(0.5, float64(s.every)/float64(statsHalfLife))
	if s.spans {
		out["slowest"], out["failing"] = statsTable{rows: s.opRows(false, fade, ticks), keep: true}, statsTable{rows: s.opRows(true, fade, ticks), keep: true}
		out["traces"] = statsTable{rows: statsRanked(s.traces), keep: true}
	}
	if s.prof {
		out["functions"] = statsTable{rows: s.functionRows(), keep: true}
	}
	s.hist = nil
	if s.ticks%len(s.win) == 1 { // once a minute from the first tick after the start, each the minute since the one before
		if s.history && s.print != nil {
			s.hist = s.historyMsgs(out["services"].rows, minute)
		}
		if s.prof { // not every tick: fading, every tree changes each time
			out["flames"] = statsTable{rows: s.flameRows(), keep: true}
		}
	}
	s.ticks++
	s.cur = (s.cur + 1) % len(s.win)
	s.win[s.cur] = statsWindow{svc: map[string]*statsCount{}}
	for k, o := range s.ops {
		if o.n *= fade; o.n < 0.05 { // nothing for about 20 minutes
			delete(s.ops, k)
			continue
		}
		o.errs *= fade
		o.hist.fade(fade)
	}
	for _, v := range s.svcs {
		v.hist.fade(fade)
	}
	for k, g := range s.funcs {
		if g.total *= fade; g.total < 1 {
			delete(s.funcs, k)
			continue
		}
		for name, f := range g.fn {
			f[0] *= fade
			if f[1] *= fade; f[1] < g.total*1e-4 {
				delete(g.fn, name)
			}
		}
		g.nodes = g.tree.fade(fade, g.total*1e-4)
	}
	return out
}

// statsRanked is a list of rows newest last as rows keyed by rank, newest first ("01").
func statsRanked(list []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		r := map[string]any{"rank": fmt.Sprintf("%02d", len(out)+1)}
		for k, v := range list[i] {
			r[k] = v
		}
		out = append(out, r)
	}
	return out
}

// intakeRows are what comes in, a row for each kind, keyed in the order they're listed: the receiver's main kind
// always, the others once some came, and refused requests.
func (s *rcvStats) intakeRows(minute statsCount, secs float64) []map[string]any {
	type part struct {
		id, label string
		i         int
		on        bool
	}
	some := func(i int) bool { return s.total[i] > 0 }
	var rows []map[string]any
	for _, p := range []part{{"1-spans", "Spans", cSpans, s.spans}, {"2-dropped", "Spans left out", cDropped, s.spans && some(cDropped)},
		{"3-lines", "Log lines", cLines, s.lines && some(cLines)}, {"4-profiles", "Profiles", cProfiles, s.prof && (!s.spans || some(cProfiles))},
		{"5-refused", "Refused requests", cRefused, true}} {
		if !p.on {
			continue
		}
		m, all := minute[p.i], s.total[p.i]
		n := func(v int64) string { return fmtNum(float64(v), 0, "") }
		rate := float64(m) / secs
		value := n(m) + " a minute"
		if rate >= 1 {
			value = fmtNum(rate, -1, "") + " a second"
		}
		since := n(all) + " since it started"
		sub, tone := since, "neutral"
		switch p.i {
		case cSpans:
			sub = n(minute[cErrors]) + " with errors in the last minute · " + since
		case cRefused:
			sub, tone = "None since it started", "good"
			if all > 0 {
				sub, tone = since+" · the latest: "+s.why[0], "neutral"
			}
			if m > 0 {
				sub, tone = n(m)+" in the last minute · the latest: "+s.why[0], "bad"
			}
		case cDropped:
			sub = since + " · the latest: " + s.why[1]
			if m > 0 {
				sub, tone = n(m)+" in the last minute · the latest: "+s.why[1], "warn"
			}
		}
		if p.i != cRefused && p.i != cDropped && m > 0 {
			tone = "good"
		}
		rows = append(rows, map[string]any{"id": p.id, "label": p.label, "value": value, "sub": sub, "tone": tone,
			"rate": statsRound(rate), "minute": m, "total": all, "last": statsNil(s.last[p.i])})
	}
	return rows
}

func (s *rcvStats) serviceRows(minute map[string]*statsCount, secs float64, ms int64) []map[string]any {
	var rows []map[string]any
	for name, v := range s.svcs {
		if ms-v.last > statsForget.Milliseconds() {
			delete(s.svcs, name)
			continue
		}
		c := minute[name]
		if c == nil {
			c = &statsCount{}
		}
		r := map[string]any{"service": name, "first": v.first, "last": v.last}
		if s.spans {
			r["rate"], r["errors"], r["error_pct"], r["p95"] = statsRound(float64(c[cSpans])/secs), c[cErrors], nil, nil
			if c[cSpans] > 0 {
				r["error_pct"] = statsRound(100 * float64(c[cErrors]) / float64(c[cSpans]))
			}
			if p := v.hist.p95(); p > 0 {
				r["p95"] = statsMs(p)
			}
		}
		if s.lines {
			r["lines"] = statsRound(float64(c[cLines]) / secs)
		}
		if s.prof {
			var kinds []string
			for k, at := range v.kinds {
				if ms-at > statsForget.Milliseconds() {
					delete(v.kinds, k)
					continue
				}
				kinds = append(kinds, k)
			}
			slices.Sort(kinds)
			r["profiles"], r["kinds"] = c[cProfiles], statsNil(strings.Join(kinds, ", "))
		}
		rows = append(rows, r)
	}
	return rows
}

// minuteRows are the last hour by minute, since it started (or since an earlier run's first minute), a row for each
// minute, so its chart is a time line.
func (s *rcvStats) minuteRows(ms int64) []map[string]any {
	cur := ms / 60000 * 60
	from, first := cur-(statsMinutes-1)*60, s.start.Unix()/60*60
	for at := range s.minutes {
		if at < from {
			delete(s.minutes, at)
		} else {
			first = min(first, at)
		}
	}
	var rows []map[string]any
	for at := max(from, first); at <= cur; at += 60 {
		c := s.minutes[at]
		if c == nil {
			c = &statsCount{}
		}
		r := map[string]any{"minute": strconv.FormatInt(at, 10), "t": at * 1000, "refused": c[cRefused]}
		if s.spans {
			r["spans"], r["errors"] = c[cSpans], c[cErrors]
		}
		if s.lines {
			r["lines"] = c[cLines]
		}
		if s.prof {
			r["profiles"] = c[cProfiles]
		}
		rows = append(rows, r)
	}
	return rows
}

// historyMsgs are a minute's history: what came in, in all, and the services' rows of figures (with columns the
// history doesn't keep), as messages of up to maxRowsPerTable services, the most a message saves of an array.
func (s *rcvStats) historyMsgs(svcs []map[string]any, minute statsCount) []any {
	in := map[string]any{"refused": minute[cRefused]}
	if s.spans {
		in["spans"], in["errors"] = minute[cSpans], minute[cErrors]
	}
	if s.lines {
		in["lines"] = minute[cLines]
	}
	if s.prof {
		in["profiles"] = minute[cProfiles]
	}
	rows := make([]map[string]any, len(svcs))
	for i, r := range svcs {
		if rows[i] = r; r["rate"] == 0.0 && r["p95"] != nil { // a p95 lately, but none of this minute
			rows[i] = maps.Clone(r)
			rows[i]["p95"] = nil
		}
	}
	var msgs []any
	for i := 0; i == 0 || i < len(rows); i += maxRowsPerTable {
		m := map[string]any{"table": "services", "services": rows[i:min(i+maxRowsPerTable, len(rows))]}
		if i == 0 {
			m["intake"] = []any{in}
		}
		msgs = append(msgs, m)
	}
	return msgs
}

// opRows are the slowest operations lately, by their 95th percentile, or the failing ones, by how often they fail.
// Rates are a minute's, from the faded counts: a count that fades by fade each tick holds about 1/(1-fade) ticks.
func (s *rcvStats) opRows(failing bool, fade, ticks float64) []map[string]any {
	var list []*statsOp
	for _, o := range s.ops {
		if !failing || o.errs >= 0.05 {
			list = append(list, o)
		}
	}
	score := func(o *statsOp) float64 {
		if failing {
			return o.errs
		}
		return o.hist.p95()
	}
	slices.SortFunc(list, func(a, b *statsOp) int {
		if x, y := score(a), score(b); x != y {
			return map[bool]int{true: -1, false: 1}[x > y]
		}
		return strings.Compare(a.service+"\x00"+a.name, b.service+"\x00"+b.name)
	})
	perMin := func(n float64) float64 { return statsRound(n * (1 - fade) * ticks) }
	var rows []map[string]any
	for i, o := range list[:min(len(list), statsTop)] {
		r := map[string]any{"rank": fmt.Sprintf("%02d", i+1), "service": o.service, "name": o.name, "kind": statsNil(o.kind), "last": o.last}
		if failing {
			r["errors"], r["error_pct"], r["error"], r["trace"] = perMin(o.errs), statsRound(100*o.errs/o.n), o.err, o.errTrace
		} else {
			r["rate"], r["p95"], r["max"], r["trace"] = perMin(o.n), statsMs(o.hist.p95()), statsMs(float64(o.max)), o.maxTrace
		}
		rows = append(rows, r)
	}
	return rows
}

// functionRows are the hottest functions of each service's profiles lately, 10 of each, by self.
func (s *rcvStats) functionRows() []map[string]any {
	keys := make([][2]string, 0, len(s.funcs))
	for k := range s.funcs {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]string) int { return strings.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1]) })
	var rows []map[string]any
	for _, k := range keys {
		g := s.funcs[k]
		names := make([]string, 0, len(g.fn))
		for n := range g.fn {
			names = append(names, n)
		}
		slices.SortFunc(names, func(a, b string) int {
			if x, y := g.fn[a][0], g.fn[b][0]; x != y {
				return map[bool]int{true: -1, false: 1}[x > y]
			}
			return strings.Compare(a, b)
		})
		for _, n := range names[:min(len(names), 10)] {
			if len(rows) == statsFuncRows {
				return rows
			}
			f := g.fn[n]
			rows = append(rows, map[string]any{"rank": fmt.Sprintf("%03d", len(rows)+1), "service": k[0], "profile": k[1],
				"function": cutUTF8(n, statsText), "self": statsRound(100 * f[0] / g.total), "total": statsRound(100 * f[1] / g.total)})
		}
	}
	return rows
}

// flameRows are each service's and kind's call tree lately, as /api/profiles/merge gives a flame graph, with the
// most nodes that fit in statsFlameMax bytes.
func (s *rcvStats) flameRows() []map[string]any {
	var rows []map[string]any
	for k, g := range s.funcs {
		var tree []byte
		for n := 200; n > 0; n /= 2 {
			fb := newFlameBuilder() // its tree is done once made, so a new one each time
			g.tree.into(fb, fb.root)
			j := flameJSON(fb.tree(n), false)
			j["unit"] = g.unit
			if tree, _ = json.Marshal(j); len(tree) < statsFlameMax {
				break
			}
		}
		rows = append(rows, map[string]any{"id": k[0] + " · " + k[1], "service": k[0], "profile": k[1], "tree": json.RawMessage(tree)})
	}
	return rows
}

// statsRound rounds to 2 decimals, so rows change only when what they show does.
func statsRound(v float64) float64 { return math.Round(v*100) / 100 }

// statsMs is nanoseconds as milliseconds, for the tables.
func statsMs(ns float64) float64 { return statsRound(ns / 1e6) }

// statsNil is v, or nil for its zero value, so a row's column is emptied rather than left as it was.
func statsNil[T comparable](v T) any {
	var zero T
	if v == zero {
		return nil
	}
	return v
}

// statsHist is a histogram of durations, two buckets for each power of two of nanoseconds, its counts faded as time
// goes on.
type statsHist [128]float32

func (h *statsHist) add(ns int64) {
	if ns < 1 {
		ns = 1
	}
	b := bits.Len64(uint64(ns)) - 1 // 2^b ≤ ns
	i := 2 * b
	if b > 0 && ns>>(b-1)&1 == 1 { // past 1.5 × 2^b
		i++
	}
	h[min(i, len(h)-1)]++
}

func (h *statsHist) fade(f float64) {
	for i := range h {
		h[i] *= float32(f)
	}
}

// p95 is the duration 95% of those counted took at most, in ns: the middle of its bucket. 0 when there are none.
func (h *statsHist) p95() float64 {
	var n float64
	for _, c := range h {
		n += float64(c)
	}
	if n < 0.5 {
		return 0
	}
	var above float64
	for i := len(h) - 1; i >= 0; i-- {
		if above += float64(h[i]); above >= 0.05*n {
			return math.Ldexp(1.25+0.5*float64(i%2), i/2) // 1.25 × 2^b, or 1.75 × 2^b
		}
	}
	return 0
}

// ---- writing, from run's goroutine alone

// read takes in the rows an earlier run wrote: services keep when they were first and last seen, the last hour its
// minutes, and every row is what's written, so the first write changes only what did.
func (s *rcvStats) read(ctx context.Context) {
	for table, key := range s.tables() {
		rows, has, err := s.api.records(ctx, table)
		if !has {
			s.gone(table)
			continue
		}
		if err != nil {
			s.warn("%v", err)
			continue
		}
		w := map[string]string{}
		s.mu.Lock()
		for _, r := range rows {
			k, _ := r[key].(string)
			if k == "" {
				continue
			}
			w[k] = statsJSON(r)
			num := func(c string) int64 { f, _ := r[c].(float64); return int64(f) }
			switch table {
			case "services":
				if len(s.svcs) < statsServices && s.svcs[k] == nil {
					v := &statsSvc{first: num("first"), last: num("last")}
					if kinds, _ := r["kinds"].(string); kinds != "" {
						v.kinds = map[string]int64{}
						for _, kd := range strings.Split(kinds, ", ") {
							v.kinds[kd] = v.last
						}
					}
					s.svcs[k] = v
				}
			case "minutes":
				if at, err := strconv.ParseInt(k, 10, 64); err == nil && s.minutes[at] == nil {
					s.minutes[at] = &statsCount{cSpans: num("spans"), cErrors: num("errors"), cLines: num("lines"), cProfiles: num("profiles"), cRefused: num("refused")}
				}
			}
		}
		s.mu.Unlock()
		s.written[table] = w
	}
}

// write writes each table's changes: rows that differ from what's written, and the deletes of rows no longer there.
// What fails is tried again next time, as written stays as it was.
func (s *rcvStats) write(ctx context.Context, tables map[string]statsTable) {
	keys := s.tables()
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		t, key := tables[table], keys[table]
		if s.missing[table] || key == "" || len(t.rows) == 0 && t.keep {
			continue
		}
		old := s.written[table]
		var up []map[string]any
		var del []string
		now := map[string]string{}
		for _, r := range t.rows {
			k, _ := r[key].(string)
			j := statsJSON(r)
			now[k] = j
			if old[k] != j {
				up = append(up, r)
			}
		}
		for k := range old {
			if _, ok := now[k]; !ok {
				del = append(del, k)
			}
		}
		slices.Sort(del)
		for len(up)+len(del) > 0 && ctx.Err() == nil { // the API takes 1000 at a time
			u := up[:min(len(up), 1000)]
			d := del[:min(len(del), 1000-len(u))]
			err := s.api.batch(ctx, table, u, d)
			if err != nil {
				if strings.Contains(err.Error(), "404") {
					s.gone(table)
				} else if ctx.Err() == nil {
					s.warn("%v", err)
				}
				break
			}
			if old == nil {
				old = map[string]string{}
				s.written[table] = old
			}
			for _, r := range u {
				k, _ := r[key].(string)
				old[k] = now[k]
			}
			for _, k := range d {
				delete(old, k)
			}
			up, del = up[len(u):], del[len(d):]
		}
	}
}

// statsJSON is a row as JSON without its empty columns, as the API gives it back.
func statsJSON(r map[string]any) string {
	m := make(map[string]any, len(r))
	for k, v := range r {
		if v != nil {
			m[k] = v
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// gone stops writing a table its module.json doesn't declare (an older version of the module), saying so once.
func (s *rcvStats) gone(table string) {
	if !s.missing[table] {
		s.missing[table] = true
		log.Printf("receive %s: its module has no records table %q, so its widgets go without it: update the module", s.api.module, table)
	}
}

// warn logs what went wrong writing, at most once a minute.
func (s *rcvStats) warn(format string, a ...any) {
	if time.Since(s.warned) >= time.Minute {
		s.warned = time.Now()
		log.Printf("receive %s: writing what it took in for its widgets: %s", s.api.module, fmt.Sprintf(format, a...))
	}
}
