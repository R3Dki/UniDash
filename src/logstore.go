package unidash

import (
	"bytes"
	"cmp"
	"compress/flate"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The log store keeps what log modules print, in data/logs.sqlite. Memory only holds lines on
// their way there (the head, below). Lines belong to streams: one per combination of labels, like
// {feed="desk/logs", module="logs", agent="desk", level="error", unit="ssh.service"}.
//
//   - streams and stream_labels: each stream and its labels, so a query finds its streams
//     without reading lines.
//   - chunks: a stream's lines, oldest first, compressed together (see encodeChunk), about
//     logChunk bytes each. Lines are only read back by decompressing their chunk. With object
//     storage, older chunks keep only their row here and their data is in a bucket (objstore.go).
//   - chunked: for each stream, the seq of the newest line its chunks hold, saved with them, so a
//     line read back from the log or a head table that a chunk already holds isn't added twice.
//   - head: lines not in a chunk yet, from versions before the log (logwal.go), and in snapshots
//     (snapshot). They're read back on start, then moved into the log.
//
// Lines not in a chunk yet are a stream's head, in memory, where queries read them. With
// logDurability "safe" they're also in the log, logs.wal (logwal.go), before a push of them is
// answered, so a crash loses nothing; with "fast" they're not, and a crash loses what's in memory.
// A stream's head becomes a chunk once it's big enough (logChunk), old enough (logChunkAge; with
// "fast" at most 15 minutes) or quiet for a third of that, or when memory runs short.
//
// Every stream carries its organization (org; orgs.go): its feed's agent's or source's, or for the
// server's own feeds (server/push…) the one that sent its lines.

const logSchema = `
CREATE TABLE IF NOT EXISTS streams (id INTEGER PRIMARY KEY, org INTEGER NOT NULL DEFAULT 1, feed TEXT NOT NULL,
	module TEXT NOT NULL, labels TEXT NOT NULL, first INTEGER NOT NULL DEFAULT 0, last INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS streams_feed ON streams (org, feed);
CREATE TABLE IF NOT EXISTS stream_labels (org INTEGER NOT NULL DEFAULT 1, name TEXT NOT NULL, value TEXT NOT NULL,
	stream INTEGER NOT NULL, PRIMARY KEY (org, name, value, stream)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS chunks (id INTEGER PRIMARY KEY, stream INTEGER NOT NULL, t0 INTEGER NOT NULL, t1 INTEGER NOT NULL,
	lines INTEGER NOT NULL, bytes INTEGER NOT NULL, filter BLOB, data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS chunks_stream ON chunks (stream, t1);
CREATE INDEX IF NOT EXISTS chunks_t1 ON chunks (t1);
CREATE INDEX IF NOT EXISTS chunks_stream_t0 ON chunks (stream, t0);
CREATE TABLE IF NOT EXISTS head (seq INTEGER PRIMARY KEY, stream INTEGER NOT NULL, t INTEGER NOT NULL, entry BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS head_stream ON head (stream, seq);
CREATE TABLE IF NOT EXISTS chunked (stream INTEGER PRIMARY KEY, seq INTEGER NOT NULL);
`

const (
	chunkAge  = 15 * time.Minute // the most a head may wait to become a chunk with "fast" durability (Rules.LogChunkAge)
	futureLog = 10 * time.Minute // lines dated later than this are dated now: a clock that's off
)

// ---- what log modules declare and print

// LogSpec is "logs" in module.json: the module's messages are log lines, and where in each
// message its parts are. Paths are keys, or dotted paths into objects ("http.status").
type LogSpec struct {
	Line   string            `json:"line,omitempty"`   // the text; default "line"
	Level  string            `json:"level,omitempty"`  // default "level"; without one it's read from the text
	Time   string            `json:"time,omitempty"`   // default "ts"; without one, when it arrived
	Labels map[string]string `json:"labels,omitempty"` // label → path ("": labels.<label>, else <label>)
	Fields []string          `json:"fields,omitempty"` // more paths kept with each line; "*" = every other key
	// AnyLabels takes every key of a message's labels object as a label, up to 15, for sources
	// whose labels aren't known ahead, like the server's recorded series.
	AnyLabels bool `json:"anyLabels,omitempty"`
}

var (
	labelRe       = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,31}$`)
	builtinLabels = []string{"feed", "module", "agent", "level"}
)

func (sp *LogSpec) check() error {
	if len(sp.Labels) > 15 {
		return errors.New("logs: at most 15 labels")
	}
	for name, path := range sp.Labels {
		if !labelRe.MatchString(name) || slices.Contains(builtinLabels, name) || strings.HasPrefix(name, "__") {
			return fmt.Errorf("logs: label %q: use lowercase letters, digits and _, not starting with __, and not %s", name, strings.Join(builtinLabels, ", "))
		}
		if len(path) > 128 {
			return fmt.Errorf("logs: label %q: path too long", name)
		}
	}
	if len(sp.Fields) > 100 {
		return errors.New("logs: at most 100 fields")
	}
	for _, p := range append([]string{sp.Line, sp.Level, sp.Time}, sp.Fields...) {
		if len(p) > 128 {
			return errors.New("logs: a path is too long")
		}
	}
	return nil
}

// A parsedLine is one line as a log module meant it: its own labels and level, its time, text and fields.
type parsedLine struct {
	labels map[string]string // the module's labels and "level"
	ts     int64             // unix nanoseconds
	line   string
	fields []byte // a JSON object, or nil
}

// parse turns a message into log lines: one entry, {"lines": [entries]}, or text (a line as
// it is). now dates lines without a time; lines over maxLine bytes are cut.
func (sp *LogSpec) parse(msg []byte, now int64, maxLine int) []parsedLine {
	var v any
	dec := json.NewDecoder(bytes.NewReader(msg))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		v = string(msg)
	}
	items := []any{v}
	if m, ok := v.(map[string]any); ok && len(m) == 1 {
		if l, ok := m["lines"].([]any); ok {
			items = l
		}
	}
	out := make([]parsedLine, 0, len(items))
	for _, it := range items {
		l := sp.entry(it, now)
		if maxLine > 0 && len(l.line) > maxLine {
			l.line = cutUTF8(l.line, maxLine) + "…"
		}
		out = append(out, l)
	}
	return out
}

func (sp *LogSpec) entry(it any, now int64) parsedLine {
	l := parsedLine{labels: map[string]string{}, ts: now}
	m, ok := it.(map[string]any)
	if !ok {
		l.line = text(it)
		l.labels["level"] = detectLevel(l.line)
		return l
	}
	used := map[string]bool{"labels": true, "fields": true}
	get := func(path, def string) (any, bool) {
		if path == "" {
			path = def
		}
		parts := strings.Split(path, ".")
		used[parts[0]] = true
		return lookup(m, parts)
	}
	line, hasLine := get(sp.Line, "line")
	if t, ok := get(sp.Time, "ts"); ok {
		if ts, ok := parseLogTime(t); ok {
			l.ts = min(ts, now+int64(futureLog))
		}
	}
	lv, _ := get(sp.Level, "level")
	fields := map[string]any{}
	given, _ := m["labels"].(map[string]any)
	for name, path := range sp.Labels {
		var v any
		var ok bool
		if path == "" {
			if v, ok = given[name]; !ok {
				v, ok = get(name, "")
			}
		} else {
			v, ok = get(path, "")
		}
		if s := text(v); ok && s != "" {
			if len(s) <= 128 && !strings.ContainsRune(s, 0) {
				l.labels[name] = s
			} else {
				fields[name] = s // too long for a label, or with a character labels can't hold
			}
		}
	}
	for k, v := range given { // labels the module doesn't declare are kept as fields
		if _, ok := sp.Labels[k]; ok {
			continue
		}
		s := text(v)
		if sp.AnyLabels && len(l.labels) < 16 && labelRe.MatchString(k) && !strings.HasPrefix(k, "__") && !slices.Contains(builtinLabels, k) && s != "" && len(s) <= 128 && !strings.ContainsRune(s, 0) {
			l.labels[k] = s
		} else {
			fields[k] = v
		}
	}
	if f, ok := m["fields"].(map[string]any); ok {
		maps.Copy(fields, f)
	}
	for _, p := range sp.Fields {
		if p == "*" {
			for k, v := range m {
				if !used[k] {
					fields[k] = v
				}
			}
		} else if v, ok := lookup(m, strings.Split(p, ".")); ok {
			fields[p] = v
		}
	}
	if hasLine {
		l.line = text(line)
		if len(fields) > 0 {
			l.fields, _ = json.Marshal(fields)
		}
	} else { // no line: the whole message is the line, so nothing's lost
		b, _ := json.Marshal(m)
		l.line = string(b)
	}
	if l.labels["level"] = normLevel(text(lv)); l.labels["level"] == "" {
		l.labels["level"] = detectLevel(l.line)
	}
	return l
}

// text is a value as a line or label: strings as they are, other values as JSON.
func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func cutUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 { // not in the middle of a character
		n--
	}
	return s[:n]
}

// parseLogTime reads a time: RFC 3339, or a number of seconds, milliseconds, microseconds or
// nanoseconds since 1970 (told apart by size, so 1731150000, 1731150000000 and
// "1731150000000000" from the journal are all the same moment), as a number or a string.
func parseLogTime(v any) (int64, bool) {
	s := text(v)
	if s == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		switch {
		case n < 9e9:
			return n * 1e9, true
		case n < 9e12:
			return n * 1e6, true
		case n < 9e15:
			return n * 1e3, true
		}
		return n, true
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 && f < 9e9 {
		return int64(f * 1e9), true
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixNano(), true
	}
	return 0, false
}

// Levels are one of critical, error, warn, info, debug, trace or unknown.
var levelNames = map[string]string{
	"emerg": "critical", "emergency": "critical", "alert": "critical", "crit": "critical", "critical": "critical",
	"fatal": "critical", "panic": "critical", "err": "error", "error": "error", "warn": "warn", "warning": "warn",
	"notice": "info", "info": "info", "information": "info", "informational": "info", "debug": "debug", "dbg": "debug",
	"trace": "trace", "verbose": "trace",
}

// normLevel reads a level as modules give it: a name, its first letter, or a syslog priority 0 to 7.
func normLevel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	if lv := levelNames[s]; lv != "" {
		return lv
	}
	if len(s) == 1 {
		if i := strings.IndexByte("01234567", s[0]); i >= 0 {
			return [...]string{"critical", "critical", "critical", "error", "warn", "info", "info", "debug"}[i]
		}
		if lv := map[byte]string{'f': "critical", 'c': "critical", 'e': "error", 'w': "warn", 'i': "info", 'd': "debug", 't': "trace"}[s[0]]; lv != "" {
			return lv
		}
	}
	return "unknown"
}

// detectLevel finds the level in a line's first 200 bytes: level=error, "level":"warn", or a
// level in capitals, like ERROR or [WARN]. Lowercase words don't count: "no error" isn't one.
func detectLevel(line string) string {
	s := cutUTF8(line, 200)
	low := strings.ToLower(s)
	for _, k := range []string{"level=", "lvl=", "severity=", `"level":`, `"lvl":`, `"severity":`} {
		if i := strings.Index(low, k); i >= 0 {
			w := strings.TrimLeft(low[i+len(k):], ` "'`)
			if j := strings.IndexFunc(w, func(r rune) bool { return r < 'a' || r > 'z' }); j >= 0 {
				w = w[:j]
			}
			if lv := levelNames[w]; lv != "" {
				return lv
			}
		}
	}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r < 'A' || r > 'Z' }) {
		if len(w) >= 3 {
			if lv := levelNames[strings.ToLower(w)]; lv != "" {
				return lv
			}
		}
	}
	return "unknown"
}

