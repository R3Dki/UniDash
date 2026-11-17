package unidash

// Cluster reads done on each instance (plan item 74; docs/cluster.md). A query in a cluster asks every source that
// holds its streams. Rather than sending all their lines in range for the querier to merge in time order, an
// instance runs its part of the query on its own store as a single server does: chunks skipped by their token
// filters, each read once, newest first into a heap of the best lines (queryLinesLocal), or counted into bins
// (rangeRun). It sends back only its best lines, or its series' counts by bin.
//
//   - Log queries: each source's best limit lines, each line once; the querier keeps the best limit of them all, a
//     line replicas keep given once. The best of all lines are among each source's best. Shared storage's index has
//     no instance: its lines come merged as before, and the querier takes its best of them the same way.
//   - Metric queries, for the counting functions without unwrap, whose counts add up (count_over_time, rate,
//     bytes_over_time, bytes_rate, present_over_time, absent_over_time): each stream is counted by one of its holders,
//     the one holding it the longest over the query's time, and its other holders only sum its lines that pass
//     (how many, and a check of each that's the same on every instance). Where the holders with lines of a stream sum
//     them the same, they keep the same lines and the one count is right; where they don't (a write missed one, the
//     stream moved on the ring meanwhile), its count is taken back out and its lines are merged and counted as
//     before. Functions of the lines' values (unwrap) and shared storage, where a line may be stored twice, are
//     merged as before; so is everything when an instance is older than this.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"net/http"
	"slices"
	"sync"
)

// What instances send each other for it (cluster_logs.go has the rest).
type (
	topRequest struct {
		IDs      []int64 // the streams, by the source's ids
		From, To int64
		Limit    int
		Backward bool
		Log      string // the pipeline, after a selector it ignores (pipelineText)
	}
	topLine struct {
		Found foundLine // Stream: the source's id
		Sum   uint64    // lineSum of the line as stored
	}
	topAnswer struct {
		Lines []topLine
		Stats queryStats
	}
	countRequest struct {
		IDs          []int64
		Count, Check []bool // of them, those it counts, and those whose lines it sums
		Log          string
		Fn           string
		Range        int64
		Offset       int64
		By           []string
		Without      bool
		Grouped      bool
		Keep         []string
		At           []int64
	}
	countSeries struct {
		Labels map[string]string
		N, B   []int64 // lines and their bytes (bytes functions) by bin, as rangeAcc's
	}
	countAnswer struct {
		Series []countSeries
		Sums   []lineSums // for each of IDs, if Check
		Stats  queryStats
	}
	// lineSums sum a stream's lines that pass a query: how many, and their lineChecks.
	lineSums struct{ N, Sum uint64 }
)

// errNoReduce is from an instance older than these reads.
var errNoReduce = errors.New("the instance doesn't run parts of reads")

// A reducer is a source that runs its part of a read itself: this store, or another ingester.
type reducer interface {
	top(ctx context.Context, in topRequest) (topAnswer, error)
	count(ctx context.Context, in countRequest) (countAnswer, error)
}

// lineCheck is a line's check for comparing what replicas keep: the same on every instance, unlike hash's.
func lineCheck(e *logEntry) uint64 {
	return mix64(checkBytes(checkBytes(uint64(e.ts), e.line), e.fields))
}

func checkBytes[T string | []byte](h uint64, s T) uint64 {
	i := 0
	for ; i+8 <= len(s); i += 8 {
		v := uint64(s[i]) | uint64(s[i+1])<<8 | uint64(s[i+2])<<16 | uint64(s[i+3])<<24 | uint64(s[i+4])<<32 | uint64(s[i+5])<<40 | uint64(s[i+6])<<48 | uint64(s[i+7])<<56
		h = bits.RotateLeft64((h^v)*0x9e3779b97f4a7c15, 31)
	}
	v := uint64(len(s)) << 56
	for ; i < len(s); i++ {
		v ^= uint64(s[i]) << (8 * (i % 8))
	}
	return bits.RotateLeft64((h^v)*0xbf58476d1ce4e5b9, 29)
}

// sum adds a line that passed to its stream's sums, if it's summed.
func (w *rangeWorker) sum(s *logStream, e *logEntry) {
	if c, ok := w.sums[s]; ok {
		c.N++
		c.Sum += lineCheck(e)
		w.sums[s] = c
	}
}

// pipelineText is a pipeline as LogQL another instance reads back (pipelineOf): after a selector, which it ignores.
func pipelineText(pipeline []lqStage) string {
	return (&lqLogExpr{Matchers: []lqMatcher{{Name: "feed", Op: "=~", Value: ".+"}}, Pipeline: pipeline}).String()
}

