package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordsAPIT is a stand-in for the records API a receiver writes its figures to: tables, rows by key, and how many
// writes came. Upserts set the columns given and empty those sent as null, as the API does.
type recordsAPIT struct {
	mu     sync.Mutex
	tables map[string]map[string]map[string]any
	writes int
}

func newRecordsAPIT(t *testing.T, module string, tables ...string) (*recordsAPIT, ownAPI) {
	a := &recordsAPIT{tables: map[string]map[string]map[string]any{}}
	for _, tb := range tables {
		a.tables[tb] = map[string]map[string]any{}
	}
	keys := newRcvStatsTo(ownAPI{}, module).tables()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tb := strings.TrimPrefix(r.URL.Path, "/api/feeds/self/"+module+"/records/")
		a.mu.Lock()
		defer a.mu.Unlock()
		rows, ok := a.tables[tb]
		if !ok || r.Header.Get("Authorization") != "Bearer t" {
			http.Error(w, "no such table", http.StatusNotFound)
			return
		}
		if r.Method == "GET" {
			var list []map[string]any
			for _, row := range rows {
				list = append(list, row)
			}
			json.NewEncoder(w).Encode(map[string]any{"rows": list, "next": nil})
			return
		}
		var b struct {
			Upsert []map[string]any `json:"upsert"`
			Delete []string         `json:"delete"`
		}
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil || len(b.Upsert)+len(b.Delete) > 1000 {
			http.Error(w, "bad batch", http.StatusBadRequest)
			return
		}
		a.writes++
		for _, u := range b.Upsert {
			k := u[keys[tb]].(string)
			row := rows[k]
			if row == nil {
				row = map[string]any{}
				rows[k] = row
			}
			for c, v := range u {
				if v == nil {
					delete(row, c)
				} else {
					row[c] = v
				}
			}
		}
		for _, k := range b.Delete {
			delete(rows, k)
		}
		json.NewEncoder(w).Encode(map[string]int{"upserted": len(b.Upsert), "deleted": len(b.Delete)})
	}))
	t.Cleanup(srv.Close)
	return a, ownAPI{base: srv.URL, token: "t", module: module, client: srv.Client()}
}

// rows is a table's rows by key, as JSON-decoded values.
func (a *recordsAPIT) rows(table string) map[string]map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, _ := json.Marshal(a.tables[table])
	var out map[string]map[string]any
	json.Unmarshal(b, &out)
	return out
}

func statSpanT(service, name, trace, parent string, ms int, status string) traceSpan {
	return traceSpan{TraceID: trace, SpanID: "00f067aa0ba902b7", ParentID: parent, Start: 1763200000000000000, Name: name,
		Dur: int64(ms) * 1e6, Status: status, StatusMsg: map[bool]string{true: "timeout"}[status == "error"], Kind: "server",
		Resource: map[string]any{"service.name": service}}
}

func TestStatsHist(t *testing.T) {
	var h statsHist
	if h.p95() != 0 {
		t.Errorf("empty: %v", h.p95())
	}
	for range 95 {
		h.add(10e6) // 10 ms
	}
	for range 5 {
		h.add(800e6)
	}
	if p := h.p95(); p < 600e6 || p > 1e9 {
		t.Errorf("p95 of 95 × 10ms and 5 × 800ms is %v ns", p)
	}
	h.add(0)
	h.add(1 << 62)
	h.fade(0.5)
	if p := h.p95(); p < 600e6 || p > 1e9 {
		t.Errorf("faded, p95 is %v ns", p)
	}
}

