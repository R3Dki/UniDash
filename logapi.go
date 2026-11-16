package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The query API's endpoints (/api/query…). Every one only sees the streams of feeds the
// caller may read, the same rule as GET /api/feeds/….

// visibleStreams returns the rule for which streams r may read: its organization's (orgs.go), of feeds it may
// read. Parts of a query call it at once.
func (s *Server) visibleStreams(r *http.Request) func(st *logStream) bool {
	seen := map[string]bool{}
	org := s.orgOf(r)
	var mu sync.Mutex
	return func(st *logStream) bool {
		if !sameOrg(org, orgID(st.org)) {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		ok, known := seen[st.feed]
		if !known {
			ok = r == nil || s.mayRead(r, st.feed, "") // no request: the server itself
			seen[st.feed] = ok
		}
		return ok
	}
}

// isLogStream says whether a stream holds log lines, not spans or profiles (spanstore.go), which LogQL never sees.
func isLogStream(labels map[string]string) bool { return labels["__kind"] == "" }

// queryTime reads a time parameter: unix seconds (with a fraction), nanoseconds, or RFC 3339.
func queryTime(v string, def int64) (int64, bool) {
	if v == "" {
		return def, true
	}
	if t, ok := parseLogTime(v); ok {
		return t, true
	}
	return 0, false
}

// queryRange reads from and to (default the last hour), as nanoseconds.
func queryWindow(w http.ResponseWriter, r *http.Request) (from, to int64, ok bool) {
	q := r.URL.Query()
	now := time.Now().UnixNano()
	to, ok1 := queryTime(q.Get("to"), now)
	from, ok2 := queryTime(q.Get("from"), to-int64(time.Hour))
	if !ok1 || !ok2 || from >= to {
		http.Error(w, "from and to are unix seconds, nanoseconds or RFC 3339 times, from before to", http.StatusBadRequest)
		return 0, 0, false
	}
	return from, to, true
}

// queryStore returns the log store for a query by someone logged in (or a program with a
// token), else answers 401 or 503 and returns nil.
func (s *Server) queryStore(w http.ResponseWriter, r *http.Request) *logStore {
	if name, _ := s.who(r); name == "" {
		if internal, agent := s.bearer(r); !internal && agent == "" {
			http.Error(w, "log in to search logs", http.StatusUnauthorized)
			return nil
		}
	}
	ls := s.hub.logs.Load()
	if ls == nil {
		http.Error(w, "the log store isn't open", http.StatusServiceUnavailable)
	}
	return ls
}

// getQueryLabels lists the label names of the streams the caller may read.
func (s *Server) getQueryLabels(w http.ResponseWriter, r *http.Request) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return
	}
	see := s.visibleStreams(r)
	names := map[string]bool{}
	for _, st := range ls.streamsWhere(isLogStream) {
		if see(st) {
			for k := range st.labels {
				if !strings.HasPrefix(k, "__") {
					names[k] = true
				}
			}
		}
	}
	out := make([]string, 0, len(names))
	for k := range names {
		out = append(out, k)
	}
	slices.Sort(out)
	writeJSON(w, map[string]any{"labels": out})
}

// getQueryLabelValues lists the values a label has in the streams the caller may read.
func (s *Server) getQueryLabelValues(w http.ResponseWriter, r *http.Request) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return
	}
	name := r.PathValue("name")
	see := s.visibleStreams(r)
	vals := map[string]bool{}
	for _, st := range ls.streamsWhere(func(l map[string]string) bool { _, ok := l[name]; return ok && isLogStream(l) }) {
		if see(st) {
			vals[st.labels[name]] = true
		}
	}
	out := make([]string, 0, len(vals))
	for v := range vals {
		out = append(out, v)
	}
	slices.Sort(out)
	writeJSON(w, map[string]any{"label": name, "values": out})
}

