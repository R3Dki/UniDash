package unidash

// pyroscopeapi.go: Pyroscope's query API (querier.v1.QuerierService, over Connect: unary POSTs of protobuf,
// application/proto, or JSON), so Grafana's Pyroscope data source works against UniDash, as the Loki API does for
// logs (docs/profiles.md). Authentication is a session or an API token; X-Scope-OrgID picks the organization.
// Series are profile streams: Pyroscope's labels __profile_type__, __name__, __type__, __unit__, __period_type__ and
// __period_unit__ come from the stream's type id (pyroLabels).

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ---- Connect

// connectProto says whether a Connect call is protobuf (application/proto), else JSON.
func connectProto(r *http.Request) bool {
	return !strings.Contains(r.Header.Get("Content-Type"), "json")
}

// connectReply answers a Connect unary call: pb as application/proto, or js as JSON.
func connectReply(w http.ResponseWriter, r *http.Request, pb []byte, js any) {
	if connectProto(r) {
		w.Header().Set("Content-Type", "application/proto")
		w.Write(pb)
		return
	}
	writeJSON(w, js)
}

// connectFail answers a Connect call with an error: an HTTP status, and Connect's code and message as JSON.
func connectFail(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "message": msg})
}

// pyroReq is any of the querier's requests: each fills its own fields.
type pyroReq struct {
	Start       profI64       `json:"start"` // unix ms
	End         profI64       `json:"end"`
	Matchers    []string      `json:"matchers"`
	Name        string        `json:"name"`
	LabelNames  []string      `json:"labelNames"`
	TypeID      string        `json:"profileTypeID"`
	Selector    string        `json:"labelSelector"`
	Spans       []string      `json:"spanSelector"`
	MaxNodes    profI64       `json:"maxNodes"`
	Format      pyroEnum      `json:"format"` // 2: TREE
	GroupBy     []string      `json:"groupBy"`
	Step        float64       `json:"step"` // seconds
	Aggregation pyroEnum      `json:"aggregation"`
	Limit       profI64       `json:"limit"`
	StackSel    *pyroSelector `json:"stackTraceSelector"`
	Left        *pyroReq      `json:"left"`
	Right       *pyroReq      `json:"right"`
}

// pyroSelector is a StackTraceSelector{call_site=1: Location{name=1}, go_pgo=2: GoPGO{keep_locations=1,
// aggregate_callees=2}}: the stacks starting with a call site, root first, or Go's PGO's trimmed stacks.
type pyroSelector struct {
	CallSite []struct {
		Name string `json:"name"`
	} `json:"callSite"`
	GoPgo *struct {
		KeepLocations    int  `json:"keepLocations"`
		AggregateCallees bool `json:"aggregateCallees"`
	} `json:"goPgo"`
}

// pyroEnum is an enum as protojson writes it: its name, or its number. TimeSeriesAggregationType's AVERAGE is 1,
// ProfileFormat's FLAMEGRAPH 1 and TREE 2.
type pyroEnum int

func (e *pyroEnum) UnmarshalJSON(b []byte) error {
	if n, err := strconv.Atoi(string(b)); err == nil {
		*e = pyroEnum(n)
	} else if strings.Contains(string(b), "TREE") {
		*e = 2
	} else if strings.Contains(string(b), "AVERAGE") || strings.Contains(string(b), "FLAMEGRAPH") {
		*e = 1
	}
	return nil
}

// pyroFields are each request's protobuf fields: request kind and field number → its field.
var pyroFields = map[string][]string{
	"ProfileTypes":           {1: "start", 2: "end"},
	"LabelNames":             {1: "matchers", 2: "start", 3: "end"},
	"LabelValues":            {1: "name", 2: "matchers", 3: "start", 4: "end"},
	"Series":                 {1: "matchers", 2: "labelNames", 3: "start", 4: "end"},
	"SelectMergeStacktraces": {1: "typeID", 2: "selector", 3: "start", 4: "end", 5: "maxNodes", 6: "format"},
	"SelectMergeSpanProfile": {1: "typeID", 2: "selector", 3: "spans", 4: "start", 5: "end", 6: "maxNodes", 7: "format"},
	"SelectMergeProfile":     {1: "typeID", 2: "selector", 3: "start", 4: "end", 5: "maxNodes", 6: "stackSelector"},
	"SelectSeries":           {1: "typeID", 2: "selector", 3: "start", 4: "end", 5: "groupBy", 6: "step", 7: "aggregation", 8: "stackSelector", 9: "limit"},
	"Diff":                   {1: "left", 2: "right"},
	"GetProfileStats":        {},
}

