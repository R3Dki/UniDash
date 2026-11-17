package unidash

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"sync"
	"time"
)

// Running queries on the log store. A query's pipeline (line filters, parsers, label filters,
// formatting) is compiled into lineSteps that each look at one line, may change it or its
// labels, and say whether it goes on. Log queries collect the lines that make it through;
// metric queries turn them into samples per series, then into points (logmetrics.go).

// A lineCtx is one line on its way through a pipeline.
type lineCtx struct {
	ts     int64
	line   string
	labels map[string]string // the stream's labels, its fields, and what parsers added
	err    string            // why a parser failed, as Loki's __error__ label
	fields []string          // labels that came from the line's fields (or a history row's columns): they
	// can be filtered, unwrapped and grouped by, but don't split a metric's series, like Loki's
	// structured metadata
}

type lineStep func(c *lineCtx) bool

// queryStats say how much a query read, for the response and self-monitoring.
type queryStats struct {
	Streams int   `json:"streams"`
	Lines   int   `json:"lines"`   // read from the store
	Matched int   `json:"matched"` // made it through the pipeline
	Bytes   int64 `json:"bytes"`   // of lines read
	Millis  int64 `json:"ms"`
	Cached  int   `json:"cached,omitempty"` // parts taken from the results cache (logcache.go)
	// newest parts counted on from what was kept of them (logrecent.go), or counted anew to keep
	RecentHits   int `json:"recentHits,omitempty"`
	RecentMisses int `json:"recentMisses,omitempty"`
}

// newLineCtx starts a line with its stream's labels and its fields (as text) as labels.
func newLineCtx(s *logStream, e *logEntry) *lineCtx {
	c := &lineCtx{ts: e.ts, line: e.line, labels: make(map[string]string, len(s.labels)+4)}
	maps.Copy(c.labels, s.labels)
	if len(e.fields) > 0 {
		var f map[string]any
		if json.Unmarshal(e.fields, &f) == nil {
			for k, v := range f {
				if _, taken := c.labels[labelName(k)]; !taken {
					c.labels[labelName(k)] = text(v)
					c.fields = append(c.fields, labelName(k))
				}
			}
		}
	}
	return c
}

func runSteps(steps []lineStep, c *lineCtx) bool {
	for _, st := range steps {
		if !st(c) {
			return false
		}
	}
	return true
}

// A foundLine is a line a log query returns.
type foundLine struct {
	TS     int64             `json:"ts"`
	Line   string            `json:"line"`
	Labels map[string]string `json:"labels"`
	Stream int64             `json:"stream"`
}

// leadingFilters is how many of a pipeline's first stages are line filters, which look at the line alone: they can
// run before the line's labels are copied, so the lines they drop (most, in a search) cost no copy.
func leadingFilters(stages []lqStage) int {
	for i, st := range stages {
		if _, ok := st.(*lqLineFilter); !ok {
			return i
		}
	}
	return len(stages)
}

// passLine runs a line through a log query's steps, the first pre of them line filters (leadingFilters), and gives it
// as found if it makes it through.
func passLine(steps []lineStep, pre int, probe *lineCtx, s *logStream, e *logEntry) (foundLine, bool) {
	if probe.line = e.line; !runSteps(steps[:pre], probe) {
		return foundLine{}, false
	}
	c := newLineCtx(s, e)
	if !runSteps(steps[pre:], c) {
		return foundLine{}, false
	}
	if c.err != "" {
		c.labels["__error__"] = c.err
	}
	return foundLine{TS: c.ts, Line: c.line, Labels: c.labels, Stream: s.id}, true
}

// queryWorkers is how many chunks a query reads at once: as many as the parts of a query the rules let run at once.
func (ls *logStore) queryWorkers() int { return max(1, ls.rules.Load().QueryParallel) }

