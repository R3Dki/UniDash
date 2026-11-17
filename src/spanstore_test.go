package unidash

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var testRand = rand.New(rand.NewPCG(7, 11)) // ids the same each run, so a filter's false positive can't come and go
var testRandMu sync.Mutex                   // parallel tests share it

func randHex(n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, n)
	testRandMu.Lock()
	for i := range b {
		b[i] = digits[testRand.IntN(16)]
	}
	testRandMu.Unlock()
	return string(b)
}

func TestTraceFilter(t *testing.T) {
	ids := map[string]bool{}
	for range 2000 {
		ids[randHex(32)] = true
	}
	ids["0000000000000000"+"00000000000000ab"] = true // a 64-bit id, padded
	f := traceFilter(ids)
	for id := range ids {
		if !filterHas(f, id) {
			t.Fatalf("the filter lost %s", id)
		}
	}
	fp := 0
	for range 20000 {
		if filterHas(f, randHex(32)) {
			fp++
		}
	}
	if fp > 20000*25/1000 {
		t.Errorf("%d false positives in 20000, want about 1 %%", fp)
	}
	if !filterHas(nil, randHex(32)) || filterHas(traceFilter(nil), randHex(32)) {
		t.Error("no filter may hold anything; an empty one nothing")
	}
}

// testSpan is a span of trace (32 hex digits) in service, started at ns.
func testSpan(trace, service string, ns int64) traceSpan {
	return traceSpan{TraceID: trace, SpanID: randHex(16), Start: ns, Name: "GET /" + service, Dur: 1000, Kind: "server",
		Resource: map[string]any{"service.name": service, "deployment.environment": "prod"}, Attrs: map[string]any{"http.status_code": 200.0}}
}

// spansMsg is a module's {"spans": [...]} message, as receivers print it.
func spansMsg(spans ...traceSpan) []byte {
	type modSpan struct {
		Start int64  `json:"start"`
		Name  string `json:"name"`
		traceSpan
	}
	var out []modSpan
	for _, sp := range spans {
		out = append(out, modSpan{sp.Start, sp.Name, sp})
	}
	b, _ := json.Marshal(map[string]any{"spans": out})
	return b
}

// twoTypePprof is a small CPU profile with two sample types, gzipped as Go writes them.
func twoTypePprof() []byte {
	p := &pprofProfile{
		strs:       []string{"", "samples", "count", "cpu", "nanoseconds", "main.work", "main.go", "main.main"},
		sampleType: []pprofType{{1, 2}, {3, 4}},
		periodType: pprofType{3, 4}, period: 10_000_000,
		functions: []pprofFunction{{id: 1, name: 5, filename: 6}, {id: 2, name: 7, filename: 6}},
		locations: []pprofLocation{{id: 1, lines: []pprofLine{{function: 1, line: 10}}}, {id: 2, lines: []pprofLine{{function: 2, line: 3}}}},
		samples:   []pprofSample{{locs: []uint64{1, 2}, values: []int64{3, 30_000_000}}, {locs: []uint64{2}, values: []int64{1, 10_000_000}}},
	}
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write(p.encode())
	zw.Close()
	return b.Bytes()
}

// newSpanTestServer is newLogTestServer with the module otel, which writes logs, traces and profiles.
func newSpanTestServer(t *testing.T) *Server {
	t.Helper()
	s := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.hub.logs.Load().define("otel", &Manifest{Logs: &LogSpec{}, Traces: &SignalSpec{}, Profiles: &SignalSpec{Labels: map[string]string{"region": ""}}})
	return s
}

