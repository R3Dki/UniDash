package unidash

// tailjournal.go: the spans waiting in the tail sampler (tailsample.go), on disk, so a crash doesn't lose them. Each
// batch of spans that comes in is a record appended to the journal, in gob. With the log store's "safe" durability
// it's synced before the sender is answered (one sync for every batch waiting on it); with "fast" it's written but not
// synced, so it outlives UniDash crashing but not the machine. A decision is a record too: at once for a dropped
// trace, and for a kept one once the store has saved its spans. Once the journal outgrows what waits, a new
// generation starts: a snapshot of what still waits, then the records after it; the older files go. On start, the
// last whole snapshot and the records after it are read back.

import (
	"bufio"
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// tailJournalMin is the size past which the journal starts a new generation, or past what waits if that's more.
var tailJournalMin int64 = 4 << 20

// A tailRecord is spans that came in, or traces decided.
type tailRecord struct {
	At           int64 // unix ns: when the spans came
	Org          int
	Feed, Module string
	Lines        []pushLine
	Spans        []spanMeta // of each line
	Decided      []string   // traces decided: their spans in the records before are done with
}

type tailJournal struct {
	dir      string
	gen      int          // of cur
	cur      *journalFile // nil until the first record
	rotating bool         // a snapshot is being written; the sampler's mu guards these
}

type journalFile struct {
	f    *os.File
	enc  *gob.Encoder // into buf, written out a record at a time; one per file, as gob sends its types once
	buf  bytes.Buffer
	size atomic.Int64 // bytes written

	smu    sync.Mutex
	synced int64
	closed bool
}

// A tailSnap is a trace's spans from one feed, for a snapshot: each line gets the trace's meta, which put makes the
// same trace of again.
type tailSnap struct {
	at           int64
	org          int
	feed, module string
	lines        []parsedLine
	meta         spanMeta
}

func (j *tailJournal) name(kind string, gen int) string {
	return filepath.Join(j.dir, fmt.Sprintf("%s-%08d", kind, gen))
}

// read reads back a journal's last whole snapshot and the records after it, in order, and notes its latest generation.
func (j *tailJournal) read() []tailRecord {
	ents, _ := os.ReadDir(j.dir)
	snap := 0
	var logs []int
	for _, e := range ents {
		kind, num, _ := strings.Cut(e.Name(), "-")
		g, err := strconv.Atoi(num) // a snapshot being written ends in .tmp: no number
		if err != nil {
			continue
		}
		switch kind {
		case "snap":
			snap = max(snap, g)
		case "log":
			logs = append(logs, g)
		}
		j.gen = max(j.gen, g)
	}
	var recs []tailRecord
	read := func(name string) {
		f, err := os.Open(name)
		if err != nil {
			return
		}
		defer f.Close()
		dec := gob.NewDecoder(bufio.NewReader(f))
		for {
			var r tailRecord
			if err := dec.Decode(&r); err != nil {
				if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) { // a record cut short by a crash is expected
					log.Printf("tail sampling: %s read up to a damaged record: %v", name, err)
				}
				return
			}
			if len(r.Lines) == len(r.Spans) {
				recs = append(recs, r)
			}
		}
	}
	if snap > 0 {
		read(j.name("snap", snap))
	}
	slices.Sort(logs)
	for _, g := range logs {
		if g >= snap {
			read(j.name("log", g))
		}
	}
	return recs
}

// rotate starts a new generation: records go to a new file from now on. It returns the file before, for finish.
// The caller holds the sampler's mu.
func (j *tailJournal) rotate() (*journalFile, error) {
	if err := os.MkdirAll(j.dir, 0o750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(j.name("log", j.gen+1), os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	old := j.cur
	j.gen++
	j.cur = &journalFile{f: f}
	j.cur.enc = gob.NewEncoder(&j.cur.buf)
	j.rotating = true
	return old, nil
}

// finish completes a rotation to gen: the file before closed, the snapshot written whole, and the older files gone.
func (j *tailJournal) finish(old *journalFile, gen int, snaps []tailSnap) error {
	if old != nil {
		old.close()
	}
	tmp := j.name("snap", gen) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := gob.NewEncoder(w)
	for _, s := range snaps {
		r := tailRecord{At: s.at, Org: s.org, Feed: s.feed, Module: s.module, Lines: pushLines(s.lines), Spans: slices.Repeat([]spanMeta{s.meta}, len(s.lines))}
		if err = enc.Encode(&r); err != nil {
			break
		}
	}
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = f.Sync() // whatever the durability: snapshots are rare, and the older files go after it
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, j.name("snap", gen))
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(j.dir); err == nil {
		d.Sync()
		d.Close()
	}
	ents, _ := os.ReadDir(j.dir)
	for _, e := range ents {
		if _, num, _ := strings.Cut(e.Name(), "-"); num != "" {
			if g, err := strconv.Atoi(strings.TrimSuffix(num, ".tmp")); err == nil && g < gen {
				os.Remove(filepath.Join(j.dir, e.Name()))
			}
		}
	}
	return nil
}

// append writes a record and returns how far the file reaches with it, for syncTo. The caller holds the sampler's mu.
func (jf *journalFile) append(r *tailRecord) (int64, error) {
	jf.buf.Reset()
	if err := jf.enc.Encode(r); err != nil {
		return 0, err
	}
	n, err := jf.f.Write(jf.buf.Bytes())
	return jf.size.Add(int64(n)), err
}

// syncTo returns once the file is on disk up to off: syncing it, or after another caller's sync that reached it.
func (jf *journalFile) syncTo(off int64) error {
	jf.smu.Lock()
	defer jf.smu.Unlock()
	if jf.closed || jf.synced >= off {
		return nil
	}
	n := jf.size.Load()
	if err := jf.f.Sync(); err != nil {
		return err
	}
	jf.synced = n
	return nil
}

func (jf *journalFile) close() {
	jf.smu.Lock()
	defer jf.smu.Unlock()
	if !jf.closed {
		jf.f.Sync()
		jf.f.Close()
		jf.closed, jf.synced = true, jf.size.Load()
	}
}

// close closes the journal; with remove, nothing waits any more and its files go.
func (j *tailJournal) close(remove bool) {
	if j.cur != nil {
		j.cur.close()
	}
	if remove {
		os.RemoveAll(j.dir)
	}
}

func pushLines(lines []parsedLine) []pushLine {
	out := make([]pushLine, len(lines))
	for i, l := range lines {
		out[i] = pushLine{l.labels, l.ts, l.line, l.fields}
	}
	return out
}

func parsedLines(lines []pushLine) []parsedLine {
	out := make([]parsedLine, len(lines))
	for i, l := range lines {
		out[i] = parsedLine{labels: l.Labels, ts: l.TS, line: l.Line, fields: l.Fields}
	}
	return out
}