// queryLines returns up to limit lines of the streams in [from, to) that pass the pipeline, newest first with
// backward, skipping the chunks whose token filter says they can't pass its line filters. This store's own streams
// are read by queryLinesLocal; in a cluster each source finds its best lines so (cluster_reduce.go).
func (ls *logStore) queryLines(ctx context.Context, streams []*logStream, from, to int64, limit int, backward bool, pipeline []lqStage) ([]foundLine, queryStats, error) {
	start := time.Now()
	st := queryStats{Streams: len(streams)}
	want := chunkWant{Tokens: lineTokens(pipeline)}
	if ls.refReads {
		want = chunkWant{}
	} else if ls.cluster == nil {
		return ls.queryLinesLocal(ctx, streams, from, to, max(1, limit), backward, pipeline, want)
	} else {
		out, cst, err := ls.cluster.topLines(ctx, streams, from, to, max(1, limit), backward, pipeline, want)
		st.add(cst)
		st.Matched, st.Millis = len(out), time.Since(start).Milliseconds()
		return out, st, err
	}
	steps, err := compilePipeline(pipeline)
	if err != nil {
		return nil, st, err
	}
	pre := leadingFilters(pipeline)
	var out []foundLine
	var probe lineCtx
	err = ls.linesWant(ctx, streams, from, to, backward, want, func(s *logStream, e *logEntry) bool {
		st.Lines++
		st.Bytes += int64(len(e.line))
		if l, ok := passLine(steps, pre, &probe, s, e); ok {
			out = append(out, l)
		}
		return len(out) < limit
	})
	st.Matched, st.Millis = len(out), time.Since(start).Milliseconds()
	return out, st, err
}

// A rankedLine is a found line with where in its stream it is: lines of the same moment go as the time-ordered merge
// (lines) gives them, by stream, then as they are in their chunk or head (reversed, backward). Between a stream's
// chunks and head the merge's order at the same moment isn't set; here it's by src.
type rankedLine struct {
	foundLine
	src int64 // its chunk's id, math.MaxInt64 for its stream's head
	i   int
	raw logEntry // the line as stored
}

// lineBefore says whether a comes before b in a log query's answer: older first, or newer with backward.
func lineBefore(a, b *rankedLine, backward bool) bool {
	switch {
	case a.TS != b.TS:
		return (a.TS < b.TS) != backward
	case a.Stream != b.Stream:
		return a.Stream < b.Stream
	case a.src != b.src:
		return (a.src < b.src) != backward
	}
	return (a.i < b.i) != backward
}

// lineHeap keeps the best lines found so far, the last of them on top.
type lineHeap struct {
	items    []rankedLine
	backward bool
}

func (h *lineHeap) Len() int           { return len(h.items) }
func (h *lineHeap) Less(i, j int) bool { return lineBefore(&h.items[j], &h.items[i], h.backward) }
func (h *lineHeap) Swap(i, j int)      { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *lineHeap) Push(x any)         { h.items = append(h.items, x.(rankedLine)) }
func (h *lineHeap) Pop() any {
	x := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return x
}

// queryLinesLocal is queryLines for this store's own streams. It needs no time-ordered merge: chunks are read newest
// first (oldest, forward), several at once, into a heap of the best limit lines so far; once it's full, a chunk that
// ends before its last line (starts after, forward) can't hold a better one, nor can any after it, and reading stops.
// It reads each chunk at most once, and holds a decompressed chunk a worker, not one a stream.
func (ls *logStore) queryLinesLocal(ctx context.Context, streams []*logStream, from, to int64, limit int, backward bool, pipeline []lqStage, want chunkWant) ([]foundLine, queryStats, error) {
	best, st, err := ls.queryLinesRanked(ctx, streams, from, to, limit, backward, pipeline, want)
	out := make([]foundLine, len(best))
	for i := range best {
		out[i] = best[i].foundLine
	}
	return out, st, err
}

