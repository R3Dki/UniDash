package unidash

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSQLReadOnly(t *testing.T) {
	t.Parallel()
	for _, c := range [][3]string{
		{"postgres", "SELECT 1", "SELECT 1"},
		{"postgres", "  -- why\n  select x from t;  ", "select x from t"},
		{"postgres", "WITH a AS (SELECT 1) SELECT * FROM a;;", "WITH a AS (SELECT 1) SELECT * FROM a"},
		{"postgres", "(SELECT 1) UNION (SELECT 2)", "(SELECT 1) UNION (SELECT 2)"},
		{"postgres", "SELECT ';', 'it''s', $$a;b$$, $q$x;$q$ /* ; */", "SELECT ';', 'it''s', $$a;b$$, $q$x;$q$"},
		{"postgres", "SELECT E'\\';', \"into\" FROM t", "SELECT E'\\';', \"into\" FROM t"},
		{"mysql", "SHOW TABLES", "SHOW TABLES"},
		{"mysql", "SELECT 'a\\';b' # note", "SELECT 'a\\';b'"},
		{"mysql", "SELECT 1\nFROM t\nWHERE x = 'line\nbreak'", "SELECT 1\nFROM t\nWHERE x = 'line\nbreak'"},
		{"sqlite", "EXPLAIN QUERY PLAN SELECT [a;b] FROM t", "EXPLAIN QUERY PLAN SELECT [a;b] FROM t"},
	} {
		if got, err := sqlReadOnly(c[1], c[0]); err != nil || got != c[2] {
			t.Errorf("%s %q: %q %v", c[0], c[1], got, err)
		}
	}
	for _, c := range [][3]string{
		{"postgres", "DELETE FROM t", "only SELECT"},
		{"postgres", "SELECT 1; DROP TABLE t", "one statement"},
		{"postgres", "SELECT E'\\'', 'x'; DROP TABLE t; --'", "one statement"},
		{"postgres", "SELECT * INTO new FROM t", "INTO"},
		{"postgres", "/* x */ UPDATE t SET a = 1", "only SELECT"},
		{"postgres", "SELECT 'oops", "not closed"},
		{"postgres", "SELECT 1 /* oops", "not closed"},
		{"postgres", "SELECT $x$ oops", "not closed"},
		{"postgres", "-- nothing", "empty"},
		{"mysql", "SELECT 1 INTO OUTFILE '/tmp/x'", "INTO"},
		{"mysql", "/*!50000 DROP TABLE t */ SELECT 1; SELECT 2", "one statement"},
		{"mysql", "SELECT 'a\\'; DROP TABLE t", "not closed"},
		{"sqlite", "SELECT [x']; ATTACH 'y' AS z", "one statement"},
		{"sqlite", "PRAGMA writable_schema = 1", "only SELECT"},
	} {
		if _, err := sqlReadOnly(c[1], c[0]); err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Errorf("%s %q: %v, want %q", c[0], c[1], err, c[2])
		}
	}
}

func TestSQLMacros(t *testing.T) {
	t.Parallel()
	q := "SELECT count(*) FROM t WHERE $__timeFilter( created_at ) AND x < $__to AND y > $__from"
	for drv, want := range map[string]string{
		"postgres": "SELECT count(*) FROM t WHERE created_at BETWEEN to_timestamp(1700000000) AND to_timestamp(1700003600) AND x < 1700003600 AND y > 1700000000",
		"mysql":    "SELECT count(*) FROM t WHERE created_at BETWEEN FROM_UNIXTIME(1700000000) AND FROM_UNIXTIME(1700003600) AND x < 1700003600 AND y > 1700000000",
		"sqlite":   "SELECT count(*) FROM t WHERE created_at BETWEEN 1700000000 AND 1700003600 AND x < 1700003600 AND y > 1700000000",
	} {
		if got := sqlMacros(q, drv, 1700000000.4, 1700003600); got != want {
			t.Errorf("%s: %s", drv, got)
		}
	}
}

