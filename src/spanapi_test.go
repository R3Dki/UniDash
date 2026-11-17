package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// spanRig is queryRig with four traces of testTrace in the store, a minute apart, the newest a minute ago. do sends a
// request with a session and header pairs; starts are the traces' starts, newest first; rng is from and to around them.
func spanRig(t *testing.T) (s *Server, do func(path, session string, hdr ...string) (int, string), starts []int64, rng string) {
	t.Helper()
	s, _ = queryRig(t)
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	now := time.Now().UnixNano()
	for i := range 4 {
		start := now - int64(i+1)*int64(time.Minute)
		var spans []traceSpan
		for _, sp := range testTrace(start) {
			spans = append(spans, *sp)
		}
		if _, err := s.hub.logs.Load().appendSpans(1, "desk/otel", "otlp", spans, nil); err != nil {
			t.Fatal(err)
		}
		starts = append(starts, start)
	}
	do = func(path, session string, hdr ...string) (int, string) {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: session})
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	return s, do, starts, fmt.Sprintf("&from=%d&to=%d", now-10*int64(time.Minute), now+int64(time.Second))
}

func traceIDOf(start int64) string { return fmt.Sprintf("%032x", start) }

func TestSpanSearch(t *testing.T) {
	t.Parallel()
	_, do, starts, rng := spanRig(t)
	type found struct {
		Traces []struct {
			TraceID, RootService, RootName string
			Start, Duration                int64
			Spans                          int
			Services                       map[string]svcStat
			Matched                        []struct {
				Spans []struct {
					SpanID string `json:"span_id"`
					Name   string
				}
				Matched int
				By      map[string]any
			}
		}
		Partial bool
	}
	search := func(q, more, session string) (int, found, string) {
		code, body := do("/api/spans/search?q="+urlq(q)+rng+more, session)
		var f found
		if code == 200 {
			if err := json.Unmarshal([]byte(body), &f); err != nil {
				t.Fatal(err)
			}
		}
		return code, f, body
	}
	code, f, body := search(`{ status = error }`, "", "sess")
	if code != 200 || len(f.Traces) != 4 {
		t.Fatalf("errors: %d %s", code, body)
	}
	for i, tr := range f.Traces {
		if tr.TraceID != traceIDOf(starts[i]) || tr.Start != starts[i] || tr.RootService != "frontend" || tr.RootName != "GET /" ||
			tr.Spans != 5 || tr.Duration != int64(100*time.Millisecond) || tr.Services["api"] != (svcStat{3, 1}) ||
			len(tr.Matched) != 1 || tr.Matched[0].Matched != 1 || tr.Matched[0].Spans[0].SpanID != "000000000000000d" || tr.Matched[0].Spans[0].Name != "SELECT" {
			t.Errorf("trace %d: %+v", i, tr)
		}
	}
	if _, f, _ := search(`{}`, "&limit=2", "sess"); len(f.Traces) != 2 || f.Traces[0].TraceID != traceIDOf(starts[0]) || f.Traces[1].TraceID != traceIDOf(starts[1]) {
		t.Errorf("limit: %+v", f.Traces)
	}
	if _, f, _ := search(`{ kind = server } > { kind = client }`, "", "sess"); len(f.Traces) != 4 || f.Traces[0].Matched[0].Matched != 2 {
		t.Errorf("structural: %+v", f.Traces)
	}
	if _, f, _ := search(`{ resource.service.name = "api" && name = "cache" }`, "", "sess"); len(f.Traces) != 4 || f.Traces[0].Matched[0].Spans[0].Name != "cache" {
		t.Errorf("by service: %+v", f.Traces)
	}
	if _, f, _ := search(`{ resource.service.name = "nope" }`, "", "sess"); len(f.Traces) != 0 {
		t.Errorf("no service: %+v", f.Traces)
	}
	if _, f, _ := search(`{ rootServiceName = "frontend" && traceDuration >= 100ms } | by(resource.service.name)`, "&spss=1", "sess"); len(f.Traces) != 4 ||
		len(f.Traces[0].Matched) != 2 || f.Traces[0].Matched[1].By["resource.service.name"] != "api" || len(f.Traces[0].Matched[1].Spans) != 1 || f.Traces[0].Matched[1].Matched != 3 {
		t.Errorf("by: %+v", f.Traces)
	}
	if _, f, body := search(`{}`, "", "ann"); len(f.Traces) != 0 {
		t.Errorf("ann may not see the otel feed: %s", body)
	}
	if _, f, _ := search(`{}`, "&feed=desk/otel", "sess"); len(f.Traces) != 4 {
		t.Errorf("its feed: %+v", f.Traces)
	}
	if _, f, _ := search(`{}`, "&feed=desk/other", "sess"); len(f.Traces) != 0 {
		t.Errorf("another feed: %+v", f.Traces)
	}
	if code, _, _ := search(`{ nope = 1 }`, "", "sess"); code != 400 {
		t.Errorf("bad query: %d", code)
	}
	if code, _, _ := search(`{}`, "", ""); code != 401 {
		t.Errorf("no login: %d", code)
	}

	code, body = do("/api/spans/trace/"+traceIDOf(starts[2]), "sess")
	var tr struct {
		TraceID string
		Spans   []spanOut
	}
	json.Unmarshal([]byte(body), &tr)
	if code != 200 || tr.TraceID != traceIDOf(starts[2]) || len(tr.Spans) != 5 || !strings.Contains(body, `"name":"GET /"`) || !strings.Contains(body, fmt.Sprintf(`"start":%d`, starts[2])) {
		t.Errorf("trace: %d %s", code, body)
	}
	if code, _ := do("/api/spans/trace/"+strings.Repeat("f", 32), "sess"); code != 404 {
		t.Errorf("no such trace: %d", code)
	}
	if code, _ := do("/api/spans/trace/xyz", "sess"); code != 400 {
		t.Errorf("bad id: %d", code)
	}
	if code, _ := do("/api/spans/trace/"+traceIDOf(starts[2]), "ann"); code != 404 {
		t.Errorf("ann got a trace: %d", code)
	}
}

