package unidash

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

// Running queries on the log store. A query's pipeline (line filters, parsers, label filters,
// formatting) is compiled into lineSteps that each look at one line, may change it or its
// labels, and say whether it goes on. Log queries collect the lines that make it through;
// metric queries turn them into samples per series, then into points (logmetrics.go).

// A lineCtx is one line on its way through a pipeline.
type lineCtx struct {
	ts     int64
	line   string
	labels map[string]string // the stream's labels, its fields, and what parsers added
	err    string            // why a parser failed, as Loki's __error__ label
	fields []string          // labels that came from the line's fields (or a history row's columns): they
	// can be filtered, unwrapped and grouped by, but don't split a metric's series, like Loki's
	// structured metadata
}

type lineStep func(c *lineCtx) bool

// queryStats say how much a query read, for the response and self-monitoring.
type queryStats struct {
	Streams int   `json:"streams"`
	Lines   int   `json:"lines"`   // read from the store
	Matched int   `json:"matched"` // made it through the pipeline
	Bytes   int64 `json:"bytes"`   // of lines read
	Millis  int64 `json:"ms"`
	Cached  int   `json:"cached,omitempty"` // parts taken from the results cache (logcache.go)
}

// newLineCtx starts a line with its stream's labels and its fields (as text) as labels.
func newLineCtx(s *logStream, e *logEntry) *lineCtx {
	c := &lineCtx{ts: e.ts, line: e.line, labels: make(map[string]string, len(s.labels)+4)}
	maps.Copy(c.labels, s.labels)
	if len(e.fields) > 0 {
		var f map[string]any
		if json.Unmarshal(e.fields, &f) == nil {
			for k, v := range f {
				if _, taken := c.labels[labelName(k)]; !taken {
					c.labels[labelName(k)] = text(v)
					c.fields = append(c.fields, labelName(k))
				}
			}
		}
	}
	return c
}

func runSteps(steps []lineStep, c *lineCtx) bool {
	for _, st := range steps {
		if !st(c) {
			return false
		}
	}
	return true
}

// A foundLine is a line a log query returns.
type foundLine struct {
	TS     int64             `json:"ts"`
	Line   string            `json:"line"`
	Labels map[string]string `json:"labels"`
	Stream int64             `json:"stream"`
}

// leadingFilters is how many of a pipeline's first stages are line filters, which look at the line alone: they can
// run before the line's labels are copied, so the lines they drop (most, in a search) cost no copy.
func leadingFilters(stages []lqStage) int {
	for i, st := range stages {
		if _, ok := st.(*lqLineFilter); !ok {
			return i
		}
	}
	return len(stages)
}

// queryLines returns up to limit lines of the streams in [from, to) that pass the steps,
// newest first with backward. The first pre steps are line filters (leadingFilters).
func (ls *logStore) queryLines(ctx context.Context, streams []*logStream, from, to int64, limit int, backward bool, steps []lineStep, pre int) ([]foundLine, queryStats, error) {
	start := time.Now()
	st := queryStats{Streams: len(streams)}
	var out []foundLine
	var probe lineCtx
	err := ls.lines(ctx, streams, from, to, backward, func(s *logStream, e *logEntry) bool {
		st.Lines++
		st.Bytes += int64(len(e.line))
		if probe.line = e.line; !runSteps(steps[:pre], &probe) {
			return true
		}
		c := newLineCtx(s, e)
		if !runSteps(steps[pre:], c) {
			return true
		}
		if c.err != "" {
			c.labels["__error__"] = c.err
		}
		out = append(out, foundLine{TS: c.ts, Line: c.line, Labels: c.labels, Stream: s.id})
		return len(out) < limit
	})
	st.Matched, st.Millis = len(out), time.Since(start).Milliseconds()
	return out, st, err
}

// A rangeQuery turns lines into samples for a range function.
type rangeQuery struct {
	fn      string
	rng     int64 // the window, in nanoseconds
	offset  int64
	param   float64                                  // quantile_over_time's φ
	unwrap  func(c *lineCtx) (float64, bool, string) // a line's value; nil counts lines (or their bytes)
	by      []string                                 // for unwrapped functions: group by these labels…
	without bool                                     // …or by all but them
	grouped bool                                     // by or without was given
	keep    []string                                 // fields kept as labels when not grouped
	pre     int                                      // the first steps that are line filters (leadingFilters)
}