func TestSQLTime(t *testing.T) {
	t.Parallel()
	const s = int64(1700000000)
	for _, c := range []struct {
		in   any
		want int64
	}{
		{s, s * 1e9}, {s * 1000, s * 1e9}, {s * 1e6, s * 1e9}, {s * 1e9, s * 1e9}, {1700000000.5, s*1e9 + 5e8},
		{"1700000000", s * 1e9}, {"2023-11-14 22:13:20+00", s * 1e9}, {"2023-11-14T23:13:20.5+01:00", s*1e9 + 5e8},
		{"2023-11-14t22:13:20z", s * 1e9}, {"2023-11-14", 1699920000 * 1e9}, {time.Unix(s, 7), s*1e9 + 7},
	} {
		if got, ok := sqlTime(c.in); !ok || got != c.want {
			t.Errorf("%v: %d %v, want %d", c.in, got, ok, c.want)
		}
	}
	for _, bad := range []any{"007x", "yesterday", nil, true, "2023-11-14 25"} {
		if _, ok := sqlTime(bad); ok {
			t.Errorf("%v is a time", bad)
		}
	}
}

func TestSQLTabulate(t *testing.T) {
	t.Parallel()
	T := func(s int64) int64 { return s * 1e9 }
	got, _ := json.Marshal(sqlTabulate([]string{"time", "host", "cpu", "mem"}, [][]any{
		{int64(1700000060), "a", 0.75, nil}, {int64(1700000000), "a", 0.5, int64(100)}, {int64(1700000000), "b", 1.5, int64(300)},
	}))
	want, _ := json.Marshal(map[string]any{"kind": "series", "series": []any{
		map[string]any{"labels": map[string]string{"host": "a", "field": "cpu"}, "points": []any{map[string]any{"t": T(1700000000), "v": 0.5}, map[string]any{"t": T(1700000060), "v": 0.75}}},
		map[string]any{"labels": map[string]string{"host": "a", "field": "mem"}, "points": []any{map[string]any{"t": T(1700000000), "v": 100}}},
		map[string]any{"labels": map[string]string{"host": "b", "field": "cpu"}, "points": []any{map[string]any{"t": T(1700000000), "v": 1.5}}},
		map[string]any{"labels": map[string]string{"host": "b", "field": "mem"}, "points": []any{map[string]any{"t": T(1700000000), "v": 300}}},
	}})
	if string(got) != string(want) {
		t.Errorf("series:\n%s\n%s", got, want)
	}
	got, _ = json.Marshal(sqlTabulate([]string{"name", "zip", "at"}, [][]any{{"x", "007", time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)}}))
	if string(got) != `{"columns":["name","zip","at"],"kind":"table","rows":[["x","007","2026-11-29T08:00:00Z"]]}` {
		t.Errorf("table: %s", got)
	}
	got, _ = json.Marshal(sqlTabulate(nil, nil))
	if string(got) != `{"columns":[],"kind":"table","rows":[]}` {
		t.Errorf("nothing: %s", got)
	}
}

func TestSQLSettingRows(t *testing.T) {
	t.Parallel()
	rows := sqlSettingRows("# counts\norders: SELECT count(*) FROM orders\n\nsize.mb: SELECT 1\nSELECT a::int FROM t\nbad name: SELECT 2")
	want := []map[string]any{
		{"id": "q1", "name": "orders", "sql": "SELECT count(*) FROM orders", "enabled": true},
		{"id": "q2", "name": "size_mb", "sql": "SELECT 1", "enabled": true},
		{"id": "q3", "name": "query3", "sql": "SELECT a::int FROM t", "enabled": true},
		{"id": "q4", "name": "query4", "sql": "bad name: SELECT 2", "enabled": true},
	}
	if fmt.Sprint(rows) != fmt.Sprint(want) {
		t.Errorf("%v", rows)
	}
	if sqlSettingRows(" \n# nothing\n") != nil {
		t.Error("empty")
	}
}

