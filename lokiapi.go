package main

import (
	"net/http"
	"slices"
	"strconv"
	"time"
)

// The Loki-compatible HTTP API (/loki/api/v1/…), so Grafana can use UniDash as a Loki data
// source and Loki tools can query it. It answers in Loki's JSON shapes on top of the native
// query engine; authentication is an API token (bearer, or the basic-auth password).

func lokiJSON(w http.ResponseWriter, data any) {
	writeJSON(w, map[string]any{"status": "success", "data": data})
}

func lokiError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	writeJSON(w, map[string]any{"status": "error", "errorType": "bad_data", "error": msg})
}

// lokiParams reads Loki's parameters: query, start and end (or time for an instant query),
// limit, direction and step.
func (s *Server) lokiParams(w http.ResponseWriter, r *http.Request, instant bool) (*runQuery, lqExpr, bool) {
	ls := s.hub.logs.Load()
	if ls == nil {
		lokiError(w, http.StatusServiceUnavailable, "the log store isn't open")
		return nil, nil, false
	}
	if name, _ := s.who(r); name == "" {
		if internal, _ := s.bearer(r); !internal {
			lokiError(w, http.StatusUnauthorized, "log in, or send an API token")
			return nil, nil, false
		}
	}
	q := r.URL.Query()
	expr, err := parseLogQL(q.Get("query"))
	if err != nil {
		lokiError(w, http.StatusBadRequest, err.Error())
		return nil, nil, false
	}
	now := time.Now().UnixNano()
	var from, to int64
	ok := true
	if instant {
		to, ok = queryTime(q.Get("time"), now)
		from = to - int64(time.Hour)
		if _, isLog := expr.(*lqLogExpr); !isLog {
			from = to // a metric query is evaluated at that one moment
		}
	} else {
		var ok1, ok2 bool
		to, ok1 = queryTime(q.Get("end"), now)
		from, ok2 = queryTime(q.Get("start"), to-int64(time.Hour))
		ok = ok1 && ok2 && from < to
	}
	if !ok {
		lokiError(w, http.StatusBadRequest, "bad start, end or time")
		return nil, nil, false
	}
	rq := &runQuery{ls: ls, see: s.visibleStreams(r), history: s.historyLines(r), who: s.seeKey(r), from: from, to: to, limit: 100, forward: q.Get("direction") == "forward"}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		rq.limit = n
	}
	rq.step = max((to-from)/250, int64(time.Second))
	if v := q.Get("step"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			rq.step = int64(f * 1e9)
		} else if d, err := parseLokiDuration(v); err == nil && d > 0 {
			rq.step = int64(d)
		}
	}
	if !instant && (to-from)/rq.step > 11_000 {
		lokiError(w, http.StatusBadRequest, "too many steps: make step bigger")
		return nil, nil, false
	}
	return rq, expr, true
}

// lokiResult turns a native result into Loki's: streams, matrix (or vector for instant
// queries) or scalar.
func lokiResult(res *queryResult, instant bool) map[string]any {
	stats := map[string]any{"summary": map[string]any{"totalLinesProcessed": res.Stats.Lines, "totalBytesProcessed": res.Stats.Bytes,
		"execTime": float64(res.Stats.Millis) / 1000}}
	switch res.Kind {
	case "lines":
		type stream struct {
			Stream map[string]string `json:"stream"`
			Values [][2]string       `json:"values"`
		}
		var out []*stream
		index := map[string]*stream{}
		for _, l := range res.Lines {
			key := labelKey(l.Labels)
			st := index[key]
			if st == nil {
				st = &stream{Stream: l.Labels}
				index[key] = st
				out = append(out, st)
			}
			st.Values = append(st.Values, [2]string{strconv.FormatInt(l.TS, 10), l.Line})
		}
		if out == nil {
			out = []*stream{}
		}
		return map[string]any{"resultType": "streams", "result": out, "stats": stats}
	case "scalar":
		return map[string]any{"resultType": "scalar", "result": []any{float64(time.Now().UnixNano()) / 1e9, strconv.FormatFloat(*res.Scalar, 'f', -1, 64)}, "stats": stats}
	}
	if instant {
		type sample struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
		}
		out := []sample{}
		for _, s := range res.Series {
			if n := len(s.Points); n > 0 {
				p := s.Points[n-1]
				out = append(out, sample{s.Labels, []any{float64(p.T) / 1e9, strconv.FormatFloat(p.V, 'f', -1, 64)}})
			}
		}
		return map[string]any{"resultType": "vector", "result": out, "stats": stats}
	}
	type series struct {
		Metric map[string]string `json:"metric"`
		Values [][]any           `json:"values"`
	}
	out := []series{}
	for _, s := range res.Series {
		vals := make([][]any, len(s.Points))
		for i, p := range s.Points {
			vals[i] = []any{float64(p.T) / 1e9, strconv.FormatFloat(p.V, 'f', -1, 64)}
		}
		out = append(out, series{s.Labels, vals})
	}
	return map[string]any{"resultType": "matrix", "result": out, "stats": stats}
}

func (s *Server) lokiQueryRange(w http.ResponseWriter, r *http.Request) {
	s.lokiQuery(w, r, false)
}

func (s *Server) lokiInstant(w http.ResponseWriter, r *http.Request) {
	s.lokiQuery(w, r, true)
}

func (s *Server) lokiQuery(w http.ResponseWriter, r *http.Request, instant bool) {
	rq, expr, ok := s.lokiParams(w, r, instant)
	if !ok {
		return
	}
	res, err := rq.run(r.Context(), expr)
	if err != nil {
		lokiError(w, http.StatusBadRequest, err.Error())
		return
	}
	lokiJSON(w, lokiResult(res, instant))
}