// getQueryContext returns the lines around a moment in one stream: ?stream=<id>&ts=<ns>,
// before lines before it and after lines from it on (default 20 each), oldest first.
func (s *Server) getQueryContext(w http.ResponseWriter, r *http.Request) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return
	}
	q := r.URL.Query()
	id, err1 := strconv.ParseInt(q.Get("stream"), 10, 64)
	ts, err2 := strconv.ParseInt(q.Get("ts"), 10, 64)
	count := func(k string) int {
		n, err := strconv.Atoi(q.Get(k))
		if err != nil {
			return 20
		}
		return min(max(n, 0), 1000)
	}
	if err1 != nil || err2 != nil {
		http.Error(w, "give stream=<id> and ts=<nanoseconds>", http.StatusBadRequest)
		return
	}
	var streams []*logStream
	if st := ls.streamByID(id); st != nil {
		streams = append(streams, st)
	}
	if len(streams) == 0 || !isLogStream(streams[0].labels) || !s.visibleStreams(r)(streams[0]) {
		http.Error(w, "no such stream", http.StatusNotFound)
		return
	}
	var before, after []foundLine
	collect := func(out *[]foundLine, n int) func(st *logStream, e *logEntry) bool {
		return func(st *logStream, e *logEntry) bool {
			if n == 0 {
				return false
			}
			*out = append(*out, foundLine{TS: e.ts, Line: e.line, Labels: st.labels, Stream: st.id})
			return len(*out) < n
		}
	}
	if err := ls.lines(r.Context(), streams, 0, ts, true, collect(&before, count("before"))); err != nil {
		httpError(w, err)
		return
	}
	if err := ls.lines(r.Context(), streams, ts, math.MaxInt64, false, collect(&after, count("after"))); err != nil {
		httpError(w, err)
		return
	}
	slices.Reverse(before)
	writeJSON(w, map[string]any{"lines": append(before, after...)})
}

// queryParams reads a query request: q, from and to (default the last hour), limit (lines,
// default 100), direction (backward, the default, or forward) and step (for metric queries:
// seconds or a duration; default about 250 points over the range).
func (s *Server) queryParams(w http.ResponseWriter, r *http.Request) (*runQuery, lqExpr, bool) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return nil, nil, false
	}
	q := r.URL.Query()
	expr, err := parseLogQL(q.Get("q"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil, nil, false
	}
	from, to, ok := queryWindow(w, r)
	if !ok || !s.queryRange(w, r, from, to) { // quota.go
		return nil, nil, false
	}
	rq := &runQuery{ls: ls, see: s.visibleStreams(r), history: s.historyLines(r), who: s.seeKey(r), peerAs: s.peerAs(r), from: from, to: to, limit: 100, forward: q.Get("direction") == "forward"}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil {
		rq.limit = n
	}
	rq.step = max((to-from)/250, int64(time.Second))
	if v := q.Get("step"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			rq.step = int64(f * 1e9)
		} else if d, err := parseLokiDuration(v); err == nil && d > 0 {
			rq.step = int64(d)
		} else {
			http.Error(w, "step is seconds or a duration like 1m", http.StatusBadRequest)
			return nil, nil, false
		}
	}
	if (to-from)/rq.step > 11_000 {
		http.Error(w, "too many steps: make step bigger", http.StatusBadRequest)
		return nil, nil, false
	}
	return rq, expr, true
}

// getQuery runs a LogQL query: lines for a log query, series for a metric one.
func (s *Server) getQuery(w http.ResponseWriter, r *http.Request) {
	rq, expr, ok := s.queryParams(w, r)
	if !ok {
		return
	}
	res, err := rq.run(r.Context(), expr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, res)
}

// getQueryVolume counts a log query's lines over time by level, for the histogram above them.
func (s *Server) getQueryVolume(w http.ResponseWriter, r *http.Request) {
	rq, expr, ok := s.queryParams(w, r)
	if !ok {
		return
	}
	le, isLog := expr.(*lqLogExpr)
	if !isLog {
		http.Error(w, "volume needs a log query", http.StatusBadRequest)
		return
	}
	vol := &lqVectorAgg{Op: "sum", Grouping: &lqGrouping{Labels: []string{"level"}},
		Inner: &lqRangeAgg{Op: "count_over_time", Log: le, Range: time.Duration(rq.step)}}
	res, err := rq.run(r.Context(), vol)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, res)
}

