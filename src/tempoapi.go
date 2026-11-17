package unidash

import (
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Tempo-compatible HTTP API (/api/search, /api/traces/{id}, /api/metrics/…), so Grafana can use UniDash as a
// Tempo data source. It answers in Tempo's JSON shapes (OTLP for traces, protobuf when asked) on top of the TraceQL
// engine (traceql.go); authentication and organizations (X-Scope-OrgID) are as for the Loki API.

func (s *Server) tempoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/echo", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("echo")) })
	mux.HandleFunc("GET /api/status/buildinfo", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"version": "2.7.0", "revision": "unidash-" + version, "branch": "unidash"})
	})
	mux.HandleFunc("GET /api/search", s.tempoSearch)
	mux.HandleFunc("GET /api/search/tags", s.tempoTags(false))
	mux.HandleFunc("GET /api/v2/search/tags", s.tempoTags(true))
	mux.HandleFunc("GET /api/search/tag/{name}/values", s.tempoTagValues(false))
	mux.HandleFunc("GET /api/v2/search/tag/{name}/values", s.tempoTagValues(true))
	mux.HandleFunc("GET /api/traces/{id}", s.tempoTrace(false)) // POST /api/traces is Jaeger's collector
	mux.HandleFunc("GET /api/v2/traces/{id}", s.tempoTrace(true))
	mux.HandleFunc("GET /api/metrics/query_range", s.tempoMetrics(false))
	mux.HandleFunc("GET /api/metrics/query", s.tempoMetrics(true))
	mux.HandleFunc("POST /tempopb.StreamingQuerier/Search", s.tempoStream(tempoSearchParams, func(r *http.Request) ([]byte, int, error) {
		metas, run, code, err := s.tempoFind(r)
		if err != nil {
			return nil, code, err
		}
		return tempoSearchProto(metas, run), 0, nil
	}))
	for method, instant := range map[string]bool{"MetricsQueryRange": false, "MetricsQueryInstant": true} {
		mux.HandleFunc("POST /tempopb.StreamingQuerier/"+method, s.tempoStream(tempoRangeParams, func(r *http.Request) ([]byte, int, error) {
			res, code, err := s.tempoQueryMetrics(r, instant)
			if err != nil {
				return nil, code, err
			}
			return tempoMetricsProto(res, instant), 0, nil
		}))
	}
	mux.HandleFunc("POST /tempopb.StreamingQuerier/{method}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Grpc-Status", strconv.Itoa(grpcUnimplemented))
		w.Header().Set("Grpc-Message", url.PathEscape("UniDash streams Search and the metrics queries; tags are over HTTP"))
	})
}

// tempoAuth gives the log store for someone logged in or a program with an API token, as the Loki API does, else
// why not and the HTTP status to answer.
func (s *Server) tempoAuth(r *http.Request) (*logStore, int, error) {
	if name, _ := s.who(r); name == "" {
		if internal, _ := s.bearer(r); !internal {
			return nil, http.StatusUnauthorized, errors.New("log in, or send an API token")
		}
	}
	ls := s.hub.logs.Load()
	if ls == nil {
		return nil, http.StatusServiceUnavailable, errors.New("the log store isn't open")
	}
	return ls, 0, nil
}

// tempoStore is tempoAuth answering the error itself.
func (s *Server) tempoStore(w http.ResponseWriter, r *http.Request) *logStore {
	ls, code, err := s.tempoAuth(r)
	if err != nil {
		http.Error(w, err.Error(), code)
	}
	return ls
}

// tempoRun reads a Tempo request's range: start and end (unix seconds or nanoseconds, or since=<duration> before
// end), by default the last hour; else why not and the HTTP status.
func (s *Server) tempoRun(r *http.Request) (*runQuery, int, error) {
	ls, code, err := s.tempoAuth(r)
	if err != nil {
		return nil, code, err
	}
	q := r.URL.Query()
	to, ok1 := queryTime(q.Get("end"), time.Now().UnixNano())
	from, ok2 := queryTime(q.Get("start"), to-int64(time.Hour))
	if since := q.Get("since"); since != "" && q.Get("start") == "" {
		d, err := parseLokiDuration(since)
		from, ok2 = to-int64(d), err == nil
	}
	if !ok1 || !ok2 || from >= to {
		return nil, http.StatusBadRequest, errors.New("start and end are unix seconds, start before end")
	}
	var rec errRecorder
	if !s.queryRange(&rec, r, from, to) { // quota.go
		return nil, rec.code, errors.New(strings.TrimSpace(rec.msg.String()))
	}
	return &runQuery{ls: ls, see: s.visibleStreams(r), from: from, to: to}, 0, nil
}

