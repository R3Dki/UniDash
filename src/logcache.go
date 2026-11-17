package unidash

// Query splitting and the results cache (plan item 70).
//
// A metric query longer than the profile's split (Rules.QuerySplit) runs as one part per interval,
// up to QueryParallel parts at once, joined series by series. A log query runs whole (splitLines).
//
// A metric part that covers its interval whole, and ended before the head (the last few minutes,
// where lines still arrive), is kept in the results cache: in memory (an LRU of QueryCache bytes),
// or in Redis or memcached (QueryCacheURL). One the query's start or end cuts is counted whole, to
// be kept. The newest part's counts are kept apart (logrecent.go). Its key is the query, the interval, the step and whose
// permissions it ran with (seeKey), so nobody gets a result built from streams they can't see.
//
// Lines can still arrive late, be deleted or expire. Each such change leaves a mark: a feed (""
// for all), a time range and when. An entry made before a mark that overlaps its data and feeds
// is stale.

import (
	"bufio"
	"bytes"
	"cmp"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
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
	cacheHead     = 10 * time.Minute // parts ending later than this ago aren't cached: lines still come in there
	cacheTTL      = 24 * time.Hour
	maxQueryParts = 256 // a longer query gets longer parts
)

// ---- splitting

// walkExpr calls f on e and every expression inside it.
func walkExpr(e lqExpr, f func(lqExpr)) {
	f(e)
	switch x := e.(type) {
	case *lqVectorAgg:
		walkExpr(x.Inner, f)
	case *lqBinOp:
		walkExpr(x.L, f)
		walkExpr(x.R, f)
	case *lqLabelReplace:
		walkExpr(x.Inner, f)
	}
}

// splittable says whether e's result over a time range is its results over the parts of the range
// joined: true unless it reads no lines, or uses sort (by the last value of all) or and, or and
// unless (on whole series, not step by step).
func splittable(e lqExpr) bool {
	reads, ok := false, true
	walkExpr(e, func(x lqExpr) {
		switch x := x.(type) {
		case *lqRangeAgg:
			reads = true
		case *lqVectorAgg:
			ok = ok && x.Op != "sort" && x.Op != "sort_desc"
		case *lqBinOp:
			op := strings.ToLower(x.Op)
			ok = ok && op != "and" && op != "or" && op != "unless"
		}
	})
	return reads && ok
}

// lookback is how far before a step a metric expression reads lines.
func lookback(e lqExpr) int64 {
	var n int64
	walkExpr(e, func(x lqExpr) {
		if r, ok := x.(*lqRangeAgg); ok {
			n = max(n, int64(r.Range+r.Offset))
		}
	})
	return n
}

// splitFor is the length of e's parts over [from, to): the profile's split, doubled until a part
// is at least e's lookback (so parts don't each read far more than their own interval) and there
// are at most maxQueryParts. 0 means don't split.
func (q *runQuery) splitFor(e lqExpr, from, to int64) int64 {
	split := q.ls.rules.Load().QuerySplit * 1e9
	if split <= 0 {
		return 0
	}
	for split < lookback(e) || (to-from)/split > maxQueryParts {
		split *= 2
	}
	if to-from <= split {
		return 0
	}
	return split
}

func (q *runQuery) parallel() int { return max(1, q.ls.rules.Load().QueryParallel) }

// each runs part(k) for every k < n, up to parallel() at once, each with its own copy of q, whose
// stats and feeds are added to q's after. The first error stops the rest.
func (q *runQuery) each(ctx context.Context, n int, part func(ctx context.Context, sub *runQuery, k int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	subs := make([]runQuery, n)
	sem := make(chan struct{}, q.parallel())
	if q.feeds == nil {
		q.feeds = map[string]bool{}
	}
	var wg sync.WaitGroup
	for k := range n {
		subs[k] = *q
		subs[k].stats, subs[k].feeds = queryStats{}, map[string]bool{}
		sem <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			if err := part(ctx, &subs[k], k); err != nil {
				cancel(err)
			}
		}()
	}
	wg.Wait()
	for k := range subs {
		q.add(subs[k].stats)
		q.stats.Cached += subs[k].stats.Cached
		for f := range subs[k].feeds {
			q.feeds[f] = true
		}
	}
	return context.Cause(ctx)
}

