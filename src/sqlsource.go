package unidash

// "unidash sql" is the sql module's engine: read-only queries on PostgreSQL (pgx), MySQL and MariaDB (mysqlproto.go)
// or SQLite (modernc, opened read-only). Without an argument it polls the queries of the module's records table
// "queries" every $SETTING_INTERVAL seconds, printing one message per poll: the database's health and each query's
// value, rows and time, which the module's history keeps by query name. It reads the table again whenever it changes,
// without restarting, and moves the old "queries" setting (name: SQL lines) into it once. "unidash sql query" runs
// $ARG_Q for UniDash's query panel and prints it as /api/query does.

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	sqlServerTimeout = 45 * time.Second // what the database is told a statement may take
	sqlTimeout       = 50 * time.Second // and when UniDash stops waiting: the query action must answer within a minute
	sqlKeepRows      = 50               // rows of each query a poll's message carries, for tables
	sqlTableBudget   = 512 << 10        // bytes of those rows in one message, all queries together
	sqlCell          = 256              // bytes of a cell's text in the message
)

var sqlNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// sqlConn is a connection to one of the databases.
type sqlConn interface {
	// query runs one statement: its columns, its first keep rows (every one for keep < 0), and how many it gave.
	query(ctx context.Context, q string, keep int) (cols []string, rows [][]any, n int, err error)
	ping(ctx context.Context) error
	server() string // the database and its version, like PostgreSQL 16.4
	alive() bool
	close()
}

// sqlOpen connects to the database, read-only.
func sqlOpen(ctx context.Context, drv, dsn string) (sqlConn, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("set the DSN in the source's settings")
	}
	var db sqlConn
	var err error
	switch drv { // each assigned only on success: a nil *pgDB in the interface wouldn't be nil
	case "postgres":
		var p *pgDB
		if p, err = pgOpen(ctx, dsn); err == nil {
			db = p
		}
	case "mysql":
		var m *myDB
		if m, err = myOpen(ctx, dsn); err == nil {
			db = m
		}
	case "sqlite":
		var l *liteDB
		if l, err = liteOpen(ctx, dsn); err == nil {
			db = l
		}
	default:
		err = errors.New("the database is postgres, mysql or sqlite")
	}
	return db, err
}

// ---- PostgreSQL

type pgDB struct{ c *pgx.Conn }

func pgOpen(ctx context.Context, dsn string) (*pgDB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil { // its text quotes the DSN, password and all
		return nil, errors.New("write the DSN like postgres://user:password@host:5432/database, or host=… dbname=… user=… password=…")
	}
	p := cfg.RuntimeParams
	p["default_transaction_read_only"] = "on"
	p["statement_timeout"] = strconv.Itoa(int(sqlServerTimeout.Milliseconds()))
	p["standard_conforming_strings"] = "on" // backslashes in '…' are plain, as the read-only check reads them
	p["application_name"] = cmp.Or(p["application_name"], "unidash")
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec // one statement, nothing prepared and kept: polls change their SQL
	d := outboundDialer()
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network == "unix" && outboundRestricted {
			return nil, errors.New("a socket on the server is internal to it: an organization's sources may not reach it")
		}
		return d.DialContext(ctx, network, addr)
	}
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &pgDB{c}, nil
}

func (p *pgDB) query(ctx context.Context, q string, keep int) (cols []string, out [][]any, n int, err error) {
	// Each in a read-only transaction too: a SELECT can call set_config() to turn the session's default off.
	tx, err := p.c.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		tx.Rollback(rctx)
		cancel()
	}()
	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	for _, f := range rows.FieldDescriptions() {
		cols = append(cols, f.Name)
	}
	size := 0
	for rows.Next() {
		for _, b := range rows.RawValues() {
			size += len(b)
		}
		if size > myMaxBytes {
			return nil, nil, 0, errMyTooBig
		}
		if n++; keep >= 0 && len(out) >= keep {
			continue
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, nil, 0, err
		}
		for i, v := range vals {
			vals[i] = pgCell(v)
		}
		out = append(out, vals)
	}
	return cols, out, n, rows.Err()
}

