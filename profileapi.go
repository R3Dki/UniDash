package main

// profileapi.go: UniDash's own profile API (/api/profiles/…), for Explore's profiles and the flame graph panel
// (docs/profiles.md). Sessions and API tokens, and organizations, as for /api/query; the flame graph's JSON is
// described at the top of pprof.go.

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// profileRoutes registers the profile API, and Pyroscope's (pyroscopeapi.go). The main port's pushes of whole
// profiles keep their bases in the data folder (receive_pyroscope.go).
func (s *Server) profileRoutes(mux *http.ServeMux) {
	useProfileBases(filepath.Join(s.st.dir, "profile-bases"))
	mux.HandleFunc("GET /api/profiles/types", s.getProfileTypes)
	mux.HandleFunc("GET /api/profiles/labels", s.getProfileLabels)
	mux.HandleFunc("GET /api/profiles/labels/{name}/values", s.getProfileLabels)
	mux.HandleFunc("GET /api/profiles/merge", s.getProfileMerge)
	mux.HandleFunc("GET /api/profiles/series", s.getProfileSeries)
	mux.HandleFunc("GET /api/profiles/diff", s.getProfileMerge)
	s.pyroscopeRoutes(mux)
}

// profileQuery reads a profile query's type (needed unless optional), q (a label selector, like
// {service_name="api"}), from and to; with second, from2, to2 and q2 (default q) too, for a diff. It answers bad
// ones itself.
func (s *Server) profileQuery(w http.ResponseWriter, r *http.Request, optional, second bool) (ls *logStore, streams [2][]*logStream, ranges [2][2]int64, ok bool) {
	if ls = s.queryStore(w, r); ls == nil {
		return nil, streams, ranges, false
	}
	q := r.URL.Query()
	from, to, ok := queryWindow(w, r)
	if !ok || !s.queryRange(w, r, from, to) {
		return nil, streams, ranges, false
	}
	ranges[0] = [2]int64{from, to}
	typ := profileTypeParam(r)
	if typ == "" && !optional {
		http.Error(w, "type is a profile type, as /api/profiles/types lists them", http.StatusBadRequest)
		return nil, streams, ranges, false
	}
	sels := []string{q.Get("q")}
	if second {
		from2, ok1 := queryTime(q.Get("from2"), 0)
		to2, ok2 := queryTime(q.Get("to2"), 0)
		if !ok1 || !ok2 || from2 <= 0 || from2 >= to2 {
			http.Error(w, "a diff needs from2 and to2 too, from2 before to2", http.StatusBadRequest)
			return nil, streams, ranges, false
		}
		if !s.queryRange(w, r, from2, to2) {
			return nil, streams, ranges, false
		}
		ranges[1] = [2]int64{from2, to2}
		sels = append(sels, q.Get("q2"))
		if !q.Has("q2") {
			sels[1] = sels[0]
		}
	}
	see := s.visibleStreams(r)
	for i, sel := range sels {
		match, err := profileMatch(sel)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return nil, streams, ranges, false
		}
		streams[i] = profileStreams(ls, typ, match, see)
	}
	return ls, streams, ranges, true
}

// profileTypeParam is a query's type: the CPU's for profiles of spans without one, as Pyroscope's SDKs label those.
func profileTypeParam(r *http.Request) string {
	q := r.URL.Query()
	if q.Get("type") == "" && q.Get("spans") != "" {
		return cpuType
	}
	return q.Get("type")
}

const cpuType = "process_cpu:cpu:nanoseconds:cpu:nanoseconds"

// spansFilter is the filter for a query's spans=id1,id2 (span ids in hex), nil without any.
func spansFilter(r *http.Request) *profileFilter {
	v := r.URL.Query().Get("spans")
	if v == "" {
		return nil
	}
	f := &profileFilter{spans: map[string]bool{}}
	for _, id := range strings.Split(v, ",") {
		if id = strings.ToLower(strings.TrimSpace(id)); id != "" {
			f.spans[id] = true
		}
	}
	return f
}

// getProfileTypes lists the profile types of the streams the caller may read that have profiles in the range:
// [{"id", "name", "sampleType", "sampleUnit", "periodType", "periodUnit"}].
func (s *Server) getProfileTypes(w http.ResponseWriter, r *http.Request) {
	ls, streams, ranges, ok := s.profileQuery(w, r, true, false)
	if !ok {
		return
	}
	out := []map[string]string{}
	for _, id := range profileTypes(profileStreamsIn(ls, streams[0], ranges[0][0], ranges[0][1])) {
		if p := strings.SplitN(id, ":", 5); len(p) == 5 {
			out = append(out, map[string]string{"id": id, "name": p[0], "sampleType": p[1], "sampleUnit": p[2], "periodType": p[3], "periodUnit": p[4]})
		}
	}
	writeJSON(w, map[string]any{"types": out})
}