func TestSpanStore(t *testing.T) {
	testRand = rand.New(rand.NewPCG(7, 11))
	s := newSpanTestServer(t)
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/otel", "otel", false)
	now := time.Now().UnixNano()
	traceA, traceB := randHex(32), randHex(32)
	var spans []traceSpan
	for i := range 50 { // traces of two services, and many others
		spans = append(spans, testSpan(randHex(32), "api", now-int64(100-i)*1e6))
	}
	a1, a2, b1 := testSpan(traceA, "api", now-50e6), testSpan(traceA, "db", now-49e6), testSpan(traceB, "db", now-48e6)
	a2.ParentID = a1.SpanID
	spans = append(spans, a1, a2, b1)
	if seq := s.hub.publish(f, spansMsg(spans...)); seq == 0 {
		t.Fatal("spans gave nothing to wait for")
	}
	s.hub.publish(f, []byte(`{"line":"a log line","ts":"`+time.Unix(0, now).UTC().Format(time.RFC3339Nano)+`"}`))
	bad := testSpan(randHex(32), "api", now)
	bad.SpanID = "nope"
	s.hub.publish(f, spansMsg(bad))
	if f.bad == "" || !strings.Contains(f.bad, "span id") {
		t.Errorf("a refused span shows on the feed: %q", f.bad)
	}
	ls.sync()

	streams := ls.spanStreams(0, nil)
	if len(streams) != 2 || streams[0].labels["service_name"] != "api" || streams[1].labels["deployment_environment"] != "prod" || streams[0].labels["agent"] != "desk" {
		t.Fatalf("span streams: %+v", streams)
	}
	if got := ls.streamsWhere(selectorMatch([]lqMatcher{{Name: "feed", Op: "=", Value: "desk/otel"}})); len(got) != 1 || got[0].labels["__kind"] != "" {
		t.Errorf("LogQL sees span streams: %+v", got)
	}
	if lines, _ := ls.recent("desk/otel", 100); len(lines) != 1 || lines[0].line != "a log line" {
		t.Errorf("a feed's recent lines are its log lines: %+v", lines)
	}

	check := func(when string) {
		t.Helper()
		got, err := ls.traceSpans(t.Context(), 0, traceA, 0, math.MaxInt64)
		if err != nil || len(got) != 2 || got[0].SpanID != a1.SpanID || got[1].ParentID != a1.SpanID || got[1].service() != "db" {
			t.Errorf("%s: trace A: %v %+v", when, err, got)
		}
		if got, _ := ls.traceSpans(t.Context(), 0, strings.ToUpper(traceB), now-60e6, now); len(got) != 1 || got[0].SpanID != b1.SpanID {
			t.Errorf("%s: trace B: %+v", when, got)
		}
		if got, _ := ls.traceSpans(t.Context(), 2, traceA, 0, math.MaxInt64); len(got) != 0 {
			t.Errorf("%s: another organization found trace A: %+v", when, got)
		}
		n := 0
		ls.readSpans(t.Context(), ls.spanStreams(1, func(l map[string]string) bool { return l["service_name"] == "db" }), 0, math.MaxInt64, false,
			func(_ *logStream, sp *traceSpan) bool { n++; return true })
		if n != 2 {
			t.Errorf("%s: read %d spans of db", when, n)
		}
	}
	check("in heads")
	ls.flushDue(true)
	check("in chunks")
	rows, _ := ls.sql.Query("SELECT s.labels, c.filter FROM chunks c JOIN streams s ON s.id = c.stream")
	for rows.Next() {
		var labels string
		var filter []byte
		rows.Scan(&labels, &filter)
		span := strings.Contains(labels, `"__kind":"span"`)
		want, got := "none", "none" // a trace id filter for spans, a token filter for log lines (logtokens.go)
		if span {
			want = "trace"
		} else if !strings.Contains(labels, `"__kind"`) {
			want = "token"
		}
		if len(filter) > 0 {
			got = map[bool]string{false: "trace", true: "token"}[filter[0]&tokenFilterMark != 0]
		}
		if got != want || span && strings.Contains(labels, "api") && filterHas(filter, traceB) {
			t.Errorf("chunk of %s: %s filter of %d bytes, holds trace B: %v", labels, got, len(filter), filterHas(filter, traceB))
		}
	}
	rows.Close()

	// Retention by kind: spans past Traces go, log lines stay for Logs.
	keep := func(_ int, _, _, kind string) int64 { return map[string]int64{"": 30 * day, "span": 1}[kind] }
	if _, err := retainLogs(ls, time.Now().Unix()+10, keep, nil); err != nil {
		t.Fatal(err)
	}
	var spanChunks, logChunks int
	ls.sql.QueryRow(`SELECT count(*) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.labels LIKE '%"\_\_kind":"span"%' ESCAPE '\'`).Scan(&spanChunks)
	ls.sql.QueryRow(`SELECT count(*) FROM chunks c JOIN streams s ON s.id = c.stream WHERE s.labels NOT LIKE '%"\_\_kind"%' ESCAPE '\'`).Scan(&logChunks)
	if spanChunks != 0 || logChunks != 1 {
		t.Errorf("after the spans' time: %d span chunks, %d log chunks", spanChunks, logChunks)
	}
}