func pipelineOf(text string) ([]lqStage, error) {
	e, err := parseLogQL(text)
	if err != nil {
		return nil, err
	}
	le, ok := e.(*lqLogExpr)
	if !ok {
		return nil, errors.New("a pipeline comes after a selector")
	}
	return le.Pipeline, nil
}

// streamsByID are this store's streams with these ids, nil for the ones it doesn't have.
func (ls *logStore) streamsByID(ids []int64) []*logStream {
	out := make([]*logStream, len(ids))
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for i, id := range ids {
		out[i] = ls.byID[id]
	}
	return out
}

// ---- a source's part

// topHere is a topRequest run on this store: its best lines of the streams, each line once.
func (ls *logStore) topHere(ctx context.Context, in topRequest) (topAnswer, error) {
	var out topAnswer
	pipeline, err := pipelineOf(in.Log)
	if err != nil {
		return out, err
	}
	streams := slices.DeleteFunc(ls.streamsByID(in.IDs), func(s *logStream) bool { return s == nil })
	limit := max(1, in.Limit)
	type key struct {
		stream, ts int64
		hash       uint64
	}
	// a stream may keep a line twice (sent again after its chunk was cut), which the best limit must not count twice
	for n := limit; ; {
		best, st, err := ls.queryLinesRanked(ctx, streams, in.From, in.To, n, in.Backward, pipeline, chunkWant{Tokens: lineTokens(pipeline)})
		st.Streams = 0
		out.Stats.add(st)
		if err != nil {
			return out, err
		}
		seen := make(map[key]bool, len(best))
		out.Lines = out.Lines[:0]
		for i := range best {
			l := &best[i]
			if k := (key{l.Stream, l.TS, l.raw.hash()}); !seen[k] {
				seen[k] = true
				out.Lines = append(out.Lines, topLine{l.foundLine, lineSum(&l.raw)})
			}
		}
		if len(best) < n || len(out.Lines) >= limit {
			break
		}
		n += len(best) - len(out.Lines)
	}
	out.Lines = out.Lines[:min(len(out.Lines), limit)]
	return out, nil
}

// countHere is a countRequest run on this store: the counts by bin of the streams it counts, and the sums of the
// lines that pass of those it checks.
func (ls *logStore) countHere(ctx context.Context, in countRequest) (countAnswer, error) {
	var out countAnswer
	pipeline, err := pipelineOf(in.Log)
	if err != nil {
		return out, err
	}
	if !countingFunctions[in.Fn] || in.Range <= 0 || len(in.At) == 0 || len(in.Count) != len(in.IDs) || len(in.Check) != len(in.IDs) {
		return out, errors.New("a count is of a counting function over steps, for each stream")
	}
	q := rangeQuery{fn: in.Fn, rng: in.Range, offset: in.Offset, by: in.By, without: in.Without, grouped: in.Grouped, keep: in.Keep, pre: leadingFilters(pipeline)}
	all := ls.streamsByID(in.IDs)
	var counted, summed []*logStream
	zero, sums := map[*logStream]lineSums{}, map[*logStream]lineSums{} // the streams summed
	for i, s := range all {
		switch {
		case s == nil:
		case in.Count[i]:
			counted = append(counted, s)
		case in.Check[i]:
			summed = append(summed, s)
		}
		if s != nil && in.Check[i] {
			zero[s] = lineSums{}
		}
	}
	from, to := in.At[0]-q.rng-q.offset+1, in.At[len(in.At)-1]-q.offset+1
	for k, streams := range [][]*logStream{counted, summed} {
		if len(streams) == 0 {
			continue
		}
		r := ls.newRangeRun(q, pipeline, in.At)
		ws, err := rangeWorkers(ls.queryWorkers(), pipeline)
		if err != nil {
			return out, err
		}
		for i := range ws {
			ws[i].sums = maps.Clone(zero)
		}
		err = ls.rangeLocal(ctx, r, ws, streams, from, to, chunkWant{Tokens: lineTokens(pipeline)})
		for _, w := range ws {
			out.Stats.add(w.st)
			for s, c := range w.sums {
				t := sums[s]
				sums[s] = lineSums{t.N + c.N, t.Sum + c.Sum}
			}
		}
		if err != nil {
			return out, err
		}
		if k == 0 { // the others' counts only made their sums
			for _, a := range r.all {
				out.Series = append(out.Series, countSeries{a.labels, a.n, a.b})
			}
		}
	}
	out.Sums = make([]lineSums, len(all))
	for i, s := range all {
		out.Sums[i] = sums[s]
	}
	return out, nil
}