// lokiStreams returns the streams the caller may read, picked by the optional query's selector.
func (s *Server) lokiStreams(w http.ResponseWriter, r *http.Request, query string) ([]*logStream, bool) {
	ls := s.hub.logs.Load()
	if ls == nil {
		lokiError(w, http.StatusServiceUnavailable, "the log store isn't open")
		return nil, false
	}
	if name, _ := s.who(r); name == "" {
		if internal, _ := s.bearer(r); !internal {
			lokiError(w, http.StatusUnauthorized, "log in, or send an API token")
			return nil, false
		}
	}
	match := func(map[string]string) bool { return true }
	if query != "" {
		expr, err := parseLogQL(query)
		if err != nil {
			lokiError(w, http.StatusBadRequest, err.Error())
			return nil, false
		}
		switch x := expr.(type) {
		case *lqLogExpr:
			match = selectorMatch(x.Matchers)
		default:
			lokiError(w, http.StatusBadRequest, "give a stream selector")
			return nil, false
		}
	}
	see := s.visibleStreams(r)
	return slices.DeleteFunc(ls.streamsWhere(match), func(st *logStream) bool { return !see(st) }), true
}

func (s *Server) lokiLabels(w http.ResponseWriter, r *http.Request) {
	streams, ok := s.lokiStreams(w, r, r.URL.Query().Get("query"))
	if !ok {
		return
	}
	names := map[string]bool{}
	for _, st := range streams {
		for k := range st.labels {
			names[k] = true
		}
	}
	out := []string{}
	for k := range names {
		out = append(out, k)
	}
	slices.Sort(out)
	lokiJSON(w, out)
}

func (s *Server) lokiLabelValues(w http.ResponseWriter, r *http.Request) {
	streams, ok := s.lokiStreams(w, r, r.URL.Query().Get("query"))
	if !ok {
		return
	}
	name := r.PathValue("name")
	vals := map[string]bool{}
	for _, st := range streams {
		if v, ok := st.labels[name]; ok {
			vals[v] = true
		}
	}
	out := []string{}
	for v := range vals {
		out = append(out, v)
	}
	slices.Sort(out)
	lokiJSON(w, out)
}

// lokiSeries lists the label sets of the streams matching any match[] selector.
func (s *Server) lokiSeries(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	matches := r.Form["match[]"]
	if len(matches) == 0 {
		matches = []string{""}
	}
	seen := map[int64]bool{}
	out := []map[string]string{}
	for _, m := range matches {
		streams, ok := s.lokiStreams(w, r, m)
		if !ok {
			return
		}
		for _, st := range streams {
			if !seen[st.id] {
				seen[st.id] = true
				out = append(out, st.labels)
			}
		}
	}
	lokiJSON(w, out)
}

// lokiIndexStats estimates what a query would read, which Grafana shows before running it.
func (s *Server) lokiIndexStats(w http.ResponseWriter, r *http.Request) {
	streams, ok := s.lokiStreams(w, r, r.URL.Query().Get("query"))
	if !ok {
		return
	}
	ls := s.hub.logs.Load()
	var chunks, entries, bytes int64
	for _, st := range streams {
		var c, e, b int64
		ls.sql.QueryRow("SELECT count(*), coalesce(sum(lines), 0), coalesce(sum(bytes), 0) FROM chunks WHERE stream = ?", st.id).Scan(&c, &e, &b)
		chunks, entries, bytes = chunks+c, entries+e, bytes+b
	}
	writeJSON(w, map[string]any{"streams": len(streams), "chunks": chunks, "entries": entries, "bytes": bytes})
}

// lokiVolumeRange is Grafana's log volume: lines over time by level.
func (s *Server) lokiVolumeRange(w http.ResponseWriter, r *http.Request) {
	rq, expr, ok := s.lokiParams(w, r, false)
	if !ok {
		return
	}
	le, isLog := expr.(*lqLogExpr)
	if !isLog {
		lokiError(w, http.StatusBadRequest, "volume needs a stream selector")
		return
	}
	vol := &lqVectorAgg{Op: "sum", Grouping: &lqGrouping{Labels: []string{"level"}},
		Inner: &lqRangeAgg{Op: "count_over_time", Log: le, Range: time.Duration(rq.step)}}
	res, err := rq.run(r.Context(), vol)
	if err != nil {
		lokiError(w, http.StatusBadRequest, err.Error())
		return
	}
	lokiJSON(w, lokiResult(res, false))
}

func (s *Server) lokiRoutes(mux *http.ServeMux) {
	for _, p := range []string{"/loki/api/v1", "/api/v1"} { // Loki answers on both
		mux.HandleFunc("GET "+p+"/query_range", s.lokiQueryRange)
		mux.HandleFunc("GET "+p+"/query", s.lokiInstant)
		mux.HandleFunc("GET "+p+"/labels", s.lokiLabels)
		mux.HandleFunc("GET "+p+"/label", s.lokiLabels)
		mux.HandleFunc("GET "+p+"/label/{name}/values", s.lokiLabelValues)
		mux.HandleFunc("GET "+p+"/series", s.lokiSeries)
		mux.HandleFunc("POST "+p+"/series", s.lokiSeries)
		mux.HandleFunc("GET "+p+"/index/stats", s.lokiIndexStats)
		mux.HandleFunc("GET "+p+"/index/volume_range", s.lokiVolumeRange)
	}
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ready\n")) })
	mux.HandleFunc("GET /loki/api/v1/status/buildinfo", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"version": "3.0.0", "revision": "unidash-" + version, "branch": "unidash"})
	})
}
