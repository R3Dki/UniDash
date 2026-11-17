package unidash

// Logs in cluster mode with shared storage (plan item 74; docs/cluster.md, Storage modes). Chunks are objects in
// the bucket and their index is in PostgreSQL, so a querier reads every uploaded line without asking the ingesters,
// which answer for their heads and held chunks only. Writing is as in local storage (cluster_logs.go): a head that
// flushes becomes a chunk in logs.sqlite, which is *held* there until it's in the bucket.
//
//   - _log_streams: each stream, by organization and a hash of its labels.
//   - _log_chunks: each chunk's stream, object key, t0, t1, lines, bytes, filter (a span chunk's trace ids, as in
//     logs.sqlite; spanstore.go) and the instance that wrote it.
//   - _log_covered: for each instance and its stream, the last held chunk an uploaded chunk holds the lines of, and
//     that chunk's t1, so another store under the same name never takes it for its own.
//   - _log_deletes: deletes not applied to the chunks yet. Queriers drop their lines meanwhile; the holder of the
//     compact lease rewrites or drops the chunks, then the row.
//   - _log_gone: keys of objects whose rows went, which the compact holder deletes from the bucket.
//   - _log_moved: the instances whose chunks from local storage are copied in.
//
// Owners upload (uploadShared): a stream's first live owner on the ring merges its held lines with those the other
// instances hold and it lacks (a quorum write may have missed it), and uploads them as one chunk, whose row covers
// every held chunk it read. Each instance drops its covered held chunks once the row is coverDelay old. The next live
// owner in ring order takes over after heldGrace (twice that for the one after), and held chunks over heldMax go up
// as they are, so a broken owner can't fill a disk. Each upload leaves out the lines already in the bucket (unstored).

import (
	"cmp"
	"container/heap"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const sharedName = "*shared" // the index's name among logSources: no member can have it

var (
	sharedEvery  = 5 * time.Second  // how often each instance uploads, and the compact holder applies deletes
	sharedRetain = 10 * time.Minute // and retention
	heldGrace    = 2 * chunkAge     // how long the next owner in ring order waits for the one before to upload
	coverDelay   = queryTimeout     // how long a covered held chunk stays, for queries that listed it before the index had it
	mergeMax     = int64(64 << 20)  // bytes of lines a round merges, and an answer sends
)

var sharedLogSchema = `SELECT pg_advisory_xact_lock(hashtext('unidash_logs'));` + pgSchema(`
CREATE TABLE IF NOT EXISTS _log_streams (id INTEGER PRIMARY KEY, org INTEGER NOT NULL, key TEXT NOT NULL, labels TEXT NOT NULL,
	feed TEXT NOT NULL, module TEXT NOT NULL, seen INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS _log_streams_key ON _log_streams (org, key);
CREATE INDEX IF NOT EXISTS _log_streams_feed ON _log_streams (org, feed);
CREATE TABLE IF NOT EXISTS _log_chunks (id INTEGER PRIMARY KEY, stream INTEGER NOT NULL, key TEXT NOT NULL, t0 INTEGER NOT NULL,
	t1 INTEGER NOT NULL, lines INTEGER NOT NULL, bytes INTEGER NOT NULL, filter BLOB, writer TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS _log_chunks_stream ON _log_chunks (stream, t1);
CREATE INDEX IF NOT EXISTS _log_chunks_key ON _log_chunks (key);
CREATE TABLE IF NOT EXISTS _log_covered (writer TEXT NOT NULL, stream INTEGER NOT NULL, upto INTEGER NOT NULL, mark INTEGER NOT NULL,
	t INTEGER NOT NULL, PRIMARY KEY (writer, stream));
CREATE TABLE IF NOT EXISTS _log_deletes (id INTEGER PRIMARY KEY, org INTEGER NOT NULL, query TEXT NOT NULL, t0 INTEGER NOT NULL,
	t1 INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS _log_gone (key TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS _log_moved (instance TEXT PRIMARY KEY, t INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS _log_chunks_stream_t0 ON _log_chunks (stream, t0);
ALTER TABLE _log_streams ADD COLUMN IF NOT EXISTS first BIGINT NOT NULL DEFAULT 0;
ALTER TABLE _log_streams ADD COLUMN IF NOT EXISTS last BIGINT NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS _log_recompacted (upto INTEGER NOT NULL);
INSERT INTO _log_recompacted (upto) SELECT (extract(epoch FROM now())::bigint - `+strconv.Itoa(int(recompactAfter/time.Second))+`) * 1000000000
	WHERE NOT EXISTS (SELECT 1 FROM _log_recompacted);
`) // first and last: each stream's uploaded lines' times, as logs.sqlite's streams have them; _log_recompacted: the
// recompaction job's mark (chunkcodec.go), made before this instance uploads anything

// sharedTimes widens a stream's first and last (?3) to a new chunk's t0 (?1) and t1 (?2).
const sharedTimes = "UPDATE _log_streams SET first = CASE WHEN first = 0 OR first > ?1 THEN ?1 ELSE first END, last = CASE WHEN last < ?2 THEN ?2 ELSE last END WHERE id = ?3"

// sharedLogs is a logCluster's side of shared storage.
type sharedLogs struct {
	made   atomic.Bool  // the index's tables exist
	tried  bool         // this instance's copy was tried since storage became shared; only sharedLoop uses it
	looped atomic.Int64 // sharedLoop's rounds with storage shared, done

	mu    sync.Mutex          // one upload round at a time
	since map[int64]time.Time // held chunk → when a round first saw it; under mu

	smu  sync.Mutex
	skip map[int64]map[uint64]bool // stream → lineSums its last upload took from others and its head has too
}

func (c *logCluster) shared() bool {
	var on bool
	c.s.st.view(func(st *State) { on = st.Cluster.Storage == "shared" })
	return on && c.s.pg != nil
}

func (c *logCluster) tables() error {
	if c.sh.made.Load() {
		return nil
	}
	if _, err := c.s.pg.Exec(sharedLogSchema); err != nil {
		return err
	}
	c.sh.made.Store(true)
	return nil
}

// pgExec, pgRows and pgRow run a query written for SQLite on the index.
func (c *logCluster) pgExec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return c.s.pg.ExecContext(ctx, pgQuery(query), args...)
}

func (c *logCluster) pgRows(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return c.s.pg.QueryContext(ctx, pgQuery(query), args...)
}

