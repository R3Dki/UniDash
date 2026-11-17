package unidash

// Query panels in reports: panel.js's frame (the answer after its transformations) and visualizations, in Go,
// turning a recorded answer into the elements report_draw.go draws.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	mdLink     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdEmph     = regexp.MustCompile(`\*([^*\s][^*]*)\*|\b_([^_]+)_\b`)
	mdNumbered = regexp.MustCompile(`^(\d+)[.)]\s+(.*)$`)
	mdBlock    = regexp.MustCompile("^(#|```|> |[-*+] |\\d+[.)] |\\||---|\\*\\*\\*)")
	nameTpl    = regexp.MustCompile(`\{\{\s*([\w.]+)\s*\}\}`)
)

// panelAnswer is what /api/query (or a data source, or the trace and profile APIs) answered.
type panelAnswer struct {
	Kind   string `json:"kind"`
	Series []struct {
		Labels map[string]string `json:"labels"`
		Points []struct {
			T float64 `json:"t"`
			V any     `json:"v"`
		} `json:"points"`
	} `json:"series"`
	Lines []struct {
		TS     float64           `json:"ts"`
		Line   string            `json:"line"`
		Labels map[string]string `json:"labels"`
	} `json:"lines"`
	Value   *float64        `json:"value"`
	Columns []any           `json:"columns"`
	Rows    [][]any         `json:"rows"`
	Traces  []traceFound    `json:"traces"`
	Graph   *serviceGraph   `json:"graph"`
	Tree    *flameGraph     `json:"tree"`
	Error   string          `json:"error"`
	Raw     json.RawMessage `json:"-"`
}

type traceFound struct {
	TraceID     string         `json:"traceId"`
	RootService string         `json:"rootService"`
	RootName    string         `json:"rootName"`
	Start       float64        `json:"start"`
	Duration    float64        `json:"duration"`
	Spans       int            `json:"spans"`
	Services    map[string]any `json:"services"`
}

var reduceNames = map[string]string{"last": "Last", "mean": "Mean", "max": "Max", "min": "Min", "sum": "Total", "count": "Count"}

func reduceVals(pts [][2]float64, how string) (float64, bool) {
	var v []float64
	for _, p := range pts {
		if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
			v = append(v, p[1])
		}
	}
	if len(v) == 0 {
		return 0, false
	}
	return calcOf(how, v), true
}

func calcOf(how string, v []float64) float64 {
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	switch how {
	case "mean":
		return sum / float64(len(v))
	case "sum":
		return sum
	case "count":
		return float64(len(v))
	case "max":
		return slices.Max(v)
	case "min":
		return slices.Min(v)
	}
	return v[len(v)-1]
}

func labelText(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+"="+l[k])
	}
	return strings.Join(parts, ", ")
}

// seriesName is a series' name: the template with its labels, else its one label's value, else its labels.
func seriesName(labels map[string]string, tpl string) string {
	if tpl != "" {
		return nameTpl.ReplaceAllStringFunc(tpl, func(m string) string { return labels[nameTpl.FindStringSubmatch(m)[1]] })
	}
	if len(labels) == 1 {
		for _, v := range labels {
			return v
		}
	}
	return cmp.Or(labelText(labels), "Value")
}

func anyRegex(s string) *regexp.Regexp {
	if re, err := regexp.Compile(s); err == nil {
		return re
	}
	return regexp.MustCompile(regexp.QuoteMeta(s))
}

var labelMatch = regexp.MustCompile(`([\w.]+)\s*(!?=)\s*"?([^",]*)"?`)

// overrideMatches says whether an override's match picks a series: its name, a /regex/ or labels like level=error.
func overrideMatches(m string, s series) bool {
	m = strings.TrimSpace(m)
	if m == s.name {
		return true
	}
	if len(m) > 2 && strings.HasPrefix(m, "/") && strings.HasSuffix(m, "/") {
		return anyRegex(m[1 : len(m)-1]).MatchString(s.name)
	}
	pairs := labelMatch.FindAllStringSubmatch(strings.TrimSuffix(strings.TrimPrefix(m, "{"), "}"), -1)
	for _, p := range pairs {
		if (s.labels[p[1]] == strings.TrimSpace(p[3])) != (p[2] == "=") {
			return false
		}
	}
	return len(pairs) > 0
}

