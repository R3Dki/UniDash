package unidash

// Module records (docs/modules.md, Records): tables a module declares for rows that are edited rather than appended,
// like a network map's devices and links. Each feed of the module (a server source, or an agent's copy of it) has
// its own rows in each, keyed by the table's key column. They're kept where dashboard versions and annotations are:
// in the log database, as the table _rec/<module>/<table>, so backups carry them and a restore brings them back; with
// -db (and so in a cluster) in PostgreSQL, as unidash_rec/<module>/<table>, which every instance reads and writes.
// Every column but the key is TEXT holding its value as JSON, so a module's new version can add columns, or change a
// column's type, without anything to migrate: a value that doesn't fit its column's type any more reads as empty.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

var recordTypes = []string{"text", "int", "real", "bool", "json"}

const (
	maxRecordText  = 1 << 10  // bytes of a text value, and of a key
	maxRecordJSON  = 8 << 10  // bytes of a json value, as JSON
	maxRecordOps   = 1000     // upserts and deletes in one batch
	maxRecordPage  = 5000     // rows one list answers
	maxRecordWhere = 8        // where= conditions
	maxRecordPut   = 1 << 20  // bytes of a PUT's body
	maxRecordBatch = 16 << 20 // bytes of a batch's body
)

// recordTable is the SQL name of a module's records table, unquoted. PostgreSQL cuts names at 63 bytes, so a longer
// one keeps its start and ends in a hash of the whole, the same in both databases, so backups copy between them.
func recordTable(pg bool, module, table string) string {
	name := module + "/" + table
	if len(name) > 51 {
		sum := sha256.Sum256([]byte(name))
		name = name[:38] + "~" + hex.EncodeToString(sum[:6])
	}
	if pg {
		return "unidash_rec/" + name
	}
	return "_rec/" + name
}

// otherSide is a records table's name in the other database: unidash_rec/… in PostgreSQL for _rec/… in SQLite.
func otherSide(name string) string {
	if rest, ok := strings.CutPrefix(name, "_rec/"); ok {
		return "unidash_rec/" + rest
	}
	return "_rec/" + strings.TrimPrefix(name, "unidash_rec/")
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
}

// recordTables lists the records tables in db.
func recordTables(db *sqlDB) ([]string, error) {
	q := `SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE '\_rec/%' ESCAPE '\'`
	if db.pg {
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_name LIKE 'unidash\_rec/%'`
	}
	return scanStrings(db.DB, q)
}

// recordColumns lists the columns of the records table name in db, feed and key left out; none if it doesn't exist.
func recordColumns(q querier, pg bool, name string) ([]string, error) {
	query := `SELECT name FROM pragma_table_info(?)`
	if pg {
		query = `SELECT column_name FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1`
	}
	cols, err := scanStrings(q, query, name)
	return slices.DeleteFunc(cols, func(c string) bool { return c == "feed" || c == "key" }), err
}

func scanStrings(q querier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// recordsMade remembers the records tables known to have their columns, by database (a restore opens another one)
// and columns, so only a module's new columns make it look again.
var (
	recordsMade sync.Map // madeKey → true
	recordsDDL  sync.Mutex
)

type madeKey struct {
	db         *sql.DB
	name, cols string
}

// makeRecordTable creates the records table name in db, or adds the columns it lacks. Instances of a cluster doing
// it at once take turns.
func makeRecordTable(db *sqlDB, name string, cols []string) error {
	k := madeKey{db.DB, name, strings.Join(cols, ",")}
	if _, ok := recordsMade.Load(k); ok {
		return nil
	}
	recordsDDL.Lock()
	defer recordsDDL.Unlock()
	// In SQLite the columns are read before the transaction, which starts with its write: one that read first can't
	// write once another connection did. Only this process writes there, under recordsDDL.
	have, err := recordColumns(db.DB, db.pg, name)
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if db.pg { // other instances make tables too: one at a time, from the columns as they are then
		if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('unidash_records'))`); err != nil {
			return err
		}
		if have, err = recordColumns(tx, true, name); err != nil {
			return err
		}
	}
	var ddl []string
	switch {
	case len(have) > 0:
	case db.pg: // keys in byte order, as SQLite has them, whatever the database's collation
		ddl = append(ddl, `CREATE TABLE IF NOT EXISTS `+quote(name)+` (feed TEXT NOT NULL, key TEXT COLLATE "C" NOT NULL, PRIMARY KEY (feed, key))`)
	default:
		ddl = append(ddl, `CREATE TABLE IF NOT EXISTS `+quote(name)+` (feed TEXT NOT NULL, key TEXT NOT NULL, PRIMARY KEY (feed, key)) WITHOUT ROWID`)
	}
	for _, c := range cols {
		if !slices.Contains(have, c) {
			ddl = append(ddl, `ALTER TABLE `+quote(name)+` ADD COLUMN `+quote(c)+` TEXT`)
			have = append(have, c)
		}
	}
	if len(have) > 200 {
		return errors.New("over 200 columns, counting ones no longer declared")
	}
	for _, q := range ddl {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	recordsMade.Store(k, true)
	return nil
}