func TestSpanMetricsAndTags(t *testing.T) {
	t.Parallel()
	s, do, starts, rng := spanRig(t)
	query := func(q string) (int, queryResult, string) {
		code, body := do("/api/spans/query?q="+urlq(q)+rng+"&step=600", "sess")
		var res queryResult
		json.Unmarshal([]byte(body), &res)
		return code, res, body
	}
	last := func(res queryResult, labels string) float64 {
		for _, sr := range res.Series {
			if b, _ := json.Marshal(sr.Labels); string(b) == labels && len(sr.Points) > 0 {
				return math.Round(sr.Points[len(sr.Points)-1].V*1e9) / 1e9
			}
		}
		return -1
	}
	code, res, body := query(`{ kind = server } | count_over_time() by (resource.service.name)`)
	if code != 200 || res.Kind != "series" || last(res, `{"resource.service.name":"api"}`) != 4 || last(res, `{"resource.service.name":"frontend"}`) != 4 || res.Stats.Lines != 20 {
		t.Errorf("count: %d %s", code, body)
	}
	// Exemplars: the first span in each tenth of the range, at its point's value for a count, its own for a quantile.
	known := map[string]bool{}
	for _, st := range starts {
		known[traceIDOf(st)] = true
	}
	for _, sr := range res.Series {
		if n := len(sr.Exemplars); n == 0 || n > 4 { // the four traces fall in two or three tenths of the range
			t.Errorf("exemplars of %v: %+v", sr.Labels, sr.Exemplars)
		}
		for i, ex := range sr.Exemplars {
			if ex.V != 4 || !known[ex.TraceID] || len(ex.SpanID) != 16 || i > 0 && ex.T <= sr.Exemplars[i-1].T {
				t.Errorf("exemplar of %v: %+v", sr.Labels, ex)
			}
		}
	}
	if _, res, body := query(`{ resource.service.name = "api" && kind = server } | quantile_over_time(duration, 0.5) | topk(1)`); len(res.Series) != 1 ||
		len(res.Series[0].Exemplars) == 0 || res.Series[0].Exemplars[0].V != 0.076 {
		t.Errorf("quantile's exemplars: %s", body)
	}
	if _, res, body := query(`{ kind = server } | rate()`); last(res, `{}`) != math.Round(8.0/600*1e9)/1e9 {
		t.Errorf("rate: %s", body)
	}
	if _, res, body := query(`{ resource.service.name = "api" && kind = server } | quantile_over_time(duration, 0.5, 0.9)`); last(res, `{"p":"0.5"}`) != 0.076 || last(res, `{"p":"0.9"}`) != 0.076 {
		t.Errorf("quantiles: %s", body)
	}
	if _, res, body := query(`{ rootName = "GET /" } | count_over_time()`); last(res, `{}`) != 20 {
		t.Errorf("by whole traces: %s", body)
	}
	if _, res, body := query(`({ kind = server } > { kind = client }) | max_over_time(span.nope)`); len(res.Series) != 0 {
		t.Errorf("no values: %s", body)
	}
	if _, res, body := query(`{ name = "cache" } | histogram_over_time(duration)`); last(res, `{"__bucket":"0.004194304"}`) != 4 {
		t.Errorf("histogram: %s", body) // 3 ms: under 2^22 ns
	}
	if _, res, body := query(`{} | compare({ status = error })`); last(res, `{"__meta_type":"selection","name":"SELECT"}`) != 4 ||
		last(res, `{"__meta_type":"baseline","resource.service.name":"api"}`) != 8 || last(res, `{"__meta_type":"selection_total","name":""}`) != 4 {
		t.Errorf("compare: %s", body)
	}
	if _, res, body := query(`{} | compare({ status = error }, 1)`); last(res, `{"__meta_type":"baseline","name":"GET /api"}`) != 8 ||
		last(res, `{"__meta_type":"baseline","name":"cache"}`) != -1 {
		t.Errorf("compare's top value: %s", body)
	}
	if _, res, body := query(`{} | count_over_time() by (name) | topk(1)`); len(res.Series) != 1 || last(res, `{"name":"GET /api"}`) != 8 {
		t.Errorf("topk: %s", body)
	}
	if _, res, body := query(`{ kind = server } | count_over_time() with (sample=true)`); last(res, `{}`) != 8 {
		t.Errorf("sample=true under its target looks at every trace: %s", body)
	}
	if _, res, body := query(`{ kind = server } | count_over_time() with (sample=0.5)`); len(res.Series) > 0 && int(last(res, `{}`))%4 != 0 {
		t.Errorf("sample=0.5 counts whole traces, doubled: %s", body)
	}
	if code, _, _ := query(`{ kind = server }`); code != 422 {
		t.Errorf("a search isn't a metrics query: %d", code)
	}

	code, body = do("/api/spans/tags?"+rng, "sess")
	var tags map[string][]string
	json.Unmarshal([]byte(body), &tags)
	if code != 200 || !strings.Contains(fmt.Sprint(tags["span"]), "http.method") || fmt.Sprint(tags["resource"]) != "[deployment.environment service.name]" ||
		!strings.Contains(fmt.Sprint(tags["intrinsic"]), "duration") {
		t.Errorf("tags: %d %s", code, body)
	}
	for _, c := range []struct{ path, want string }{
		{"/api/spans/tags/resource.service.name/values?", `{"tag":"resource.service.name","values":[{"type":"string","value":"api"},{"type":"string","value":"frontend"}]}`},
		{"/api/spans/tags/status/values?", `{"tag":"status","values":[{"type":"keyword","value":"error"},{"type":"keyword","value":"unset"}]}`},
		{"/api/spans/tags/span.http.status_code/values?", `{"tag":"span.http.status_code","values":[{"type":"int","value":"500"}]}`},
		{"/api/spans/tags/name/values?q=" + urlq(`{ kind = client }`), `{"tag":"name","values":[{"type":"string","value":"GET /api"},{"type":"string","value":"SELECT"}]}`},
	} {
		if _, body := do(c.path+rng, "sess"); strings.TrimSpace(body) != c.want {
			t.Errorf("%s: %s", c.path, body)
		}
	}
	if code, _ := do("/api/spans/tags/nope/values?"+rng, "sess"); code != 400 {
		t.Errorf("bad field: %d", code)
	}

	// Many traces are read in one pass rather than one by one through the filters.
	ids := []string{}
	for _, st := range starts {
		ids = append(ids, traceIDOf(st))
	}
	for i := len(ids); i <= traceLookups; i++ {
		ids = append(ids, fmt.Sprintf("%032x", i))
	}
	run := (&runQuery{ls: s.hub.logs.Load(), see: func(*logStream) bool { return true }}).traceQL()
	if got, err := run.wholeTraces(t.Context(), ids, starts[3], starts[0]+1); err != nil || len(got) != 4 || len(got[ids[0]]) != 5 || len(got[ids[3]]) != 5 {
		t.Errorf("whole traces in one pass: %d %v", len(got), err)
	}

	// Recording rules take TraceQL metrics; the Span metrics preset records each service's rates.
	if err := checkRecording(spanMetricsRules); err != nil {
		t.Fatal(err)
	}
	if err := checkRecording([]RecordingRule{{Name: "x", Query: `{ kind = server }`, Every: 60}}); err == nil || !strings.Contains(err.Error(), "metric query") {
		t.Errorf("took a search: %v", err)
	}
	if err := checkRecording([]RecordingRule{{Name: "x", Query: `{ kind = server } | rate() by (nope)`, Every: 60}}); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("took a bad query: %v", err)
	}
	at := time.Unix(0, starts[0]).Add(30 * time.Second) // the last minute holds the newest trace only
	if err := s.recordRule(t.Context(), spanMetricsRules[0], at); err != nil {
		t.Fatal(err)
	}
	s.hub.logs.Load().sync()
	_, body = do(fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&step=60", urlq(`last_over_time({feed="server/recorded", rule="span_requests"} | unwrap value [5m]) by (resource_service_name)`),
		at.Unix()-60, at.Unix()+60), "sess")
	if !strings.Contains(body, `"labels":{"resource_service_name":"api"}`) || !strings.Contains(body, fmt.Sprintf(`"v":%v}`, 1.0/60)) {
		t.Errorf("recorded: %s", body)
	}
}