// sampleLines runs a log query for up to n lines (newest first), for patterns and fields.
func (s *Server) sampleLines(w http.ResponseWriter, r *http.Request, n int) ([]foundLine, *runQuery, bool) {
	rq, expr, ok := s.queryParams(w, r)
	if !ok {
		return nil, nil, false
	}
	if _, isLog := expr.(*lqLogExpr); !isLog {
		http.Error(w, "this needs a log query", http.StatusBadRequest)
		return nil, nil, false
	}
	rq.limit = n
	res, err := rq.run(r.Context(), expr)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return nil, nil, false
	}
	return res.Lines, rq, true
}

// getQueryPatterns groups a log query's lines (up to 10,000 of the newest) into patterns, each
// with its count and how it spread over time (20 buckets from the oldest to the newest line).
func (s *Server) getQueryPatterns(w http.ResponseWriter, r *http.Request) {
	lines, rq, ok := s.sampleLines(w, r, 10_000)
	if !ok {
		return
	}
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = l.Line
	}
	type pattern struct {
		Pattern string `json:"pattern"`
		Count   int    `json:"count"`
		Sample  string `json:"sample"`
		Spread  []int  `json:"spread"`
	}
	out := []pattern{}
	span := max(rq.to-rq.from, 1)
	for _, p := range logPatterns(texts, 50) {
		spread := make([]int, 20)
		for _, i := range p.Lines {
			b := int((lines[i].TS - rq.from) * 20 / span)
			spread[min(max(b, 0), 19)]++
		}
		out = append(out, pattern{p.Pattern, p.Count, p.Sample, spread})
	}
	writeJSON(w, map[string]any{"patterns": out, "lines": len(lines)})
}

// getQueryFields lists the fields a log query's lines have (from up to 1,000 of the newest).
func (s *Server) getQueryFields(w http.ResponseWriter, r *http.Request) {
	lines, _, ok := s.sampleLines(w, r, 1000)
	if !ok {
		return
	}
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = l.Line
	}
	writeJSON(w, map[string]any{"fields": detectFields(texts, nil)})
}

// getQueryTail streams a log query's new lines as they arrive (server-sent events), each as a
// line object; "dropped" events say how many a slow client missed.
func (s *Server) getQueryTail(w http.ResponseWriter, r *http.Request) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return
	}
	expr, err := parseLogQL(r.URL.Query().Get("q"))
	le, isLog := expr.(*lqLogExpr)
	if err == nil && !isLog {
		err = errors.New("tail needs a log query")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	steps, err := compilePipeline(le.Pipeline)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	match, see := selectorMatch(le.Matchers), s.visibleStreams(r)
	var seeMu sync.Mutex // the store calls match while holding its lock; see caches as it goes
	tail, stop := ls.tail(func(st *logStream) bool {
		seeMu.Lock()
		defer seeMu.Unlock()
		return match(st.labels) && see(st)
	})
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	dropped := 0
	write := func(b []byte) bool {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		_, err := w.Write(b)
		return err == nil && rc.Flush() == nil
	}
	if !write([]byte(": tailing\n\n")) {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-ping.C:
			ls.mu.Lock()
			d := tail.dropped
			ls.mu.Unlock()
			msg := ": ping\n\n"
			if d > dropped {
				msg = fmt.Sprintf("event: dropped\ndata: %d\n\n", d-dropped)
				dropped = d
			}
			if !write([]byte(msg)) {
				return
			}
		case l, ok := <-tail.ch:
			if !ok {
				return
			}
			c := newLineCtx(l.s, &l.e)
			if !runSteps(steps, c) {
				continue
			}
			b, _ := json.Marshal(foundLine{TS: c.ts, Line: c.line, Labels: c.labels, Stream: l.s.id})
			if !write(append(append([]byte("data: "), b...), '\n', '\n')) {
				return
			}
		}
	}
}