// decodePyroReq decodes a method's request from protobuf.
func decodePyroReq(method string, b []byte) (q pyroReq, err error) {
	fields := pyroFields[method]
	err = rcvPB(b, func(num int, v uint64, b []byte) error {
		if num >= len(fields) {
			return nil
		}
		var err error
		switch fields[num] {
		case "start":
			q.Start = profI64(v)
		case "end":
			q.End = profI64(v)
		case "matchers":
			q.Matchers = append(q.Matchers, string(b))
		case "name":
			q.Name = string(b)
		case "labelNames":
			q.LabelNames = append(q.LabelNames, string(b))
		case "typeID":
			q.TypeID = string(b)
		case "selector":
			q.Selector = string(b)
		case "spans":
			q.Spans = append(q.Spans, string(b))
		case "maxNodes":
			q.MaxNodes = profI64(v)
		case "format":
			q.Format = pyroEnum(v)
		case "groupBy":
			q.GroupBy = append(q.GroupBy, string(b))
		case "step":
			q.Step = math.Float64frombits(v)
		case "aggregation":
			q.Aggregation = pyroEnum(v)
		case "limit":
			q.Limit = profI64(v)
		case "stackSelector":
			q.StackSel = &pyroSelector{}
			err = rcvPB(b, func(num int, _ uint64, b []byte) error {
				switch num {
				case 1:
					var name string
					err := rcvPB(b, func(n int, _ uint64, f []byte) error {
						if n == 1 {
							name = string(f)
						}
						return nil
					})
					q.StackSel.CallSite = append(q.StackSel.CallSite, struct {
						Name string `json:"name"`
					}{name})
					return err
				case 2:
					q.StackSel.GoPgo = &struct {
						KeepLocations    int  `json:"keepLocations"`
						AggregateCallees bool `json:"aggregateCallees"`
					}{}
					return rcvPB(b, func(n int, v uint64, _ []byte) error {
						if n == 1 {
							q.StackSel.GoPgo.KeepLocations = int(v)
						} else if n == 2 {
							q.StackSel.GoPgo.AggregateCallees = v != 0
						}
						return nil
					})
				}
				return nil
			})
		case "left", "right":
			side, e := decodePyroReq("SelectMergeStacktraces", b)
			if fields[num] == "left" {
				q.Left = &side
			} else {
				q.Right = &side
			}
			err = e
		}
		return err
	})
	return q, err
}

// filter is the samples the request picks: of its spans, and as its stack trace selector says (Go's PGO wins over
// a call site, as in Pyroscope).
func (q *pyroReq) filter() *profileFilter {
	f := &profileFilter{}
	for _, id := range q.Spans {
		if f.spans == nil {
			f.spans = map[string]bool{}
		}
		f.spans[strings.ToLower(id)] = true
	}
	if sel := q.StackSel; sel != nil && sel.GoPgo != nil {
		f.keepLocs, f.aggregate = max(sel.GoPgo.KeepLocations, 0), sel.GoPgo.AggregateCallees
	} else if sel != nil {
		for _, l := range sel.CallSite {
			f.callSite = append(f.callSite, l.Name)
		}
	}
	return f
}

// window is the request's range in unix ns: the last hour without one.
func (q *pyroReq) window() (from, to int64) {
	to = int64(q.End) * 1e6
	if to <= 0 {
		to = time.Now().UnixNano()
	}
	from = int64(q.Start) * 1e6
	if from <= 0 || from >= to {
		from = to - int64(time.Hour)
	}
	return from, to
}

func (q *pyroReq) maxNodes() int {
	if q.MaxNodes <= 0 {
		return 16384 // Grafana's default
	}
	return int(min(q.MaxNodes, 1<<17))
}