func TestProfileStore(t *testing.T) {
	t.Parallel()
	s := newSpanTestServer(t)
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/otel", "otel", false)
	pp := twoTypePprof()
	msg, _ := json.Marshal(map[string]any{"profiles": []any{map[string]any{"ts": time.Now().UnixNano(),
		"labels": map[string]any{"service_name": "api", "region": "eu", "pod": "x"}, "pprof": base64.StdEncoding.EncodeToString(pp)}}})
	s.hub.publish(f, msg)
	ls.sync()
	streams := ls.streamsWhere(func(l map[string]string) bool { return l["__kind"] == "profile" })
	if len(streams) != 2 {
		t.Fatalf("%d profile streams, want one per sample type", len(streams))
	}
	types := []string{streams[0].labels["__type__"], streams[1].labels["__type__"]}
	slices.Sort(types)
	if types[0] != "process_cpu:cpu:nanoseconds:cpu:nanoseconds" || types[1] != "process_cpu:samples:count:cpu:nanoseconds" ||
		streams[0].labels["region"] != "eu" || streams[0].labels["service_name"] != "api" || streams[0].labels["pod"] != "" {
		t.Errorf("profile streams: %v %v", types, streams[0].labels)
	}
	ls.flushDue(true)
	n := 0
	err := ls.lines(t.Context(), streams, 0, math.MaxInt64, false, func(_ *logStream, e *logEntry) bool {
		parts, err := splitProfile([]byte(e.line)) // the pprof, as it was, uncompressed
		if err != nil || len(parts) != 1 {
			t.Errorf("a stored profile: %v", err)
		}
		n++
		return true
	})
	if err != nil || n != 2 {
		t.Errorf("read %d profiles: %v", n, err)
	}

	// Over Longest profile: refused, with the reason.
	r := *ls.rules.Load()
	r.MaxProfile = 100
	ls.rules.Store(&r)
	if _, err := ls.appendProfiles(1, "desk/otel", "otel", []profileEntry{{ts: 1, pprof: pp}}, nil); err == nil || !strings.Contains(err.Error(), "longest profile") {
		t.Errorf("a profile over the limit: %v", err)
	}
}

func TestSignalSpecCheck(t *testing.T) {
	for _, bad := range []map[string]string{{"__x": ""}, {"service_name": ""}, {"Feed": ""}, {"agent": ""}} {
		if (&Manifest{Name: "x", Traces: &SignalSpec{Labels: bad}}).check("x") == nil {
			t.Errorf("traces labels %v allowed", bad)
		}
	}
	if (&Manifest{Name: "x", Logs: &LogSpec{Labels: map[string]string{"__kind": ""}}}).check("x") == nil {
		t.Error("a log label starting with __ allowed")
	}
	l := parsedLine{labels: map[string]string{"__kind": "span", "service_name": "api"}, fields: []byte(`{"trace_id":"x"}`)}
	stripLabels(&l)
	if l.labels["__kind"] != "span" || len(l.labels) != 1 || !strings.Contains(string(l.fields), `"service_name":"api"`) {
		t.Errorf("a span over the feed's streams: %+v %s", l.labels, l.fields)
	}
}