// tempoQuery is tempoRun answering the error itself.
func (s *Server) tempoQuery(w http.ResponseWriter, r *http.Request) *runQuery {
	rq, code, err := s.tempoRun(r)
	if err != nil {
		http.Error(w, err.Error(), code)
	}
	return rq
}

// errRecorder keeps what a helper that answers errors itself (queryRange) would have sent.
type errRecorder struct {
	h    http.Header
	code int
	msg  strings.Builder
}

func (e *errRecorder) Header() http.Header {
	if e.h == nil {
		e.h = http.Header{}
	}
	return e.h
}
func (e *errRecorder) WriteHeader(code int)        { e.code = code }
func (e *errRecorder) Write(b []byte) (int, error) { return e.msg.Write(b) }

// tempoTagRe is one key=value of a search's tags (logfmt).
var tempoTagRe = regexp.MustCompile(`([^\s=]+)=("(?:[^"\\]|\\.)*"|\S*)`)

// tempoTagQuery writes the TraceQL for a search by tags (logfmt, like service.name="api" http.status_code=500) and
// the traces' least and most duration, as Tempo took searches before TraceQL.
func tempoTagQuery(tags, minDur, maxDur string) (string, error) {
	var conds []string
	for _, m := range tempoTagRe.FindAllStringSubmatch(tags, -1) {
		k, v := m[1], m[2]
		if u, err := strconv.Unquote(v); err == nil && strings.HasPrefix(v, `"`) {
			v = lqQuote(u)
		} else if _, err := strconv.ParseFloat(v, 64); err != nil && v != "true" && v != "false" {
			v = lqQuote(v)
		}
		field := tqField{".", k}.String()
		switch k {
		case "name":
			field = "name"
		case "status.code":
			field, v = "status", strings.Trim(v, `"`)
		}
		conds = append(conds, field+" = "+v)
	}
	for _, d := range []struct{ v, op string }{{minDur, ">="}, {maxDur, "<="}} {
		if d.v == "" {
			continue
		}
		if _, err := parseLokiDuration(d.v); err != nil {
			return "", errors.New("minDuration and maxDuration are durations, like 100ms")
		}
		conds = append(conds, "traceDuration "+d.op+" "+d.v)
	}
	if len(conds) == 0 {
		return "{}", nil
	}
	return "{ " + strings.Join(conds, " && ") + " }", nil
}

// tempoKV is an attribute as Tempo answers it: a KeyValue, in JSON or protobuf.
type tempoKV struct {
	key string
	val any
}

// tempoMeta is a trace a search found, as Tempo's TraceSearchMetadata.
type tempoMeta struct {
	f    *tqFound
	root *traceSpan
	svcs map[string]*svcStat
	sets []tempoSet
}

type tempoSet struct {
	spans   []*traceSpan // the first spss
	attrs   [][]tempoKV  // each one's values of the fields the query looks at
	matched int
	by      []tempoKV
}

// tempoFind runs Tempo's search: q (TraceQL) or tags, minDuration and maxDuration; limit (20) and spss (3). Else it
// says why not, and the HTTP status.
func (s *Server) tempoFind(r *http.Request) ([]tempoMeta, *tqRun, int, error) {
	rq, code, err := s.tempoRun(r)
	if err != nil {
		return nil, nil, code, err
	}
	q := r.URL.Query()
	query := q.Get("q")
	if query == "" {
		if query, err = tempoTagQuery(q.Get("tags"), q.Get("minDuration"), q.Get("maxDuration")); err != nil {
			return nil, nil, http.StatusBadRequest, err
		}
	}
	tq, err := parseTraceQL(query)
	if err != nil {
		return nil, nil, http.StatusBadRequest, err
	}
	spss := intParam(q.Get("spss"), 3, 1, 1000)
	start, run := time.Now(), rq.traceQL()
	found, err := run.search(r.Context(), tq, intParam(q.Get("limit"), 20, 1, 1000))
	if err != nil {
		return nil, nil, http.StatusBadRequest, err
	}
	run.done(start)
	fields := tq.fields()
	var metas []tempoMeta
	for _, f := range found {
		m := tempoMeta{f: f}
		m.root, m.svcs = f.head()
		for _, set := range f.sets {
			ts := tempoSet{spans: set.spans[:min(len(set.spans), spss)], matched: len(set.spans)}
			for _, sp := range ts.spans {
				ts.attrs = append(ts.attrs, tempoSpanAttrs(f.tqTrace, sp, fields))
			}
			for _, kv := range set.by {
				if kv.val != nil {
					ts.by = append(ts.by, tempoKV{"by(" + kv.key + ")", kv.val})
				}
			}
			m.sets = append(m.sets, ts)
		}
		metas = append(metas, m)
	}
	return metas, run, 0, nil
}