// pgCell is a value as pgx decodes it, as a number, text, a bool or a time: numeric as a float, and what has no JSON
// of its own (UUIDs, addresses, intervals) as its text.
func pgCell(v any) any {
	switch x := v.(type) {
	case nil, string, bool, int64, float64, time.Time:
		return x
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case float32:
		return float64(x)
	case pgtype.Numeric:
		if f, err := x.Float64Value(); err == nil && f.Valid {
			return f.Float64
		}
		return nil
	case []byte:
		if utf8.Valid(x) {
			return string(x)
		}
		return `\x` + hex.EncodeToString(x)
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", x[0:4], x[4:6], x[6:8], x[8:10], x[10:16])
	case fmt.Stringer:
		return x.String()
	case driver.Valuer:
		if d, err := x.Value(); err == nil {
			return pgCell(d)
		}
	}
	if b, err := json.Marshal(v); err == nil { // json, jsonb and arrays: as JSON text
		return string(b)
	}
	return fmt.Sprint(v)
}

func (p *pgDB) ping(ctx context.Context) error { return p.c.Ping(ctx) }
func (p *pgDB) alive() bool                    { return !p.c.IsClosed() }
func (p *pgDB) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p.c.Close(ctx)
}
func (p *pgDB) server() string {
	return strings.TrimSpace("PostgreSQL " + p.c.PgConn().ParameterStatus("server_version"))
}

// ---- MySQL and MariaDB

type myDB struct{ m *myConn }

func myOpen(ctx context.Context, dsn string) (*myDB, error) {
	cfg, err := parseMyDSN(dsn)
	if err != nil {
		return nil, err
	}
	m, err := myDial(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := m.exec(ctx, "SET SESSION TRANSACTION READ ONLY"); err != nil {
		m.Close()
		return nil, fmt.Errorf("can't make the session read-only: %w", err)
	}
	// Each has its own name for it, and older ones neither: then UniDash's own timeout is all there is.
	limit := fmt.Sprintf("SET SESSION max_execution_time = %d", sqlServerTimeout.Milliseconds())
	if strings.Contains(m.version, "MariaDB") {
		limit = fmt.Sprintf("SET SESSION max_statement_time = %d", int(sqlServerTimeout.Seconds()))
	}
	if err := m.exec(ctx, limit); err != nil && m.broken {
		m.Close()
		return nil, err
	}
	return &myDB{m}, nil
}

func (d *myDB) query(ctx context.Context, q string, keep int) ([]string, [][]any, int, error) {
	cols, rows, n, err := d.m.query(ctx, q, keep)
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	return names, rows, n, err
}

func (d *myDB) ping(ctx context.Context) error { return d.m.ping(ctx) }
func (d *myDB) alive() bool                    { return !d.m.broken }
func (d *myDB) close()                         { d.m.Close() }

// server names MariaDB, whose version comes after a 5.5.5- that old clients need, or MySQL.
func (d *myDB) server() string {
	v := strings.TrimPrefix(d.m.version, "5.5.5-")
	if i := strings.Index(v, "-MariaDB"); i >= 0 {
		return "MariaDB " + v[:i]
	}
	return "MySQL " + v
}

// ---- SQLite

type liteDB struct {
	db      *sql.DB
	version string
}

// liteOpen opens a database file read-only and query-only; ":memory:" is an empty database, to try queries with.
func liteOpen(ctx context.Context, path string) (*liteDB, error) {
	if outboundRestricted {
		return nil, errors.New("a file on the server is internal to it: an organization's sources may not read one")
	}
	dsn := ":memory:?_query_only=1"
	if path != ":memory:" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(abs); err != nil || fi.IsDir() {
			return nil, fmt.Errorf("there is no database file at %s", abs)
		}
		dsn = "file:" + (&url.URL{Path: abs}).EscapedPath() + "?mode=ro&_query_only=1&_busy_timeout=5000"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	l := &liteDB{db: db}
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&l.version); err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

func (l *liteDB) query(ctx context.Context, q string, keep int) (cols []string, out [][]any, n int, err error) {
	rows, err := l.db.QueryContext(ctx, q)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	if cols, err = rows.Columns(); err != nil {
		return nil, nil, 0, err
	}
	size := 0
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, 0, err
		}
		for i, v := range vals {
			switch x := v.(type) {
			case string:
				size += len(x)
			case []byte:
				size += len(x)
				vals[i] = pgCell(x)
			default:
				size += 8
			}
		}
		if size > myMaxBytes {
			return nil, nil, 0, errMyTooBig
		}
		if n++; keep < 0 || len(out) < keep {
			out = append(out, vals)
		}
	}
	return cols, out, n, rows.Err()
}

func (l *liteDB) ping(ctx context.Context) error { return l.db.PingContext(ctx) }
func (l *liteDB) alive() bool                    { return true }
func (l *liteDB) close()                         { l.db.Close() }
func (l *liteDB) server() string                 { return "SQLite " + l.version }

// ---- what a query may be