func (l localSource) top(ctx context.Context, in topRequest) (topAnswer, error) {
	return l.ls.topHere(ctx, in)
}

func (l localSource) count(ctx context.Context, in countRequest) (countAnswer, error) {
	return l.ls.countHere(ctx, in)
}

func (p peerSource) top(ctx context.Context, in topRequest) (topAnswer, error) {
	var out topAnswer
	return out, p.reduced(ctx, "/api/cluster/top", in, &out)
}

func (p peerSource) count(ctx context.Context, in countRequest) (countAnswer, error) {
	var out countAnswer
	return out, p.reduced(ctx, "/api/cluster/count", in, &out)
}

// reduced posts a part of a read; errNoReduce if the instance doesn't know the path.
func (p peerSource) reduced(ctx context.Context, path string, in, out any) error {
	err := p.c.post(ctx, p.m, "", path, in, out)
	if ps := (*peerStatus)(nil); errors.As(err, &ps) && (ps.code == http.StatusNotFound || ps.code == http.StatusMethodNotAllowed) {
		return errNoReduce
	}
	return err
}

func (s *Server) postClusterTop(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var in topRequest
	if !readGob(w, r.Body, &in) {
		return
	}
	out, err := ls.topHere(r.Context(), in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeGob(w, out)
}

func (s *Server) postClusterCount(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var in countRequest
	if !readGob(w, r.Body, &in) {
		return
	}
	out, err := ls.countHere(r.Context(), in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeGob(w, out)
}

// ---- the querier's side

// holding is which live sources hold the streams: each by name, with its ids of them and the streams by its ids.
func (c *logCluster) holding(streams []*logStream) (srcs map[string]logSource, ids map[string][]int64, held map[string]map[int64]*logStream) {
	srcs, ids, held = map[string]logSource{}, map[string][]int64{}, map[string]map[int64]*logStream{}
	for _, src := range c.sources() {
		srcs[src.name()] = src
	}
	for _, s := range streams {
		for name, id := range s.holders {
			if srcs[name] == nil {
				continue
			}
			if held[name] == nil {
				held[name] = map[int64]*logStream{}
			}
			held[name][id] = s
			ids[name] = append(ids[name], id)
		}
	}
	return srcs, ids, held
}

// topLines is queryLines over the cluster's streams: each source's best limit lines of the streams it holds, merged,
// a line its replicas keep given once.
func (c *logCluster) topLines(ctx context.Context, streams []*logStream, from, to int64, limit int, backward bool, pipeline []lqStage, want chunkWant) ([]foundLine, queryStats, error) {
	var st queryStats
	srcs, ids, held := c.holding(streams)
	names := slices.Sorted(maps.Keys(ids))
	type answer struct {
		lines []topLine
		st    queryStats
		err   error
	}
	answers := make([]answer, len(names))
	// Shared storage's index is read once each ingester has taken its heads and held chunks, as lines does.
	var heads sync.WaitGroup
	for _, name := range names {
		if name != sharedName {
			heads.Add(1)
		}
	}
	text := pipelineText(pipeline)
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			took := func() {}
			if name == sharedName {
				heads.Wait()
			} else {
				took = sync.OnceFunc(heads.Done)
			}
			defer took()
			a := &answers[i]
			if rs, ok := srcs[name].(reducer); ok {
				var out topAnswer
				out, a.err = rs.top(ctx, topRequest{ids[name], from, to, limit, backward, text})
				if !errors.Is(a.err, errNoReduce) {
					a.lines, a.st = out.Lines, out.Stats
					return
				}
			}
			a.lines, a.st, a.err = takeLines(ctx, srcs[name], linesRequest{ids[name], from, to, backward, want.Trace, want.Tokens}, limit, pipeline, held[name], took)
		})
	}
	wg.Wait()
	type found struct {
		topLine
		order int
	}
	var all []found
	failed := 0
	for i, name := range names {
		a := answers[i]
		st.add(a.st)
		if a.err != nil {
			if err := ctx.Err(); err != nil {
				return nil, st, err
			}
			failed++
			if name == sharedName {
				failed += len(names) // nothing else has its chunks
			}
			c.complain("reading lines from %s: %v", name, a.err)
			continue
		}
		for _, l := range a.lines {
			if s := held[name][l.Found.Stream]; s != nil && l.Found.TS >= from && l.Found.TS < to { // only what was asked for
				l.Found.Stream = s.id
				all = append(all, found{l, len(all)})
			}
		}
	}
	if failed > c.tolerate() {
		return nil, st, fmt.Errorf("%d ingesters didn't answer", failed)
	}
	slices.SortFunc(all, func(a, b found) int {
		if a.Found.TS != b.Found.TS {
			if backward {
				return cmp.Compare(b.Found.TS, a.Found.TS)
			}
			return cmp.Compare(a.Found.TS, b.Found.TS)
		}
		return cmp.Or(cmp.Compare(a.Found.Stream, b.Found.Stream), cmp.Compare(a.order, b.order))
	})
	type key struct {
		stream, ts int64
		sum        uint64
	}
	seen := map[key]bool{}
	var out []foundLine
	for _, l := range all {
		if k := (key{l.Found.Stream, l.Found.TS, l.Sum}); !seen[k] && len(out) < limit {
			seen[k] = true
			out = append(out, l.Found)
		}
	}
	return out, st, nil
}

