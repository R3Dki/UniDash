package unidash

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure Go, so the ARM builds need no C toolchain
)

// The log database is SQLite, data/logdb.sqlite. Each module that declares a table in its
// module.json gets one, named after it ("system", or "weather/daily" for one of several): a row
// per message, with the time (t, unix nanoseconds), the feed and a typed column per declared
// field. Next to them, starting with _: the compressed history (_points, see history.go), which
// module saved which feed (_feeds), when modules failed and worked again (_events), and when
// machines came and went (_availability). Rows are written in batches, at most a second apart,
// so the database keeps up with thousands of messages a second. In a cluster's shared mode, the
// history (the module tables, _points and _feeds) is in PostgreSQL instead (cluster_history.go).
type logDB struct {
	path  string
	rules *atomic.Pointer[Rules]
	sql   *sql.DB
	hist  *sqlDB // where the history is: sql, or PostgreSQL in shared mode

	tmu    sync.RWMutex
	tables map[string]map[string]*tableDef // module → table name ("" for its main table) → table
	keys   map[string][]string             // module → its history's key columns (Manifest.History), kept in _histkeys
	from   map[string]map[string]string    // module → table → the array its rows are the elements of (TableSpec.From), kept in _histfrom
	loaded time.Time                       // when tables was last read from PostgreSQL

	mu      sync.Mutex
	cond    *sync.Cond // signalled when pending shrinks or the database closes
	pending []record
	size    int  // bytes in pending
	closed  bool // no more appends
	wake    chan struct{}
	flushes chan chan struct{} // flush requests: closed once everything appended before is written
	done    chan struct{}      // the writer stopped
	compact chan struct{}      // wakes the history loop: the database is over its size limit
	feeds   map[string]bool
}

type record struct {
	td   *tableDef
	args []any // t, feed, then the table's columns
}

const historySchema = `
CREATE TABLE IF NOT EXISTS _feeds (feed TEXT PRIMARY KEY, module TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _points (feed TEXT NOT NULL, field TEXT NOT NULL, every INTEGER NOT NULL, t INTEGER NOT NULL,
	avg REAL NOT NULL, min REAL NOT NULL, max REAL NOT NULL, n INTEGER NOT NULL, PRIMARY KEY (feed, field, every, t)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _histkeys (module TEXT PRIMARY KEY, keys TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS _histfrom (name TEXT PRIMARY KEY, path TEXT NOT NULL) WITHOUT ROWID;
`

const schema = historySchema + `
CREATE TABLE IF NOT EXISTS _events (t INTEGER NOT NULL, feed TEXT NOT NULL, error TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS _events_feed ON _events (feed, t);
CREATE TABLE IF NOT EXISTS _availability (t INTEGER NOT NULL, who TEXT NOT NULL, up INTEGER NOT NULL, note TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS _availability_who ON _availability (who, t);
`

// sqlTypes maps the column types modules declare to SQLite's. Every column can be NULL: a
// message without the field, or a module told to send only some fields, leaves it empty.
var sqlTypes = map[string]string{"int": "INTEGER", "real": "REAL", "text": "TEXT", "bool": "BOOLEAN"}

// A tableDef is one module table as it is in the database. It's replaced, never changed, when
// columns are added, so rows already waiting keep the one they were checked against.
type tableDef struct {
	name   string     // the module ("system") or module/table ("weather/daily")
	table  string     // its SQL name, quoted: "system", or "unidash/system" in PostgreSQL
	module string     //
	extra  string     // the table's name in the module's "tables"; "" for its main table
	cols   []string   // sorted
	types  []string   // int, real, text or bool, in the order of cols
	paths  [][]string // each column split at its dots
	list   string     // the quoted columns, comma separated
	insert string
}