var sqlDollarRe = regexp.MustCompile(`^\$([A-Za-z_]\w*)?\$`)
var sqlFirstRe = regexp.MustCompile(`^[\s(]*([A-Za-z]+)`)
var sqlIntoRe = regexp.MustCompile(`(?i)\binto\b`)

// sqlReadOnly is q without its comments, when it's one SELECT, WITH, SHOW or EXPLAIN statement. A first guard only:
// the session and each statement are read-only too, and a database user that may only read is the one that counts.
// Comments are left out of what's sent, so MySQL's /*! … */, which it runs as code, goes too.
func sqlReadOnly(q, drv string) (string, error) {
	my := drv == "mysql"
	var out, bare strings.Builder // bare has the literals blanked, to look at the words
	n := len(q)
	for i := 0; i < n; {
		c := q[i]
		if strings.HasPrefix(q[i:], "--") || my && c == '#' {
			if j := strings.IndexByte(q[i:], '\n'); j < 0 {
				i = n
			} else {
				i += j
			}
			out.WriteByte(' ')
			bare.WriteByte(' ')
			continue
		}
		if strings.HasPrefix(q[i:], "/*") {
			j := strings.Index(q[i+2:], "*/")
			if j < 0 {
				return "", errors.New("a /* comment is not closed")
			}
			i += j + 4
			out.WriteByte(' ')
			bare.WriteByte(' ')
			continue
		}
		end := -1
		if c == '\'' || c == '"' || c == '`' || c == '[' && drv == "sqlite" {
			closer := c
			if c == '[' {
				closer = ']'
			}
			// MySQL takes backslashes in quotes as escapes, PostgreSQL only in E'…'.
			esc := my || drv == "postgres" && c == '\'' && i > 0 && (q[i-1] == 'e' || q[i-1] == 'E') && !(i > 1 && wordByte(q[i-2]))
			j := i + 1
			for j < n {
				switch {
				case esc && q[j] == '\\':
					j += 2
				case q[j] == closer && closer != ']' && j+1 < n && q[j+1] == closer:
					j += 2
				case q[j] == closer:
					goto closed
				default:
					j++
				}
			}
		closed:
			end = j + 1
		} else if m := sqlDollarRe.FindString(q[i:]); c == '$' && drv == "postgres" && m != "" {
			if j := strings.Index(q[i+len(m):], m); j >= 0 {
				end = i + len(m) + j + len(m)
			} else {
				end = n + 1
			}
		}
		if end >= 0 {
			if end > n {
				return "", errors.New("a quote is not closed")
			}
			out.WriteString(q[i:end])
			bare.WriteByte(' ')
			i = end
			continue
		}
		out.WriteByte(c)
		bare.WriteByte(c)
		i++
	}
	trim := func(s string) string { return strings.TrimRight(s, " \t\r\n\f\v;") }
	stmt, words := strings.TrimSpace(trim(out.String())), trim(bare.String())
	first := sqlFirstRe.FindStringSubmatch(words)
	switch {
	case first == nil:
		return "", errors.New("the query is empty")
	case strings.Contains(words, ";"):
		return "", errors.New("give one statement per query")
	case !slices.Contains([]string{"SELECT", "WITH", "SHOW", "EXPLAIN"}, strings.ToUpper(first[1])):
		return "", errors.New("only SELECT, WITH, SHOW and EXPLAIN are allowed: this source only reads")
	case sqlIntoRe.MatchString(words):
		return "", errors.New("SELECT … INTO writes, so it is refused")
	}
	return stmt, nil
}

// wordByte is a byte of a word: a letter, digit, _ or part of a letter that isn't ASCII.
func wordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

var sqlTimeFilterRe = regexp.MustCompile(`\$__timeFilter\(([^()]*)\)`)

// sqlMacros fills in Grafana's time macros: $__from and $__to (unix seconds) and $__timeFilter(column), the range as
// a condition on that column (for SQLite, a column of unix seconds).
func sqlMacros(q, drv string, from, to float64) string {
	f, t := strconv.FormatFloat(from, 'f', 0, 64), strconv.FormatFloat(to, 'f', 0, 64)
	cond := map[string]string{"postgres": "BETWEEN to_timestamp(" + f + ") AND to_timestamp(" + t + ")",
		"mysql": "BETWEEN FROM_UNIXTIME(" + f + ") AND FROM_UNIXTIME(" + t + ")", "sqlite": "BETWEEN " + f + " AND " + t}[drv]
	q = sqlTimeFilterRe.ReplaceAllStringFunc(q, func(m string) string {
		return strings.TrimSpace(sqlTimeFilterRe.FindStringSubmatch(m)[1]) + " " + cond
	})
	return strings.ReplaceAll(strings.ReplaceAll(q, "$__from", f), "$__to", t)
}