func overrideFor(o map[string]any, s series) map[string]any {
	out := map[string]any{}
	list, _ := o["overrides"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		if m != nil && overrideMatches(optS(m, "match"), s) {
			for k, v := range m {
				out[k] = v
			}
		}
	}
	return out
}

// ---- thresholds and mappings

type threshold struct {
	value float64
	tone  string
}

func thresholdsOf(o map[string]any) []threshold {
	list, _ := o["thresholds"].([]any)
	var out []threshold
	for _, x := range list {
		m, _ := x.(map[string]any)
		if m == nil || optS(m, "tone") == "" {
			continue
		}
		out = append(out, threshold{optOr(m, "value", math.Inf(-1)), optS(m, "tone")})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].value < out[j].value })
	return out
}

func toneAt(o map[string]any, v float64) string {
	t := ""
	for _, th := range thresholdsOf(o) {
		if v >= th.value {
			t = th.tone
		}
	}
	return t
}

// shown is how one value reads: a mapping's text and tone, else the number with its unit and its threshold's tone.
func shown(o map[string]any, v any, unit string) (text, tone string, mapped bool) {
	n, isNum := toNum(v)
	list, _ := o["mappings"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		if m == nil {
			continue
		}
		var hit bool
		if mv, has := m["value"]; has && mv != nil && mv != "" {
			hit = v != nil && fmt.Sprint(mv) == fmtRaw(v)
		} else {
			from, hf := optF(m, "from")
			to, ht := optF(m, "to")
			hit = isNum && (hf || ht) && (!hf || n >= from) && (!ht || n <= to)
		}
		if hit {
			t := optS(m, "tone")
			if t == "" && isNum {
				t = toneAt(o, n)
			}
			return optS(m, "text"), t, true
		}
	}
	if isNum {
		return fmtNum(n, optDigits(o), unit), toneAt(o, n), false
	}
	return fmtVal(v, optDigits(o), unit), "", false
}