func TestRcvStatsWrites(t *testing.T) {
	api, own := newRecordsAPIT(t, "otlp", "intake", "services", "minutes", "refused", "slowest", "failing", "traces") // no functions table: an older module.json
	api.tables["services"]["gone"] = map[string]any{"service": "gone", "first": 1.0, "last": 2.0}                     // seen long ago
	s := newRcvStatsTo(own, "otlp")
	now := time.Unix(1763200000, 0)
	s.now = func() time.Time { return now }
	s.start = now.Add(-time.Hour)
	ctx := context.Background()
	s.read(ctx)

	var ss []traceSpan
	for i := range 30 {
		ss = append(ss, statSpanT("shop", "GET /cart", fmt.Sprintf("%032x", i+1), "", 20, ""))
	}
	ss = append(ss, statSpanT("shop", "GET /slow", fmt.Sprintf("%032x", 99), "", 900, ""), statSpanT("pay", "charge", fmt.Sprintf("%032x", 100), "00f067aa0ba902b8", 50, "error"))
	ss[len(ss)-1].Kind = "client"
	s.spansIn(ss, &droppedSpans{n: 2, of: 34, why: fmt.Errorf("a span without a start")})
	s.linesIn([]rcvEntry{{Line: "a", Labels: map[string]string{"service_name": "shop"}}, {Line: "b", Fields: map[string]any{"service_name": "pay"}}, {Line: "c"}})
	s.refuse("HTTP", "10.0.0.5", "POST /v1/metrics", 404, "nothing here takes /v1/metrics", "otelcol/0.140")
	s.write(ctx, s.tick())

	intake := api.rows("intake")
	if r := intake["1-spans"]; r["minute"] != 32.0 || r["total"] != 32.0 || r["tone"] != "good" || !strings.Contains(r["sub"].(string), "1 with errors in the last minute") {
		t.Errorf("spans: %v", r)
	}
	if r := intake["5-refused"]; r["tone"] != "bad" || !strings.Contains(r["sub"].(string), "nothing here takes /v1/metrics") {
		t.Errorf("refused: %v", r)
	}
	if r := intake["2-dropped"]; r["minute"] != 2.0 || r["tone"] != "warn" || !strings.Contains(r["sub"].(string), "without a start") {
		t.Errorf("dropped: %v", r)
	}
	if r := intake["3-lines"]; r["minute"] != 3.0 || r["sub"] != "3 since it started" {
		t.Errorf("lines: %v", r)
	}
	if _, ok := intake["4-profiles"]; ok {
		t.Error("a profiles row before any came")
	}
	svcs := api.rows("services")
	if r := svcs["shop"]; r["errors"] != 0.0 || r["p95"] == nil || r["lines"] == nil || r["first"] == nil {
		t.Errorf("shop: %v", r)
	}
	if r := svcs["pay"]; r["errors"] != 1.0 || r["error_pct"] != 100.0 || r["p95"] != nil {
		t.Errorf("pay (a child span, no entry span to time): %v", r)
	}
	if _, ok := svcs[statsNoName]; !ok {
		t.Errorf("a line without a service: %v", svcs)
	}
	if _, ok := svcs["gone"]; ok {
		t.Error("a service not seen for a day is still listed")
	}
	if r := api.rows("slowest")["01"]; r["name"] != "GET /slow" || r["max"] != 900.0 || r["trace"] != fmt.Sprintf("%032x", 99) {
		t.Errorf("slowest: %v", r)
	}
	if r := api.rows("failing")["01"]; r["name"] != "charge" || r["error"] != "timeout" || len(api.rows("failing")) != 1 {
		t.Errorf("failing: %v", api.rows("failing"))
	}
	if tr := api.rows("traces"); len(tr) != statsTop || tr["01"]["trace"] != fmt.Sprintf("%032x", 99) || tr["01"]["took"] != 900.0 {
		t.Errorf("traces: %d, newest %v", len(tr), tr["01"])
	}
	if r := api.rows("refused")["01"]; r["status"] != 404.0 || r["from"] != "10.0.0.5" || r["client"] != "otelcol/0.140" {
		t.Errorf("refused: %v", r)
	}
	m := api.rows("minutes") // started an hour ago: the whole hour
	if r := m[fmt.Sprint(now.Unix()/60*60)]; len(m) != statsMinutes || r["spans"] != 32.0 || r["lines"] != 3.0 || r["refused"] != 1.0 {
		t.Errorf("%d minutes, this one %v", len(m), r)
	}

	// Nothing new: the last minute empties, the latest traces stay, and once what was lately fades away, a tick
	// writes nothing.
	for range 200 {
		now = now.Add(statsEvery)
		s.write(ctx, s.tick())
	}
	if len(api.rows("traces")) != statsTop || len(api.rows("slowest")) == 0 {
		t.Error("the latest traces and the slowest operations went")
	}
	if r := api.rows("intake")["1-spans"]; r["minute"] != 0.0 || r["tone"] != "neutral" {
		t.Errorf("a quiet minute later: %v", r)
	}
	if len(s.ops) != 0 || api.rows("services")["shop"]["p95"] != nil {
		t.Errorf("after 50 quiet minutes, %d operations, shop %v", len(s.ops), api.rows("services")["shop"])
	}
	before := api.writes
	now = now.Add(statsEvery)
	s.write(ctx, s.tick())
	if api.writes != before {
		t.Errorf("an unchanged tick wrote %d times", api.writes-before)
	}
	now = now.Add(time.Hour)
	s.write(ctx, s.tick())
	for k, r := range api.rows("minutes") {
		if r["spans"] != 0.0 {
			t.Errorf("an hour later, minute %s is %v", k, r)
		}
	}

	// Another run carries on from what this one wrote.
	s2 := newRcvStatsTo(own, "otlp")
	s2.now = s.now
	s2.read(ctx)
	if s2.svcs["shop"] == nil || s2.svcs["shop"].first != s.svcs["shop"].first || !s2.missing["functions"] {
		t.Errorf("read back: %+v, missing %v", s2.svcs["shop"], s2.missing)
	}
	s2.write(ctx, s2.tick())
	if r := api.rows("services")["shop"]; r == nil {
		t.Error("the next run took shop off")
	}
}