// splitLines runs a log query in parts, newest first unless forward, a batch of parallel() at a
// time, until it has its limit. It runs whole now: queryLines reads the chunks that may hold its
// lines, each once, several at once, and stops as soon as no other could; in a cluster each
// instance does so with its own (cluster_reduce.go).
func (q *runQuery) splitLines(ctx context.Context, le *lqLogExpr) ([]foundLine, error) {
	limit := min(max(q.limit, 1), maxQueryLines)
	if !q.ls.refReads {
		lines, st, err := q.ls.queryLines(ctx, q.streams(le.Matchers), q.from, q.to, limit, !q.forward, le.Pipeline)
		q.add(st)
		return lines, err
	}
	var parts [][2]int64
	split := q.splitFor(le, q.from, q.to)
	for t := q.from; t < q.to; {
		end := q.to
		if split > 0 {
			end = min((t/split+1)*split, q.to)
		}
		parts = append(parts, [2]int64{t, end})
		t = end
	}
	if !q.forward {
		slices.Reverse(parts)
	}
	streams := q.streams(le.Matchers)
	var out []foundLine
	for len(parts) > 0 && len(out) < limit {
		batch := parts[:min(q.parallel(), len(parts))]
		parts = parts[len(batch):]
		got := make([][]foundLine, len(batch))
		err := q.each(ctx, len(batch), func(ctx context.Context, sub *runQuery, k int) error {
			lines, st, err := q.linesPart(ctx, k, le, streams, batch[k][0], batch[k][1], limit) // cluster_logs.go
			got[k] = lines
			sub.add(st)
			return err
		})
		if err != nil {
			return nil, err
		}
		for _, g := range got {
			out = append(out, g...)
		}
	}
	return out[:min(len(out), limit)], nil
}