// frame is the line as widgets get it. Without fields, as most lines are, it's printed here as json.Marshal prints it
// (a busy push's last lines get one each); TestFrame holds it to that.
func (l *parsedLine) frame() []byte { return l.appendFrame(nil) }

// appendFrame adds frame to b, with room for the 3 bytes that end a feed's frame (hub.addFrame) unless escapes took it.
func (l *parsedLine) appendFrame(b []byte) []byte {
	if len(l.fields) > 0 { // json.Marshal checks and compacts them
		labels := maps.Clone(l.labels)
		delete(labels, "level")
		j, _ := json.Marshal(struct {
			TS     string            `json:"ts"`
			Line   string            `json:"line"`
			Level  string            `json:"level"`
			Labels map[string]string `json:"labels,omitempty"`
			Fields json.RawMessage   `json:"fields,omitempty"`
		}{time.Unix(0, l.ts).UTC().Format(time.RFC3339Nano), l.line, l.labels["level"], labels, l.fields})
		return append(slices.Grow(b, len(j)+3), j...)
	}
	var some [8]string
	keys := some[:0]
	for k := range l.labels {
		if k != "level" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	b = append(slices.Grow(b, 83+len(l.line)*9/8+48*len(keys)), `{"ts":"`...)
	b = time.Unix(0, l.ts).UTC().AppendFormat(b, time.RFC3339Nano)
	b = appendJSONString(append(b, `","line":`...), l.line)
	b = appendJSONString(append(b, `,"level":`...), l.labels["level"])
	for i, k := range keys {
		if i == 0 {
			b = append(b, `,"labels":{`...)
		} else {
			b = append(b, ',')
		}
		b = appendJSONString(append(appendJSONString(b, k), ':'), l.labels[k])
	}
	if len(keys) > 0 {
		b = append(b, '}')
	}
	return append(b, '}')
}

// ---- the store

type logStore struct {
	path  string
	rules *atomic.Pointer[Rules]
	sql   *sql.DB

	smu   sync.RWMutex
	specs map[string]*LogSpec       // module → how its messages are log lines, for modules that write logs
	sigs  map[string][2]*SignalSpec // module → its traces and profiles specs, for modules that write either (spanstore.go)

	rmu   sync.Mutex
	rates map[string]*rateGate // what and feed → its lines (or spans) a second limit (rateGate)

	// fmu is held while heads become chunks (flushStreams), and by what mustn't run meanwhile: deletes,
	// retention's look for empty streams, refreshTimes. wmu is held by a flush only while it commits
	// its chunks and takes their lines out of the heads (saveChunks), so a reader's look at a stream's
	// head and its chunks never falls between a head and the chunk it becomes; compressing and saving
	// happen without it. What holds fmu and changes heads or chunks holds wmu too. fmu comes first.
	fmu sync.Mutex
	wmu sync.RWMutex
	wal *logWAL // lines not in a chunk yet, on disk, with "safe" durability (logwal.go)

	unchecked int // bytes of chunks saveChunks committed since it last checkpointed logs.sqlite's WAL; under fmu

	migrating map[string]bool // modules whose old table is being moved in; under mu

	mu         sync.Mutex
	cond       *sync.Cond // signalled when pending shrinks or the store closes
	streams    map[string]*logStream
	byID       map[int64]*logStream
	perFeed    map[string]int
	perOrg     map[int]int       // streams of each organization
	orgStreams func(org int) int // the most streams an organization may have (quota.go); nil or 0: no limit
	nextID     int64
	nextSeq    int64
	newStreams []*logStream // streams not in logs.sqlite yet: their heads wait to become chunks until they are
	pending    []walRow     // lines (and deletes) not in the log yet, in seq order, for the committer
	spare      []walRow     // the committer's last batch, emptied, for pending to grow into
	pendBytes  int
	memory     int64         // bytes of lines in heads
	committed  atomic.Int64  // lines up to this seq are in the log (or, with "fast", counted): agents may forget them
	synced     chan struct{} // closed, and made again, when committed moves on; under mu
	commits    chan struct{} // wakes the committer
	walDone    chan struct{} // closed once the committer has stopped
	appended   atomic.Int64  // lines added since the server started, for self-monitoring
	queries    atomic.Int64  // queries run, and the milliseconds they took
	queryMs    atomic.Int64
	qcache     atomic.Pointer[queryCache] // past results of metric queries (logcache.go); nil for none
	refReads   bool                       // tests: query as before (logquery.go): a time-ordered merge a part, a sample a line, no token filters
	tails      []*logTail
	obj        bucketState  // object storage for older chunks (objstore.go)
	cluster    *logCluster  // cluster mode: where lines go and queries read (cluster_logs.go); nil outside it
	sampler    *tailSampler // where spans wait to be decided while tail sampling is on (tailsample.go)
	closed     bool
	wake       chan struct{}
	flushes    chan chan struct{}
	done       chan struct{}
}

type logStream struct {
	id           int64
	org          int // its organization (orgs.go), 1 or more
	feed, module string
	labels       map[string]string   // all of them, built in too
	head         []logEntry          // lines not in a chunk yet, in the order they came (by seq)
	logged       bool                // its record is in the log this run (logwal.go); the committer's
	bytes        int                 // of head
	since, last  time.Time           // when head's first and last lines came
	seen, before map[uint64]bool     // the head's lines and the last chunk's, to drop repeats
	holders      map[string]int64    // a cluster's stream: the sources keeping it, and its id in each (cluster_logs.go)
	spans        map[string][2]int64 // and its oldest and newest line in each
	// oldest and newest are its lines' times (unix ns) in its chunks and head, 0 for none: the streams table's first
	// and last, which flushes push out and refreshTimes pulls back after retention.
	oldest, newest int64
}

// A logEntry is a line in a stream; the stream holds its labels.
type logEntry struct {
	ts     int64
	seq    int64 // when it came: lines are numbered in order, never again after a restart
	line   string
	fields []byte
}

// A walRow is a line on its way to the log, or with gone, lines deleted (deleteLines) on theirs.
type walRow struct {
	s       *logStream
	e       logEntry
	noWrite bool    // durability "fast": counted in order like the others, but not written
	gone    []int64 // the seqs of the lines deleted; e has only this row's own seq
}

func (e *logEntry) size() int { return len(e.line) + len(e.fields) + 64 }

// maxLogPending is how much may wait to be written to the log before appends wait.
const maxLogPending = 32 << 20

var entrySeed = maphash.MakeSeed()

func (e *logEntry) hash() uint64 {
	var h maphash.Hash
	h.SetSeed(entrySeed)
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(e.ts))
	h.Write(b[:])
	h.WriteString(e.line)
	h.Write(e.fields)
	return h.Sum64()
}