// fmtRaw writes a value as JavaScript's String() would, for comparing it with a mapping's value: numbers from 1e21 up
// and below 1e-6 as 1e+21 and 1.5e-7, objects and lists as JSON with their keys in order (as the browser's
// layout-data.js writes them).
func fmtRaw(v any) string {
	switch x := v.(type) {
	case float64:
		if a := math.Abs(x); a != 0 && (a >= 1e21 || a < 1e-6) {
			m, e, _ := strings.Cut(strconv.FormatFloat(x, 'e', -1, 64), "e") // 1.5e-07
			return m + "e" + e[:1] + strings.TrimLeft(e[1:], "0")
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case map[string]any, []any:
		return jsonText(x)
	}
	return fmt.Sprint(v)
}

// ---- transformations

func transform(S []series, o map[string]any) ([]series, bool, error) {
	joined := false
	steps, _ := o["transform"].([]any)
	for _, x := range steps {
		t, _ := x.(map[string]any)
		switch optS(t, "type") {
		case "join":
			joined = true
		case "reduce":
			for i, s := range S {
				if v, ok := reduceVals(s.pts, optS(t, "reduce")); ok {
					S[i].pts = [][2]float64{{s.pts[len(s.pts)-1][0], v}}
				} else {
					S[i].pts = nil
				}
			}
		case "rename":
			if from := optS(t, "from"); from != "" {
				re, to := anyRegex(from), optS(t, "to")
				for i := range S {
					S[i].name = re.ReplaceAllString(S[i].name, to)
				}
			}
		case "filter":
			if m := optS(t, "match"); m != "" {
				re, ex := anyRegex(m), optB(t, "exclude")
				S = slices.DeleteFunc(S, func(s series) bool { return re.MatchString(s.name) == ex })
			}
		case "calc":
			s, err := calcSeries(S, t)
			if err != nil {
				return nil, false, err
			}
			S = append(S, s)
		case "group":
			if l := optS(t, "label"); l != "" {
				S = groupSeries(S, l, cmp.Or(optS(t, "reduce"), "sum"))
			}
		case "sort":
			key := func(s series) float64 {
				v, ok := reduceVals(s.pts, optS(o, "reduce"))
				return map[bool]float64{true: v, false: math.Inf(-1)}[ok]
			}
			sort.SliceStable(S, func(i, j int) bool {
				less := strings.ToLower(S[i].name) < strings.ToLower(S[j].name)
				if optS(t, "by") == "value" {
					less = key(S[i]) < key(S[j])
				}
				if optB(t, "desc") {
					return !less
				}
				return less
			})
		case "limit":
			S = S[:min(len(S), int(max(0, optOr(t, "n", 10))))]
		}
	}
	return S, joined, nil
}

func groupSeries(S []series, label, how string) []series {
	var keys []string
	at := map[string]map[float64][]float64{}
	for _, s := range S {
		k := s.labels[label]
		if at[k] == nil {
			at[k] = map[float64][]float64{}
			keys = append(keys, k)
		}
		for _, p := range s.pts {
			at[k][p[0]] = append(at[k][p[0]], p[1])
		}
	}
	var out []series
	for _, k := range keys {
		s := series{name: cmp.Or(k, "(none)"), labels: map[string]string{label: k}}
		for _, t := range slices.Sorted(maps.Keys(at[k])) {
			s.pts = append(s.pts, [2]float64{t, calcOf(how, at[k][t])})
		}
		out = append(out, s)
	}
	return out
}

// calcSeries works out a calculated field, like 'a / b * 100', point by point over the times of the series it names.
func calcSeries(S []series, t map[string]any) (series, error) {
	src := optS(t, "expr")
	fn, names, err := parseCalc(src)
	if err != nil {
		return series{}, err
	}
	by := map[string]map[float64]float64{}
	for _, s := range S {
		m := map[float64]float64{}
		for _, p := range s.pts {
			m[p[0]] = p[1]
		}
		by[s.name] = m
	}
	for _, n := range names {
		if by[n] == nil {
			return series{}, fmt.Errorf("Calculate field: no series is called %q", n)
		}
	}
	times := map[float64]bool{}
	for n, m := range by {
		if len(names) == 0 || slices.Contains(names, n) {
			for t := range m {
				times[t] = true
			}
		}
	}
	out := series{name: cmp.Or(optS(t, "name"), src), labels: map[string]string{}}
	for _, ts := range slices.Sorted(maps.Keys(times)) {
		v := fn(func(n string) float64 {
			if x, ok := by[n][ts]; ok {
				return x
			}
			return math.NaN()
		})
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			out.pts = append(out.pts, [2]float64{ts, v})
		}
	}
	return out, nil
}

var calcTok = regexp.MustCompile(`^\s*(?:(\d*\.?\d+(?:[eE][+-]?\d+)?)|"((?:[^"\\]|\\.)*)"|` + "`([^`]*)`" + `|([A-Za-z_][\w.]*)|([-+*/()]))\s*`)