func TestServiceGraphAndSpansRead(t *testing.T) {
	t.Parallel()
	s, do, _, rng := spanRig(t)
	var g serviceGraph
	code, body := do("/api/spans/servicegraph?"+rng, "sess")
	json.Unmarshal([]byte(body), &g)
	perSec := 4.0 / (10*60 + 1)
	if code != 200 || g.Spans != 20 || g.Sampled != 1 || len(g.Nodes) != 3 || len(g.Edges) != 2 {
		t.Fatalf("graph: %d %s", code, body)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	api, fe, pg := g.Nodes[0], g.Nodes[1], g.Nodes[2]
	if api.ID != "api" || api.Virtual || !near(api.Rate, perSec) || api.ErrorShare != 0 || !near(api.P50, 0.076) ||
		fe.ID != "frontend" || fe.Virtual || !near(fe.Rate, perSec) || !near(fe.P95, 0.1) {
		t.Errorf("nodes: %+v", g.Nodes)
	}
	// The db call has no server span: its db.system names a virtual node, with what the api saw of it.
	if pg.ID != "postgres" || !pg.Virtual || !near(pg.Rate, perSec) || pg.ErrorShare != 1 || !near(pg.P50, 0.05) {
		t.Errorf("virtual node: %+v", pg)
	}
	if e := g.Edges[0]; e.Source != "api" || e.Target != "postgres" || !near(e.Errors, perSec) {
		t.Errorf("edge to postgres: %+v", e)
	}
	if e := g.Edges[1]; e.Source != "frontend" || e.Target != "api" || !near(e.Rate, perSec) || e.Errors != 0 || !near(e.P95, 0.08) {
		t.Errorf("edge: %+v", e)
	}

	ls := s.hub.logs.Load()
	r := *ls.rules.Load()
	r.MaxSpansRead = 6
	ls.rules.Store(&r)
	if code, body := do("/api/spans/servicegraph?"+rng, "sess"); code != 200 || json.Unmarshal([]byte(body), &g) != nil || g.Spans > 6 || g.Sampled >= 1 {
		t.Errorf("sampled graph: %d %s", code, body)
	}
	if code, body := do("/api/spans/search?q="+urlq(`{}`)+rng, "sess"); code != 200 || !strings.Contains(body, `"partial":true`) || strings.Count(body, `"traceId"`) != 2 {
		t.Errorf("search past Spans read: %d %s", code, body)
	}
	if code, body := do("/api/spans/query?q="+urlq(`{} | rate()`)+rng, "sess"); code != 422 || !strings.Contains(body, "Spans read") {
		t.Errorf("metrics past Spans read: %d %s", code, body)
	}
}

// TestServiceGraphHotROD has a trace shaped as Jaeger's HotROD sends them: its database and cache calls are client
// spans of services of their own ("mysql", "redis-manual") right under the caller's server span, with the newer
// semantic conventions' attributes.
func TestServiceGraphHotROD(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	now := time.Now().UnixNano()
	ms := int64(time.Millisecond)
	mk := func(id, parent, svc, kind string, attrs map[string]any) traceSpan {
		return traceSpan{TraceID: strings.Repeat("ab", 16), SpanID: id, ParentID: parent, Start: now - 60_000*ms, Dur: 10 * ms,
			Name: id, Kind: kind, Attrs: attrs, Resource: map[string]any{"service.name": svc}}
	}
	spans := []traceSpan{
		mk("0000000000000001", "", "frontend", "server", nil),
		mk("0000000000000002", "0000000000000001", "frontend", "client", nil),
		mk("0000000000000003", "0000000000000002", "customer", "server", nil),
		mk("0000000000000004", "0000000000000003", "mysql", "client", map[string]any{"service.peer.name": "mysql", "db.system.name": "mysql"}),
		mk("0000000000000005", "0000000000000003", "redis-manual", "client", map[string]any{"db.system.name": "redis"}),
	}
	if _, err := s.hub.logs.Load().appendSpans(1, "desk/otel", "otlp", spans, nil); err != nil {
		t.Fatal(err)
	}
	code, body := get(fmt.Sprintf("/api/spans/servicegraph?from=%d&to=%d", now-120_000*ms, now), "sess")
	var g serviceGraph
	if code != 200 || json.Unmarshal([]byte(body), &g) != nil {
		t.Fatalf("graph: %d %s", code, body)
	}
	var nodes, edges []string
	for _, n := range g.Nodes {
		nodes = append(nodes, fmt.Sprint(n.ID, map[bool]string{true: "(virtual)"}[n.Virtual]))
	}
	for _, e := range g.Edges {
		edges = append(edges, e.Source+">"+e.Target)
	}
	if fmt.Sprint(nodes) != "[customer frontend mysql redis(virtual) redis-manual]" ||
		fmt.Sprint(edges) != "[customer>mysql customer>redis-manual frontend>customer redis-manual>redis]" {
		t.Errorf("nodes %v, edges %v", nodes, edges)
	}
}
