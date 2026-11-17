package unidash

// The newest part of a chart, kept between queries.
//
// A dashboard asks for the same chart every few seconds. Its parts wholly in the past come from the results cache
// (logcache.go); the newest part, where lines still come in, was counted again each time. For a counting range
// function (countingFunctions without unwrap, counted by bin in a rangeRun) the counts are kept instead, by who asks,
// the function and its steps, and the same chart asked again adds only the lines that are new since:
//
//   - chunks made since: SQLite numbers chunks in order, so they're those over the newest one counted;
//   - each stream's head: lines come into it in seq order and leave it from its start, as a chunk. A head that still
//     starts with the line it did gives the lines after the last one counted; one that doesn't has become a chunk
//     (new, above), so what it gave is taken back out and it's counted whole.
//
// The bins are the window starts and ends of every step phase + k·step, so a chart whose steps move on (a dashboard's
// now-relative time, on whole steps) finds its windows among them. Lines are counted from the first window's start
// on, without an end: bins go on to futureLog past now, as no line is dated later, so later windows need only new
// lines.
//
// Lines deleted or past their time leave a mark (logcache.go) that drops the counts. SQLite gives a chunk's id again
// once the newest chunk is deleted: the newest chunk counted must still be there, as it was, and the chunks counted
// are counted again each time (by an index), so a chunk deleted without a mark drops them too. Lines that come late,
// out of order or in new streams are new lines like any other.

import (
	"container/list"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"
)

const recentBins = 1 << 15 // the most bins kept for one chart

var errRecentStale = errors.New("the kept counts are out of date")

// recentCache keeps the newest parts' counts, up to the QueryRecent rule's bytes, forgetting the least recently used.
type recentCache struct {
	mu    sync.Mutex
	used  int64
	ll    *list.List // of *recentEntry, most recently used first
	items map[string]*list.Element
}

// A recentEntry is one chart's counts: a range function, for whom, at steps of one length and phase.
type recentEntry struct {
	mu          sync.Mutex // one query at a time
	key         string
	size        int64     // under recentCache's mu
	run         *rangeRun // nil until counted; its bins are the lattice from first, all the counts of chunks up to chunk and of heads
	step, phase int64
	first       int64    // the first bin's end, in sample time: the lines after it are counted
	chunk       int64    // the newest chunk counted
	top         [4]int64 // its stream, t0, t1 and lines: a chunk given its id again isn't it
	guard       int64    // chunks up to chunk with lines from first on, when last read
	born        int64    // when its counts began to be read, for the results cache's marks
	feeds       map[string]bool
	heads       map[int64]*recentHead // stream → what its head gave
}

type recentHead struct {
	first, upto int64                 // the seq its head started with (0: empty), and of the last line counted
	parts       map[string][]binCount // series → what it gave
}

// lo is the time of the oldest lines counted.
func (e *recentEntry) lo() int64 { return e.first - e.run.q.offset + 1 }

