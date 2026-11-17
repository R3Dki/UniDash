package unidash

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// UniDash's span API (/api/spans/…, docs/traces.md): TraceQL searches and metrics, a trace's spans, the attributes
// spans have, and the service graph. Sessions and API tokens, and organizations, as for /api/query.

// spanRoutes registers the span API and Tempo's (tempoapi.go).
func (s *Server) spanRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/spans/search", s.getSpanSearch)
	mux.HandleFunc("GET /api/spans/trace/{id}", s.getSpanTrace)
	mux.HandleFunc("GET /api/spans/query", s.getSpanQuery)
	mux.HandleFunc("GET /api/spans/tags", s.getSpanTags)
	mux.HandleFunc("GET /api/spans/tags/{name}/values", s.getSpanTagValues)
	mux.HandleFunc("GET /api/spans/servicegraph", s.getServiceGraph)
	s.tempoRoutes(mux)
}

// spanQuery reads a span request's range (from and to, default the last hour), step, and feed (only that feed's
// spans), as queryParams does for LogQL, else answers and returns nil.
func (s *Server) spanQuery(w http.ResponseWriter, r *http.Request) *runQuery {
	ls := s.queryStore(w, r)
	if ls == nil {
		return nil
	}
	from, to, ok := queryWindow(w, r)
	if !ok || !s.queryRange(w, r, from, to) { // quota.go
		return nil
	}
	step, err := spanStep(r.URL.Query().Get("step"), from, to)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil
	}
	see := s.visibleStreams(r)
	if feed := r.URL.Query().Get("feed"); feed != "" { // one source's spans, as its widget shows them
		all := see
		see = func(st *logStream) bool { return st.feed == feed && all(st) }
	}
	return &runQuery{ls: ls, see: see, from: from, to: to, step: step}
}

// spanStep reads a metrics query's step, seconds or a duration; by default about 250 points over the range.
func spanStep(v string, from, to int64) (int64, error) {
	return queryStep(v, from, to, int64(time.Second))
}

// queryStep reads a metrics query's step (LogQL's, TraceQL's and profiles'), seconds or a duration of a millisecond
// at least; by default about 250 points over the range, and least at least.
func queryStep(v string, from, to, least int64) (int64, error) {
	step := max((to-from)/250, least)
	if v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			step = int64(min(f, 1e9) * 1e9) // a billion seconds is plenty, and int64 holds it in ns
		} else if d, err := parseLokiDuration(v); err == nil && d > 0 {
			step = int64(d)
		} else {
			return 0, errors.New("step is seconds or a duration like 1m")
		}
		if step < int64(time.Millisecond) { // 1e-10 would be 0, dividing by zero
			return 0, errors.New("step is a millisecond at least")
		}
	}
	if (to-from)/step > 11_000 {
		return 0, errors.New("too many steps: make step bigger")
	}
	return step, nil
}

// intParam reads a whole number parameter between lo and hi, def when missing or not a number.
func intParam(v string, def, lo, hi int) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return min(max(n, lo), hi)
}

// spanOut is a span as the API gives it: traceSpan's JSON with its start and name.
type spanOut struct {
	*traceSpan
	Start int64  `json:"start"`
	Name  string `json:"name"`
}

func outSpans(spans []*traceSpan) []spanOut {
	out := make([]spanOut, len(spans))
	for i, sp := range spans {
		out[i] = spanOut{sp, sp.Start, sp.Name}
	}
	return out
}

type svcStat struct {
	Spans  int `json:"spans"`
	Errors int `json:"errors"`
}

// head is a found trace's root (its earliest span when the root wasn't found) and its services' spans and errors.
func (f *tqFound) head() (*traceSpan, map[string]*svcStat) {
	root, svcs := f.root, map[string]*svcStat{}
	for _, sp := range f.spans {
		if root == nil || f.root == nil && sp.Start < root.Start {
			root = sp
		}
		st := svcs[sp.service()]
		if st == nil {
			st = &svcStat{}
			svcs[sp.service()] = st
		}
		st.Spans++
		if sp.Status == "error" {
			st.Errors++
		}
	}
	return root, svcs
}