// parseCalc reads an expression of numbers, series names (quoted when they have spaces), + - * / and parentheses,
// as panel.js's parseExpr does.
func parseCalc(src string) (func(func(string) float64) float64, []string, error) {
	type tok struct {
		n    float64
		name string
		op   string
		num  bool
	}
	var toks []tok
	for rest := src; strings.TrimSpace(rest) != ""; {
		m := calcTok.FindStringSubmatch(rest)
		if m == nil {
			return nil, nil, fmt.Errorf("Calculate field: can't read %q", strings.TrimSpace(rest))
		}
		rest = rest[len(m[0]):]
		switch {
		case m[1] != "":
			f, _ := strconv.ParseFloat(m[1], 64)
			toks = append(toks, tok{n: f, num: true})
		case m[2] != "" || strings.Contains(m[0], `""`):
			toks = append(toks, tok{name: strings.ReplaceAll(m[2], `\"`, `"`)})
		case m[3] != "":
			toks = append(toks, tok{name: m[3]})
		case m[4] != "":
			toks = append(toks, tok{name: m[4]})
		default:
			toks = append(toks, tok{op: m[5]})
		}
	}
	i := 0
	fail := func(what string) error { return fmt.Errorf("Calculate field: %s in %q", what, src) }
	type fn = func(func(string) float64) float64
	var sum func() (fn, error)
	var atom func() (fn, error)
	atom = func() (fn, error) {
		if i >= len(toks) {
			return nil, fail("it ends too soon")
		}
		t := toks[i]
		i++
		switch {
		case t.op == "-":
			a, err := atom()
			if err != nil {
				return nil, err
			}
			return func(g func(string) float64) float64 { return -a(g) }, nil
		case t.op == "+":
			return atom()
		case t.op == "(":
			e, err := sum()
			if err != nil {
				return nil, err
			}
			if i >= len(toks) || toks[i].op != ")" {
				return nil, fail("a ( has no )")
			}
			i++
			return e, nil
		case t.num:
			return func(func(string) float64) float64 { return t.n }, nil
		case t.op == "":
			return func(g func(string) float64) float64 { return g(t.name) }, nil
		}
		return nil, fail("an unexpected " + t.op)
	}
	chain := func(next func() (fn, error), ops string) func() (fn, error) {
		return func() (fn, error) {
			a, err := next()
			if err != nil {
				return nil, err
			}
			for i < len(toks) && toks[i].op != "" && strings.Contains(ops, toks[i].op) {
				op := toks[i].op
				i++
				l := a
				r, err := next()
				if err != nil {
					return nil, err
				}
				switch op {
				case "+":
					a = func(g func(string) float64) float64 { return l(g) + r(g) }
				case "-":
					a = func(g func(string) float64) float64 { return l(g) - r(g) }
				case "*":
					a = func(g func(string) float64) float64 { return l(g) * r(g) }
				default:
					a = func(g func(string) float64) float64 { return l(g) / r(g) }
				}
			}
			return a, nil
		}
	}
	sum = chain(chain(atom, "*/"), "+-")
	f, err := sum()
	if err != nil {
		return nil, nil, err
	}
	if i < len(toks) {
		return nil, nil, fail("an unexpected " + cmp.Or(toks[i].op, toks[i].name))
	}
	var names []string
	for _, t := range toks {
		if t.op == "" && !t.num {
			names = append(names, t.name)
		}
	}
	return f, names, nil
}

// ---- the panel