// getProfileLabels lists the label names of the profile streams the caller may read (of type, matching q, if
// given) that have profiles in the range, or with {name} that label's values.
func (s *Server) getProfileLabels(w http.ResponseWriter, r *http.Request) {
	ls, streams, ranges, ok := s.profileQuery(w, r, true, false)
	if !ok {
		return
	}
	in := profileStreamsIn(ls, streams[0], ranges[0][0], ranges[0][1])
	if name := r.PathValue("name"); name != "" {
		writeJSON(w, map[string]any{"label": name, "values": profileLabelValues(in, name)})
		return
	}
	writeJSON(w, map[string]any{"labels": profileLabelNames(in)})
}

// getProfileMerge merges the profiles of a type matching q in the range: a flame graph tree (max_nodes, default
// 16384), or with format=pprof a gzipped pprof, as go tool pprof reads. spans=id1,id2 takes only the samples of
// those spans (type defaults to CPU's), while profiles are raw. As /api/profiles/diff, it compares two ranges
// (from2, to2, and q2) as a diff tree.
func (s *Server) getProfileMerge(w http.ResponseWriter, r *http.Request) {
	diff := strings.HasSuffix(r.URL.Path, "/diff")
	ls, streams, ranges, ok := s.profileQuery(w, r, false, diff)
	if !ok {
		return
	}
	q := r.URL.Query()
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	if q.Get("format") == "pprof" && !diff {
		p, err := mergeProfilesIn(ctx, ls, streams[0], ranges[0][0], ranges[0][1], spansFilter(r))
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if p == nil {
			http.Error(w, "no profiles of that type in that range", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="profile.pb.gz"`)
		w.Write(gzipPprof(p.encode()))
		return
	}
	maxNodes := 16384
	if n, err := strconv.Atoi(q.Get("max_nodes")); err == nil && n > 0 {
		maxNodes = min(n, 1<<17)
	}
	fb := newFlameBuilder()
	var counts [2]int
	for i := range 1 + btoi(diff) {
		n, err := flameOf(ctx, ls, streams[i], ranges[i][0], ranges[i][1], spansFilter(r), fb, i)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		counts[i] = n
	}
	typ := profileTypeParam(r)
	out := flameJSON(fb.tree(maxNodes), diff)
	out["type"], out["unit"], out["profiles"] = typ, profileUnit(typ), counts[0]
	if diff {
		out["profiles2"] = counts[1]
	}
	writeJSON(w, out)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// profileUnit is a type id's sample unit: nanoseconds, bytes, count…
func profileUnit(typeID string) string {
	if p := strings.SplitN(typeID, ":", 5); len(p) == 5 {
		return p[2]
	}
	return ""
}

// getProfileSeries is the total of the profiles of a type matching q over time, one point per step (seconds, or a
// duration like 1m; default a 250th of the range, at least 10 s), as /api/query's series: {"kind": "series",
// "series": [{"labels", "points": [{"t", "v"}]}]}. by=a,b gives a series per value of those labels; agg=avg the
// average profile's total instead of the sum.
func (s *Server) getProfileSeries(w http.ResponseWriter, r *http.Request) {
	ls, streams, ranges, ok := s.profileQuery(w, r, false, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	from, to := ranges[0][0], ranges[0][1]
	step := max((to-from)/250, int64(10*time.Second))
	if v := q.Get("step"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			step = int64(f * 1e9)
		} else if d, err := parseLokiDuration(v); err == nil && d > 0 {
			step = int64(d)
		} else {
			http.Error(w, "step is seconds, or a duration like 1m", http.StatusBadRequest)
			return
		}
	}
	if (to-from)/step > 11_000 {
		http.Error(w, "too many steps: make step bigger", http.StatusBadRequest)
		return
	}
	var by []string
	if v := q.Get("by"); v != "" {
		by = slices.DeleteFunc(strings.Split(v, ","), func(s string) bool { return s == "" })
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	series, err := profileSeries(ctx, ls, streams[0], from, to, step, by, q.Get("agg") == "avg", spansFilter(r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	writeJSON(w, map[string]any{"kind": "series", "series": series})
}