func (c *logCluster) pgRow(ctx context.Context, query string, args ...any) *sql.Row {
	return c.s.pg.QueryRowContext(ctx, pgQuery(query), args...)
}

// streamID returns a stream's id in the index, adding it if it's new, and marks it seen now so retention leaves it.
func (c *logCluster) streamID(ctx context.Context, org int64, feed, module, labels string) (int64, error) {
	var m map[string]string
	if err := json.Unmarshal([]byte(labels), &m); err != nil {
		return 0, err
	}
	sum := sha256.Sum256([]byte(labelKey(m)))
	var id int64
	err := c.pgRow(ctx, `INSERT INTO _log_streams (org, key, labels, feed, module, seen) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (org, key) DO UPDATE SET seen = excluded.seen RETURNING id`,
		org, hex.EncodeToString(sum[:]), labels, feed, module, time.Now().Unix()).Scan(&id)
	return id, err
}

// sharedKey names a chunk's object: under the bucket's prefix without the instance's own folder (memberPrefix), as
// any instance reads it, then its organization, the day of its first line, its stream, and the instance writing it
// with a hash of the data, so the same chunk written again is the same object.
func (c *logCluster) sharedKey(b *bucket, org, stream, t0 int64, data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%sshared/chunks/%d/%s/%d/%s-%x", strings.TrimSuffix(b.set.Prefix, c.s.memberPrefix()), org,
		time.Unix(0, t0).UTC().Format(time.DateOnly), stream, c.s.cluster.name, sum[:8])
}

// ---- writing: owners upload

// What a merging instance asks the others (POST /api/cluster/held), and their answers.
type (
	heldStream struct {
		Org    int
		Labels map[string]string // all of the stream's
		Have   []uint64          // the lineSums of the lines the merger has
	}
	heldAnswer struct {
		Stream     int64      // the answerer's id of the stream; 0 if it has none
		Upto, Mark int64      // its last held chunk read, and that chunk's t1; 0 if none
		Lines      []wireLine // the lines of its held chunks up to Upto that the merger lacks
	}
)

// A cover says an uploaded chunk holds the lines of writer's held chunks of its stream up to upto, whose t1 is mark.
type cover struct {
	writer             string
	stream, upto, mark int64
}

// A heldChunk is a chunk in logs.sqlite waiting to be in the bucket.
type heldChunk struct{ id, stream, t1, bytes int64 }

// ringKey is a stream's key on the ring, as append places its lines.
func ringKey(s *logStream) string { return strconv.Itoa(s.org) + "\x00" + streamKey(s.org, s.labels) }

// lineSum names a line the same on every instance, which hash() doesn't: its seed is each process's own.
func lineSum(e *logEntry) uint64 {
	sum := sha256.Sum256(appendEntry(binary.LittleEndian.AppendUint64(nil, uint64(e.ts)), e))
	return binary.LittleEndian.Uint64(sum[:])
}

// heldMax is how many bytes of held chunks wait for their owners before this instance uploads them itself: a quarter
// of the store's limit on disk.
func (c *logCluster) heldMax() int64 {
	if m := c.s.rule().MaxLogStore; m > 0 {
		return m / 4
	}
	return 1 << 30
}

// uploadShared is each instance's part of a round: held chunks the index covers go, the streams this instance is due
// to upload are merged and uploaded, and held chunks over heldMax go up as they are.
func (c *logCluster) uploadShared(ls *logStore) error {
	c.sh.mu.Lock()
	defer c.sh.mu.Unlock()
	b := ls.obj.cur.Load()
	if b == nil {
		return errors.New("object storage isn't set up")
	}
	if err := c.tables(); err != nil {
		return err
	}
	ctx, me := c.s.ctx, c.s.cluster.name
	var moved bool
	if err := c.pgRow(ctx, "SELECT EXISTS (SELECT 1 FROM _log_moved WHERE instance = ?)", me).Scan(&moved); err != nil || !moved {
		return err // the chunks from local storage are copied in first, as they are (copyLogs)
	}
	covered, err := c.covered(ctx, ls, true)
	if err != nil {
		return err
	}
	held, err := c.heldChunks(ctx, ls, 0, covered)
	if err != nil {
		return err
	}
	now := time.Now()
	since, byStream := map[int64]time.Time{}, map[int64][]heldChunk{}
	var order []int64 // streams by their oldest held chunk
	for _, ch := range held {
		if since[ch.id] = c.sh.since[ch.id]; since[ch.id].IsZero() {
			since[ch.id] = now
		}
		if byStream[ch.stream] == nil {
			order = append(order, ch.stream)
		}
		byStream[ch.stream] = append(byStream[ch.stream], ch)
	}
	c.sh.since = since
	alive := map[string]bool{}
	for _, m := range c.s.cluster.alive("ingest") {
		alive[m.Name] = true
	}
	var due []*logStream
	for _, id := range order {
		ls.mu.Lock()
		s := ls.byID[id]
		ls.mu.Unlock()
		if s == nil {
			continue
		}
		live := slices.DeleteFunc(c.s.cluster.owners(ringKey(s), c.replicas()), func(o string) bool { return !alive[o] })
		pos := slices.Index(live, me)
		if pos < 0 {
			pos = len(live) // not an owner any more: after them
		}
		if now.Sub(since[byStream[id][0].id]) >= time.Duration(pos)*heldGrace {
			due = append(due, s)
		}
	}
	merged, err := c.merge(ctx, ls, b, due, covered)
	if err != nil {
		return err
	}
	var total int64
	for _, ch := range held {
		if !merged[ch.stream] {
			total += ch.bytes
		}
	}
	for _, ch := range held { // oldest first, so what a stream's row covers is a run from its first held chunk
		if total <= c.heldMax() {
			break
		}
		if merged[ch.stream] {
			continue
		}
		ls.mu.Lock()
		s := ls.byID[ch.stream]
		ls.mu.Unlock()
		entries, err := chunkEntries(ctx, ls, ch.id)
		if err == nil && s != nil {
			err = c.store(ctx, ls, b, s, entries, []cover{{me, ch.stream, ch.id, ch.t1}})
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, errNoObject) {
			return err
		}
		total -= ch.bytes
	}
	return nil
}

