// "unidash tail" follows log files for the files module: every file matching its globs, new ones as
// they appear, through rotation, joining multi-line entries, and keeping its place across restarts.
package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const maxTailLine = 1 << 20 // longer lines are cut

// sourceEntry is one log entry as the log sources print it (see "Log modules" in docs/modules.md).
type sourceEntry struct {
	TS     string            `json:"ts"`
	Line   string            `json:"line"`
	Labels map[string]string `json:"labels"`
}

func tailCmd(args []string) {
	flags := flag.NewFlagSet("tail", flag.ExitOnError)
	state := flags.String("state", os.Getenv("UNIDASH_STATE"), "folder to keep each file's position in (positions.json)")
	multi := flags.String("multiline", "", "a line matching this regular expression starts a new entry; other lines join the one before")
	from := flags.String("from", "end", "where files found the first time start: end (only new lines) or start")
	flags.Parse(args)
	if flags.NArg() == 0 || (*from != "end" && *from != "start") {
		fmt.Fprintln(os.Stderr, "usage: unidash tail [-state DIR] [-multiline REGEX] [-from end|start] GLOB...")
		os.Exit(2)
	}
	t := &fileTailer{globs: flags.Args(), state: *state, fromStart: *from == "start",
		poll: 250 * time.Millisecond, rescan: 5 * time.Second, wait: 2 * time.Second}
	if *multi != "" {
		re, err := regexp.Compile(*multi)
		if err != nil {
			log.Fatalf("tail: -multiline: %v", err)
		}
		t.multi = re
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := t.run(ctx, os.Stdout); err != nil {
		log.Fatalf("tail: %v", err)
	}
}

// fileTailer reads every file matching globs to its end each poll, globs again each rescan, and
// keeps each file's position in state/positions.json.
type fileTailer struct {
	globs     []string
	state     string         // folder for positions.json; empty keeps nothing
	multi     *regexp.Regexp // a line matching it starts an entry; other lines join it
	fromStart bool           // files found when starting, and never seen before, are read from the start
	poll      time.Duration
	rescan    time.Duration
	wait      time.Duration // how long a joined entry, or a file that went, may stay idle

	files   map[string]*tailedFile // by fileID
	saved   map[string]tailPos     // positions.json as it was when starting, by fileID
	enc     *json.Encoder
	warned  map[string]bool // paths that failed to open, said once
	scanNow bool
	dirty   bool // positions changed since they were saved
}

type tailPos struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
}

type tailedFile struct {
	path    string // where it was found, as matched: its file label
	f       *os.File
	r       *bufio.Reader
	pos     int64     // bytes read
	off     int64     // the end of the last entry sent: where a restart carries on
	buf     []byte    // the line being read, until its newline
	entry   []byte    // with multiline: the entry being joined, nil when none
	end     int64     // the end of entry's last line
	changed time.Time // when something was last read
	gone    bool      // deleted or rotated away: read until idle, then closed
}

func (t *fileTailer) run(ctx context.Context, w io.Writer) error {
	out := bufio.NewWriter(w)
	t.enc = json.NewEncoder(out)
	t.enc.SetEscapeHTML(false)
	t.files, t.warned = map[string]*tailedFile{}, map[string]bool{}
	t.load()
	defer func() {
		for _, f := range t.files {
			f.f.Close()
		}
	}()
	tick := time.NewTicker(t.poll)
	defer tick.Stop()
	var scanned, saved time.Time
	for {
		now := time.Now()
		if t.scanNow || now.Sub(scanned) >= t.rescan {
			t.scan(scanned.IsZero())
			t.scanNow, scanned = false, now
		}
		for id, f := range t.files {
			t.step(id, f, now)
		}
		if err := out.Flush(); err != nil {
			return err // standard output is gone; positions stay where they were
		}
		if now.Sub(saved) >= time.Second {
			t.save()
			saved = now
		}
		select {
		case <-ctx.Done():
			t.save()
			return nil
		case <-tick.C:
		}
	}
}