// quote makes a name safe in SQL. Table and column names are checked first, but a column read from a restored file
// (copyTable) isn't, so a quote in it is doubled.
func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func newTableDef(name string, cols map[string]string, pg bool) *tableDef {
	module, extra, _ := strings.Cut(name, "/")
	td := &tableDef{name: name, table: quote(name), module: module, extra: extra, cols: slices.Sorted(maps.Keys(cols))}
	if pg {
		// shortcut: PostgreSQL cuts names at 63 bytes, so modules and tables with very long names collide there; hash long names if any do.
		td.table = quote("unidash/" + name)
	}
	var q []string
	for _, c := range td.cols {
		td.types = append(td.types, cols[c])
		td.paths = append(td.paths, strings.Split(c, "."))
		q = append(q, quote(c))
	}
	td.list = strings.Join(q, ", ")
	td.insert = "INSERT INTO " + td.table + " (t, feed, " + td.list + ") VALUES (?, ?" + strings.Repeat(", ?", len(q)) + ")"
	return td
}

// field is a column's name in charts and the history: "cpu", or "daily/max" for another table.
func (td *tableDef) field(col string) string {
	if td.extra == "" {
		return col
	}
	return td.extra + "/" + col
}

func (td *tableDef) numeric(i int) bool { return td.types[i] == "int" || td.types[i] == "real" }

