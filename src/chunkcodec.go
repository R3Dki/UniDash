package unidash

// chunkcodec.go: the fast chunk format for recent lines (docs/benchmarks.md, bigger change 4). Reading chunks is most
// of a query's work, and Go's deflate reads these lines at about 420 MB/s a core; LZ4 reads them at about 3 GB/s, for
// about a third more disk. So a chunk whose newest line is younger than the rule Rules.LogFastFor, which most queries
// read, is LZ4, and an older one is deflate, as every chunk was before: the recompaction job (recompact,
// recompactShared) rewrites LZ4 chunks as deflate once they're older than that and a margin (recompactCutoff).
// Neither needs anything outside the chunk's bytes to be read, so object storage, shared storage, backups and
// snapshots carry both as they are.
//
// An LZ4 chunk is the byte chunkLZ4, then blocks of about chunkBlock bytes of lines. Each block is its raw length and
// compressed length (uvarints), its oldest and newest line's times (a varint, then a uvarint of the difference), then
// one LZ4 block (LZ4's block format, without a frame) of its lines as encodeChunk always laid them out: each one's time
// as a varint of its distance from the one before (the block's first from 0), then appendEntry. decodeChunkIn reads
// only the blocks with lines in its range. A chunk from before this format is deflate with no header: chunkLZ4's low
// bits say BFINAL 0, BTYPE 3, and deflate reserves block type 3, so no deflate stream starts with it.

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math"
	"math/bits"
	"slices"
	"sync"
	"time"
)

const (
	chunkLZ4     = 0x06             // an LZ4 chunk's first byte: BFINAL 0, BTYPE 3, which no deflate stream has
	chunkBlock   = 128 << 10        // raw bytes of lines a block holds before the next starts
	fastMargin   = 10 * time.Minute // LZ4 chunks are rewritten this long after the rule's time: flushes under way when the job looks finish first
	sharedMargin = time.Hour        // the margin with shared storage, where cluster members' clocks may be an hour apart
	markStart    = 25 * time.Hour   // a new mark is this long ago: before every LZ4 chunk with the rule at a day or less, and from before the rule (a day)
	lz4HashLog   = 14               // bits of the encoder's hash of 4 bytes
	lz4Chain     = 4                // earlier places with the same hash the encoder tries for a match
	lz4Window    = 1<<16 - 1        // the farthest back an LZ4 match reaches
	lz4MaxRatio  = 255              // LZ4 makes at most this many bytes of one: a corrupt length can't claim more
)

var (
	errDamagedChunk = errors.New("damaged chunk")
	errBadLZ4       = errors.New("bad LZ4 block")
)

// recompactSchema adds the table that holds the recompaction job's mark: every LZ4 chunk's newest line is at or after
// upto. A store without it has no LZ4 chunk, so the mark starts at markStart ago.
func recompactSchema(db *sql.DB) error {
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS recompacted (upto INTEGER NOT NULL)"); err != nil {
		return err
	}
	_, err := db.Exec("INSERT INTO recompacted (upto) SELECT ? WHERE NOT EXISTS (SELECT 1 FROM recompacted)", time.Now().Add(-markStart).UnixNano())
	return err
}

// fastSince is when a chunk's newest line must be at or after for the chunk to be written as LZ4 now.
func (ls *logStore) fastSince(now time.Time) int64 {
	if f := ls.rules.Load().LogFastFor; f > 0 {
		return now.Add(-time.Duration(f) * time.Second).UnixNano()
	}
	return math.MaxInt64 // never
}

// recompactCutoff is where the recompaction job rewrites LZ4 chunks up to: those whose newest line is before it.
func (ls *logStore) recompactCutoff(now time.Time, shared bool) int64 {
	margin := fastMargin
	if shared {
		margin = sharedMargin
	}
	return min(ls.fastSince(now), now.UnixNano()) - int64(margin)
}