func (s *Server) logStorePath() string { return filepath.Join(s.st.dir, "logs.sqlite") }

// openLogStore opens the log store and refills log feeds with their recent lines. Without it,
// log lines are shown but not saved.
func (s *Server) openLogStore() {
	ls, err := newLogStore(s.logStorePath(), &s.rules)
	if err != nil {
		log.Printf("log store: %v; log lines won't be saved", err)
		return
	}
	ls.orgStreams = s.orgStreams // quota.go
	ls.sampler = s.tailSampler()
	s.hub.logs.Store(ls)
	s.applyObjectStore(ls)
	s.defineLogs(ls)
	if !s.joinLogCluster(ls) { // cluster_logs.go: in a cluster, lines go to their ingesters and queries ask them all
		s.replayLogs(ls)
	}
}

// defineLogs tells the store which of this server's and the connected agents' modules write logs.
func (s *Server) defineLogs(ls *logStore) {
	for id, m := range builtinModules {
		ls.define(id, m)
	}
	for id, m := range s.modules() {
		ls.define(id, &m.Manifest)
	}
	s.mu.Lock()
	agents := slices.Collect(maps.Values(s.agents))
	s.mu.Unlock()
	for _, c := range agents {
		for id, m := range c.mods {
			if s.mod(id) == nil { // the server's own copy of a module decides
				ls.define(id, m)
			}
		}
	}
	if db := s.hub.db.Load(); db != nil {
		for id := range ls.allSpecs() {
			if err := migrateLogTables(db, ls, id); err != nil {
				log.Printf("log store: moving %s's old table: %v", id, err)
			}
		}
	}
}

// replayLogs refills each log feed with the lines it keeps, newest last.
func (s *Server) replayLogs(ls *logStore) {
	for of, module := range ls.orgFeeds() {
		feed := of.feed
		if !perOrgFeed(feed) && of.org != orgID(s.feedOrg(feed)) {
			continue // an agent's or source's lines from before it was made again in another organization
		}
		f := s.hub.ensureIn(of.org, feed, module, !strings.HasPrefix(feed, "server/"))
		f.mu.Lock()
		if len(f.msgs) > 0 { // lines came meanwhile: in a cluster, this runs once the other members are known
			f.mu.Unlock()
			continue
		}
		if f.keep <= 1 {
			f.keep = 500 // a module only agents have: its count comes when one connects
			if m := s.mod(module); m != nil {
				f.keep = m.Keep
			}
		}
		keep := f.keep
		f.mu.Unlock()
		lines, err := ls.recentIn(of.org, feed, keep)
		if err != nil {
			log.Printf("log store: %v", err)
			continue
		}
		for i := range lines {
			s.hub.add(f, lines[i].frame())
		}
	}
}

func newLogStore(path string, rules *atomic.Pointer[Rules]) (*logStore, error) {
	sdb, err := openSQLite(path, logSchema)
	if err == nil {
		if err = bucketSchema(sdb); err == nil {
			err = recompactSchema(sdb) // chunkcodec.go
		}
		if err != nil {
			sdb.Close()
		}
	}
	if err != nil {
		return nil, err
	}
	sdb.SetMaxIdleConns(max(4, rules.Load().QueryParallel)) // a query reads that many chunks at once: not a new connection each time
	wal, err := openWAL(walDir(path))
	if err != nil {
		sdb.Close()
		return nil, err
	}
	ls := &logStore{path: path, rules: rules, sql: sdb, wal: wal, specs: map[string]*LogSpec{}, sigs: map[string][2]*SignalSpec{}, migrating: map[string]bool{},
		rates: map[string]*rateGate{}, streams: map[string]*logStream{}, byID: map[int64]*logStream{}, perFeed: map[string]int{}, perOrg: map[int]int{},
		synced: make(chan struct{}), commits: make(chan struct{}, 1), walDone: make(chan struct{}),
		wake: make(chan struct{}, 1), flushes: make(chan chan struct{}), done: make(chan struct{})}
	ls.cond = sync.NewCond(&ls.mu)
	if err := ls.load(); err != nil {
		sdb.Close()
		return nil, err
	}
	go ls.committer()
	go ls.writer()
	return ls, nil
}

// load reads the streams and the lines not in a chunk yet: a head table's (from a version before the log, or a
// snapshot), which then move into the log, and the log's.
func (ls *logStore) load() error {
	rows, err := ls.sql.Query("SELECT id, org, feed, module, labels, first, last FROM streams")
	if err != nil {
		return err
	}
	for rows.Next() {
		s := &logStream{seen: map[uint64]bool{}}
		var labels string
		if err := rows.Scan(&s.id, &s.org, &s.feed, &s.module, &labels, &s.oldest, &s.newest); err != nil {
			rows.Close()
			return err
		}
		json.Unmarshal([]byte(labels), &s.labels)
		s.org = orgID(s.org)
		ls.streams[streamKey(s.org, s.labels)] = s
		ls.byID[s.id] = s
		ls.perFeed[s.feed]++
		ls.perOrg[s.org]++
		ls.nextID = max(ls.nextID, s.id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Each stream's last chunk, if recent, counts for spotting repeats: agents send again what
	// they sent just before the server stopped, which a clean stop wrote as chunks.
	rows, err = ls.sql.Query("SELECT stream, data FROM chunks WHERE id IN (SELECT max(id) FROM chunks GROUP BY stream) AND t1 > ?",
		time.Now().Add(-time.Hour).UnixNano())
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var data []byte
		if rows.Scan(&id, &data) != nil || ls.byID[id] == nil {
			continue
		}
		entries, _ := decodeChunk(data)
		s := ls.byID[id]
		s.before = make(map[uint64]bool, len(entries))
		for i := range entries {
			s.before[entries[i].hash()] = true
		}
	}
	rows.Close()
	// Seqs go on from the newest a chunk holds: a line read back at or below its stream's chunked seq is in a chunk.
	chunked := map[int64]int64{}
	rows, err = ls.sql.Query("SELECT stream, seq FROM chunked")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			rows.Close()
			return err
		}
		chunked[id] = seq
		ls.nextSeq = max(ls.nextSeq, seq)
	}
	rows.Close()
	heads := map[int64][]logEntry{} // by stream, as read: lines may come twice, and carried ones out of order
	add := func(id int64, e logEntry) {
		ls.nextSeq = max(ls.nextSeq, e.seq)
		if e.seq > chunked[id] {
			heads[id] = append(heads[id], e)
		}
	}
	rows, err = ls.sql.Query("SELECT seq, stream, t, entry FROM head ORDER BY seq")
	if err != nil {
		return err
	}
	tabled := false
	for rows.Next() {
		var e logEntry
		var id int64
		var blob []byte
		if err := rows.Scan(&e.seq, &id, &e.ts, &blob); err != nil {
			rows.Close()
			return err
		}
		tabled = true
		if decodeEntry(blob, &e) == nil {
			add(id, e)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	unstored, deleted := map[int64]*logStream{}, map[int64]bool{} // unstored: streams only the log has (logs.sqlite lost their rows)
	ls.wal.replay(func(s *logStream) {
		if ls.byID[s.id] == nil {
			unstored[s.id] = s
		}
	}, add, func(seq int64) { deleted[seq] = true })
	now := time.Now()
	for id, es := range heads {
		s := ls.byID[id]
		if s == nil {
			if s = unstored[id]; s == nil {
				continue // its stream went (retention): its lines were in chunks
			}
			s.org = orgID(s.org)
			ls.streams[streamKey(s.org, s.labels)] = s
			ls.byID[s.id] = s
			ls.perFeed[s.feed]++
			ls.perOrg[s.org]++
			ls.nextID = max(ls.nextID, s.id)
			ls.newStreams = append(ls.newStreams, s)
		}
		slices.SortFunc(es, func(a, b logEntry) int { return cmp.Compare(a.seq, b.seq) })
		for i, e := range es {
			if deleted[e.seq] || i > 0 && es[i-1].seq == e.seq {
				continue
			}
			if len(s.head) == 0 {
				s.since = now
			}
			s.head = append(s.head, e)
			s.saw(e.ts)
			s.bytes += e.size()
			s.last = now
			s.seen[e.hash()] = true
			ls.memory += int64(e.size())
		}
	}
	ls.committed.Store(ls.nextSeq)
	if tabled { // the head table's lines into the log, then out of the table
		if err := ls.wal.carry(ls.headLines(math.MaxInt64)); err != nil {
			log.Printf("log store: the head table's lines stay there: %v", err)
		} else if _, err := ls.sql.Exec("DELETE FROM head"); err != nil {
			log.Printf("log store: %v", err)
		}
	}
	return nil
}

// headLines is a copy of the lines in heads up to seq, stream by stream.
func (ls *logStore) headLines(seq int64) []walRow {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var rows []walRow
	for _, s := range ls.byID {
		for _, e := range s.head {
			if e.seq > seq {
				break
			}
			rows = append(rows, walRow{s: s, e: e})
		}
	}
	return rows
}

// labelKey is a set of labels as one string, the same for the same labels in any order.
func labelKey(labels map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		b.WriteString(k)
		b.WriteByte(0)
		b.WriteString(labels[k])
		b.WriteByte(0)
	}
	return b.String()
}