// tempoSearch answers Tempo's search in JSON.
func (s *Server) tempoSearch(w http.ResponseWriter, r *http.Request) {
	metas, run, code, err := s.tempoFind(r)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	kvs := func(list []tempoKV) []map[string]any {
		out := []map[string]any{}
		for _, kv := range list {
			out = append(out, map[string]any{"key": kv.key, "value": otlpValue(kv.val)})
		}
		return out
	}
	traces := []map[string]any{}
	for _, m := range metas {
		stats := map[string]any{}
		for name, st := range m.svcs {
			stats[name] = map[string]int{"spanCount": st.Spans, "errorCount": st.Errors}
		}
		sets := []map[string]any{}
		for _, set := range m.sets {
			spans := []map[string]any{}
			for i, sp := range set.spans {
				spans = append(spans, map[string]any{"spanID": sp.SpanID, "name": sp.Name, "startTimeUnixNano": strconv.FormatInt(sp.Start, 10),
					"durationNanos": strconv.FormatInt(sp.Dur, 10), "attributes": kvs(set.attrs[i])})
			}
			ss := map[string]any{"spans": spans, "matched": set.matched}
			if len(set.by) > 0 {
				ss["attributes"] = kvs(set.by)
			}
			sets = append(sets, ss)
		}
		t := map[string]any{"traceID": m.f.id, "rootServiceName": m.root.service(), "rootTraceName": m.root.Name,
			"startTimeUnixNano": strconv.FormatInt(m.f.start, 10), "durationMs": (m.f.end - m.f.start) / 1e6, "spanSets": sets, "serviceStats": stats}
		if len(sets) > 0 {
			t["spanSet"] = sets[0] // older Grafanas read the first one only
		}
		traces = append(traces, t)
	}
	writeJSON(w, map[string]any{"traces": traces, "metrics": map[string]any{"inspectedTraces": run.traces,
		"inspectedBytes": strconv.FormatInt(run.stats.Bytes, 10), "inspectedSpans": strconv.Itoa(run.stats.Lines), "completedJobs": 1, "totalJobs": 1}})
}

// tempoSearchProto is a search's answer as Tempo's SearchResponse{traces=1: TraceSearchMetadata{traceID=1,
// rootServiceName=2, rootTraceName=3, startTimeUnixNano=4, durationMs=5, spanSet=6, spanSets=7: SpanSet{spans=1:
// Span{spanID=1, name=2, startTimeUnixNano=3, durationNanos=4, attributes=5}, matched=2, attributes=3},
// serviceStats=8: map of ServiceStats{spanCount=1, errorCount=2}}, metrics=2}.
func tempoSearchProto(metas []tempoMeta, run *tqRun) []byte {
	var b profPB
	for _, m := range metas {
		b.msg(1, func(t *profPB) {
			t.str(1, m.f.id)
			t.str(2, m.root.service())
			t.str(3, m.root.Name)
			t.uint(4, uint64(m.f.start))
			t.uint(5, uint64((m.f.end-m.f.start)/1e6))
			for i, set := range m.sets {
				write := func(ss *profPB) {
					for j, sp := range set.spans {
						ss.msg(1, func(x *profPB) {
							x.str(1, sp.SpanID)
							x.str(2, sp.Name)
							x.uint(3, uint64(sp.Start))
							x.uint(4, uint64(sp.Dur))
							for _, kv := range set.attrs[j] {
								pbKV(x, 5, kv.key, kv.val)
							}
						})
					}
					ss.uint(2, uint64(set.matched))
					for _, kv := range set.by {
						pbKV(ss, 3, kv.key, kv.val)
					}
				}
				if i == 0 {
					t.msg(6, write)
				}
				t.msg(7, write)
			}
			for _, name := range slices.Sorted(maps.Keys(m.svcs)) {
				t.msg(8, func(e *profPB) {
					e.str(1, name)
					e.msg(2, func(v *profPB) {
						v.uint(1, uint64(m.svcs[name].Spans))
						v.uint(2, uint64(m.svcs[name].Errors))
					})
				})
			}
		})
	}
	b.msg(2, func(mt *profPB) { tempoStatsProto(mt, run.stats, run.traces) })
	return b
}