// covered returns how far the index covers this instance's held chunks of each stream. With apply, the held chunks
// covered for coverDelay go first, with their rows.
func (c *logCluster) covered(ctx context.Context, ls *logStore, apply bool) (map[int64]int64, error) {
	me := c.s.cluster.name
	rows, err := c.pgRows(ctx, "SELECT stream, upto, mark, t FROM _log_covered WHERE writer = ?", me)
	if err != nil {
		return nil, err
	}
	out := map[int64]int64{}
	var ripe []cover
	cutoff := time.Now().Add(-coverDelay).Unix()
	for rows.Next() {
		var cv cover
		var t int64
		if err := rows.Scan(&cv.stream, &cv.upto, &cv.mark, &t); err != nil {
			rows.Close()
			return nil, err
		}
		out[cv.stream] = cv.upto
		if apply && t <= cutoff {
			ripe = append(ripe, cv)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, cv := range ripe {
		var t1 int64
		err := ls.sql.QueryRowContext(ctx, "SELECT t1 FROM chunks WHERE id = ? AND stream = ?", cv.upto, cv.stream).Scan(&t1)
		switch {
		case err == nil && t1 == cv.mark:
			_, err = ls.sql.ExecContext(ctx, "DELETE FROM chunks WHERE stream = ? AND id <= ?", cv.stream, cv.upto)
		case err == nil || errors.Is(err, sql.ErrNoRows): // rewritten by a delete, or another store under this name's
			delete(out, cv.stream)
			err = nil
		}
		if err == nil {
			_, err = c.pgExec(ctx, "DELETE FROM _log_covered WHERE writer = ? AND stream = ? AND upto = ?", me, cv.stream, cv.upto)
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// heldChunks lists this instance's held chunks the index doesn't cover, oldest first: one stream's, or with 0 all.
func (c *logCluster) heldChunks(ctx context.Context, ls *logStore, stream int64, covered map[int64]int64) ([]heldChunk, error) {
	rows, err := ls.sql.QueryContext(ctx, "SELECT id, stream, t1, bytes FROM chunks WHERE ?1 IN (0, stream) ORDER BY id", stream)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []heldChunk
	for rows.Next() {
		var ch heldChunk
		if err := rows.Scan(&ch.id, &ch.stream, &ch.t1, &ch.bytes); err != nil {
			return nil, err
		}
		if ch.id > covered[ch.stream] {
			out = append(out, ch)
		}
	}
	return out, rows.Err()
}

func chunkEntries(ctx context.Context, ls *logStore, id int64) ([]logEntry, error) {
	data, err := ls.chunkData(ctx, id)
	if err != nil {
		return nil, err
	}
	return decodeChunk(data)
}

// holdHeads makes the streams' heads held chunks now (nil ones are skipped), so the instances merged cut a stream at
// about the same moment.
func holdHeads(ls *logStore, streams []*logStream) {
	ls.sync()
	ls.fmu.Lock()
	defer ls.fmu.Unlock()
	for _, s := range streams {
		if s != nil {
			if err := ls.flush(s); err != nil {
				log.Printf("log store: %v", err)
			}
		}
	}
}

// merge uploads each stream's held lines as one chunk, with the lines the other live instances hold of it and this
// one lacks, and returns the streams it uploaded. The chunk's row covers every held chunk read, here and there. An
// instance that doesn't answer keeps its held chunks for a later merge, whose upload leaves out what's up already.
func (c *logCluster) merge(ctx context.Context, ls *logStore, b *bucket, streams []*logStream, covered map[int64]int64) (map[int64]bool, error) {
	if len(streams) == 0 {
		return nil, nil
	}
	holdHeads(ls, streams)
	me := c.s.cluster.name
	type item struct {
		s      *logStream
		have   map[uint64]bool
		lines  []logEntry
		own    int // lines[own:] are from the others
		covers []cover
	}
	var items []*item
	var spent int64
	for _, s := range streams {
		chunks, err := c.heldChunks(ctx, ls, s.id, covered)
		if err != nil {
			return nil, err
		}
		it := &item{s: s, have: map[uint64]bool{}}
		c.sh.smu.Lock()
		for sum := range c.sh.skip[s.id] { // in the bucket already
			it.have[sum] = true
		}
		c.sh.smu.Unlock()
		for _, ch := range chunks {
			if spent > 0 && spent+ch.bytes > mergeMax {
				break // the rest in a later round
			}
			entries, err := chunkEntries(ctx, ls, ch.id)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNoObject) {
				continue
			} else if err != nil {
				return nil, err
			}
			spent += ch.bytes
			for _, e := range entries {
				if sum := lineSum(&e); !it.have[sum] {
					it.have[sum] = true
					it.lines = append(it.lines, e)
				}
			}
			it.covers = []cover{{me, s.id, ch.id, ch.t1}}
		}
		if it.covers != nil {
			it.own = len(it.lines)
			items = append(items, it)
		}
	}
	ask := make([]heldStream, len(items))
	for i, it := range items {
		ask[i] = heldStream{it.s.org, it.s.labels, slices.Collect(maps.Keys(it.have))}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range c.s.cluster.alive("") { // a former owner may hold some too
		if m.Name == me || len(items) == 0 {
			continue
		}
		wg.Go(func() {
			var got []heldAnswer
			pctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			err := c.post(pctx, m, "", "/api/cluster/held", ask, &got)
			if err == nil && len(got) != len(items) {
				err = errors.New("its answer doesn't match the question")
			}
			if err != nil {
				c.complain("merging held lines with %s: %v", m.Name, err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for i, a := range got {
				it := items[i]
				for _, l := range a.Lines {
					e := logEntry{ts: l.TS, line: l.Line, fields: l.Fields}
					if sum := lineSum(&e); !it.have[sum] {
						it.have[sum] = true
						it.lines = append(it.lines, e)
					}
				}
				if a.Upto > 0 {
					it.covers = append(it.covers, cover{m.Name, a.Stream, a.Upto, a.Mark})
				}
			}
		})
	}
	wg.Wait()
	merged := map[int64]bool{}
	for _, it := range items {
		skip := map[uint64]bool{} // taken from the others while in this head too: its next upload leaves them out
		ls.mu.Lock()
		for i := it.own; i < len(it.lines); i++ {
			if it.s.seen[it.lines[i].hash()] {
				skip[lineSum(&it.lines[i])] = true
			}
		}
		ls.mu.Unlock()
		if err := c.store(ctx, ls, b, it.s, it.lines, it.covers); err != nil {
			return merged, err
		}
		merged[it.s.id] = true
		c.sh.smu.Lock()
		if c.sh.skip == nil {
			c.sh.skip = map[int64]map[uint64]bool{}
		}
		c.sh.skip[it.s.id] = skip
		c.sh.smu.Unlock()
	}
	return merged, nil
}

// store uploads a stream's lines, in any order, as one chunk, and adds its row to the index with what it covers. It
// leaves out the lines of deletes not applied yet, which the compact holder may apply before the row is in.
// shortcut: one applied between that look and the row stays undone in this chunk; look again after the row if so.
func (c *logCluster) store(ctx context.Context, ls *logStore, b *bucket, s *logStream, lines []logEntry, covers []cover) error {
	labels, _ := json.Marshal(s.labels)
	id, err := c.streamID(ctx, int64(s.org), s.feed, s.module, string(labels))
	if err != nil {
		return err
	}
	drops, err := c.pendingDeletes(ctx, []int64{id})
	if err != nil {
		return err
	}
	lines = slices.DeleteFunc(lines, func(e logEntry) bool { return drops.drop(id, &e) })
	slices.SortStableFunc(lines, func(a, b logEntry) int { return cmp.Compare(a.ts, b.ts) })
	if lines, err = c.unstored(ctx, ls, id, lines); err != nil {
		return err
	}
	var key string
	var size int
	if len(lines) > 0 {
		data, err := encodeChunk(lines)
		if err != nil {
			return err
		}
		for i := range lines {
			size += lines[i].size()
		}
		key = c.sharedKey(b, int64(s.org), id, lines[0].ts, data)
		if err := b.store.put(ctx, key, data); err != nil {
			ls.obj.failures.Add(1)
			return fmt.Errorf("uploading a chunk: %w", err)
		}
		ls.obj.uploads.Add(1)
		ls.obj.uploadBytes.Add(int64(len(data)))
		b.cache.put(key, data)
	}
	tx, err := c.s.pg.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// shortcut: an object whose row then isn't added stays in the bucket unused; list the bucket against the index
	// to find such objects if they add up.
	if key != "" {
		if _, err := tx.ExecContext(ctx, pgQuery("INSERT INTO _log_chunks (stream, key, t0, t1, lines, bytes, filter, writer) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"),
			id, key, lines[0].ts, lines[len(lines)-1].ts, len(lines), size, chunkFilter(s.labels, lines), c.s.cluster.name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, pgQuery(sharedTimes), lines[0].ts, lines[len(lines)-1].ts, id); err != nil {
			return err
		}
	}
	now := time.Now().Unix()
	for _, cv := range covers {
		if _, err := tx.ExecContext(ctx, pgQuery(`INSERT INTO _log_covered (writer, stream, upto, mark, t) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (writer, stream) DO UPDATE SET upto = excluded.upto, mark = excluded.mark, t = excluded.t
			WHERE _log_covered.upto < excluded.upto`), cv.writer, cv.stream, cv.upto, cv.mark, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// unstored leaves out of a stream's lines, oldest first, those its uploaded chunks have: a copy that reached a
// replica after the owner uploaded the stream, or a push sent again once its lines were up. Merges compare held
// lines only, so the index is asked for the chunks around the lines' times: none for lines newer than all uploaded.
// shortcut: past mergeMax bytes of such chunks an upload, and between two instances uploading a stream at the same
// moment, a line may still go up twice, and reads drop the repeats.
func (c *logCluster) unstored(ctx context.Context, ls *logStore, stream int64, lines []logEntry) ([]logEntry, error) {
	if len(lines) == 0 {
		return lines, nil
	}
	from, to := lines[0].ts, lines[len(lines)-1].ts
	rows, err := c.pgRows(ctx, "SELECT key, t0, t1, bytes FROM _log_chunks WHERE stream = ? AND t1 >= ? AND t0 <= ? ORDER BY t1 DESC", stream, from, to)
	if err != nil {
		return nil, err
	}
	after := func(ts int64) int { // the first line at ts or later
		i, _ := slices.BinarySearchFunc(lines, ts, func(e logEntry, t int64) int { return cmp.Compare(e.ts, t) })
		return i
	}
	var keys []string
	var spent int64
	for rows.Next() {
		var key string
		var t0, t1, size int64
		if err := rows.Scan(&key, &t0, &t1, &size); err != nil {
			rows.Close()
			return nil, err
		}
		if i := after(t0); i < len(lines) && lines[i].ts <= t1 && spent+size <= mergeMax { // a chunk without lines in its span can't hold any
			keys = append(keys, key)
			spent += size
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	up := map[uint64]bool{}
	for _, key := range keys {
		data, err := ls.objectData(ctx, key)
		if errors.Is(err, errNoObject) {
			continue // deleted meanwhile by retention or a delete
		} else if err != nil {
			return nil, err
		}
		entries, err := decodeChunkIn(data, from, to+1)
		if err != nil {
			return nil, err
		}
		for i := range entries {
			if j := after(entries[i].ts); j < len(lines) && lines[j].ts == entries[i].ts {
				up[entries[i].hash()] = true
			}
		}
	}
	if len(up) == 0 {
		return lines, nil
	}
	return slices.DeleteFunc(lines, func(e logEntry) bool { return up[e.hash()] }), nil
}

// held answers a merge (POST /api/cluster/held): for each stream asked about, its head is held first, then come the
// lines of its uncovered held chunks the merger lacks, up to the last chunk read, which the merger's row covers.
func (c *logCluster) held(ctx context.Context, ls *logStore, in []heldStream) ([]heldAnswer, error) {
	if !c.shared() {
		return nil, errors.New("this instance's storage isn't shared")
	}
	if err := c.tables(); err != nil {
		return nil, err
	}
	streams := make([]*logStream, len(in))
	ls.mu.Lock()
	for i, h := range in {
		streams[i] = ls.streams[streamKey(orgID(h.Org), h.Labels)]
	}
	ls.mu.Unlock()
	holdHeads(ls, streams)
	covered, err := c.covered(ctx, ls, false)
	if err != nil {
		return nil, err
	}
	out := make([]heldAnswer, len(in))
	var spent int64
	for i, s := range streams {
		if s == nil {
			continue
		}
		chunks, err := c.heldChunks(ctx, ls, s.id, covered)
		if err != nil {
			return nil, err
		}
		have := make(map[uint64]bool, len(in[i].Have))
		for _, sum := range in[i].Have {
			have[sum] = true
		}
		c.sh.smu.Lock()
		skip := c.sh.skip[s.id] // in the bucket already; replaced, never changed
		c.sh.smu.Unlock()
		out[i].Stream = s.id
		for _, ch := range chunks {
			if spent >= mergeMax {
				break // the rest in a later merge
			}
			entries, err := chunkEntries(ctx, ls, ch.id)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNoObject) {
				continue
			} else if err != nil {
				return nil, err
			}
			for j := range entries {
				e := &entries[j]
				if sum := lineSum(e); !have[sum] && !skip[sum] {
					have[sum] = true
					out[i].Lines = append(out[i].Lines, wireLine{s.id, e.ts, e.line, e.fields})
					spent += int64(e.size())
				}
			}
			out[i].Upto, out[i].Mark = ch.id, ch.t1
		}
	}
	return out, nil
}

func (s *Server) postClusterHeld(w http.ResponseWriter, r *http.Request, ls *logStore) {
	var in []heldStream
	if !readGob(w, r.Body, &in) {
		return
	}
	out, err := ls.cluster.held(r.Context(), ls, in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeGob(w, out)
}

// ---- reading

// sharedSources is the index with the bucket, as a logSource, in shared storage.
func (c *logCluster) sharedSources() []logSource {
	if ls := c.s.hub.logs.Load(); ls != nil && c.shared() {
		return []logSource{sharedSource{c, ls}}
	}
	return nil
}

type sharedSource struct {
	c  *logCluster
	ls *logStore // this instance's: the bucket, and the cache chunks are read through
}

func (x sharedSource) name() string { return sharedName }

func (x sharedSource) streams(ctx context.Context) ([]wireStream, error) {
	if err := x.c.tables(); err != nil {
		return nil, err
	}
	rows, err := x.c.pgRows(ctx, "SELECT id, org, labels, first, last FROM _log_streams")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wireStream
	for rows.Next() {
		var w wireStream
		var labels string
		if err := rows.Scan(&w.ID, &w.Org, &labels, &w.Oldest, &w.Newest); err != nil { // each organization's apart (orgs.go)
			return nil, err
		}
		json.Unmarshal([]byte(labels), &w.Labels)
		out = append(out, w)
	}
	return out, rows.Err()
}

// lines reads the streams' chunks one at a time as the merge reaches them, as localLines does, without the lines
// of deletes not applied yet.
func (x sharedSource) lines(ctx context.Context, in linesRequest, emit func([]wireLine) bool) error {
	if err := x.c.tables(); err != nil {
		return err
	}
	drops, err := x.c.pendingDeletes(ctx, in.IDs)
	if err != nil {
		return err
	}
	rows, err := x.c.pgRows(ctx, "SELECT stream, key, t0, t1, filter FROM _log_chunks WHERE stream = ANY(?) AND t1 >= ? AND t0 < ?", in.IDs, in.From, in.To)
	if err != nil {
		return err
	}
	h := &sourceHeap{backward: in.Backward}
	streams := map[int64]*logStream{}
	var keys []string
	for rows.Next() {
		var id, t0, t1 int64
		var key string
		var filter []byte
		if err := rows.Scan(&id, &key, &t0, &t1, &filter); err != nil {
			rows.Close()
			return err
		}
		if !in.want().may(filter) {
			continue
		}
		if streams[id] == nil {
			streams[id] = &logStream{id: id}
		}
		keys = append(keys, key)
		src := &lineSource{s: streams[id], chunk: int64(len(keys)), key: t0}
		if in.Backward {
			src.key = t1
		}
		heap.Push(h, src)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var batch []wireLine
	for h.Len() > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		src := heap.Pop(h).(*lineSource)
		if src.chunk != 0 { // its turn: read it, then it takes its place by its first line
			data, err := x.ls.objectData(ctx, keys[src.chunk-1])
			if errors.Is(err, errNoObject) {
				continue // deleted meanwhile by retention or a delete
			} else if err != nil {
				return err
			}
			entries, err := decodeChunk(data) // oldest first
			if err != nil {
				return err
			}
			entries = slices.DeleteFunc(entries, func(e logEntry) bool {
				return e.ts < in.From || e.ts >= in.To || drops.drop(src.s.id, &e)
			})
			if len(entries) == 0 {
				continue
			}
			if in.Backward {
				slices.Reverse(entries)
			}
			src.chunk, src.entries, src.i, src.key = 0, entries, 0, entries[0].ts
			heap.Push(h, src)
			continue
		}
		e := &src.entries[src.i]
		if batch = append(batch, wireLine{src.s.id, e.ts, e.line, e.fields}); len(batch) >= 512 {
			if !emit(batch) {
				return nil
			}
			batch = nil // a new one: the reader keeps this
		}
		if src.i++; src.i < len(src.entries) {
			src.key = src.entries[src.i].ts
			heap.Push(h, src)
		}
	}
	if len(batch) > 0 {
		emit(batch)
	}
	return nil
}

// A pendingDelete is a delete not applied to the chunks yet.
type pendingDelete struct {
	from, to int64
	drop     func(line string) bool
}

// pendingDrops are the pending deletes of each stream.
type pendingDrops map[int64][]pendingDelete

func (p pendingDrops) drop(stream int64, e *logEntry) bool {
	for _, d := range p[stream] {
		if e.ts >= d.from && e.ts < d.to && d.drop(e.line) {
			return true
		}
	}
	return false
}

// pendingDeletes finds the deletes not applied yet that reach the streams.
func (c *logCluster) pendingDeletes(ctx context.Context, ids []int64) (pendingDrops, error) {
	type del struct {
		pendingDelete
		org   int64
		match func(map[string]string) bool
	}
	rows, err := c.pgRows(ctx, "SELECT org, query, t0, t1 FROM _log_deletes")
	if err != nil {
		return nil, err
	}
	var dels []del
	for rows.Next() {
		var d del
		var q string
		if err := rows.Scan(&d.org, &q, &d.from, &d.to); err != nil {
			rows.Close()
			return nil, err
		}
		if le, drop, err := deleteQuery(q); err == nil {
			d.match, d.drop = selectorMatch(le.Matchers), drop
			dels = append(dels, d)
		}
	}
	rows.Close()
	if len(dels) == 0 || rows.Err() != nil {
		return nil, rows.Err()
	}
	rows, err = c.pgRows(ctx, "SELECT id, org, labels FROM _log_streams WHERE id = ANY(?)", ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := pendingDrops{}
	for rows.Next() {
		var id, org int64
		var raw string
		if err := rows.Scan(&id, &org, &raw); err != nil {
			return nil, err
		}
		var labels map[string]string
		json.Unmarshal([]byte(raw), &labels)
		for _, d := range dels {
			if d.org == org && d.match(labels) {
				out[id] = append(out[id], d.pendingDelete)
			}
		}
	}
	return out, rows.Err()
}

func (sharedSource) tail(ctx context.Context, _ func(tailBatch) bool) error {
	<-ctx.Done() // new lines are in the ingesters' heads
	return nil
}

// stats sums each stream's chunks: owners upload, so each holds other lines. Chunks from before that, one per copy,
// each count until retention removes them.
func (x sharedSource) stats(ctx context.Context, ids []int64) ([][3]int64, error) {
	if err := x.c.tables(); err != nil {
		return nil, err
	}
	rows, err := x.c.pgRows(ctx, `SELECT stream, count(*), sum(lines)::bigint, sum(bytes)::bigint FROM _log_chunks
		WHERE stream = ANY(?) GROUP BY stream`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	got := map[int64][3]int64{}
	for rows.Next() {
		var id int64
		var v [3]int64
		if err := rows.Scan(&id, &v[0], &v[1], &v[2]); err != nil {
			return nil, err
		}
		got[id] = v
	}
	out := make([][3]int64, len(ids))
	for i, id := range ids {
		out[i] = got[id]
	}
	return out, rows.Err()
}

// delete records a delete: queriers drop its lines from now on, and the compact holder rewrites the chunks. It
// counts none of their lines, which are only counted as it applies them.
func (x sharedSource) delete(ctx context.Context, in deleteRequest) (int, error) {
	if _, _, err := deleteQuery(in.Query); err != nil {
		return 0, err
	}
	if err := x.c.tables(); err != nil {
		return 0, err
	}
	orgs := []int64{int64(in.Org)} // an organization admin's: their own organization's streams
	if in.Org <= 0 {               // the server's admins': every organization's
		orgs = []int64{1}
		rows, err := x.c.pgRows(ctx, "SELECT DISTINCT org FROM _log_streams WHERE org <> 1")
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var org int64
			rows.Scan(&org)
			orgs = append(orgs, org)
		}
		rows.Close()
	}
	for _, org := range orgs {
		if _, err := x.c.pgExec(ctx, "INSERT INTO _log_deletes (org, query, t0, t1) VALUES (?, ?, ?, ?)", org, in.Query, in.From, in.To); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

// ---- in the background

// sharedLoop does shared storage's background work: this instance's copy into it once storage is shared, its uploads
// every sharedEvery, and on the holder of the compact lease, deletes every sharedEvery and retention every sharedRetain.
func (c *logCluster) sharedLoop() {
	every := sharedEvery
	var retained time.Time
	for {
		ls := c.s.hub.logs.Load()
		switch {
		case ls == nil:
		case !c.shared():
			c.sh.tried = false
		default:
			if !c.sh.tried {
				c.sh.tried = true
				c.moveLogs(ls)
			}
			if err := c.uploadShared(ls); err != nil {
				c.complain("shared storage: %v", err)
			}
			now := time.Now()
			retain := now.Sub(retained) >= sharedRetain
			if retain && c.s.holds("compact") {
				retained = now
			}
			if err := c.compactShared(ls, now.Unix(), retain); err != nil {
				c.complain("shared storage: %v", err)
			}
			c.sh.looped.Add(1)
		}
		select {
		case <-c.s.ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// moveLogs copies this instance's chunks from local storage into shared storage, once, and logs it. Until they
// leave logs.sqlite, this instance answers for them too, and reads drop the repeats.
func (c *logCluster) moveLogs(ls *logStore) {
	n, err := c.copyLogs(ls)
	if err != nil {
		log.Printf("log store: copying this instance's chunks into shared storage: %v; it's tried again on the next start", err)
	} else if n >= 0 {
		log.Printf("log store: copied this instance's chunks into shared storage: %d chunks", n)
	}
}

// copyLogs does moveLogs' work under an advisory lock, so two starts of one instance never copy at once. It returns
// how many chunks it copied, or -1 if a row of _log_moved says it's done. The chunks leave logs.sqlite once all
// are in, under the writer's lock, so this instance's reads never miss them.
// shortcut: a delete made while it copies may miss chunks copied after the compact holder applied it; delete again
// once the copy is logged.
func (c *logCluster) copyLogs(ls *logStore) (int, error) {
	b := ls.obj.cur.Load()
	if b == nil {
		return 0, errors.New("object storage isn't set up")
	}
	if err := c.tables(); err != nil {
		return 0, err
	}
	ctx, name := c.s.ctx, c.s.cluster.name
	conn, err := c.s.pg.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	lock := "unidash_log_moved/" + name
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock(hashtext($1))", lock); err != nil {
		return 0, err
	}
	defer conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock(hashtext($1))", lock)
	var done bool
	if err := conn.QueryRowContext(ctx, pgQuery("SELECT EXISTS (SELECT 1 FROM _log_moved WHERE instance = ?)"), name).Scan(&done); err != nil || done {
		return -1, err
	}
	var after int64
	n := 0
	copyFrom := func() error { // the chunks after after, a hundred at a time
		for {
			rows, err := ls.sql.QueryContext(ctx, `SELECT c.id, c.t0, c.t1, c.lines, c.bytes, c.filter, s.id, s.org, s.feed, s.module, s.labels
				FROM chunks c JOIN streams s ON s.id = c.stream WHERE c.id > ? ORDER BY c.id LIMIT 100`, after)
			if err != nil {
				return err
			}
			type chunk struct {
				id, t0, t1, lines, bytes, stream, org int64
				filter                                []byte
				feed, module, labels                  string
			}
			var list []chunk
			for rows.Next() {
				var ch chunk
				if err := rows.Scan(&ch.id, &ch.t0, &ch.t1, &ch.lines, &ch.bytes, &ch.filter, &ch.stream, &ch.org, &ch.feed, &ch.module, &ch.labels); err != nil {
					rows.Close()
					return err
				}
				list = append(list, ch)
			}
			rows.Close()
			if len(list) == 0 {
				return rows.Err()
			}
			ids := map[int64]int64{} // local stream → index stream; asked again each hundred, which keeps them seen
			for _, ch := range list {
				after = ch.id
				data, err := ls.chunkData(ctx, ch.id)
				if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errNoObject) {
					continue // deleted meanwhile
				} else if err != nil {
					return err
				}
				if ch.t1 < time.Now().Add(-recompactAfter).UnixNano() { // behind the bucket's recompaction (chunkcodec.go)
					if d, changed, err := deflated(data); err == nil && changed {
						data = d
					}
				}
				id := ids[ch.stream]
				if id == 0 {
					if id, err = c.streamID(ctx, ch.org, ch.feed, ch.module, ch.labels); err != nil {
						return err
					}
					ids[ch.stream] = id
				}
				key := c.sharedKey(b, ch.org, id, ch.t0, data)
				var have bool // copied by a try that failed later
				if err := c.pgRow(ctx, "SELECT EXISTS (SELECT 1 FROM _log_chunks WHERE key = ?)", key).Scan(&have); err != nil {
					return err
				} else if have {
					continue
				}
				if err := b.store.put(ctx, key, data); err != nil {
					return fmt.Errorf("uploading a chunk: %w", err)
				}
				if _, err := c.pgExec(ctx, "INSERT INTO _log_chunks (stream, key, t0, t1, lines, bytes, filter, writer) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
					id, key, ch.t0, ch.t1, ch.lines, ch.bytes, ch.filter, name); err != nil {
					return err
				}
				if _, err := c.pgExec(ctx, sharedTimes, ch.t0, ch.t1, id); err != nil {
					return err
				}
				n++
			}
		}
	}
	if err := copyFrom(); err != nil {
		return n, err
	}
	// The last ones under the flushes' lock: a flush that began before storage was shared has written its chunk by
	// then, and later ones go to shared storage.
	ls.fmu.Lock()
	defer ls.fmu.Unlock()
	ls.wmu.Lock()
	defer ls.wmu.Unlock()
	err = copyFrom()
	if err == nil {
		_, err = c.pgExec(ctx, "INSERT INTO _log_moved (instance, t) VALUES (?, ?)", name, time.Now().Unix())
	}
	if err == nil {
		if _, err := ls.sql.ExecContext(ctx, "DELETE FROM chunks"); err != nil {
			log.Printf("log store: %v; the chunks copied into shared storage stay in logs.sqlite too", err)
		}
	}
	return n, err
}

// compactShared is the compact holder's work, at now (unix seconds): deletes, retention if retain, then deleting
// the objects whose rows went. It stops once the lease is lost, and the next holder goes on from there.
func (c *logCluster) compactShared(ls *logStore, now int64, retain bool) error {
	if !c.s.holds("compact") {
		return nil
	}
	b := ls.obj.cur.Load()
	if b == nil {
		return errors.New("object storage isn't set up")
	}
	if err := c.tables(); err != nil {
		return err
	}
	err := c.applyDeletes(ls, b)
	if err == nil && retain {
		err = c.retainShared(now)
	}
	if err == nil {
		err = c.deleteGone(b)
	}
	return err
}

// applyDeletes applies each delete to the chunks. Its row goes last, so queriers drop its lines until then.
func (c *logCluster) applyDeletes(ls *logStore, b *bucket) error {
	ctx := c.s.ctx
	rows, err := c.pgRows(ctx, "SELECT id, org, query, t0, t1 FROM _log_deletes ORDER BY id")
	if err != nil {
		return err
	}
	type del struct {
		id, org, from, to int64
		query             string
	}
	var dels []del
	for rows.Next() {
		var d del
		if err := rows.Scan(&d.id, &d.org, &d.query, &d.from, &d.to); err != nil {
			rows.Close()
			return err
		}
		dels = append(dels, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range dels {
		if le, drop, err := deleteQuery(d.query); err != nil { // it was checked when recorded: only a later change of LogQL
			log.Printf("log store: dropping the delete of %s from shared storage: %v", d.query, err)
		} else if err := c.deleteChunks(ctx, ls, b, d.org, selectorMatch(le.Matchers), d.from, d.to, drop); err != nil {
			return err
		}
		if !c.s.holds("compact") {
			return nil
		}
		if _, err := c.pgExec(ctx, "DELETE FROM _log_deletes WHERE id = ?", d.id); err != nil {
			return err
		}
		log.Printf("log store: applied the delete of %s to shared storage", d.query)
	}
	return nil
}

// deleteChunks removes the lines in [from, to) for which drop returns true from the chunks of the streams that
// match: a chunk is rewritten as a new object without them, or its row goes if none are left, and the old object
// goes to _log_gone. A row is changed only if it still has the key that was read.
func (c *logCluster) deleteChunks(ctx context.Context, ls *logStore, b *bucket, org int64, match func(map[string]string) bool, from, to int64, drop func(string) bool) error {
	rows, err := c.pgRows(ctx, "SELECT id, labels FROM _log_streams WHERE org = ?", org)
	if err != nil {
		return err
	}
	var streams []int64
	labelsOf := map[int64]map[string]string{}
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var labels map[string]string
		json.Unmarshal([]byte(raw), &labels)
		if match(labels) {
			streams = append(streams, id)
			labelsOf[id] = labels
		}
	}
	rows.Close()
	if len(streams) == 0 || rows.Err() != nil {
		return rows.Err()
	}
	rows, err = c.pgRows(ctx, "SELECT id, stream, key FROM _log_chunks WHERE stream = ANY(?) AND t1 >= ? AND t0 < ?", streams, from, to)
	if err != nil {
		return err
	}
	type chunk struct {
		id, stream int64
		key        string
	}
	var chunks []chunk
	for rows.Next() {
		var ch chunk
		if err := rows.Scan(&ch.id, &ch.stream, &ch.key); err != nil {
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
		keep := slices.DeleteFunc(slices.Clone(entries), func(e logEntry) bool { return e.ts >= from && e.ts < to && drop(e.line) })
		if len(keep) == len(entries) {
			continue
		}
		if len(keep) == 0 {
			_, err = c.pgExec(ctx, `WITH d AS (DELETE FROM _log_chunks WHERE id = ? AND key = ? RETURNING key)
				INSERT INTO _log_gone (key) SELECT DISTINCT key FROM d ON CONFLICT DO NOTHING`, ch.id, ch.key)
			if err != nil {
				return err
			}
			continue
		}
		data, err = encodeChunk(keep)
		if err != nil {
			return err
		}
		size := 0
		for i := range keep {
			size += keep[i].size()
		}
		key := c.sharedKey(b, org, ch.stream, keep[0].ts, data)
		if err := b.store.put(ctx, key, data); err != nil {
			return fmt.Errorf("uploading a chunk: %w", err)
		}
		// The old object goes once the row has the new one; if the row changed meanwhile, the new one goes.
		_, err = c.pgExec(ctx, `WITH u AS (UPDATE _log_chunks SET key = ?, t0 = ?, t1 = ?, lines = ?, bytes = ?, filter = ?
			WHERE id = ? AND key = ? RETURNING id)
			INSERT INTO _log_gone (key) SELECT CASE WHEN EXISTS (SELECT 1 FROM u) THEN ?8 ELSE ?1 END ON CONFLICT DO NOTHING`,
			key, keep[0].ts, keep[len(keep)-1].ts, len(keep), size, chunkFilter(labelsOf[ch.stream], keep), ch.id, ch.key)
		if err != nil {
			return err
		}
	}
	return nil
}

// retainShared deletes the chunks past their feed's time for their kind (log lines, spans, profiles) as its
// organization's settings say (unix seconds now; logsKeepIn, 0 = forever), then the streams left with no chunks that weren't flushed to for an hour.
// shortcut: the size limit under Rules applies to each instance's own disk, not to the bucket; add one for the
// bucket if anyone needs it.
func (c *logCluster) retainShared(now int64) error {
	ctx := c.s.ctx
	keep := c.s.logsKeepIn()
	rows, err := c.pgRows(ctx, "SELECT DISTINCT org, feed, module FROM _log_streams")
	if err != nil {
		return err
	}
	type feed struct {
		org          int64
		feed, module string
	}
	var feeds []feed
	for rows.Next() {
		var f feed
		if err := rows.Scan(&f.org, &f.feed, &f.module); err != nil {
			rows.Close()
			return err
		}
		feeds = append(feeds, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Streams a label rule picks keep their log lines for the rule's time instead of their feed's.
	streams := map[int64]streamInfo{}
	byLabels := c.s.logsKeepStreams()
	if byLabels != nil {
		rows, err := c.pgRows(ctx, "SELECT id, org, feed, labels FROM _log_streams")
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, org int64
			var st streamInfo
			var labels string
			if err := rows.Scan(&id, &org, &st.feed, &labels); err != nil {
				rows.Close()
				return err
			}
			st.org = int(org)
			json.Unmarshal([]byte(labels), &st.labels)
			streams[id] = st
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	picked := pickStreams(streams, byLabels)
	gone := func(where string, args ...any) error {
		_, err := c.pgExec(ctx, `WITH d AS (DELETE FROM _log_chunks WHERE `+where+`
			RETURNING key) INSERT INTO _log_gone (key) SELECT DISTINCT key FROM d ON CONFLICT DO NOTHING`, args...)
		return err
	}
	for _, f := range feeds {
		for _, kind := range streamKinds {
			if k := keep(int(f.org), f.feed, f.module, kind); k > 0 {
				cond, like := kindWhere(kind) // spanstore.go
				args := []any{(now - k) * 1e9, f.org, f.feed, like}
				if ids := picked.byFeed[orgFeed{orgID(int(f.org)), f.feed}]; kind == "" && len(ids) > 0 {
					cond += " AND id NOT IN (SELECT jsonb_array_elements_text(?::jsonb)::bigint)"
					args = append(args, idList(ids))
				}
				if err := gone("t1 < ? AND stream IN (SELECT id FROM _log_streams WHERE org = ? AND feed = ? AND "+cond+")", args...); err != nil {
					return err
				}
			}
		}
	}
	for k, ids := range picked.byKeep {
		if k > 0 {
			if err := gone("t1 < ? AND stream IN (SELECT jsonb_array_elements_text(?::jsonb)::bigint)", (now-k)*1e9, idList(ids)); err != nil {
				return err
			}
		}
	}
	// Each stream's first and last as its chunks have them now: retention, deletes and rewrites changed them.
	_, err = c.pgExec(ctx, `UPDATE _log_streams SET first = coalesce((SELECT min(t0) FROM _log_chunks WHERE stream = _log_streams.id), 0),
		last = coalesce((SELECT max(t1) FROM _log_chunks WHERE stream = _log_streams.id), 0)`)
	if err != nil {
		return err
	}
	_, err = c.pgExec(ctx, "DELETE FROM _log_streams WHERE seen < ? AND NOT EXISTS (SELECT 1 FROM _log_chunks WHERE stream = _log_streams.id)", now-3600)
	if err == nil { // an instance gone that long merges its held chunks again when it's back
		_, err = c.pgExec(ctx, "DELETE FROM _log_covered WHERE t < ?", now-86400)
	}
	return err
}

// deleteGone deletes the objects in _log_gone from the bucket, and from this instance's cache. Other instances'
// caches keep theirs until they're evicted, unread: no row has their keys any more.
func (c *logCluster) deleteGone(b *bucket) error {
	ctx := c.s.ctx
	for c.s.holds("compact") {
		rows, err := c.pgRows(ctx, "SELECT key FROM _log_gone LIMIT 100")
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var k string
			rows.Scan(&k)
			keys = append(keys, k)
		}
		rows.Close()
		if len(keys) == 0 {
			return rows.Err()
		}
		for _, k := range keys {
			if err := b.store.del(ctx, k); err != nil {
				return fmt.Errorf("deleting a chunk: %w", err)
			}
			b.cache.remove(k)
			if _, err := c.pgExec(ctx, "DELETE FROM _log_gone WHERE key = ?", k); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- switching back

// leaveSharedLogs says whether storage may go back to local: only once shared storage holds no chunks, as local
// storage wouldn't read them. The copies' marks and what uploads covered then go, so switching to shared again copies
// again, and held chunks stay as local ones.
func (s *Server) leaveSharedLogs() error {
	if s.pg == nil {
		return nil
	}
	if _, err := s.pg.Exec(sharedLogSchema); err != nil {
		return err
	}
	var n int64
	if err := s.pg.QueryRow(pgQuery("SELECT (SELECT count(*) FROM _log_chunks) + (SELECT count(*) FROM _log_gone)")).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%d log chunks are in shared storage, which local storage doesn't read: switch back once retention has emptied it", n)
	}
	_, err := s.pg.Exec(pgQuery("DELETE FROM _log_moved; DELETE FROM _log_covered"))
	return err
}