// encodeChunkFast is encodeChunk's LZ4 format.
func encodeChunkFast(entries []logEntry) []byte {
	z := lz4Encoders.Get().(*lz4Encoder)
	defer lz4Encoders.Put(z)
	out := []byte{chunkLZ4}
	raw := z.raw[:0]
	var prev, lo, hi int64
	for i := range entries {
		e := &entries[i]
		if len(raw) == 0 {
			prev, lo, hi = 0, e.ts, e.ts
		}
		raw = binary.AppendVarint(raw, e.ts-prev)
		prev, lo, hi = e.ts, min(lo, e.ts), max(hi, e.ts)
		raw = appendEntry(raw, e)
		if len(raw) >= chunkBlock || i == len(entries)-1 {
			z.out = z.compress(z.out[:0], raw)
			out = binary.AppendUvarint(out, uint64(len(raw)))
			out = binary.AppendUvarint(out, uint64(len(z.out)))
			out = binary.AppendVarint(out, lo)
			out = binary.AppendUvarint(out, uint64(hi-lo))
			out = append(out, z.out...)
			raw = raw[:0]
		}
	}
	z.raw = raw
	if cap(raw) > 4*chunkBlock { // not kept for the odd huge line
		z.raw, z.out = nil, nil
	}
	return out
}

// Buffers for the blocks decodeChunkFastIn decompresses.
var fastBlocks = sync.Pool{New: func() any { return new([]byte) }}

// decodeChunkFastIn is decodeChunkIn for an LZ4 chunk: blocks with no line in [from, to) aren't decompressed.
func decodeChunkFastIn(data []byte, from, to int64) ([]logEntry, error) {
	buf := fastBlocks.Get().(*[]byte)
	defer func() {
		if cap(*buf) <= 8<<20 { // not the odd huge one
			fastBlocks.Put(buf)
		}
	}()
	var out []logEntry
	data = data[1:]
	ok := true
	uvarint := func() uint64 {
		v, k := binary.Uvarint(data)
		if k <= 0 {
			ok = false
			return 0
		}
		data = data[k:]
		return v
	}
	varint := func() int64 {
		v, k := binary.Varint(data)
		if k <= 0 {
			ok = false
			return 0
		}
		data = data[k:]
		return v
	}
	for len(data) > 0 {
		size, n, lo, span := uvarint(), uvarint(), varint(), uvarint() // in this order
		hi := int64(uint64(lo) + span)
		if !ok || n > uint64(len(data)) || size > n*lz4MaxRatio+16 || span > math.MaxInt64-uint64(lo) {
			return out, errDamagedChunk
		}
		block := data[:n]
		data = data[n:]
		if hi < from || lo >= to {
			continue
		}
		raw := slices.Grow((*buf)[:0], int(size))[:size]
		*buf = raw
		if lz4Decode(raw, block) != nil {
			return out, errDamagedChunk
		}
		var err error
		if out, err = chunkLines(out, raw, from, to); err != nil {
			return out, err
		}
	}
	return out, nil
}

// deflated returns an LZ4 chunk as deflate, and whether it was LZ4; other chunks come back as they are.
func deflated(data []byte) ([]byte, bool, error) {
	if len(data) == 0 || data[0] != chunkLZ4 {
		return data, false, nil
	}
	entries, err := decodeChunk(data)
	if err != nil {
		return nil, false, err
	}
	out, err := encodeChunkDeflate(entries)
	return out, err == nil, err
}

// ---- LZ4's block format

// An lz4Encoder holds what compressing a block needs, to use again: a hash table of the last place each hash of 4
// bytes was seen, and for each place within the window the one before with the same hash.
type lz4Encoder struct {
	table    [1 << lz4HashLog]int32 // place + 1; 0 is none
	chain    [lz4Window + 1]int32   // by place & lz4Window
	raw, out []byte
}

var lz4Encoders = sync.Pool{New: func() any { return new(lz4Encoder) }}

func lz4Hash(v uint32) uint32 { return v * 2654435761 >> (32 - lz4HashLog) }