// step reads f to its end. When there's nothing new, a joined entry idle for wait is sent, a file
// that went is closed once idle for wait, and a file replaced at its path or cut short is noticed.
func (t *fileTailer) step(id string, f *tailedFile, now time.Time) {
	if t.read(f) {
		f.changed = now
		return
	}
	idle := now.Sub(f.changed) >= t.wait
	if f.gone {
		if idle {
			if len(f.buf) > 0 { // its last line never got a newline
				t.line(f, string(f.buf))
			}
			t.flushEntry(f)
			f.f.Close()
			delete(t.files, id)
			t.dirty = true
		}
		return
	}
	if idle {
		t.flushEntry(f)
	}
	st, err := os.Stat(f.path)
	switch {
	case err != nil || fileID(st) != id:
		t.scanNow = true // rotated or deleted: the scan finds out where it went
	case st.Size() < f.pos: // copied and truncated: start again from the top
		t.flushEntry(f)
		f.f.Seek(0, io.SeekStart)
		f.r.Reset(f.f)
		f.pos, f.off, f.buf = 0, 0, f.buf[:0]
		t.dirty = true
	}
}

// read sends f's new lines and reports whether there was anything new.
func (t *fileTailer) read(f *tailedFile) bool {
	got := false
	for {
		var n int
		var err error
		f.buf, n, err = readLine(f.r, f.buf)
		f.pos += int64(n)
		got = got || n > 0
		if err != nil {
			return got // the end for now; a partial line waits for its newline
		}
		t.line(f, string(bytes.TrimRight(f.buf, "\r\n")))
		if cap(f.buf) > 64<<10 {
			f.buf = nil // don't keep a huge buffer per file after one long line
		} else {
			f.buf = f.buf[:0]
		}
	}
}

// readLine appends r's next line to buf, keeping at most maxTailLine bytes of it, and says how many
// bytes it read. err is nil only when it got to a newline.
func readLine(r *bufio.Reader, buf []byte) ([]byte, int, error) {
	n := 0
	for {
		chunk, err := r.ReadSlice('\n')
		n += len(chunk)
		buf = append(buf, chunk[:min(len(chunk), max(0, maxTailLine-len(buf)))]...)
		if err != bufio.ErrBufferFull {
			return buf, n, err
		}
	}
}

func (t *fileTailer) line(f *tailedFile, s string) {
	if t.multi == nil {
		t.emit(f.path, s)
		f.off, t.dirty = f.pos, true
		return
	}
	if f.entry != nil && !t.multi.MatchString(s) {
		f.entry = append(append(f.entry, '\n'), s...)
		f.entry = f.entry[:min(len(f.entry), maxTailLine)]
	} else {
		t.flushEntry(f)
		f.entry = append(make([]byte, 0, len(s)), s...)
	}
	f.end = f.pos
}

func (t *fileTailer) flushEntry(f *tailedFile) {
	if f.entry == nil {
		return
	}
	t.emit(f.path, string(f.entry))
	f.entry, f.off, t.dirty = nil, f.end, true
}

func (t *fileTailer) emit(file, line string) {
	t.enc.Encode(sourceEntry{TS: time.Now().UTC().Format(time.RFC3339Nano), Line: line, Labels: map[string]string{"file": file}})
}

// scan globs again: it opens the files that are new, follows files renamed to another matching
// path, and marks the ones no longer found as gone.
func (t *fileTailer) scan(first bool) {
	found := map[string]string{} // fileID → path
	for _, g := range t.globs {
		for _, p := range globFiles(g) {
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				if id := fileID(st); found[id] == "" {
					found[id] = p
				}
			}
		}
	}
	for id, f := range t.files {
		p, ok := found[id]
		if ok && p != f.path {
			f.path, t.dirty = p, true
		}
		if !ok && !f.gone {
			f.changed = time.Now() // give it wait to finish
		}
		f.gone = !ok
		delete(found, id)
	}
	for _, p := range found {
		t.open(p, first)
	}
	if first {
		t.saved = nil
	}
}