// TestSpanTimesKept checks an OTLP span's start, end and events come back to the nanosecond, from its head and from
// its chunk, so an event at its very end stays within it.
func TestSpanTimesKept(t *testing.T) {
	s := newSpanTestServer(t)
	ls := s.hub.logs.Load()
	f := s.hub.ensure("desk/otel", "otel", false)
	start := time.Now().UnixNano()/1e6*1e6 + 123457 // not whole µs or ms
	end := start + 987654321
	trace := randHex(32)
	res := pbLenT(1, pbLenT(1, catT(pbStrT(1, "service.name"), pbLenT(2, pbStrT(1, "shop")))))
	span := catT(pbLenT(1, hexT(trace)), pbLenT(2, hexT("1111111111111111")), pbStrT(5, "GET /cart"),
		pbFixT(7, uint64(start)), pbFixT(8, uint64(end)),
		pbLenT(11, catT(pbFixT(1, uint64(start)), pbStrT(2, "first"))), pbLenT(11, catT(pbFixT(1, uint64(end-1)), pbStrT(2, "last"))))
	spans, err := otlpTraces(pbLenT(1, catT(res, pbLenT(2, pbLenT(2, span)))), true)
	if err != nil || len(spans) != 1 {
		t.Fatalf("decoded %v %+v", err, spans)
	}
	msg, _ := json.Marshal(map[string]any{"spans": []rcvSpan{{spans[0].Start, spans[0].Name, spans[0]}}}) // as the receiver prints it
	s.hub.publish(f, msg)
	ls.sync()
	for _, where := range []string{"head", "chunk"} {
		got, err := ls.traceSpans(t.Context(), 0, trace, 0, math.MaxInt64)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %v %+v", where, err, got)
		}
		sp := got[0]
		if sp.Start != start || sp.Start+sp.Dur != end || len(sp.Events) != 2 || sp.Events[0].T != start || sp.Events[1].T != end-1 {
			t.Errorf("%s: start %d end %d events %+v, want %d %d", where, sp.Start, sp.Start+sp.Dur, sp.Events, start, end)
		}
		ls.flushDue(true)
	}
}