func TestRcvStatsFunctions(t *testing.T) {
	api, own := newRecordsAPIT(t, "pyroscope", "intake", "services", "minutes", "refused", "functions")
	s := newRcvStatsTo(own, "pyroscope")
	p, err := foldedPprof([]byte("main;work;spin 60\nmain;work 30\nmain;idle 10\n"), pyroscopeSuffixes["cpu"], 1e7, 1e7, 1763200000e9, 10e9)
	if err != nil {
		t.Fatal(err)
	}
	s.profilesIn([]profileMsg{profileMsgOf(p, nil, map[string]string{"service_name": "checkout"})})
	s.write(context.Background(), s.tick())
	f := api.rows("functions")
	want := map[string][2]float64{"spin": {60, 60}, "work": {30, 90}, "idle": {10, 10}, "main": {0, 100}}
	if len(f) != len(want) {
		t.Fatalf("functions: %v", f)
	}
	for _, r := range f {
		w := want[r["function"].(string)]
		if r["self"] != w[0] || r["total"] != w[1] || r["service"] != "checkout" || r["profile"] != "CPU" {
			t.Errorf("%v, want self and total %v", r, w)
		}
	}
	if f["001"]["function"] != "spin" {
		t.Errorf("hottest first: %v", f["001"])
	}
	if r := api.rows("services")["checkout"]; r["profiles"] != 1.0 || r["kinds"] != "CPU" {
		t.Errorf("checkout: %v", r)
	}
	if r := api.rows("intake")["4-profiles"]; r["minute"] != 1.0 {
		t.Errorf("profiles: %v", r)
	}
}

