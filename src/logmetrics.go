package unidash

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
)

// The arithmetic of metric queries, as LogQL (and PromQL) define it: range functions over the
// samples in a window before each step, aggregations across series at each step, and binary
// operations. Times are unix nanoseconds. A series has a point only at steps where it has a
// value, as in Prometheus.

type metricPoint struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

type metricSeries struct {
	Labels    map[string]string `json:"labels"`
	Points    []metricPoint     `json:"points"`
	Exemplars []exemplar        `json:"exemplars,omitempty"` // TraceQL metrics': spans behind some points
}

// An exemplar is a span behind a TraceQL metric's point, for a chart to open its trace: its ids, its time, and the
// value to show it at.
type exemplar struct {
	TraceID string  `json:"traceId"`
	SpanID  string  `json:"spanId"`
	T       int64   `json:"t"`
	V       float64 `json:"v"`
}

// A sample is one value at one moment: 1 or a line's length for counting functions, an
// unwrapped field's value otherwise.
type sample struct {
	t int64
	v float64
}

// steps are the times a query is evaluated at: from, from+step, … up to to.
func steps(from, to, step int64) []int64 {
	if step <= 0 || to < from {
		return []int64{to}
	}
	n := (to-from)/step + 1
	out := make([]int64, 0, min(n, 11_000))
	for t := from; t <= to && len(out) < 11_000; t += step {
		out = append(out, t)
	}
	return out
}

// rangeFunctions are the functions of a window's samples. param is quantile_over_time's φ.
var rangeFunctions = map[string]func(vs []float64, seconds, param float64) float64{
	"count_over_time":    func(vs []float64, _, _ float64) float64 { return float64(len(vs)) },
	"rate":               func(vs []float64, s, _ float64) float64 { return sum(vs) / s },
	"bytes_over_time":    func(vs []float64, _, _ float64) float64 { return sum(vs) },
	"bytes_rate":         func(vs []float64, s, _ float64) float64 { return sum(vs) / s },
	"sum_over_time":      func(vs []float64, _, _ float64) float64 { return sum(vs) },
	"avg_over_time":      func(vs []float64, _, _ float64) float64 { return sum(vs) / float64(len(vs)) },
	"min_over_time":      func(vs []float64, _, _ float64) float64 { return slices.Min(vs) },
	"max_over_time":      func(vs []float64, _, _ float64) float64 { return slices.Max(vs) },
	"first_over_time":    func(vs []float64, _, _ float64) float64 { return vs[0] },
	"last_over_time":     func(vs []float64, _, _ float64) float64 { return vs[len(vs)-1] },
	"stdvar_over_time":   func(vs []float64, _, _ float64) float64 { return variance(vs) },
	"stddev_over_time":   func(vs []float64, _, _ float64) float64 { return math.Sqrt(variance(vs)) },
	"quantile_over_time": func(vs []float64, _, q float64) float64 { return quantile(q, vs) },
	"present_over_time":  func([]float64, float64, float64) float64 { return 1 },
}

func sum(vs []float64) float64 {
	t := 0.0
	for _, v := range vs {
		t += v
	}
	return t
}

func variance(vs []float64) float64 {
	m := sum(vs) / float64(len(vs))
	t := 0.0
	for _, v := range vs {
		t += (v - m) * (v - m)
	}
	return t / float64(len(vs))
}

// quantile is the φ-quantile of vs, interpolated between neighbours as Prometheus does.
func quantile(q float64, vs []float64) float64 {
	if len(vs) == 0 || math.IsNaN(q) {
		return math.NaN()
	}
	if q < 0 {
		return math.Inf(-1)
	}
	if q > 1 {
		return math.Inf(1)
	}
	s := slices.Clone(vs)
	slices.Sort(s)
	rank := q * float64(len(s)-1)
	lo := math.Floor(rank)
	hi := math.Min(lo+1, float64(len(s)-1))
	w := rank - lo
	return s[int(lo)]*(1-w) + s[int(hi)]*w
}

// rangeSeries evaluates a range function at each step over one series' samples (oldest first),
// each window being (t-rng, t]: the step's own moment counts, the window's start doesn't.
func rangeSeries(fn string, samples []sample, at []int64, rng int64, param float64) []metricPoint {
	f := rangeFunctions[fn]
	if f == nil || rng <= 0 {
		return nil
	}
	var out []metricPoint
	lo, hi := 0, 0
	vs := make([]float64, 0, 64)
	for _, t := range at {
		for hi < len(samples) && samples[hi].t <= t {
			hi++
		}
		for lo < hi && samples[lo].t <= t-rng {
			lo++
		}
		if lo == hi {
			continue
		}
		vs = vs[:0]
		for _, s := range samples[lo:hi] {
			vs = append(vs, s.v)
		}
		out = append(out, metricPoint{t, f(vs, float64(rng)/1e9, param)})
	}
	return out
}