// compress appends src as one LZ4 block to dst. It tries lz4Chain earlier places for each match and takes the one a
// byte later when that's longer: on log lines a result 10% smaller than LZ4's fast mode, as quick to read, and about
// as quick to write as deflate (150 MB/s a core) instead of 2.5 times quicker. Deeper chains gain little more.
func (z *lz4Encoder) compress(dst, src []byte) []byte {
	clear(z.table[:])
	n, anchor := len(src), 0
	if n >= 13 { // LZ4's rules: the last match starts 12 bytes before the end at the latest, the last 5 are literals
		limit, end := n-12, n-5
		next := 0 // places before next are in the table
		for i := 0; i < limit; {
			for ; next < i; next++ {
				z.insert(src, next)
			}
			ml, ref := z.find(src, i, end)
			z.insert(src, i)
			next = i + 1
			if ml == 0 {
				i += 1 + (i-anchor)>>7 // try less often in a long stretch without matches
				continue
			}
			if i+1 < limit {
				if ml2, ref2 := z.find(src, i+1, end); ml2 > ml+1 {
					i, ml, ref = i+1, ml2, ref2
				}
			}
			for i > anchor && ref > 0 && src[i-1] == src[ref-1] {
				i, ref, ml = i-1, ref-1, ml+1
			}
			dst = lz4Sequence(dst, src[anchor:i], i-ref, ml)
			i += ml
			anchor = i
		}
	}
	return lz4Sequence(dst, src[anchor:], 0, 0)
}

func (z *lz4Encoder) insert(src []byte, i int) {
	h := lz4Hash(binary.LittleEndian.Uint32(src[i:]))
	z.chain[i&lz4Window] = z.table[h]
	z.table[h] = int32(i + 1)
}

// find returns the longest match for src[i:] that ends by end, and where it starts; 0 if there's none.
func (z *lz4Encoder) find(src []byte, i, end int) (best, at int) {
	v := binary.LittleEndian.Uint32(src[i:])
	ref := int(z.table[lz4Hash(v)]) - 1
	for tries := 0; ref >= 0 && i-ref <= lz4Window && tries < lz4Chain; tries++ {
		if binary.LittleEndian.Uint32(src[ref:]) == v && (best == 0 || src[ref+best] == src[i+best]) {
			if l := 4 + lz4MatchLen(src, i+4, ref+4, end); l > best {
				best, at = l, ref
			}
		}
		ref = int(z.chain[ref&lz4Window]) - 1
	}
	return best, at
}

// lz4MatchLen counts how many bytes from i (up to end) equal those from j.
func lz4MatchLen(src []byte, i, j, end int) int {
	n := 0
	for i+n+8 <= end {
		if x := binary.LittleEndian.Uint64(src[i+n:]) ^ binary.LittleEndian.Uint64(src[j+n:]); x != 0 {
			return n + bits.TrailingZeros64(x)>>3
		}
		n += 8
	}
	for i+n < end && src[i+n] == src[j+n] {
		n++
	}
	return n
}

// lz4Sequence appends literals and a match of ml bytes off back (none when off is 0: the block's last sequence).
func lz4Sequence(dst, lit []byte, off, ml int) []byte {
	tok := byte(min(len(lit), 15)) << 4
	if off > 0 {
		tok |= byte(min(ml-4, 15))
	}
	dst = append(dst, tok)
	if len(lit) >= 15 {
		dst = lz4Length(dst, len(lit)-15)
	}
	dst = append(dst, lit...)
	if off == 0 {
		return dst
	}
	dst = append(dst, byte(off), byte(off>>8))
	if ml-4 >= 15 {
		dst = lz4Length(dst, ml-4-15)
	}
	return dst
}

func lz4Length(dst []byte, n int) []byte {
	for ; n >= 255; n -= 255 {
		dst = append(dst, 255)
	}
	return append(dst, byte(n))
}