// private creates path empty and readable only by its owner, unless it exists. Left to SQLite, it
// (and its -wal and -shm files, which copy its mode) would be readable by everyone.
func private(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// openSQLite opens (creating if needed) a database file with the settings every one here uses.
func openSQLite(path, schema string) (*sql.DB, error) {
	if err := private(path); err != nil {
		return nil, err
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(0)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// auto_vacuum only takes on a new, empty file; it lets the file shrink after big deletions.
	_, err = db.Exec("PRAGMA auto_vacuum = INCREMENTAL")
	if err == nil {
		_, err = db.Exec(schema)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return db, nil
}

func (s *Server) logDBPath() string { return filepath.Join(s.st.dir, "logdb.sqlite") }

// openLogDB opens the log database, makes the modules' tables match their manifests and refills
// the feeds from it. Without it, the server runs on but doesn't save history.
func (s *Server) openLogDB() {
	db, err := newLogDB(s.logDBPath(), &s.rules, s.historyPG())
	if err != nil {
		log.Printf("log database: %v; history won't be saved", err)
		return
	}
	s.hub.db.Store(db)
	s.defineTables(db)
	s.replay()
	if db.hist.pg {
		s.moveHistory(db) // in case switching to shared storage didn't finish
	}
}

// defineTables brings the tables of this server's modules and the connected agents' up to date.
func (s *Server) defineTables(db *logDB) {
	for id, m := range builtinModules {
		if err := db.define(id, m); err != nil {
			log.Printf("log database: %v", err)
		}
	}
	for id, m := range s.modules() {
		if err := db.define(id, &m.Manifest); err != nil {
			log.Printf("log database: module %s: %v", id, err)
		}
	}
	s.mu.Lock()
	agents := slices.Collect(maps.Values(s.agents))
	s.mu.Unlock()
	for _, c := range agents {
		for id, m := range c.mods {
			if err := s.defineFromAgent(db, id, m); err != nil {
				log.Printf("log database: agent %s, module %s: %v", c.name, id, err)
			}
		}
	}
}

// newLogDB opens the log database at path, with the history in PostgreSQL when pg isn't nil.
func newLogDB(path string, rules *atomic.Pointer[Rules], pg *sql.DB) (*logDB, error) {
	sdb, err := openSQLite(path, schema)
	if err != nil {
		return nil, err
	}
	if err := oldFormat(sdb); err != nil {
		sdb.Close()
		return nil, err
	}
	db := &logDB{path: path, rules: rules, sql: sdb, hist: &sqlDB{DB: sdb}, tables: map[string]map[string]*tableDef{}, wake: make(chan struct{}, 1),
		flushes: make(chan chan struct{}), done: make(chan struct{}), compact: make(chan struct{}, 1), feeds: map[string]bool{}}
	if pg != nil {
		if _, err := pg.Exec(pgHistorySchema); err != nil {
			sdb.Close()
			return nil, fmt.Errorf("PostgreSQL: %w", err)
		}
		db.hist = &sqlDB{DB: pg, pg: true}
	}
	db.cond = sync.NewCond(&db.mu)
	rows, err := db.hist.Query("SELECT feed FROM _feeds")
	if err == nil {
		for rows.Next() {
			var f string
			rows.Scan(&f)
			db.feeds[f] = true
		}
		rows.Close()
	}
	if err := db.loadTables(); err != nil {
		sdb.Close()
		return nil, err
	}
	go db.writer()
	return db, nil
}

// oldFormat refuses a log database from before module tables, which kept messages as JSON.
func oldFormat(sdb *sql.DB) error {
	var n int
	sdb.QueryRow("SELECT count(*) FROM sqlite_master WHERE name = 'messages'").Scan(&n)
	if n > 0 {
		return errors.New("logdb.sqlite is from an older version of UniDash; move it away to start a new one")
	}
	return nil
}

// loadTables reads which module tables the history has, and their columns. The caller holds tmu,
// or is opening db.
func (db *logDB) loadTables() error {
	var found map[string]map[string]string
	var err error
	if db.hist.pg {
		found, err = pgHistoryTables(db.hist.DB, "")
	} else {
		found, err = sqliteTables(db.sql)
	}
	if err != nil {
		return err
	}
	tables := map[string]map[string]*tableDef{}
	for name, cols := range found {
		td := newTableDef(name, cols, db.hist.pg)
		if tables[td.module] == nil {
			tables[td.module] = map[string]*tableDef{}
		}
		tables[td.module][td.extra] = td
	}
	keys := map[string][]string{} // kept in the database: whoever compacts may not know the module's manifest
	if rows, err := db.hist.Query("SELECT module, keys FROM _histkeys"); err == nil {
		for rows.Next() {
			var m, k string
			if rows.Scan(&m, &k) == nil && k != "" {
				keys[m] = strings.Split(k, ",")
			}
		}
		rows.Close()
	}
	from := map[string]map[string]string{} // so is which tables are from arrays, for replaying before agents connect
	if rows, err := db.hist.Query("SELECT name, path FROM _histfrom"); err == nil {
		for rows.Next() {
			var name, path string
			if rows.Scan(&name, &path) == nil {
				module, extra, _ := strings.Cut(name, "/")
				if from[module] == nil {
					from[module] = map[string]string{}
				}
				from[module][extra] = path
			}
		}
		rows.Close()
	}
	db.tables, db.keys, db.from, db.loaded = tables, keys, from, time.Now()
	return nil
}

// fromOf is the array whose elements are the rows of a module's table extra, or "" for a table of messages.
func (db *logDB) fromOf(module, extra string) string {
	db.tmu.RLock()
	defer db.tmu.RUnlock()
	return db.from[module][extra]
}

// keysOf returns the key columns of a module's history.
func (db *logDB) keysOf(module string) []string {
	db.tmu.RLock()
	defer db.tmu.RUnlock()
	return db.keys[module]
}

// sqliteTables reads the module tables of an SQLite log database: each one's columns and their types.
func sqliteTables(sdb *sql.DB) (map[string]map[string]string, error) {
	rows, err := sdb.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND substr(name, 1, 1) != '_' AND name NOT LIKE 'sqlite%'")
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	back := map[string]string{}
	for typ, sqlType := range sqlTypes {
		back[sqlType] = typ
	}
	found := map[string]map[string]string{}
	for _, name := range names {
		rows, err := sdb.Query("SELECT name, type FROM pragma_table_info(?)", name)
		if err != nil {
			return nil, err
		}
		cols := map[string]string{}
		for rows.Next() {
			var c, t string
			rows.Scan(&c, &t)
			if c != "t" && c != "feed" {
				cols[c] = back[t]
			}
		}
		rows.Close()
		found[name] = cols
	}
	return found, nil
}

// define creates or updates a module's tables to match its manifest. Missing columns are added,
// and columns no longer declared stay. A column whose type changed loses its saved values.
// shortcut: no migration of values to the new type yet; while machines run versions of a module
// that disagree on a type, each one connecting replaces the column again.
func (db *logDB) define(module string, m *Manifest) error { return db.defineAs(module, m, false) }

// defineAs is define; byAgent says the manifest came from an agent, which may only add columns and history keys: a
// module's tables and keys hold every agent's and organization's rows, so one agent can't drop or retype a column or
// take a key away.
func (db *logDB) defineAs(module string, m *Manifest, byAgent bool) error {
	want := map[string]Columns{}
	if len(m.Table) > 0 {
		want[""] = m.Table
	}
	for name, t := range m.Tables {
		if len(t.Columns) > 0 {
			want[name] = t.Columns
		}
	}
	db.tmu.Lock()
	defer db.tmu.Unlock()
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(want)) { // tables from arrays: their rows aren't messages to replay
		path, was := m.Tables[name].From, db.from[module][name]
		if name == "" || path == was || byAgent && path == "" {
			continue
		}
		var err error
		if path == "" {
			_, err = db.hist.Exec("DELETE FROM _histfrom WHERE name = ?", module+"/"+name)
		} else {
			_, err = db.hist.Exec("INSERT INTO _histfrom (name, path) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET path = excluded.path", module+"/"+name, path)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("table %s/%s: %w", module, name, err))
			continue
		}
		from := maps.Clone(db.from[module]) // readers hold the old map without the lock
		if from == nil {
			from = map[string]string{}
		}
		from[name] = path
		db.from[module] = from
	}
	for _, extra := range slices.Sorted(maps.Keys(want)) {
		name := module
		if extra != "" {
			name += "/" + extra
		}
		td, err := db.defineTable(db.tables[module][extra], name, want[extra], byAgent)
		if err != nil {
			errs = append(errs, fmt.Errorf("table %s: %w", name, err))
			continue
		}
		tabs := maps.Clone(db.tables[module]) // readers hold the old map without the lock
		if tabs == nil {
			tabs = map[string]*tableDef{}
		}
		tabs[extra] = td
		db.tables[module] = tabs
	}
	// Only a manifest that says so changes the keys, so older versions of a module, still running on some agents,
	// don't take them away again.
	h := m.History
	if h != nil && byAgent {
		keys := slices.Clone(db.keys[module])
		for _, k := range h.Key {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
		if len(keys) > 4 {
			return errors.Join(append(errs, errors.New("history: up to 4 key columns"))...)
		}
		h = &HistorySpec{Key: keys}
	}
	if h != nil && !slices.Equal(db.keys[module], h.Key) {
		var err error
		if len(h.Key) == 0 {
			_, err = db.hist.Exec("DELETE FROM _histkeys WHERE module = ?", module)
		} else {
			_, err = db.hist.Exec("INSERT INTO _histkeys (module, keys) VALUES (?, ?) ON CONFLICT (module) DO UPDATE SET keys = excluded.keys",
				module, strings.Join(h.Key, ","))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("history keys: %w", err))
		} else {
			db.keys[module] = slices.Clone(h.Key)
		}
	}
	return errors.Join(errs...)
}

// defineTable changes the table old (nil if it doesn't exist yet) to have the columns cols, and
// returns it as it is then; keep leaves a column whose type differs as it is. The caller holds tmu.
func (db *logDB) defineTable(old *tableDef, name string, cols Columns, keep bool) (*tableDef, error) {
	if old != nil { // most defines, as agents connect, change nothing
		same := true
		for c, typ := range cols {
			i := slices.Index(old.cols, c)
			same = same && i >= 0 && old.types[i] == typ
		}
		if same {
			return old, nil
		}
	}
	tx, err := db.hist.Begin()
	if err != nil {
		return old, err
	}
	defer tx.Rollback()
	if db.hist.pg { // other instances define the same tables: one at a time, from the columns as they are now
		now, err := pgLockTable(tx, name)
		if err != nil {
			return old, err
		}
		old = now
	}
	have := map[string]string{}
	if old != nil {
		for i, c := range old.cols {
			have[c] = old.types[i]
		}
	}
	table, types := quote(name), sqlTypes
	var ddl []string
	switch {
	case db.hist.pg:
		table, types = newTableDef(name, nil, true).table, pgColTypes
		if old == nil {
			ddl = append(ddl, "CREATE TABLE "+table+" (rowid BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, t BIGINT NOT NULL, feed TEXT NOT NULL)",
				"CREATE INDEX ON "+table+" (feed, t)", "CREATE INDEX ON "+table+" (t)")
		}
	case old == nil:
		ddl = append(ddl, "CREATE TABLE "+table+" (t INTEGER NOT NULL, feed TEXT NOT NULL)",
			"CREATE INDEX "+quote(name+" by feed")+" ON "+table+" (feed, t)",
			"CREATE INDEX "+quote(name+" by time")+" ON "+table+" (t)")
	}
	for _, c := range slices.Sorted(maps.Keys(cols)) {
		switch have[c] {
		case cols[c]:
			continue
		case "":
		default:
			if keep {
				continue
			}
			log.Printf("log database: %s: column %s changes from %s to %s, so its saved values are dropped", name, c, have[c], cols[c])
			ddl = append(ddl, "ALTER TABLE "+table+" DROP COLUMN "+quote(c))
		}
		ddl = append(ddl, "ALTER TABLE "+table+" ADD COLUMN "+quote(c)+" "+types[cols[c]])
		have[c] = cols[c]
	}
	if len(ddl) == 0 {
		return old, nil
	}
	if len(have) > 1000 {
		return old, errors.New("over 1000 columns, counting ones no longer declared")
	}
	for _, q := range ddl {
		if _, err := tx.Exec(q); err != nil {
			return old, err
		}
	}
	if err := tx.Commit(); err != nil {
		return old, err
	}
	return newTableDef(name, have, db.hist.pg), nil
}

// tablesOf returns a module's tables.
func (db *logDB) tablesOf(module string) []*tableDef {
	if db.hist.pg {
		db.reloadTables()
	}
	db.tmu.RLock()
	defer db.tmu.RUnlock()
	return slices.Collect(maps.Values(db.tables[module]))
}

// reloadTables reads the tables from PostgreSQL again when they're 10 s old: other instances add
// tables and columns too.
func (db *logDB) reloadTables() {
	db.tmu.RLock()
	fresh := time.Since(db.loaded) < 10*time.Second
	db.tmu.RUnlock()
	if fresh {
		return
	}
	db.tmu.Lock()
	defer db.tmu.Unlock()
	if time.Since(db.loaded) < 10*time.Second {
		return
	}
	if err := db.loadTables(); err != nil {
		db.loaded = time.Now() // not again at once
		log.Printf("history: %v", err)
	}
}

func (db *logDB) allTables() (out []*tableDef) {
	db.tmu.RLock()
	defer db.tmu.RUnlock()
	for _, tabs := range db.tables {
		out = slices.AppendSeq(out, maps.Values(tabs))
	}
	return out
}

// rows turns a message into rows of its module's tables, t and feed left for the caller, then a value per column,
// checked against its type: a row of its main table (or of the table its "table" key names), and a row of each table
// from an array for each element there, up to maxRowsPerTable. A module without tables saves nothing (nil, nil).
func (db *logDB) rows(module string, msg []byte) ([]record, error) {
	db.tmu.RLock()
	tabs, from := db.tables[module], db.from[module]
	db.tmu.RUnlock()
	if len(tabs) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(msg))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return nil, errors.New("only JSON objects can be saved")
	}
	td := tabs[""]
	if name, ok := m["table"].(string); ok && name != "" && tabs[name] != nil && from[name] == "" {
		td = tabs[name]
	}
	var out []record
	if td != nil {
		args, err := td.values(m)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(args[2:], func(v any) bool { return v != nil }) { // one with none of its columns keeps nothing
			out = append(out, record{td, args})
		}
	} else if len(from) == 0 {
		return nil, errors.New(`no table for this message: name one in its "table" key`)
	}
	for _, name := range slices.Sorted(maps.Keys(from)) {
		path, td := from[name], tabs[name]
		v, _ := lookup(m, strings.Split(path, "."))
		list, ok := v.([]any)
		if td == nil {
			continue
		}
		if v != nil && !ok {
			return nil, fmt.Errorf("%s must be a list, for table %s", path, name)
		}
		for i, el := range list[:min(len(list), maxRowsPerTable)] {
			obj, ok := el.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s.%d must be an object, for table %s", path, i, name)
			}
			args, err := td.values(obj)
			if err != nil {
				return nil, fmt.Errorf("%s.%d.%w", path, i, err)
			}
			out = append(out, record{td, args})
		}
	}
	return out, nil
}