// evalSplit evaluates a metric expression in parts, taking whole past ones from the results cache.
// The series come sorted by their labels, unless e sorts them itself. In this store alone, each
// run of parts in a row not in the cache reads its lines once (rangeMemo).
func (q *runQuery) evalSplit(ctx context.Context, e lqExpr, at []int64) (*queryResult, error) {
	var split int64
	if len(at) > 1 && splittable(e) {
		split = q.splitFor(e, at[0], at[len(at)-1])
	}
	c := q.ls.cache() // made before anything is read, for its marks: the newest parts' counts (logrecent.go) use it too
	if q.who == "" {
		c = nil
	}
	if split == 0 {
		res, err := q.eval(ctx, e, at)
		if err == nil && splittable(e) {
			sortSeries(res.Series)
		}
		return res, err
	}
	var parts [][]int64
	for i := 0; i < len(at); {
		j, _ := slices.BinarySearch(at, (at[i]/split+1)*split)
		parts = append(parts, at[i:j])
		i = j
	}
	text, back := e.String(), lookback(e)
	head := time.Now().Add(-cacheHead).UnixNano()
	recent := c != nil && q.ls.rules.Load().QueryRecent > 0
	results := make([][]metricSeries, len(parts))
	keys, cached, memos := make([]string, len(parts)), make([]bool, len(parts)), make([]*rangeMemo, len(parts))
	cut := make([][]int64, len(parts)) // the steps asked of a part counted whole
	for k, p := range parts {
		start := p[0] / split * split
		if c != nil && start+split <= head {
			// whole: every step of this phase in the interval, so the key fixes the steps. A part the query's start or
			// end cuts is counted, and kept, whole: its points are the whole part's at its steps.
			w0 := start + mod64(p[0]-start, q.step)
			if n := (start+split-1-w0)/q.step + 1; p[0] != w0 || int64(len(p)) != n {
				cut[k] = p
				p = make([]int64, n)
				for i := range p {
					p[i] = w0 + int64(i)*q.step
				}
				parts[k] = p
			}
			keys[k] = fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d", q.who, text, p[0], q.step, len(p))
			if results[k], cached[k] = c.get(keys[k]); cached[k] {
				q.stats.Cached++
				continue
			}
		}
		if q.ls.cluster == nil && !q.ls.refReads {
			// the parts still in the head read apart from older ones not cached, whose counts aren't kept (logrecent.go)
			if k == 0 || memos[k-1] == nil || recent && start+split > head && parts[k-1][0]/split*split+split <= head {
				memos[k] = &rangeMemo{}
			} else {
				memos[k] = memos[k-1]
			}
			memos[k].at = append(memos[k].at, p...)
		}
	}
	began := time.Now().UnixNano() // before any part reads: a part may use lines another read
	err := q.each(ctx, len(parts), func(ctx context.Context, sub *runQuery, k int) error {
		if cached[k] {
			return nil
		}
		p, key := parts[k], keys[k]
		sub.memo = memos[k]
		r, err := sub.evalPart(ctx, k, e, p) // cluster_logs.go: on another query member, in turn
		if err != nil {
			return err
		}
		results[k] = r.Series
		if key != "" {
			feeds := make([]string, 0, len(sub.feeds))
			for f := range sub.feeds {
				feeds = append(feeds, f)
			}
			slices.Sort(feeds)
			c.set(key, &cacheEntry{At: began, Lo: p[0] - back, Hi: p[len(p)-1], Feeds: feeds, Series: r.Series})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	var out []metricSeries
	for k, part := range results {
		if p := cut[k]; p != nil {
			part = seriesIn(part, p[0], p[len(p)-1])
		}
		for _, s := range part {
			key := labelKey(s.Labels)
			i, ok := index[key]
			if !ok {
				i = len(out)
				index[key] = i
				out = append(out, metricSeries{Labels: s.Labels})
			}
			out[i].Points = append(out[i].Points, s.Points...)
		}
	}
	if len(out) > maxQuerySeries {
		return nil, fmt.Errorf("the query gives %d series, over %d: group them with sum by (…)", len(out), maxQuerySeries)
	}
	sortSeries(out)
	return &queryResult{Kind: "series", Series: out}, nil
}

// A rangeMemo is the range functions' results over a run of a split query's parts in a row, each
// made by the first part that needs it, for the run's steps: the run's lines are read once, not
// once a part (twice where a part's window reaches back into the part before).
type rangeMemo struct {
	at  []int64 // the run's steps
	mu  sync.Mutex
	got map[string]*memoed // range function and the labels kept → its result
}

type memoed struct {
	once   sync.Once
	series []metricSeries
	st     queryStats
	err    error
}

// get returns the result for key, made with run unless it's made already; ran says whether this
// call made it.
func (m *rangeMemo) get(key string, run func() ([]metricSeries, queryStats, error)) (series []metricSeries, st queryStats, ran bool, err error) {
	m.mu.Lock()
	if m.got == nil {
		m.got = map[string]*memoed{}
	}
	r := m.got[key]
	if r == nil {
		r = &memoed{}
		m.got[key] = r
	}
	m.mu.Unlock()
	r.once.Do(func() {
		ran = true
		r.series, r.st, r.err = run()
	})
	return r.series, r.st, ran, r.err
}

// seriesIn is the series' points at steps from lo to hi, without the series that have none there.
func seriesIn(series []metricSeries, lo, hi int64) []metricSeries {
	var out []metricSeries
	for _, s := range series {
		at := func(p metricPoint, t int64) int { return cmp.Compare(p.T, t) }
		i, _ := slices.BinarySearchFunc(s.Points, lo, at)
		j, _ := slices.BinarySearchFunc(s.Points, hi+1, at)
		if i < j {
			out = append(out, metricSeries{Labels: s.Labels, Points: s.Points[i:j:j]})
		}
	}
	return out
}

// sortSeries orders series by their labels, so a split result and a whole one read the same.
func sortSeries(ss []metricSeries) {
	type keyed struct {
		key string
		s   metricSeries
	}
	ks := make([]keyed, len(ss))
	for i, s := range ss {
		ks[i] = keyed{labelKey(s.Labels), s}
	}
	slices.SortStableFunc(ks, func(a, b keyed) int { return cmp.Compare(a.key, b.key) })
	for i := range ks {
		ss[i] = ks[i].s
	}
}

// ---- who sees what

// seeKey names what r may read, by the same rule as Server.allowed (r nil: the server itself, which
// reads everything). Queries with the same key see the same streams, so they may share cached
// results. If allowed ever depends on more than this, add it here.
func (s *Server) seeKey(r *http.Request) string {
	if r == nil {
		return "all"
	}
	internal, agent := s.bearer(r)
	_, u := s.who(r)
	org := "org " + strconv.Itoa(s.orgOf(r)) + " " // its organization's streams only (orgs.go)
	if internal || u != nil && u.Admin {
		return org + "all"
	}
	key := org + "user:"
	if u != nil {
		m := slices.Clone(u.Modules)
		slices.Sort(m)
		key += strings.Join(slices.Compact(m), ",")
	}
	if agent != "" && s.rule().AgentRead {
		key += "|agents"
	}
	return key
}

// ---- the cache

// cacheStore keeps values by key, forgetting some when it likes.
type cacheStore interface {
	get(key string) ([]byte, bool)
	set(key string, val []byte)
	close()
}

// A cacheEntry is one part's series, with what it was made from.
type cacheEntry struct {
	At, Lo, Hi int64    // when it was made, and the times of the lines it read (unix ns)
	Feeds      []string // the log feeds it read, sorted
	Series     []metricSeries
}

// A cacheMark says lines changed: of feed ("" = any) between from and to, at at. gone: they were deleted, not added.
type cacheMark struct {
	feed         string
	from, to, at int64
	gone         bool
}

type queryCache struct {
	store     cacheStore
	url       string
	size      int64
	epoch     int64 // so entries from another start of the server (and its marks) never match
	mu        sync.Mutex
	marks     map[string]map[[3]int64]*cacheMark // feed → hours of from and to, and 1 for deletes → the marks there, merged
	lastPrune time.Time
	recent    recentCache // the newest parts' counts (logrecent.go)
}

// cacheSchemes are the cache URLs' schemes: the server they name and whether it's over TLS.
var cacheSchemes = map[string]struct {
	kind string
	tls  bool
}{"redis": {"redis", false}, "rediss": {"redis", true}, "memcached": {"memcached", false}, "memcacheds": {"memcached", true}}

// cacheAddr reads a cache URL: redis://[[user]:password@]host[:port][/db] or memcached://[user:password@]host[:port],
// with rediss:// and memcacheds:// for TLS and ?ca=/path/to/ca.pem for a server certificate from a private CA.
func cacheAddr(raw string) (u *url.URL, addr string, err error) {
	u, err = url.Parse(raw)
	if err != nil || u.Host == "" || cacheSchemes[u.Scheme].kind == "" {
		return nil, "", errors.New("the cache address is redis://host:6379 or memcached://host:11211 (rediss:// and memcacheds:// with TLS)")
	}
	sc := cacheSchemes[u.Scheme]
	if db := strings.TrimPrefix(u.Path, "/"); db != "" {
		if _, err := strconv.ParseUint(db, 10, 16); err != nil || sc.kind != "redis" {
			return nil, "", errors.New("the cache's database is a number after the address, and only Redis has them")
		}
	}
	if p, ok := u.User.Password(); sc.kind == "memcached" && u.User != nil && (!ok || p == "" || u.User.Username() == "" || strings.ContainsAny(u.User.Username()+p, " \r\n")) {
		return nil, "", errors.New("memcached logs in with both a user and a password, without spaces")
	}
	for k := range u.Query() {
		if k != "ca" || !sc.tls {
			return nil, "", errors.New("the cache address takes ?ca=/path/to/ca.pem, with rediss:// or memcacheds://, and nothing else after ?")
		}
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"redis": "6379", "memcached": "11211"}[sc.kind]
	}
	return u, net.JoinHostPort(u.Hostname(), port), nil
}

// cache returns the results cache the rules ask for, nil for none, making it anew when they change.
func (ls *logStore) cache() *queryCache {
	r := ls.rules.Load()
	c := ls.qcache.Load()
	if c != nil && c.url == r.QueryCacheURL && c.size == r.QueryCache || c == nil && r.QueryCacheURL == "" && r.QueryCache <= 0 {
		return c
	}
	nc := &queryCache{url: r.QueryCacheURL, size: r.QueryCache, epoch: time.Now().UnixNano(), marks: map[string]map[[3]int64]*cacheMark{}}
	if u, addr, err := cacheAddr(r.QueryCacheURL); err == nil {
		sc := cacheSchemes[u.Scheme]
		rc := &remoteCache{addr: addr, redis: sc.kind == "redis"}
		if sc.tls {
			rc.tls = &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
			if ca := u.Query().Get("ca"); ca != "" {
				pem, err := os.ReadFile(ca)
				rc.tls.RootCAs = x509.NewCertPool()
				if err != nil || !rc.tls.RootCAs.AppendCertsFromPEM(pem) {
					log.Printf("results cache: can't read the CA certificates in %s: %v", ca, err) // then nothing verifies, so it stays a miss
				}
			}
		}
		if p, ok := u.User.Password(); ok && !rc.redis {
			rc.mcAuth = u.User.Username() + " " + p
		} else if ok {
			auth := []string{"AUTH", p}
			if name := u.User.Username(); name != "" {
				auth = []string{"AUTH", name, p}
			}
			rc.login = append(rc.login, auth)
		}
		if db := strings.TrimPrefix(u.Path, "/"); db != "" {
			rc.login = append(rc.login, []string{"SELECT", db})
		}
		nc.store = rc
	} else if r.QueryCache > 0 {
		nc.store = &lruCache{max: r.QueryCache, ll: list.New(), items: map[string]*list.Element{}}
	} else {
		nc = nil
	}
	if !ls.qcache.CompareAndSwap(c, nc) {
		if nc != nil {
			nc.store.close()
		}
		return ls.qcache.Load()
	}
	if c != nil {
		c.store.close()
	}
	return nc
}

// name is the store's key for a part: hashed, as memcached keys are short and plain.
func (c *queryCache) name(key string) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(c.epoch, 10) + "\x00" + key))
	return "unidash:" + hex.EncodeToString(sum[:])
}