// ---- results

// sqlIsNum says whether a cell is a number JSON can hold.
func sqlIsNum(v any) bool {
	switch x := v.(type) {
	case int64, uint64:
		return true
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	}
	return false
}

// sqlJSON is a cell as JSON takes it: times as RFC 3339 text in UTC, numbers JSON can't hold as text.
func sqlJSON(v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return strconv.FormatFloat(x, 'g', -1, 64)
		}
	}
	return v
}

// sqlText is a cell as text, for labels and a query's text value.
func sqlText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}

var sqlNumRe = regexp.MustCompile(`^-?(0|[1-9]\d*)(\.\d+)?([eE][-+]?\d+)?$`)
var sqlISORe = regexp.MustCompile(`(?i)^(\d{4})-(\d\d)-(\d\d)(?:[t ](\d\d):(\d\d)(?::(\d\d)(?:[.,](\d+))?)?)?\s*(z|[+-]\d\d(?::?\d\d)?)?$`)

// sqlTime is a time as nanoseconds since 1970: a time, seconds, milliseconds, microseconds or nanoseconds (told apart
// by size), or ISO 8601 text (UTC when it has no offset).
func sqlTime(v any) (int64, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.UnixNano(), true
	case int64:
		a := max(x, -x)
		switch {
		case a < 1e11:
			return x * 1e9, true
		case a < 1e14:
			return x * 1e6, true
		case a < 1e17:
			return x * 1e3, true
		}
		return x, true
	case uint64:
		return sqlTime(int64(min(x, math.MaxInt64)))
	case float64:
		a := math.Abs(x)
		if math.IsNaN(x) || a > 9e18 {
			return 0, false
		}
		var scale float64
		switch {
		case a < 1e11:
			scale = 1e9
		case a < 1e14:
			scale = 1e6
		case a < 1e17:
			scale = 1e3
		default:
			return int64(math.Round(x)), true
		}
		return int64(math.Round(x*scale/1000)) * 1000, true // to the microsecond: all a float holds
	case string:
		s := strings.TrimSpace(x)
		if sqlNumRe.MatchString(s) {
			if strings.ContainsAny(s, ".eE") {
				f, _ := strconv.ParseFloat(s, 64)
				return sqlTime(f)
			}
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return sqlTime(n)
			}
			return 0, false
		}
		m := sqlISORe.FindStringSubmatch(s)
		if m == nil {
			return 0, false
		}
		num := func(s string) int { n, _ := strconv.Atoi(s); return n }
		t := time.Date(num(m[1]), time.Month(num(m[2])), num(m[3]), num(m[4]), num(m[5]), num(m[6]), 0, time.UTC).Unix()
		if tz := strings.ToUpper(m[8]); tz != "" && tz != "Z" {
			off := num(tz[1:3]) * 3600
			if len(tz) > 3 {
				off += num(tz[len(tz)-2:]) * 60
			}
			if tz[0] == '+' {
				t -= int64(off)
			} else {
				t += int64(off)
			}
		}
		frac := (m[7] + "000000000")[:9]
		return t*1e9 + int64(num(frac)), true
	}
	return 0, false
}

// sqlTabulate is rows in the shape of /api/query: series when there's a time column (time or t) and number columns,
// one per number column and set of the other columns' values (as labels, with field naming the column); else a table.
func sqlTabulate(cols []string, rows [][]any) map[string]any {
	ti := slices.IndexFunc(cols, func(c string) bool { c = strings.ToLower(c); return c == "time" || c == "t" })
	times := make([]int64, len(rows))
	timed := ti >= 0 && len(rows) > 0
	for i := 0; timed && i < len(rows); i++ {
		times[i], timed = sqlTime(rows[i][ti])
	}
	if timed {
		var nums []int
		for i := range cols {
			if i != ti && !slices.ContainsFunc(rows, func(r []any) bool { return r[i] != nil && !sqlIsNum(r[i]) }) &&
				slices.ContainsFunc(rows, func(r []any) bool { return sqlIsNum(r[i]) }) {
				nums = append(nums, i)
			}
		}
		type series struct {
			Labels map[string]string `json:"labels"`
			Points []map[string]any  `json:"points"`
		}
		var order []*series
		byKey := map[string]*series{}
		for ri, r := range rows {
			labels := map[string]string{}
			for i, v := range r {
				if i != ti && !slices.Contains(nums, i) && v != nil {
					labels[cols[i]] = sqlText(v)
				}
			}
			for _, i := range nums {
				if r[i] == nil {
					continue
				}
				l := map[string]string{"field": cols[i]}
				for k, v := range labels {
					l[k] = v
				}
				key, _ := json.Marshal(l)
				s := byKey[string(key)]
				if s == nil {
					s = &series{Labels: l}
					byKey[string(key)] = s
					order = append(order, s)
				}
				s.Points = append(s.Points, map[string]any{"t": times[ri], "v": r[i]})
			}
		}
		if len(order) > 0 {
			for _, s := range order {
				slices.SortStableFunc(s.Points, func(a, b map[string]any) int { return cmp.Compare(a["t"].(int64), b["t"].(int64)) })
			}
			return map[string]any{"kind": "series", "series": order}
		}
	}
	out := make([][]any, len(rows))
	for i, r := range rows {
		out[i] = make([]any, len(r))
		for j, v := range r {
			out[i][j] = sqlJSON(v)
		}
	}
	if cols == nil {
		cols = []string{}
	}
	return map[string]any{"kind": "table", "columns": cols, "rows": out}
}