// tempoStatsProto writes Tempo's SearchMetrics{inspectedTraces=1, inspectedBytes=2, completedJobs=4, totalJobs=5,
// inspectedSpans=7}.
func tempoStatsProto(b *profPB, st queryStats, traces int) {
	b.uint(1, uint64(traces))
	b.uint(2, uint64(st.Bytes))
	b.uint(4, 1)
	b.uint(5, 1)
	b.uint(7, uint64(st.Lines))
}

// tempoSpanAttrs are the values a matched span has for the fields a query looks at, as Tempo returns them.
func tempoSpanAttrs(t *tqTrace, sp *traceSpan, fields []tqField) []tempoKV {
	var out []tempoKV
	for _, f := range fields {
		switch f.Name {
		case "name", "duration", "trace:id", "span:id": // the span's own fields
			if f.Scope == "" {
				continue
			}
		}
		if f.Scope == "" && tqTraceLevel[f.Name] {
			continue
		}
		if v, ok := t.get(sp, f); ok {
			out = append(out, tempoKV{f.Name, v})
		}
	}
	return out
}

// tempoTags lists attribute names: Tempo's first version all of them in tagNames, the second by scope (?scope=
// span, resource or intrinsic). ?q= (TraceQL) keeps those of the spans it takes.
func (s *Server) tempoTags(v2 bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rq := s.tempoQuery(w, r)
		if rq == nil {
			return
		}
		_, may, err := tagQuery("name", r.URL.Query().Get("q"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		tags, err := rq.traceQL().tags(r.Context(), may)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !v2 {
			names := slices.Compact(slices.Sorted(slices.Values(append(tags["span"], tags["resource"]...))))
			writeJSON(w, map[string]any{"tagNames": append([]string{}, names...)})
			return
		}
		scopes := []map[string]any{}
		for _, sc := range []string{"resource", "span", "intrinsic", "event", "link", "instrumentation"} {
			if want := r.URL.Query().Get("scope"); want == "" || want == "all" || want == sc {
				scopes = append(scopes, map[string]any{"name": sc, "tags": append([]string{}, tags[sc]...)})
			}
		}
		writeJSON(w, map[string]any{"scopes": scopes})
	}
}

// tempoTagValues lists a tag's values: in the first version an attribute by its name (service.name), in the second
// a field (resource.service.name, span.x, .x, status, …) with its values' types. ?q= keeps the spans it takes.
func (s *Server) tempoTagValues(v2 bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rq := s.tempoQuery(w, r)
		if rq == nil {
			return
		}
		name := r.PathValue("name")
		if _, err := parseTQField(name); err != nil && !v2 {
			name = tqField{".", name}.String() // a bare attribute name
		}
		f, may, err := tagQuery(name, r.URL.Query().Get("q"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		vals, err := rq.traceQL().tagValues(r.Context(), f, may)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if v2 {
			writeJSON(w, map[string]any{"tagValues": vals})
			return
		}
		out := []string{}
		for _, v := range vals {
			out = append(out, v.Value)
		}
		writeJSON(w, map[string]any{"tagValues": out})
	}
}

// tempoTrace gives a trace by its id as OTLP: JSON ({"batches": […]}, in the second version {"trace":
// {"resourceSpans": […]}}), or protobuf (Tempo's Trace, or TraceByIDResponse) with Accept: application/protobuf.
func (s *Server) tempoTrace(v2 bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ls := s.tempoStore(w, r)
		if ls == nil {
			return
		}
		id, ok := normTraceID(r.PathValue("id"))
		from, to, ok2 := traceWindow(r.URL.Query().Get("start"), r.URL.Query().Get("end"))
		if !ok || !ok2 {
			http.Error(w, "give a trace id of up to 32 hex digits, and start and end as unix seconds", http.StatusBadRequest)
			return
		}
		spans, err := s.findTrace(r, ls, id, from, to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(spans) == 0 {
			http.Error(w, "trace not found", http.StatusNotFound)
			return
		}
		groups := otlpGroups(spans)
		if strings.Contains(r.Header.Get("Accept"), "application/protobuf") {
			b := otlpProto(groups)
			if v2 {
				var resp profPB
				resp.bytes(1, b)
				b = resp
			}
			w.Header().Set("Content-Type", "application/protobuf")
			w.Write(b)
			return
		}
		if v2 {
			writeJSON(w, map[string]any{"trace": map[string]any{"resourceSpans": otlpJSON(groups)}})
			return
		}
		writeJSON(w, map[string]any{"batches": otlpJSON(groups)})
	}
}

// tempoQueryMetrics runs a TraceQL metrics query: q, start, end and step for a range, or q, start and end for one
// value per series over the whole range; else it says why not, and the HTTP status.
func (s *Server) tempoQueryMetrics(r *http.Request, instant bool) (*queryResult, int, error) {
	rq, code, err := s.tempoRun(r)
	if err != nil {
		return nil, code, err
	}
	tq, err := parseTraceQL(r.URL.Query().Get("q"))
	if err == nil && instant {
		rq.step, rq.from = rq.to-rq.from, rq.to // one step: the whole range
	} else if err == nil {
		rq.step, err = spanStep(r.URL.Query().Get("step"), rq.from, rq.to)
	}
	var res *queryResult
	if err == nil {
		res, err = rq.runTraceQL(r.Context(), tq)
	}
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	return res, 0, nil
}

// tempoLabels are a series' labels as Tempo's KeyValues (quantiles and buckets as doubles), and as promLabels.
func tempoLabels(labels map[string]string) ([]tempoKV, string) {
	var kvs []tempoKV
	var prom []string
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		var v any = labels[k]
		if k == "p" || k == "__bucket" {
			f, _ := strconv.ParseFloat(labels[k], 64)
			v = pbDouble(f)
		}
		kvs = append(kvs, tempoKV{k, v})
		prom = append(prom, k+"="+strconv.Quote(labels[k]))
	}
	return kvs, "{" + strings.Join(prom, ", ") + "}"
}

// tempoMetrics answers a metrics query in JSON: series of samples, or of one value for an instant query.
func (s *Server) tempoMetrics(instant bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		res, code, err := s.tempoQueryMetrics(r, instant)
		if err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		series := []map[string]any{}
		for _, sr := range res.Series {
			kvs, prom := tempoLabels(sr.Labels)
			labels := []map[string]any{}
			for _, kv := range kvs {
				labels = append(labels, map[string]any{"key": kv.key, "value": otlpValue(kv.val)})
			}
			out := map[string]any{"labels": labels, "promLabels": prom}
			if instant {
				out["value"] = sr.Points[len(sr.Points)-1].V
			} else {
				samples := make([]map[string]any, len(sr.Points))
				for i, p := range sr.Points {
					samples[i] = map[string]any{"timestampMs": strconv.FormatInt(p.T/1e6, 10), "value": p.V}
				}
				out["samples"] = samples
				var exs []map[string]any
				for _, ex := range sr.Exemplars {
					exs = append(exs, map[string]any{"labels": []map[string]any{{"key": "trace:id", "value": otlpValue(ex.TraceID)},
						{"key": "span:id", "value": otlpValue(ex.SpanID)}}, "value": ex.V, "timestampMs": strconv.FormatInt(ex.T/1e6, 10)})
				}
				if exs != nil {
					out["exemplars"] = exs
				}
			}
			series = append(series, out)
		}
		writeJSON(w, map[string]any{"series": series, "metrics": map[string]any{"inspectedSpans": strconv.Itoa(res.Stats.Lines),
			"inspectedBytes": strconv.FormatInt(res.Stats.Bytes, 10), "completedJobs": 1, "totalJobs": 1}})
	}
}