// pyroLabels are a stream's labels as Pyroscope shows a series': its own, but __kind and UniDash's __type__ (the
// whole type id), with Pyroscope's __profile_type__, __name__, __type__, __unit__, __period_type__ and
// __period_unit__.
func pyroLabels(l map[string]string) map[string]string {
	out := maps.Clone(l)
	delete(out, "__kind")
	id := l["__type__"]
	if p := strings.SplitN(id, ":", 5); len(p) == 5 {
		out["__profile_type__"], out["__name__"], out["__type__"], out["__unit__"], out["__period_type__"], out["__period_unit__"] = id, p[0], p[1], p[2], p[3], p[4]
	}
	return out
}

// pyroscopeRoutes registers the querier's methods.
func (s *Server) pyroscopeRoutes(mux *http.ServeMux) {
	for m := range pyroFields {
		mux.HandleFunc("POST /querier.v1.QuerierService/"+m, s.pyroscopeCall(m))
	}
}

// pyroscopeCall answers one querier method.
func (s *Server) pyroscopeCall(method string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ls := s.hub.logs.Load()
		if ls == nil {
			connectFail(w, http.StatusServiceUnavailable, "unavailable", "the log store isn't open")
			return
		}
		if name, _ := s.who(r); name == "" {
			if internal, _ := s.bearer(r); !internal {
				connectFail(w, http.StatusUnauthorized, "unauthenticated", "log in, or send an API token")
				return
			}
		}
		body, _, err := rcvBody(nil, r)
		var q pyroReq
		if err == nil {
			if connectProto(r) {
				q, err = decodePyroReq(method, body)
			} else if len(body) > 0 {
				err = json.Unmarshal(body, &q)
			}
		}
		if err != nil {
			connectFail(w, http.StatusBadRequest, "invalid_argument", "bad request: "+err.Error())
			return
		}
		see := s.visibleStreams(r)
		ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
		defer cancel()
		// streams are the profile streams the caller may see of a type ("": any) matching any of the selectors (none: all).
		streams := func(typeID string, selectors ...string) ([]*logStream, bool) {
			var matches []func(map[string]string) bool
			for _, sel := range selectors {
				m, err := profileMatch(sel)
				if err != nil {
					connectFail(w, http.StatusBadRequest, "invalid_argument", err.Error())
					return nil, false
				}
				if m == nil {
					matches = nil
					break
				}
				matches = append(matches, m)
			}
			return profileStreams(ls, typeID, func(l map[string]string) bool {
				if len(matches) == 0 {
					return true
				}
				pl := pyroLabels(l)
				return slices.ContainsFunc(matches, func(m func(map[string]string) bool) bool { return m(pl) })
			}, see), true
		}
		// listed are the streams of the list methods (types, labels, series): those with profiles in the range.
		listed := func(selectors ...string) ([]*logStream, bool) {
			list, ok := streams("", selectors...)
			from, to := q.window()
			return profileStreamsIn(ls, list, from, to), ok
		}
		fail := func(err error) { connectFail(w, http.StatusUnprocessableEntity, "internal", err.Error()) }
		var pb profPB
		var js any
		switch method {
		case "ProfileTypes":
			list, ok := listed()
			if !ok {
				return
			}
			types := []map[string]string{}
			for _, id := range profileTypes(list) {
				p := strings.SplitN(id, ":", 5)
				if len(p) != 5 {
					continue
				}
				pb.msg(1, func(m *profPB) {
					m.str(1, id)
					m.str(2, p[0])
					m.str(4, p[1])
					m.str(5, p[2])
					m.str(6, p[3])
					m.str(7, p[4])
				})
				types = append(types, map[string]string{"ID": id, "name": p[0], "sampleType": p[1], "sampleUnit": p[2], "periodType": p[3], "periodUnit": p[4]})
			}
			js = map[string]any{"profileTypes": types}
		case "LabelNames", "LabelValues":
			list, ok := listed(q.Matchers...)
			if !ok {
				return
			}
			seen := map[string]bool{}
			for _, st := range list {
				for k, v := range pyroLabels(st.labels) {
					if method == "LabelNames" {
						seen[k] = true
					} else if k == q.Name {
						seen[v] = true
					}
				}
			}
			names := append([]string{}, slices.Sorted(maps.Keys(seen))...)
			for _, n := range names {
				pb.str(1, n)
			}
			js = map[string]any{"names": names}
		case "Series":
			list, ok := listed(q.Matchers...)
			if !ok {
				return
			}
			seen := map[string]bool{}
			sets := []map[string]any{}
			for _, st := range list {
				l := pyroLabels(st.labels)
				if len(q.LabelNames) > 0 {
					maps.DeleteFunc(l, func(k, _ string) bool { return !slices.Contains(q.LabelNames, k) })
				}
				if key := labelKey(l); !seen[key] {
					seen[key] = true
					pb.msg(2, func(m *profPB) { pyroPairs(m, l) })
					sets = append(sets, map[string]any{"labels": pyroPairsJSON(l)})
				}
			}
			js = map[string]any{"labelsSet": sets}
		case "GetProfileStats":
			list, _ := streams("")
			oldest, newest, ok := profileTimes(ctx, ls, list)
			pb.bool(1, ok)
			pb.int(2, oldest/1e6)
			pb.int(3, newest/1e6)
			js = map[string]any{"dataIngested": ok, "oldestProfileTime": oldest / 1e6, "newestProfileTime": newest / 1e6}
		case "SelectMergeStacktraces", "SelectMergeSpanProfile", "Diff":
			sides := []*pyroReq{&q}
			if method == "Diff" {
				if q.Left == nil || q.Right == nil {
					connectFail(w, http.StatusBadRequest, "invalid_argument", "a diff needs left and right")
					return
				}
				sides = []*pyroReq{q.Left, q.Right}
			}
			fb := newFlameBuilder()
			for i, sq := range sides {
				list, ok := streams(sq.TypeID, sq.Selector)
				if !ok {
					return
				}
				from, to := sq.window()
				if !s.queryRange(w, r, from, to) {
					return
				}
				if _, err := flameOf(ctx, ls, list, from, to, sq.filter(), fb, i); err != nil {
					fail(err)
					return
				}
			}
			diff := method == "Diff"
			root := fb.tree(sides[0].maxNodes())
			if q.Format == 2 && !diff { // Pyroscope's tree format
				tree := flameTreeBytes(root)
				pb.bytes(2, tree)
				js = map[string]any{"tree": tree}
				break
			}
			names, levels, maxSelf := flamebearer(root, diff)
			total := root.total[0] + root.total[1]
			pb.msg(1, func(m *profPB) {
				for _, n := range names {
					m.str(1, n)
				}
				for _, l := range levels {
					m.msg(2, func(lv *profPB) { lv.packedInts(1, l) })
				}
				m.int(3, total)
				m.int(4, maxSelf)
				if diff {
					m.int(5, root.total[0])
					m.int(6, root.total[1])
				}
			})
			lv := make([]map[string]any, len(levels))
			for i, l := range levels {
				lv[i] = map[string]any{"values": l}
			}
			fg := map[string]any{"names": names, "levels": lv, "total": total, "maxSelf": maxSelf}
			if diff {
				fg["leftTicks"], fg["rightTicks"] = root.total[0], root.total[1]
			}
			js = map[string]any{"flamegraph": fg}
		case "SelectMergeProfile":
			list, ok := streams(q.TypeID, q.Selector)
			if !ok {
				return
			}
			from, to := q.window()
			if !s.queryRange(w, r, from, to) {
				return
			}
			p, err := mergeProfilesIn(ctx, ls, list, from, to, q.filter())
			if err != nil {
				fail(err)
				return
			}
			if p == nil {
				p = &pprofProfile{strs: []string{""}}
			}
			pb, js = p.encode(), pprofJSON(p)
		case "SelectSeries":
			list, ok := streams(q.TypeID, q.Selector)
			if !ok {
				return
			}
			from, to := q.window()
			if !s.queryRange(w, r, from, to) {
				return
			}
			step := int64(q.Step * 1e9)
			if step <= 0 {
				step = max((to-from)/250, int64(10*time.Second))
			}
			if (to-from)/step > 11_000 {
				connectFail(w, http.StatusBadRequest, "invalid_argument", "too many steps: make step bigger")
				return
			}
			series, err := profileSeries(ctx, ls, list, from, to, step, q.GroupBy, q.Aggregation == 1, q.filter())
			if err != nil {
				fail(err)
				return
			}
			if q.Limit > 0 && len(series) > int(q.Limit) { // the biggest ones
				sum := func(ms metricSeries) (t float64) {
					for _, p := range ms.Points {
						t += p.V
					}
					return t
				}
				slices.SortStableFunc(series, func(a, b metricSeries) int { return cmp.Compare(sum(b), sum(a)) })
				series = series[:q.Limit]
			}
			out := []map[string]any{}
			for _, ms := range series {
				pb.msg(1, func(m *profPB) {
					pyroPairs(m, ms.Labels)
					for _, p := range ms.Points {
						m.msg(2, func(pt *profPB) { pt.double(1, p.V); pt.int(2, p.T/1e6) })
					}
				})
				points := make([]map[string]any, len(ms.Points))
				for i, p := range ms.Points {
					points[i] = map[string]any{"value": p.V, "timestamp": p.T / 1e6}
				}
				out = append(out, map[string]any{"labels": pyroPairsJSON(ms.Labels), "points": points})
			}
			js = map[string]any{"series": out}
		}
		connectReply(w, r, pb, js)
	}
}