// streamKey is labelKey for a stream of an organization. Only the server's own feeds have streams of several.
func streamKey(org int, labels map[string]string) string {
	if org <= 1 {
		return labelKey(labels)
	}
	return strconv.Itoa(org) + "\x00" + labelKey(labels) // no label name starts with a digit
}

// define records whether a module writes logs, spans or profiles, and how.
func (ls *logStore) define(module string, m *Manifest) {
	ls.smu.Lock()
	defer ls.smu.Unlock()
	if m.Logs != nil {
		ls.specs[module] = m.Logs
	} else {
		delete(ls.specs, module)
	}
	if m.Traces != nil || m.Profiles != nil {
		ls.sigs[module] = [2]*SignalSpec{m.Traces, m.Profiles}
	} else {
		delete(ls.sigs, module)
	}
}

// spec returns how a module's messages are log lines, or nil when it doesn't write logs.
func (ls *logStore) spec(module string) *LogSpec {
	ls.smu.RLock()
	defer ls.smu.RUnlock()
	return ls.specs[module]
}

func (ls *logStore) allSpecs() map[string]*LogSpec {
	ls.smu.RLock()
	defer ls.smu.RUnlock()
	return maps.Clone(ls.specs)
}

// A rateGate holds a feed to its lines a second, by making it wait rather than dropping lines,
// so the wait reaches back to the agent and the module, as the upload limit does.
type rateGate struct {
	mu   sync.Mutex
	next time.Time // when the next line may come
}

func (g *rateGate) wait(n int, rate int64) {
	if rate <= 0 || n == 0 {
		return
	}
	g.mu.Lock()
	now := time.Now()
	if g.next.Before(now.Add(-time.Second)) {
		g.next = now.Add(-time.Second) // a quiet while allows a burst of one second's worth
	}
	g.next = g.next.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
	wait := g.next.Sub(now)
	g.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

// append saves lines of a feed. It waits while the feed is over its lines a second, while too
// much is waiting to be written, or while memory is twice over its limit (when writing fails,
// say), so the wait reaches back to the sources instead of filling memory. A feed over its
// number of streams has the labels of new combinations moved into the lines' fields; the
// error says so.
func (ls *logStore) append(feed, module string, lines []parsedLine) error {
	_, err := ls.appendLines(1, feed, module, lines, true)
	return err
}

// appendLines is append for an organization's feed, without the lines-a-second limit unless limit. It
// returns the seq of the last line it added: once saved reaches it, the lines are safe (0: nothing to wait for).
func (ls *logStore) appendLines(org int, feed, module string, lines []parsedLine, limit bool) (last int64, err error) {
	r := ls.rules.Load()
	if limit {
		ls.rateGate("", org, feed).wait(len(lines), r.MaxLogRate)
	}
	if ls.cluster != nil { // cluster_logs.go: to the streams' ingesters, this one or others
		return ls.cluster.append(org, feed, module, lines)
	}
	return ls.appendLocal(org, feed, module, lines, r.MaxStreams)
}

// rateGate is a feed's gate for what (lines "", "spans"), made on first use.
func (ls *logStore) rateGate(what string, org int, feed string) *rateGate {
	key := what + " " + feed
	if org > 1 { // the server's own feeds are one per organization
		key = what + " " + strconv.Itoa(org) + " " + feed
	}
	ls.rmu.Lock()
	defer ls.rmu.Unlock()
	g := ls.rates[key]
	if g == nil {
		g = &rateGate{}
		ls.rates[key] = g
	}
	return g
}

// appendLocal adds lines to this store, giving a feed at most maxStreams streams (0: no limit) and its
// organization at most its limit, unless maxStreams is 0.
func (ls *logStore) appendLocal(org int, feed, module string, lines []parsedLine, maxStreams int) (last int64, err error) {
	defer ls.cacheWrote(feed, lines) // after they're in: a query that began before must not be kept
	org, orgMax := orgID(org), 0
	if ls.orgStreams != nil && maxStreams > 0 {
		orgMax = ls.orgStreams(org)
	}
	r := ls.rules.Load()
	now := time.Now()
	fast := r.LogDurability == "fast" // the head isn't written, only chunks
	var stripped int
	ls.mu.Lock()
	for (ls.pendBytes > maxLogPending || ls.memory > 2*r.MaxLogMemory) && !ls.closed {
		ls.cond.Wait()
	}
	if ls.closed {
		ls.mu.Unlock()
		return 0, errors.New("the log store is closed")
	}
	var prev map[string]string // the last line's labels and stream: a push's lines come stream by stream
	var prevS *logStream
	for _, l := range lines {
		var s *logStream
		if prevS != nil && (sameMap(l.labels, prev) || maps.Equal(l.labels, prev)) {
			s = prevS
		} else if s = ls.streamFor(org, feed, module, l.labels, maxStreams, orgMax); s != nil {
			prev, prevS = l.labels, s
		} else {
			stripped++
			stripLabels(&l)
			s = ls.streamFor(org, feed, module, l.labels, 0, 0)
		}
		e := logEntry{ts: l.ts, line: l.line, fields: l.fields}
		h := e.hash()
		if s.seen[h] || s.before[h] { // the same line again, like a module restarted from an older point
			continue
		}
		ls.nextSeq++
		e.seq = ls.nextSeq
		last = e.seq
		ls.appended.Add(1)
		if len(s.head) == 0 {
			s.since = now
		}
		s.head = append(s.head, e)
		s.saw(e.ts)
		s.seen[h] = true
		s.bytes += e.size()
		s.last = now
		ls.memory += int64(e.size())
		ls.tellTails(s, e)
		ls.pending = append(ls.pending, walRow{s: s, e: e, noWrite: fast})
		if !fast {
			ls.pendBytes += e.size()
		}
	}
	full := orgMax > 0 && ls.perOrg[org] >= orgMax
	burst := ls.pendBytes >= maxLogPending/32
	ls.mu.Unlock()
	if burst || fast { // to the log now rather than within a second, before appends wait for it; "fast" is only counted
		ls.commit()
	}
	ls.poke()
	if stripped > 0 && full {
		return last, partlySaved(fmt.Sprintf("over the organization's limit of %d streams: lines with new label combinations are saved with their labels as fields", orgMax))
	}
	if stripped > 0 {
		return last, partlySaved(fmt.Sprintf("over %d label combinations: lines with new ones are saved with their labels as fields", maxStreams))
	}
	return last, nil
}

// saw widens the stream's oldest and newest to a line's time. The caller holds mu.
func (s *logStream) saw(ts int64) {
	if s.oldest == 0 || ts < s.oldest {
		s.oldest = ts
	}
	s.newest = max(s.newest, ts)
}

// refreshTimes sets each stream's first and last (and oldest and newest) to its chunks' and head's, for after
// retention, deletes or rewrites changed its chunks: two index lookups a stream.
func (ls *logStore) refreshTimes() error {
	ls.fmu.Lock() // no flush moves lines from a head to a chunk meanwhile
	defer ls.fmu.Unlock()
	if _, err := ls.sql.Exec(`UPDATE streams SET first = coalesce((SELECT min(t0) FROM chunks WHERE stream = streams.id), 0),
		last = coalesce((SELECT max(t1) FROM chunks WHERE stream = streams.id), 0)`); err != nil {
		return err
	}
	rows, err := ls.sql.Query("SELECT id, first, last FROM streams")
	if err != nil {
		return err
	}
	defer rows.Close()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for rows.Next() {
		var id, first, last int64
		if rows.Scan(&id, &first, &last) != nil {
			continue
		}
		if s := ls.byID[id]; s != nil {
			s.oldest, s.newest = first, last
			for i := range s.head {
				s.saw(s.head[i].ts)
			}
		}
	}
	return rows.Err()
}

// partlySaved is an error for lines that were saved, but not quite as sent.
type partlySaved string

func (e partlySaved) Error() string { return string(e) }

// stripLabels moves a line's labels but its level and the hidden ones (__kind, __type__; spanstore.go) into its
// fields, for a feed over its streams.
func stripLabels(l *parsedLine) {
	fields := map[string]any{}
	json.Unmarshal(l.fields, &fields)
	kept := map[string]string{}
	for k, v := range l.labels {
		if k == "level" || strings.HasPrefix(k, "__") {
			kept[k] = v
		} else {
			fields[k] = v
		}
	}
	l.fields, _ = json.Marshal(fields)
	l.labels = kept
}

// streamLabels are the labels of a feed's stream for a line's labels: those, and the built-in ones.
func streamLabels(feed, module string, labels map[string]string) map[string]string {
	all := maps.Clone(labels)
	if all == nil {
		all = map[string]string{}
	}
	all["feed"], all["module"] = feed, module
	if src, _, _ := strings.Cut(feed, "/"); src != "server" && src != "*" {
		all["agent"] = src
	}
	return all
}

// streamFor returns an organization's stream for these labels, creating it unless the feed already
// has max streams or the organization orgMax (0: no limit). The caller holds mu.
func (ls *logStore) streamFor(org int, feed, module string, labels map[string]string, max, orgMax int) *logStream {
	all := streamLabels(feed, module, labels)
	key := streamKey(org, all)
	if s := ls.streams[key]; s != nil {
		return s
	}
	if max > 0 && ls.perFeed[feed] >= max || orgMax > 0 && ls.perOrg[org] >= orgMax {
		return nil
	}
	ls.nextID++
	s := &logStream{id: ls.nextID, org: org, feed: feed, module: module, labels: all, seen: map[uint64]bool{}}
	ls.streams[key] = s
	ls.byID[s.id] = s
	ls.perFeed[feed]++
	ls.perOrg[org]++
	ls.newStreams = append(ls.newStreams, s)
	return s
}

func (ls *logStore) poke() {
	select {
	case ls.wake <- struct{}{}:
	default:
	}
}

func (ls *logStore) commit() {
	select {
	case ls.commits <- struct{}{}:
	default:
	}
}

// logDeleted notes in the log, after them, that lines were deleted, so they aren't read back. The caller holds mu.
func (ls *logStore) logDeleted(seqs []int64) {
	ls.nextSeq++
	ls.pending = append(ls.pending, walRow{e: logEntry{seq: ls.nextSeq}, gone: seqs})
	ls.commit()
}

// committer writes lines to the log a batch at a time: at once when someone waits for them (a push, a cluster's
// write, sync), and else within a second, which is all agents need (their acks come every second, and they keep
// their lines until then), so a trickle of lines costs one fsync a second, not one a line. Lines that come while a
// batch is synced go in the next, so pushes waiting together share one fsync. committed moves on once a batch is on
// disk. With "fast" durability nothing is written, and lines are only counted, in order.
func (ls *logStore) committer() {
	defer close(ls.walDone)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ls.commits:
		case <-tick.C:
		}
		for {
			ls.mu.Lock()
			rows, closed := ls.pending, ls.closed
			ls.pending, ls.spare, ls.pendBytes = ls.spare, nil, 0
			ls.cond.Broadcast()
			ls.mu.Unlock()
			if len(rows) == 0 {
				if closed {
					return
				}
				break
			}
			if err := ls.wal.write(rows); err != nil { // back in front, to try again; pending's limit holds appends meanwhile
				log.Printf("log store: %d lines not written to the log yet: %v", len(rows), err)
				ls.mu.Lock()
				ls.pending = append(rows, ls.pending...)
				for _, r := range rows {
					if !r.noWrite {
						ls.pendBytes += r.e.size()
					}
				}
				ls.mu.Unlock()
				if closed {
					return
				}
				break // the next tick tries again
			}
			ls.mu.Lock()
			ls.committed.Store(rows[len(rows)-1].e.seq) // rows are in seq order: everything up to the last is safe
			close(ls.synced)
			ls.synced = make(chan struct{})
			if cap(rows) <= 1<<16 { // for the batch after next, rather than growing a new one
				clear(rows)
				ls.spare = rows[:0]
			}
			ls.mu.Unlock()
		}
	}
}

