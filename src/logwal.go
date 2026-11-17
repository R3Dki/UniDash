package unidash

// logwal.go: the log store's write-ahead log (logstore.go), for "safe" durability. New lines go to memory (their
// streams' heads, where queries read them) and are appended to the log a batch at a time, with one fsync for every
// push waiting on the batch; a push is answered once its batch is synced. Heads become chunks in logs.sqlite as
// before; the log only matters after a crash, when it's read back on start. With "fast" durability nothing is
// written to it.
//
// The log is a folder next to logs.sqlite, logs.wal, of segment files numbered in order (0000000001, …). A segment is
// closed once it passes walSegment bytes (a record is never split) and a new one starts. A segment starts with
// walMagic, then records:
//
//	length  uint32, little endian: the payload's
//	sum     uint32, little endian: CRC-32C of the length's 4 bytes and the payload
//	payload items, each a type byte and its fields:
//	  's' a stream:  uvarint id, uvarint org, then feed, module and labels (JSON), each a uvarint length and bytes
//	  'l' a line:    uvarint stream id, uvarint seq, varint time (unix ns), then the line as appendEntry writes it
//	  'd' a delete:  uvarint seq of a line deleted since (deleteLines)
//
// A stream's record comes before its first line in a run, so lines of a stream whose row in logs.sqlite a power cut
// lost (it isn't synced there) still have their labels. A closed segment goes once every line in it is in a chunk
// (or deleted) and logs.sqlite has those chunks on disk (trimWAL). One quiet stream's line would keep every segment
// after it, so past a size the lines still in heads are written again at the end (carried) and the oldest segments go.
//
// Read back on start: a record cut short or with a bad checksum in the last segment is where a crash stopped
// writing (its pushes weren't answered); the rest of the file is cut off. In an older segment it's damage: logged
// loudly, and the rest of that segment is skipped. Lines a chunk already holds (each stream's chunked seq, saved
// with its chunks), deleted ones, and a line read twice (carried, then a crash before the old segment went) are
// left out.

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const walMagic = "UDLOGv1\n"

var (
	walSegment int64 = 8 << 20  // the size past which a segment is closed and the next record starts a new one
	walMin     int64 = 64 << 20 // the log carries lines past twice the memory for recent lines, or this if more
	walSync          = (*os.File).Sync
)

var walTable = crc32.MakeTable(crc32.Castagnoli)

type logWAL struct {
	dir  string
	mu   sync.Mutex // one writer at a time: the committer, carry, drop
	segs []walSeg   // oldest first; the last is open for appending while f isn't nil
	f    *os.File
	buf  []byte
}

type walSeg struct {
	num  int
	last int64 // the newest seq of a line in it; 0: none
	size int64
}

// walDir is the log's folder for the store at path.
func walDir(path string) string { return strings.TrimSuffix(path, ".sqlite") + ".wal" }

// openWAL lists the log's segments in dir (there may be none, or no folder). Records go to a new segment.
func openWAL(dir string) (*logWAL, error) {
	w := &logWAL{dir: dir}
	ents, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > 0 {
			w.segs = append(w.segs, walSeg{num: n})
		}
	}
	slices.SortFunc(w.segs, func(a, b walSeg) int { return cmp.Compare(a.num, b.num) })
	return w, nil
}

func (w *logWAL) name(num int) string { return filepath.Join(w.dir, fmt.Sprintf("%010d", num)) }

func walSum(n, payload []byte) uint32 {
	return crc32.Update(crc32.Checksum(n, walTable), walTable, payload)
}

// A walItem is one item of a record, read back.
type walItem struct {
	kind   byte
	stream *logStream // 's'
	id     int64      // 'l': its stream
	e      logEntry   // 'l'; 'd': only seq
}

// replay reads the log back, oldest first, handing each item to stream, line or gone, and notes each segment's size
// and newest seq. See the top of the file for what it does with records cut short or damaged.
func (w *logWAL) replay(stream func(s *logStream), line func(id int64, e logEntry), gone func(seq int64)) {
	for i := 0; i < len(w.segs); i++ {
		sg := &w.segs[i]
		name := w.name(sg.num)
		b, err := os.ReadFile(name)
		if err != nil {
			log.Printf("log store: LINES MAY BE LOST: the log's %s can't be read: %v", name, err)
			continue
		}
		off, err := sg.read(b, func(it walItem) {
			switch it.kind {
			case 's':
				stream(it.stream)
			case 'l':
				line(it.id, it.e)
			case 'd':
				gone(it.e.seq)
			}
		})
		if err == nil {
			continue
		}
		if i < len(w.segs)-1 {
			log.Printf("log store: LINES MAY BE LOST: the log's %s is damaged at byte %d (%v): the %d bytes after it are skipped", name, off, err, len(b)-off)
			continue
		}
		// The last segment: where a crash stopped writing. The rest is cut off, so the file reads whole from now on.
		log.Printf("log store: the log's %s ends in a record not written whole (%v): %d bytes dropped", name, err, len(b)-off)
		if off <= len(walMagic) {
			err = os.Remove(name)
			w.segs = w.segs[:i]
		} else {
			err = os.Truncate(name, int64(off))
		}
		if err != nil {
			log.Printf("log store: %v", err)
		}
	}
}

