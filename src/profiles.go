package unidash

// profiles.go: profiles in the log store (docs/plans/traces.md, Profiles in the store; docs/profiles.md). An entry of
// a __kind="profile" stream is one sample type's pprof, uncompressed (appendProfiles, spanstore.go, stores them).
// Here: merging those older than Raw profiles into one per stream and minute, and reading them back for queries.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"strings"
)

const profileMinute = int64(60e9)

// compactProfiles merges the profiles older than their feed's Raw profiles time into one per stream and minute: in
// this store's chunks, alone or in a cluster with local storage (each ingester its own copies); with shared storage,
// the bucket's chunks, on the holder of the compact lease. A Raw profiles of 0 keeps them as they came.
func (s *Server) compactProfiles(ls *logStore, now int64) {
	keep := s.logsKeepIn()
	raw := func(org int, feed, module string) int64 { return keep(org, feed, module, "rawprofile") }
	var err error
	if c := ls.cluster; c != nil && c.shared() {
		if s.holds("compact") {
			err = c.compactSharedProfiles(ls, now, raw)
		}
	} else {
		err = compactLocalProfiles(s.ctx, ls, now, raw)
	}
	if err != nil {
		log.Printf("profiles: %v", err)
	}
}

// profileCutoff is when, at now (unix seconds), profiles kept raw for raw seconds start: on a minute, in unix ns.
func profileCutoff(now, raw int64) int64 {
	t := (now - raw) * 1e9
	return t - t%profileMinute
}

// compactSQL picks a stream's chunks starting before ?2 that hold more profiles than minutes, so a chunk merged
// already isn't read again.
// shortcut: a chunk with no more profiles than minutes isn't read even if some minutes have several (a sender that
// pushes once a minute, with a burst), and a minute two chunks share stays two entries; both cost space, not counts.
const compactSQL = "stream = ?1 AND t0 < ?2 AND lines > t1/60000000000 - t0/60000000000 + 1"

