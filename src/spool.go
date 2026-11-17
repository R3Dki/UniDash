package unidash

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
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
	"syscall"
	"time"
)

// A spool is an agent's queue of log lines on disk. Every line a log module prints is written
// here first, sent from here, and deleted only once the server says it has saved it, so lines
// survive the server being away or restarting, the network dropping and the agent restarting.
// Only log modules use it: their lines carry their own time, so they mean the same when they
// arrive late (other modules' messages are readings of now, and wait in memory as before).
//
// The queue is files spool-<n>, each up to an eighth of the limit. Over the limit the oldest
// file goes, unsent or not, and its lines are counted as dropped. spool.pos says how far the
// server has confirmed, so a restarted agent doesn't send everything again.
type spool struct {
	dir string
	max atomic.Int64 // bytes, all files together

	mu      sync.Mutex
	segs    []int64         // the files' numbers, oldest first; the last is written to
	sizes   map[int64]int64 // bytes in each
	cur     *os.File        // the last file, open for appending
	total   int64
	read    spoolPos // where sending goes on from
	commit  spoolPos // everything before it is confirmed
	rf      *os.File // the file being read, and which
	rseg    int64
	saved   time.Time // when spool.pos was last written
	dropped int64     // bytes dropped over the limit since the agent started
	notify  chan struct{}
}

// A spoolPos is a place in the queue: a file and a byte in it.
type spoolPos struct {
	Seg int64 `json:"seg"`
	Off int64 `json:"off"`
}

func (p spoolPos) before(q spoolPos) bool { return p.Seg < q.Seg || p.Seg == q.Seg && p.Off < q.Off }

func newSpool(dir string, max int64) (*spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &spool{dir: dir, sizes: map[int64]int64{}, notify: make(chan struct{}, 1)}
	s.max.Store(max)
	names, err := filepath.Glob(filepath.Join(dir, "spool-*"))
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		n, err := strconv.ParseInt(strings.TrimPrefix(filepath.Base(name), "spool-"), 10, 64)
		if err != nil || n < 0 {
			continue
		}
		s.segs = append(s.segs, n)
	}
	slices.Sort(s.segs)
	if len(s.segs) == 0 {
		s.segs = []int64{0}
	}
	for _, n := range s.segs {
		size, err := cutTornTail(s.file(n)) // a crash mid-write leaves part of a line at the end
		if err != nil {
			return nil, err
		}
		s.sizes[n] = size
		s.total += size
	}
	last := s.segs[len(s.segs)-1]
	if s.cur, err = os.OpenFile(s.file(last), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		return nil, err
	}
	s.commit = spoolPos{Seg: s.segs[0]}
	var pos spoolPos
	if b, err := os.ReadFile(filepath.Join(dir, "spool.pos")); err == nil && json.Unmarshal(b, &pos) == nil &&
		slices.Contains(s.segs, pos.Seg) && pos.Off <= s.sizes[pos.Seg] {
		s.commit = pos
	}
	s.read = s.commit
	return s, nil
}

// cutTornTail shortens a file to its last complete line and returns its size.
func cutTornTail(name string) (int64, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := fi.Size()
	for size > 0 {
		n := min(size, 64<<10)
		buf := make([]byte, n)
		if _, err := f.ReadAt(buf, size-n); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
			end := size - n + int64(i) + 1
			if end != fi.Size() {
				return end, f.Truncate(end)
			}
			return end, nil
		}
		size -= n
	}
	return 0, f.Truncate(0)
}

func (s *spool) file(n int64) string { return filepath.Join(s.dir, fmt.Sprintf("spool-%d", n)) }

func (s *spool) segSize() int64 { return min(max(s.max.Load()/8, 64<<10), 64<<20) }

// setMax takes the server's limit, up to a quarter of the room the spool has on its disk (what's free and what it
// holds), so a server can't make the agent fill it.
func (s *spool) setMax(n int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(s.dir, &st) == nil {
		s.mu.Lock()
		held := s.total
		s.mu.Unlock()
		n = min(n, (int64(st.Bavail)*int64(st.Bsize)+held)/4)
	}
	s.max.Store(max(n, 1<<20))
}