// read reads a segment's records, handing their items to fn a record at a time, and returns how far it read whole:
// to the end, or to the first record cut short or damaged, with why.
func (sg *walSeg) read(b []byte, fn func(walItem)) (int, error) {
	if len(b) < len(walMagic) || string(b[:len(walMagic)]) != walMagic {
		return 0, errors.New("not a log segment")
	}
	off := len(walMagic)
	sg.size = int64(off)
	var items []walItem
	for off < len(b) {
		if len(b)-off < 8 {
			return off, errors.New("a record cut short")
		}
		n := binary.LittleEndian.Uint32(b[off:])
		if uint64(n) > uint64(len(b)-off-8) {
			return off, errors.New("a record cut short")
		}
		payload := b[off+8 : off+8+int(n)]
		if walSum(b[off:off+4], payload) != binary.LittleEndian.Uint32(b[off+4:]) {
			return off, errors.New("a bad checksum")
		}
		var err error
		if items, err = walItems(payload, items[:0]); err != nil {
			return off, err
		}
		for _, it := range items { // a record is all or nothing
			if it.kind == 'l' {
				sg.last = max(sg.last, it.e.seq)
			}
			fn(it)
		}
		off += 8 + int(n)
		sg.size = int64(off)
	}
	return off, nil
}

// walItems decodes a record's payload.
func walItems(p []byte, out []walItem) ([]walItem, error) {
	bad := errors.New("a damaged record")
	uv := func() uint64 {
		v, k := binary.Uvarint(p)
		if k <= 0 {
			p = nil
			return 0
		}
		p = p[k:]
		return v
	}
	for len(p) > 0 {
		kind := p[0]
		p = p[1:]
		switch kind {
		case 's':
			s := &logStream{seen: map[uint64]bool{}}
			s.id, s.org = int64(uv()), int(uv())
			feed, rest, ok1 := takeBytes(p)
			module, rest, ok2 := takeBytes(rest)
			labels, rest, ok3 := takeBytes(rest)
			if p == nil || !ok1 || !ok2 || !ok3 || json.Unmarshal(labels, &s.labels) != nil {
				return out, bad
			}
			s.feed, s.module, p = string(feed), string(module), rest
			out = append(out, walItem{kind: kind, stream: s})
		case 'l':
			it := walItem{kind: kind, id: int64(uv())}
			it.e.seq = int64(uv())
			ts, k := binary.Varint(p)
			if p == nil || k <= 0 {
				return out, bad
			}
			it.e.ts, p = ts, p[k:]
			line, rest, ok1 := takeBytes(p)
			fields, rest, ok2 := takeBytes(rest)
			if !ok1 || !ok2 {
				return out, bad
			}
			it.e.line, p = string(line), rest
			if len(fields) > 0 {
				it.e.fields = slices.Clone(fields)
			}
			out = append(out, it)
		case 'd':
			it := walItem{kind: kind}
			if it.e.seq = int64(uv()); p == nil {
				return out, bad
			}
			out = append(out, it)
		default:
			return out, bad
		}
	}
	return out, nil
}

func appendWALStream(b []byte, s *logStream) []byte {
	labels, _ := json.Marshal(s.labels)
	b = append(b, 's')
	b = binary.AppendUvarint(b, uint64(s.id))
	b = binary.AppendUvarint(b, uint64(orgID(s.org)))
	for _, v := range []string{s.feed, s.module, string(labels)} {
		b = binary.AppendUvarint(b, uint64(len(v)))
		b = append(b, v...)
	}
	return b
}

func appendWALLine(b []byte, id int64, e *logEntry) []byte {
	b = append(b, 'l')
	b = binary.AppendUvarint(b, uint64(id))
	b = binary.AppendUvarint(b, uint64(e.seq))
	b = binary.AppendVarint(b, e.ts)
	return appendEntry(b, e)
}

// write appends rows as one record and returns once it's on disk: lines (each stream's record first, the first time
// this run) and deletes. Rows with noWrite (durability "fast") aren't written.
func (w *logWAL) write(rows []walRow) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := append(w.buf[:0], make([]byte, 8)...)
	var last int64
	var fresh []*logStream // streams whose record this one carries
	lines := false
	for _, r := range rows {
		switch {
		case r.gone != nil:
			for _, seq := range r.gone {
				b = binary.AppendUvarint(append(b, 'd'), uint64(seq))
			}
		case !r.noWrite:
			if !r.s.logged {
				b = appendWALStream(b, r.s)
				r.s.logged = true
				fresh = append(fresh, r.s)
			}
			b = appendWALLine(b, r.s.id, &r.e)
			last, lines = max(last, r.e.seq), true
		}
	}
	if len(b) == 8 || !lines && len(w.segs) == 0 { // nothing to write, or deletes of lines never written
		w.buf = b[:0]
		return nil
	}
	err := w.append(b, last)
	if err != nil {
		for _, s := range fresh { // their records go with the rows when they're written again
			s.logged = false
		}
	}
	return err
}