// getSpanSearch finds traces: ?q= (TraceQL, default {}), from, to, limit (traces, default 20) and spss (matched
// spans given per spanset, default 3). Newest first.
func (s *Server) getSpanSearch(w http.ResponseWriter, r *http.Request) {
	rq := s.spanQuery(w, r)
	if rq == nil {
		return
	}
	q := r.URL.Query()
	tq, err := parseTraceQL(cmp.Or(q.Get("q"), "{}"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	spss := intParam(q.Get("spss"), 3, 1, 1000)
	start, run := time.Now(), rq.traceQL()
	found, err := run.search(r.Context(), tq, intParam(q.Get("limit"), 20, 1, 1000))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	run.done(start)
	type matched struct {
		Spans   []spanOut      `json:"spans"`   // the first spss
		Matched int            `json:"matched"` // how many there are
		By      map[string]any `json:"by,omitempty"`
	}
	type trace struct {
		TraceID     string              `json:"traceId"`
		RootService string              `json:"rootService"`
		RootName    string              `json:"rootName"`
		Start       int64               `json:"start"`    // ns
		Duration    int64               `json:"duration"` // ns
		Spans       int                 `json:"spans"`
		Services    map[string]*svcStat `json:"services"`
		Matched     []matched           `json:"matched"`
	}
	out := []trace{}
	for _, f := range found {
		root, svcs := f.head()
		t := trace{f.id, root.service(), root.Name, f.start, f.end - f.start, len(f.spans), svcs, nil}
		for _, set := range f.sets {
			m := matched{outSpans(set.spans[:min(len(set.spans), spss)]), len(set.spans), nil}
			for _, kv := range set.by {
				if m.By == nil {
					m.By = map[string]any{}
				}
				m.By[kv.key] = kv.val
			}
			t.Matched = append(t.Matched, m)
		}
		out = append(out, t)
	}
	writeJSON(w, map[string]any{"traces": out, "stats": run.stats, "partial": run.partial})
}

// getSpanTrace gives every span of a trace, oldest first: ?from=&to= (default: as far back as spans are kept).
func (s *Server) getSpanTrace(w http.ResponseWriter, r *http.Request) {
	ls := s.queryStore(w, r)
	if ls == nil {
		return
	}
	id, ok := normTraceID(r.PathValue("id"))
	if !ok {
		http.Error(w, "a trace id is up to 32 hex digits", http.StatusBadRequest)
		return
	}
	from, to, ok := traceWindow(r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if !ok {
		http.Error(w, "from and to are unix seconds, nanoseconds or RFC 3339 times, from before to", http.StatusBadRequest)
		return
	}
	spans, err := s.findTrace(r, ls, id, from, to)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if len(spans) == 0 {
		http.Error(w, "no such trace", http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"traceId": id, "spans": outSpans(spans)})
}

// traceWindow reads a trace lookup's range: from the beginning, to an hour from now (clocks differ), by default.
func traceWindow(fromV, toV string) (from, to int64, ok bool) {
	to, ok1 := queryTime(toV, time.Now().Add(time.Hour).UnixNano())
	from, ok2 := queryTime(fromV, 0)
	return from, to, ok1 && ok2 && from < to
}

// findTrace is a trace's spans in the span streams r may read, oldest first.
func (s *Server) findTrace(r *http.Request, ls *logStore, id string, from, to int64) ([]*traceSpan, error) {
	see := s.visibleStreams(r)
	streams := slices.DeleteFunc(ls.spanStreams(0, nil), func(st *logStream) bool { return !see(st) })
	return ls.traceSpansIn(r.Context(), streams, id, from, to)
}

// getSpanQuery runs a TraceQL metrics query: ?q=&from=&to=&step=, answered as /api/query answers.
func (s *Server) getSpanQuery(w http.ResponseWriter, r *http.Request) {
	rq := s.spanQuery(w, r)
	if rq == nil {
		return
	}
	tq, err := parseTraceQL(r.URL.Query().Get("q"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := rq.runTraceQL(r.Context(), tq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, res)
}

// ---- tags

// maxTagSpans is how many of the range's newest spans attribute names and values come from.
// shortcut: a sample, not every span of the range; keep each chunk's attribute names with it if rare ones go missing.
const maxTagSpans = 100_000

// maxTagValues is the most values given for one field.
const maxTagValues = 1000

// recentSpans calls fn with up to maxTagSpans of the range's newest spans, those may takes (nil: every one).
func (q *tqRun) recentSpans(ctx context.Context, may func(*traceSpan) bool, fn func(*traceSpan)) error {
	q.maxSpans = min(q.maxSpans, maxTagSpans)
	return q.spans(ctx, q.spanStreams(nil), q.from, q.to, true, "", func(e *logEntry) bool {
		if sp, err := spanOf(e); err == nil && (may == nil || may(sp)) {
			fn(sp)
		}
		return true
	})
}

// tags are the attribute names of the range's newest spans (those may takes, nil for all), by scope (span,
// resource, event, link, instrumentation), and the intrinsics.
func (q *tqRun) tags(ctx context.Context, may func(*traceSpan) bool) (map[string][]string, error) {
	scopes := map[string]map[string]bool{"span": {}, "resource": {}, "event": {}, "link": {}, "instrumentation": {}}
	names := func(scope string, m map[string]any) {
		for k := range m {
			scopes[scope][k] = true
		}
	}
	err := q.recentSpans(ctx, may, func(sp *traceSpan) {
		names("span", sp.Attrs)
		names("resource", sp.Resource)
		names("instrumentation", sp.ScopeAttrs)
		for _, ev := range sp.Events {
			names("event", ev.Attrs)
		}
		for _, l := range sp.Links {
			names("link", l.Attrs)
		}
	})
	out := map[string][]string{"intrinsic": slices.Sorted(maps.Keys(tqIntrinsics))}
	for scope, set := range scopes {
		out[scope] = slices.Sorted(maps.Keys(set))
	}
	return out, err
}

// tagValue is a value a field has, and its type, as Tempo names them: string, int, float, bool, duration or keyword
// (statuses and kinds).
type tagValue struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// tagValues are the values a field has in the range's newest spans (those may takes, nil for all), at most
// maxTagValues, sorted.
func (q *tqRun) tagValues(ctx context.Context, f tqField, may func(*traceSpan) bool) ([]tagValue, error) {
	t, seen := &tqTrace{}, map[string]string{}
	kind := fieldKind(f)
	err := q.recentSpans(ctx, may, func(sp *traceSpan) {
		v, ok := t.get(sp, f)
		if !ok || len(seen) >= maxTagValues {
			return
		}
		typ, s := "string", text(v)
		switch x := v.(type) {
		case float64:
			typ = "float"
			if kind == "duration" {
				typ, s = "duration", lqFmtDur(time.Duration(x))
			} else if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
				typ = "int"
			}
		case bool:
			typ = "bool"
		case string:
			if kind == "status" || kind == "kind" {
				typ = "keyword"
			}
		default:
			return // lists and maps aren't offered
		}
		seen[s] = typ
	})
	out := []tagValue{}
	for _, v := range slices.Sorted(maps.Keys(seen)) {
		out = append(out, tagValue{seen[v], v})
	}
	return out, err
}

// getSpanTags lists the attribute names spans (meeting ?q=, optional) have in the range, by scope (span, resource,
// event, link, instrumentation), and the intrinsics.
func (s *Server) getSpanTags(w http.ResponseWriter, r *http.Request) {
	rq := s.spanQuery(w, r)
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
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, tags)
}

// getSpanTagValues lists the values a field (name, status, resource.service.name, span.http.method, .x) has in the
// range, of spans meeting ?q= (TraceQL, optional).
func (s *Server) getSpanTagValues(w http.ResponseWriter, r *http.Request) {
	rq := s.spanQuery(w, r)
	if rq == nil {
		return
	}
	f, may, err := tagQuery(r.PathValue("name"), r.URL.Query().Get("q"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	vals, err := rq.traceQL().tagValues(r.Context(), f, may)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, map[string]any{"tag": f.String(), "values": vals})
}

// tagQuery reads a tag values request: the field, and the spans q's filters take (nil: every one).
func tagQuery(name, q string) (tqField, func(*traceSpan) bool, error) {
	f, err := parseTQField(name)
	if err != nil || q == "" {
		return f, nil, err
	}
	tq, err := parseTraceQL(q)
	if err != nil {
		return f, nil, fmt.Errorf("q: %w", err)
	}
	return f, loose(tq.Set), nil
}

// getServiceGraph gives the services and the calls between them in the range (servicegraph.go).
func (s *Server) getServiceGraph(w http.ResponseWriter, r *http.Request) {
	rq := s.spanQuery(w, r)
	if rq == nil {
		return
	}
	g, err := rq.traceQL().serviceGraph(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, g)
}