func TestSQLQueries(t *testing.T) {
	t.Parallel()
	qs := sqlQueries([]map[string]any{
		{"id": "q10", "name": "late", "sql": "SELECT 1"},
		{"id": "q2", "name": "a", "sql": " SELECT 2 ", "label": "Orders", "enabled": true},
		{"id": "q3", "name": "a", "sql": "SELECT 3"},
		{"id": "q4", "name": "a", "sql": "SELECT 4", "enabled": false},
		{"id": "q5", "name": "bad name", "sql": "SELECT 5"},
		{"id": "q6", "name": "nosql"},
		{"id": "q7", "name": "obj", "sql": map[string]any{"x": 1}},
	})
	var got []string
	for _, q := range qs {
		got = append(got, q.ID+" "+q.title()+" "+fmt.Sprint(q.Enabled)+" "+q.problem)
	}
	want := []string{"q2 Orders true ", "q3 a true another query has the name a", "q4 a false ", "q5 bad name true a name is letters, digits, _ and -, up to 64 of them",
		"q6 nosql true give it its SQL", "q7 obj true its SQL must be text", "q10 late true "}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if qs[0].SQL != "SELECT 2" {
		t.Errorf("sql: %q", qs[0].SQL)
	}
}

func TestSQLShow(t *testing.T) {
	t.Parallel()
	for in, want := range map[any]string{int64(1234567): "1,234,567", 1234.5678: "1,235", 12.3456: "12.35", 0.5: "0.5", 42.0: "42", -1.25: "-1.25",
		0.00001234: "1.234e-05", uint64(18446744073709551615): "18,446,744,073,709,551,615"} {
		if got := sqlShow(in); got != want {
			t.Errorf("%v: %q, want %q", in, got, want)
		}
	}
}