// takeLines is a source's best limit lines, each once, from its lines in time order: for shared storage's index, and
// an instance that doesn't find them itself. Streams are the source's ids, as from top.
func takeLines(ctx context.Context, src logSource, in linesRequest, limit int, pipeline []lqStage, held map[int64]*logStream, took func()) ([]topLine, queryStats, error) {
	var st queryStats
	steps, err := compilePipeline(pipeline)
	if err != nil {
		return nil, st, err
	}
	pre := leadingFilters(pipeline)
	var out []topLine
	var probe lineCtx
	type key struct {
		stream int64
		hash   uint64
	}
	var at int64
	seen := map[key]bool{} // the lines at time at
	err = src.lines(ctx, in, func(b []wireLine) bool {
		took()
		for _, wl := range b {
			s := held[wl.Stream]
			if s == nil || wl.TS < in.From || wl.TS >= in.To {
				continue
			}
			e := logEntry{ts: wl.TS, line: wl.Line, fields: wl.Fields}
			if wl.TS != at {
				clear(seen)
				at = wl.TS
			}
			if k := (key{wl.Stream, e.hash()}); seen[k] {
				continue
			} else {
				seen[k] = true
			}
			st.Lines++
			st.Bytes += int64(len(e.line))
			if l, ok := passLine(steps, pre, &probe, s, &e); ok {
				l.Stream = wl.Stream
				if out = append(out, topLine{l, lineSum(&e)}); len(out) == limit {
					return false
				}
			}
		}
		return true
	})
	return out, st, err
}

// primary is which of a stream's live holders counts it for a query over [from, to): the one whose lines cover the
// most of it, so a holder that came in later, or left, isn't picked for the time it has none.
func primary(s *logStream, srcs map[string]logSource, from, to int64) string {
	best, cover := "", int64(math.MinInt64)
	for _, name := range slices.Sorted(maps.Keys(s.holders)) {
		if srcs[name] == nil {
			continue
		}
		sp, c := s.spans[name], int64(math.MinInt64+1)
		if sp != [2]int64{} {
			c = min(sp[1], to) - max(sp[0], from)
		}
		if best == "" || c > cover {
			best, cover = name, c
		}
	}
	return best
}