// records are one feed's rows in one of its module's records tables.
type records struct {
	db    *sqlDB
	name  string // the table's SQL name, quoted
	table string // its name in module.json
	feed  string
	rt    RecordTable
	cols  []string // its columns, sorted, the key left out
	max   int      // rows a feed may have in it
}

// openRecords is feed's rows of the records table of module, made or brought up to date first.
func openRecords(db *sqlDB, module, table, feed string, rt RecordTable, max int) (*records, error) {
	q := &records{db: db, table: table, feed: feed, rt: rt, max: max}
	for _, c := range slices.Sorted(maps.Keys(rt.Columns)) {
		if c != rt.Key {
			q.cols = append(q.cols, c)
		}
	}
	name := recordTable(db.pg, module, table)
	q.name = quote(name)
	return q, makeRecordTable(db, name, q.cols)
}

// recordValue checks v, decoded with UseNumber, against a column's type, and returns it as it's kept: JSON, or nil
// for null.
func recordValue(v any, typ string) (any, error) {
	if v == nil {
		return nil, nil
	}
	if typ == "json" {
		b := jsonText(v) // report_map.go
		if len(b) > maxRecordJSON {
			return nil, fmt.Errorf("is over %d KB as JSON", maxRecordJSON>>10)
		}
		return b, nil
	}
	x, err := convert(v, typ)
	if err != nil {
		return nil, err
	}
	switch x := x.(type) {
	case string:
		if len(x) > maxRecordText {
			return nil, fmt.Errorf("is over %d KB", maxRecordText>>10)
		}
		return jsonText(x), nil
	case int64:
		if typ == "bool" {
			return strconv.FormatBool(x != 0), nil
		}
		return strconv.FormatInt(x, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, errors.New("must be a finite number")
		}
		b, _ := json.Marshal(x)
		return string(b), nil
	}
	return nil, fmt.Errorf("must be %s", typ)
}

// fits says whether a kept value (JSON) is of a column's type: one kept before its type changed may not be.
func fits(raw, typ string) bool {
	num := raw != "" && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9')
	switch typ {
	case "text":
		return strings.HasPrefix(raw, `"`)
	case "int":
		return num && !strings.ContainsAny(raw, ".eE")
	case "real":
		return num
	case "bool":
		return raw == "true" || raw == "false"
	}
	return raw != ""
}

func checkRecordKey(k string) error {
	if k == "" || len(k) > maxRecordText || strings.ContainsRune(k, 0) || !utf8.ValidString(k) {
		return fmt.Errorf("a key is 1 to %d bytes of text, without \\u0000", maxRecordText)
	}
	return nil
}

// values checks a row's columns from a request: each one of the table's, of its type. The key column, if there, must
// be key ("" takes it from the row). It returns the row's key and its other columns as they're kept.
func (q *records) values(in map[string]any, key string) (string, map[string]any, error) {
	out := map[string]any{}
	for _, c := range slices.Sorted(maps.Keys(in)) {
		typ, ok := q.rt.Columns[c]
		switch {
		case !ok:
			return "", nil, fmt.Errorf("unknown column %q: the table has %s", clip(c, 64), strings.Join(slices.Sorted(maps.Keys(q.rt.Columns)), ", "))
		case c == q.rt.Key:
			k, ok := in[c].(string)
			if !ok || key != "" && k != key {
				return "", nil, fmt.Errorf("%s is the key: the row's own, as text", c)
			}
			key = k
		default:
			v, err := recordValue(in[c], typ)
			if err != nil {
				return "", nil, fmt.Errorf("%s %w", c, err)
			}
			out[c] = v
		}
	}
	if key == "" {
		return "", nil, fmt.Errorf("a row needs its key, %s", q.rt.Key)
	}
	return key, out, checkRecordKey(key)
}