// recentCounts puts in r, a counting rangeRun of this store's streams at the steps at, the counts kept for them with
// what's new added, and says whether it did; when it doesn't, r is as it was, to count as before.
func (ls *logStore) recentCounts(ctx context.Context, r *rangeRun, streams []*logStream, at []int64, pipeline []lqStage, want chunkWant) (bool, queryStats, error) {
	var st queryStats
	c, limit, n := ls.qcache.Load(), ls.rules.Load().QueryRecent, len(at)
	if c == nil || limit <= 0 || n < 2 || at[n-1] < time.Now().Add(-cacheHead).UnixNano() {
		return false, st, nil
	}
	step, phase := at[1]-at[0], mod64(at[0], at[1]-at[0])
	first, hi := at[0]-r.q.rng, max(at[n-1], time.Now().Add(futureLog).UnixNano()+r.q.offset)+step
	if (hi-first)/step >= recentBins/2 {
		return false, st, nil
	}
	e := c.recent.entry(fmt.Sprintf("%s\x00%d\x00%d", r.q.recent, step, phase))
	e.mu.Lock()
	defer e.mu.Unlock()
	// counted anew too once more of it is before the chart than in it, so it doesn't grow as the chart moves on
	hit := e.run != nil && first >= e.first && first-e.first <= at[n-1]-first && !c.goneSince(e.feeds, e.lo(), e.born)
	var err error
	if hit {
		if st, err = ls.recentUpdate(ctx, e, streams, pipeline, want, hi); errors.Is(err, errRecentStale) {
			hit, err = false, nil
		}
	}
	if !hit && err == nil {
		e.run = &rangeRun{q: r.q, bytesFn: r.bytesFn, plain: r.plain, counting: true, all: map[string]*rangeAcc{},
			bins: lattice(phase, step, r.q.rng, first, hi)}
		e.step, e.phase, e.first, e.chunk, e.top, e.guard = step, phase, first, 0, [4]int64{}, 0
		e.born, e.feeds, e.heads = time.Now().UnixNano(), map[string]bool{}, map[int64]*recentHead{}
		st, err = ls.recentRead(ctx, e, streams, pipeline, want)
	}
	if err != nil {
		e.run = nil
		c.recent.forget(e)
		return false, st, err
	}
	if !e.answer(r, at) { // can't be: its steps are the lattice's
		e.run = nil
		c.recent.forget(e)
		return false, st, nil
	}
	c.recent.done(e, e.sizeOf(), limit)
	if hit {
		st.RecentHits++
	} else {
		st.RecentMisses++
	}
	return true, st, nil
}

func mod64(a, m int64) int64 { return (a%m + m) % m }