// compactLocalProfiles is compactProfiles for this store's own chunks. A chunk is rewritten only if it's still as
// it was read: a delete or a move to the bucket meanwhile wins, and it's tried again next time.
func compactLocalProfiles(ctx context.Context, ls *logStore, now int64, raw func(org int, feed, module string) int64) error {
	type chunk struct{ id, t0, t1, lines int64 }
	for _, s := range ls.localStreams(func(l map[string]string) bool { return l["__kind"] == "profile" }) {
		r := raw(s.org, s.feed, s.module)
		if r <= 0 {
			continue
		}
		cutoff := profileCutoff(now, r)
		rows, err := ls.sql.QueryContext(ctx, "SELECT id, t0, t1, lines FROM chunks WHERE "+compactSQL, s.id, cutoff)
		if err != nil {
			return err
		}
		var chunks []chunk
		for rows.Next() {
			var c chunk
			if err := rows.Scan(&c.id, &c.t0, &c.t1, &c.lines); err != nil {
				rows.Close()
				return err
			}
			chunks = append(chunks, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, c := range chunks {
			data, err := ls.chunkData(ctx, c.id)
			if err != nil {
				continue // deleted meanwhile, or the bucket is down: next time
			}
			entries, err := decodeChunk(data)
			if err != nil {
				return fmt.Errorf("stream %d: %w", s.id, err)
			}
			out, changed := mergeMinutes(entries, cutoff)
			if !changed {
				continue
			}
			data, err = ls.encodeChunk(out)
			if err != nil {
				return err
			}
			// key = NULL: a chunk from the bucket is local again, and its old object goes (objstore.go's triggers)
			_, err = ls.sql.ExecContext(ctx, `UPDATE chunks SET data = ?, key = NULL, t0 = ?, t1 = ?, lines = ?, bytes = ?, filter = NULL
				WHERE id = ? AND t0 = ? AND t1 = ? AND lines = ?`, data, out[0].ts, out[len(out)-1].ts, len(out), entriesSize(out), c.id, c.t0, c.t1, c.lines)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// compactSharedProfiles is compactProfiles on shared storage's chunks, for the compact lease holder: a chunk is
// rewritten as a new object, as deleteChunks does, and the old one goes. It stops once the lease is lost.
func (c *logCluster) compactSharedProfiles(ls *logStore, now int64, raw func(org int, feed, module string) int64) error {
	b := ls.obj.cur.Load()
	if b == nil {
		return errors.New("object storage isn't set up")
	}
	if err := c.tables(); err != nil {
		return err
	}
	ctx := c.s.ctx
	cond, like := kindWhere("profile")
	rows, err := c.pgRows(ctx, "SELECT id, org, feed, module FROM _log_streams WHERE "+cond, like)
	if err != nil {
		return err
	}
	type stream struct {
		id, org      int64
		feed, module string
	}
	var streams []stream
	for rows.Next() {
		var st stream
		if err := rows.Scan(&st.id, &st.org, &st.feed, &st.module); err != nil {
			rows.Close()
			return err
		}
		streams = append(streams, st)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, st := range streams {
		r := raw(int(st.org), st.feed, st.module)
		if r <= 0 {
			continue
		}
		cutoff := profileCutoff(now, r)
		rows, err := c.pgRows(ctx, "SELECT id, key FROM _log_chunks WHERE "+compactSQL, st.id, cutoff)
		if err != nil {
			return err
		}
		type chunk struct {
			id  int64
			key string
		}
		var chunks []chunk
		for rows.Next() {
			var ch chunk
			if err := rows.Scan(&ch.id, &ch.key); err != nil {
				rows.Close()
				return err
			}
			chunks = append(chunks, ch)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, ch := range chunks {
			if !c.s.holds("compact") {
				return nil
			}
			data, err := ls.objectData(ctx, ch.key)
			if errors.Is(err, errNoObject) {
				continue
			} else if err != nil {
				return err
			}
			entries, err := decodeChunk(data)
			if err != nil {
				return err
			}
			out, changed := mergeMinutes(entries, cutoff)
			if !changed {
				continue
			}
			if data, err = ls.encodeChunk(out); err != nil {
				return err
			}
			key := c.sharedKey(b, st.org, st.id, out[0].ts, data)
			if err := b.store.put(ctx, key, data); err != nil {
				return fmt.Errorf("uploading a chunk: %w", err)
			}
			// The old object goes once the row has the new one; if the row changed meanwhile, the new one goes.
			_, err = c.pgExec(ctx, `WITH u AS (UPDATE _log_chunks SET key = ?, t0 = ?, t1 = ?, lines = ?, bytes = ?, filter = NULL
				WHERE id = ? AND key = ? RETURNING id)
				INSERT INTO _log_gone (key) SELECT CASE WHEN EXISTS (SELECT 1 FROM u) THEN ?7 ELSE ?1 END ON CONFLICT DO NOTHING`,
				key, out[0].ts, out[len(out)-1].ts, len(out), entriesSize(out), ch.id, ch.key)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func entriesSize(es []logEntry) int {
	n := 0
	for i := range es {
		n += es[i].size()
	}
	return n
}

// mergeMinutes merges a stream's entries, oldest first, of each minute that ends by cutoff (unix ns) into one, and
// says whether it merged any. Minutes with one entry stay as they are, and so do those with a profile that doesn't
// decode (it has nothing to add, and isn't lost).
func mergeMinutes(entries []logEntry, cutoff int64) ([]logEntry, bool) {
	slices.SortStableFunc(entries, func(a, b logEntry) int { return cmp.Compare(a.ts, b.ts) })
	var out []logEntry
	changed := false
	for i := 0; i < len(entries); {
		minute := entries[i].ts - entries[i].ts%profileMinute
		j := i + 1
		for j < len(entries) && entries[j].ts-entries[j].ts%profileMinute == minute {
			j++
		}
		group := entries[i:j]
		i = j
		if len(group) > 1 && minute+profileMinute <= cutoff {
			if e, err := mergeEntries(group, minute); err == nil {
				out = append(out, e)
				changed = true
				continue
			}
		}
		out = append(out, group...)
	}
	return out, changed
}

// mergeEntries merges profile entries into one at time t, with fields {"merged": n}, n the profiles in them. They're
// merged in an order of their own, so replicas holding the same entries make the same one.
func mergeEntries(group []logEntry, t int64) (logEntry, error) {
	group = slices.Clone(group)
	slices.SortFunc(group, func(a, b logEntry) int { return cmp.Or(cmp.Compare(a.ts, b.ts), strings.Compare(a.line, b.line)) })
	m := newPprofMerger()
	n := 0
	for i := range group {
		p, err := decodePprof([]byte(group[i].line))
		if err == nil {
			err = m.add(p)
		}
		if err != nil {
			return logEntry{}, err
		}
		n += profilesIn(&group[i])
	}
	fields, _ := json.Marshal(map[string]int{"merged": n})
	return logEntry{ts: t, line: string(m.profile().encode()), fields: fields}, nil
}

// profilesIn is how many profiles an entry holds: its fields' "merged", else 1.
func profilesIn(e *logEntry) int {
	var f struct {
		Merged int `json:"merged"`
	}
	if len(e.fields) > 0 && json.Unmarshal(e.fields, &f) == nil && f.Merged > 0 {
		return f.Merged
	}
	return 1
}

// ---- reading

// profileStreams returns the profile streams of a type (typeID; "" for any) whose labels match (nil: all) and that
// see allows (nil: all); in a cluster, every source's.
func profileStreams(ls *logStore, typeID string, match func(map[string]string) bool, see func(*logStream) bool) []*logStream {
	return slices.DeleteFunc(ls.streamsWhere(func(l map[string]string) bool {
		return l["__kind"] == "profile" && (typeID == "" || l["__type__"] == typeID) && (match == nil || match(l))
	}), func(s *logStream) bool { return see != nil && !see(s) })
}

// profileMatch reads a label selector as LogQL's, {service_name="api", env=~"prod.*"}; "" and {} match every stream.
func profileMatch(q string) (func(map[string]string) bool, error) {
	q = strings.TrimSpace(q)
	inner, ok := strings.CutPrefix(q, "{")
	inner, ok2 := strings.CutSuffix(inner, "}")
	if q == "" || ok && ok2 && strings.TrimSpace(inner) == "" {
		return nil, nil
	}
	e, err := parseLogQL(`{__kind="profile",` + inner + "}")
	le, isSel := e.(*lqLogExpr)
	if !ok || !ok2 || err != nil || !isSel || len(le.Pipeline) > 0 {
		return nil, fmt.Errorf(`a label selector looks like {service_name="api", env=~"prod.*"}: %v`, err)
	}
	ms := le.Matchers[1:]
	return func(l map[string]string) bool {
		for _, m := range ms {
			if !m.Matches(l[m.Name]) {
				return false
			}
		}
		return true
	}, nil
}

// readProfiles calls fn with each profile entry of the streams in [from, to) (unix ns), oldest first, and its pprof
// with the samples f picks (nil: all), until fn returns an error or ctx ends. Entries that don't decode are skipped.
func readProfiles(ctx context.Context, ls *logStore, streams []*logStream, from, to int64, f *profileFilter, fn func(s *logStream, e *logEntry, p *pprofProfile) error) error {
	var ferr error
	each := func(s *logStream, e *logEntry) bool {
		if f != nil && len(f.spans) > 0 && len(e.fields) > 0 {
			return true // a merged entry: its samples lost their span ids
		}
		p, err := decodePprof([]byte(e.line))
		if err != nil {
			return true
		}
		ferr = fn(s, e, f.apply(p))
		return ferr == nil
	}
	var err error
	if c := ls.cluster; c == nil || c.shared() {
		err = ls.lines(ctx, streams, from, to, false, each)
	} else {
		err = readReplicas(ctx, ls, streams, from, to, each)
	}
	return cmp.Or(ferr, err)
}

// profileFilter picks the samples a query reads: those of some spans (their pprof label span_id, which Pyroscope's
// SDKs set for OpenTelemetry), those whose stack starts with a call site (function names, root first), and for Go's
// profile-guided optimization only the leaf-most keepLocs locations of each stack, with callees' lines dropped if
// aggregate. A nil one takes every sample whole.
type profileFilter struct {
	spans     map[string]bool // lower-case hex
	callSite  []string
	keepLocs  int
	aggregate bool
}

// apply is p with only the samples f picks: p itself when f picks all.
func (f *profileFilter) apply(p *pprofProfile) *pprofProfile {
	if f == nil || len(f.spans) == 0 && len(f.callSite) == 0 && f.keepLocs <= 0 {
		return p
	}
	q := *p
	q.samples, q.names = nil, nil
	bare := map[uint64]uint64{} // a leaf location → its copy without line numbers (aggregate)
	for _, s := range p.samples {
		if len(f.spans) > 0 && !slices.ContainsFunc(s.labels, func(l pprofLabel) bool {
			return p.strs[l.key] == "span_id" && f.spans[strings.ToLower(p.strs[l.str])]
		}) {
			continue
		}
		if len(f.callSite) > 0 && !p.startsWith(&s, f.callSite) {
			continue
		}
		if f.keepLocs > 0 && len(s.locs) > f.keepLocs {
			s.locs = s.locs[:f.keepLocs]
		}
		if f.aggregate && len(s.locs) > 0 {
			id, ok := bare[s.locs[0]]
			if !ok {
				if len(bare) == 0 { // the first copy: q gets locations of its own
					q.locations, q.locAt = slices.Clone(p.locations), maps.Clone(p.locAt)
				}
				l := q.locations[q.locAt[s.locs[0]]]
				l.lines = slices.Clone(l.lines)
				for i := range l.lines {
					l.lines[i].line, l.lines[i].column = 0, 0
				}
				id = uint64(1<<63) + uint64(len(bare)) // past any id a profile has
				l.id = id
				q.locAt[id] = len(q.locations)
				q.locations = append(q.locations, l)
				bare[s.locs[0]] = id
			}
			s.locs = append([]uint64{id}, s.locs[1:]...)
		}
		q.samples = append(q.samples, s)
	}
	return &q
}

// startsWith says whether a sample's stack, root first, starts with these functions.
func (p *pprofProfile) startsWith(s *pprofSample, callSite []string) bool {
	i := 0
	for j := len(s.locs) - 1; j >= 0 && i < len(callSite); j-- {
		for _, name := range p.frames(s.locs[j]) {
			if i == len(callSite) {
				break
			}
			if name != callSite[i] {
				return false
			}
			i++
		}
	}
	return i == len(callSite)
}

// profileAverager adds up apart the profiles that were sent to be averaged (pprofProfile.averaged), stream by
// stream, so each stream's comes out as its average: their sum divided by how many profiles there were.
type profileAverager struct {
	sums map[*logStream]*pprofMerger
	n    map[*logStream]int64
}

// take keeps p if it's averaged, and says whether it did.
func (a *profileAverager) take(s *logStream, e *logEntry, p *pprofProfile) bool {
	if !p.averaged() {
		return false
	}
	if a.sums == nil {
		a.sums, a.n = map[*logStream]*pprofMerger{}, map[*logStream]int64{}
	}
	if a.sums[s] == nil {
		a.sums[s] = newPprofMerger()
	}
	if a.sums[s].add(p) == nil {
		a.n[s] += int64(profilesIn(e))
	}
	return true
}

// each calls fn with each stream's average profile.
func (a *profileAverager) each(fn func(p *pprofProfile) error) error {
	for s, m := range a.sums {
		p := m.profile()
		p.divide(max(a.n[s], 1))
		if err := fn(p); err != nil {
			return err
		}
	}
	return nil
}

// readReplicas is lines for a cluster with local storage, where each ingester merged the copies it holds: copies
// that missed a profile merge into different entries, which would count twice. So each holder's copy of a stream
// is read as a stream of its own, and per stream and minute, if any copy has merged entries, only the copy with
// the most profiles counts; else every distinct entry does, as lines gives them. Within a minute, entries come in
// no particular order.
func readReplicas(ctx context.Context, ls *logStore, streams []*logStream, from, to int64, fn func(s *logStream, e *logEntry) bool) error {
	var copies []*logStream
	of := map[*logStream]*logStream{} // copy → its stream
	for _, s := range streams {
		for _, name := range slices.Sorted(maps.Keys(s.holders)) {
			cp := &logStream{id: int64(len(copies) + 1), org: s.org, feed: s.feed, module: s.module, labels: s.labels,
				holders: map[string]int64{name: s.holders[name]}}
			copies = append(copies, cp)
			of[cp] = s
		}
	}
	minute := int64(-1)
	held := map[*logStream]map[*logStream][]logEntry{} // the minute's entries: stream → copy → entries
	flush := func() bool {
		for s, byCopy := range held {
			var best *logStream
			bestN, merged := -1, false
			for cp, es := range byCopy {
				n := 0
				for i := range es {
					n += profilesIn(&es[i])
					merged = merged || len(es[i].fields) > 0
				}
				if n > bestN || n == bestN && cp.id < best.id {
					best, bestN = cp, n
				}
			}
			var out []logEntry
			if merged {
				out = byCopy[best]
			} else {
				seen := map[uint64]bool{}
				for _, es := range byCopy {
					for _, e := range es {
						if h := e.hash(); !seen[h] {
							seen[h] = true
							out = append(out, e)
						}
					}
				}
			}
			for i := range out {
				if !fn(s, &out[i]) {
					return false
				}
			}
		}
		clear(held)
		return true
	}
	stopped := false
	err := ls.lines(ctx, copies, from, to, false, func(cp *logStream, e *logEntry) bool {
		if m := e.ts - e.ts%profileMinute; m != minute {
			if !flush() {
				stopped = true
				return false
			}
			minute = m
		}
		s := of[cp]
		if held[s] == nil {
			held[s] = map[*logStream][]logEntry{}
		}
		held[s][cp] = append(held[s][cp], *e)
		return true
	})
	if err == nil && !stopped {
		flush()
	}
	return err
}

// mergeProfilesIn merges the profiles of the streams in [from, to), their samples f picks, into a pprof (nil if
// there were none). Averaged ones count as each stream's average.
func mergeProfilesIn(ctx context.Context, ls *logStore, streams []*logStream, from, to int64, f *profileFilter) (*pprofProfile, error) {
	m := newPprofMerger()
	var avg profileAverager
	err := readProfiles(ctx, ls, streams, from, to, f, func(s *logStream, e *logEntry, p *pprofProfile) error {
		if avg.take(s, e, p) {
			return nil
		}
		return m.add(p)
	})
	if err == nil {
		err = avg.each(m.add)
	}
	return m.profile(), err
}

// flameOf adds the profiles of the streams in [from, to), their samples f picks, to side of a flame graph, and
// returns how many there were (a merged entry counts its profiles). Averaged ones count as each stream's average.
func flameOf(ctx context.Context, ls *logStore, streams []*logStream, from, to int64, f *profileFilter, fb *flameBuilder, side int) (int, error) {
	n := 0
	var avg profileAverager
	err := readProfiles(ctx, ls, streams, from, to, f, func(s *logStream, e *logEntry, p *pprofProfile) error {
		if !avg.take(s, e, p) {
			fb.add(p, side)
		}
		n += profilesIn(e)
		return nil
	})
	avg.each(func(p *pprofProfile) error { fb.add(p, side); return nil })
	return n, err
}

// profileSeries is the profiles' total (of the samples f picks) over time: one point per step (unix ns) that has
// any, at its start, in one series per value of the groupBy labels. A point is the sum of their totals, averaged
// ones as each stream's average in the step; with avg, the average profile's total.
func profileSeries(ctx context.Context, ls *logStore, streams []*logStream, from, to, step int64, groupBy []string, avg bool, f *profileFilter) ([]metricSeries, error) {
	type point struct {
		sum      float64
		n        int
		averaged map[*logStream]*[2]float64 // averaged streams' sum and count
	}
	type series struct {
		labels map[string]string
		points map[int64]*point
	}
	all := map[string]*series{}
	err := readProfiles(ctx, ls, streams, from, to, f, func(s *logStream, e *logEntry, p *pprofProfile) error {
		labels := map[string]string{}
		for _, g := range groupBy {
			if v := s.labels[g]; v != "" {
				labels[g] = v
			}
		}
		key := labelKey(labels)
		sr := all[key]
		if sr == nil {
			sr = &series{labels, map[int64]*point{}}
			all[key] = sr
		}
		t := from + (e.ts-from)/step*step
		pt := sr.points[t]
		if pt == nil {
			pt = &point{averaged: map[*logStream]*[2]float64{}}
			sr.points[t] = pt
		}
		total, n := float64(p.total()), profilesIn(e) // a merged entry's total is its profiles' sum
		if p.averaged() && !avg {
			if pt.averaged[s] == nil {
				pt.averaged[s] = &[2]float64{}
			}
			pt.averaged[s][0] += total
			pt.averaged[s][1] += float64(n)
			return nil
		}
		pt.sum += total
		pt.n += n
		return nil
	})
	out := []metricSeries{}
	for _, key := range slices.Sorted(maps.Keys(all)) {
		sr := all[key]
		ms := metricSeries{Labels: sr.labels}
		for _, t := range slices.Sorted(maps.Keys(sr.points)) {
			pt := sr.points[t]
			v := pt.sum
			if avg {
				v /= float64(pt.n)
			}
			for _, a := range pt.averaged {
				v += a[0] / a[1]
			}
			ms.Points = append(ms.Points, metricPoint{t, v})
		}
		out = append(out, ms)
	}
	return out, err
}

// profileStreamsIn keeps the streams with profiles in [from, to), as Pyroscope lists types and labels of a range: by
// their oldest and newest lines' times (logStream's; in a cluster, across their holders), no chunk read. A stream
// whose times aren't known (shared storage's, until the compact holder first refreshes them after an upgrade) stays.
// shortcut: a stream with profiles before and after the range but none in it stays too; Pyroscope's blocks are as
// coarse.
func profileStreamsIn(ls *logStore, streams []*logStream, from, to int64) []*logStream {
	ls.mu.Lock() // a store's own streams' times change as lines come
	defer ls.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(streams), func(s *logStream) bool {
		return (s.oldest != 0 || s.newest != 0) && (s.oldest >= to || s.newest < from)
	})
}

// profileTimes is when the streams' oldest and newest profiles were taken (unix ns); ok false if they have none.
func profileTimes(ctx context.Context, ls *logStore, streams []*logStream) (oldest, newest int64, ok bool) {
	for i, backward := range []bool{false, true} {
		ls.lines(ctx, streams, 0, math.MaxInt64, backward, func(_ *logStream, e *logEntry) bool {
			if i == 0 {
				oldest = e.ts
			} else {
				newest = e.ts
			}
			ok = true
			return false
		})
	}
	return oldest, newest, ok
}

// profileTypes lists the profile type ids of the streams.
func profileTypes(streams []*logStream) []string {
	seen := map[string]bool{}
	for _, s := range streams {
		if t := s.labels["__type__"]; t != "" {
			seen[t] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// profileLabelNames lists the label names of the streams, but the hidden ones (starting with __).
func profileLabelNames(streams []*logStream) []string {
	seen := map[string]bool{}
	for _, s := range streams {
		for k := range s.labels {
			if !strings.HasPrefix(k, "__") {
				seen[k] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// profileLabelValues lists the values a label has in the streams.
func profileLabelValues(streams []*logStream, name string) []string {
	seen := map[string]bool{}
	for _, s := range streams {
		if v, ok := s.labels[name]; ok {
			seen[v] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