func (c *queryCache) get(key string) ([]metricSeries, bool) {
	b, ok := c.store.get(c.name(key))
	if !ok {
		return nil, false
	}
	var e cacheEntry
	if gob.NewDecoder(bytes.NewReader(b)).Decode(&e) != nil || time.Now().UnixNano()-e.At > int64(cacheTTL) {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, feed := range append([]string{""}, e.Feeds...) {
		for _, m := range c.marks[feed] {
			if m.at >= e.At && m.from <= e.Hi && m.to >= e.Lo {
				return nil, false
			}
		}
	}
	return e.Series, true
}

func (c *queryCache) set(key string, e *cacheEntry) {
	var b bytes.Buffer
	if gob.NewEncoder(&b).Encode(e) == nil { // gob, not JSON: values may be NaN or infinite
		c.store.set(c.name(key), b.Bytes())
	}
}

// mark notes that lines of feed ("" = any) between from and to changed. Marks in the same hours
// merge, so there are only a few per feed; they go once older than any entry can be.
func (c *queryCache) mark(feed string, from, to int64) { c.note(feed, from, to, false) }

// markGone is mark for lines deleted, which the newest parts' counts (logrecent.go) must hear of too.
func (c *queryCache) markGone(feed string, from, to int64) { c.note(feed, from, to, true) }

func (c *queryCache) note(feed string, from, to int64, gone bool) {
	now := time.Now()
	hour := func(t int64) int64 { return t / int64(time.Hour) }
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.lastPrune) > time.Minute {
		c.lastPrune = now
		for f, ms := range c.marks {
			for k, m := range ms {
				if now.UnixNano()-m.at > int64(cacheTTL) {
					delete(ms, k)
				}
			}
			if len(ms) == 0 {
				delete(c.marks, f)
			}
		}
	}
	if c.marks[feed] == nil {
		c.marks[feed] = map[[3]int64]*cacheMark{}
	}
	k := [3]int64{hour(from), hour(to), 0}
	if gone {
		k[2] = 1
	}
	if m := c.marks[feed][k]; m != nil {
		m.from, m.to, m.at = min(m.from, from), max(m.to, to), now.UnixNano()
	} else {
		c.marks[feed][k] = &cacheMark{feed, from, to, now.UnixNano(), gone}
	}
}

