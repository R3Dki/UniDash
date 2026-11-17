package unidash

import (
	"cmp"
	"container/heap"
	"context"
	"database/sql"
	"errors"
	"slices"
)

// Reading the log store: the streams a query picks, and their lines in time order. Queries
// (logquery.go) run on top of these.

// streamsWhere returns the streams whose labels match; in a cluster, every ingester's (cluster_logs.go).
func (ls *logStore) streamsWhere(match func(labels map[string]string) bool) []*logStream {
	if ls.cluster != nil {
		return ls.cluster.streamsWhere(match)
	}
	return ls.localStreams(match)
}

// localStreams is streamsWhere in this store alone.
func (ls *logStore) localStreams(match func(labels map[string]string) bool) []*logStream {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out []*logStream
	for _, s := range ls.byID {
		if match(s.labels) {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b *logStream) int { return cmp.Compare(a.id, b.id) })
	return out
}

// A lineSource is a run of one stream's lines in time order: a chunk, read only when its turn
// comes, or the stream's head.
type lineSource struct {
	s       *logStream
	chunk   int64 // its id while not read yet; 0 once read, or for the head
	key     int64 // the time it's ordered by: the next line's, or before reading the chunk's first (or last) time
	entries []logEntry
	i       int
}

type sourceHeap struct {
	items    []*lineSource
	backward bool
}

func (h *sourceHeap) Len() int { return len(h.items) }
func (h *sourceHeap) Less(i, j int) bool {
	a, b := h.items[i], h.items[j]
	if a.key != b.key {
		return (a.key < b.key) != h.backward
	}
	return a.s.id < b.s.id // the same moment: a steady order
}
func (h *sourceHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *sourceHeap) Push(x any)    { h.items = append(h.items, x.(*lineSource)) }
func (h *sourceHeap) Pop() any {
	x := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return x
}

// lines calls fn with every line of the streams in [from, to) (unix nanoseconds), oldest first
// or with backward newest first, until fn returns false or ctx ends. Chunks are read one at a
// time as the merge reaches them, so stopping early reads little.
func (ls *logStore) lines(ctx context.Context, streams []*logStream, from, to int64, backward bool, fn func(s *logStream, e *logEntry) bool) error {
	return ls.linesOf(ctx, streams, from, to, backward, "", fn)
}

// linesOf is lines that, given a trace id, skips the chunks whose trace id filter says they don't hold it
// (spanstore.go). Heads, and chunks without a filter, are always read.
func (ls *logStore) linesOf(ctx context.Context, streams []*logStream, from, to int64, backward bool, trace string, fn func(s *logStream, e *logEntry) bool) error {
	if ls.cluster != nil { // the streams are the cluster's, from streamsWhere
		return ls.cluster.lines(ctx, streams, from, to, backward, trace, fn)
	}
	return ls.localLinesOf(ctx, streams, from, to, backward, trace, fn)
}

// localLines is lines for this store's own streams.
func (ls *logStore) localLines(ctx context.Context, streams []*logStream, from, to int64, backward bool, fn func(s *logStream, e *logEntry) bool) error {
	return ls.localLinesOf(ctx, streams, from, to, backward, "", fn)
}

// localLinesOf is linesOf for this store's own streams.
func (ls *logStore) localLinesOf(ctx context.Context, streams []*logStream, from, to int64, backward bool, trace string, fn func(s *logStream, e *logEntry) bool) error {
	h := &sourceHeap{backward: backward}
	in := func(ts int64) bool { return ts >= from && ts < to }
	add := func(src *lineSource) {
		src.entries = slices.DeleteFunc(src.entries, func(e logEntry) bool { return !in(e.ts) })
		if len(src.entries) == 0 {
			return
		}
		slices.SortStableFunc(src.entries, func(a, b logEntry) int { return cmp.Compare(a.ts, b.ts) })
		if backward {
			slices.Reverse(src.entries)
		}
		src.i, src.key = 0, src.entries[0].ts
		heap.Push(h, src)
	}
	ls.wmu.RLock() // a stream's head and chunks as they are together, never mid-flush
	for _, s := range streams {
		ls.mu.Lock()
		head := slices.Clone(s.head)
		ls.mu.Unlock()
		add(&lineSource{s: s, entries: head})
		rows, err := ls.sql.QueryContext(ctx, "SELECT id, t0, t1, filter FROM chunks WHERE stream = ? AND t1 >= ? AND t0 < ?", s.id, from, to)
		if err != nil {
			ls.wmu.RUnlock()
			return err
		}
		for rows.Next() {
			var id, t0, t1 int64
			var filter []byte
			if err := rows.Scan(&id, &t0, &t1, &filter); err != nil {
				rows.Close()
				ls.wmu.RUnlock()
				return err
			}
			if trace != "" && !filterHas(filter, trace) {
				continue
			}
			key := t0
			if backward {
				key = t1
			}
			heap.Push(h, &lineSource{s: s, chunk: id, key: key})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			ls.wmu.RUnlock()
			return err
		}
	}
	ls.wmu.RUnlock()
	for h.Len() > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		src := heap.Pop(h).(*lineSource)
		if src.chunk != 0 { // its turn: read it, then it takes its place by its first line
			data, err := ls.chunkData(ctx, src.chunk)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNoObject) {
				continue // deleted meanwhile by retention
			} else if err != nil {
				return err
			}
			entries, err := decodeChunkIn(data, from, to)
			if err != nil {
				return err
			}
			add(&lineSource{s: src.s, entries: entries})
			continue
		}
		if !fn(src.s, &src.entries[src.i]) {
			return nil
		}
		if src.i++; src.i < len(src.entries) {
			src.key = src.entries[src.i].ts
			heap.Push(h, src)
		}
	}
	return nil
}

