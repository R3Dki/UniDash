package unidash

// Logs in cluster mode with local storage (plan item 74): each stream is kept by its owners on the ring, and
// queries ask every ingester and merge the answers. See docs/cluster.md. Without -peers, logStore.cluster is nil
// and none of this runs.
//
// Writing. Lines enter on any instance (hub.publish → logStore.appendLines), which applies the feed's limits once,
// groups the lines by stream and hands each stream's lines to its owners: appended here, or batched to POST
// /api/cluster/push. A write counts once a quorum of a stream's owners wrote it. Agents hear their lines are safe
// only then (logStore.saved); a write that misses its quorum ends the agent's session, so it sends the lines again
// from its spool.
//
// Reading. logStore.streamsWhere, lines and tail ask every logSource: streams are merged by label set into one
// logStream each, whose holders say which source keeps it under which id; lines come in time order, with the
// copies replicas keep dropped. The querier applies the caller's permissions to what it gets, as it does alone,
// and takes only lines of streams it asked for.
//
// Splitting. The parts of a long query (logcache.go) go in turn to the live query members (POST
// /api/cluster/query), which run them for the same user.

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"container/heap"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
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

var streamListTTL = time.Second // how long a querier keeps the cluster's list of streams

const (
	maxPushBatch = 4 << 20  // bytes of lines in one push
	maxPushQueue = 64 << 20 // bytes waiting for one ingester before appends wait
	pushTimeout  = 10 * time.Second
)

type logCluster struct {
	s *Server

	mu     sync.Mutex
	cond   *sync.Cond                 // signalled when a queue shrinks, and when the server stops
	seq    int64                      // writes handed out
	writes []*logWrite                // not finished yet, oldest first
	failed map[int64]time.Time        // writes that missed their quorum, and when
	queues map[string]*pushQueue      // lines waiting for each ingester
	keys   map[string]map[string]bool // feed → its streams that lines brought in here, for its limit
	late   map[string]int64           // feed → its oldest late line written since the queriers were last told

	smu    sync.Mutex // the cluster's streams, kept streamListTTL
	listed time.Time
	list   []*logStream

	cmu  sync.Mutex
	said time.Time // when a failure was last logged

	sh sharedLogs // shared storage (cluster_logs_shared.go)
}

// A logWrite is one appendLines call: its streams, and how many of each one's owners wrote it.
type logWrite struct {
	seq          int64
	need, stored []int // per stream
	left         int   // owners that haven't answered
	done         bool
	feed         string
	late         int64 // its oldest line, if older than the results cache's head; else 0
}

// A pushItem is a write's lines for one owner.
type pushItem struct {
	w            *logWrite
	groups       []int // the write's streams it holds
	org          int
	feed, module string
	lines        []pushLine
	size         int
}

type pushQueue struct {
	items []*pushItem
	size  int
	wake  chan struct{}
}

// What instances send each other. Gob, not JSON: lines keep their bytes as they are, and values may be NaN.
type (
	pushGroup struct {
		Feed, Module string
		Lines        []pushLine
		Org          int // its organization (orgs.go); 0 from an instance before organizations: 1
	}
	pushLine struct {
		Labels map[string]string // the module's and level, as appendLines gets them
		TS     int64
		Line   string
		Fields []byte
	}
	wireStream struct {
		ID             int64
		Labels         map[string]string
		Org            int
		Oldest, Newest int64 // its lines' times this source holds (logStream's), 0 for none or not known
	}
	wireLine struct {
		Stream, TS int64
		Line       string
		Fields     []byte
	}
	linesRequest struct {
		IDs      []int64
		From, To int64
		Backward bool
		Trace    string       // a trace id: only the chunks whose filter may hold it (spanstore.go); an older instance reads all
		Tokens   [][][]uint64 // only the chunks whose token filter may hold these (chunkWant); an older instance reads all
	}
	lineBatch struct {
		Lines []wireLine
		Err   string // the last batch, when reading failed
	}
	tailBatch struct {
		Streams map[int64]map[string]string // the labels of streams new in this tail
		Orgs    map[int64]int               // and their organizations
		Lines   []wireLine
	}
	deleteRequest struct {
		Query    string
		From, To int64
		Org      int // only this organization's streams; 0: every one's
	}
	markWire struct {
		Feed     string
		From, To int64
	}
	partRequest struct {
		Query    string
		Lines    bool // a log query's part, from From to To; else a metric part, at At
		From, To int64
		Limit    int
		Forward  bool
		At       []int64
		History  bool // range functions read numeric history too
	}
	partResult struct {
		Lines  []foundLine
		Series []metricSeries
		Stats  queryStats
		Feeds  []string
	}
)

// joinLogCluster gives the log store its cluster side in cluster mode. It then refills the log feeds itself, once
// the cluster has formed, and says so.
func (s *Server) joinLogCluster(ls *logStore) bool {
	if s.cluster == nil {
		return false
	}
	c := &logCluster{s: s, failed: map[int64]time.Time{}, queues: map[string]*pushQueue{},
		keys: map[string]map[string]bool{}, late: map[string]int64{}}
	c.cond = sync.NewCond(&c.mu)
	ls.cluster = c
	go c.loop()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		c.sharedLoop() // cluster_logs_shared.go
	}()
	// shortcut: refills, from every ingester, the feeds this instance keeps streams of, once; a feed whose agent
	// moves here later shows only new lines; refill a log feed when its agent connects if that matters.
	go func() {
		select {
		case <-s.ctx.Done():
		case <-time.After(s.cluster.tm.suspectAfter): // the other members are known by then
			if s.hub.logs.Load() == ls {
				s.replayLogs(ls)
			}
		}
	}()
	return true
}