// End to end: a Zipkin receiver counts the spans it takes and the pushes it refuses, and writes them.
func TestRcvStatsServe(t *testing.T) {
	api, own := newRecordsAPIT(t, "zipkin", "intake", "services", "minutes", "refused", "slowest", "failing", "traces")
	c := rcvConfig{kind: "zipkin", key: "k", stats: newRcvStatsTo(own, "zipkin")}
	c.stats.every = 20 * time.Millisecond
	addr, _, _, _ := serveTracesT(t, c)
	post := func(key, body string) int {
		return postT(t, "http://"+addr+"/api/v2/spans", key, body)
	}
	if code := postT(t, "http://"+addr+"/api/v2/metrics", "k", "{}"); code != http.StatusNotFound {
		t.Fatalf("a wrong path: %d", code)
	}
	if code := post("k", `[{"traceId":"463ac35c9f6413ad48485a3953bb6124","id":"a2fb4a1d1a96d312","name":"get /api","kind":"SERVER",
		"timestamp":1700000000000000,"duration":20000,"localEndpoint":{"serviceName":"shop"},"tags":{"error":"boom"}}]`); code != http.StatusAccepted {
		t.Fatalf("push: %d", code)
	}
	if code := post("nope", `[]`); code != http.StatusUnauthorized {
		t.Fatalf("a wrong key: %d", code)
	}
	waitForT(t, "the figures", func() bool {
		r := api.rows("refused")["01"]
		return api.rows("services")["shop"]["errors"] == 1.0 && r != nil && r["why"] == "no push key, or the wrong one" && r["status"] == 401.0
	})
	if r := api.rows("failing")["01"]; r["error"] != "boom" || r["service"] != "shop" {
		t.Errorf("failing: %v", r)
	}
	if r := api.rows("refused")["02"]; r["status"] != 404.0 || !strings.HasPrefix(r["why"].(string), "nothing here takes /api/v2/metrics") || r["what"] != "POST /api/v2/metrics" {
		t.Errorf("the wrong path: %v", r)
	}
}