// A logTail gets new lines of the streams it matches as they're saved, for live views. A tail
// that falls behind loses lines rather than slowing the store down, and counts them.
type logTail struct {
	match   func(s *logStream) bool
	ch      chan tailLine
	dropped int // lines lost because ch was full; read and written under the store's mu
}

type tailLine struct {
	s *logStream
	e logEntry
}

// tail starts sending matching new lines; stop ends it and closes the channel. In a cluster they
// come from every ingester.
func (ls *logStore) tail(match func(s *logStream) bool) (t *logTail, stop func()) {
	if ls.cluster != nil {
		return ls.cluster.tail(ls, match)
	}
	return ls.localTail(match)
}

// localTail is tail for this store's own lines.
func (ls *logStore) localTail(match func(s *logStream) bool) (t *logTail, stop func()) {
	t = &logTail{match: match, ch: make(chan tailLine, 4096)}
	ls.mu.Lock()
	ls.tails = append(ls.tails, t)
	ls.mu.Unlock()
	return t, func() {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		if i := slices.Index(ls.tails, t); i >= 0 {
			ls.tails = slices.Delete(ls.tails, i, i+1)
			close(t.ch)
		}
	}
}

// tellTails hands a new line to the tails that want it. The caller holds mu.
func (ls *logStore) tellTails(s *logStream, e logEntry) {
	for _, t := range ls.tails {
		if t.match(s) {
			select {
			case t.ch <- tailLine{s, e}:
			default:
				t.dropped++
			}
		}
	}
}

// deleteLines removes the lines of the streams in [from, to) for which drop returns true (nil:
// all of them), from chunks (rewritten, or deleted when emptied) and heads. It returns how many
// went. For a secret logged by mistake, say.
func (ls *logStore) deleteLines(ctx context.Context, streams []*logStream, from, to int64, drop func(line string) bool) (int, error) {
	ls.wmu.Lock() // the writer isn't between taking lines and writing them meanwhile
	defer ls.wmu.Unlock()
	gone := 0
	match := func(e *logEntry) bool { return e.ts >= from && e.ts < to && (drop == nil || drop(e.line)) }
	for _, s := range streams {
		ls.mu.Lock()
		var seqs []int64
		kept, walled := s.head[:0], s.walled
		for i, e := range s.head {
			if !match(&e) {
				kept = append(kept, e)
				continue
			}
			seqs = append(seqs, e.seq)
			s.bytes -= e.size()
			ls.memory -= int64(e.size())
			delete(s.seen, e.hash())
			if i < walled { // walled counts written lines from the start of the head, as it was before this loop
				s.walled--
			}
		}
		s.head = kept
		if len(seqs) > 0 { // lines still waiting to be written to the head table don't get written
			ls.pending = slices.DeleteFunc(ls.pending, func(r walRow) bool {
				if r.s == s && slices.Contains(seqs, r.e.seq) {
					if !r.noWrite {
						ls.pendBytes -= r.e.size()
					}
					return true
				}
				return false
			})
		}
		ls.mu.Unlock()
		gone += len(seqs)
		for _, seq := range seqs {
			if _, err := ls.sql.ExecContext(ctx, "DELETE FROM head WHERE seq = ?", seq); err != nil {
				return gone, err
			}
		}
		rows, err := ls.sql.QueryContext(ctx, "SELECT id FROM chunks WHERE stream = ? AND t1 >= ? AND t0 < ?", s.id, from, to)
		if err != nil {
			return gone, err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return gone, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		type rewrite struct {
			id   int64
			keep []logEntry
		}
		var changes []rewrite
		for _, id := range ids {
			// shortcut: chunks in a bucket are fetched while wmu holds the writer; fine for rare deletes, fetch first if they get big
			data, err := ls.chunkData(ctx, id)
			if errors.Is(err, errNoObject) {
				continue
			} else if err != nil {
				return gone, err
			}
			entries, err := decodeChunk(data)
			if err != nil {
				return gone, err
			}
			keep := slices.DeleteFunc(slices.Clone(entries), func(e logEntry) bool { return match(&e) })
			if n := len(entries) - len(keep); n > 0 {
				gone += n
				changes = append(changes, rewrite{id, keep})
			}
		}
		for _, c := range changes {
			if len(c.keep) == 0 {
				if _, err := ls.sql.ExecContext(ctx, "DELETE FROM chunks WHERE id = ?", c.id); err != nil {
					return gone, err
				}
				continue
			}
			data, err := encodeChunk(c.keep)
			if err != nil {
				return gone, err
			}
			size := 0
			for i := range c.keep {
				size += c.keep[i].size()
			}
			// key = NULL: a chunk from the bucket is local again, and its old object goes
			_, err = ls.sql.ExecContext(ctx, "UPDATE chunks SET data = ?, key = NULL, t0 = ?, t1 = ?, lines = ?, bytes = ?, filter = ? WHERE id = ?",
				data, c.keep[0].ts, c.keep[len(c.keep)-1].ts, len(c.keep), size, chunkFilter(s.labels, c.keep), c.id)
			if err != nil {
				return gone, err
			}
		}
	}
	return gone, nil
}