// goneSince says whether lines of the feeds ("" too) from from on were deleted at since or later.
func (c *queryCache) goneSince(feeds map[string]bool, from, since int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for feed, ms := range c.marks {
		if feed != "" && !feeds[feed] {
			continue
		}
		for _, m := range ms {
			if m.gone && m.at >= since && m.to >= from {
				return true
			}
		}
	}
	return false
}

// cacheWrote marks lines dated before the head: they can change results already cached. The
// store calls it after adding them.
func (ls *logStore) cacheWrote(feed string, lines []parsedLine) {
	c := ls.qcache.Load()
	if c == nil {
		return
	}
	oldest := int64(math.MaxInt64)
	for _, l := range lines {
		oldest = min(oldest, l.ts)
	}
	if oldest < time.Now().Add(-cacheHead).UnixNano() {
		c.mark(feed, oldest, math.MaxInt64)
	}
}

// cacheDeleted marks lines deleted between from and to.
func (ls *logStore) cacheDeleted(from, to int64) {
	if c := ls.qcache.Load(); c != nil {
		c.markGone("", from, to)
	}
}

// cacheRetained marks what retention (at now, unix seconds) may have deleted: each feed's lines
// older than it keeps them, and, under a size limit, everything before the oldest chunk left,
// since that limit takes the oldest first.
func (ls *logStore) cacheRetained(now int64, keep func(feed, module string) int64) {
	c := ls.qcache.Load()
	if c == nil {
		return
	}
	for feed, module := range ls.feeds() {
		if k := keep(feed, module); k > 0 {
			c.markGone(feed, math.MinInt64, (now-k)*1e9)
		}
	}
	if ls.rules.Load().MaxLogStore > 0 {
		var oldest sql.NullInt64
		if err := ls.sql.QueryRow("SELECT min(t1) FROM chunks").Scan(&oldest); err != nil {
			c.markGone("", math.MinInt64, math.MaxInt64)
		} else if oldest.Valid {
			c.markGone("", math.MinInt64, oldest.Int64)
		}
	}
}