// lz4Decode decompresses the block src into dst, which must be exactly as long as what it holds.
func lz4Decode(dst, src []byte) error {
	d, s := 0, 0
	var ok bool
	for s < len(src) {
		tok := src[s]
		s++
		ll := int(tok >> 4)
		if ll == 15 {
			if ll, s, ok = lz4ReadLength(src, s, ll); !ok {
				return errBadLZ4
			}
		}
		if ll <= 16 && len(src)-s >= 16 && len(dst)-d >= 16 { // room to copy 16 bytes, whatever the length: faster
			binary.LittleEndian.PutUint64(dst[d:], binary.LittleEndian.Uint64(src[s:]))
			binary.LittleEndian.PutUint64(dst[d+8:], binary.LittleEndian.Uint64(src[s+8:]))
		} else {
			if ll > len(src)-s || ll > len(dst)-d {
				return errBadLZ4
			}
			copy(dst[d:], src[s:s+ll])
		}
		d, s = d+ll, s+ll
		if s == len(src) { // the last sequence has no match
			break
		}
		if len(src)-s < 2 {
			return errBadLZ4
		}
		off := int(src[s]) | int(src[s+1])<<8
		s += 2
		ml := int(tok & 15)
		if ml == 15 {
			if ml, s, ok = lz4ReadLength(src, s, ml); !ok {
				return errBadLZ4
			}
		}
		ml += 4
		if off == 0 || off > d || ml > len(dst)-d {
			return errBadLZ4
		}
		m := d - off
		switch {
		case off >= 8 && ml <= 16 && len(dst)-d >= 16: // the second 8 may read what the first wrote, as they should
			binary.LittleEndian.PutUint64(dst[d:], binary.LittleEndian.Uint64(dst[m:]))
			binary.LittleEndian.PutUint64(dst[d+8:], binary.LittleEndian.Uint64(dst[m+8:]))
		case off >= ml:
			copy(dst[d:d+ml], dst[m:])
		default: // overlapping: the bytes repeat every off, so copy what's there, twice as much each time
			for k := 0; k < ml; {
				k += copy(dst[d+k:d+ml], dst[m:d+k])
			}
		}
		d += ml
	}
	if d != len(dst) {
		return errBadLZ4
	}
	return nil
}

// lz4ReadLength adds to n the bytes from src[s] on while they're 255, and the one after.
func lz4ReadLength(src []byte, s, n int) (int, int, bool) {
	for s < len(src) {
		b := src[s]
		s++
		n += int(b)
		if b != 255 {
			return n, s, true
		}
	}
	return 0, s, false
}

// ---- the recompaction job

// recompactChunks rewrites LZ4 chunks recompactAfter old as deflate: this store's own, alone or in a cluster with
// local storage; with shared storage, the bucket's, on the holder of the compact lease.
func (s *Server) recompactChunks(ls *logStore, now time.Time) {
	var err error
	if c := ls.cluster; c != nil && c.shared() {
		err = c.recompactShared(ls, now)
	} else {
		err = ls.recompact(s.ctx, now)
	}
	if err != nil {
		log.Printf("log store: recompacting chunks: %v", err)
	}
}