// queryLinesRanked is queryLinesLocal's lines with where they are and as they're stored.
func (ls *logStore) queryLinesRanked(ctx context.Context, streams []*logStream, from, to int64, limit int, backward bool, pipeline []lqStage, want chunkWant) ([]rankedLine, queryStats, error) {
	start := time.Now()
	st := queryStats{Streams: len(streams)}
	heads, chunks, err := ls.localChunks(ctx, streams, from, to, want)
	if err != nil {
		return nil, st, err
	}
	slices.SortFunc(chunks, func(a, b chunkRef) int {
		if backward {
			return cmp.Compare(b.t1, a.t1)
		}
		return cmp.Compare(a.t0, b.t0)
	})
	type worker struct {
		steps        []lineStep
		probe        lineCtx
		lines, bytes int
	}
	ws := make([]worker, ls.queryWorkers())
	for i := range ws {
		if ws[i].steps, err = compilePipeline(pipeline); err != nil { // each its own: templates aren't safe to share
			return nil, st, err
		}
	}
	pre := leadingFilters(pipeline)
	var mu sync.Mutex
	best := &lineHeap{backward: backward}
	// last is the line a new one must come before to be kept, once limit are; the caller holds mu.
	last := func() (rankedLine, bool) {
		if len(best.items) < limit {
			return rankedLine{}, false
		}
		return best.items[0], true
	}
	// take runs a chunk's or head's lines (in [from, to), oldest first) through the pipeline, best first, until they
	// can't beat the heap's last or limit of them made it.
	take := func(w *worker, s *logStream, src int64, entries []logEntry) {
		if !slices.IsSortedFunc(entries, func(a, b logEntry) int { return cmp.Compare(a.ts, b.ts) }) {
			slices.SortStableFunc(entries, func(a, b logEntry) int { return cmp.Compare(a.ts, b.ts) })
		}
		mu.Lock()
		bar, full := last()
		mu.Unlock()
		var got []rankedLine
		for k := range entries {
			i := k
			if backward {
				i = len(entries) - 1 - k
			}
			e := &entries[i]
			l := rankedLine{foundLine: foundLine{TS: e.ts, Stream: s.id}, src: src, i: i}
			if full && !lineBefore(&l, &bar, backward) {
				break // nor can the rest
			}
			w.lines++
			w.bytes += len(e.line)
			var ok bool
			if l.foundLine, ok = passLine(w.steps, pre, &w.probe, s, e); ok {
				l.raw = *e
				if got = append(got, l); len(got) == limit {
					break
				}
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, l := range got {
			if len(best.items) < limit {
				heap.Push(best, l)
			} else if lineBefore(&l, &best.items[0], backward) {
				best.items[0] = l
				heap.Fix(best, 0)
			}
		}
	}
	for i, s := range streams {
		if err := ctx.Err(); err != nil {
			return nil, st, err
		}
		head := slices.DeleteFunc(heads[i], func(e logEntry) bool { return e.ts < from || e.ts >= to })
		take(&ws[0], s, math.MaxInt64, head)
	}
	err = ls.eachChunk(ctx, chunks, from, to, len(ws), func(c *chunkRef) bool {
		mu.Lock()
		bar, full := last()
		mu.Unlock()
		return !full || backward && c.t1 >= bar.TS || !backward && c.t0 <= bar.TS
	}, func(w int, c *chunkRef, entries []logEntry) error {
		take(&ws[w], c.s, c.id, entries)
		return nil
	})
	slices.SortFunc(best.items, func(a, b rankedLine) int {
		switch {
		case lineBefore(&a, &b, backward):
			return -1
		case lineBefore(&b, &a, backward):
			return 1
		}
		return 0
	})
	for _, w := range ws {
		st.Lines += w.lines
		st.Bytes += int64(w.bytes)
	}
	st.Matched, st.Millis = len(best.items), time.Since(start).Milliseconds()
	return best.items, st, err
}

// A rangeQuery turns lines into samples for a range function.
type rangeQuery struct {
	fn      string
	rng     int64 // the window, in nanoseconds
	offset  int64
	param   float64                                  // quantile_over_time's φ
	unwrap  func(c *lineCtx) (float64, bool, string) // a line's value; nil counts lines (or their bytes)
	by      []string                                 // for unwrapped functions: group by these labels…
	without bool                                     // …or by all but them
	grouped bool                                     // by or without was given
	keep    []string                                 // fields kept as labels when not grouped
	pre     int                                      // the first steps that are line filters (leadingFilters)
	recent  string                                   // who asks, the function and keep: its newest part's counts are kept by this (logrecent.go); "" = not
}

// moreLines feeds lines that aren't in the log store (rows of numeric history) into a range
// query, from from to to, until emit returns false.
type moreLines func(from, to int64, emit func(c *lineCtx) bool) error

// countingFunctions are the range functions of how many lines a window has, or their bytes: without unwrap, a range
// query of one keeps those per series and bin (rangeRun), not a sample per line.
var countingFunctions = map[string]bool{"count_over_time": true, "rate": true, "bytes_over_time": true, "bytes_rate": true,
	"present_over_time": true, "absent_over_time": true}

// A rangeRun is a range query on its way: the series made so far, which lines from several workers go into.
type rangeRun struct {
	q        rangeQuery
	bytesFn  bool    // bytes_over_time or bytes_rate: a line counts its length
	counting bool    // counts (and bytes) by bin, not samples
	bins     []int64 // counting: the windows' ends and starts, sorted, where bin j is (bins[j-1], bins[j]] in sample time
	plain    bool    // only line filters and no unwrap: a line without fields goes in its stream's series
	mu       sync.Mutex
	all      map[string]*rangeAcc
}

// A rangeAcc is a series of a range query as lines come: how many lines and their bytes by bin (counting), or its
// samples, in runs from each chunk or head.
type rangeAcc struct {
	labels map[string]string
	n, b   []int64
	runs   []sampleRun
}

// A sampleRun is the samples of a series from one chunk or head, in its order: ordered by stream and src (the head's
// last) and then by time, they're as the time-ordered merge gives them.
type sampleRun struct {
	stream, src int64
	samples     []sample
}

// A rangePart is a series' share of the lines of one chunk or head (or of all of them, merged in time order).
type rangePart struct {
	labels  map[string]string
	bins    []binCount // counting: in the order the lines came, one entry for a run of lines in the same bin
	samples []sample
}

type binCount struct {
	bin  int
	n, b int64
}

// A rangeWorker reads lines into rangeParts, then hands them over to the run.
type rangeWorker struct {
	steps    []lineStep
	probe    lineCtx
	parts    map[string]*rangePart
	byStream map[*logStream]*rangePart // plain: each stream's series for lines without fields
	sums     map[*logStream]lineSums   // a cluster's source: the sums of the lines that pass of the streams in it (cluster_reduce.go)
	st       queryStats
}

// seriesKey is the series a line that made it through the pipeline goes in, with its labels.
func (r *rangeRun) seriesKey(c *lineCtx) (string, map[string]string) {
	labels := c.labels
	if c.err != "" {
		labels["__error__"] = c.err
	}
	if r.q.grouped {
		labels = groupLabels(labels, r.q.by, r.q.without)
	} else {
		for _, k := range c.fields {
			if !slices.Contains(r.q.keep, k) {
				delete(labels, k)
			}
		}
	}
	return labelKey(labels), labels
}

func (w *rangeWorker) part(key string, labels map[string]string) *rangePart {
	p := w.parts[key]
	if p == nil {
		p = &rangePart{labels: labels}
		w.parts[key] = p
	}
	return p
}

// add adds a sample at line time ts with value v: 1, a length or an unwrapped value.
func (r *rangeRun) add(p *rangePart, ts int64, v float64) {
	t := ts + r.q.offset
	if !r.counting {
		p.samples = append(p.samples, sample{t, v})
		return
	}
	if k := len(p.bins) - 1; k >= 0 { // lines mostly come in time order: the same bin as the last
		j := p.bins[k].bin
		if j < len(r.bins) && t <= r.bins[j] && (j == 0 || t > r.bins[j-1]) {
			p.bins[k].n++
			p.bins[k].b += int64(v)
			return
		}
	}
	j, _ := slices.BinarySearch(r.bins, t)
	p.bins = append(p.bins, binCount{j, 1, int64(v)})
}

// line runs one of the store's lines through the steps after the first done (line filters, run on the probe) into
// the worker's parts.
func (r *rangeRun) line(w *rangeWorker, s *logStream, e *logEntry) {
	w.st.Lines++
	w.st.Bytes += int64(len(e.line))
	if w.probe.line = e.line; !runSteps(w.steps[:r.q.pre], &w.probe) {
		return
	}
	if !r.plain || len(e.fields) > 0 {
		if r.consume(w, newLineCtx(s, e), r.q.pre) && w.sums != nil {
			w.sum(s, e)
		}
		return
	}
	p := w.byStream[s]
	if p == nil { // its labels are copied for the stream's first line only
		p = w.part(r.seriesKey(newLineCtx(s, e)))
		w.byStream[s] = p
	}
	v := 1.0
	if r.bytesFn {
		v = float64(len(e.line))
	}
	r.add(p, e.ts, v)
	w.st.Matched++
	if w.sums != nil {
		w.sum(s, e)
	}
}

// consume runs a line through the steps after the first done and adds its sample, and says whether it did.
func (r *rangeRun) consume(w *rangeWorker, c *lineCtx, done int) bool {
	if !runSteps(w.steps[done:], c) {
		return false
	}
	v := 1.0
	if r.bytesFn {
		v = float64(len(c.line))
	}
	if r.q.unwrap != nil {
		x, ok, why := r.q.unwrap(c)
		if !ok && why == "" {
			return false // left out by a filter after unwrap
		}
		if !ok {
			setErr(c, why) // a value that won't convert gives an error series, as in Loki
		}
		v = x
	}
	r.add(w.part(r.seriesKey(c)), c.ts, v)
	w.st.Matched++
	return true
}

// handOver adds the worker's parts, from one chunk or head of a stream (src: the chunk's id, math.MaxInt64 for the
// head), to the run's series.
func (r *rangeRun) handOver(w *rangeWorker, stream, src int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, p := range w.parts {
		a := r.all[key]
		if a == nil {
			a = &rangeAcc{labels: p.labels}
			if r.counting {
				a.n = make([]int64, len(r.bins)+1)
				if r.bytesFn {
					a.b = make([]int64, len(r.bins)+1)
				}
			}
			r.all[key] = a
		}
		for _, bc := range p.bins {
			a.n[bc.bin] += bc.n
			if a.b != nil {
				a.b[bc.bin] += bc.b
			}
		}
		if len(p.samples) > 0 {
			a.runs = append(a.runs, sampleRun{stream, src, p.samples})
		}
	}
	clear(w.parts)
	clear(w.byStream)
}

// queryRange evaluates a range function over the streams (and more, if not nil) at each of the steps. This store's
// own streams are read chunk by chunk, several at once and in no order, as a range function needs no lines in order
// across streams: each chunk is read once, and a decompressed chunk a worker is held, not one a stream. A cluster's
// come merged in time order from their sources. Counting functions add each line to its series' bin as it comes;
// the others keep a sample a line.
func (ls *logStore) queryRange(ctx context.Context, streams []*logStream, at []int64, pipeline []lqStage, q rangeQuery, more moreLines) ([]metricSeries, queryStats, error) {
	start := time.Now()
	st := queryStats{Streams: len(streams)}
	if len(at) == 0 {
		return nil, st, nil
	}
	r := ls.newRangeRun(q, pipeline, at)
	local := ls.cluster == nil && !ls.refReads
	n := 1
	if local {
		n = ls.queryWorkers()
	}
	ws, err := rangeWorkers(n, pipeline)
	if err != nil {
		return nil, st, err
	}
	from, to := at[0]-q.rng-q.offset+1, at[len(at)-1]-q.offset+1
	want := chunkWant{Tokens: lineTokens(pipeline)}
	kept := false
	if local && r.counting && q.recent != "" {
		var rst queryStats
		kept, rst, err = ls.recentCounts(ctx, r, streams, at, pipeline, want) // logrecent.go
		st.add(rst)
	}
	switch {
	case kept || err != nil:
	case local:
		err = ls.rangeLocal(ctx, r, ws, streams, from, to, want)
	case ls.refReads:
		want = chunkWant{}
		fallthrough
	default:
		if ls.cluster != nil && r.counting { // each source counts its own (cluster_reduce.go)
			var cst queryStats
			kept, cst, err = ls.cluster.countRange(ctx, r, &ws[0], streams, pipeline, at, from, to, want)
			if st.add(cst); kept || err != nil {
				break
			}
		}
		err = ls.linesWant(ctx, streams, from, to, false, want, func(s *logStream, e *logEntry) bool {
			r.line(&ws[0], s, e)
			return true
		})
		r.handOver(&ws[0], 0, 0) // in time order already
	}
	if err == nil && more != nil {
		err = more(from, to, func(c *lineCtx) bool {
			ws[0].st.Lines++
			if ctx.Err() != nil {
				return false
			}
			r.consume(&ws[0], c, 0)
			return true
		})
		r.handOver(&ws[0], math.MaxInt64, 0) // after the store's lines of the same moment
	}
	for _, w := range ws {
		st.Lines += w.st.Lines
		st.Bytes += w.st.Bytes
		st.Matched += w.st.Matched
	}
	if err != nil {
		return nil, st, err
	}
	out := r.series(at)
	st.Millis = time.Since(start).Milliseconds()
	return out, st, nil
}

// newRangeRun starts a range query of pipeline at the steps at.
func (ls *logStore) newRangeRun(q rangeQuery, pipeline []lqStage, at []int64) *rangeRun {
	r := &rangeRun{q: q, bytesFn: q.fn == "bytes_over_time" || q.fn == "bytes_rate", plain: q.pre == len(pipeline) && q.unwrap == nil,
		counting: countingFunctions[q.fn] && q.unwrap == nil && q.rng > 0 && !ls.refReads, all: map[string]*rangeAcc{}}
	if r.counting {
		for _, t := range at {
			r.bins = append(r.bins, t-q.rng, t)
		}
		slices.Sort(r.bins)
		r.bins = slices.Compact(r.bins)
	}
	return r
}

// rangeLocal reads the lines in [from, to) of this store's own streams into r: each chunk once, as many at once as
// there are workers, in no order.
func (ls *logStore) rangeLocal(ctx context.Context, r *rangeRun, ws []rangeWorker, streams []*logStream, from, to int64, want chunkWant) error {
	heads, chunks, err := ls.localChunks(ctx, streams, from, to, want)
	if err != nil {
		return err
	}
	for i, s := range streams {
		if err := ctx.Err(); err != nil {
			return err
		}
		for j := range heads[i] {
			if e := &heads[i][j]; e.ts >= from && e.ts < to {
				r.line(&ws[0], s, e)
			}
		}
		r.handOver(&ws[0], s.id, math.MaxInt64)
	}
	return ls.eachChunk(ctx, chunks, from, to, len(ws), nil, func(w int, c *chunkRef, entries []logEntry) error {
		for i := range entries {
			r.line(&ws[w], c.s, &entries[i])
		}
		r.handOver(&ws[w], c.s.id, c.id)
		return nil
	})
}

// rangeWorkers are n workers for a range query of pipeline.
func rangeWorkers(n int, pipeline []lqStage) ([]rangeWorker, error) {
	ws := make([]rangeWorker, n)
	for i := range ws {
		var err error
		if ws[i].steps, err = compilePipeline(pipeline); err != nil { // each its own: templates aren't safe to share
			return nil, err
		}
		ws[i].parts, ws[i].byStream = map[string]*rangePart{}, map[*logStream]*rangePart{}
	}
	return ws, nil
}

// series is the run's points at each of the steps, the series ordered by their labels.
func (r *rangeRun) series(at []int64) []metricSeries {
	keys := slices.Sorted(maps.Keys(r.all))
	var out []metricSeries
	if r.counting {
		lo, hi := make([]int, len(at)), make([]int, len(at)) // the bins ending at each window's start and end
		for k, t := range at {
			lo[k], _ = slices.BinarySearch(r.bins, t-r.q.rng)
			hi[k], _ = slices.BinarySearch(r.bins, t)
		}
		seconds := float64(r.q.rng) / 1e9
		absent := make([]bool, len(at))
		for k := range absent {
			absent[k] = true
		}
		for _, key := range keys {
			a := r.all[key]
			for i := 1; i < len(a.n); i++ { // counts up to each bin's end
				a.n[i] += a.n[i-1]
				if a.b != nil {
					a.b[i] += a.b[i-1]
				}
			}
			ms := metricSeries{Labels: a.labels}
			for k, t := range at {
				n := a.n[hi[k]] - a.n[lo[k]]
				if n == 0 {
					continue
				}
				absent[k] = false
				v := float64(n) // count_over_time; the same number the sum of a 1 a line makes, below 2^53
				switch r.q.fn {
				case "rate":
					v /= seconds
				case "bytes_over_time":
					v = float64(a.b[hi[k]] - a.b[lo[k]])
				case "bytes_rate":
					v = float64(a.b[hi[k]]-a.b[lo[k]]) / seconds
				case "present_over_time":
					v = 1
				}
				ms.Points = append(ms.Points, metricPoint{t, v})
			}
			if len(ms.Points) > 0 && r.q.fn != "absent_over_time" {
				out = append(out, ms)
			}
		}
		if r.q.fn == "absent_over_time" {
			ms := metricSeries{Labels: map[string]string{}}
			for k, t := range at {
				if absent[k] {
					ms.Points = append(ms.Points, metricPoint{t, 1})
				}
			}
			if len(ms.Points) > 0 {
				out = append(out, ms)
			}
		}
		return out
	}
	var ss [][]sample
	for _, key := range keys {
		a := r.all[key]
		slices.SortStableFunc(a.runs, func(x, y sampleRun) int { return cmp.Or(cmpInt64(x.stream, y.stream), cmpInt64(x.src, y.src)) })
		var samples []sample
		for _, run := range a.runs {
			samples = append(samples, run.samples...)
		}
		slices.SortStableFunc(samples, func(a, b sample) int { return cmpInt64(a.t, b.t) })
		if r.q.fn == "absent_over_time" {
			ss = append(ss, samples)
		} else if p := rangeSeries(r.q.fn, samples, at, r.q.rng, r.q.param); len(p) > 0 {
			out = append(out, metricSeries{Labels: a.labels, Points: p})
		}
	}
	if r.q.fn == "absent_over_time" {
		if p := absentSeries(ss, at, r.q.rng); len(p) > 0 {
			out = append(out, metricSeries{Labels: map[string]string{}, Points: p})
		}
	}
	return out
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