// ---- in memory

// lruCache keeps up to max bytes, forgetting the least recently used first.
type lruCache struct {
	mu        sync.Mutex
	max, used int64
	ll        *list.List // of *lruItem, most recently used first
	items     map[string]*list.Element
}

type lruItem struct {
	key string
	val []byte
}

func (c *lruCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(*lruItem).val, true
}

func (c *lruCache) set(key string, val []byte) {
	n := int64(len(key) + len(val))
	if n > c.max/4 { // one big result mustn't push out everything else
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.drop(el)
	}
	c.items[key] = c.ll.PushFront(&lruItem{key, slices.Clone(val)})
	c.used += n
	for c.used > c.max {
		c.drop(c.ll.Back())
	}
}

func (c *lruCache) drop(el *list.Element) {
	it := c.ll.Remove(el).(*lruItem)
	delete(c.items, it.key)
	c.used -= int64(len(it.key) + len(it.val))
}

func (c *lruCache) close() {}

// ---- Redis and memcached

// remoteCache talks to Redis (RESP) or memcached (its text protocol). Any failure is a miss, and
// after one it waits a while before trying again, so queries never wait on a cache that's down.
// shortcut: one connection, so parallel parts take turns; a pool if that ever shows in query times.
type remoteCache struct {
	addr   string
	redis  bool
	login  [][]string // Redis commands for a new connection: AUTH, SELECT
	mcAuth string     // memcached's login, "user password", sent as its text protocol wants (memcached -Y)
	tls    *tls.Config
	mu     sync.Mutex
	conn   net.Conn
	rw     *bufio.ReadWriter
	failed time.Time
}

var errCacheDown = errors.New("the cache is unreachable")

// do runs one exchange. One that fails on a connection kept from before gets a second try on a
// new one, as the server may have restarted or closed it while idle; not after a timeout, though,
// which says the server is slow and would make the query wait twice.
func (c *remoteCache) do(f func(rw *bufio.ReadWriter) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil && time.Since(c.failed) < 30*time.Second {
		return errCacheDown
	}
	reused := c.conn != nil
	err := c.exchange(f)
	if err != nil && reused && !errors.Is(err, os.ErrDeadlineExceeded) {
		c.conn.Close()
		c.conn = nil
		err = c.exchange(f)
	}
	if err != nil {
		return c.fail(err)
	}
	return nil
}