// absentSeries is absent_over_time: 1 at steps whose window has no sample in any series.
func absentSeries(all [][]sample, at []int64, rng int64) []metricPoint {
	var out []metricPoint
	for _, t := range at {
		found := false
		for _, ss := range all {
			i, _ := slices.BinarySearchFunc(ss, t-rng+1, func(s sample, x int64) int { return cmp.Compare(s.t, x) })
			if i < len(ss) && ss[i].t <= t {
				found = true
				break
			}
		}
		if !found {
			out = append(out, metricPoint{t, 1})
		}
	}
	return out
}

// groupKey picks the labels a vector aggregation groups by: the by labels, or all but the
// without ones.
func groupLabels(labels map[string]string, by []string, without bool) map[string]string {
	out := map[string]string{}
	if without {
		for k, v := range labels {
			if !slices.Contains(by, k) {
				out[k] = v
			}
		}
		return out
	}
	for _, k := range by {
		if v, ok := labels[k]; ok {
			out[k] = v
		}
	}
	return out
}

// vectorAggregate combines series at each step: sum, avg, min, max, count, stddev, stdvar,
// group (1 per group), topk and bottomk (the k biggest or smallest series of each group, as
// they are), sort and sort_desc (the series as they are, ordered by their last value).
func vectorAggregate(op string, series []metricSeries, by []string, without bool, param float64) []metricSeries {
	switch op {
	case "sort", "sort_desc":
		out := slices.Clone(series)
		last := func(s metricSeries) float64 {
			if len(s.Points) == 0 {
				return math.NaN()
			}
			return s.Points[len(s.Points)-1].V
		}
		slices.SortStableFunc(out, func(a, b metricSeries) int {
			if op == "sort" {
				return cmp.Compare(last(a), last(b))
			}
			return cmp.Compare(last(b), last(a))
		})
		return out
	case "topk", "bottomk":
		return kSeries(op == "topk", int(param), series, by, without)
	}
	type group struct {
		labels map[string]string
		vals   map[int64][]float64
	}
	groups := map[string]*group{}
	var order []string
	for _, s := range series {
		gl := groupLabels(s.Labels, by, without)
		key := labelKey(gl)
		g := groups[key]
		if g == nil {
			g = &group{labels: gl, vals: map[int64][]float64{}}
			groups[key] = g
			order = append(order, key)
		}
		for _, p := range s.Points {
			g.vals[p.T] = append(g.vals[p.T], p.V)
		}
	}
	var out []metricSeries
	for _, key := range order {
		g := groups[key]
		ms := metricSeries{Labels: g.labels}
		for _, t := range slices.Sorted(maps.Keys(g.vals)) {
			vs := g.vals[t]
			var v float64
			switch op {
			case "sum":
				v = sum(vs)
			case "avg":
				v = sum(vs) / float64(len(vs))
			case "min":
				v = slices.Min(vs)
			case "max":
				v = slices.Max(vs)
			case "count":
				v = float64(len(vs))
			case "stdvar":
				v = variance(vs)
			case "stddev":
				v = math.Sqrt(variance(vs))
			case "group":
				v = 1
			default:
				return nil
			}
			ms.Points = append(ms.Points, metricPoint{t, v})
		}
		out = append(out, ms)
	}
	return out
}

// kSeries keeps, at each step and in each group, the k series with the biggest (or smallest) values.
func kSeries(top bool, k int, series []metricSeries, by []string, without bool) []metricSeries {
	if k <= 0 {
		return nil
	}
	type at struct {
		i int
		v float64
	}
	byStep := map[string]map[int64][]at{} // group → step → candidates
	for i, s := range series {
		key := labelKey(groupLabels(s.Labels, by, without))
		if byStep[key] == nil {
			byStep[key] = map[int64][]at{}
		}
		for _, p := range s.Points {
			byStep[key][p.T] = append(byStep[key][p.T], at{i, p.V})
		}
	}
	keep := make([]map[int64]float64, len(series))
	for _, steps := range byStep {
		for t, cands := range steps {
			slices.SortStableFunc(cands, func(a, b at) int {
				if top {
					return cmp.Compare(b.v, a.v)
				}
				return cmp.Compare(a.v, b.v)
			})
			for _, c := range cands[:min(k, len(cands))] {
				if keep[c.i] == nil {
					keep[c.i] = map[int64]float64{}
				}
				keep[c.i][t] = c.v
			}
		}
	}
	var out []metricSeries
	for i, s := range series {
		if keep[i] == nil {
			continue
		}
		ms := metricSeries{Labels: s.Labels}
		for _, p := range s.Points {
			if v, ok := keep[i][p.T]; ok {
				ms.Points = append(ms.Points, metricPoint{p.T, v})
			}
		}
		out = append(out, ms)
	}
	return out
}