// moreLines feeds lines that aren't in the log store (rows of numeric history) into a range
// query, from from to to, until emit returns false.
type moreLines func(from, to int64, emit func(c *lineCtx) bool) error

// queryRange evaluates a range function over the streams (and more, if not nil) at each of the steps.
func (ls *logStore) queryRange(ctx context.Context, streams []*logStream, at []int64, steps []lineStep, q rangeQuery, more moreLines) ([]metricSeries, queryStats, error) {
	start := time.Now()
	st := queryStats{Streams: len(streams)}
	if len(at) == 0 {
		return nil, st, nil
	}
	type series struct {
		labels  map[string]string
		samples []sample
	}
	all := map[string]*series{}
	var order []string
	bytesFn := q.fn == "bytes_over_time" || q.fn == "bytes_rate"
	from, to := at[0]-q.rng-q.offset+1, at[len(at)-1]-q.offset+1
	// seriesOf is the series a line that made it through the pipeline goes in, made on first use.
	seriesOf := func(c *lineCtx) *series {
		labels := c.labels
		if c.err != "" {
			labels["__error__"] = c.err
		}
		if q.grouped {
			labels = groupLabels(labels, q.by, q.without)
		} else {
			for _, k := range c.fields {
				if !slices.Contains(q.keep, k) {
					delete(labels, k)
				}
			}
		}
		key := labelKey(labels)
		sr := all[key]
		if sr == nil {
			sr = &series{labels: labels}
			all[key] = sr
			order = append(order, key)
		}
		return sr
	}
	// consume runs a line through the steps after the first done and adds its sample.
	consume := func(c *lineCtx, done int) bool {
		if !runSteps(steps[done:], c) {
			return true
		}
		v := 1.0
		if bytesFn {
			v = float64(len(c.line))
		}
		if q.unwrap != nil {
			x, ok, why := q.unwrap(c)
			if !ok && why == "" {
				return true // left out by a filter after unwrap
			}
			if !ok {
				setErr(c, why) // a value that won't convert gives an error series, as in Loki
			}
			v = x
		}
		sr := seriesOf(c)
		sr.samples = append(sr.samples, sample{c.ts + q.offset, v})
		st.Matched++
		return true
	}
	// With only line filters and no unwrap, a line without fields goes in its stream's series and counts 1 (or its
	// bytes): its labels are copied for the stream's first line only.
	plain := q.pre == len(steps) && q.unwrap == nil
	byStream := map[*logStream]*series{}
	var probe lineCtx
	err := ls.lines(ctx, streams, from, to, false, func(s *logStream, e *logEntry) bool {
		st.Lines++
		st.Bytes += int64(len(e.line))
		if probe.line = e.line; !runSteps(steps[:q.pre], &probe) {
			return true
		}
		if !plain || len(e.fields) > 0 {
			return consume(newLineCtx(s, e), q.pre)
		}
		sr := byStream[s]
		if sr == nil {
			sr = seriesOf(newLineCtx(s, e))
			byStream[s] = sr
		}
		v := 1.0
		if bytesFn {
			v = float64(len(e.line))
		}
		sr.samples = append(sr.samples, sample{e.ts + q.offset, v})
		st.Matched++
		return true
	})
	if err == nil && more != nil {
		err = more(from, to, func(c *lineCtx) bool {
			st.Lines++
			return ctx.Err() == nil && consume(c, 0)
		})
	}
	if err != nil {
		return nil, st, err
	}
	for _, sr := range all { // series fed from both places may be out of order
		slices.SortStableFunc(sr.samples, func(a, b sample) int { return cmpInt64(a.t, b.t) })
	}
	var out []metricSeries
	if q.fn == "absent_over_time" {
		var ss [][]sample
		for _, k := range order {
			ss = append(ss, all[k].samples)
		}
		if p := absentSeries(ss, at, q.rng); len(p) > 0 {
			out = append(out, metricSeries{Labels: map[string]string{}, Points: p})
		}
	} else {
		slices.Sort(order)
		for _, k := range order {
			if p := rangeSeries(q.fn, all[k].samples, at, q.rng, q.param); len(p) > 0 {
				out = append(out, metricSeries{Labels: all[k].labels, Points: p})
			}
		}
	}
	st.Millis = time.Since(start).Milliseconds()
	return out, st, nil
}

func cmpInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