// exchange runs f on the connection, opening it first if needed.
func (c *remoteCache) exchange(f func(rw *bufio.ReadWriter) error) error {
	if c.conn == nil {
		d := &net.Dialer{Timeout: 2 * time.Second}
		var conn net.Conn
		var err error
		if c.tls != nil {
			conn, err = tls.DialWithDialer(d, "tcp", c.addr, c.tls)
		} else {
			conn, err = d.Dial("tcp", c.addr)
		}
		if err != nil {
			return err
		}
		c.conn, c.rw = conn, bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		if c.mcAuth != "" {
			fmt.Fprintf(c.rw, "set auth 0 0 %d\r\n%s\r\n", len(c.mcAuth), c.mcAuth)
			if err := c.rw.Flush(); err != nil {
				return err
			}
			if line, err := cacheLine(c.rw.Reader); err != nil || line != "STORED" {
				return cmp.Or(err, fmt.Errorf("memcached login: %s", line))
			}
		}
		for _, cmd := range c.login {
			respCommand(c.rw.Writer, cmd...)
			if err := c.rw.Flush(); err != nil {
				return err
			}
			if _, err := respReply(c.rw.Reader); err != nil {
				return err
			}
		}
	}
	c.conn.SetDeadline(time.Now().Add(2 * time.Second))
	return f(c.rw)
}

func (c *remoteCache) fail(err error) error {
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	if time.Since(c.failed) > 10*time.Minute { // say so once in a while, not on every query
		log.Printf("results cache %s: %v", c.addr, err)
	}
	c.failed = time.Now()
	return err
}

func (c *remoteCache) get(key string) (val []byte, ok bool) {
	err := c.do(func(rw *bufio.ReadWriter) error {
		if c.redis {
			respCommand(rw.Writer, "GET", key)
			if err := rw.Flush(); err != nil {
				return err
			}
			b, err := respReply(rw.Reader)
			val, ok = b, b != nil
			return err
		}
		fmt.Fprintf(rw, "get %s\r\n", key)
		if err := rw.Flush(); err != nil {
			return err
		}
		line, err := cacheLine(rw.Reader)
		if err != nil || line == "END" {
			return err
		}
		var n int
		if f := strings.Fields(line); len(f) != 4 || f[0] != "VALUE" {
			return fmt.Errorf("memcached: %s", line)
		} else if n, err = strconv.Atoi(f[3]); err != nil || n > 64<<20 {
			return fmt.Errorf("memcached: %s", line)
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(rw, b); err != nil {
			return err
		}
		if end, err := cacheLine(rw.Reader); err != nil || end != "END" {
			return cmp.Or(err, fmt.Errorf("memcached: %s", end))
		}
		val, ok = b[:n], true
		return nil
	})
	return val, ok && err == nil
}

func (c *remoteCache) set(key string, val []byte) {
	ttl := strconv.Itoa(int(cacheTTL.Seconds()))
	c.do(func(rw *bufio.ReadWriter) error {
		if c.redis {
			respCommand(rw.Writer, "SET", key, string(val), "EX", ttl)
			if err := rw.Flush(); err != nil {
				return err
			}
			_, err := respReply(rw.Reader)
			if errors.As(err, new(respError)) { // out of memory or a read-only replica: not kept, as memcached's SERVER_ERROR
				return nil
			}
			return err
		}
		fmt.Fprintf(rw, "set %s 0 %s %d\r\n", key, ttl, len(val))
		rw.Write(val)
		rw.WriteString("\r\n")
		if err := rw.Flush(); err != nil {
			return err
		}
		line, err := cacheLine(rw.Reader)
		if err == nil && line != "STORED" && !strings.HasPrefix(line, "SERVER_ERROR") { // too big for it: fine
			err = fmt.Errorf("memcached: %s", line)
		}
		return err
	})
}

func (c *remoteCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
}

func cacheLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

// respCommand writes a Redis command as an array of bulk strings.
func respCommand(w *bufio.Writer, args ...string) {
	fmt.Fprintf(w, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(w, "$%d\r\n%s\r\n", len(a), a)
	}
}

// respError is an error reply: the server answered, and the connection goes on.
type respError string

func (e respError) Error() string { return "redis: " + string(e) }

// respReply reads one Redis reply: a simple or bulk string, nil for a nil reply, or an error.
func respReply(r *bufio.Reader) ([]byte, error) {
	line, err := cacheLine(r)
	if err != nil || line == "" {
		return nil, cmp.Or(err, errors.New("redis: empty reply"))
	}
	switch line[0] {
	case '+', ':':
		return []byte(line[1:]), nil
	case '-':
		return nil, respError(line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil || n > 64<<20 {
			return nil, fmt.Errorf("redis: %s", line)
		}
		if n < 0 {
			return nil, nil
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		return b[:n], nil
	}
	return nil, fmt.Errorf("redis: unexpected reply %q", line)
}