// tempoMetricsProto is a metrics answer as Tempo's QueryRangeResponse{series=1: TimeSeries{labels=1, samples=2:
// Sample{value=1 double, timestamp_ms=2}, prom_labels=3, exemplars=4: Exemplar{labels=1, value=2, timestamp_ms=3}},
// metrics=2}, or for an instant query QueryInstantResponse{series=1: InstantSeries{labels=1, value=2, promLabels=3},
// metrics=2}. (Sample's fields are numbered value first, unlike Exemplar's: as Grafana's Tempo data source reads it.)
func tempoMetricsProto(res *queryResult, instant bool) []byte {
	var b profPB
	for _, sr := range res.Series {
		b.msg(1, func(ts *profPB) {
			kvs, prom := tempoLabels(sr.Labels)
			for _, kv := range kvs {
				pbKV(ts, 1, kv.key, kv.val)
			}
			if instant {
				ts.double(2, sr.Points[len(sr.Points)-1].V)
			}
			for _, p := range sr.Points {
				if !instant {
					ts.msg(2, func(sm *profPB) {
						sm.double(1, p.V)
						sm.int(2, p.T/1e6)
					})
				}
			}
			ts.str(3, prom)
			for _, ex := range sr.Exemplars {
				if !instant {
					ts.msg(4, func(e *profPB) {
						pbKV(e, 1, "trace:id", ex.TraceID)
						pbKV(e, 1, "span:id", ex.SpanID)
						e.double(2, ex.V)
						e.int(3, ex.T/1e6)
					})
				}
			}
		})
	}
	b.msg(2, func(mt *profPB) { tempoStatsProto(mt, res.Stats, 0) })
	return b
}