// lattice is every window end and start of the steps phase + k·step (k any whole number) from lo to hi.
func lattice(phase, step, rng, lo, hi int64) []int64 {
	var out []int64
	for _, off := range []int64{phase, phase - rng} {
		for t := lo + mod64(off-lo, step); t <= hi; t += step {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// recentUpdate readies e for a chart up to hi: its bins go on to hi, and the lines new since it was counted are added.
// errRecentStale says it must be counted anew.
func (ls *logStore) recentUpdate(ctx context.Context, e *recentEntry, streams []*logStream, pipeline []lqStage, want chunkWant, hi int64) (queryStats, error) {
	r := e.run
	if last := r.bins[len(r.bins)-1]; hi > last {
		more := lattice(e.phase, e.step, r.q.rng, last+1, hi)
		if len(r.bins)+len(more) > recentBins {
			return queryStats{}, errRecentStale
		}
		for _, a := range r.all {
			if a.n[len(r.bins)] != 0 { // lines dated past the last bin, which can't be split now
				return queryStats{}, errRecentStale
			}
		}
		r.bins = append(r.bins, more...)
		for _, a := range r.all {
			a.n = append(a.n, make([]int64, len(more))...)
			if a.b != nil {
				a.b = append(a.b, make([]int64, len(more))...)
			}
		}
	}
	in := make(map[int64]bool, len(streams))
	for _, s := range streams {
		in[s.id] = true
	}
	for id, h := range e.heads {
		if !in[id] {
			if len(h.parts) > 0 { // a stream gone while its head's lines were counted: deleted
				return queryStats{}, errRecentStale
			}
			delete(e.heads, id)
		}
	}
	return ls.recentRead(ctx, e, streams, pipeline, want)
}

// A recentSnap is what e reads, as it all was at one moment: never mid-flush.
type recentSnap struct {
	newest, guard int64        // the newest chunk, and the chunks up to it with lines from e's lo on
	top           [4]int64     // the newest chunk's stream, t0, t1 and lines
	chunks        []chunkRef   // the streams' chunks to read: all (e is new) or those over e.chunk
	heads         [][]logEntry // each stream's head lines to read: all of it, or those after the last counted
	whole         []bool       // the head is read whole, and what it gave taken back
}

// recentSnap reads what's new for e of the streams; errRecentStale if a chunk it counted is gone.
func (ls *logStore) recentSnap(ctx context.Context, e *recentEntry, streams []*logStream, want chunkWant) (*recentSnap, error) {
	lo := e.lo()
	sn := &recentSnap{heads: make([][]logEntry, len(streams)), whole: make([]bool, len(streams))}
	ls.wmu.RLock()
	defer ls.wmu.RUnlock()
	newest := func(where string, args ...any) (id int64, top [4]int64, err error) {
		err = ls.sql.QueryRowContext(ctx, "SELECT id, stream, t0, t1, lines FROM chunks "+where, args...).Scan(&id, &top[0], &top[1], &top[2], &top[3])
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return id, top, err
	}
	var err error
	if sn.newest, sn.top, err = newest("ORDER BY id DESC LIMIT 1"); err != nil {
		return nil, err
	}
	if e.chunk != 0 {
		if id, top, err := newest("WHERE id = ?", e.chunk); err != nil {
			return nil, err
		} else if id != e.chunk || top != e.top {
			return nil, errRecentStale
		}
	}
	scan := func(rows *sql.Rows, err error, each func(c chunkRef, stream int64, filter []byte)) error {
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c chunkRef
			var stream int64
			var filter []byte
			if err := rows.Scan(&c.id, &stream, &c.t0, &c.t1, &filter); err != nil {
				return err
			}
			each(c, stream, filter)
		}
		return rows.Err()
	}
	if e.chunk == 0 { // all the streams' chunks
		if err := ls.sql.QueryRowContext(ctx, "SELECT count(*) FROM chunks WHERE t1 >= ?", lo).Scan(&sn.guard); err != nil {
			return nil, err
		}
		for _, s := range streams {
			rows, err := ls.sql.QueryContext(ctx, "SELECT id, stream, t0, t1, filter FROM chunks WHERE stream = ? AND t1 >= ?", s.id, lo)
			err = scan(rows, err, func(c chunkRef, _ int64, filter []byte) {
				if want.may(filter) {
					c.s = s
					sn.chunks = append(sn.chunks, c)
				}
			})
			if err != nil {
				return nil, err
			}
		}
	} else {
		if err := ls.sql.QueryRowContext(ctx, "SELECT count(*) FROM chunks WHERE t1 >= ? AND id <= ?", lo, e.chunk).Scan(&sn.guard); err != nil {
			return nil, err
		} else if sn.guard != e.guard {
			return nil, errRecentStale
		}
		byID := make(map[int64]*logStream, len(streams))
		for _, s := range streams {
			byID[s.id] = s
		}
		rows, err := ls.sql.QueryContext(ctx, "SELECT id, stream, t0, t1, filter FROM chunks WHERE id > ? AND t1 >= ?", e.chunk, lo)
		err = scan(rows, err, func(c chunkRef, stream int64, filter []byte) {
			sn.guard++
			if c.s = byID[stream]; c.s != nil && want.may(filter) {
				sn.chunks = append(sn.chunks, c)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for i, s := range streams {
		h := e.heads[s.id]
		if h != nil && len(s.head) > 0 && s.head[0].seq == h.first {
			k, _ := slices.BinarySearchFunc(s.head, h.upto+1, func(e logEntry, seq int64) int { return cmpInt64(e.seq, seq) })
			sn.heads[i] = slices.Clone(s.head[k:])
		} else {
			sn.heads[i], sn.whole[i] = slices.Clone(s.head), true
		}
	}
	return sn, nil
}

// recentRead adds to e what's new of the streams.
func (ls *logStore) recentRead(ctx context.Context, e *recentEntry, streams []*logStream, pipeline []lqStage, want chunkWant) (queryStats, error) {
	var st queryStats
	sn, err := ls.recentSnap(ctx, e, streams, want)
	if err != nil {
		return st, err
	}
	ws, err := rangeWorkers(ls.queryWorkers(), pipeline)
	if err != nil {
		return st, err
	}
	r, lo := e.run, e.lo()
	for i, s := range streams {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		e.feeds[s.feed] = true
		h := e.heads[s.id]
		if h == nil {
			h = &recentHead{parts: map[string][]binCount{}}
			e.heads[s.id] = h
		}
		lines := sn.heads[i]
		if sn.whole[i] {
			r.takeBack(h.parts)
			clear(h.parts)
			h.first = 0
			if len(lines) > 0 {
				h.first = lines[0].seq
			}
		}
		if len(lines) == 0 {
			continue
		}
		h.upto = lines[len(lines)-1].seq
		for j := range lines {
			if lines[j].ts >= lo {
				r.line(&ws[0], s, &lines[j])
			}
		}
		for key, p := range ws[0].parts {
			h.parts[key] = appendRuns(h.parts[key], p.bins)
		}
		r.handOver(&ws[0], s.id, math.MaxInt64)
	}
	err = ls.eachChunk(ctx, sn.chunks, lo, math.MaxInt64, len(ws), nil, func(w int, c *chunkRef, entries []logEntry) error {
		for i := range entries {
			r.line(&ws[w], c.s, &entries[i])
		}
		r.handOver(&ws[w], c.s.id, c.id)
		return nil
	})
	for _, w := range ws {
		st.Lines += w.st.Lines
		st.Bytes += w.st.Bytes
		st.Matched += w.st.Matched
	}
	e.chunk, e.top, e.guard = sn.newest, sn.top, sn.guard
	return st, err
}

// appendRuns adds runs of lines in bins to a head's, the first joined to the last if they share a bin.
func appendRuns(dst, runs []binCount) []binCount {
	if k := len(dst) - 1; k >= 0 && len(runs) > 0 && dst[k].bin == runs[0].bin {
		dst[k].n += runs[0].n
		dst[k].b += runs[0].b
		runs = runs[1:]
	}
	return append(dst, runs...)
}

// takeBack takes what a head gave out of the counts, and the series left with none.
func (r *rangeRun) takeBack(parts map[string][]binCount) {
	for key, runs := range parts {
		a := r.all[key]
		if a == nil {
			continue
		}
		for _, bc := range runs {
			a.n[bc.bin] -= bc.n
			if a.b != nil {
				a.b[bc.bin] -= bc.b
			}
		}
		if !slices.ContainsFunc(a.n, func(n int64) bool { return n != 0 }) {
			delete(r.all, key)
		}
	}
}

// answer puts e's counts for at's windows in r, copied: series changes them. It says whether e's bins have them.
func (e *recentEntry) answer(r *rangeRun, at []int64) bool {
	b := e.run.bins
	i, ok1 := slices.BinarySearch(b, at[0]-r.q.rng)
	j, ok2 := slices.BinarySearch(b, at[len(at)-1])
	if !ok1 || !ok2 {
		return false
	}
	r.bins = b[i : j+1 : j+1]
	r.all = make(map[string]*rangeAcc, len(e.run.all))
	for key, a := range e.run.all {
		c := &rangeAcc{labels: a.labels, n: slices.Clone(a.n[i : j+2])}
		if a.b != nil {
			c.b = slices.Clone(a.b[i : j+2])
		}
		r.all[key] = c
	}
	return true
}

// sizeOf is about how much memory e takes.
func (e *recentEntry) sizeOf() int64 {
	n := int64(len(e.key) + 8*len(e.run.bins) + 256)
	for key, a := range e.run.all {
		n += int64(len(key) + 8*(len(a.n)+len(a.b)) + 64)
	}
	for _, h := range e.heads {
		n += 64
		for key, runs := range h.parts {
			n += int64(len(key) + 24*len(runs) + 16)
		}
	}
	return n
}

// entry is key's entry, made if new, and now the most recently used.
func (c *recentCache) entry(key string) *recentEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.ll, c.items = list.New(), map[string]*list.Element{}
	}
	if el := c.items[key]; el != nil {
		c.ll.MoveToFront(el)
		return el.Value.(*recentEntry)
	}
	e := &recentEntry{key: key}
	c.items[key] = c.ll.PushFront(e)
	return e
}

// done notes e's size after a query, and forgets the least recently used entries past limit bytes, and e if it alone
// is over a quarter of them.
func (c *recentCache) done(e *recentEntry, size, limit int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.items[e.key]
	if el == nil || el.Value != e { // forgotten meanwhile
		return
	}
	c.used += size - e.size
	e.size = size
	if size > limit/4 {
		c.drop(el)
	}
	for c.used > limit && c.ll.Len() > 0 {
		c.drop(c.ll.Back())
	}
}

func (c *recentCache) forget(e *recentEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.items[e.key]; el != nil && el.Value == e {
		c.drop(el)
	}
}

func (c *recentCache) drop(el *list.Element) {
	e := c.ll.Remove(el).(*recentEntry)
	delete(c.items, e.key)
	c.used -= e.size
}