// sqlErr is an error as the widget shows it.
func sqlErr(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("it took over %d seconds", int(sqlTimeout.Seconds()))
	}
	return clip(strings.TrimSpace(err.Error()), 400)
}

// ---- the query action

// sqlWindow is the query action's range in unix seconds, from its from and to arguments: by default the last hour.
// Its step only has to make sense: SQL has its own grouping.
func sqlWindow(args func(string) string, now float64) (from, to float64, err error) {
	arg := func(key string) (float64, bool, error) {
		v := strings.TrimSpace(args(key))
		if v == "" {
			return 0, false, nil
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f < 0 {
			return 0, false, fmt.Errorf("%s must be a number of seconds", key)
		}
		return f, true, nil
	}
	to, has, err := arg("to")
	if err != nil {
		return 0, 0, err
	}
	if !has || to == 0 {
		to = now
	}
	from, has, err = arg("from")
	if err != nil {
		return 0, 0, err
	}
	if !has {
		from = to - 3600
	}
	if from >= to {
		return 0, 0, errors.New("from must be before to")
	}
	step, has, err := arg("step")
	if err != nil {
		return 0, 0, err
	}
	if !has || step == 0 {
		step = max(1, math.Round((to-from)/300))
	}
	if (to-from)/step > 11000 {
		return 0, 0, errors.New("that is over 11,000 steps: give a larger step")
	}
	return from, to, nil
}

// sqlQueryAction runs the query in its q argument for the query panel: its answer, or an error to print as {"error"}.
func sqlQueryAction(ctx context.Context, drv, dsn string, args func(string) string, now float64) (map[string]any, error) {
	q := strings.TrimSpace(args("q"))
	if q == "" {
		return nil, errors.New("give a query in q")
	}
	from, to, err := sqlWindow(args, now)
	if err != nil {
		return nil, err
	}
	stmt, err := sqlReadOnly(sqlMacros(q, drv, from, to), drv)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	db, err := sqlOpen(cctx, drv, dsn)
	cancel()
	if err != nil {
		return nil, err
	}
	defer db.close()
	cols, rows, _, err := db.query(ctx, stmt, -1)
	if err != nil {
		return nil, err
	}
	return sqlTabulate(cols, rows), nil
}

// ---- the poller

// sqlQuery is one row of the records table "queries".
type sqlQuery struct {
	ID, Name, Label, SQL, Unit string
	Enabled                    bool
	problem                    string
}

func (q sqlQuery) title() string { return cmp.Or(q.Label, q.Name) }

// sqlQueries reads the records' rows, in their keys' order (numbers in them read as numbers), saying what's wrong
// with each that can't run: no name, a bad one, one another query that's on has too, no SQL.
func sqlQueries(rows []map[string]any) []sqlQuery {
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b map[string]any) int {
		x, _ := a["id"].(string)
		y, _ := b["id"].(string)
		return naturalCompare(x, y)
	})
	var out []sqlQuery
	seen := map[string]bool{}
	for _, r := range rows {
		str := func(k string) string { s, _ := r[k].(string); return strings.TrimSpace(s) }
		q := sqlQuery{ID: str("id"), Name: str("name"), Label: str("label"), Unit: str("unit"), Enabled: r["enabled"] != false}
		switch s := r["sql"].(type) {
		case string:
			q.SQL = strings.TrimSpace(s)
		case nil:
		default:
			q.problem = "its SQL must be text"
		}
		switch {
		case q.problem != "":
		case q.Name == "":
			q.problem = "give it a name"
		case !sqlNameRe.MatchString(q.Name):
			q.problem = "a name is letters, digits, _ and -, up to 64 of them"
		case q.SQL == "":
			q.problem = "give it its SQL"
		case q.Enabled && seen[q.Name]:
			q.problem = "another query has the name " + q.Name
		}
		if q.Enabled && q.problem == "" {
			seen[q.Name] = true
		}
		out = append(out, q)
	}
	return out
}