// postQueryDelete deletes the lines of a log query (a selector and line filters only) between
// from and to: {"query": "{feed=\"desk/app\"} |= \"password=\"", "from": …, "to": …}. The server's admins
// delete in every organization, an organization's admins in theirs only.
func (s *Server) postQueryDelete(w http.ResponseWriter, r *http.Request) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return
	}
	var in struct {
		Query    string
		From, To json.Number
	}
	if !readJSON(w, r, &in) {
		return
	}
	_, _, err := deleteQuery(in.Query)
	from, ok1 := parseLogTime(in.From.String())
	to, ok2 := parseLogTime(in.To.String())
	if err == nil && (!ok1 || !ok2 || from >= to) {
		err = errors.New("from and to are times, from before to")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req := deleteRequest{in.Query, from, to, s.deletesIn(r)}
	var n int
	if ls.cluster != nil { // every ingester deletes its copies (cluster_logs.go)
		n, err = ls.cluster.delete(r.Context(), req)
	} else {
		n, err = localSource{ls, ""}.delete(r.Context(), req)
	}
	ls.cacheDeleted(from, to)
	if err != nil {
		httpError(w, err)
		return
	}
	who, _ := s.who(r)
	log.Printf("log store: %s deleted %d lines matching %s%s", who, n, in.Query, s.deleteScope(r))
	writeJSON(w, map[string]any{"deleted": n})
}

// deletesIn is the organization whose log lines r may delete: 0, every one, for the server's admins.
func (s *Server) deletesIn(r *http.Request) int {
	if _, u := s.who(r); u.isServerAdmin() {
		return 0
	}
	return max(s.orgOf(r), 1)
}

// deleteScope says whose lines a delete by r reaches, for the audit and the server log: "" with organizations off.
func (s *Server) deleteScope(r *http.Request) string {
	org, out := s.deletesIn(r), ""
	s.st.view(func(st *State) {
		if o := orgByID(st, org); st.OrgsOn && o != nil {
			out = " in organization " + o.Name
		} else if st.OrgsOn {
			out = " in every organization"
		}
	})
	return out
}

// deleteQuery reads a delete's query, a selector and line filters only, and says which lines it drops.
func deleteQuery(query string) (*lqLogExpr, func(line string) bool, error) {
	expr, err := parseLogQL(query)
	if err != nil {
		return nil, nil, err
	}
	le, isLog := expr.(*lqLogExpr)
	if !isLog {
		return nil, nil, errors.New("give a log query: a selector and line filters")
	}
	var filters []lineStep
	for _, st := range le.Pipeline {
		lf, ok := st.(*lqLineFilter)
		if !ok {
			return nil, nil, errors.New("only line filters (|=, !=, |~, !~) can choose lines to delete")
		}
		filters = append(filters, compileLineFilter(lf))
	}
	return le, func(line string) bool { return runSteps(filters, &lineCtx{line: line}) }, nil
}

// historyLines lets range functions read numeric history too, as streams labeled feed, module
// and agent whose lines are rows: each column is a label (temps.cpu as temps_cpu, another
// table's as daily_max), so | unwrap cpu takes it. Compressed points count as rows of their
// averages. Only feeds r may read.
func (s *Server) historyLines(r *http.Request) func(ms []lqMatcher) moreLines {
	seen := map[string]bool{}
	var mu sync.Mutex // parts of a query read history at once
	see := func(feed string) bool {
		mu.Lock()
		defer mu.Unlock()
		ok, known := seen[feed]
		if !known {
			ok = r == nil || s.allowed(r, feed, "")
			seen[feed] = ok
		}
		return ok
	}
	ctx := s.ctx
	if r != nil {
		ctx = r.Context()
	}
	return s.historyFor(ctx, see)
}