// ---- Tempo's streaming gRPC

// tempoStream answers one of Tempo's streaming gRPC methods (tempopb.StreamingQuerier), which Grafana's Tempo data
// source calls when streaming is on: params turns the request message into the HTTP API's parameters, answer runs
// them; the whole answer goes as one message, then the status.
func (s *Server) tempoStream(params func(msg []byte) (url.Values, error), answer func(r *http.Request) ([]byte, int, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			http.Error(w, "this is a gRPC method", http.StatusUnsupportedMediaType)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/grpc")
		fail := func(code int, msg string) { // a trailers-only reply
			h.Set("Grpc-Status", strconv.Itoa(code))
			h.Set("Grpc-Message", url.PathEscape(msg))
			w.WriteHeader(http.StatusOK)
		}
		msg, err := grpcRead(w, r) // receive_grpc.go
		var vals url.Values
		if err == nil {
			vals, err = params(msg)
		}
		if ge, ok := err.(*grpcError); ok {
			fail(ge.code, ge.msg)
			return
		} else if err != nil {
			fail(grpcInvalid, err.Error())
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.RawQuery = vals.Encode()
		reply, status, err := answer(r2)
		if err != nil {
			code := map[int]int{http.StatusUnauthorized: grpcUnauthed, http.StatusForbidden: 7, http.StatusTooManyRequests: grpcExhausted,
				http.StatusServiceUnavailable: 14}[status]
			fail(cmp.Or(code, grpcInvalid), err.Error())
			return
		}
		h.Set("Trailer", "Grpc-Status") // declared first, so HTTP/1.1 keeps it too: a cluster passes a query on that way
		w.WriteHeader(http.StatusOK)
		w.Write(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(reply))))
		w.Write(reply)
		h.Set("Grpc-Status", "0")
	}
}

// tempoSearchParams reads Tempo's SearchRequest{Tags=1: map, MinDurationMs=2, MaxDurationMs=3, Limit=4, start=5,
// end=6 (unix seconds), Query=8, SpansPerSpanSet=9}.
func tempoSearchParams(msg []byte) (url.Values, error) {
	v := url.Values{}
	var tags []string
	num := func(key string, n uint64, unit string) {
		if n > 0 {
			v.Set(key, strconv.FormatUint(n, 10)+unit)
		}
	}
	err := rcvPB(msg, func(f int, n uint64, b []byte) error {
		switch f {
		case 1:
			var k, val string
			err := rcvPB(b, func(f int, _ uint64, b []byte) error {
				if f == 1 {
					k = string(b)
				} else if f == 2 {
					val = string(b)
				}
				return nil
			})
			if _, nerr := strconv.ParseFloat(val, 64); nerr != nil && val != "true" && val != "false" {
				val = strconv.Quote(val)
			}
			tags = append(tags, k+"="+val)
			return err
		case 2:
			num("minDuration", n, "ms")
		case 3:
			num("maxDuration", n, "ms")
		case 4:
			num("limit", n, "")
		case 5:
			num("start", n, "")
		case 6:
			num("end", n, "")
		case 8:
			v.Set("q", string(b))
		case 9:
			num("spss", n, "")
		}
		return nil
	})
	if len(tags) > 0 {
		v.Set("tags", strings.Join(tags, " "))
	}
	return v, err
}

// tempoRangeParams reads Tempo's QueryRangeRequest{query=1, start=2, end=3, step=4} (unix ns, step in ns), or
// QueryInstantRequest{query=1, start=2, end=3}.
func tempoRangeParams(msg []byte) (url.Values, error) {
	v := url.Values{}
	err := rcvPB(msg, func(f int, n uint64, b []byte) error {
		switch {
		case f == 1:
			v.Set("q", string(b))
		case f == 2 && n > 0:
			v.Set("start", strconv.FormatUint(n, 10))
		case f == 3 && n > 0:
			v.Set("end", strconv.FormatUint(n, 10))
		case f == 4 && n > 0:
			v.Set("step", strconv.FormatFloat(float64(n)/1e9, 'f', -1, 64))
		}
		return nil
	})
	return v, err
}