// values is a row of td from m: t and feed left for the caller.
func (td *tableDef) values(m map[string]any) ([]any, error) {
	args := make([]any, 2+len(td.cols))
	for i, c := range td.cols {
		v, _ := lookup(m, td.paths[i]) // shortcut: a key with a dot in it can't be reached
		v, err := convert(v, td.types[i])
		if err != nil {
			return nil, fmt.Errorf("%s %w", c, err)
		}
		args[2+i] = v
	}
	return args, nil
}

// convert checks a value against its column's type. A missing value or null is NULL; an int
// column takes whole numbers only, even written as 21.0.
func convert(v any, typ string) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case json.Number:
		if typ == "real" {
			if f, err := x.Float64(); err == nil {
				return f, nil
			}
		} else if typ == "int" {
			if n, err := x.Int64(); err == nil {
				return n, nil
			}
			if f, err := x.Float64(); err == nil && f == math.Trunc(f) && math.Abs(f) < 1<<62 {
				return int64(f), nil
			}
		}
	case string:
		if typ == "text" {
			return x, nil
		}
	case bool:
		if typ == "bool" { // as 1 or 0, which PostgreSQL's SMALLINT takes too
			if x {
				return int64(1), nil
			}
			return int64(0), nil
		}
	}
	b, _ := json.Marshal(v)
	return nil, fmt.Errorf("must be %s, not %s", typ, clip(string(b), 40))
}