// waitCommitted waits until the lines up to seq are in the log (with "fast", counted), the store has stopped, or
// ctx is done.
func (ls *logStore) waitCommitted(ctx context.Context, seq int64) error {
	if ls.committed.Load() < seq {
		ls.commit() // someone waits: now, not within a second
	}
	for {
		ls.mu.Lock()
		synced := ls.synced
		ls.mu.Unlock()
		if ls.committed.Load() >= seq {
			return nil
		}
		select {
		case <-synced:
		case <-ls.walDone:
			if ls.committed.Load() >= seq {
				return nil
			}
			return errors.New("the log store is closed")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// waitSaved waits until the lines of the seq appendLines returned are safe, for a push to be answered only then:
// with "safe" durability once they're in the log (in a cluster, once enough owners have them in theirs). With
// "fast" there's nothing to wait for.
func (ls *logStore) waitSaved(ctx context.Context, seq int64) error {
	if seq <= 0 || ls.rules.Load().LogDurability == "fast" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	if ls.cluster == nil {
		return ls.waitCommitted(ctx, seq)
	}
	for {
		saved, failed := ls.cluster.saved()
		if failed != nil && failed(seq) {
			return errors.New("the lines reached too few ingesters")
		}
		if saved >= seq {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// writer writes new streams, turns heads into chunks when they're due, and trims the log.
func (ls *logStore) writer() {
	defer close(ls.done)
	var replies []chan struct{}
	for {
		ls.mu.Lock()
		closed := ls.closed
		ls.mu.Unlock()
		if closed {
			<-ls.walDone // every line is in the log (or counted) before the last flush
		}
		ls.fmu.Lock()
		ls.flushDueLocked(closed) // a clean stop writes every head as chunks, whatever the durability
		ls.trimWAL()
		ls.fmu.Unlock()
		for _, r := range replies {
			close(r)
		}
		replies = nil
		if closed {
			return
		}
		select {
		case <-ls.wake:
			select { // let a burst gather, unless someone waits
			case r := <-ls.flushes:
				replies = append(replies, r)
			case <-time.After(200 * time.Millisecond):
			}
		case r := <-ls.flushes:
			replies = append(replies, r)
		case <-time.After(time.Second):
		}
	}
}

// writeStreams writes new streams to logs.sqlite; those that fail stay new, to try again. The caller holds fmu.
func (ls *logStore) writeStreams() error {
	ls.mu.Lock()
	streams := ls.newStreams
	ls.newStreams = nil
	ls.mu.Unlock()
	if len(streams) == 0 {
		return nil
	}
	err := func() error {
		tx, err := ls.sql.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, s := range streams {
			labels, _ := json.Marshal(s.labels)
			if _, err := tx.Exec("INSERT INTO streams (id, org, feed, module, labels) VALUES (?, ?, ?, ?, ?)", s.id, orgID(s.org), s.feed, s.module, string(labels)); err != nil {
				return err
			}
			for k, v := range s.labels {
				if _, err := tx.Exec("INSERT OR IGNORE INTO stream_labels (org, name, value, stream) VALUES (?, ?, ?, ?)", orgID(s.org), k, v, s.id); err != nil {
					return err
				}
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		ls.mu.Lock()
		ls.newStreams = append(streams, ls.newStreams...)
		ls.mu.Unlock()
	}
	return err
}

// insertHead writes lines to a head table, headRows to a statement: far fewer statements to run than rows.
func insertHead(tx *sql.Tx, rows []walRow) error {
	var args []any
	stmts := map[int]*sql.Stmt{}
	insert := func() error {
		n := len(args) / 4
		if stmts[n] == nil {
			st, err := tx.Prepare("INSERT OR IGNORE INTO head (seq, stream, t, entry) VALUES " + strings.Repeat("(?, ?, ?, ?), ", n-1) + "(?, ?, ?, ?)")
			if err != nil {
				return err
			}
			stmts[n] = st
		}
		_, err := stmts[n].Exec(args...)
		args = args[:0]
		return err
	}
	for _, r := range rows {
		if args = append(args, r.e.seq, r.s.id, r.e.ts, appendEntry(nil, &r.e)); len(args) == 4*headRows {
			if err := insert(); err != nil {
				return err
			}
		}
	}
	if len(args) > 0 {
		return insert()
	}
	return nil
}

// headRows is how many head rows insertHead inserts with one statement.
const headRows = 64

// trimWAL removes the log's oldest segments whose lines are all in chunks (or deleted), once logs.sqlite has those
// chunks on disk. Past twice the memory for recent lines (at least 64 MB), it first writes the lines of the oldest
// segments that are still in heads again at the end, so those segments go too: one quiet stream's line would keep
// every segment after it. The caller holds fmu.
func (ls *logStore) trimWAL() {
	if ls.wal.size() == 0 {
		return
	}
	ls.mu.Lock()
	oldest := int64(math.MaxInt64) // in a head; heads are in seq order
	for _, s := range ls.byID {
		if len(s.head) > 0 {
			oldest = min(oldest, s.head[0].seq)
		}
	}
	ls.mu.Unlock()
	n := ls.wal.removable(oldest - 1)
	if k, cut := ls.wal.over(n, max(walMin, 2*ls.rules.Load().MaxLogMemory)); k > n {
		if err := ls.wal.carry(ls.headLines(cut)); err != nil {
			log.Printf("log store: the log's oldest lines not written again: %v", err)
		} else {
			n = k
		}
	}
	if n > 0 && ls.chunksOnDisk() {
		if err := ls.wal.drop(n); err != nil {
			log.Printf("log store: %v", err)
		}
	}
}

// chunksOnDisk checkpoints logs.sqlite's own WAL, and says whether everything committed there is on disk (with
// synchronous=NORMAL commits aren't synced, a checkpoint is), so log segments of lines now in chunks may go.
func (ls *logStore) chunksOnDisk() bool {
	for _, mode := range []string{"PASSIVE", "FULL"} { // a passive one leaves frames that readers still use
		var busy, frames, done int
		if err := ls.sql.QueryRow("PRAGMA wal_checkpoint("+mode+")").Scan(&busy, &frames, &done); err != nil {
			log.Printf("log store: %v", err)
			return false
		}
		if busy == 0 && frames == done {
			return true
		}
	}
	return false
}

// flushDue turns due heads into chunks: big, old or quiet ones, then the biggest while memory
// is over its limit. all flushes every head, once the lines so far are in the log.
func (ls *logStore) flushDue(all bool) {
	if all {
		ls.mu.Lock()
		seq := ls.nextSeq
		ls.mu.Unlock()
		ls.waitCommitted(context.Background(), seq)
	}
	ls.fmu.Lock()
	defer ls.fmu.Unlock()
	ls.flushDueLocked(all)
}

// flushDueLocked is flushDue, and writes new streams first, for a caller holding fmu.
func (ls *logStore) flushDueLocked(all bool) {
	if err := ls.writeStreams(); err != nil {
		log.Printf("log store: new streams not written yet: %v", err)
	}
	r := ls.rules.Load()
	age := time.Duration(r.LogChunkAge) * time.Second
	if r.LogDurability == "fast" { // what's in memory is lost in a crash: as little as before the rule
		age = min(age, chunkAge)
	}
	now := time.Now()
	ls.mu.Lock()
	committed := ls.committed.Load()
	var due, rest []*logStream
	mem := ls.memory
	for _, s := range ls.byID {
		switch {
		case len(s.head) == 0 || s.head[0].seq > committed:
		case all || int64(s.bytes) >= r.LogChunk || now.Sub(s.since) >= age || now.Sub(s.last) >= age/3:
			due = append(due, s)
			mem -= int64(s.bytes)
		default:
			rest = append(rest, s)
		}
	}
	if mem > r.MaxLogMemory {
		slices.SortFunc(rest, func(a, b *logStream) int { return cmp.Compare(b.bytes, a.bytes) })
		for _, s := range rest {
			if mem <= r.MaxLogMemory*8/10 {
				break
			}
			due = append(due, s)
			mem -= int64(s.bytes)
		}
	}
	ls.mu.Unlock()
	if err := ls.flushStreams(due); err != nil {
		log.Printf("log store: %v", err)
	}
}

// flush writes the written part of a stream's head as a chunk. The caller holds fmu.
func (ls *logStore) flush(s *logStream) error { return ls.flushStreams([]*logStream{s}) }

// flushBatch is how many chunks flushStreams saves in one transaction.
const flushBatch = 256

// A flushing is the written part of a stream's head on its way to a chunk.
type flushing struct {
	s            *logStream
	n            int        // the lines at the start of its head it holds
	entries      []logEntry // a copy of them, oldest first once compressed
	size         int
	maxSeq       int64
	data, filter []byte
	err          error
}

// flushStreams writes the written part of each stream's head (the lines in the log, or with "fast" counted) as a
// chunk: copied under mu, compressed in parallel and saved without a lock, flushBatch to a transaction, so a busy
// store commits (and checkpoints its WAL) once a round, not once a chunk. The lines leave their heads only as the
// chunks are committed (saveChunks): one that isn't saved leaves them there, to try again. The caller holds fmu.
func (ls *logStore) flushStreams(streams []*logStream) error {
	var errs []error
	for len(streams) > 0 {
		batch := streams[:min(len(streams), flushBatch)]
		streams = streams[len(batch):]
		var fs []*flushing
		ls.mu.Lock()
		committed := ls.committed.Load()
		for _, s := range batch {
			if slices.Contains(ls.newStreams, s) {
				continue // a chunk's stream must be in logs.sqlite first
			}
			if f := takeHead(s, committed); f != nil {
				fs = append(fs, f)
			}
		}
		ls.mu.Unlock()
		var wg sync.WaitGroup
		sem := make(chan struct{}, runtime.GOMAXPROCS(0))
		for _, f := range fs {
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				slices.SortStableFunc(f.entries, func(a, b logEntry) int { return cmp.Compare(a.ts, b.ts) })
				if f.data, f.err = ls.encodeChunk(f.entries); f.err == nil {
					f.filter = chunkFilter(f.s.labels, f.entries) // spanstore.go
				}
			})
		}
		wg.Wait()
		err := ls.saveChunks(fs)
		for _, f := range fs {
			if e := cmp.Or(f.err, err); e != nil { // still in the head, to try again
				errs = append(errs, fmt.Errorf("stream %d: %d lines not written as a chunk: %w", f.s.id, len(f.entries), e))
			}
		}
	}
	return errors.Join(errs...)
}

// takeHead copies the start of a stream's head up to seq committed for a chunk, nil if there's none. The caller
// holds mu.
func takeHead(s *logStream, committed int64) *flushing {
	n, _ := slices.BinarySearchFunc(s.head, committed+1, func(e logEntry, seq int64) int { return cmp.Compare(e.seq, seq) })
	if n == 0 {
		return nil
	}
	f := &flushing{s: s, n: n, entries: slices.Clone(s.head[:n]), maxSeq: s.head[n-1].seq}
	for i := range f.entries {
		f.size += f.entries[i].size()
	}
	return f
}

// saveChunks keeps the chunks compressed without error here, in one transaction with each stream's chunked seq, and
// takes their lines out of the heads under wmu as it commits: a reader finds each line in its head or in its chunk,
// never in neither, nor in both. Inserting happens before, without wmu: fmu keeps the heads' starts as they were
// taken. In shared storage they're held until their streams' owners upload them (cluster_logs_shared.go). The caller
// holds fmu.
//
// SQLite checkpoints its WAL in the commit that makes it long (1000 pages), which would be under wmu, holding queries
// back: this connection's commits don't, and it checkpoints once it has written as much, after letting wmu go.
func (ls *logStore) saveChunks(fs []*flushing) error {
	ctx := context.Background()
	conn, err := ls.sql.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA wal_autocheckpoint = 0"); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, "PRAGMA wal_autocheckpoint = 1000") // SQLite's default, for the pool's other uses
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	written := 0
	for _, f := range fs {
		if f.err != nil {
			continue
		}
		written += len(f.data) + len(f.filter)
		t0, t1 := f.entries[0].ts, f.entries[len(f.entries)-1].ts
		if _, err := tx.Exec("INSERT INTO chunks (stream, t0, t1, lines, bytes, filter, data) VALUES (?, ?, ?, ?, ?, ?, ?)", f.s.id, t0, t1, len(f.entries), f.size, f.filter, f.data); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO chunked (stream, seq) VALUES (?1, ?2) ON CONFLICT (stream) DO UPDATE SET seq = max(seq, ?2)", f.s.id, f.maxSeq); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE streams SET first = CASE WHEN first = 0 OR first > ?1 THEN ?1 ELSE first END, last = max(last, ?2) WHERE id = ?3", t0, t1, f.s.id); err != nil {
			return err
		}
	}
	ls.wmu.Lock()
	if err := tx.Commit(); err != nil {
		ls.wmu.Unlock()
		return err
	}
	ls.takeChunked(fs)
	ls.wmu.Unlock()
	if ls.unchecked += written; ls.unchecked >= 1000*4096 {
		if _, err := conn.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
			log.Printf("log store: %v", err)
		}
		ls.unchecked = 0
	}
	return nil
}

// takeChunked takes the lines of chunks saveChunks committed out of their heads. The caller holds wmu.
func (ls *logStore) takeChunked(fs []*flushing) {
	now := time.Now()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for _, f := range fs {
		if f.err != nil {
			continue
		}
		s := f.s
		s.head = slices.Clone(s.head[f.n:])
		s.bytes -= f.size
		ls.memory -= int64(f.size)
		s.before, s.seen = s.seen, make(map[uint64]bool, len(s.head))
		for i := range s.head {
			s.seen[s.head[i].hash()] = true
		}
		if len(s.head) > 0 {
			s.since = now
		}
	}
	ls.cond.Broadcast() // memory went down
}

// appendEntry adds a line and its fields: their lengths as varints, then their bytes.
func appendEntry(b []byte, e *logEntry) []byte {
	b = binary.AppendUvarint(b, uint64(len(e.line)))
	b = append(b, e.line...)
	b = binary.AppendUvarint(b, uint64(len(e.fields)))
	return append(b, e.fields...)
}

func decodeEntry(b []byte, e *logEntry) error {
	line, b, ok := takeBytes(b)
	fields, _, ok2 := takeBytes(b)
	if !ok || !ok2 {
		return errors.New("damaged line")
	}
	e.line = string(line)
	if len(fields) > 0 {
		e.fields = slices.Clone(fields)
	}
	return nil
}

func takeBytes(b []byte) (v, rest []byte, ok bool) {
	n, k := binary.Uvarint(b)
	if k <= 0 || uint64(len(b)-k) < n {
		return nil, nil, false
	}
	return b[k : k+int(n)], b[k+int(n):], true
}

// encodeChunk compresses lines (oldest first): as LZ4 if the newest is younger than the rule's time in the fast
// format, else as deflate (chunkcodec.go).
func (ls *logStore) encodeChunk(entries []logEntry) ([]byte, error) {
	newest := int64(math.MinInt64)
	for i := range entries {
		newest = max(newest, entries[i].ts)
	}
	if len(entries) > 0 && newest >= ls.fastSince(time.Now()) {
		return encodeChunkFast(entries), nil
	}
	return encodeChunkDeflate(entries)
}

// encodeChunkDeflate is encodeChunk's deflate format, the only one before LZ4: each line's time as a varint of its
// distance from the one before (the first's from 0), then the line as appendEntry writes it, all deflated.
func encodeChunkDeflate(entries []logEntry) ([]byte, error) {
	var raw []byte
	var prev int64
	for i := range entries {
		raw = binary.AppendVarint(raw, entries[i].ts-prev)
		prev = entries[i].ts
		raw = appendEntry(raw, &entries[i])
	}
	var out bytes.Buffer
	w, _ := flate.NewWriter(&out, flate.DefaultCompression)
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decodeChunk(data []byte) ([]logEntry, error) {
	return decodeChunkIn(data, math.MinInt64, math.MaxInt64)
}

// Decompressors and buffers for decodeChunkIn to use again: a new flate reader clears tens of KB, and a buffer grown
// to a chunk's size saves growing one each time.
var (
	inflaters sync.Pool // io.ReadCloser, flate.Resetter
	rawChunks = sync.Pool{New: func() any { return new(bytes.Buffer) }}
)

// decodeChunkIn is decodeChunk keeping only the lines in [from, to): the others aren't copied out.
func decodeChunkIn(data []byte, from, to int64) ([]logEntry, error) {
	if len(data) > 0 && data[0] == chunkLZ4 {
		return decodeChunkFastIn(data, from, to)
	}
	zr, _ := inflaters.Get().(io.ReadCloser)
	if zr == nil {
		zr = flate.NewReader(bytes.NewReader(data))
	} else if err := zr.(flate.Resetter).Reset(bytes.NewReader(data), nil); err != nil {
		return nil, err
	}
	buf := rawChunks.Get().(*bytes.Buffer)
	buf.Reset()
	_, err := buf.ReadFrom(zr)
	inflaters.Put(zr)
	defer func() {
		if buf.Cap() <= 8<<20 { // not the odd huge one
			rawChunks.Put(buf)
		}
	}()
	if err != nil {
		return nil, err
	}
	return chunkLines(nil, buf.Bytes(), from, to)
}

// chunkLines appends to out the lines in [from, to) of a chunk's uncompressed bytes.
func chunkLines(out []logEntry, raw []byte, from, to int64) ([]logEntry, error) {
	var ts int64
	for len(raw) > 0 {
		d, k := binary.Varint(raw)
		if k <= 0 {
			return out, errors.New("damaged chunk")
		}
		ts += d
		raw = raw[k:]
		line, rest, ok := takeBytes(raw)
		fields, rest, ok2 := takeBytes(rest)
		if !ok || !ok2 {
			return out, errors.New("damaged chunk")
		}
		raw = rest
		if ts < from || ts >= to {
			continue
		}
		e := logEntry{ts: ts, line: string(line)}
		if len(fields) > 0 {
			e.fields = slices.Clone(fields)
		}
		out = append(out, e)
	}
	return out, nil
}

// feeds lists the feeds with streams, and each one's module.
func (ls *logStore) feeds() map[string]string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	out := map[string]string{}
	for _, s := range ls.byID {
		out[s.feed] = s.module
	}
	return out
}

type orgFeed struct {
	org  int
	feed string
}

// orgFeeds is feeds by organization, each with its module: the server's own feeds have streams of several.
func (ls *logStore) orgFeeds() map[orgFeed]string {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	out := map[orgFeed]string{}
	for _, s := range ls.byID {
		out[orgFeed{s.org, s.feed}] = s.module
	}
	return out
}

// recent returns a feed's newest n lines, oldest first.
func (ls *logStore) recent(feed string, n int) ([]parsedLine, error) { return ls.recentIn(0, feed, n) }

// recentIn is recent for an organization's lines of the feed; 0: every organization's.
func (ls *logStore) recentIn(org int, feed string, n int) ([]parsedLine, error) {
	if n <= 0 {
		return nil, nil
	}
	streams := slices.DeleteFunc(ls.streamsWhere(func(l map[string]string) bool { return l["feed"] == feed && l["__kind"] == "" }),
		func(s *logStream) bool { return !sameOrg(org, orgID(s.org)) })
	var out []parsedLine
	err := ls.lines(context.Background(), streams, 0, math.MaxInt64, true, func(s *logStream, e *logEntry) bool {
		labels := maps.Clone(s.labels)
		delete(labels, "feed")
		delete(labels, "module")
		delete(labels, "agent")
		out = append(out, parsedLine{labels: labels, ts: e.ts, line: e.line, fields: e.fields})
		return len(out) < n
	})
	slices.Reverse(out)
	return out, err
}

// retain deletes what's due at now (unix seconds): chunks past their feed's time (keep returns
// seconds, 0 = forever), then the oldest on local disk while the store is over its size limit,
// then streams left with no lines. Chunks in a bucket leave their key for the bucket loop.
func (ls *logStore) retain(now int64, keep func(feed, module string) int64) error {
	var errs []error
	for feed, module := range ls.feeds() {
		if k := keep(feed, module); k > 0 {
			_, err := ls.sql.Exec("DELETE FROM chunks WHERE t1 < ? AND stream IN (SELECT id FROM streams WHERE feed = ?)", (now-k)*1e9, feed)
			errs = append(errs, err)
		}
	}
	if limit := ls.rules.Load().MaxLogStore; limit > 0 {
		for i := 0; i < 100; i++ {
			used := ls.used()
			var total int64 // chunks in the bucket take no space here
			ls.sql.QueryRow("SELECT count(*) FROM chunks WHERE key IS NULL").Scan(&total)
			if used <= limit*9/10 || total == 0 {
				break
			}
			n := min(total, max(1, (used-limit*9/10)*total/used+1))
			_, err := ls.sql.Exec("DELETE FROM chunks WHERE id IN (SELECT id FROM chunks WHERE key IS NULL ORDER BY t1 LIMIT ?)", n)
			if err != nil {
				errs = append(errs, err)
				break
			}
		}
	}
	ls.fmu.Lock() // no flush is between a stream's head and its chunk while this looks
	defer ls.fmu.Unlock()
	ls.wmu.Lock()
	rows, err := ls.sql.Query("SELECT id FROM streams WHERE NOT EXISTS (SELECT 1 FROM chunks WHERE stream = streams.id)")
	if err == nil {
		var empty []int64
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			empty = append(empty, id)
		}
		rows.Close()
		cutoff := time.Now().Add(-time.Hour)
		for _, id := range empty {
			ls.mu.Lock()
			s := ls.byID[id]
			gone := s != nil && len(s.head) == 0 && s.last.Before(cutoff) && !slices.Contains(ls.newStreams, s)
			if gone {
				delete(ls.byID, id)
				delete(ls.streams, streamKey(s.org, s.labels))
				ls.perFeed[s.feed]--
				ls.perOrg[s.org]--
			}
			ls.mu.Unlock()
			if gone {
				_, err := ls.sql.Exec("DELETE FROM stream_labels WHERE stream = ?", id)
				if err == nil {
					_, err = ls.sql.Exec("DELETE FROM streams WHERE id = ?", id)
				}
				errs = append(errs, err)
			}
		}
	} else {
		errs = append(errs, err)
	}
	ls.wmu.Unlock()
	var pages, free int64
	ls.sql.QueryRow("PRAGMA page_count").Scan(&pages)
	ls.sql.QueryRow("PRAGMA freelist_count").Scan(&free)
	if free > pages/4 {
		_, err := ls.sql.Exec("PRAGMA incremental_vacuum")
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// used returns the bytes the store's data takes, not counting free pages it will reuse.
func (ls *logStore) used() int64 {
	var pages, free, size int64
	ls.sql.QueryRow("PRAGMA page_count").Scan(&pages)
	ls.sql.QueryRow("PRAGMA freelist_count").Scan(&free)
	ls.sql.QueryRow("PRAGMA page_size").Scan(&size)
	return (pages - free) * size
}

// sync waits until everything appended so far is in the log (with "fast", counted), and new streams are in
// logs.sqlite after a round of the writer's.
func (ls *logStore) sync() {
	ls.mu.Lock()
	seq := ls.nextSeq
	ls.mu.Unlock()
	ls.waitCommitted(context.Background(), seq)
	r := make(chan struct{})
	select {
	case ls.flushes <- r:
		<-r
	case <-ls.done:
	}
}

// snapshot writes a consistent copy of the store to the file dst, which must not exist: logs.sqlite, with the lines
// not in a chunk yet in its head table, which a store opening the copy reads back (load). The heads are copied
// first: a line a flush moves into a chunk before the copy of logs.sqlite is in both, and the copy's chunked seqs
// leave it out of the head when it's read back.
func (ls *logStore) snapshot(dst string) error {
	ls.sync()
	heads := ls.headLines(math.MaxInt64)
	if err := private(dst); err != nil {
		return err
	}
	if _, err := ls.sql.Exec("VACUUM INTO ?", dst); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", "file:"+dst)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertHead(tx, heads); err != nil {
		return err
	}
	return tx.Commit()
}

// close writes what's waiting (with "fast" durability, every head as chunks) and closes the store. Once every line
// is in a chunk, the log goes.
func (ls *logStore) close() {
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return
	}
	ls.closed = true
	ls.cond.Broadcast()
	ls.mu.Unlock()
	ls.commit()
	ls.poke()
	<-ls.done
	ls.stopBucket()
	err := ls.sql.Close() // which checkpoints, so the chunks are on disk
	if err != nil {
		log.Printf("log store: %v", err)
	}
	all := err == nil
	ls.mu.Lock()
	for _, s := range ls.byID {
		all = all && len(s.head) == 0
	}
	ls.mu.Unlock()
	ls.wal.close(all)
}

func (s *Server) closeLogStore() {
	if ls := s.hub.logs.Load(); ls != nil {
		ls.close()
	}
}

// replaceLogStore swaps the store for the file src (moved, not copied) and reopens it. Lines
// arriving meanwhile go to the old one and are lost.
func (s *Server) replaceLogStore(src string) error {
	old := s.hub.logs.Load()
	if old == nil {
		return errors.New("the log store isn't open")
	}
	specs := old.allSpecs()
	old.smu.RLock()
	sigs := maps.Clone(old.sigs)
	old.smu.RUnlock()
	old.close()
	for _, ext := range []string{"-wal", "-shm"} {
		os.Remove(old.path + ext)
	}
	err := os.Rename(src, old.path)
	if err == nil { // the old store's log (if a line wasn't in a chunk) is no use to the new file: its streams are another's
		os.RemoveAll(walDir(old.path))
	}
	ls, oerr := newLogStore(old.path, old.rules) // the old file again, if the rename failed
	if oerr != nil {
		s.hub.logs.Store(nil)
		return errors.Join(err, oerr)
	}
	ls.specs, ls.sigs = specs, sigs
	ls.setBucket(old.obj.cur.Load())
	ls.cluster = old.cluster
	ls.orgStreams, ls.sampler = old.orgStreams, old.sampler
	s.hub.logs.Store(ls)
	return err
}

// migrateLogTables moves the rows of a module's history tables, from before it wrote logs,
// into the log store as lines (read with its log spec), then drops the tables.
func migrateLogTables(db *logDB, ls *logStore, module string) error {
	if db.hist.pg {
		// shortcut: in shared storage, old tables of a module that now writes logs stay in PostgreSQL unmoved, as
		// every instance would move them; move them on the rules lease holder if anyone upgrades straight into it.
		return nil
	}
	sp := ls.spec(module)
	tabs := slices.DeleteFunc(db.tablesOf(module), func(td *tableDef) bool { return db.fromOf(module, td.extra) != "" }) // its figures (hub.figures)
	if sp == nil || len(tabs) == 0 {
		return nil
	}
	ls.mu.Lock()
	busy := ls.migrating[module] // another agent connecting with the module already started it
	ls.migrating[module] = true
	ls.mu.Unlock()
	if busy {
		return nil
	}
	defer func() {
		ls.mu.Lock()
		delete(ls.migrating, module)
		ls.mu.Unlock()
	}()
	for _, td := range tabs {
		var after int64 // a thousand rows at a time, so a big table never sits in memory
		for {
			rows, err := db.sql.Query("SELECT rowid, t, feed, "+td.list+" FROM "+quote(td.name)+" WHERE rowid > ? ORDER BY rowid LIMIT 1000", after)
			if err != nil {
				return err
			}
			byFeed := map[string][]parsedLine{}
			n := 0
			for rows.Next() {
				vals := make([]any, 3+len(td.cols))
				ptrs := make([]any, len(vals))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if rows.Scan(ptrs...) != nil {
					continue
				}
				n++
				after, _ = vals[0].(int64)
				t, _ := vals[1].(int64)
				feed, _ := vals[2].(string)
				byFeed[feed] = append(byFeed[feed], sp.parse(td.message(vals[3:]), t, ls.rules.Load().MaxLogLine)...)
			}
			rows.Close()
			for feed, lines := range byFeed {
				// shortcut: in a cluster these stay on this instance, unreplicated, before the table is dropped; send them
				// through appendLines and wait for saved if old tables ever matter there.
				if _, err := ls.appendLocal(1, feed, module, lines, ls.rules.Load().MaxStreams); err != nil { // from before organizations
					log.Printf("log store: moving %s: %v", feed, err)
				}
			}
			if n < 1000 {
				break
			}
		}
		ls.sync()
		db.tmu.Lock()
		_, err := db.sql.Exec("DROP TABLE " + quote(td.name))
		if err == nil {
			tabs := maps.Clone(db.tables[module])
			delete(tabs, td.extra)
			db.tables[module] = tabs
		}
		db.tmu.Unlock()
		if err != nil {
			return err
		}
		log.Printf("log store: moved %s's old table into the log store", td.name)
	}
	_, err := db.sql.Exec("DELETE FROM _feeds WHERE module = ?", module) // nothing of a log module comes back from the history
	return err
}