// memberPrefix keeps each instance's chunks apart in a shared bucket: its stream ids are its own.
func (s *Server) memberPrefix() string {
	if s.cluster == nil {
		return ""
	}
	return "members/" + s.cluster.name + "/"
}

func (c *logCluster) replicas() int {
	n := 3
	c.s.st.view(func(st *State) { n = st.Cluster.Replicas })
	return max(n, 1)
}

// tolerate is how many sources may fail a read before it fails: every stream has a copy elsewhere.
func (c *logCluster) tolerate() int {
	return max(len(c.s.cluster.owners("", c.replicas()))-1, 0)
}

func (c *logCluster) complain(format string, args ...any) {
	c.cmu.Lock()
	quiet := time.Since(c.said) < 10*time.Second
	if !quiet {
		c.said = time.Now()
	}
	c.cmu.Unlock()
	if !quiet {
		log.Printf("cluster logs: "+format, args...)
	}
}

// loop tells the queriers about late lines once a second, and wakes appends waiting when the server stops.
func (c *logCluster) loop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-c.s.ctx.Done():
			c.mu.Lock()
			c.cond.Broadcast()
			c.mu.Unlock()
			return
		case <-tick.C:
			c.mu.Lock()
			late := c.late
			c.late = map[string]int64{}
			c.mu.Unlock()
			var marks []markWire
			for feed, t := range late {
				marks = append(marks, markWire{feed, t, math.MaxInt64})
			}
			if len(marks) > 0 {
				c.broadcast(marks)
			}
		}
	}
}

// ---- writing