func postT(t *testing.T, url, key, body string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

// A Jaeger client's packet that isn't a batch is refused over UDP, with nobody to tell but the widget.
func TestRcvStatsUDP(t *testing.T) {
	api, own := newRecordsAPIT(t, "jaeger", "intake", "services", "minutes", "refused", "slowest", "failing", "traces")
	c := rcvConfig{kind: "jaeger", stats: newRcvStatsTo(own, "jaeger")}
	c.stats.every = 20 * time.Millisecond
	_, _, udp, _ := serveTracesT(t, c)
	conn, err := net.Dial("udp", udp[0].String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("not thrift"))
	waitForT(t, "the refused packet", func() bool {
		r := api.rows("refused")["01"]
		return r != nil && r["via"] == "UDP" && r["what"] == "Thrift compact" && r["status"] == nil && r["from"] == "127.0.0.1"
	})
}

// Once a minute, from the first tick after the start, a receiver prints what came in and a row for each service, in
// messages of up to maxRowsPerTable services, for its module's history tables.
func TestRcvStatsHistory(t *testing.T) {
	s := newRcvStatsTo(ownAPI{}, "otlp")
	now := time.Unix(1763200000, 0)
	s.now = func() time.Time { return now }
	s.start = now
	s.history, s.print = true, func(any) {}
	tick := func() []map[string]any {
		now = now.Add(statsEvery)
		s.tick()
		var out []map[string]any
		b, _ := json.Marshal(s.hist)
		json.Unmarshal(b, &out)
		return out
	}
	s.tick() // at the start: nothing to say yet
	if s.hist != nil {
		t.Fatalf("history at the start: %v", s.hist)
	}
	ss := []traceSpan{statSpanT("shop", "GET /cart", fmt.Sprintf("%032x", 1), "", 20, "error")}
	for i := range 29 {
		ss = append(ss, statSpanT("shop", "GET /cart", fmt.Sprintf("%032x", i+2), "", 20, ""))
	}
	for i := range statsServices + 100 {
		ss = append(ss, statSpanT(fmt.Sprint("svc", i), "op", fmt.Sprintf("%032x", i+100), "", 5, ""))
	}
	s.spansIn(ss, nil)
	s.linesIn([]rcvEntry{{Line: "a", Labels: map[string]string{"service_name": "shop"}}})
	msgs := tick()
	if len(msgs) != 2 || msgs[0]["table"] != "services" || msgs[1]["intake"] != nil {
		t.Fatalf("%d messages, the first %v", len(msgs), msgs[0]["table"])
	}
	if in := msgs[0]["intake"].([]any)[0].(map[string]any); in["spans"] != float64(len(ss)) || in["errors"] != 1.0 || in["lines"] != 1.0 || in["refused"] != 0.0 {
		t.Errorf("intake: %v", in)
	}
	rows := map[string]map[string]any{}
	for _, m := range msgs {
		list := m["services"].([]any)
		if len(list) > maxRowsPerTable {
			t.Errorf("%d services in a message", len(list))
		}
		for _, r := range list {
			rows[r.(map[string]any)["service"].(string)] = r.(map[string]any)
		}
	}
	if r := rows["shop"]; len(rows) != statsServices+1 || r["rate"] != 2.0 || r["errors"] != 1.0 || r["error_pct"] != 3.33 || r["p95"] == nil || r["lines"] == nil {
		t.Errorf("%d services, shop %v", len(rows), r)
	}
	if r := rows[statsOther]; r["rate"] != statsRound(101/15.0) { // svc499 on
		t.Errorf("past the cap: %v", r)
	}
	for range 3 {
		if msgs := tick(); msgs != nil {
			t.Fatalf("history before a minute: %v", msgs)
		}
	}
	msgs = tick() // the minute since: nothing came
	if r := msgs[0]["services"].([]any)[0].(map[string]any); len(msgs) != 2 || r["rate"] != 0.0 || r["p95"] != nil {
		t.Errorf("a quiet minute: %d messages, %v", len(msgs), r)
	}

	// as a module: only when its module.json, in the folder it runs in, has the history tables
	t.Setenv("UNIDASH_URL", "http://127.0.0.1:1")
	t.Setenv("UNIDASH_TOKEN", "t")
	dir := t.TempDir()
	t.Chdir(dir)
	if newRcvStats("zipkin").history {
		t.Error("history without a module.json")
	}
	os.WriteFile(filepath.Join(dir, "module.json"), []byte(`{"tables":{"services":{"from":"services","columns":{"service":"text"}}}}`), 0o644)
	if !newRcvStats("zipkin").history {
		t.Error("no history with the tables")
	}
}

// A receiver's figures are saved in its module's tables from arrays and read by service, by charts and LogQL, but
// aren't shown among its lines; a line naming no table of its stays a line.
func TestRcvStatsHistorySaved(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	m := Manifest{Logs: &LogSpec{}, Traces: &SignalSpec{}, Tables: map[string]TableSpec{
		"services": {From: "services", Columns: Columns{"service": "text", "rate": "real", "error_pct": "real"}},
		"intake":   {From: "intake", Columns: Columns{"spans": "int", "lines": "int"}}},
		History: &HistorySpec{Key: []string{"services/service"}}}
	define(t, s, "rx", m)
	s.hub.logs.Load().define("rx", &m)
	f := s.hub.ensure("server/rx", "rx", false)
	f.setKeep(10)

	st := newRcvStatsTo(ownAPI{}, "otlp")
	st.history, st.print = true, func(any) {}
	st.tick()
	ss := []traceSpan{statSpanT("shop", "op", fmt.Sprintf("%032x", 999), "", 5, "")}
	for i := range statsServices + 10 {
		ss = append(ss, statSpanT(fmt.Sprint("svc", i), "op", fmt.Sprintf("%032x", i+1), "", 5, ""))
	}
	st.spansIn(ss, nil)
	st.tick()
	s.hub.publish(f, []byte(`{"line":"hello","table":"users"}`))
	for _, msg := range st.hist {
		b, _ := json.Marshal(msg)
		s.hub.publish(f, b)
	}
	s.hub.db.Load().flush()
	if got := kept(s, "server/rx"); strings.Contains(got, "services") || !strings.Contains(got, "hello") {
		t.Errorf("kept: %.300s", got)
	}
	if n := count(t, s, `SELECT count(*) FROM "rx/services"`); n != statsServices+1 {
		t.Errorf("%d service rows, want %d: the listed and the rest", n, statsServices+1)
	}
	if n := count(t, s, `SELECT count(*) FROM "rx/intake" WHERE spans = ?`, len(ss)); n != 1 {
		t.Errorf("%d intake rows", n)
	}

	now := time.Now().Unix()
	from, to := now-1800, now+1800
	_, body := get(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=3600", urlq(`max_over_time({feed="server/rx"} | services_service="(other services)" | unwrap services_rate [1h])`), from, to), "sess")
	if !strings.Contains(body, `"v":11}`) {
		t.Errorf("LogQL, the services past the cap: %s", body)
	}
	code, body := get(fmt.Sprintf("/api/history?feed=server/rx&keys=services/service&fields=services/rate&from=%d&to=%d&points=1", from, to), "sess")
	if code != 200 || !strings.Contains(body, `services/rate{\"services/service\":\"shop\"}`) {
		t.Errorf("by service: %d %.300s", code, body)
	}
}

func TestRcvStatsHistoryTablesChecked(t *testing.T) {
	for _, m := range []Manifest{
		{Logs: &LogSpec{}, Tables: map[string]TableSpec{"x": {Columns: Columns{"a": "int"}}}},
		{Traces: &SignalSpec{}, Table: Columns{"a": "int"}},
	} {
		if err := m.check("x"); err == nil {
			t.Errorf("passed: %+v", m)
		}
	}
	if err := (&Manifest{Profiles: &SignalSpec{}, Tables: map[string]TableSpec{"x": {From: "x", Columns: Columns{"a": "int"}}}}).check("x"); err != nil {
		t.Errorf("a table from an array: %v", err)
	}
}

// Each service's and kind's call tree lately, for flame graphs: whole numbers, under 8 KB however big the profiles,
// written once a minute.
func TestRcvStatsFlames(t *testing.T) {
	api, own := newRecordsAPIT(t, "pyroscope", "intake", "services", "minutes", "refused", "functions", "flames")
	s := newRcvStatsTo(own, "pyroscope")
	var folded strings.Builder
	folded.WriteString("main;work;spin 6000\n")
	for i := range 3000 { // more functions than it follows, with long names
		fmt.Fprintf(&folded, "main;f%d_%s;leaf%d %d\n", i, strings.Repeat("pkg.(*Type).method", 12), i%7, 1+i%13)
	}
	p, err := foldedPprof([]byte(folded.String()), pyroscopeSuffixes["cpu"], 1e7, 1e7, 1763200000e9, 10e9)
	if err != nil {
		t.Fatal(err)
	}
	s.profilesIn([]profileMsg{profileMsgOf(p, nil, map[string]string{"service_name": "checkout"})})
	if g := s.funcs[[2]string{"checkout", "CPU"}]; g == nil || g.nodes > statsFuncsPer+3 {
		t.Fatalf("the tree: %+v", g)
	}
	check := func(when string) {
		r := api.rows("flames")["checkout · CPU"]
		b, _ := json.Marshal(r["tree"])
		var tree struct {
			Names []string
			Nodes [][]json.Number
			Total json.Number
			Unit  string
		}
		d := json.NewDecoder(strings.NewReader(string(b)))
		d.UseNumber()
		if err := d.Decode(&tree); err != nil || r["service"] != "checkout" || r["profile"] != "CPU" || len(b) >= statsFlameMax || tree.Unit != "nanoseconds" || len(tree.Nodes) < 20 {
			t.Fatalf("%s: %v, %d bytes, %d nodes, unit %q", when, err, len(b), len(tree.Nodes), tree.Unit)
		}
		for _, n := range append(tree.Nodes, []json.Number{tree.Total}) {
			for _, v := range n {
				if _, err := v.Int64(); err != nil {
					t.Fatalf("%s: %v isn't a whole number", when, v)
				}
			}
		}
		for _, n := range tree.Names {
			if len(n) > statsFlameFn {
				t.Fatalf("%s: a name of %d bytes", when, len(n))
			}
		}
		if !slices.Contains(tree.Names, "spin") {
			t.Errorf("%s: the hottest function isn't there: %v", when, tree.Names[:10])
		}
	}
	s.tick()
	if len(api.rows("flames")) != 0 {
		t.Error("flames at the start")
	}
	s.write(context.Background(), s.tick())
	check("written")
	for range 4 { // faded by then
		s.write(context.Background(), s.tick())
	}
	check("a minute later")
}