// sqlSettingQueries are the old setting's queries, run as they were while they can't be in the records: without
// keys, as they have no row to edit.
func sqlSettingQueries(text string) []sqlQuery {
	qs := sqlQueries(sqlSettingRows(text))
	for i := range qs {
		qs[i].ID = ""
	}
	return qs
}

var sqlOldNameRe = regexp.MustCompile(`^[A-Za-z_][\w.-]{0,63}$`)

// sqlSettingRows are the old queries setting's lines (name: SQL, # for comments) as rows of the table, keyed q1, q2…
// in their order. A line that isn't name: SQL keeps all of it as its SQL, so nothing is lost; its query says what's
// wrong until it's edited.
func sqlSettingRows(text string) []map[string]any {
	var rows []map[string]any
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		n := len(rows) + 1
		name, rest, ok := strings.Cut(line, ":")
		name, rest = strings.TrimSpace(name), strings.TrimSpace(rest)
		if !ok || rest == "" || !sqlOldNameRe.MatchString(name) {
			name, rest = "query"+strconv.Itoa(n), line
		}
		rows = append(rows, map[string]any{"id": "q" + strconv.Itoa(n), "name": strings.ReplaceAll(name, ".", "_"), "sql": rest, "enabled": true})
	}
	return rows
}

// sqlEngine polls the queries and prints what it finds.
type sqlEngine struct {
	driver, dsn string
	every       time.Duration
	out         io.Writer
	api         *ownAPI // its records; nil without UniDash, when only the setting's queries run
	clock       func() time.Time

	mu      sync.Mutex
	setting string // the old queries setting, until it's in the records
	queries []sqlQuery
	problem string
	wake    chan struct{}

	db    sqlConn   // between polls too
	up    bool      // whether the last poll reached the database
	since time.Time // when up last changed: connected since, or down since
}

func newSQLEngine(drv, dsn string, every time.Duration, setting string, api *ownAPI, out io.Writer) *sqlEngine {
	e := &sqlEngine{driver: drv, dsn: dsn, every: every, out: out, api: api, clock: time.Now, setting: setting, wake: make(chan struct{}, 1), since: time.Now()}
	e.queries = sqlSettingQueries(setting) // until the records are read
	return e
}

// load reads the records again, moving the old setting into them first if it's still there; it says whether the
// queries changed. A setting it couldn't move stays, its queries running as before, and the widget says why.
func (e *sqlEngine) load(ctx context.Context) bool {
	if e.api == nil {
		return false
	}
	e.mu.Lock()
	setting := e.setting
	e.mu.Unlock()
	var problem string
	if rows := sqlSettingRows(setting); len(rows) > 0 {
		if err := e.api.batch(ctx, "queries", rows, nil); err != nil {
			problem = "its old Queries setting couldn't move into its queries, so it still runs them: " + err.Error()
		} else {
			if err := e.api.dropSetting(ctx, "queries"); err != nil {
				log.Printf("sql: %v", err) // they're in the records, so this run doesn't copy them again
			}
			setting = ""
		}
	}
	rows, has, err := e.api.records(ctx, "queries")
	e.mu.Lock()
	defer e.mu.Unlock()
	e.setting = setting
	var qs []sqlQuery
	switch {
	case err != nil:
		problem = cmp.Or(problem, "can't read its queries: "+err.Error())
		qs = e.queries
	case !has || setting != "":
		qs = sqlSettingQueries(setting)
	default:
		qs = sqlQueries(rows)
	}
	e.problem = clip(problem, 400)
	changed := !slices.Equal(qs, e.queries)
	e.queries = qs
	return changed
}