// historyFor is historyLines for the feeds see allows.
func (s *Server) historyFor(ctx context.Context, see func(feed string) bool) func(ms []lqMatcher) moreLines {
	return func(ms []lqMatcher) moreLines {
		return func(from, to int64, emit func(c *lineCtx) bool) error {
			more := true
			err := s.localHistoryLines(ms, from, to, see, func(c *lineCtx) bool { more = emit(c); return more })
			if err != nil || !more {
				return err
			}
			return s.peerHistoryLines(ctx, ms, from, to, see, emit) // cluster_history.go
		}
	}
}

// localHistoryLines emits the history in this instance's database of the feeds matching ms that see
// allows (every one, for nil), until emit says stop.
func (s *Server) localHistoryLines(ms []lqMatcher, from, to int64, see func(feed string) bool, emit func(c *lineCtx) bool) error {
	db := s.hub.db.Load()
	if db == nil {
		return nil
	}
	match := selectorMatch(ms)
	rows, err := db.hist.Query("SELECT feed, module FROM _feeds")
	if err != nil {
		return err
	}
	var feeds [][3]string
	for rows.Next() {
		var f [3]string
		rows.Scan(&f[0], &f[1])
		feeds = append(feeds, f)
	}
	rows.Close()
	for _, f := range feeds {
		labels := map[string]string{"feed": f[0], "module": f[1]}
		if src, _, _ := strings.Cut(f[0], "/"); src != "server" {
			labels["agent"] = src
		}
		if !match(labels) || see != nil && !see(f[0]) {
			continue
		}
		if !historyRows(db, f[0], f[1], labels, from, to, emit) {
			return nil
		}
	}
	return nil
}

// historyRows emits a feed's rows and points between from and to; false if emit said stop.
func historyRows(db *logDB, feed, module string, labels map[string]string, from, to int64, emit func(c *lineCtx) bool) bool {
	for _, td := range db.tablesOf(module) {
		rows, err := db.hist.Query("SELECT t, "+td.list+" FROM "+td.table+" WHERE feed = ? AND t >= ? AND t < ? ORDER BY t", feed, from, to)
		if err != nil {
			continue
		}
		for rows.Next() {
			vals := make([]any, 1+len(td.cols))
			ptrs := make([]any, len(vals))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if rows.Scan(ptrs...) != nil {
				continue
			}
			t, _ := vals[0].(int64)
			c := &lineCtx{ts: t, labels: maps.Clone(labels), line: string(td.message(vals[1:]))}
			for i, col := range td.cols {
				if vals[1+i] != nil {
					c.labels[labelName(td.field(col))] = text(vals[1+i])
					c.fields = append(c.fields, labelName(td.field(col)))
				}
			}
			if !emit(c) {
				rows.Close()
				return false
			}
		}
		rows.Close()
	}
	rows, err := db.hist.Query("SELECT t, field, avg FROM _points WHERE feed = ? AND t >= ? AND t < ? ORDER BY t, every", feed, from/1e9, to/1e9+1)
	if err != nil {
		return true
	}
	defer rows.Close()
	at, cur, order := int64(-1), map[string]*lineCtx{}, []string{} // a line per key's values at each time (history.go)
	flush := func() bool {
		for _, k := range order {
			if !emit(cur[k]) {
				return false
			}
		}
		cur, order = map[string]*lineCtx{}, order[:0]
		return true
	}
	for rows.Next() {
		var t int64
		var field string
		var avg float64
		if rows.Scan(&t, &field, &avg) != nil {
			continue
		}
		if t != at && !flush() {
			return false
		}
		at = t
		name, key := pointField(field)
		c := cur[field[len(name):]]
		if c == nil {
			c = &lineCtx{ts: t * 1e9, labels: maps.Clone(labels), line: "(averaged)"}
			for _, k := range slices.Sorted(maps.Keys(key)) { // labelled as its rows were
				c.labels[labelName(k)] = key[k]
				c.fields = append(c.fields, labelName(k))
			}
			cur[field[len(name):]] = c
			order = append(order, field[len(name):])
		}
		c.labels[labelName(name)] = strconv.FormatFloat(avg, 'f', -1, 64)
		c.fields = append(c.fields, labelName(name))
	}
	return flush()
}
