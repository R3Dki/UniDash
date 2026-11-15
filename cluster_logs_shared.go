package main

// Logs in cluster mode with shared storage (plan item 74; docs/cluster.md, Storage modes). Chunks are objects in
// the bucket and their index is in PostgreSQL, so a querier reads every flushed line without asking the ingesters,
// which answer for their heads only. Writing is as in local storage (cluster_logs.go) until a head flushes:
// saveChunk then hands the chunk to saveShared instead of keeping it in logs.sqlite.
//
//   - _log_streams: each stream, by organization and a hash of its labels.
//   - _log_chunks: each chunk's stream, object key, t0, t1, lines, bytes, token filter (none yet, as in logs.sqlite)
//     and the instance that wrote it.
//   - _log_deletes: deletes not applied to the chunks yet. Queriers drop their lines meanwhile; the holder of the
//     compact lease rewrites or drops the chunks, then the row.
//   - _log_gone: keys of objects whose rows went, which the compact holder deletes from the bucket.
//   - _log_moved: the instances whose chunks from local storage are copied in.
//
// Each replica of a stream flushes its own chunk, so a line is in up to replicas chunks, and reads drop the repeats.
// shortcut: the bucket and the index so hold every line replicas times; merge a stream's chunks from different
// writers on the compact holder if that costs too much.

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const sharedName = "*shared" // the index's name among logSources: no member can have it