// countRange counts r's lines of the streams in the cluster, each source its own (see above), using w for those
// merged, and says whether it did; when it doesn't (shared storage, an older instance), r is as it was.
func (c *logCluster) countRange(ctx context.Context, r *rangeRun, w *rangeWorker, streams []*logStream, pipeline []lqStage, at []int64, from, to int64, want chunkWant) (bool, queryStats, error) {
	var st queryStats
	if c.shared() {
		return false, st, nil
	}
	srcs, ids, held := c.holding(streams)
	names := slices.Sorted(maps.Keys(ids))
	for _, name := range names {
		if _, ok := srcs[name].(reducer); !ok {
			return false, st, nil
		}
	}
	first := map[*logStream]string{} // its primary
	holders := map[*logStream]int{}  // its live holders
	for _, s := range streams {
		first[s] = primary(s, srcs, from, to)
		for name := range s.holders {
			if srcs[name] != nil {
				holders[s]++
			}
		}
	}
	base := countRequest{Log: pipelineText(pipeline), Fn: r.q.fn, Range: r.q.rng, Offset: r.q.offset, By: r.q.by, Without: r.q.without,
		Grouped: r.q.grouped, Keep: r.q.keep, At: at}
	ask := func(name string, in countRequest) (countAnswer, error) {
		if len(in.IDs) == 0 {
			return countAnswer{}, nil
		}
		return srcs[name].(reducer).count(ctx, in)
	}
	answers, errs := make([]countAnswer, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		in := base
		in.IDs = ids[name]
		in.Count, in.Check = make([]bool, len(in.IDs)), make([]bool, len(in.IDs))
		for k, id := range in.IDs {
			s := held[name][id]
			in.Count[k], in.Check[k] = first[s] == name, holders[s] > 1
		}
		wg.Go(func() { answers[i], errs[i] = ask(name, in) })
	}
	wg.Wait()
	failed := 0
	for i, err := range errs {
		if errors.Is(err, errNoReduce) {
			return false, st, nil
		} else if err != nil {
			if err := ctx.Err(); err != nil {
				return false, st, err
			}
			failed++
			c.complain("counting lines on %s: %v", names[i], err)
		}
	}
	if failed > c.tolerate() {
		return false, st, fmt.Errorf("%d ingesters didn't answer", failed)
	}
	// each stream's sums on its holders that answered, and whether its primary did
	sums, counted := map[*logStream][]lineSums{}, map[*logStream]lineSums{}
	answered := map[*logStream]bool{}
	for i, name := range names {
		a := answers[i]
		if errs[i] != nil {
			continue
		}
		if len(a.Sums) != len(ids[name]) {
			return false, st, fmt.Errorf("%s answered for %d streams of %d", name, len(a.Sums), len(ids[name]))
		}
		st.add(a.Stats)
		if err := r.addCounts(a.Series, 1); err != nil {
			return false, st, fmt.Errorf("%s: %w", name, err)
		}
		for k, id := range ids[name] {
			s := held[name][id]
			if holders[s] > 1 {
				sums[s] = append(sums[s], a.Sums[k])
			}
			if first[s] == name {
				answered[s], counted[s] = true, a.Sums[k]
			}
		}
	}
	// the streams its primary's count isn't right for: it didn't answer, or holders with lines of it differ
	var redo []*logStream
	back := map[string][]int64{} // primary → its ids of the streams to take back out
	for _, s := range streams {
		ok := answered[s] || first[s] == ""
		var some lineSums
		for _, x := range sums[s] {
			if x.N == 0 {
				continue
			} else if some.N == 0 {
				some = x
			}
			ok = ok && x == some
		}
		ok = ok && (some.N == 0 || counted[s] == some)
		if !ok {
			redo = append(redo, s)
			if answered[s] && counted[s].N > 0 {
				back[first[s]] = append(back[first[s]], s.holders[first[s]])
			}
		}
	}
	if len(redo) == 0 {
		return true, st, nil
	}
	for name, list := range back { // they count them again, alone, to take back out
		in := base
		in.IDs, in.Count, in.Check = list, make([]bool, len(list)), make([]bool, len(list))
		for k := range in.Count {
			in.Count[k] = true
		}
		a, err := ask(name, in)
		if err != nil {
			return false, st, fmt.Errorf("counting again on %s: %w", name, err)
		}
		st.add(a.Stats)
		if err := r.addCounts(a.Series, -1); err != nil {
			return false, st, err
		}
	}
	err := c.lines(ctx, redo, from, to, false, want, func(s *logStream, e *logEntry) bool {
		r.line(w, s, e)
		return true
	})
	r.handOver(w, 0, 0)
	return true, st, err
}

// addCounts adds a source's counts by bin to r's, or with sign -1 takes them out.
func (r *rangeRun) addCounts(series []countSeries, sign int64) error {
	for _, cs := range series {
		if len(cs.N) != len(r.bins)+1 || len(cs.B) != 0 && len(cs.B) != len(cs.N) {
			return errors.New("counted in other bins")
		}
		key := labelKey(cs.Labels)
		a := r.all[key]
		if a == nil {
			a = &rangeAcc{labels: cs.Labels, n: make([]int64, len(r.bins)+1)}
			if r.bytesFn {
				a.b = make([]int64, len(r.bins)+1)
			}
			r.all[key] = a
		}
		for j, n := range cs.N {
			a.n[j] += sign * n
		}
		if a.b != nil {
			for j, b := range cs.B {
				a.b[j] += sign * b
			}
		}
	}
	return nil
}

// peerStatus is an instance's answer other than 200 or 204.
type peerStatus struct {
	code int
	text string
}

func (e *peerStatus) Error() string { return e.text }