// message rebuilds a message from a row's columns: empty ones left out, paths nested again.
func (td *tableDef) message(vals []any) []byte {
	m := map[string]any{}
	if td.extra != "" {
		m["table"] = td.extra
	}
	for i, c := range td.cols {
		v := vals[i]
		if v == nil {
			continue
		}
		if n, ok := v.(int64); ok && td.types[i] == "bool" {
			v = n != 0
		}
		node := m
		parts := strings.Split(c, ".")
		for _, p := range parts[:len(parts)-1] {
			next, ok := node[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				node[p] = next
			}
			node = next
		}
		node[parts[len(parts)-1]] = v
	}
	b, _ := json.Marshal(lists(m))
	return b
}

// lists turns objects whose keys are 0, 1, 2… back into lists, as in "load.0".
func lists(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for k, x := range m {
		m[k] = lists(x)
	}
	l := make([]any, len(m))
	for k, x := range m {
		i, err := strconv.Atoi(k)
		if err != nil || i < 0 || i >= len(m) || strconv.Itoa(i) != k {
			return m
		}
		l[i] = x
	}
	if len(m) == 0 {
		return m
	}
	return l
}

func (s *Server) closeLogDB() {
	if db := s.hub.db.Load(); db != nil {
		db.close()
	}
}

// close writes what's pending and closes the database. Appends after it are dropped.
func (db *logDB) close() {
	db.mu.Lock()
	if db.closed {
		db.mu.Unlock()
		return
	}
	db.closed = true
	db.cond.Broadcast()
	db.mu.Unlock()
	db.poke()
	<-db.done
	if err := db.sql.Close(); err != nil {
		log.Printf("log database: %v", err)
	}
}