// ---- OTLP

// otlpGroup is a trace's spans of one resource, by instrumentation scope, as OTLP's ResourceSpans.
type otlpGroup struct {
	resource map[string]any
	scopes   []*otlpScope
}

type otlpScope struct {
	name, version string
	attrs         map[string]any
	spans         []*traceSpan
}

func otlpGroups(spans []*traceSpan) []*otlpGroup {
	var out []*otlpGroup
	byRes := map[string]*otlpGroup{}
	for _, sp := range spans {
		key, _ := json.Marshal(sp.Resource) // map keys come sorted
		g := byRes[string(key)]
		if g == nil {
			g = &otlpGroup{resource: sp.Resource}
			byRes[string(key)] = g
			out = append(out, g)
		}
		i := slices.IndexFunc(g.scopes, func(sc *otlpScope) bool {
			return sc.name == sp.Scope && sc.version == sp.ScopeVer && maps.EqualFunc(sc.attrs, sp.ScopeAttrs, func(a, b any) bool { return text(a) == text(b) })
		})
		if i < 0 {
			i = len(g.scopes)
			g.scopes = append(g.scopes, &otlpScope{name: sp.Scope, version: sp.ScopeVer, attrs: sp.ScopeAttrs})
		}
		g.scopes[i].spans = append(g.scopes[i].spans, sp)
	}
	return out
}

// otlpValue is an attribute's value as OTLP JSON's AnyValue. Numbers that are whole are ints: JSON kept no difference.
func otlpValue(v any) map[string]any {
	switch x := v.(type) {
	case string:
		return map[string]any{"stringValue": x}
	case bool:
		return map[string]any{"boolValue": x}
	case pbDouble:
		return map[string]any{"doubleValue": float64(x)}
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<63 {
			return map[string]any{"intValue": strconv.FormatInt(int64(x), 10)}
		}
		return map[string]any{"doubleValue": x}
	case []any:
		vals := make([]map[string]any, len(x))
		for i, e := range x {
			vals[i] = otlpValue(e)
		}
		return map[string]any{"arrayValue": map[string]any{"values": vals}}
	case map[string]any:
		return map[string]any{"kvlistValue": map[string]any{"values": otlpAttrs(x)}}
	}
	return map[string]any{"stringValue": text(v)}
}

func otlpAttrs(m map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, map[string]any{"key": k, "value": otlpValue(m[k])})
	}
	return out
}

// otlpJSON is the groups as OTLP JSON's ResourceSpans; ids are hex, as OTLP JSON has them.
func otlpJSON(groups []*otlpGroup) []map[string]any {
	ns := func(t int64) string { return strconv.FormatInt(t, 10) }
	out := []map[string]any{}
	for _, g := range groups {
		var scopes []map[string]any
		for _, sc := range g.scopes {
			var spans []map[string]any
			for _, sp := range sc.spans {
				j := map[string]any{"traceId": sp.TraceID, "spanId": sp.SpanID, "name": sp.Name,
					"kind": "SPAN_KIND_" + strings.ToUpper(cmp.Or(sp.Kind, "unspecified")), "startTimeUnixNano": ns(sp.Start),
					"endTimeUnixNano": ns(sp.Start + sp.Dur), "attributes": otlpAttrs(sp.Attrs), "status": map[string]any{}}
				if sp.ParentID != "" {
					j["parentSpanId"] = sp.ParentID
				}
				if sp.Status != "" {
					j["status"] = map[string]any{"code": "STATUS_CODE_" + strings.ToUpper(sp.Status), "message": sp.StatusMsg}
				}
				var evs, links []map[string]any
				for _, ev := range sp.Events {
					evs = append(evs, map[string]any{"timeUnixNano": ns(ev.T), "name": ev.Name, "attributes": otlpAttrs(ev.Attrs)})
				}
				for _, l := range sp.Links {
					links = append(links, map[string]any{"traceId": l.TraceID, "spanId": l.SpanID, "attributes": otlpAttrs(l.Attrs)})
				}
				if evs != nil {
					j["events"] = evs
				}
				if links != nil {
					j["links"] = links
				}
				spans = append(spans, j)
			}
			scopes = append(scopes, map[string]any{"scope": map[string]any{"name": sc.name, "version": sc.version, "attributes": otlpAttrs(sc.attrs)}, "spans": spans})
		}
		out = append(out, map[string]any{"resource": map[string]any{"attributes": otlpAttrs(g.resource)}, "scopeSpans": scopes})
	}
	return out
}