// poke asks for a poll now.
func (e *sqlEngine) poke() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *sqlEngine) run(ctx context.Context) {
	if e.api != nil {
		e.load(ctx)
		go e.api.follow(ctx, []string{"queries"}, func(string) {
			if e.load(ctx) {
				e.poke()
			}
		})
	}
	defer func() {
		if e.db != nil {
			e.db.close()
		}
	}()
	enc := json.NewEncoder(e.out)
	for {
		start := e.clock()
		msg := e.poll(ctx)
		if ctx.Err() != nil {
			return
		}
		enc.Encode(msg)
		t := time.NewTimer(max(0, e.every-e.clock().Sub(start)))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-e.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// poll connects if it isn't, runs every query that's on, and makes the message: the database's health, every query
// for the list (queries), those that ran for the history (results), and each by name with its rows (q).
func (e *sqlEngine) poll(ctx context.Context) map[string]any {
	e.mu.Lock()
	qs, problem := slices.Clone(e.queries), e.problem
	e.mu.Unlock()
	start := e.clock()
	msg := map[string]any{"driver": e.driver, "connected": false}
	if problem != "" {
		msg["problem"] = problem
	}
	if e.db != nil && !e.db.alive() {
		e.db.close()
		e.db = nil
	}
	var connErr error
	if e.db == nil {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		e.db, connErr = sqlOpen(cctx, e.driver, e.dsn)
		cancel()
	}
	if e.db != nil {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		t0 := e.clock()
		if connErr = e.db.ping(pctx); connErr != nil {
			e.db.close()
			e.db = nil
		} else {
			msg["ping"] = ms(e.clock().Sub(t0))
		}
		cancel()
	}
	if up := e.db != nil; up != e.up {
		e.up, e.since = up, start
	}
	msg["since"] = e.since.Unix()
	if e.db != nil {
		msg["connected"], msg["server"] = true, e.db.server()
	} else {
		msg["error"] = sqlErr(connErr)
	}
	now := float64(start.UnixMilli()) / 1000
	list, results, failed, byName, off := []map[string]any{}, []map[string]any{}, []map[string]any{}, map[string]any{}, map[string]map[string]any{}
	budget, enabled := sqlTableBudget, 0
	for _, q := range qs {
		item := map[string]any{"name": q.Name, "title": q.title(), "enabled": q.Enabled}
		if q.ID != "" {
			item["id"] = q.ID
		}
		one := map[string]any{"title": q.title()}
		if q.Unit != "" { // layouts write an empty one as —
			item["unit"], one["unit"] = q.Unit, q.Unit
		}
		var err error
		switch {
		case !q.Enabled:
			item["state"], item["shown"], one["kind"], one["off"] = "off", "off", "off", true
		case q.problem != "":
			err = errors.New(q.problem)
		case e.db == nil:
			err = errors.New("not connected")
		default:
			err = e.runOne(ctx, q, now, item, one, &budget)
			if err == nil {
				results = append(results, map[string]any{"name": q.Name, "value": item["value"], "ms": item["ms"], "rows": item["rows"]})
			}
		}
		if q.Enabled {
			enabled++
		}
		if err != nil {
			text := sqlErr(err)
			item["state"], item["shown"], item["error"] = "error", text, text
			one["kind"], one["error"] = "error", text
			failed = append(failed, map[string]any{"name": q.Name, "title": q.title(), "error": text})
		}
		list = append(list, item)
		if q.Enabled && sqlNameRe.MatchString(q.Name) && byName[q.Name] == nil {
			byName[q.Name] = one
		} else if !q.Enabled {
			off[q.Name] = one
		}
	}
	for name, one := range off { // a query that's off shows as off, unless one that's on has its name
		if byName[name] == nil && sqlNameRe.MatchString(name) {
			byName[name] = one
		}
	}
	msg["queries"], msg["results"], msg["failed"], msg["q"] = list, results, failed, byName
	msg["total"], msg["count"], msg["failing"], msg["ms"] = len(qs), enabled, len(failed), ms(e.clock().Sub(start))
	return msg
}

// runOne runs a query, filling its item in the list and its entry by name.
func (e *sqlEngine) runOne(ctx context.Context, q sqlQuery, now float64, item, one map[string]any, budget *int) error {
	stmt, err := sqlReadOnly(sqlMacros(q.SQL, e.driver, now-e.every.Seconds(), now), e.driver)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithTimeout(ctx, sqlTimeout)
	defer cancel()
	t0 := e.clock()
	cols, rows, n, err := e.db.query(qctx, stmt, sqlKeepRows)
	took := ms(e.clock().Sub(t0))
	item["ms"], one["ms"] = took, took
	if err != nil {
		if !e.db.alive() {
			e.db.close()
			e.db = nil
		}
		return err
	}
	item["rows"], one["rows"] = n, n
	one["columns"] = cols
	if n == 0 {
		item["state"], item["shown"], one["kind"], one["empty"] = "empty", "no rows", "empty", true
	} else {
		item["state"] = "ok"
		first := rows[0]
		if i := slices.IndexFunc(first, sqlIsNum); i >= 0 {
			v := sqlJSON(first[i])
			item["value"], one["value"], one["kind"] = v, v, "number"
			item["shown"] = strings.TrimSpace(sqlShow(first[i]) + " " + q.Unit)
		} else {
			one["kind"] = "text"
			item["shown"] = clip(sqlText(first[0]), 120)
		}
		one["text"], one["shown"] = clip(sqlText(first[0]), sqlCell), item["shown"]
	}
	// Rows as objects of their columns, for tables; a column named twice gets _2.
	keys := make([]string, len(cols))
	for i, c := range cols {
		k := cmp.Or(c, "column")
		for j := 2; slices.Contains(keys[:i], k); j++ {
			k = cmp.Or(c, "column") + "_" + strconv.Itoa(j)
		}
		keys[i] = k
	}
	var table []map[string]any
	for _, r := range rows {
		obj := map[string]any{}
		for i, v := range r {
			if s, ok := sqlJSON(v).(string); ok {
				obj[keys[i]] = clip(s, sqlCell)
			} else {
				obj[keys[i]] = sqlJSON(v)
			}
		}
		b, _ := json.Marshal(obj)
		if *budget -= len(b); *budget < 0 {
			break
		}
		table = append(table, obj)
	}
	if table == nil {
		table = []map[string]any{}
	}
	one["table"] = table
	if len(table) < n {
		one["more"] = n - len(table)
	}
	return nil
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

// sqlShow writes a number with about four significant digits, as the widget did.
func sqlShow(v any) string {
	f, isInt := 0.0, false
	switch x := v.(type) {
	case int64:
		return groupDigits(strconv.FormatInt(x, 10))
	case uint64:
		return groupDigits(strconv.FormatUint(x, 10))
	case float64:
		f, isInt = x, x == math.Trunc(x) && math.Abs(x) < 1e15
	}
	if isInt {
		return groupDigits(strconv.FormatFloat(f, 'f', 0, 64))
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) >= 1e15 || f != 0 && math.Abs(f) < 1e-4 {
		return strconv.FormatFloat(f, 'g', 4, 64)
	}
	digits := max(0, min(4, 3-int(math.Floor(math.Log10(math.Abs(f))))))
	s := strconv.FormatFloat(f, 'f', digits, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	whole, frac, _ := strings.Cut(s, ".")
	if frac != "" {
		return groupDigits(whole) + "." + frac
	}
	return groupDigits(whole)
}

// groupDigits puts commas between thousands: 1234567 is 1,234,567.
func groupDigits(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}

// ---- the command

func sqlCmd(args []string) {
	drv := cmp.Or(strings.TrimSpace(os.Getenv("SETTING_DRIVER")), "postgres")
	dsn := os.Getenv("SETTING_DSN")
	if !slices.Contains([]string{"postgres", "mysql", "sqlite"}, drv) {
		fmt.Fprintln(os.Stderr, "the database is postgres, mysql or sqlite")
		os.Exit(1)
	}
	if len(args) > 0 {
		switch args[0] {
		case "query":
			ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
			defer cancel()
			arg := func(k string) string { return os.Getenv("ARG_" + strings.ToUpper(k)) }
			ans, err := sqlQueryAction(ctx, drv, dsn, arg, float64(time.Now().UnixMilli())/1000)
			if err != nil {
				json.NewEncoder(os.Stdout).Encode(map[string]string{"error": sqlErr(err)})
				os.Exit(1)
			}
			json.NewEncoder(os.Stdout).Encode(ans)
		case "edit-queries":
			fmt.Println("This action only says who may edit the queries: edit them in the widget")
		default:
			fmt.Fprintf(os.Stderr, "no action %q\n", args[0])
			os.Exit(1)
		}
		return
	}
	every := 60
	if v := strings.TrimSpace(os.Getenv("SETTING_INTERVAL")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			fmt.Fprintln(os.Stderr, "Seconds between polls: give a whole number, like 60")
			os.Exit(1)
		}
		every = max(n, 5)
	}
	var api *ownAPI
	if base, token := os.Getenv("UNIDASH_URL"), os.Getenv("UNIDASH_TOKEN"); base != "" && token != "" {
		module := "sql"
		if wd, err := os.Getwd(); err == nil && nameRe.MatchString(filepath.Base(wd)) {
			module = filepath.Base(wd) // its folder is its name, should it be installed under another
		}
		api = &ownAPI{base: base, token: token, module: module}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	newSQLEngine(drv, dsn, time.Duration(every)*time.Second, os.Getenv("SETTING_QUERIES"), api, os.Stdout).run(ctx)
}