// carry writes lines again at the end of the log, each stream's record before its lines, in records of up to
// walSegment bytes, for the segments they're in to go (trimWAL), or the head table's lines (from a version before
// the log) to be in it. rows come stream by stream.
func (w *logWAL) carry(rows []walRow) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := make([]byte, 8, 64<<10)
	var last int64
	var prev *logStream
	for i, r := range rows {
		if r.s != prev {
			b, prev = appendWALStream(b, r.s), r.s
		}
		b = appendWALLine(b, r.s.id, &r.e)
		last = max(last, r.e.seq)
		if int64(len(b)) >= walSegment || i == len(rows)-1 {
			if err := w.append(b, last); err != nil {
				return err
			}
			b, last, prev = make([]byte, 8, 64<<10), 0, nil
		}
	}
	return nil
}

// append writes a record (b with 8 bytes left at the front for its header) to the open segment, starting one if
// there's none, and syncs it. last is the newest seq of a line in it. The caller holds mu.
func (w *logWAL) append(b []byte, last int64) error {
	binary.LittleEndian.PutUint32(b, uint32(len(b)-8))
	binary.LittleEndian.PutUint32(b[4:], walSum(b[:4], b[8:]))
	if w.f == nil {
		if err := w.create(); err != nil {
			return err
		}
	}
	sg := &w.segs[len(w.segs)-1]
	_, err := w.f.Write(b)
	if err == nil {
		err = walSync(w.f)
	}
	if err != nil {
		// Not on disk, or not known to be: cut off, as the rows are written again. A segment that can't be cut
		// is closed with it (reading back keeps a line read twice once), and the next record starts a new one.
		if w.f.Truncate(sg.size) != nil {
			w.f.Close()
			w.f = nil
			sg.size += int64(len(b))
			sg.last = max(sg.last, last)
		}
		return err
	}
	sg.size += int64(len(b))
	sg.last = max(sg.last, last)
	if sg.size >= walSegment {
		w.f.Close()
		w.f = nil
	}
	w.buf = b[:0]
	return nil
}

// create starts the next segment, its name on disk before any record in it is. The caller holds mu.
func (w *logWAL) create() error {
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		return err
	}
	num := 1
	if len(w.segs) > 0 {
		num = w.segs[len(w.segs)-1].num + 1
	}
	f, err := os.OpenFile(w.name(num), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(walMagic); err == nil {
		if err = f.Sync(); err == nil {
			err = syncDir(w.dir)
		}
	}
	if err != nil {
		f.Close()
		os.Remove(w.name(num))
		return err
	}
	w.f = f
	w.segs = append(w.segs, walSeg{num: num, size: int64(len(walMagic))})
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// closedSegs is how many segments are closed: all but an open one.
func (w *logWAL) closedSegs() int {
	if w.f != nil {
		return len(w.segs) - 1
	}
	return len(w.segs)
}

// removable is how many of the oldest closed segments hold no line newer than upTo.
func (w *logWAL) removable(upTo int64) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for n < w.closedSegs() && w.segs[n].last <= upTo {
		n++
	}
	return n
}

// over says which of the oldest closed segments to carry while those after the first n add up to more than limit:
// as many (n or more) as leave half of it, and the newest seq of a line in them.
func (w *logWAL) over(n int, limit int64) (k int, cut int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var size int64
	for _, sg := range w.segs[n:w.closedSegs()] {
		size += sg.size
	}
	if size <= limit {
		return n, 0
	}
	for k = n; k < w.closedSegs() && size > limit/2; k++ {
		size -= w.segs[k].size
	}
	for _, sg := range w.segs[:k] {
		cut = max(cut, sg.last)
	}
	return k, cut
}

// drop removes the n oldest segments, which must be closed.
func (w *logWAL) drop(n int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var errs []error
	for _, sg := range w.segs[:n] {
		if err := os.Remove(w.name(sg.num)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	w.segs = slices.Delete(w.segs, 0, n)
	syncDir(w.dir)
	return errors.Join(errs...)
}

// size is the bytes of the log's segments.
func (w *logWAL) size() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	var n int64
	for _, sg := range w.segs {
		n += sg.size
	}
	return n
}

// close closes the open segment; with all (every line is in a chunk), the log's files go.
func (w *logWAL) close(all bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		w.f.Close()
		w.f = nil
	}
	if all {
		if err := os.RemoveAll(w.dir); err != nil {
			log.Printf("log store: %v", err)
		}
		w.segs = nil
	}
}