// row reads a row as the API gives it: every column with a value, which fits its type, the key as text.
func (q *records) row(key string, vals []sql.NullString) map[string]any {
	out := map[string]any{q.rt.Key: key}
	for i, c := range q.cols {
		if vals[i].Valid && fits(vals[i].String, q.rt.Columns[c]) {
			out[c] = json.RawMessage(vals[i].String)
		}
	}
	return out
}

func (q *records) selectList() string {
	list := `key`
	for _, c := range q.cols {
		list += ", " + quote(c)
	}
	return list
}

// scan reads rows of selectList.
func (q *records) scan(rows *sql.Rows) ([]map[string]any, error) {
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var key string
		vals := make([]sql.NullString, len(q.cols))
		ptrs := []any{&key}
		for i := range vals {
			ptrs = append(ptrs, &vals[i])
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		out = append(out, q.row(key, vals))
	}
	return out, rows.Err()
}

// list reads up to limit rows in key order, after the key after ("" from the start), those whose columns have the
// values in where (column → value as the API takes it). next is the key to go on after, "" at the end.
func (q *records) list(limit int, after string, where map[string]any) (rows []map[string]any, next string, err error) {
	query, args := `SELECT `+q.selectList()+` FROM `+q.name+` WHERE feed = ?`, []any{q.feed}
	if after != "" {
		query, args = query+` AND key > ?`, append(args, after)
	}
	for _, c := range slices.Sorted(maps.Keys(where)) {
		col, v := quote(c), where[c]
		if c == q.rt.Key {
			col = "key"
		}
		if v == nil {
			query += ` AND ` + col + ` IS NULL`
		} else {
			query, args = query+` AND `+col+` = ?`, append(args, v)
		}
	}
	r, err := q.db.Query(query+` ORDER BY key LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	if rows, err = q.scan(r); err != nil {
		return nil, "", err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		next = rows[limit-1][q.rt.Key].(string)
	}
	return rows, next, nil
}

// get reads one row; errNotFound if there's none.
func (q *records) get(db querier, key string) (map[string]any, error) {
	r, err := db.Query(q.db.q(`SELECT `+q.selectList()+` FROM `+q.name+` WHERE feed = ? AND key = ?`), q.feed, key)
	if err != nil {
		return nil, err
	}
	rows, err := q.scan(r)
	if err == nil && len(rows) == 0 {
		err = errNotFound
	}
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

// upsert writes a row's columns in tx, those it leaves out as they were (or empty, for a new row).
func (q *records) upsert(tx *sql.Tx, key string, vals map[string]any) error {
	cols := slices.Sorted(maps.Keys(vals))
	query, args := `INSERT INTO `+q.name+` (feed, key`, []any{q.feed, key}
	var set []string
	for _, c := range cols {
		query += ", " + quote(c)
		args = append(args, vals[c])
		set = append(set, quote(c)+" = excluded."+quote(c))
	}
	query += `) VALUES (?, ?` + strings.Repeat(", ?", len(cols)) + `) ON CONFLICT (feed, key) DO `
	if len(set) == 0 {
		query += `NOTHING`
	} else {
		query += `UPDATE SET ` + strings.Join(set, ", ")
	}
	_, err := tx.Exec(q.db.q(query), args...)
	return err
}

// errRecordsFull is a write that would take a feed past the rows a records table may hold.
type errRecordsFull struct{ max int }

func (e errRecordsFull) Error() string {
	return fmt.Sprintf("over the limit of %s records each feed keeps in a table (Server settings → Rules)", fmtNum(float64(e.max), 0, ""))
}

// full checks, in tx after its writes, that the feed has no more rows than it may.
func (q *records) full(tx *sql.Tx) error {
	var n int
	if err := tx.QueryRow(q.db.q(`SELECT count(*) FROM (SELECT 1 FROM `+q.name+` WHERE feed = ? LIMIT ?) AS x`), q.feed, q.max+1).Scan(&n); err != nil {
		return err
	}
	if n > q.max {
		return errRecordsFull{q.max}
	}
	return nil
}

// put merges cols (as values checks them) into the row key, making it if it's new, and returns the row.
func (q *records) put(key string, cols map[string]any) (map[string]any, error) {
	_, err := q.get(q.db.DB, key) // outside the transaction, which starts with its write: SQLite can't make a reader one
	if err != nil && !errors.Is(err, errNotFound) {
		return nil, err
	}
	grows := err != nil
	tx, err := q.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := q.upsert(tx, key, cols); err != nil {
		return nil, err
	}
	if grows {
		if err := q.full(tx); err != nil {
			return nil, err
		}
	}
	row, err := q.get(tx, key)
	if err == nil {
		err = tx.Commit()
	}
	return row, err
}

// remove deletes the rows keys, saying how many there were.
func (q *records) remove(tx *sql.Tx, keys ...string) (int, error) {
	n := 0
	for _, k := range keys {
		res, err := tx.Exec(q.db.q(`DELETE FROM `+q.name+` WHERE feed = ? AND key = ?`), q.feed, k)
		if err != nil {
			return n, err
		}
		d, _ := res.RowsAffected()
		n += int(d)
	}
	return n, nil
}

type recordUpsert struct {
	key  string
	vals map[string]any
}

// batch applies upserts and then deletes in one transaction: all of them or, failing, none.
func (q *records) batch(ups []recordUpsert, dels []string) (deleted int, err error) {
	tx, err := q.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, u := range ups {
		if err := q.upsert(tx, u.key, u.vals); err != nil {
			return 0, err
		}
	}
	if len(ups) > 0 {
		if err := q.full(tx); err != nil {
			return 0, err
		}
	}
	if deleted, err = q.remove(tx, dels...); err == nil {
		err = tx.Commit()
	}
	return deleted, err
}

// whereValue is a where= value for column c, as it's kept.
func (q *records) whereValue(c, s string) (any, error) {
	typ := q.rt.Columns[c]
	switch {
	case c == q.rt.Key:
		return s, checkRecordKey(s)
	case typ == "text":
		return recordValue(s, typ)
	case typ == "bool" && (s == "true" || s == "false"):
		return recordValue(s == "true", typ)
	case typ == "json":
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, errors.New("must be JSON")
		}
		return recordValue(v, typ)
	}
	if _, err := json.Number(s).Float64(); err != nil {
		return recordValue(s, typ) // which says what it got
	}
	return recordValue(json.Number(s), typ)
}

// serveRecords answers a request of the records API for q (docs/modules.md, Records): reads always, writes when
// write is set. It returns what a write did, or tried to, for the audit log, and whether it changed anything.
func serveRecords(w http.ResponseWriter, r *http.Request, q *records, write bool) (what string, changed bool) {
	key := r.PathValue("key")
	what = q.table + "/" + key
	switch r.Method {
	case http.MethodPost:
		what = q.table
	case http.MethodDelete:
		what = "deleted " + what
	}
	fail := func(code int, format string, a ...any) (string, bool) {
		http.Error(w, fmt.Sprintf(format, a...), code)
		return what, false
	}
	failed := func(err error) (string, bool) {
		switch {
		case errors.Is(err, errNotFound):
			return fail(http.StatusNotFound, "no record %q", clip(key, 100))
		case errors.As(err, new(errRecordsFull)):
			return fail(http.StatusConflict, "%v", err)
		}
		log.Printf("records %s of %s: %v", q.table, q.feed, err)
		return fail(http.StatusInternalServerError, "records: %v", err)
	}
	if r.Method != http.MethodGet && !write {
		return fail(http.StatusForbidden, "not allowed to change these records")
	}
	if key != "" || r.Method == http.MethodPut || r.Method == http.MethodDelete {
		if err := checkRecordKey(key); err != nil {
			return fail(http.StatusBadRequest, "%v", err)
		}
	}
	decode := func(limit int64, v any) error {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
		dec.UseNumber()
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			return err
		}
		if dec.More() {
			return errors.New("one JSON value only")
		}
		return nil
	}
	switch r.Method {
	case http.MethodGet:
		if key != "" {
			row, err := q.get(q.db.DB, key)
			if err != nil {
				return failed(err)
			}
			writeJSON(w, row)
			return "", false
		}
		p := r.URL.Query()
		limit := 1000
		if s := p.Get("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > maxRecordPage {
				return fail(http.StatusBadRequest, "limit is 1 to %d", maxRecordPage)
			}
			limit = n
		}
		if len(p["where"]) > maxRecordWhere {
			return fail(http.StatusBadRequest, "up to %d where conditions", maxRecordWhere)
		}
		where := map[string]any{}
		for _, wv := range p["where"] {
			c, s, ok := strings.Cut(wv, ":")
			if _, known := q.rt.Columns[c]; !ok || !known {
				return fail(http.StatusBadRequest, "where is column:value, a column of the table: %s", strings.Join(slices.Sorted(maps.Keys(q.rt.Columns)), ", "))
			}
			v, err := q.whereValue(c, s)
			if err != nil {
				return fail(http.StatusBadRequest, "where %s: %s %v", clip(wv, 100), c, err)
			}
			where[c] = v
		}
		if a := p.Get("after"); a != "" && checkRecordKey(a) != nil {
			return fail(http.StatusBadRequest, "after is a key: %v", checkRecordKey(a))
		}
		rows, next, err := q.list(limit, p.Get("after"), where)
		if err != nil {
			return failed(err)
		}
		out := map[string]any{"rows": rows, "next": nil}
		if next != "" {
			out["next"] = next
		}
		writeJSON(w, out)
		return "", false
	case http.MethodPut:
		var in map[string]any
		if err := decode(maxRecordPut, &in); err != nil {
			return fail(http.StatusBadRequest, "bad request: %v", err)
		}
		_, vals, err := q.values(in, key)
		if err != nil {
			return fail(http.StatusBadRequest, "%v", err)
		}
		what += " (" + recordChanges(vals) + ")"
		row, err := q.put(key, vals)
		if err != nil {
			return failed(err)
		}
		writeJSON(w, row)
		return what, true
	case http.MethodDelete:
		tx, err := q.db.Begin()
		if err != nil {
			return failed(err)
		}
		defer tx.Rollback()
		n, err := q.remove(tx, key)
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			return failed(err)
		}
		w.WriteHeader(http.StatusNoContent)
		return what, n > 0
	}
	var in struct {
		Upsert []map[string]any `json:"upsert"`
		Delete []string         `json:"delete"`
	}
	if err := decode(maxRecordBatch, &in); err != nil {
		return fail(http.StatusBadRequest, "bad request: %v", err)
	}
	if n := len(in.Upsert) + len(in.Delete); n > maxRecordOps {
		return fail(http.StatusBadRequest, "up to %d upserts and deletes in one batch, not %d", maxRecordOps, n)
	}
	ups := make([]recordUpsert, len(in.Upsert))
	var keys []string
	for i, row := range in.Upsert {
		k, vals, err := q.values(row, "")
		if err != nil {
			return fail(http.StatusBadRequest, "upsert[%d]: %v", i, err)
		}
		ups[i], keys = recordUpsert{k, vals}, append(keys, k)
	}
	for i, k := range in.Delete {
		if err := checkRecordKey(k); err != nil {
			return fail(http.StatusBadRequest, "delete[%d]: %v", i, err)
		}
	}
	what += ":" + recordKeys(" upserted", keys) + recordKeys(" deleted", in.Delete)
	deleted, err := q.batch(ups, in.Delete)
	if err != nil {
		return failed(err)
	}
	writeJSON(w, map[string]int{"upserted": len(ups), "deleted": deleted})
	return what, len(ups) > 0 || deleted > 0
}

// recordChanges says what a write sets, for the audit log: values as JSON up to 40 bytes, the others' columns alone.
func recordChanges(vals map[string]any) string {
	var out []string
	for _, c := range slices.Sorted(maps.Keys(vals)) {
		switch v, _ := vals[c].(string); {
		case vals[c] == nil:
			out = append(out, c+" cleared")
		case len(v) > 40:
			out = append(out, c+" changed")
		default:
			out = append(out, c+"="+v)
		}
	}
	if len(out) == 0 {
		return "no columns"
	}
	return strings.Join(out, ", ")
}

// recordKeys names up to 10 keys for the audit log: " upserted 3 (sw1, sw2, sw3)".
func recordKeys(what string, keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	list := make([]string, 0, 10)
	for _, k := range keys[:min(len(keys), 10)] {
		list = append(list, clip(k, 40))
	}
	if len(keys) > 10 {
		list = append(list, "…")
	}
	return fmt.Sprintf("%s %d (%s)", what, len(keys), strings.Join(list, ", "))
}

// ---- on the server

// recordsDB is where records are: PostgreSQL with -db, else the log database; nil while it isn't open.
func (s *Server) recordsDB() *sqlDB {
	if s.pg != nil {
		return &sqlDB{DB: s.pg, pg: true}
	}
	if db := s.hub.db.Load(); db != nil {
		return &sqlDB{DB: db.sql}
	}
	return nil
}

// recordsFeedIn says whether feed id can have records: a server source's, or a module an agent has.
func recordsFeedIn(st *State, id string) bool {
	src, name, _ := strings.Cut(id, "/")
	if src == "server" {
		return st.Instances[name] != nil
	}
	a := st.Agents[src]
	return a != nil && slices.Contains(a.Modules, name)
}

// recordsAccess says what r may do with feed id's records of a table: read them, write them, and whether it's the
// module itself (its source's key, its agent's token, or the server's own token), whose writes aren't audited.
func (s *Server) recordsAccess(r *http.Request, id string, rt RecordTable) (read, write, module bool) {
	if src := s.sourceOf(r); src != "" { // a source's key reaches its own records only, whoever it runs as
		own := id == "server/"+src
		return own, own, true
	}
	// shortcut: a source's key passed on by an instance without the web role arrives as the server's own (roles.go
	// forward), with full access, as for the rest of the API; pass the source on too if split roles need it.
	if internal, agent := s.bearer(r); internal || agent != "" {
		own := internal || strings.HasPrefix(id, agent+"/")
		return own, own, true
	}
	read = s.allowed(r, id, "")
	return read, read && rt.Write != "" && s.allowed(r, id, rt.Write), false
}

// recordsNoteKey is where the audit log (audited) learns what a user's write of records did.
type recordsNoteKey struct{}

// selfFeed is the feed self/<module> names for a module's own token, in the records API and the stream: its source's,
// or its agent's copy of it, which a run script doesn't otherwise know; "" for anyone else, for whom self is an agent's
// name. An agent named self is still itself.
func (s *Server) selfFeed(r *http.Request, mod string) string {
	if src := s.sourceOf(r); src != "" {
		if s.moduleOf("server/"+src) == mod {
			return "server/" + src
		}
		return ""
	}
	if _, agent := s.bearer(r); agent != "" {
		return agent + "/" + mod
	}
	return ""
}

// feedRecords is the records API: /api/feeds/{src}/{name}/records/{table}[/{key}].
func (s *Server) feedRecords(w http.ResponseWriter, r *http.Request) {
	id, table := r.PathValue("src")+"/"+r.PathValue("name"), r.PathValue("table")
	if f := s.selfFeed(r, r.PathValue("name")); r.PathValue("src") == "self" && f != "" {
		id = f
	}
	mod := s.moduleOf(id)
	var rt RecordTable
	var declared, exists bool
	if m := s.manifest(mod); m != nil {
		rt, declared = m.Records[table]
	}
	s.st.view(func(st *State) { exists = recordsFeedIn(st, id) })
	read, write, module := s.recordsAccess(r, id, rt)
	note, _ := r.Context().Value(recordsNoteKey{}).(*string)
	if module {
		note = nil // the module's own writes aren't audited
	}
	if note != nil { // what a write that fails tried to do
		*note = strings.TrimSuffix(table+"/"+r.PathValue("key"), "/")
	}
	switch {
	case !read && !sameOrg(s.orgOf(r), s.feedOrg(id)):
		http.Error(w, "not found", http.StatusNotFound)
		return
	case !read:
		http.Error(w, "not allowed", http.StatusForbidden)
		return
	case !validFeed(id) || !exists || !declared:
		http.Error(w, fmt.Sprintf("%s has no records table %q", id, clip(table, 64)), http.StatusNotFound)
		return
	}
	db := s.recordsDB()
	if db == nil {
		http.Error(w, "the log database isn't open", http.StatusServiceUnavailable)
		return
	}
	q, err := openRecords(db, mod, table, id, rt, s.rule().MaxRecords)
	if err != nil {
		http.Error(w, "records: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if mod == schedModule && table == "rules" && write { // the organization's limit of alert rules (quota.go)
		if err := s.schedRulesRoom(r, id, q); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	}
	what, changed := serveRecords(w, r, q, write)
	if note != nil && what != "" {
		*note = what
	}
	if changed {
		s.recordsChanged(id, mod, table)
	}
}

type peerRecords struct {
	F       string `json:"f"`
	M       string `json:"m"`
	Records string `json:"records"`
}

// recordsChanged tells the feed's viewers and followers, here and on the cluster's other instances, that one of its
// records tables changed, so they read it again: {"f": feed, "m": module, "records": table}.
func (s *Server) recordsChanged(id, mod, table string) {
	s.hub.recordsFrame(peerRecords{id, mod, table})
	if s.cluster != nil {
		go s.askPeers(s.ctx, "/api/cluster/records", peerRecords{id, mod, table}, func(io.Reader) error { return nil })
	}
}

// postPeerRecords is another instance passing on a change of records, for the viewers here.
func (s *Server) postPeerRecords(w http.ResponseWriter, r *http.Request) {
	var in peerRecords
	if !readJSON(w, r, &in) {
		return
	}
	if validFeed(in.F) && !strings.HasPrefix(in.F, "*/") && nameRe.MatchString(in.M) && keyRe.MatchString(in.Records) {
		s.hub.recordsFrame(in)
	}
	w.WriteHeader(http.StatusOK)
}

// recordsFrame sends a records change to the feed's subscribers, without keeping it as one of its messages.
func (h *hub) recordsFrame(p peerRecords) {
	f := h.lookup(p.F)
	if f == nil {
		return // nobody follows it here
	}
	b, _ := json.Marshal(p)
	f.mu.Lock()
	subs := f.subs
	f.mu.Unlock()
	h.send(f, subs, frameOf(b))
}

// dropRecords deletes the records of a feed ("server/<source>" or "<agent>/<module>"), or with "<agent>/" those of
// every feed of the agent, as the source, agent or module goes.
func (s *Server) dropRecords(feed string) {
	db := s.recordsDB()
	if db == nil {
		return
	}
	names, err := recordTables(db)
	for _, n := range names {
		if strings.HasSuffix(feed, "/") { // agents' names have no % or _
			_, err = db.Exec(`DELETE FROM `+quote(n)+` WHERE feed LIKE ?`, feed+"%")
		} else {
			_, err = db.Exec(`DELETE FROM `+quote(n)+` WHERE feed = ?`, feed)
		}
		if err != nil {
			break
		}
	}
	if err != nil {
		log.Printf("records of %s: %v", feed, err)
	}
}

// copyRecords makes the records tables of dst hold what those of src do: for a backup out of PostgreSQL into an
// SQLite log database, and back into PostgreSQL for a restore or when moving in. Tables dst has and src hasn't are
// emptied, not dropped, as other instances may still write to them.
func copyRecords(src, dst *sqlDB) error {
	from, err := recordTables(src)
	if err != nil {
		return err
	}
	have, err := recordTables(dst)
	if err != nil {
		return err
	}
	for _, n := range have {
		if !slices.Contains(from, otherSide(n)) {
			if _, err := dst.Exec(`DELETE FROM ` + quote(n)); err != nil {
				return err
			}
		}
	}
	for _, n := range from {
		cols, err := recordColumns(src.DB, src.pg, n)
		if err == nil {
			slices.Sort(cols)
			err = makeRecordTable(dst, otherSide(n), cols)
		}
		if err == nil {
			err = copyTableAs(src, dst, quote(n), quote(otherSide(n)), false)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	return nil
}

var recordsUse = regexp.MustCompile(`"records:([a-z0-9_]{1,64})["/]`) // records:<table>, or records:<table>/<key>.<path>

// recordTables are the records tables a widget's layout reads (records:<table>, also as an option picks it), sorted:
// what snapshots and reports record for it.
func (md *modData) recordTables(layout []map[string]any) []string {
	out := []string{}
	for _, el := range layout {
		b, _ := json.Marshal(md.withOpts(el))
		for _, m := range recordsUse.FindAllSubmatch(b, -1) {
			out = append(out, string(m[1]))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