var (
	sharedEvery  = 5 * time.Second  // how often the compact holder applies deletes
	sharedRetain = 10 * time.Minute // and retention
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
CREATE TABLE IF NOT EXISTS _log_deletes (id INTEGER PRIMARY KEY, org INTEGER NOT NULL, query TEXT NOT NULL, t0 INTEGER NOT NULL,
	t1 INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS _log_gone (key TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS _log_moved (instance TEXT PRIMARY KEY, t INTEGER NOT NULL);
`)

// sharedLogs is a logCluster's side of shared storage.
type sharedLogs struct {
	made  atomic.Bool // the index's tables exist
	tried bool        // this instance's copy was tried since storage became shared; only sharedLoop uses it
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

// ---- writing

// saveShared is saveChunk in shared storage: the chunk goes to the bucket and the disk cache, its row to the index,
// and its lines leave the head table. The caller holds the store's wmu.
// shortcut: uploads one chunk at a time under the writer's lock, so a slow bucket holds up head writes and reads of
// this instance's heads; upload outside it, keeping the lines in the head until indexed, if flushes fall behind.
func (c *logCluster) saveShared(ls *logStore, stream, t0, t1 int64, lines, size int, data []byte, maxSeq int64) error {
	b := ls.obj.cur.Load()
	if b == nil {
		return errors.New("shared storage keeps chunks in object storage, which isn't set up")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute) // a clean stop flushes after the server's context ended
	defer cancel()
	var org, id int64
	var feed, module, labels string
	err := ls.sql.QueryRowContext(ctx, "SELECT org, feed, module, labels FROM streams WHERE id = ?", stream).Scan(&org, &feed, &module, &labels)
	if err == nil {
		err = c.tables()
	}
	if err == nil {
		id, err = c.streamID(ctx, org, feed, module, labels)
	}
	if err != nil {
		return err
	}
	key := c.sharedKey(b, org, id, t0, data)
	if err := b.store.put(ctx, key, data); err != nil {
		ls.obj.failures.Add(1)
		return fmt.Errorf("uploading a chunk: %w", err)
	}
	ls.obj.uploads.Add(1)
	ls.obj.uploadBytes.Add(int64(len(data)))
	b.cache.put(key, data)
	// shortcut: an object whose row then isn't added stays in the bucket unused; list the bucket against the index
	// to find such objects if they add up.
	if _, err := c.pgExec(ctx, "INSERT INTO _log_chunks (stream, key, t0, t1, lines, bytes, writer) VALUES (?, ?, ?, ?, ?, ?, ?)",
		id, key, t0, t1, lines, size, c.s.cluster.name); err != nil {
		return err
	}
	if _, err := ls.sql.ExecContext(ctx, "DELETE FROM head WHERE stream = ? AND seq <= ?", stream, maxSeq); err != nil {
		log.Printf("log store: %v; the lines are in shared storage, and come again as repeats after a restart", err)
	}
	return nil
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
	rows, err := x.c.pgRows(ctx, "SELECT id, org, labels FROM _log_streams")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []wireStream
	for rows.Next() {
		var w wireStream
		var labels string
		if err := rows.Scan(&w.ID, &w.Org, &labels); err != nil { // each organization's apart (orgs.go)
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
	rows, err := x.c.pgRows(ctx, "SELECT stream, key, t0, t1 FROM _log_chunks WHERE stream = ANY(?) AND t1 >= ? AND t0 < ?", in.IDs, in.From, in.To)
	if err != nil {
		return err
	}
	h := &sourceHeap{backward: in.Backward}
	streams := map[int64]*logStream{}
	var keys []string
	for rows.Next() {
		var id, t0, t1 int64
		var key string
		if err := rows.Scan(&id, &key, &t0, &t1); err != nil {
			rows.Close()
			return err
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

// stats counts the most one writer's chunks hold of each stream, as chunkStats takes the most one ingester holds:
// replicas' chunks hold the same lines.
func (x sharedSource) stats(ctx context.Context, ids []int64) ([][3]int64, error) {
	if err := x.c.tables(); err != nil {
		return nil, err
	}
	rows, err := x.c.pgRows(ctx, `SELECT stream, count(*), sum(lines)::bigint, sum(bytes)::bigint FROM _log_chunks
		WHERE stream = ANY(?) GROUP BY stream, writer`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	best := map[int64][3]int64{}
	for rows.Next() {
		var id int64
		var v [3]int64
		if err := rows.Scan(&id, &v[0], &v[1], &v[2]); err != nil {
			return nil, err
		}
		if v[1] >= best[id][1] {
			best[id] = v
		}
	}
	out := make([][3]int64, len(ids))
	for i, id := range ids {
		out[i] = best[id]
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
	// For every organization's streams, as a delete here is (only the server's admins delete; orgs.go).
	orgs := []int64{1}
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
	for _, org := range orgs {
		if _, err := x.c.pgExec(ctx, "INSERT INTO _log_deletes (org, query, t0, t1) VALUES (?, ?, ?, ?)", org, in.Query, in.From, in.To); err != nil {
			return 0, err
		}
	}
	return 0, nil
}

// ---- in the background

// sharedLoop does shared storage's background work: this instance's copy into it once storage is shared, and on
// the holder of the compact lease, deletes every sharedEvery and retention every sharedRetain.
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
			now := time.Now()
			retain := now.Sub(retained) >= sharedRetain
			if retain && c.s.holds("compact") {
				retained = now
			}
			if err := c.compactShared(ls, now.Unix(), retain); err != nil {
				c.complain("shared storage: %v", err)
			}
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
			rows, err := ls.sql.QueryContext(ctx, `SELECT c.id, c.t0, c.t1, c.lines, c.bytes, s.id, s.org, s.feed, s.module, s.labels
				FROM chunks c JOIN streams s ON s.id = c.stream WHERE c.id > ? ORDER BY c.id LIMIT 100`, after)
			if err != nil {
				return err
			}
			type chunk struct {
				id, t0, t1, lines, bytes, stream, org int64
				feed, module, labels                  string
			}
			var list []chunk
			for rows.Next() {
				var ch chunk
				if err := rows.Scan(&ch.id, &ch.t0, &ch.t1, &ch.lines, &ch.bytes, &ch.stream, &ch.org, &ch.feed, &ch.module, &ch.labels); err != nil {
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
				if _, err := c.pgExec(ctx, "INSERT INTO _log_chunks (stream, key, t0, t1, lines, bytes, writer) VALUES (?, ?, ?, ?, ?, ?, ?)",
					id, key, ch.t0, ch.t1, ch.lines, ch.bytes, name); err != nil {
					return err
				}
				n++
			}
		}
	}
	if err := copyFrom(); err != nil {
		return n, err
	}
	// The last ones under the writer's lock: a flush that began before storage was shared has written its chunk by
	// then, and later ones go to shared storage.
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
		_, err = c.pgExec(ctx, `WITH u AS (UPDATE _log_chunks SET key = ?, t0 = ?, t1 = ?, lines = ?, bytes = ?, filter = NULL
			WHERE id = ? AND key = ? RETURNING id)
			INSERT INTO _log_gone (key) SELECT CASE WHEN EXISTS (SELECT 1 FROM u) THEN ?7 ELSE ?1 END ON CONFLICT DO NOTHING`,
			key, keep[0].ts, keep[len(keep)-1].ts, len(keep), size, ch.id, ch.key)
		if err != nil {
			return err
		}
	}
	return nil
}

// retainShared deletes the chunks past their feed's time (unix seconds now; logsKeep, 0 = forever), then the streams
// left with no chunks that weren't flushed to for an hour.
// shortcut: the size limit under Rules applies to each instance's own disk, not to the bucket; add one for the
// bucket if anyone needs it.
func (c *logCluster) retainShared(now int64) error {
	ctx := c.s.ctx
	keep := c.s.logsKeep(c.s.historySettings())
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
	for _, f := range feeds {
		if k := keep(f.feed, f.module); k > 0 {
			_, err := c.pgExec(ctx, `WITH d AS (DELETE FROM _log_chunks WHERE t1 < ? AND stream IN (SELECT id FROM _log_streams WHERE org = ? AND feed = ?)
				RETURNING key) INSERT INTO _log_gone (key) SELECT DISTINCT key FROM d ON CONFLICT DO NOTHING`, (now-k)*1e9, f.org, f.feed)
			if err != nil {
				return err
			}
		}
	}
	_, err = c.pgExec(ctx, "DELETE FROM _log_streams WHERE seen < ? AND NOT EXISTS (SELECT 1 FROM _log_chunks WHERE stream = _log_streams.id)", now-3600)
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
// storage wouldn't read them. The copies' marks then go, so switching to shared again copies again.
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
	_, err := s.pg.Exec(pgQuery("DELETE FROM _log_moved"))
	return err
}