// open starts following the file at path: from its saved position if it was seen before, from the
// start if it appeared while running or replaced a file seen before, and otherwise as -from says.
func (t *fileTailer) open(path string, first bool) {
	fh, err := os.Open(path)
	var st os.FileInfo
	if err == nil {
		st, err = fh.Stat()
	}
	if err != nil {
		if fh != nil {
			fh.Close()
		}
		if !t.warned[path] {
			log.Printf("tail: %v", err)
			t.warned[path] = true
		}
		return
	}
	delete(t.warned, path)
	id := fileID(st)
	if t.files[id] != nil {
		fh.Close()
		return
	}
	var off int64
	// shortcut: a file is known by device and inode, even at another path (it was renamed while
	// stopped); a new file reusing a deleted file's inode carries on at its offset. Add a fingerprint
	// of the first bytes if that bites.
	if s, ok := t.saved[id]; ok {
		off = s.Offset
	} else if first && !t.fromStart {
		off = st.Size()
		for _, s := range t.saved {
			if s.Path == path {
				off = 0 // a new file where one was: all of it is new
			}
		}
	}
	if off > st.Size() {
		off = 0 // cut short while stopped
	}
	if _, err := fh.Seek(off, io.SeekStart); err != nil {
		fh.Close()
		log.Printf("tail: %v", err)
		return
	}
	t.files[id] = &tailedFile{path: path, f: fh, r: bufio.NewReader(fh), pos: off, off: off, changed: time.Now()}
	t.dirty = true
}

func (t *fileTailer) load() {
	if t.state == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(t.state, "positions.json"))
	if err == nil {
		err = json.Unmarshal(b, &t.saved)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("tail: positions.json: %v", err)
	}
}

func (t *fileTailer) save() {
	if t.state == "" || !t.dirty {
		return
	}
	pos := make(map[string]tailPos, len(t.files))
	for id, f := range t.files {
		pos[id] = tailPos{f.path, f.off}
	}
	b, _ := json.Marshal(pos)
	if err := writeAtomic(filepath.Join(t.state, "positions.json"), b); err != nil {
		log.Printf("tail: %v", err)
		return
	}
	t.dirty = false
}

// fileID tells files apart by device and inode, so a renamed file is still the same file.
// shortcut: Unix only, like the rest of the build; Windows needs the file index when agents get there.
func fileID(st os.FileInfo) string {
	s := st.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", s.Dev, s.Ino)
}

// globFiles lists the paths matching pattern, where a ** folder matches any number of folders.
func globFiles(pattern string) []string {
	if !strings.Contains(pattern, "**") {
		m, _ := filepath.Glob(pattern)
		return m
	}
	pat := strings.Split(filepath.ToSlash(pattern), "/")
	i := 0
	for i < len(pat) && !strings.ContainsAny(pat[i], `*?[\`) {
		i++
	}
	root := strings.Join(pat[:i], "/")
	if root == "" && i > 0 {
		root = "/"
	} else if root == "" {
		root = "."
	}
	var out []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		segs := strings.Split(filepath.ToSlash(p), "/")
		if d.IsDir() {
			if !globMatch(pat, segs, true) {
				return fs.SkipDir
			}
		} else if globMatch(pat, segs, false) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// globMatch matches path segments against pattern segments, where ** matches any number of them.
// With prefix, it reports whether path could be a folder on the way to a match.
func globMatch(pat, path []string, prefix bool) bool {
	for ; len(pat) > 0; pat, path = pat[1:], path[1:] {
		if pat[0] == "**" {
			for i := 0; i <= len(path); i++ {
				if globMatch(pat[1:], path[i:], prefix) {
					return true
				}
			}
			return false
		}
		if len(path) == 0 {
			return prefix
		}
		if ok, _ := filepath.Match(pat[0], path[0]); !ok {
			return false
		}
	}
	return len(path) == 0
}