func (db *logDB) poke() {
	select {
	case db.wake <- struct{}{}:
	default:
	}
}

// How much may wait to be written before appends wait: the disk falling behind slows the agents
// down rather than filling memory. The count keeps one transaction under a second or so.
const (
	maxPending     = 64 << 20
	maxPendingRows = 50_000
)

// append saves a message printed at when (Unix ns; 0: now) as rows of its module's tables, or says why it can't. It
// blocks while too much is waiting to be written.
func (db *logDB) append(f *feed, msg []byte, when int64) error {
	recs, err := db.rows(f.module, msg)
	if len(recs) == 0 {
		return err
	}
	at := cmp.Or(when, time.Now().UnixNano())
	for _, r := range recs {
		r.args[0], r.args[1] = at, f.id
	}
	db.mu.Lock()
	for (db.size > maxPending || len(db.pending) >= maxPendingRows) && !db.closed {
		db.cond.Wait()
	}
	if !db.closed {
		db.pending = append(db.pending, recs...)
		db.size += len(msg) + 64*len(recs)
	}
	db.mu.Unlock()
	if len(db.wake) == 0 {
		db.poke()
	}
	return nil
}

// writer writes the pending messages in one transaction at a time, at most a second after they
// came, and checks the database's size every so often.
func (db *logDB) writer() {
	defer close(db.done)
	lastCheck := time.Now()
	var replies []chan struct{}
	for {
		db.mu.Lock()
		closed := db.closed
		batch := db.pending
		db.pending, db.size = nil, 0
		db.cond.Broadcast()
		db.mu.Unlock()
		if len(batch) > 0 {
			if err := db.write(batch); err != nil {
				log.Printf("log database: %d messages not saved: %v", len(batch), err)
			}
		}
		for _, r := range replies {
			close(r)
		}
		replies = nil
		if closed {
			return
		}
		if time.Since(lastCheck) > 10*time.Second {
			lastCheck = time.Now()
			if limit := db.rules.Load().MaxLogDB; limit > 0 && db.used() > limit {
				select {
				case db.compact <- struct{}{}:
				default:
				}
			}
		}
		select {
		case <-db.wake:
			db.mu.Lock()
			few := len(db.pending) < 1000
			db.mu.Unlock()
			if few {
				time.Sleep(200 * time.Millisecond) // let a burst gather into one transaction
			}
		case r := <-db.flushes:
			replies = append(replies, r)
		case <-time.After(time.Second):
		}
	}
}