// otlpProto is the groups as Tempo's Trace message: ResourceSpans (OTLP's protobuf) as field 1.
func otlpProto(groups []*otlpGroup) []byte {
	var tr profPB
	for _, g := range groups {
		tr.msg(1, func(rs *profPB) {
			rs.msg(1, func(res *profPB) { pbAttrs(res, 1, g.resource) })
			for _, sc := range g.scopes {
				rs.msg(2, func(ss *profPB) {
					ss.msg(1, func(is *profPB) {
						is.str(1, sc.name)
						is.str(2, sc.version)
						pbAttrs(is, 3, sc.attrs)
					})
					for _, sp := range sc.spans {
						ss.msg(2, func(m *profPB) { pbSpan(m, sp) })
					}
				})
			}
		})
	}
	return tr
}

func pbFixed64(b *profPB, num int, v int64) {
	b.tag(num, 1)
	*b = binary.LittleEndian.AppendUint64(*b, uint64(v))
}

func pbHex(b *profPB, num int, id string) {
	if raw, err := hex.DecodeString(id); err == nil && len(raw) > 0 {
		b.bytes(num, raw)
	}
}

func pbSpan(m *profPB, sp *traceSpan) {
	pbHex(m, 1, sp.TraceID)
	pbHex(m, 2, sp.SpanID)
	pbHex(m, 4, sp.ParentID)
	m.str(5, sp.Name)
	m.uint(6, uint64(max(slices.Index(otlpKinds, sp.Kind), 0))) // receive_traces.go
	pbFixed64(m, 7, sp.Start)
	pbFixed64(m, 8, sp.Start+sp.Dur)
	pbAttrs(m, 9, sp.Attrs)
	for _, ev := range sp.Events {
		m.msg(11, func(e *profPB) {
			pbFixed64(e, 1, ev.T)
			e.str(2, ev.Name)
			pbAttrs(e, 3, ev.Attrs)
		})
	}
	for _, l := range sp.Links {
		m.msg(13, func(lm *profPB) {
			pbHex(lm, 1, l.TraceID)
			pbHex(lm, 2, l.SpanID)
			pbAttrs(lm, 4, l.Attrs)
		})
	}
	m.msg(15, func(st *profPB) {
		if sp.StatusMsg != "" {
			st.str(2, sp.StatusMsg)
		}
		st.uint(3, uint64(max(slices.Index(otlpStatus, sp.Status), 0)))
	})
}

// pbAttrs writes attributes as repeated KeyValue in field num.
func pbAttrs(b *profPB, num int, m map[string]any) {
	for _, key := range slices.Sorted(maps.Keys(m)) {
		pbKV(b, num, key, m[key])
	}
}

// pbKV writes a KeyValue in field num.
func pbKV(b *profPB, num int, key string, v any) {
	b.msg(num, func(kv *profPB) {
		kv.str(1, key)
		kv.msg(2, func(av *profPB) { pbValue(av, v) })
	})
}

// pbDouble is a number written as a double even when it's whole (Tempo's quantile and bucket labels).
type pbDouble float64

// pbValue writes an AnyValue; its fields are a oneof, so false and 0 are written too.
func pbValue(av *profPB, v any) {
	switch x := v.(type) {
	case string:
		av.str(1, x)
	case bool:
		av.tag(2, 0)
		*av = append(*av, map[bool]byte{false: 0, true: 1}[x])
	case pbDouble:
		av.tag(4, 1)
		*av = binary.LittleEndian.AppendUint64(*av, math.Float64bits(float64(x)))
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<63 {
			av.tag(3, 0)
			*av = binary.AppendUvarint(*av, uint64(int64(x)))
		} else {
			av.tag(4, 1)
			*av = binary.LittleEndian.AppendUint64(*av, math.Float64bits(x))
		}
	case []any:
		av.msg(5, func(arr *profPB) {
			for _, e := range x {
				arr.msg(1, func(ev *profPB) { pbValue(ev, e) })
			}
		})
	case map[string]any:
		av.msg(6, func(kl *profPB) { pbAttrs(kl, 1, x) })
	default:
		av.str(1, text(v))
	}
}