func TestSpanPush(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	s.st.update(func(st *State) error {
		st.Tokens[hashToken("udt_push")] = &APIToken{ID: "p", Name: "collector", User: "admin", Scope: "full"}
		return nil
	})
	post := func(path, ctype, body string) (int, string) {
		req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		req.SetBasicAuth("x", "udt_push")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	now := time.Now().UnixNano()
	trace := randHex(32)
	otlp := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"api"}}]},"scopeSpans":[{"spans":[
		{"traceId":"%s","spanId":"0123456789abcdef","name":"GET /","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`, trace, now-1e9, now)
	if code, body := post("/v1/traces", "application/json", otlp); code != 200 || body != "{}" {
		t.Errorf("otlp traces: %d %s", code, body)
	}
	zipkin := fmt.Sprintf(`[{"traceId":"%s","id":"1111111111111111","name":"get","timestamp":%d,"duration":1000,"localEndpoint":{"serviceName":"web"}}]`, trace, now/1000)
	if code, body := post("/api/v2/spans", "application/json", zipkin); code != 202 {
		t.Errorf("zipkin: %d %s", code, body)
	}
	if code, body := post("/ingest?name=api.cpu&format=pprof", "application/octet-stream", string(twoTypePprof())); code != 200 {
		t.Errorf("pyroscope's /ingest: %d %s", code, body)
	}
	connect := fmt.Sprintf(`{"series":[{"labels":[{"name":"service_name","value":"alloyed"},{"name":"__name__","value":"process_cpu"}],"samples":[{"rawProfile":"%s"}]}]}`,
		base64.StdEncoding.EncodeToString(twoTypePprof()))
	if code, body := post("/push.v1.PusherService/Push", "application/json", connect); code != 200 || body != "{}\n" {
		t.Errorf("connect push: %d %q", code, body)
	}
	if code, body := post("/push.v1.PusherService/Push", "application/json", `{"series":`); code != 400 || !strings.Contains(body, `"code":"invalid_argument"`) {
		t.Errorf("a bad connect push: %d %s", code, body)
	}
	r := *s.rule()
	r.MaxProfile = 100
	s.applyRules(r)
	if code, body := post("/ingest?name=api.cpu&format=pprof", "application/octet-stream", string(twoTypePprof())); code != 400 || !strings.Contains(body, "longest profile") {
		t.Errorf("a profile over the limit: %d %s", code, body)
	}
	ls := s.hub.logs.Load()
	ls.sync()
	got, err := ls.traceSpans(context.Background(), 1, trace, 0, math.MaxInt64)
	if err != nil || len(got) != 2 {
		t.Errorf("pushed spans: %v %+v", err, got)
	}
	if st := ls.spanStreams(0, nil); len(st) != 2 || st[0].feed != "server/push" {
		t.Errorf("pushed span streams: %+v", st)
	}
	if st := ls.streamsWhere(func(l map[string]string) bool { return l["__kind"] == "profile" && l["service_name"] == "api" }); len(st) != 2 {
		t.Errorf("pushed profile streams: %+v", st)
	}
	if st := ls.streamsWhere(func(l map[string]string) bool { return l["__kind"] == "profile" && l["service_name"] == "alloyed" }); len(st) != 2 {
		t.Errorf("profile streams pushed over Connect: %+v", st)
	}
	if _, body := get("/api/query/labels", "sess"); strings.Contains(body, "__kind") || strings.Contains(body, "service_name") {
		t.Errorf("label lists show span streams' labels: %s", body)
	}
	if _, body := get("/loki/api/v1/labels", "sess"); strings.Contains(body, "__kind") {
		t.Errorf("Loki's label list shows span streams' labels: %s", body)
	}
}

func TestSpanStoreCluster(t *testing.T) {
	fastGossip(t)
	noStreamCache(t)
	a := logNode(t, "a", nodeOpts{})
	b := logNode(t, "b", nodeOpts{peers: []string{a.host()}})
	c := logNode(t, "c", nodeOpts{peers: []string{a.host()}})
	nodes := []*node{a, b, c}
	clusterUp(t, nodes...)
	for _, n := range nodes {
		n.s.hub.logs.Load().define("otel", &Manifest{Traces: &SignalSpec{}})
	}
	now := time.Now().UnixNano()
	trace := randHex(32)
	var spans []traceSpan
	for i := range 30 {
		spans = append(spans, testSpan(randHex(32), fmt.Sprint("svc", i%3), now-int64(i)*1e6))
	}
	spans = append(spans, testSpan(trace, "svc0", now-5e6), testSpan(trace, "svc1", now-4e6))
	sendLogs(t, a, "desk/otel", spansMsg(spans...))
	for _, n := range nodes {
		n.s.hub.logs.Load().flushDue(true)
	}
	for _, n := range nodes {
		got, err := n.s.hub.logs.Load().traceSpans(t.Context(), 0, trace, 0, math.MaxInt64)
		if err != nil || len(got) != 2 || got[0].service() != "svc0" {
			t.Errorf("trace from %s: %v %+v", n.s.cluster.name, err, got)
		}
	}
	if got := query(t, b, "sess", `{feed="desk/otel"}`); len(got.Lines) != 0 {
		t.Errorf("LogQL found spans: %+v", got.Lines)
	}
}

func TestSpanStoreShared(t *testing.T) {
	pg, _, nodes, _ := sharedTrio(t)
	for _, n := range nodes {
		n.s.hub.logs.Load().define("otel", &Manifest{Traces: &SignalSpec{}})
	}
	now := time.Now().UnixNano()
	trace := randHex(32)
	var spans []traceSpan
	for i := range 30 {
		spans = append(spans, testSpan(randHex(32), "api", now-int64(i)*1e6))
	}
	spans = append(spans, testSpan(trace, "api", now-5e6), testSpan(trace, "db", now-4e6))
	sendLogs(t, nodes[0], "desk/otel", spansMsg(spans...))
	for _, n := range nodes {
		n.s.hub.logs.Load().flushDue(true)
	}
	settle(t, nodes...)
	if k := indexCount(t, pg, `SELECT count(*) FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE c.filter IS NOT NULL AND s.labels LIKE '%"__kind":"span"%'`); k != 2 {
		t.Errorf("%d span chunks with a filter in the index, want 2", k)
	}
	for _, n := range nodes {
		if k := heldCount(n); k != 0 {
			t.Errorf("%s still holds %d chunks", n.s.cluster.name, k)
		}
		got, err := n.s.hub.logs.Load().traceSpans(t.Context(), 0, trace, 0, math.MaxInt64)
		if err != nil || len(got) != 2 {
			t.Errorf("trace from %s: %v %+v", n.s.cluster.name, err, got)
		}
	}
	// Retention by kind in the index: the spans go after Traces, the log lines stay.
	holder, _ := compactHolder(t, nodes...)
	holder.s.st.update(func(st *State) error { st.History.Traces = 60; return nil })
	compactAt(t, holder, time.Now().Unix()+3600, true)
	if k := indexCount(t, pg, `SELECT count(*) FROM _log_chunks c JOIN _log_streams s ON s.id = c.stream WHERE c.filter IS NOT NULL AND s.labels LIKE '%"__kind":"span"%'`); k != 0 {
		t.Errorf("%d span chunks left past Traces", k)
	}
	if k := indexCount(t, pg, `SELECT count(*) FROM _log_chunks`); k != 2 {
		t.Errorf("%d log chunks left, want 2", k)
	}
}

// TestSignalAcks: messages of a module with traces count for an agent's acks only when the agent said it spools them,
// as an older agent doesn't.
func TestSignalAcks(t *testing.T) {
	t.Parallel()
	s := newSpanTestServer(t)
	s.hub.logs.Load().define("zipkin", &Manifest{Traces: &SignalSpec{}})
	for _, spools := range []bool{false, true} {
		c := &agentConn{name: "pc", mods: map[string]*Manifest{"zipkin": {Traces: &SignalSpec{}}, "logs": {Logs: journalSpec}},
			feeds: map[string]*feed{"zipkin": s.hub.ensure("pc/zipkin", "zipkin", false), "logs": s.hub.ensure("pc/logs", "logs", false)}, spoolsAll: spools}
		s.ingest(c, append([]byte("zipkin\t"), spansMsg(testSpan(randHex(32), "api", time.Now().UnixNano()))...))
		s.ingest(c, append([]byte("logs\t"), journal(time.Now().Unix(), "6", "a.service", "x")...))
		if want := map[bool]int64{false: 1, true: 2}[spools]; c.acks.n != want {
			t.Errorf("an agent spooling traces %v: %d messages to ack, want %d", spools, c.acks.n, want)
		}
	}
}

// TestOwnHistoryFromBefore: an organization's own history settings saved before spans and profiles take the server's
// times for them; ones that say them keep theirs, 0 too.
func TestOwnHistoryFromBefore(t *testing.T) {
	st, err := parseState([]byte(`{"history":{"raw":1,"stages":[],"delete":0,"logs":0,"traces":11,"rawProfiles":12,"profiles":13},
		"orgs":{"2":{"name":"Old","history":{"raw":5,"stages":[],"delete":0,"logs":9}},"3":{"name":"New","history":{"raw":5,"traces":0,"rawProfiles":2,"profiles":3}},"4":{"name":"None"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if h := st.Orgs["2"].History; h.Traces != 11 || h.RawProfiles != 12 || h.Profiles != 13 || h.Logs != 9 {
		t.Errorf("settings from before: %+v", h)
	}
	if h := st.Orgs["3"].History; h.Traces != 0 || h.RawProfiles != 2 || h.Profiles != 3 {
		t.Errorf("settings that say them: %+v", h)
	}
	if st.Orgs["4"].History != nil {
		t.Error("an organization following the server's got settings of its own")
	}
}