func (db *logDB) write(batch []record) error {
	tx, err := db.hist.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	inserts := map[*tableDef]*sql.Stmt{}
	var newFeeds [][2]string
	for _, r := range batch {
		ins := inserts[r.td]
		if ins == nil {
			if ins, err = tx.Prepare(db.hist.q(r.td.insert)); err != nil {
				return err
			}
			inserts[r.td] = ins
		}
		if _, err := ins.Exec(r.args...); err != nil {
			return err
		}
		if feed := r.args[1].(string); !db.feeds[feed] {
			db.feeds[feed] = true // only the writer goroutine touches feeds after opening
			newFeeds = append(newFeeds, [2]string{feed, r.td.module})
		}
	}
	for _, f := range newFeeds {
		if _, err := tx.Exec(db.hist.q("INSERT INTO _feeds (feed, module) VALUES (?, ?) ON CONFLICT DO NOTHING"), f[0], f[1]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// flush waits until everything appended so far is written.
func (db *logDB) flush() {
	r := make(chan struct{})
	select {
	case db.flushes <- r:
		<-r
	case <-db.done:
	}
}

// used returns the bytes the database's data takes, not counting free pages it will reuse.
func (db *logDB) used() int64 {
	var pages, free, size int64
	db.sql.QueryRow("PRAGMA page_count").Scan(&pages)
	db.sql.QueryRow("PRAGMA freelist_count").Scan(&free)
	db.sql.QueryRow("PRAGMA page_size").Scan(&size)
	return (pages - free) * size
}

// snapshot writes a consistent copy of the database to the file dst, which must not exist.
func (db *logDB) snapshot(dst string) error {
	db.flush()
	if err := private(dst); err != nil {
		return err
	}
	_, err := db.sql.Exec("VACUUM INTO ?", dst)
	return err
}

// replaceLogDB swaps the database for the file src (moved, not copied) and reopens it. Messages
// arriving meanwhile go to the old one and are lost.
func (s *Server) replaceLogDB(src string) error {
	old := s.hub.db.Load()
	old.close()
	for _, ext := range []string{"-wal", "-shm"} {
		os.Remove(old.path + ext)
	}
	err := os.Rename(src, old.path)
	db, oerr := newLogDB(old.path, old.rules, s.historyPG()) // the old file again, if the rename failed
	if oerr != nil {
		s.hub.db.Store(nil)
		return errors.Join(err, oerr)
	}
	s.hub.db.Store(db)
	s.defineTables(db)
	return err
}

// replay refills each feed with the messages it keeps (one for most, hundreds for logs), newest
// last, rebuilt from its module's tables: fields that aren't columns (and arrays saved to tables
// of their own) don't come back. An
// agent's feed learns how many its module keeps when the agent connects.
func (s *Server) replay() {
	db := s.hub.db.Load()
	rows, err := db.hist.Query("SELECT feed, module FROM _feeds")
	if err != nil {
		log.Printf("log database: %v", err)
		return
	}
	var feeds [][2]string
	for rows.Next() {
		var f [2]string
		rows.Scan(&f[0], &f[1])
		feeds = append(feeds, f)
	}
	rows.Close()
	for _, fm := range feeds {
		id, mod := fm[0], fm[1]
		f := s.hub.ensure(id, mod, !strings.HasPrefix(id, "server/"))
		f.mu.Lock()
		if f.keep <= 1 {
			if m := s.mod(mod); m != nil {
				f.keep = m.Keep
			}
		}
		keep := f.keep
		f.mu.Unlock()
		type stamped struct {
			t   int64
			msg []byte
		}
		var msgs []stamped
		for _, td := range db.tablesOf(mod) {
			if db.fromOf(mod, td.extra) != "" { // parts of messages, not messages
				continue
			}
			rows, err := db.hist.Query("SELECT t, "+td.list+" FROM "+td.table+" WHERE feed = ? ORDER BY t DESC LIMIT ?", id, keep)
			if err != nil {
				log.Printf("log database: %v", err)
				continue
			}
			for rows.Next() {
				vals := make([]any, 1+len(td.cols))
				ptrs := make([]any, len(vals))
				for i := range vals {
					ptrs[i] = &vals[i]
				}
				if rows.Scan(ptrs...) == nil {
					t, _ := vals[0].(int64)
					msgs = append(msgs, stamped{t, td.message(vals[1:])})
				}
			}
			rows.Close()
		}
		slices.SortStableFunc(msgs, func(a, b stamped) int { return cmp.Compare(a.t, b.t) })
		for _, m := range msgs[max(0, len(msgs)-keep):] {
			s.hub.add(f, m.msg)
		}
	}
}