// liteFile makes a SQLite database with a table of orders.
func liteFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shop's db.sqlite")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE orders (time INTEGER, status TEXT, total REAL, zip TEXT);
		INSERT INTO orders VALUES (1700000000, 'paid', 10.5, '007'), (1700000060, 'paid', 4, NULL), (1700000000, 'open', 7.25, '1')`); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSQLQueryAction(t *testing.T) {
	t.Parallel()
	path := liteFile(t)
	ctx := context.Background()
	args := map[string]string{"from": "1700000000", "to": "1700003600"}
	run := func(path, q string) (map[string]any, error) {
		args["q"] = q
		return sqlQueryAction(ctx, "sqlite", path, func(k string) string { return args[k] }, 1800000000)
	}
	ans, err := run(path, "SELECT time, status, total FROM orders WHERE $__timeFilter(time) ORDER BY time")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ans)
	if !strings.Contains(string(b), `"kind":"series"`) || !strings.Contains(string(b), `{"labels":{"field":"total","status":"paid"},"points":[{"t":1700000000000000000,"v":10.5},{"t":1700000060000000000,"v":4}]}`) {
		t.Errorf("series: %s", b)
	}
	ans, err = run(path, "SELECT status, zip FROM orders ORDER BY rowid")
	if b, _ := json.Marshal(ans); err != nil || string(b) != `{"columns":["status","zip"],"kind":"table","rows":[["paid","007"],["paid",null],["open","1"]]}` {
		t.Errorf("table: %s %v", b, err)
	}
	for q, why := range map[string]string{
		"DROP TABLE orders":                       "only SELECT",
		"WITH x AS (SELECT 1) DELETE FROM orders": "readonly",
		"SELECT nope FROM orders":                 "no such column",
		"":                                        "give a query",
	} {
		if _, err := run(path, q); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v, want %q", q, err, why)
		}
	}
	if _, err := run(filepath.Join(t.TempDir(), "missing.db"), "SELECT 1"); err == nil || !strings.HasPrefix(err.Error(), "there is no database file at") {
		t.Errorf("missing: %v", err)
	}
	db, _ := sql.Open("sqlite", "file:"+path)
	defer db.Close()
	var n int
	if db.QueryRow("SELECT count(*) FROM orders").Scan(&n); n != 3 {
		t.Errorf("the database changed: %d rows", n)
	}
	args["from"] = "1700003600"
	if _, err := run(path, "SELECT 1"); err == nil || err.Error() != "from must be before to" {
		t.Errorf("range: %v", err)
	}
}

func TestPgOpenErrors(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, dsn := range []string{"postgres://reader:s3cret@127.0.0.1:1/shop?sslmode=disable", "host=127.0.0.1 port=1 password=s3cret sslmode=disable", "postgres://reader:s3cret@[bad/shop"} {
		if _, err := pgOpen(ctx, dsn); err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", dsn, err)
		}
	}
}

// fakeRecords is the little of the API the engine uses: its queries table, taking its setting away, and the stream.
type fakeRecords struct {
	mu      sync.Mutex
	rows    map[string]map[string]any
	dropped []string
	events  chan string
	fail    bool // writes fail
}

func (f *fakeRecords) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/feeds/self/sql/records/queries", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var rows []map[string]any
		for _, k := range slices.Sorted(func(yield func(string) bool) {
			for k := range f.rows {
				if !yield(k) {
					return
				}
			}
		}) {
			rows = append(rows, f.rows[k])
		}
		writeJSON(w, map[string]any{"rows": rows, "next": nil})
	})
	mux.HandleFunc("POST /api/feeds/self/sql/records/queries", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Upsert []map[string]any }
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.fail {
			http.Error(w, "the disk is full", http.StatusInternalServerError)
			return
		}
		for _, row := range in.Upsert {
			f.rows[row["id"].(string)] = row
		}
		writeJSON(w, map[string]int{"upserted": len(in.Upsert)})
	})
	mux.HandleFunc("DELETE /api/feeds/self/sql/settings/{key}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.dropped = append(f.dropped, r.PathValue("key"))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/stream", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case t := <-f.events:
				fmt.Fprintf(w, `{"f":"server/shop","m":"sql","records":%q}`+"\n", t)
				http.NewResponseController(w).Flush()
			}
		}
	})
	return mux
}

// printed are the messages printed so far (schedule_test.go's syncBuf).
func printed(s *syncBuf) (out []map[string]any) {
	for _, l := range strings.Split(strings.TrimSpace(s.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func TestSQLEngine(t *testing.T) {
	t.Parallel()
	path := liteFile(t)
	f := &fakeRecords{rows: map[string]map[string]any{}, events: make(chan string, 4)}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	out := &syncBuf{}
	setting := "paid: SELECT count(*) FROM orders WHERE status = 'paid'\nlatest: SELECT status FROM orders ORDER BY time DESC LIMIT 1"
	e := newSQLEngine("sqlite", path, time.Hour, setting, &ownAPI{base: srv.URL, token: "k", module: "sql"}, out)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitForT(t, "the first poll", func() bool { return len(printed(out)) > 0 })
	m := printed(out)[0]
	if m["connected"] != true || !strings.HasPrefix(fmt.Sprint(m["server"]), "SQLite 3.") || m["failing"] != 0.0 || m["count"] != 2.0 || m["problem"] != nil {
		t.Fatalf("health: %v", m)
	}
	q := m["q"].(map[string]any)
	if p := q["paid"].(map[string]any); p["value"] != 2.0 || p["kind"] != "number" || p["rows"] != 1.0 {
		t.Errorf("paid: %v", p)
	}
	if l := q["latest"].(map[string]any); l["text"] != "paid" || l["kind"] != "text" || l["value"] != nil {
		t.Errorf("latest: %v", l)
	}
	if r := m["results"].([]any); len(r) != 2 || r[0].(map[string]any)["name"] != "paid" {
		t.Errorf("results: %v", r)
	}
	f.mu.Lock()
	if len(f.rows) != 2 || f.rows["q1"]["name"] != "paid" || !slices.Equal(f.dropped, []string{"queries"}) {
		t.Errorf("moved: %v, dropped %v", f.rows, f.dropped)
	}
	// A query edited in the widget: the change comes on the stream, and it polls again at once.
	f.rows["q3"] = map[string]any{"id": "q3", "name": "rows", "label": "Every order", "sql": "SELECT status, total FROM orders ORDER BY total", "unit": "orders"}
	f.rows["q1"]["enabled"] = false
	f.mu.Unlock()
	f.events <- "queries"
	waitForT(t, "a poll after the change", func() bool { return len(printed(out)) > 1 })
	m = printed(out)[len(printed(out))-1]
	list := m["queries"].([]any)
	if len(list) != 3 || list[0].(map[string]any)["state"] != "off" || list[2].(map[string]any)["shown"] != "4 orders" {
		t.Errorf("list: %v", list)
	}
	rows := m["q"].(map[string]any)["rows"].(map[string]any)
	if fmt.Sprint(rows["table"]) != "[map[status:paid total:4] map[status:open total:7.25] map[status:paid total:10.5]]" || rows["title"] != "Every order" || rows["more"] != nil {
		t.Errorf("rows: %v", rows)
	}
	if p := m["q"].(map[string]any)["paid"].(map[string]any); p["kind"] != "off" {
		t.Errorf("a query that's off says so: %v", p)
	}
}

func TestSQLEngineKeepsASettingItCantMove(t *testing.T) {
	t.Parallel()
	f := &fakeRecords{rows: map[string]map[string]any{}, events: make(chan string), fail: true}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()
	e := newSQLEngine("sqlite", ":memory:", time.Hour, "one: SELECT 1", &ownAPI{base: srv.URL, token: "k", module: "sql"}, &syncBuf{})
	e.load(context.Background())
	m := e.poll(context.Background())
	if !strings.Contains(fmt.Sprint(m["problem"]), "the disk is full") || len(f.dropped) > 0 || m["q"].(map[string]any)["one"].(map[string]any)["value"] != int64(1) {
		t.Errorf("%v, dropped %v", m, f.dropped)
	}
	if item := m["queries"].([]map[string]any)[0]; item["id"] != nil {
		t.Errorf("a query of the setting has no row to edit: %v", item)
	}
}

func TestSQLEngineMySQL(t *testing.T) {
	t.Parallel()
	f := newFakeMy(t, func(f *fakeMy) {
		f.users["reader"] = fakeUser{"caching_sha2_password", "pw"}
		f.cached = true
		f.answer("SELECT count(*) FROM t", fakeResult([]myCol{{name: "count(*)", typ: 8}}, [][]any{{"5"}}))
	})
	e := newSQLEngine("mysql", f.dsn("reader", "pw", ""), time.Minute, "n: SELECT count(*) FROM t\nbad: SELECT nope", nil, &syncBuf{})
	m := e.poll(context.Background())
	if m["connected"] != true || m["server"] != "MySQL 8.0.36" || m["failing"] != 1 || m["ping"] == nil {
		t.Errorf("health: %v", m)
	}
	if v := m["q"].(map[string]any)["n"].(map[string]any)["value"]; v != int64(5) {
		t.Errorf("value: %v", v)
	}
	if fails := m["failed"].([]map[string]any); len(fails) != 1 || !strings.Contains(fails[0]["error"].(string), "1064") {
		t.Errorf("failed: %v", fails)
	}
	f.ln.Close()
	e.db.(*myDB).m.c.Close() // the server goes away
	m = e.poll(context.Background())
	if m["connected"] != false || m["error"] == nil || m["failing"] != 2 {
		t.Errorf("gone: %v", m)
	}
}