// binaryValue applies an arithmetic or comparison operator. ok is false when a comparison
// without bool filters the value out.
func binaryValue(op string, a, b float64, boolean bool) (v float64, ok bool) {
	cmpResult := func(c bool) (float64, bool) {
		if boolean {
			if c {
				return 1, true
			}
			return 0, true
		}
		return a, c
	}
	switch op {
	case "+":
		return a + b, true
	case "-":
		return a - b, true
	case "*":
		return a * b, true
	case "/":
		return a / b, true
	case "%":
		return math.Mod(a, b), true
	case "^":
		return math.Pow(a, b), true
	case "==":
		return cmpResult(a == b)
	case "!=":
		return cmpResult(a != b)
	case ">":
		return cmpResult(a > b)
	case ">=":
		return cmpResult(a >= b)
	case "<":
		return cmpResult(a < b)
	case "<=":
		return cmpResult(a <= b)
	}
	return math.NaN(), false
}

// binaryScalar applies op between every point of the series and a number; scalarLeft puts the
// number on the left. Arithmetic drops the metric name the way Prometheus does: nothing to do
// here, since series carry only labels.
func binaryScalar(op string, series []metricSeries, x float64, scalarLeft, boolean bool) []metricSeries {
	out := make([]metricSeries, 0, len(series))
	for _, s := range series {
		ms := metricSeries{Labels: s.Labels}
		for _, p := range s.Points {
			a, b := p.V, x
			if scalarLeft {
				a, b = x, p.V
			}
			v, ok := binaryValue(op, a, b, boolean)
			if ok && !boolean && isComparison(op) {
				v = p.V // a filtering comparison keeps the series' own value
			}
			if ok {
				ms.Points = append(ms.Points, metricPoint{p.T, v})
			}
		}
		if len(ms.Points) > 0 {
			out = append(out, ms)
		}
	}
	return out
}

func isComparison(op string) bool {
	return op == "==" || op == "!=" || op == ">" || op == ">=" || op == "<" || op == "<="
}

// binaryVectors applies op between two sets of series, matching series with the same labels
// (one to one) at the same steps. and, or and unless work on whole label sets.
func binaryVectors(op string, left, right []metricSeries, boolean bool) []metricSeries {
	index := func(ss []metricSeries) map[string]metricSeries {
		m := map[string]metricSeries{}
		for _, s := range ss {
			m[labelKey(s.Labels)] = s
		}
		return m
	}
	ri := index(right)
	switch strings.ToLower(op) {
	case "and":
		var out []metricSeries
		for _, s := range left {
			if r, ok := ri[labelKey(s.Labels)]; ok {
				out = append(out, keepSteps(s, r, true))
			}
		}
		return out
	case "unless":
		var out []metricSeries
		for _, s := range left {
			r, ok := ri[labelKey(s.Labels)]
			if !ok {
				out = append(out, s)
			} else if k := keepSteps(s, r, false); len(k.Points) > 0 {
				out = append(out, k)
			}
		}
		return out
	case "or":
		out := slices.Clone(left)
		li := index(left)
		for _, r := range right {
			if _, ok := li[labelKey(r.Labels)]; !ok {
				out = append(out, r)
			}
		}
		return out
	}
	var out []metricSeries
	for _, s := range left {
		r, ok := ri[labelKey(s.Labels)]
		if !ok {
			continue
		}
		rv := map[int64]float64{}
		for _, p := range r.Points {
			rv[p.T] = p.V
		}
		ms := metricSeries{Labels: s.Labels}
		for _, p := range s.Points {
			b, ok := rv[p.T]
			if !ok {
				continue
			}
			if v, ok := binaryValue(op, p.V, b, boolean); ok {
				ms.Points = append(ms.Points, metricPoint{p.T, v})
			}
		}
		if len(ms.Points) > 0 {
			out = append(out, ms)
		}
	}
	return out
}

// keepSteps keeps the points of s at steps where other has (want) or hasn't (!want) a point.
func keepSteps(s, other metricSeries, want bool) metricSeries {
	has := map[int64]bool{}
	for _, p := range other.Points {
		has[p.T] = true
	}
	out := metricSeries{Labels: s.Labels}
	for _, p := range s.Points {
		if has[p.T] == want {
			out.Points = append(out.Points, p)
		}
	}
	return out
}