// append sends an organization's feed's lines to their streams' owners and returns the write's seq, for saved.
func (c *logCluster) append(org int, feed, module string, lines []parsedLine) (int64, error) {
	r := c.s.rule()
	n := c.replicas()
	var late int64
	if r.QueryCache > 0 || r.QueryCacheURL != "" {
		oldest := int64(math.MaxInt64)
		for _, l := range lines {
			oldest = min(oldest, l.ts)
		}
		if oldest < time.Now().Add(-cacheHead).UnixNano() {
			late = oldest
		}
	}
	type stream struct {
		key   string
		lines []pushLine
	}
	var streams []*stream
	index := map[string]int{}
	stripped := 0
	org = orgID(org)
	orgMax := c.s.orgStreams(org) // quota.go
	var inCluster int
	var known map[string]bool
	if orgMax > 0 { // its streams on every instance; near the limit, which they are, so streams that exist go on
		if inCluster = c.s.orgStreamsNow(org); inCluster >= orgMax*9/10 {
			known = c.orgKeys(org)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range lines {
		key := streamKey(org, streamLabels(feed, module, l.labels))
		// the organization's, as a feed no feed is named, counting those elsewhere too
		if !c.admit(feed, key, r.MaxStreams, 0, nil) || !c.admit("\x00org "+strconv.Itoa(org), key, orgMax, inCluster, known) {
			stripLabels(&l)
			key = streamKey(org, streamLabels(feed, module, l.labels))
			stripped++
		}
		i, ok := index[key]
		if !ok {
			i = len(streams)
			index[key] = i
			streams = append(streams, &stream{key: key})
		}
		streams[i].lines = append(streams[i].lines, pushLine{l.labels, l.ts, l.line, l.fields})
	}
	w := &logWrite{need: make([]int, len(streams)), stored: make([]int, len(streams)), feed: feed, late: late}
	items := map[string]*pushItem{}
	for i, st := range streams {
		owners := c.s.cluster.owners(strconv.Itoa(org)+"\x00"+st.key, n)
		w.need[i] = len(owners)/2 + 1 // with no owners, a quorum of 1 that can't be had
		for _, o := range owners {
			it := items[o]
			if it == nil {
				it = &pushItem{w: w, org: org, feed: feed, module: module}
				items[o] = it
			}
			it.groups = append(it.groups, i)
			it.lines = append(it.lines, st.lines...)
			for _, l := range st.lines {
				it.size += len(l.Line) + len(l.Fields) + 64
			}
		}
	}
	full := func() bool {
		for name := range items {
			if q := c.queues[name]; q != nil && q.size > maxPushQueue {
				return true
			}
		}
		return false
	}
	for c.s.ctx.Err() == nil && full() {
		c.cond.Wait() // the wait reaches back to the sources, as the store's own does
	}
	c.seq++
	w.seq, w.left = c.seq, len(items)
	c.writes = append(c.writes, w)
	for name, it := range items {
		c.enqueue(name, it)
	}
	if w.left == 0 {
		c.finish(w)
	}
	if stripped > 0 {
		return w.seq, partlySaved(fmt.Sprintf("over %d label combinations: lines with new ones are saved with their labels as fields", r.MaxStreams))
	}
	return w.seq, nil
}

// admit says whether a feed may have a stream, under its limit (0: none): one that came in here before, or one of
// known, always; a new one while those here, or elsewhere (as last counted), are fewer than the limit. The caller
// holds mu.
// shortcut: a feed's own limit counts the streams that came in through this instance since it started, so a feed
// whose agent moves between instances may get up to the limit on each; count them as organizations' are if that
// matters.
func (c *logCluster) admit(feed, key string, limit, elsewhere int, known map[string]bool) bool {
	keys := c.keys[feed]
	switch {
	case limit <= 0 || keys[key]:
		return true
	case !known[key] && max(len(keys), elsewhere) >= limit:
		return false
	case keys == nil:
		keys = map[string]bool{}
		c.keys[feed] = keys
	}
	keys[key] = true
	return true
}

// enqueue adds a write's lines to an owner's queue, starting its sender the first time. The caller holds mu.
func (c *logCluster) enqueue(name string, it *pushItem) {
	q := c.queues[name]
	if q == nil {
		q = &pushQueue{wake: make(chan struct{}, 1)}
		c.queues[name] = q
		go c.sender(name, q)
	}
	q.items = append(q.items, it)
	q.size += it.size
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// sender delivers an owner's queue, a batch at a time, in order.
// shortcut: lines still queued when the server stops are dropped; agents send theirs again, pushes and receivers
// don't. Deliver the queues before stopping if that matters.
func (c *logCluster) sender(name string, q *pushQueue) {
	for {
		select {
		case <-q.wake:
		case <-c.s.ctx.Done():
			return
		}
		for {
			c.mu.Lock()
			n, size := 0, 0
			for n < len(q.items) && (n == 0 || size+q.items[n].size <= maxPushBatch) {
				size += q.items[n].size
				n++
			}
			items := q.items[:n:n]
			q.items, q.size = q.items[n:], q.size-size
			c.cond.Broadcast()
			c.mu.Unlock()
			if n == 0 {
				break
			}
			batch := make([]pushGroup, n)
			for i, it := range items {
				batch[i] = pushGroup{it.feed, it.module, it.lines, it.org}
			}
			err := c.deliver(name, batch)
			if err != nil {
				c.complain("log lines not written on %s: %v", name, err)
			}
			c.mu.Lock()
			for _, it := range items {
				w := it.w
				if err == nil {
					for _, g := range it.groups {
						w.stored[g]++
					}
				}
				if w.left--; w.left == 0 {
					c.finish(w)
				}
			}
			c.mu.Unlock()
		}
	}
}

// deliver writes a batch on an owner: here, or on a live ingester by POST /api/cluster/push.
func (c *logCluster) deliver(name string, batch []pushGroup) error {
	if name == c.s.cluster.name {
		return c.storeHere(batch)
	}
	ms := c.s.cluster.alive("ingest")
	i := slices.IndexFunc(ms, func(m member) bool { return m.Name == name })
	if i < 0 {
		return errors.New("it isn't up") // a suspect member would only make the batch wait
	}
	m := ms[i]
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if err := gob.NewEncoder(zw).Encode(batch); err != nil {
		return err
	}
	zw.Close()
	ctx, cancel := context.WithTimeout(c.s.ctx, pushTimeout)
	defer cancel()
	resp, err := c.send(ctx, m, "", "/api/cluster/push", b.Bytes())
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// storeHere appends a batch to this instance's store and waits until it's written.
func (c *logCluster) storeHere(batch []pushGroup) error {
	ls := c.s.hub.logs.Load()
	if ls == nil {
		return errors.New("the log store isn't open")
	}
	var last int64
	for _, g := range batch {
		lines := make([]parsedLine, len(g.Lines))
		for i, l := range g.Lines {
			lines[i] = parsedLine{labels: l.Labels, ts: l.TS, line: l.Line, fields: l.Fields}
		}
		seq, err := ls.appendLocal(g.Org, g.Feed, g.Module, lines, 0) // the instance they entered on applied the limit
		if err != nil {
			return err
		}
		last = max(last, seq)
	}
	for deadline := time.Now().Add(pushTimeout - 2*time.Second); ls.committed.Load() < last; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) || c.s.ctx.Err() != nil {
			return errors.New("the lines weren't written in time")
		}
	}
	return nil
}

// finish settles a write all its owners answered for, and moves saved on past what's settled. The caller holds mu.
func (c *logCluster) finish(w *logWrite) {
	w.done = true
	for i, need := range w.need {
		if w.stored[i] < need {
			c.failed[w.seq] = time.Now()
			c.complain("log lines reached %d of the %d ingesters they needed; agents send theirs again", w.stored[i], need)
			break
		}
	}
	if t, ok := c.late[w.feed]; w.late != 0 && c.failed[w.seq].IsZero() && (!ok || w.late < t) {
		c.late[w.feed] = w.late // the queriers hear of late lines once they're written
	}
	for len(c.writes) > 0 && c.writes[0].done {
		c.writes = c.writes[1:]
	}
}

func (c *logCluster) saved() (int64, func(int64) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	committed := c.seq
	if len(c.writes) > 0 {
		committed = c.writes[0].seq - 1
	}
	maps.DeleteFunc(c.failed, func(_ int64, at time.Time) bool { return time.Since(at) > 10*time.Minute })
	if len(c.failed) == 0 {
		return committed, nil
	}
	failed := maps.Clone(c.failed)
	return committed, func(seq int64) bool { return !failed[seq].IsZero() }
}

// saved is how far writes are safe, for agents' acks: the lines of the seq appendLines returned are once it's
// reached, unless failed (cluster mode, nil while nothing failed) says their write missed its quorum.
func (ls *logStore) saved() (committed int64, failed func(seq int64) bool) {
	if ls.cluster != nil {
		return ls.cluster.saved()
	}
	return ls.committed.Load(), nil
}

// ---- reading

// A logSource is where a querier finds streams and their lines: this instance's store, or another ingester over
// /api/cluster/…. Each method is one step of a read.
type logSource interface {
	name() string
	streams(ctx context.Context) ([]wireStream, error)
	lines(ctx context.Context, in linesRequest, emit func([]wireLine) bool) error // in time order
	tail(ctx context.Context, emit func(tailBatch) bool) error                    // new lines as they're written
	stats(ctx context.Context, ids []int64) ([][3]int64, error)                   // each stream's chunks, lines and bytes
	delete(ctx context.Context, in deleteRequest) (int, error)
}

// sources are every live ingester. Shared storage joins its own source here, the index in PostgreSQL with the
// bucket, and the ingesters then answer for their heads and held chunks only (cluster_logs_shared.go).
func (c *logCluster) sources() []logSource {
	var out []logSource
	for _, m := range c.s.cluster.alive("ingest") {
		if m.Name != c.s.cluster.name {
			out = append(out, peerSource{c, m})
		} else if ls := c.s.hub.logs.Load(); ls != nil {
			out = append(out, localSource{ls, m.Name})
		}
	}
	return append(out, c.sharedSources()...)
}

// orgKeys is the stream keys org has in the cluster, from allStreams.
func (c *logCluster) orgKeys(org int) map[string]bool {
	keys := map[string]bool{}
	for _, st := range c.allStreams() {
		if st.org == org {
			keys[streamKey(org, st.labels)] = true
		}
	}
	return keys
}

// allStreams is every source's streams, one per label set.
// shortcut: every ingester sends all its streams and the querier matches them, kept for a second; send the
// selector along once clusters keep hundreds of thousands of streams.
func (c *logCluster) allStreams() []*logStream {
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.list != nil && time.Since(c.listed) < streamListTTL {
		return c.list
	}
	srcs := c.sources()
	got, errs := make([][]wireStream, len(srcs)), make([]error, len(srcs))
	ctx, cancel := context.WithTimeout(c.s.ctx, 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Go(func() { got[i], errs[i] = src.streams(ctx) })
	}
	wg.Wait()
	byKey := map[string]*logStream{}
	out := []*logStream{}
	for i, list := range got {
		if errs[i] != nil {
			c.complain("listing %s's streams: %v", srcs[i].name(), errs[i])
			continue
		}
		for _, w := range list {
			key := streamKey(orgID(w.Org), w.Labels)
			st := byKey[key]
			if st == nil {
				st = &logStream{id: int64(ringHash(key) >> 1), org: orgID(w.Org), feed: w.Labels["feed"], module: w.Labels["module"], labels: w.Labels, holders: map[string]int64{}}
				byKey[key] = st
				out = append(out, st)
			}
			st.holders[srcs[i].name()] = w.ID
			if w.Oldest != 0 && (st.oldest == 0 || w.Oldest < st.oldest) {
				st.oldest = w.Oldest
			}
			st.newest = max(st.newest, w.Newest)
		}
	}
	slices.SortFunc(out, func(a, b *logStream) int { return cmp.Compare(a.id, b.id) })
	c.list, c.listed = out, time.Now()
	return out
}

func (c *logCluster) streamsWhere(match func(labels map[string]string) bool) []*logStream {
	var out []*logStream
	for _, st := range c.allStreams() {
		if match(st.labels) {
			out = append(out, st)
		}
	}
	return out
}

// streamByID finds a stream by the id queries return (getQueryContext's ?stream=).
func (ls *logStore) streamByID(id int64) *logStream {
	if ls.cluster != nil {
		for _, st := range ls.cluster.allStreams() {
			if st.id == id {
				return st
			}
		}
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.byID[id]
}

type lineCursor struct {
	src   string
	ch    chan []wireLine
	batch []wireLine
	i     int
	err   error // once ch is closed
}

type cursorHeap struct {
	items    []*lineCursor
	backward bool
}

func (h *cursorHeap) Len() int { return len(h.items) }
func (h *cursorHeap) Less(i, j int) bool {
	a, b := h.items[i], h.items[j]
	if ta, tb := a.batch[a.i].TS, b.batch[b.i].TS; ta != tb {
		return (ta < tb) != h.backward
	}
	return a.src < b.src
}
func (h *cursorHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *cursorHeap) Push(x any)    { h.items = append(h.items, x.(*lineCursor)) }
func (h *cursorHeap) Pop() any {
	x := h.items[len(h.items)-1]
	h.items = h.items[:len(h.items)-1]
	return x
}

// lines is logStore.lines over the cluster's streams: each source's lines of them, merged in time order, the
// copies of a line its replicas keep given once.
func (c *logCluster) lines(ctx context.Context, streams []*logStream, from, to int64, backward bool, want chunkWant, fn func(s *logStream, e *logEntry) bool) error {
	srcs := map[string]logSource{}
	for _, src := range c.sources() {
		srcs[src.name()] = src
	}
	ids := map[string][]int64{}
	held := map[string]map[int64]*logStream{} // source → its id → the stream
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Shared storage's index is read once each ingester took its heads and held chunks, which it does before
	// answering, so a chunk uploaded meanwhile is in one or the other: a held chunk stays coverDelay after it's in.
	var heads sync.WaitGroup
	for name := range ids {
		if name != sharedName {
			heads.Add(1)
		}
	}
	var curs []*lineCursor
	for name, list := range ids {
		cur := &lineCursor{src: name, ch: make(chan []wireLine, 4), i: -1}
		curs = append(curs, cur)
		took := func() {}
		if name != sharedName {
			took = sync.OnceFunc(heads.Done)
		}
		go func() {
			defer close(cur.ch)
			defer took()
			if name == sharedName {
				heads.Wait()
			}
			cur.err = srcs[name].lines(ctx, linesRequest{list, from, to, backward, want.Trace, want.Tokens}, func(b []wireLine) bool {
				took()
				select {
				case cur.ch <- b:
					return true
				case <-ctx.Done():
					return false
				}
			})
		}()
	}
	failed := 0
	next := func(cur *lineCursor) bool { // moves cur to its next line; false once it has none
		for cur.i++; cur.i >= len(cur.batch); cur.i = 0 {
			b, ok := <-cur.ch
			if !ok {
				if cur.err != nil && ctx.Err() == nil {
					failed++
					if cur.src == sharedName {
						failed += len(curs) // nothing else has its chunks
					}
					c.complain("reading lines from %s: %v", cur.src, cur.err)
				}
				return false
			}
			cur.batch = b
		}
		return true
	}
	h := &cursorHeap{backward: backward}
	for _, cur := range curs {
		if next(cur) {
			heap.Push(h, cur)
		}
	}
	type key struct {
		stream int64
		hash   uint64
	}
	var at int64
	seen := map[key]bool{} // the lines given at time at
	for h.Len() > 0 {
		cur := h.items[0]
		wl := cur.batch[cur.i]
		if next(cur) {
			heap.Fix(h, 0)
		} else {
			heap.Pop(h)
		}
		s := held[cur.src][wl.Stream]
		if s == nil || wl.TS < from || wl.TS >= to { // only what was asked for
			continue
		}
		e := logEntry{ts: wl.TS, line: wl.Line, fields: wl.Fields}
		if wl.TS != at {
			clear(seen)
			at = wl.TS
		}
		k := key{s.id, e.hash()}
		if seen[k] {
			continue
		}
		seen[k] = true
		if !fn(s, &e) {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed > c.tolerate() {
		return fmt.Errorf("%d ingesters didn't answer", failed)
	}
	return nil
}

// tail is logStore.tail over the cluster: every ingester's new lines, each line once. Ingesters that come up while
// it runs join it within 5 seconds.
// shortcut: every ingester sends all its new lines and the querier matches them; send the selector along if tails
// of busy clusters get too much.
func (c *logCluster) tail(ls *logStore, match func(s *logStream) bool) (*logTail, func()) {
	t := &logTail{match: match, ch: make(chan tailLine, 4096)}
	ctx, cancel := context.WithCancel(c.s.ctx)
	var wg sync.WaitGroup
	type key struct {
		stream int64
		hash   uint64
	}
	var mu sync.Mutex
	running := map[string]bool{}
	seen := map[key]time.Time{} // recent lines, to drop the copies from replicas
	pruned := time.Now()
	run := func(src logSource) {
		defer wg.Done()
		streams := map[int64]*logStream{} // the source's ids
		err := src.tail(ctx, func(b tailBatch) bool {
			for id, labels := range b.Streams {
				key := streamKey(orgID(b.Orgs[id]), labels)
				streams[id] = &logStream{id: int64(ringHash(key) >> 1), org: orgID(b.Orgs[id]), feed: labels["feed"], module: labels["module"], labels: labels}
			}
			now := time.Now()
			mu.Lock()
			defer mu.Unlock()
			for _, wl := range b.Lines {
				s := streams[wl.Stream]
				if s == nil {
					continue
				}
				e := logEntry{ts: wl.TS, line: wl.Line, fields: wl.Fields}
				k := key{s.id, e.hash()}
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = now
				if !match(s) {
					continue
				}
				select {
				case t.ch <- tailLine{s, e}:
				default:
					ls.mu.Lock()
					t.dropped++
					ls.mu.Unlock()
				}
			}
			if now.Sub(pruned) > 10*time.Second {
				maps.DeleteFunc(seen, func(_ key, at time.Time) bool { return now.Sub(at) > 30*time.Second })
				pruned = now
			}
			return true
		})
		if err != nil && ctx.Err() == nil {
			c.complain("tailing %s: %v", src.name(), err)
		}
		mu.Lock()
		delete(running, src.name())
		mu.Unlock()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			for _, src := range c.sources() {
				mu.Lock()
				start := !running[src.name()]
				running[src.name()] = true
				mu.Unlock()
				if start {
					wg.Add(1)
					go run(src)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	var once sync.Once
	return t, func() {
		once.Do(func() {
			cancel()
			wg.Wait()
			close(t.ch)
		})
	}
}

// chunkStats sums what the streams' chunks hold: here, or in a cluster the most any ingester holds of each.
func (ls *logStore) chunkStats(ctx context.Context, streams []*logStream) (chunks, entries, bytes int64) {
	if ls.cluster == nil {
		ids := make([]int64, len(streams))
		for i, st := range streams {
			ids[i] = st.id
		}
		for _, v := range ls.localStats(ids) {
			chunks, entries, bytes = chunks+v[0], entries+v[1], bytes+v[2]
		}
		return
	}
	held := map[string]map[int64]int64{} // source → its id → the stream's
	for _, st := range streams {
		for name, id := range st.holders {
			if held[name] == nil {
				held[name] = map[int64]int64{}
			}
			held[name][id] = st.id
		}
	}
	best := map[int64][3]int64{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, src := range ls.cluster.sources() {
		ids := slices.Collect(maps.Keys(held[src.name()]))
		if len(ids) == 0 {
			continue
		}
		wg.Go(func() {
			got, err := src.stats(ctx, ids)
			if err != nil || len(got) != len(ids) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for i, id := range ids {
				if st := held[src.name()][id]; got[i][1] >= best[st][1] {
					best[st] = got[i]
				}
			}
		})
	}
	wg.Wait()
	for _, v := range best {
		chunks, entries, bytes = chunks+v[0], entries+v[1], bytes+v[2]
	}
	return
}

func (ls *logStore) localStats(ids []int64) [][3]int64 {
	out := make([][3]int64, len(ids))
	for i, id := range ids {
		ls.sql.QueryRow("SELECT count(*), coalesce(sum(lines), 0), coalesce(sum(bytes), 0) FROM chunks WHERE stream = ?", id).Scan(&out[i][0], &out[i][1], &out[i][2])
	}
	return out
}

// delete runs a delete query on every live ingester and returns how many copies of lines went. Ingesters that
// are down keep theirs, and the error names them.
func (c *logCluster) delete(ctx context.Context, in deleteRequest) (int, error) {
	srcs := c.sources()
	counts, errs := make([]int, len(srcs)), make([]error, len(srcs))
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Go(func() {
			if counts[i], errs[i] = src.delete(ctx, in); errs[i] != nil {
				errs[i] = fmt.Errorf("%s: %w", src.name(), errs[i])
			}
		})
	}
	wg.Wait()
	for _, m := range c.s.cluster.list() {
		if m.has("ingest") && m.State != "alive" {
			errs = append(errs, fmt.Errorf("%s is %s and keeps its copies: delete again once it's back", m.Name, m.State))
		}
	}
	c.broadcast([]markWire{{"", in.From, in.To}})
	n := 0
	for _, k := range counts {
		n += k
	}
	return n, errors.Join(errs...)
}

// broadcast tells every live query member's results cache that lines changed.
// shortcut: retention marks only its own ingester's cache, so other queriers may show expired lines from cached
// parts for up to a day; broadcast cacheRetained's marks too if that matters.
func (c *logCluster) broadcast(marks []markWire) {
	for _, m := range c.s.cluster.alive("query") {
		if m.Name == c.s.cluster.name {
			c.s.applyMarks(marks)
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(c.s.ctx, 5*time.Second)
			defer cancel()
			if err := c.post(ctx, m, "", "/api/cluster/mark", marks, nil); err != nil {
				c.complain("telling %s's results cache: %v", m.Name, err)
			}
		}()
	}
}

func (s *Server) applyMarks(marks []markWire) {
	if ls := s.hub.logs.Load(); ls != nil {
		if qc := ls.qcache.Load(); qc != nil {
			for _, m := range marks {
				qc.mark(m.Feed, m.From, m.To)
			}
		}
	}
}

// ---- splitting

// peerAs is who other instances run parts of r's queries for: its user, or * for this instance's own modules,
// after its organization and a slash ("2/ann"; orgs.go), which send passes on as X-Unidash-Org. "" keeps every
// part here, as for agents' tokens, which other instances can't act for.
func (s *Server) peerAs(r *http.Request) string {
	if s.cluster == nil {
		return ""
	}
	org := strconv.Itoa(s.orgOf(r)) + "/"
	if name, u := s.who(r); u != nil {
		return org + name
	}
	if internal, _ := s.bearer(r); internal {
		return org + "*"
	}
	return ""
}

// want is which chunks the reader may skip.
func (in linesRequest) want() chunkWant { return chunkWant{in.Trace, in.Tokens} }

// linesPart runs part k of a split log query: here, or on the next query member in turn.
func (q *runQuery) linesPart(ctx context.Context, k int, le *lqLogExpr, streams []*logStream, from, to int64, limit int) ([]foundLine, queryStats, error) {
	var out partResult
	if q.remotePart(ctx, k, partRequest{Query: le.String(), Lines: true, From: from, To: to, Limit: limit, Forward: q.forward}, &out) {
		return out.Lines, out.Stats, nil
	}
	return q.ls.queryLines(ctx, streams, from, to, limit, !q.forward, le.Pipeline)
}

// evalPart is eval for part k of a split metric query: here, or on the next query member in turn.
func (q *runQuery) evalPart(ctx context.Context, k int, e lqExpr, at []int64) (*queryResult, error) {
	var out partResult
	if q.remotePart(ctx, k, partRequest{Query: e.String(), At: at, History: q.history != nil}, &out) {
		q.add(out.Stats)
		for _, f := range out.Feeds {
			q.feeds[f] = true
		}
		return &queryResult{Kind: "series", Series: out.Series}, nil
	}
	return q.eval(ctx, e, at)
}

// remotePart has the query member whose turn part k is run it, if that's another one, and says whether it did.
// A member that fails leaves the part to this one.
func (q *runQuery) remotePart(ctx context.Context, k int, in partRequest, out *partResult) bool {
	c := q.ls.cluster
	if c == nil || q.peerAs == "" {
		return false
	}
	ms := c.s.cluster.alive("query")
	if len(ms) < 2 || ms[k%len(ms)].Name == c.s.cluster.name {
		return false
	}
	m := ms[k%len(ms)]
	err := c.post(ctx, m, q.peerAs, "/api/cluster/query", in, out)
	if err != nil && ctx.Err() == nil {
		c.complain("a query part on %s: %v; running it here", m.Name, err)
	}
	return err == nil
}

// ---- talking to other instances

// send posts body to member m, signed and as the user as ("" for none), and returns its answer if it's 200 or 204.
func (c *logCluster) send(ctx context.Context, m member, as, path string, body []byte) (*http.Response, error) {
	h := http.Header{}
	if org, name, ok := strings.Cut(as, "/"); ok { // peerAs's; no user name has a slash
		h.Set("X-Unidash-Org", org)
		as = name
	}
	if as != "" {
		h.Set("X-Unidash-As", as)
	}
	req, err := c.s.cluster.request(ctx, "POST", m, path, body, h)
	if err != nil {
		return nil, err
	}
	resp, err := c.s.cluster.client(m.Pin).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		return nil, fmt.Errorf("%s %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return resp, nil
}

// post sends in to member m and reads its answer into out (nil: none), both as gob.
func (c *logCluster) post(ctx context.Context, m member, as, path string, in, out any) error {
	var b bytes.Buffer
	if in != nil {
		if err := gob.NewEncoder(&b).Encode(in); err != nil {
			return err
		}
	}
	resp, err := c.send(ctx, m, as, path, b.Bytes())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return gob.NewDecoder(resp.Body).Decode(out)
}

// localSource is this instance's store; the /api/cluster/ endpoints answer with it too.
type localSource struct {
	ls   *logStore
	self string
}

func (l localSource) name() string { return l.self }

func (l localSource) streams(context.Context) ([]wireStream, error) {
	var out []wireStream
	list := l.ls.localStreams(func(map[string]string) bool { return true })
	l.ls.mu.Lock()
	for _, st := range list {
		out = append(out, wireStream{st.id, st.labels, st.org, st.oldest, st.newest})
	}
	l.ls.mu.Unlock()
	return out, nil
}

func (l localSource) lines(ctx context.Context, in linesRequest, emit func([]wireLine) bool) error {
	var streams []*logStream
	l.ls.mu.Lock()
	for _, id := range in.IDs {
		if st := l.ls.byID[id]; st != nil {
			streams = append(streams, st)
		}
	}
	l.ls.mu.Unlock()
	var batch []wireLine
	stopped := false
	err := l.ls.localLinesOf(ctx, streams, in.From, in.To, in.Backward, in.want(), func(s *logStream, e *logEntry) bool {
		if batch = append(batch, wireLine{s.id, e.ts, e.line, e.fields}); len(batch) < 512 {
			return true
		}
		stopped = !emit(batch)
		batch = nil // a new one: the reader keeps this
		return !stopped
	})
	if err == nil && !stopped && len(batch) > 0 {
		emit(batch)
	}
	return err
}

func (l localSource) tail(ctx context.Context, emit func(tailBatch) bool) error {
	t, stop := l.ls.localTail(func(st *logStream) bool { return isLogStream(st.labels) }) // tails are LogQL's: no spans or profiles
	defer stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	known := map[int64]bool{}
	var b tailBatch
	sent := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case tl, ok := <-t.ch:
			if !ok {
				return nil
			}
			if !known[tl.s.id] {
				known[tl.s.id] = true
				if b.Streams == nil {
					b.Streams, b.Orgs = map[int64]map[string]string{}, map[int64]int{}
				}
				b.Streams[tl.s.id], b.Orgs[tl.s.id] = tl.s.labels, tl.s.org
			}
			if b.Lines = append(b.Lines, wireLine{tl.s.id, tl.e.ts, tl.e.line, tl.e.fields}); len(b.Lines) < 256 {
				continue
			}
		case <-tick.C:
			if len(b.Lines) == 0 && time.Since(sent) < 5*time.Second { // else one empty, to show it's still there
				continue
			}
		}
		if !emit(b) {
			return nil
		}
		b, sent = tailBatch{}, time.Now()
	}
}

func (l localSource) stats(_ context.Context, ids []int64) ([][3]int64, error) {
	return l.ls.localStats(ids), nil
}

func (l localSource) delete(ctx context.Context, in deleteRequest) (int, error) {
	le, drop, err := deleteQuery(in.Query)
	if err != nil {
		return 0, err
	}
	streams := slices.DeleteFunc(l.ls.localStreams(selectorMatch(le.Matchers)), func(st *logStream) bool { return !sameOrg(in.Org, orgID(st.org)) })
	n, err := l.ls.deleteLines(ctx, streams, in.From, in.To, drop)
	l.ls.cacheDeleted(in.From, in.To)
	return n, err
}

// peerSource is another ingester.
type peerSource struct {
	c *logCluster
	m member
}

func (p peerSource) name() string { return p.m.Name }

func (p peerSource) streams(ctx context.Context) ([]wireStream, error) {
	var out []wireStream
	return out, p.c.post(ctx, p.m, "", "/api/cluster/streams", nil, &out)
}

func (p peerSource) lines(ctx context.Context, in linesRequest, emit func([]wireLine) bool) error {
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(in); err != nil {
		return err
	}
	resp, err := p.c.send(ctx, p.m, "", "/api/cluster/lines", b.Bytes())
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := gob.NewDecoder(resp.Body)
	for {
		var batch lineBatch
		if err := dec.Decode(&batch); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if batch.Err != "" {
			return errors.New(batch.Err)
		}
		if !emit(batch.Lines) {
			return nil
		}
	}
}

func (p peerSource) tail(ctx context.Context, emit func(tailBatch) bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := p.c.send(ctx, p.m, "", "/api/cluster/tail", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	quiet := time.AfterFunc(20*time.Second, cancel) // it sends something every 5 seconds while it's there
	defer quiet.Stop()
	dec := gob.NewDecoder(resp.Body)
	for {
		var b tailBatch
		if err := dec.Decode(&b); err != nil {
			return err
		}
		quiet.Reset(20 * time.Second)
		if !emit(b) {
			return nil
		}
	}
}

func (p peerSource) stats(ctx context.Context, ids []int64) ([][3]int64, error) {
	var out [][3]int64
	return out, p.c.post(ctx, p.m, "", "/api/cluster/stats", ids, &out)
}

func (p peerSource) delete(ctx context.Context, in deleteRequest) (int, error) {
	var n int
	return n, p.c.post(ctx, p.m, "", "/api/cluster/delete", in, &n)
}

// ---- API: the other instances' side

func (s *Server) clusterLogRoutes(mux *http.ServeMux) {
	for path, h := range map[string]func(http.ResponseWriter, *http.Request, *logStore){
		"push": s.postClusterPush, "streams": s.postClusterStreams, "lines": s.postClusterLines, "tail": s.postClusterTail,
		"stats": s.postClusterStats, "delete": s.postClusterDelete, "mark": s.postClusterMark, "query": s.postClusterQuery,
		"held": s.postClusterHeld, // cluster_logs_shared.go
	} {
		mux.HandleFunc("POST /api/cluster/"+path, func(w http.ResponseWriter, r *http.Request) {
			if s.peerAuth(r) == "" {
				http.Error(w, "not signed", http.StatusUnauthorized)
				return
			}
			ls := s.hub.logs.Load()
			if ls == nil || ls.cluster == nil {
				http.Error(w, "the log store isn't open", http.StatusServiceUnavailable)
				return
			}
			h(w, r, ls)
		})
	}
}

// readGob reads a request's gob body into v, else answers 400.
func readGob(w http.ResponseWriter, r io.Reader, v any) bool {
	if err := gob.NewDecoder(r).Decode(v); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeGob(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/x-gob")
	gob.NewEncoder(w).Encode(v)
}

func (s *Server) postClusterPush(w http.ResponseWriter, r *http.Request, ls *logStore) {
	if me := s.cluster.self(); !me.has("ingest") {
		http.Error(w, "this instance doesn't keep log streams", http.StatusServiceUnavailable)
		return
	}
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var batch []pushGroup
	if !readGob(w, io.LimitReader(zr, 4*maxPeerBody), &batch) {
		return
	}
	if err := ls.cluster.storeHere(batch); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) postClusterStreams(w http.ResponseWriter, r *http.Request, ls *logStore) {
	out, _ := localSource{ls, s.cluster.name}.streams(r.Context())
	writeGob(w, out)
}

func (s *Server) postClusterLines(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var in linesRequest
	if !readGob(w, r.Body, &in) {
		return
	}
	w.Header().Set("Content-Type", "application/x-gob")
	enc, rc := gob.NewEncoder(w), http.NewResponseController(w)
	err := localSource{ls, s.cluster.name}.lines(r.Context(), in, func(b []wireLine) bool {
		return enc.Encode(lineBatch{Lines: b}) == nil && rc.Flush() == nil
	})
	if err != nil {
		enc.Encode(lineBatch{Err: err.Error()})
	}
}

func (s *Server) postClusterTail(w http.ResponseWriter, r *http.Request, ls *logStore) {
	w.Header().Set("Content-Type", "application/x-gob")
	enc, rc := gob.NewEncoder(w), http.NewResponseController(w)
	if rc.Flush() != nil {
		return
	}
	localSource{ls, s.cluster.name}.tail(r.Context(), func(b tailBatch) bool {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return enc.Encode(b) == nil && rc.Flush() == nil
	})
}

func (s *Server) postClusterStats(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var ids []int64
	if readGob(w, r.Body, &ids) {
		writeGob(w, ls.localStats(ids))
	}
}

func (s *Server) postClusterDelete(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var in deleteRequest
	if !readGob(w, r.Body, &in) {
		return
	}
	n, err := localSource{ls, s.cluster.name}.delete(r.Context(), in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeGob(w, n)
}

func (s *Server) postClusterMark(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var marks []markWire
	if readGob(w, r.Body, &marks) {
		s.applyMarks(marks)
		w.WriteHeader(http.StatusNoContent)
	}
}

// postClusterQuery runs a part of another querier's query, for the user it acts as (X-Unidash-As), whose
// permissions apply as if they'd asked here.
func (s *Server) postClusterQuery(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var in partRequest
	if !readGob(w, r.Body, &in) {
		return
	}
	expr, err := parseLogQL(in.Query)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rq := &runQuery{ls: ls, see: s.visibleStreams(r), from: in.From, to: in.To, limit: in.Limit, forward: in.Forward}
	if in.History {
		rq.history = s.historyLines(r)
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	var out partResult
	if le, ok := expr.(*lqLogExpr); in.Lines && ok {
		out.Lines, out.Stats, err = ls.queryLines(ctx, rq.streams(le.Matchers), in.From, in.To, in.Limit, !in.Forward, le.Pipeline)
	} else if in.Lines {
		err = errors.New("a log query's part needs a log query")
	} else {
		var res *queryResult
		if res, err = rq.eval(ctx, expr, in.At); err == nil {
			out.Series, out.Stats = res.Series, rq.stats
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	out.Feeds = slices.Sorted(maps.Keys(rq.feeds))
	writeGob(w, out)
}