// push adds a frame (a whole line, ending in \n) to the queue.
func (s *spool) push(frame []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.segs[len(s.segs)-1]
	if s.sizes[last] > 0 && s.sizes[last]+int64(len(frame)) > s.segSize() {
		if err := s.next(last + 1); err != nil {
			log.Printf("spool: %v", err)
		}
		last = s.segs[len(s.segs)-1]
	}
	n, err := s.cur.Write(frame)
	if err != nil { // a short write would glue the next line onto part of this one
		log.Printf("spool: a log line not kept: %v", err)
		s.cur.Truncate(s.sizes[last])
		return
	}
	s.sizes[last] += int64(n)
	s.total += int64(n)
	for s.total > s.max.Load() && len(s.segs) > 1 {
		s.dropOldest()
	}
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// next starts file n for writing. The caller holds mu.
func (s *spool) next(n int64) error {
	f, err := os.OpenFile(s.file(n), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err // keep writing to the current file
	}
	s.cur.Close()
	s.cur = f
	s.segs = append(s.segs, n)
	s.sizes[n] = 0
	return nil
}

// dropOldest deletes the oldest file, sent or not. The caller holds mu.
func (s *spool) dropOldest() {
	n := s.segs[0]
	if s.dropped == 0 {
		log.Printf("spool: over its limit of %d MB, the oldest log lines are dropped", s.max.Load()>>20)
	}
	if s.commit.Seg <= n { // part of it wasn't confirmed: those lines are lost
		lost := s.sizes[n]
		if s.commit.Seg == n {
			lost -= s.commit.Off
		}
		s.dropped += lost
	}
	s.removeSeg(n)
	start := spoolPos{Seg: s.segs[0]}
	if s.commit.before(start) {
		s.commit = start
	}
	if s.read.before(start) {
		s.read = start
	}
}

// removeSeg deletes the oldest file. The caller holds mu.
func (s *spool) removeSeg(n int64) {
	if s.rf != nil && s.rseg == n {
		s.rf.Close()
		s.rf = nil
	}
	os.Remove(s.file(n))
	s.total -= s.sizes[n]
	delete(s.sizes, n)
	s.segs = s.segs[1:]
}

// take reads frames to send, from where sending is up to, at most about max bytes, with each
// frame's end in the queue (to confirm it later). It returns none when everything is sent.
func (s *spool) take(maxBytes int) (frames [][]byte, ends []spoolPos, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got := 0
	for got < maxBytes {
		size := s.sizes[s.read.Seg]
		if s.read.Off >= size {
			i := slices.Index(s.segs, s.read.Seg)
			if i < 0 || i == len(s.segs)-1 {
				return frames, ends, nil // all sent
			}
			s.read = spoolPos{Seg: s.segs[i+1]}
			continue
		}
		if s.rf == nil || s.rseg != s.read.Seg {
			if s.rf != nil {
				s.rf.Close()
			}
			if s.rf, err = os.Open(s.file(s.read.Seg)); err != nil {
				s.rf = nil
				return frames, ends, err
			}
			s.rseg = s.read.Seg
		}
		buf := make([]byte, min(int64(max(maxBytes-got, 64<<10)), size-s.read.Off))
		n, err := s.rf.ReadAt(buf, s.read.Off)
		if err != nil && err != io.EOF {
			return frames, ends, err
		}
		buf = buf[:n]
		end := bytes.LastIndexByte(buf, '\n')
		if end < 0 { // a frame longer than the buffer: read it whole
			line, err := bufio.NewReader(io.NewSectionReader(s.rf, s.read.Off, size-s.read.Off)).ReadBytes('\n')
			if err != nil {
				return frames, ends, err
			}
			buf, end = line, len(line)-1
		}
		off := s.read.Off
		for _, line := range bytes.SplitAfter(buf[:end+1], []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			off += int64(len(line))
			frames = append(frames, line)
			ends = append(ends, spoolPos{s.read.Seg, off})
			got += len(line)
		}
		s.read.Off = off
	}
	return frames, ends, nil
}

// confirm marks everything up to pos as saved by the server: files wholly before it go.
func (s *spool) confirm(pos spoolPos) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.commit.before(pos) {
		return
	}
	s.commit = pos
	for len(s.segs) > 1 && s.segs[0] < pos.Seg {
		s.removeSeg(s.segs[0])
	}
	if time.Since(s.saved) > time.Second {
		s.saved = time.Now()
		b, _ := json.Marshal(pos)
		if err := writeAtomic(filepath.Join(s.dir, "spool.pos"), b); err != nil {
			log.Printf("spool: %v", err)
		}
	}
}

// rewind goes back to sending from the last confirmed line: a new session with the server.
func (s *spool) rewind() {
	s.mu.Lock()
	s.read = s.commit
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// stampLog dates a log module's line where the agent printed it, so it keeps its time however
// late it reaches the server: an object without its time key gets one, and text (or text
// already quoted as a JSON string) becomes an object with the line and the time. Objects with
// the time, batches ({"lines": [...]}) and nested time paths are left as they are.
func stampLog(line []byte, sp *LogSpec, now time.Time) []byte {
	tkey, lkey := cmp.Or(sp.Time, "ts"), cmp.Or(sp.Line, "line")
	if strings.Contains(tkey, ".") {
		return line
	}
	t, _ := json.Marshal(now.UTC().Format(time.RFC3339Nano))
	k, _ := json.Marshal(tkey)
	trim := bytes.TrimLeft(line, " \t")
	if len(trim) == 0 {
		return line
	}
	switch trim[0] {
	case '{':
		var top map[string]json.RawMessage
		if json.Unmarshal(trim, &top) != nil {
			break // not JSON: it's text
		}
		if _, ok := top[tkey]; ok {
			return line
		}
		if _, ok := top["lines"]; ok && len(top) == 1 {
			return line
		}
		rest := bytes.TrimLeft(trim[1:], " \t\r\n")
		b := append(append(append(append([]byte{'{'}, k...), ':'), t...), ',')
		if len(rest) > 0 && rest[0] == '}' {
			b = b[:len(b)-1]
		}
		return append(b, rest...)
	case '"':
		var s string
		if json.Unmarshal(trim, &s) == nil {
			line = []byte(s) // a text line the runner quoted
		}
	case '[':
		if json.Valid(trim) {
			return line
		}
	}
	if strings.Contains(lkey, ".") {
		return line
	}
	l, _ := json.Marshal(lkey)
	v, _ := json.Marshal(string(line))
	return []byte(`{` + string(l) + `:` + string(v) + `,` + string(k) + `:` + string(t) + `}`)
}