// pyroPairs writes labels as LabelPair{name=1, value=2}s in field 1, sorted.
func pyroPairs(m *profPB, labels map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		m.msg(1, func(p *profPB) { p.str(1, k); p.str(2, labels[k]) })
	}
}

func pyroPairsJSON(labels map[string]string) []map[string]string {
	out := []map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		out = append(out, map[string]string{"name": k, "value": labels[k]})
	}
	return out
}

// pprofJSON is a profile as protojson writes google.v1.Profile, for SelectMergeProfile's JSON answer.
func pprofJSON(p *pprofProfile) map[string]any {
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	u := func(v uint64) string { return strconv.FormatUint(v, 10) }
	vt := func(t pprofType) map[string]any { return map[string]any{"type": n(t.typ), "unit": n(t.unit)} }
	ints := func(vs []int64) []string {
		out := make([]string, len(vs))
		for i, v := range vs {
			out[i] = n(v)
		}
		return out
	}
	var types, samples, mappings, locations, functions []any
	for _, t := range p.sampleType {
		types = append(types, vt(t))
	}
	for _, s := range p.samples {
		locs := make([]string, len(s.locs))
		for i, l := range s.locs {
			locs[i] = u(l)
		}
		var labels []any
		for _, l := range s.labels {
			labels = append(labels, map[string]any{"key": n(l.key), "str": n(l.str), "num": n(l.num), "numUnit": n(l.numUnit)})
		}
		samples = append(samples, map[string]any{"locationId": locs, "value": ints(s.values), "label": labels})
	}
	for _, m := range p.mappings {
		mappings = append(mappings, map[string]any{"id": u(m.id), "memoryStart": u(m.start), "memoryLimit": u(m.limit), "fileOffset": u(m.offset),
			"filename": n(m.file), "buildId": n(m.buildID), "hasFunctions": m.flags[0], "hasFilenames": m.flags[1], "hasLineNumbers": m.flags[2], "hasInlineFrames": m.flags[3]})
	}
	for _, l := range p.locations {
		var lines []any
		for _, ln := range l.lines {
			lines = append(lines, map[string]any{"functionId": u(ln.function), "line": n(ln.line), "column": n(ln.column)})
		}
		locations = append(locations, map[string]any{"id": u(l.id), "mappingId": u(l.mapping), "address": u(l.address), "line": lines, "isFolded": l.folded})
	}
	for _, f := range p.functions {
		functions = append(functions, map[string]any{"id": u(f.id), "name": n(f.name), "systemName": n(f.systemName), "filename": n(f.filename), "startLine": n(f.startLine)})
	}
	return map[string]any{"sampleType": types, "sample": samples, "mapping": mappings, "location": locations, "function": functions,
		"stringTable": p.strs, "dropFrames": n(p.dropFrames), "keepFrames": n(p.keepFrames), "timeNanos": n(p.timeNanos),
		"durationNanos": n(p.durationNanos), "periodType": vt(p.periodType), "period": n(p.period), "comment": ints(p.comments),
		"defaultSampleType": n(p.defaultSampleType)}
}