// recompact rewrites this store's LZ4 chunks whose newest line is between the mark and the cutoff, then moves the mark
// there. encodeChunk writes LZ4 only for chunks newer than the rule's time, so none is ever behind the mark: when the
// rule grows, the mark moves back to the cutoff. A chunk is rewritten only if it's still as it was read; chunks in
// the bucket went there as deflate (moveChunk).
func (ls *logStore) recompact(ctx context.Context, now time.Time) error {
	var upto int64
	if err := ls.sql.QueryRowContext(ctx, "SELECT upto FROM recompacted").Scan(&upto); err != nil {
		return err
	}
	cutoff := ls.recompactCutoff(now, false)
	upto = min(upto, cutoff)
	type chunk struct{ id, t1 int64 }
	for last := (chunk{-1, upto}); last.t1 < cutoff; {
		rows, err := ls.sql.QueryContext(ctx, "SELECT id, t1 FROM chunks WHERE key IS NULL AND (t1, id) > (?, ?) AND t1 < ? ORDER BY t1, id LIMIT 100",
			last.t1, last.id, cutoff)
		if err != nil {
			return err
		}
		var list []chunk
		for rows.Next() {
			var c chunk
			if err := rows.Scan(&c.id, &c.t1); err != nil {
				rows.Close()
				return err
			}
			list = append(list, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(list) == 0 {
			break
		}
		last = list[len(list)-1]
		for _, c := range list {
			var data []byte
			err := ls.sql.QueryRowContext(ctx, "SELECT data FROM chunks WHERE id = ? AND key IS NULL", c.id).Scan(&data)
			if errors.Is(err, sql.ErrNoRows) {
				continue // deleted or moved meanwhile
			} else if err != nil {
				return err
			}
			out, changed, err := deflated(data)
			if err != nil { // left as it is: queries report it
				log.Printf("log store: chunk %d: %v", c.id, err)
				continue
			}
			if changed {
				if _, err := ls.sql.ExecContext(ctx, "UPDATE chunks SET data = ? WHERE id = ? AND key IS NULL AND data = ?", out, c.id, data); err != nil {
					return err
				}
			}
		}
	}
	_, err := ls.sql.ExecContext(ctx, "UPDATE recompacted SET upto = ?", cutoff)
	return err
}

// recompactShared is recompact for shared storage's chunks, on the compact lease holder: a chunk is rewritten as a new
// object, as deleteChunks does, and the old one goes. It stops once the lease is lost; the next holder starts again
// from the mark (one whose clock is behind looks at a little again).
func (c *logCluster) recompactShared(ls *logStore, now time.Time) error {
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
	ctx := c.s.ctx
	var upto int64
	if err := c.pgRow(ctx, "SELECT upto FROM _log_recompacted").Scan(&upto); err != nil {
		return err
	}
	cutoff := ls.recompactCutoff(now, true)
	upto = min(upto, cutoff)
	type chunk struct {
		id, t0, t1, stream, org int64
		key                     string
	}
	for last := (chunk{id: -1, t1: upto}); last.t1 < cutoff; {
		rows, err := c.pgRows(ctx, `SELECT c.id, c.t0, c.t1, c.stream, s.org, c.key FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream
			WHERE (c.t1, c.id) > (?, ?) AND c.t1 < ? ORDER BY c.t1, c.id LIMIT 100`, last.t1, last.id, cutoff)
		if err != nil {
			return err
		}
		var list []chunk
		for rows.Next() {
			var ch chunk
			if err := rows.Scan(&ch.id, &ch.t0, &ch.t1, &ch.stream, &ch.org, &ch.key); err != nil {
				rows.Close()
				return err
			}
			list = append(list, ch)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(list) == 0 {
			break
		}
		last = list[len(list)-1]
		for _, ch := range list {
			if !c.s.holds("compact") {
				return nil
			}
			data, err := ls.objectData(ctx, ch.key)
			if errors.Is(err, errNoObject) {
				continue
			} else if err != nil {
				return err
			}
			out, changed, err := deflated(data)
			if err != nil {
				log.Printf("log store: shared chunk %s: %v", ch.key, err)
				continue
			}
			if !changed {
				continue
			}
			key := c.sharedKey(b, ch.org, ch.stream, ch.t0, out)
			if err := b.store.put(ctx, key, out); err != nil {
				return fmt.Errorf("uploading a chunk: %w", err)
			}
			// The old object goes once the row has the new one; if the row changed meanwhile, the new one goes.
			_, err = c.pgExec(ctx, `WITH u AS (UPDATE _log_chunks SET key = ? WHERE id = ? AND key = ? RETURNING id)
				INSERT INTO _log_gone (key) SELECT CASE WHEN EXISTS (SELECT 1 FROM u) THEN ?3 ELSE ?1 END ON CONFLICT DO NOTHING`,
				key, ch.id, ch.key)
			if err != nil {
				return err
			}
		}
	}
	_, err := c.pgExec(ctx, "UPDATE _log_recompacted SET upto = ?", cutoff)
	return err
}