// panelElem is what a query panel shows for its answer: its options o, the answer (or why there's none), and the
// report's range (ms) for answers without times.
func panelElem(o map[string]any, ans *panelAnswer, vars map[string][]string, to int64) *elem {
	viz := cmp.Or(optS(o, "viz"), "timeseries")
	if viz == "text" {
		text := fillVars(optS(o, "text"), vars)
		if strings.TrimSpace(text) == "" {
			return &elem{kind: "empty", o: map[string]any{"text": "No text yet"}}
		}
		return &elem{kind: "markdown", o: map[string]any{"text": text}}
	}
	if ans == nil {
		return &elem{kind: "empty", o: map[string]any{"text": "No query yet"}}
	}
	if ans.Error != "" {
		return &elem{kind: "empty", o: map[string]any{"text": "This panel failed: " + clip(ans.Error, 200)}}
	}
	switch ans.Kind {
	case "lines":
		if len(ans.Lines) == 0 {
			return &elem{kind: "empty", o: map[string]any{"text": "No log lines in this time range"}}
		}
		if viz == "table" {
			e := &elem{kind: "table", o: map[string]any{}, cols: []column{{key: "t", label: "Time", digits: -1, typ: "time"}, {key: "line", label: "Line", digits: -1}}}
			for _, l := range ans.Lines {
				e.rows = append(e.rows, map[string]any{"t": l.TS / 1e6, "line": l.Line})
			}
			return e
		}
		e := &elem{kind: "logs", o: map[string]any{}}
		for i := len(ans.Lines) - 1; i >= 0; i-- { // newest first from the query; oldest at the top here
			l := ans.Lines[i]
			lvl := strings.ToLower(l.Labels["level"])
			e.lines = append(e.lines, repLine{t: int64(l.TS / 1e6), hasT: true, level: lvl, hasLvl: lvl != "", src: l.Labels["feed"], text: l.Line})
		}
		return e
	case "table":
		e := &elem{kind: "table", o: map[string]any{}}
		for i, c := range ans.Columns {
			e.cols = append(e.cols, column{key: "c" + strconv.Itoa(i), label: fmt.Sprint(c), digits: -1})
		}
		for _, r := range ans.Rows {
			row := map[string]any{}
			for i, v := range r {
				row["c"+strconv.Itoa(i)] = v
			}
			e.rows = append(e.rows, row)
		}
		return e
	case "traces":
		e := &elem{kind: "table", o: map[string]any{"empty": "No traces match in this time range"}, cols: []column{{key: "root", label: "Trace", digits: -1},
			{key: "svc", label: "Services", digits: -1}, {key: "start", label: "Start", digits: -1, typ: "time"}, {key: "dur", label: "Duration", digits: -1, right: true}, {key: "spans", label: "Spans", digits: 0, right: true}}}
		for _, t := range ans.Traces {
			svcs := slices.Sorted(maps.Keys(t.Services))
			e.rows = append(e.rows, map[string]any{"root": t.RootService + ": " + cmp.Or(t.RootName, "(no root span)"), "svc": strings.Join(svcs, ", "),
				"start": t.Start / 1e6, "dur": durationText(t.Duration), "spans": float64(t.Spans)})
		}
		return e
	case "graph":
		e := &elem{kind: "table", o: map[string]any{"empty": "No calls between services in this time range"}, cols: []column{{key: "from", label: "From", digits: -1},
			{key: "to", label: "To", digits: -1}, {key: "rate", label: "Calls/s", digits: 2, right: true}, {key: "errors", label: "Errors/s", digits: 2, right: true},
			{key: "p95", label: "p95", digits: -1, right: true}}}
		if ans.Graph != nil { // shortcut: the service graph as a table of calls; draw nodes and arrows if reports need the picture
			for _, ed := range ans.Graph.Edges {
				e.rows = append(e.rows, map[string]any{"from": ed.Source, "to": ed.Target, "rate": ed.Rate, "errors": ed.Errors, "p95": durationText(ed.P95 * 1e9)})
			}
		}
		return e
	case "flame":
		return &elem{kind: "flame", o: map[string]any{}, flame: ans.Tree}
	}
	S := make([]series, 0, len(ans.Series))
	if ans.Kind == "scalar" && ans.Value != nil {
		S = append(S, series{name: "Value", labels: map[string]string{}, pts: [][2]float64{{float64(to), *ans.Value}}})
	}
	for _, s := range ans.Series {
		ps := series{labels: s.Labels, name: seriesName(s.Labels, optS(o, "name"))}
		for _, p := range s.Points {
			v, ok := toNum(p.V)
			if !ok {
				v = math.NaN()
			}
			ps.pts = append(ps.pts, [2]float64{p.T / 1e6, v})
		}
		S = append(S, ps)
	}
	S, joined, err := transform(S, o)
	if err != nil {
		return &elem{kind: "empty", o: map[string]any{"text": err.Error()}}
	}
	all := S
	S = slices.DeleteFunc(slices.Clone(S), func(s series) bool { return len(s.pts) == 0 || optB(overrideFor(o, s), "hide") })
	if len(S) == 0 {
		msg := "No data in this time range"
		if slices.ContainsFunc(all, func(s series) bool { return len(s.pts) > 0 }) {
			msg = "Every series is hidden by an override"
		}
		return &elem{kind: "empty", o: map[string]any{"text": msg}}
	}
	unitOf := func(s series) string { return cmp.Or(optS(overrideFor(o, s), "unit"), optS(o, "unit")) }
	reduce := optS(o, "reduce")
	switch viz {
	case "stat":
		g := &elem{kind: "grid", o: map[string]any{"n": float64(min(len(S), 4))}}
		for _, s := range S {
			v, ok := reduceVals(s.pts, reduce)
			var val any
			if ok {
				val = v
			}
			text, tone, mapped := shown(o, val, unitOf(s))
			st := &elem{kind: "stat", o: map[string]any{"unit": unitOf(s), "decimals": o["decimals"], "size": "fit", "tone": cmp.Or(tone, optS(overrideFor(o, s), "color"))}, value: val}
			if mapped {
				st.value, st.o["unit"] = text, ""
			}
			if len(S) > 1 {
				st.o["label"] = s.name
			}
			if len(s.pts) > 1 {
				st.series = []series{s}
			}
			g.kids = append(g.kids, st)
		}
		g.o["height"] = nil
		return fillGrid(g)
	case "gauge", "bargauge":
		top := 0.0
		vals := make([]any, len(S))
		for i, s := range S {
			if v, ok := reduceVals(s.pts, reduce); ok {
				vals[i], top = v, max(top, v)
			}
		}
		hi := optOr(o, "max", map[bool]float64{true: 100, false: top}[top <= 100])
		var zones []any
		if th := thresholdsOf(o); len(th) > 0 {
			for i, t := range th {
				z := map[string]any{"tone": t.tone}
				if i+1 < len(th) {
					z["to"] = th[i+1].value
				}
				zones = append(zones, z)
			}
		}
		n := map[bool]int{true: min(len(S), 4), false: 1}[viz == "gauge"]
		g := &elem{kind: "grid", o: map[string]any{"n": float64(n)}}
		for i, s := range S {
			text, tone, mapped := shown(o, vals[i], unitOf(s))
			k := &elem{kind: map[bool]string{true: "gauge", false: "bar"}[viz == "gauge"], value: vals[i],
				o: map[string]any{"min": optOr(o, "min", 0), "max": hi, "unit": unitOf(s), "decimals": o["decimals"], "tone": cmp.Or(tone, optS(overrideFor(o, s), "color")), "size": 400.0}}
			if zones != nil && viz == "gauge" {
				k.o["zones"] = zones
			}
			if len(S) > 1 || viz == "bargauge" {
				k.o["label"] = s.name
			}
			if mapped {
				k.o[map[bool]string{true: "text", false: "detail"}[viz == "gauge"]] = text
			}
			g.kids = append(g.kids, k)
		}
		if viz == "gauge" {
			return fillGrid(g)
		}
		g.kind = "col"
		return g
	case "table":
		e := &elem{kind: "table", o: map[string]any{}}
		if joined {
			e.cols = []column{{key: "t", label: "Time", digits: -1}}
			for i, s := range S {
				e.cols = append(e.cols, column{key: "s" + strconv.Itoa(i), label: s.name, digits: -1, right: true})
			}
			times := map[float64]bool{}
			for _, s := range S {
				for _, p := range s.pts {
					times[p[0]] = true
				}
			}
			ts := slices.Sorted(maps.Keys(times))
			slices.Reverse(ts)
			for _, t := range ts {
				row := map[string]any{"t": float64(t)}
				for i, s := range S {
					if v := valAt(s, t); !math.IsNaN(v) {
						text, tone, _ := shown(o, v, unitOf(s))
						row["s"+strconv.Itoa(i)] = cell{text, tone}
					}
				}
				e.rows = append(e.rows, row)
			}
			e.cols[0].typ = "time"
			return e
		}
		calcs := []string{"last", "mean", "max", "min"}
		if reduce != "" {
			calcs = []string{reduce}
		} else if !slices.ContainsFunc(S, func(s series) bool { return len(s.pts) != 1 }) {
			calcs = []string{"last"}
		}
		e.cols = []column{{key: "name", label: "Series", digits: -1}}
		for _, c := range calcs {
			e.cols = append(e.cols, column{key: c, label: map[bool]string{true: "Value", false: reduceNames[c]}[len(calcs) == 1], digits: -1, right: true})
		}
		for _, s := range S {
			row := map[string]any{"name": s.name}
			for _, c := range calcs {
				if v, ok := reduceVals(s.pts, c); ok {
					text, tone, _ := shown(o, v, unitOf(s))
					row[c] = cell{text, tone}
				}
			}
			e.rows = append(e.rows, row)
		}
		return e
	case "timeline", "status":
		e := &elem{kind: map[bool]string{true: "stateTimeline", false: "statusHistory"}[viz == "timeline"], o: map[string]any{}}
		states, numbers := map[string]any{}, false
		var mappedSeen [][2]string
		times := map[float64]bool{}
		for _, s := range S {
			r := tlRow{label: s.name}
			for _, p := range s.pts {
				text, tone, mapped := shown(o, p[1], unitOf(s))
				if tone != "" {
					states[text] = tone
				}
				if mapped {
					if !slices.ContainsFunc(mappedSeen, func(x [2]string) bool { return x[1] == text }) {
						mappedSeen = append(mappedSeen, [2]string{tone, text})
					}
				} else {
					numbers = true
				}
				r.points = append(r.points, tlPoint{p[0], text})
				times[p[0]] = true
			}
			e.tl = append(e.tl, r)
		}
		e.o["states"] = states
		if th := thresholdsOf(o); numbers && len(th) > 0 { // the thresholds' bands instead of every number
			var legend []any
			for _, m := range mappedSeen {
				legend = append(legend, []any{m[0], m[1]})
			}
			for i, t := range th {
				text := "Any value"
				switch {
				case !math.IsInf(t.value, -1):
					text = "≥ " + fmtNum(t.value, optDigits(o), optS(o, "unit"))
				case i+1 < len(th):
					text = "< " + fmtNum(th[i+1].value, optDigits(o), optS(o, "unit"))
				}
				legend = append(legend, []any{t.tone, text})
			}
			e.o["legend"] = legend
		}
		if viz == "status" {
			e.buckets = slices.Sorted(maps.Keys(times))
			for _, r := range e.tl {
				at := map[float64]string{}
				for _, p := range r.points {
					at[p.t] = p.state
				}
				row := shRow{label: r.label}
				for _, t := range e.buckets {
					if s, ok := at[t]; ok {
						row.values = append(row.values, s)
					} else {
						row.values = append(row.values, nil)
					}
				}
				e.sh = append(e.sh, row)
			}
			e.tl = nil
		}
		return e
	case "histogram":
		e := &elem{kind: "histogram", o: map[string]any{"unit": optS(o, "unit"), "decimals": o["decimals"], "buckets": o["buckets"], "marks": o["marks"]}}
		th := thresholdsOf(o)
		for _, t := range th {
			if (t.tone == "warn" || t.tone == "bad") && !math.IsInf(t.value, -1) && e.o[t.tone] == nil {
				e.o[t.tone] = t.value
			}
		}
		if len(th) > 0 && math.IsInf(th[0].value, -1) {
			e.o["tone"] = th[0].tone
		}
		if m, ok := o["min"]; ok {
			e.o["min"] = m
		}
		if m, ok := o["max"]; ok {
			e.o["max"] = m
		}
		for _, s := range S {
			for _, p := range s.pts {
				e.vals = append(e.vals, p[1])
			}
		}
		return e
	}
	// charts: lines, areas, bars over time or one bar (or slice) per series, and heatmaps
	e := &elem{kind: "chart", o: map[string]any{"unit": optS(o, "unit"), "decimals": o["decimals"], "min": o["min"], "max": o["max"]}}
	switch optS(o, "legend") {
	case "none":
		e.o["legend"] = "none"
	case "list", "table":
		e.o["legend"] = optS(o, "legend")
	}
	th := thresholdsOf(o)
	if len(th) > 0 && viz != "heatmap" && viz != "pie" {
		var zs []zone
		for i, t := range th {
			z := zone{t.value, math.Inf(1), t.tone}
			if i+1 < len(th) {
				z.to = th[i+1].value
			}
			zs = append(zs, z)
		}
		e.o["zones"] = zs
	}
	byName := viz == "pie" || viz == "bars" && optS(o, "by") == "series"
	if byName {
		e.o["type"] = map[bool]string{true: "bar", false: map[bool]string{true: "donut", false: "pie"}[optS(o, "style") == "donut"]}[viz == "bars"]
		if viz == "bars" {
			s := series{name: reduceNames[cmp.Or(reduce, "last")]}
			for i, x := range S {
				v, _ := reduceVals(x.pts, reduce)
				s.pts = append(s.pts, [2]float64{float64(i), v})
				e.labels = append(e.labels, x.name)
			}
			e.series = []series{s}
			e.o["legend"] = "none"
			if len(th) > 0 {
				e.o["color"] = "value"
			}
			return e
		}
		for _, x := range S {
			v, _ := reduceVals(x.pts, reduce)
			e.series = append(e.series, series{name: x.name, labels: x.labels, pts: [][2]float64{{0, v}}, tone: optS(overrideFor(o, x), "color")})
		}
		return e
	}
	e.o["type"] = map[string]string{"heatmap": "heatmap", "bars": "bar"}[viz]
	if e.o["type"] == "" {
		e.o["type"] = map[bool]string{true: "area", false: "line"}[optS(o, "style") == "area"]
	}
	if st := o["stacked"]; viz != "heatmap" && (st == true || st == "true" || st == "percent") {
		e.o["stacked"] = map[bool]string{true: "percent", false: "true"}[st == "percent"]
	}
	if optS(o, "annotations") == "off" {
		e.o["annotations"] = false
	}
	for _, s := range S {
		ov := overrideFor(o, s)
		s.tone, s.unit, s.axis = optS(ov, "color"), optS(ov, "unit"), optS(ov, "axis")
		if s.axis == "right" {
			e.o["rightUnit"] = cmp.Or(s.unit, optS(o, "unit"))
		}
		e.series = append(e.series, s)
	}
	return e
}

// fillGrid makes a grid of stats or gauges share its box, as panel.js's tiles do.
func fillGrid(g *elem) *elem {
	for _, k := range g.kids {
		k.o["height"] = nil
	}
	delete(g.o, "height")
	return &elem{kind: "panelGrid", kids: g.kids, o: g.o}
}

// durationText writes nanoseconds as ui.duration does: 1.25 ms, 3.4 s.
func durationText(ns float64) string {
	switch {
	case ns >= 60e9:
		return (time.Duration(ns) / time.Second * time.Second).String()
	case ns >= 1e9:
		return fmtNum(ns/1e9, 2, "s")
	case ns >= 1e6:
		return fmtNum(ns/1e6, 2, "ms")
	case ns >= 1e3:
		return fmtNum(ns/1e3, 2, "µs")
	}
	return fmtNum(ns, 0, "ns")
}

// fillVars puts the report's variables in for $name and ${name}, a list joined with |.
func fillVars(s string, vars map[string][]string) string {
	return panelVar.ReplaceAllStringFunc(s, func(m string) string {
		sub := panelVar.FindStringSubmatch(m)
		if v, ok := vars[sub[1]+sub[2]]; ok {
			return strings.Join(v, "|")
		}
		return m
	})
}
