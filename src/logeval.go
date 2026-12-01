package unidash

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
)

// Running a parsed LogQL query (logql.go) on the log store: compiling its pipeline into
// lineSteps (logquery.go) and evaluating metric expressions (logmetrics.go).

// selectorMatch is a stream selector as a test of a stream's labels. Span and profile streams (spanstore.go) never
// match: every selector has an implicit __kind="".
func selectorMatch(ms []lqMatcher) func(labels map[string]string) bool {
	return func(labels map[string]string) bool {
		if labels["__kind"] != "" {
			return false
		}
		for _, m := range ms {
			if !m.Matches(labels[m.Name]) {
				return false
			}
		}
		return true
	}
}

// setErr records why a stage failed on a line, as Loki's __error__ label (the first one stays).
func setErr(c *lineCtx, why string) {
	if c.err == "" {
		c.err = why
		c.labels["__error__"] = why
	}
}

// addExtracted adds parsed labels; one that would replace a stream label gets _extracted
// added to its name, as in Loki.
func addExtracted(c *lineCtx, stream map[string]string, got map[string]string) {
	for k, v := range got {
		if _, isStream := stream[k]; isStream {
			k += "_extracted"
		}
		c.labels[k] = v
	}
}

// A template's render of one line is held to a work budget, tmplWork plus 16 times the line and its labels: every
// function's text arguments and result count against it, as do what it writes and each range's iterations
// (tmplRangeCost each). Functions whose result can be far bigger than their arguments (repeat, replace, the regex
// ones, printf's widths) check before they make it, so no template makes one line cost more.
const (
	tmplWork      = 1 << 20
	tmplRangeCost = 64
)

var errTmplWork = errors.New("the template does too much work for one line")

// lineTemplate renders a template over a line's labels, with __line__ and __timestamp__. One isn't safe to share.
type lineTemplate struct {
	t    *template.Template
	line string
	ts   time.Time
	left int // of the render under way's work budget
}

func (lt *lineTemplate) spend(n int) error {
	if lt.left -= n; lt.left < 0 {
		return errTmplWork
	}
	return nil
}

// funcs are the template functions line_format and label_format offer, Loki's common ones, and text/template's
// builtins that make text, all held to the render's budget.
func (lt *lineTemplate) funcs() template.FuncMap {
	replace := func(s, old, new string, n int) (string, error) {
		k := strings.Count(s, old) // with old "", once per character and once more
		if n >= 0 {
			k = min(k, n)
		}
		if grow := len(new) - len(old); grow > 0 && k > 0 && k > (lt.left-len(s))/grow {
			return "", errTmplWork
		}
		return strings.Replace(s, old, new, n), nil
	}
	regexReplace := func(literal bool) func(re, s, repl string) (string, error) {
		return func(re, s, repl string) (string, error) {
			r, err := regexp.Compile(re)
			if err != nil {
				return "", err
			}
			// Each match gives repl, and each $ in it at most the match: the matches together are s at most.
			most, k := len(s), 0
			if !literal {
				most += strings.Count(repl, "$") * len(s)
			}
			if repl != "" {
				r.ReplaceAllStringFunc(s, func(string) string { k++; return "" })
			}
			if len(repl) > 0 && k > (lt.left-most)/len(repl) || most > lt.left {
				return "", errTmplWork
			}
			if literal {
				return r.ReplaceAllLiteralString(s, repl), nil
			}
			return r.ReplaceAllString(s, repl), nil
		}
	}
	m := template.FuncMap{
		"lower": strings.ToLower, "ToLower": strings.ToLower, "upper": strings.ToUpper, "ToUpper": strings.ToUpper,
		"title": strings.Title, "trim": strings.TrimSpace, "TrimSpace": strings.TrimSpace,
		"trimAll": func(cut, s string) string { return strings.Trim(s, cut) }, "trimPrefix": func(p, s string) string { return strings.TrimPrefix(s, p) },
		"trimSuffix": func(p, s string) string { return strings.TrimSuffix(s, p) }, "TrimPrefix": strings.TrimPrefix, "TrimSuffix": strings.TrimSuffix,
		"replace": func(old, new, s string) (string, error) { return replace(s, old, new, -1) }, "Replace": replace,
		"contains": func(sub, s string) bool { return strings.Contains(s, sub) }, "hasPrefix": func(p, s string) bool { return strings.HasPrefix(s, p) },
		"hasSuffix": func(p, s string) bool { return strings.HasSuffix(s, p) },
		"substr": func(start, end int, s string) string {
			start, end = max(0, start), min(len(s), end)
			if end < 0 {
				end = len(s)
			}
			if start >= end {
				return ""
			}
			return s[start:end]
		},
		"regexReplaceAll":        regexReplace(false),
		"regexReplaceAllLiteral": regexReplace(true),
		"default": func(def string, v any) string {
			if s := text(v); s != "" {
				return s
			}
			return def
		},
		"count": func(sub, s string) int { return strings.Count(s, sub) },
		"repeat": func(n int, s string) (string, error) {
			if n > 0 && len(s) > 0 && n > lt.left/len(s) {
				return "", errTmplWork
			}
			return strings.Repeat(s, max(0, n)), nil
		},
		"unixEpoch": func(t time.Time) int64 { return t.Unix() },
		"date":      func(layout string, t time.Time) string { return t.Format(layout) },
		"toDate":    func(layout, s string) time.Time { t, _ := time.Parse(layout, s); return t },
		"bytes":     func(s string) (float64, error) { return parseBytes(s) },
		"duration":  func(s string) (float64, error) { d, err := parseLokiDuration(s); return d.Seconds(), err },
		"fromJson":  func(s string) (any, error) { var v any; return v, json.Unmarshal([]byte(s), &v) },
		"toJson":    func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err },
		"add":       func(a, b float64) float64 { return a + b },
		"sub":       func(a, b float64) float64 { return a - b },
		"mul":       func(a, b float64) float64 { return a * b },
		"div":       func(a, b float64) float64 { return a / b },
		"ceil":      math.Ceil, "floor": math.Floor, "round": math.Round,
		"int":     func(s string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(s), 10, 64) },
		"float64": func(s string) (float64, error) { return strconv.ParseFloat(strings.TrimSpace(s), 64) },
		// text/template's own, which these replace
		"print": fmt.Sprint, "println": fmt.Sprintln, "html": template.HTMLEscaper, "js": template.JSEscaper, "urlquery": template.URLQueryEscaper,
		"printf": func(f string, a ...any) (string, error) {
			if err := lt.spend(fmtPad(f)); err != nil {
				return "", err
			}
			return fmt.Sprintf(f, a...), nil
		},
	}
	for k, fn := range m {
		m[k] = lt.charged(fn)
	}
	m["__line__"] = func() string { return lt.line }
	m["__timestamp__"] = func() time.Time { return lt.ts }
	m["__range"] = func(v any) (any, error) { // ends every range's pipeline (bound)
		n := 0
		switch x := reflect.ValueOf(v); x.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			n = int(min(max(x.Int(), 0), 1<<30))
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			n = int(min(x.Uint(), 1<<30))
		case reflect.Slice, reflect.Array, reflect.Map, reflect.String, reflect.Chan:
			n = x.Len()
		}
		return v, lt.spend(n * tmplRangeCost)
	}
	return m
}

// charged is fn charging its text arguments and result to the render's budget, and failing once it's spent.
func (lt *lineTemplate) charged(fn any) any {
	v := reflect.ValueOf(fn)
	t := v.Type()
	in := make([]reflect.Type, t.NumIn())
	for i := range in {
		in[i] = t.In(i)
	}
	errType := reflect.TypeFor[error]()
	return reflect.MakeFunc(reflect.FuncOf(in, []reflect.Type{t.Out(0), errType}, t.IsVariadic()), func(args []reflect.Value) []reflect.Value {
		n := 0
		for _, a := range args {
			if a.Kind() == reflect.String {
				n += a.Len()
			}
		}
		if err := lt.spend(n); err != nil { // before: a function may take a while over what it's given
			return []reflect.Value{reflect.Zero(t.Out(0)), reflect.ValueOf(&err).Elem()}
		}
		var out []reflect.Value
		if t.IsVariadic() {
			out = v.CallSlice(args)
		} else {
			out = v.Call(args)
		}
		errv := reflect.Zero(errType)
		if len(out) == 2 && !out[1].IsNil() {
			errv = out[1]
		}
		if out[0].Kind() == reflect.String {
			if err := lt.spend(out[0].Len()); err != nil {
				errv = reflect.ValueOf(&err).Elem()
			}
		}
		return []reflect.Value{out[0], errv}
	}).Interface()
}

// fmtPad is how many bytes printf's widths and precisions may pad format f's verbs to (fmt takes 1e6 at most each):
// fmt makes them before anyone could count the result.
func fmtPad(f string) int {
	n := 0
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		num := 0
		for i++; i < len(f) && strings.IndexByte("+-# .*[]0123456789", f[i]) >= 0; i++ {
			switch c := f[i]; {
			case c >= '0' && c <= '9':
				num = min(num*10+int(c-'0'), 1e6)
			case c == '*':
				n += 1e6
			default:
				n, num = n+num, 0
			}
		}
		n += num
	}
	return n
}

func newLineTemplate(src string) (*lineTemplate, error) {
	lt := &lineTemplate{}
	t, err := template.New("").Option("missingkey=zero").Funcs(lt.funcs()).Parse(src)
	if err != nil {
		return nil, err
	}
	if t.Tree != nil {
		if err := tmplBound(t.Tree, t.Tree.Root); err != nil {
			return nil, err
		}
	}
	lt.t = t
	return lt, nil
}

// tmplBound refuses calls of other templates (one may call itself twice, and so on, a hundred deep), and ends every
// range's pipeline with __range, which charges its iterations.
func tmplBound(tr *parse.Tree, n parse.Node) error {
	var lists []*parse.ListNode
	switch x := n.(type) {
	case *parse.ListNode:
		for _, y := range x.Nodes {
			if err := tmplBound(tr, y); err != nil {
				return err
			}
		}
	case *parse.TemplateNode:
		return errors.New("a line template can't call templates")
	case *parse.IfNode:
		lists = []*parse.ListNode{x.List, x.ElseList}
	case *parse.WithNode:
		lists = []*parse.ListNode{x.List, x.ElseList}
	case *parse.RangeNode:
		id := parse.NewIdentifier("__range").SetTree(tr).SetPos(x.Pos)
		x.Pipe.Cmds = append(x.Pipe.Cmds, &parse.CommandNode{NodeType: parse.NodeCommand, Pos: x.Pos, Args: []parse.Node{id}})
		lists = []*parse.ListNode{x.List, x.ElseList}
	}
	for _, l := range lists {
		if l != nil {
			if err := tmplBound(tr, l); err != nil {
				return err
			}
		}
	}
	return nil
}

// tmplOut is a render's output, held to its budget.
type tmplOut struct {
	bytes.Buffer
	lt *lineTemplate
}

func (o *tmplOut) Write(p []byte) (int, error) {
	if err := o.lt.spend(len(p)); err != nil {
		return 0, err
	}
	return o.Buffer.Write(p)
}

func (lt *lineTemplate) render(c *lineCtx) (string, error) {
	lt.line, lt.ts, lt.left = c.line, time.Unix(0, c.ts), len(c.line)
	for k, v := range c.labels {
		lt.left += len(k) + len(v)
	}
	lt.left = tmplWork + 16*lt.left
	b := tmplOut{lt: lt}
	if err := lt.t.Execute(&b, c.labels); err != nil {
		return "", err
	}
	return strings.ReplaceAll(b.String(), "<no value>", ""), nil
}

// compilePipeline turns a log query's stages into steps. stream gives the labels the stream
// already had, so parsers can tell which of theirs clash.
func compilePipeline(stages []lqStage) ([]lineStep, error) {
	var steps []lineStep
	for _, st := range stages {
		step, err := compileStage(st)
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}
	return steps, nil
}

func compileStage(st lqStage) (lineStep, error) {
	switch x := st.(type) {
	case *lqLineFilter:
		return compileLineFilter(x), nil
	case *lqParserStage:
		return compileParser(x)
	case *lqFilterOp, *lqFilterCmp:
		f := compileFilter(x)
		return func(c *lineCtx) bool { return f(c) }, nil
	case *lqLineFormat:
		lt, err := newLineTemplate(x.Tmpl)
		if err != nil {
			return nil, err
		}
		return func(c *lineCtx) bool {
			out, err := lt.render(c)
			if err != nil {
				setErr(c, "TemplateFormatErr")
				return true
			}
			c.line = out
			return true
		}, nil
	case *lqLabelFormat:
		type item struct {
			dst, src string
			t        *lineTemplate
		}
		var items []item
		for _, it := range x.Items {
			if !it.Tmpl {
				items = append(items, item{dst: it.Dst, src: it.Src})
				continue
			}
			lt, err := newLineTemplate(it.Src)
			if err != nil {
				return nil, err
			}
			items = append(items, item{dst: it.Dst, t: lt})
		}
		return func(c *lineCtx) bool {
			for _, it := range items {
				if it.t == nil {
					v := c.labels[it.src]
					delete(c.labels, it.src)
					c.labels[it.dst] = v
					continue
				}
				out, err := it.t.render(c)
				if err != nil {
					setErr(c, "TemplateFormatErr")
					continue
				}
				c.labels[it.dst] = out
			}
			return true
		}, nil
	case *lqKeepDrop:
		return func(c *lineCtx) bool {
			for k, v := range c.labels {
				hit := slices.ContainsFunc(x.Labels, func(m lqMatcher) bool { return m.Name == k && m.Matches(v) })
				if hit == x.Drop && k != "__error__" {
					delete(c.labels, k)
				}
			}
			return true
		}, nil
	case *lqDecolorize:
		return func(c *lineCtx) bool { c.line = stripANSI(c.line); return true }, nil
	}
	return nil, fmt.Errorf("can't run %s yet", st)
}

func compileLineFilter(f *lqLineFilter) lineStep {
	hit := func(line string) bool {
		for i, v := range f.Values {
			switch f.Op {
			case "|=", "!=":
				if strings.Contains(line, v) {
					return true
				}
			default: // ~ and > come compiled
				if f.Res[i] != nil && f.Res[i].MatchString(line) {
					return true
				}
			}
		}
		return false
	}
	negative := f.Op == "!=" || f.Op == "!~" || f.Op == "!>"
	return func(c *lineCtx) bool { return hit(c.line) != negative }
}

func compileParser(p *lqParserStage) (lineStep, error) {
	switch p.Kind {
	case "json":
		return func(c *lineCtx) bool {
			stream := labelsBefore(c)
			if len(p.Params) == 0 {
				got := map[string]string{}
				if extractJSON(c.line, got) != nil {
					setErr(c, "JSONParserErr")
					return true
				}
				addExtracted(c, stream, got)
				return true
			}
			got := map[string]string{}
			for _, e := range p.Params {
				if v, ok := jsonPathParts(c.line, e.Path); ok {
					got[e.Label] = v
				}
			}
			addExtracted(c, stream, got)
			return true
		}, nil
	case "logfmt":
		return func(c *lineCtx) bool {
			stream := labelsBefore(c)
			all := map[string]string{}
			if err := extractLogfmt(c.line, all, p.Strict); err != nil {
				setErr(c, "LogfmtParserErr")
				return true
			}
			got := map[string]string{}
			if len(p.Params) == 0 {
				for k, v := range all {
					if v != "" || p.KeepEmpty {
						got[k] = v
					}
				}
			} else {
				for _, e := range p.Params {
					if v, ok := all[labelName(e.Expr)]; ok && (v != "" || p.KeepEmpty) {
						got[e.Label] = v
					}
				}
			}
			addExtracted(c, stream, got)
			return true
		}, nil
	case "regexp", "pattern":
		names := p.Re.SubexpNames()
		return func(c *lineCtx) bool {
			m := p.Re.FindStringSubmatch(c.line)
			if m == nil {
				return true // nothing extracted; the line stays
			}
			got := map[string]string{}
			for i, n := range names {
				if n != "" && n != "_" && i < len(m) {
					got[n] = m[i]
				}
			}
			addExtracted(c, labelsBefore(c), got)
			return true
		}, nil
	case "unpack":
		return func(c *lineCtx) bool {
			var m map[string]any
			if json.Unmarshal([]byte(c.line), &m) != nil {
				setErr(c, "JSONParserErr")
				return true
			}
			got := map[string]string{}
			for k, v := range m {
				if s, ok := v.(string); ok {
					if k == "_entry" {
						c.line = s
					} else {
						got[labelName(k)] = s
					}
				}
			}
			addExtracted(c, labelsBefore(c), got)
			return true
		}, nil
	}
	return nil, fmt.Errorf("unknown parser %s", p.Kind)
}

// labelsBefore is the line's labels before a parser adds its own.
func labelsBefore(c *lineCtx) map[string]string { return maps.Clone(c.labels) }

// jsonPathParts reads one value from a JSON line by keys and array indexes.
func jsonPathParts(line string, parts []string) (string, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return "", false
	}
	for _, p := range parts {
		switch x := v.(type) {
		case map[string]any:
			var ok bool
			if v, ok = x[p]; !ok {
				return "", false
			}
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(x) {
				return "", false
			}
			v = x[i]
		default:
			return "", false
		}
	}
	switch v.(type) {
	case map[string]any, []any:
		b, _ := json.Marshal(v)
		return string(b), true
	}
	return text(v), true
}

// compileFilter turns a label filter into a test. A value that won't convert to a number,
// duration or size keeps the line, marked with __error__ LabelFilterErr, as Loki does.
func compileFilter(f lqFilter) func(c *lineCtx) bool {
	switch x := f.(type) {
	case *lqFilterOp:
		l, r := compileFilter(x.L), compileFilter(x.R)
		if x.Op == "or" {
			return func(c *lineCtx) bool { return l(c) || r(c) }
		}
		return func(c *lineCtx) bool { return l(c) && r(c) }
	case *lqFilterCmp:
		if x.Kind == "string" {
			return func(c *lineCtx) bool { return x.Matches(c.labels[x.Name]) }
		}
		return func(c *lineCtx) bool {
			raw, ok := c.labels[x.Name]
			if !ok {
				return false
			}
			var v float64
			var err error
			switch x.Kind {
			case "duration":
				var d time.Duration
				d, err = parseLokiDuration(raw)
				v = d.Seconds()
			case "bytes":
				v, err = parseBytes(raw)
			default:
				v, err = strconv.ParseFloat(strings.TrimSpace(raw), 64)
			}
			if err != nil {
				setErr(c, "LabelFilterErr")
				return true
			}
			res, _ := binaryValue(x.Op, v, x.Num, true)
			return res == 1
		}
	}
	return func(*lineCtx) bool { return true }
}

// unwrapper turns an unwrap stage into the value it takes from a line.
func unwrapper(u *lqUnwrap) func(c *lineCtx) (float64, bool, string) {
	filters := make([]func(*lineCtx) bool, len(u.Filters))
	for i, f := range u.Filters {
		filters[i] = compileFilter(f)
	}
	return func(c *lineCtx) (float64, bool, string) {
		raw := strings.TrimSpace(c.labels[u.Label])
		var v float64
		var err error
		switch u.Conv {
		case "duration", "duration_seconds":
			var d time.Duration
			d, err = parseLokiDuration(raw)
			v = d.Seconds()
		case "bytes":
			v, err = parseBytes(raw)
		default:
			v, err = strconv.ParseFloat(raw, 64)
		}
		delete(c.labels, u.Label) // the value isn't a label of the series any more, as in Loki
		if err != nil {
			return 0, false, "SampleExtractionErr"
		}
		for _, f := range filters {
			if !f(c) {
				return v, false, "" // filtered out after unwrapping
			}
		}
		return v, true, ""
	}
}

// ---- evaluating

// A queryResult is what a query gives: lines, series, or a number.
type queryResult struct {
	Kind   string         `json:"kind"` // "lines", "series" or "scalar"
	Lines  []foundLine    `json:"lines,omitempty"`
	Series []metricSeries `json:"series,omitempty"`
	Scalar *float64       `json:"value,omitempty"`
	Stats  queryStats     `json:"stats"`
}

// queryLimits bound what one query may cost.
const (
	maxQueryLines  = 5000
	maxQuerySeries = 1000
	maxQueryRange  = 31 * 24 * time.Hour
	queryTimeout   = time.Minute
)

// runQuery is a query over [from, to): limit lines (newest first unless forward) for a log
// query, or a metric expression evaluated every step. see says which streams the caller may read;
// see and history must be safe to call from several goroutines, as long queries run in parts
// (logcache.go).
type runQuery struct {
	ls       *logStore
	see      func(*logStream) bool
	history  func(ms []lqMatcher) moreLines // numeric history matching a selector, for range functions; nil for none
	who      string                         // whose permissions see stands for (Server.seeKey), for the results cache; "" = don't cache
	peerAs   string                         // cluster mode: who other query members run its parts for (Server.peerAs); "" = all here
	from, to int64
	step     int64
	limit    int
	forward  bool
	stats    queryStats
	feeds    map[string]bool // the log feeds the query read, for the results cache
	memo     *rangeMemo      // a part of a split query: the range functions' results over its run of parts (logcache.go)
}

func (q *runQuery) streams(ms []lqMatcher) []*logStream {
	match := selectorMatch(ms)
	out := q.ls.streamsWhere(func(l map[string]string) bool { return match(l) })
	out = slices.DeleteFunc(out, func(s *logStream) bool { return !q.see(s) })
	if q.feeds == nil {
		q.feeds = map[string]bool{}
	}
	for _, s := range out {
		q.feeds[s.feed] = true
	}
	return out
}

func (q *runQuery) add(st queryStats) { q.stats.add(st) }

// add adds what another read (a part, a source) read, and how it used the newest parts' counts.
func (st *queryStats) add(o queryStats) {
	st.Streams += o.Streams
	st.Lines += o.Lines
	st.Matched += o.Matched
	st.Bytes += o.Bytes
	st.RecentHits += o.RecentHits
	st.RecentMisses += o.RecentMisses
}

// run evaluates a parsed query.
func (q *runQuery) run(ctx context.Context, e lqExpr) (*queryResult, error) {
	start := time.Now()
	_, isLog := e.(*lqLogExpr)
	if isLog && time.Duration(q.to-q.from) > maxQueryRange || time.Duration(q.to-q.from) > 400*24*time.Hour {
		return nil, errors.New("a log query covers at most 31 days, a metric query 400")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	var res *queryResult
	if le, ok := e.(*lqLogExpr); ok {
		if _, err := compilePipeline(le.Pipeline); err != nil {
			return nil, err
		}
		lines, err := q.splitLines(ctx, le)
		if err != nil {
			return nil, err
		}
		res = &queryResult{Kind: "lines", Lines: lines}
	} else {
		at := steps(q.from, q.to, q.step)
		v, err := q.evalSplit(ctx, e, at)
		if err != nil {
			return nil, err
		}
		res = v
	}
	q.stats.Millis = time.Since(start).Milliseconds()
	res.Stats = q.stats
	q.ls.queries.Add(1)
	q.ls.queryMs.Add(q.stats.Millis)
	return res, nil
}

func (q *runQuery) eval(ctx context.Context, e lqExpr, at []int64) (*queryResult, error) {
	switch x := e.(type) {
	case *lqNumber:
		v := x.Val
		return &queryResult{Kind: "scalar", Scalar: &v}, nil
	case *lqVectorLit:
		s := metricSeries{Labels: map[string]string{}}
		for _, t := range at {
			s.Points = append(s.Points, metricPoint{t, x.Val})
		}
		return &queryResult{Kind: "series", Series: []metricSeries{s}}, nil
	case *lqRangeAgg:
		return q.evalRange(ctx, x, at, nil)
	case *lqVectorAgg:
		var in *queryResult
		var err error
		ra, ok := x.Inner.(*lqRangeAgg)
		if ok && ra.Grouping == nil && x.Op == "sum" && ra.Unwrap == nil && sumOfGroups[ra.Op] && (x.Grouping == nil || !x.Grouping.Without) {
			// the sum of each stream's count (or rate) is the count of the group's lines (all of them, without by):
			// count them by group right away, so many streams aren't many series (nor over maxQuerySeries)
			grouped := *ra
			grouped.Grouping = cmp.Or(x.Grouping, &lqGrouping{})
			in, err = q.evalRange(ctx, &grouped, at, nil)
		} else if ok && ra.Grouping == nil && x.Grouping != nil && !x.Grouping.Without {
			in, err = q.evalRange(ctx, ra, at, x.Grouping.Labels) // sum by (check) (count_over_time(…)): check stays
		} else {
			in, err = q.eval(ctx, x.Inner, at)
		}
		if err != nil {
			return nil, err
		}
		if in.Kind != "series" {
			return nil, fmt.Errorf("%s needs series, not a number", x.Op)
		}
		var by []string
		without := false
		if x.Grouping != nil {
			by, without = x.Grouping.Labels, x.Grouping.Without
		}
		return &queryResult{Kind: "series", Series: vectorAggregate(x.Op, in.Series, by, without, x.Param)}, nil
	case *lqBinOp:
		l, err := q.eval(ctx, x.L, at)
		if err != nil {
			return nil, err
		}
		r, err := q.eval(ctx, x.R, at)
		if err != nil {
			return nil, err
		}
		switch {
		case l.Kind == "scalar" && r.Kind == "scalar":
			v, ok := binaryValue(x.Op, *l.Scalar, *r.Scalar, x.Bool)
			if !ok {
				return &queryResult{Kind: "series"}, nil
			}
			return &queryResult{Kind: "scalar", Scalar: &v}, nil
		case r.Kind == "scalar":
			return &queryResult{Kind: "series", Series: binaryScalar(x.Op, l.Series, *r.Scalar, false, x.Bool)}, nil
		case l.Kind == "scalar":
			return &queryResult{Kind: "series", Series: binaryScalar(x.Op, r.Series, *l.Scalar, true, x.Bool)}, nil
		}
		return &queryResult{Kind: "series", Series: binaryMatched(x, l.Series, r.Series)}, nil
	case *lqLabelReplace:
		in, err := q.eval(ctx, x.Inner, at)
		if err != nil {
			return nil, err
		}
		for i, s := range in.Series {
			src := s.Labels[x.Src]
			if m := x.Re.FindStringSubmatchIndex(src); m != nil {
				labels := maps.Clone(s.Labels)
				v := string(x.Re.ExpandString(nil, x.Repl, src, m))
				if v == "" {
					delete(labels, x.Dst)
				} else {
					labels[x.Dst] = v
				}
				in.Series[i].Labels = labels
			}
		}
		return in, nil
	case *lqLogExpr:
		return nil, errors.New("a log query can't be part of a metric expression: wrap it in a range function, like count_over_time(…[5m])")
	}
	return nil, fmt.Errorf("can't run %s yet", e)
}

// sumOfGroups are the range functions whose sum over series is the function of their lines together.
var sumOfGroups = map[string]bool{"count_over_time": true, "rate": true, "bytes_over_time": true, "bytes_rate": true}

// evalRange evaluates a range function. Its lines' fields (history columns, stored fields) aren't labels of its
// series unless it groups by them, or keep names them: what the aggregation around it groups by.
func (q *runQuery) evalRange(ctx context.Context, x *lqRangeAgg, at []int64, keep []string) (*queryResult, error) {
	rq := rangeQuery{fn: x.Op, rng: int64(x.Range), offset: int64(x.Offset), param: x.Param, keep: keep, pre: leadingFilters(x.Log.Pipeline)}
	if x.Op == "rate_counter" {
		rq.fn = "rate" // shortcut: rate over a counter's resets isn't modeled; it's the rate of the values' sum
	}
	if x.Unwrap != nil {
		rq.unwrap = unwrapper(x.Unwrap)
	}
	if x.Grouping != nil {
		rq.by, rq.without, rq.grouped = x.Grouping.Labels, x.Grouping.Without, true
	}
	if q.who != "" {
		rq.recent = q.who + "\x00" + x.String() + "\x00" + strings.Join(keep, "\x00")
	}
	var more moreLines
	if q.history != nil {
		more = q.history(x.Log.Matchers)
		if all := more; x.Unwrap == nil { // a log module's history rows are its figures, not lines: only unwrap reads them
			more = func(from, to int64, emit func(c *lineCtx) bool) error {
				return all(from, to, func(c *lineCtx) bool { return q.ls.spec(c.labels["module"]) != nil || emit(c) })
			}
		}
	}
	streams := q.streams(x.Log.Matchers)
	var series []metricSeries
	var st queryStats
	var err error
	if m := q.memo; m != nil { // all the run's steps, read once by the first of its parts to get here
		var ran bool
		series, st, ran, err = m.get(x.String()+"\x00"+strings.Join(keep, "\x00"), func() ([]metricSeries, queryStats, error) {
			return q.ls.queryRange(ctx, streams, m.at, x.Log.Pipeline, rq, more)
		})
		if !ran {
			st = queryStats{}
		}
		series = seriesIn(series, at[0], at[len(at)-1])
	} else {
		series, st, err = q.ls.queryRange(ctx, streams, at, x.Log.Pipeline, rq, more)
	}
	if err != nil {
		return nil, err
	}
	q.add(st)
	if len(series) > maxQuerySeries {
		return nil, fmt.Errorf("the query gives %d series, over %d: group them with sum by (…)", len(series), maxQuerySeries)
	}
	return &queryResult{Kind: "series", Series: series}, nil
}

// binaryMatched applies a binary operation between two sets of series, pairing them on all
// labels, on (…) or ignoring (…), one to one, or many to one with group_left / group_right.
func binaryMatched(x *lqBinOp, left, right []metricSeries) []metricSeries {
	if x.Match == nil && x.Op != "and" && x.Op != "or" && x.Op != "unless" {
		return binaryVectors(x.Op, left, right, x.Bool)
	}
	key := func(l map[string]string) string {
		if x.Match == nil {
			return labelKey(l)
		}
		sel := map[string]string{}
		for k, v := range l {
			if slices.Contains(x.Match.Labels, k) == x.Match.On {
				sel[k] = v
			}
		}
		return labelKey(sel)
	}
	switch x.Op {
	case "and", "unless":
		keys := map[string]bool{}
		for _, r := range right {
			keys[key(r.Labels)] = true
		}
		var out []metricSeries
		for _, l := range left {
			if keys[key(l.Labels)] == (x.Op == "and") {
				out = append(out, l)
			}
		}
		return out
	case "or":
		keys := map[string]bool{}
		for _, l := range left {
			keys[key(l.Labels)] = true
		}
		out := slices.Clone(left)
		for _, r := range right {
			if !keys[key(r.Labels)] {
				out = append(out, r)
			}
		}
		return out
	}
	many, one, swapped := left, right, false
	if x.Match.Group == "group_right" {
		many, one, swapped = right, left, true
	}
	ones := map[string]metricSeries{}
	for _, s := range one {
		ones[key(s.Labels)] = s
	}
	var out []metricSeries
	for _, m := range many {
		o, ok := ones[key(m.Labels)]
		if !ok {
			continue
		}
		ov := map[int64]float64{}
		for _, p := range o.Points {
			ov[p.T] = p.V
		}
		labels := maps.Clone(m.Labels)
		if x.Match.Group == "" && x.Match.On { // one to one on (…): the result has just those labels
			labels = map[string]string{}
			for _, k := range x.Match.Labels {
				if v, ok := m.Labels[k]; ok {
					labels[k] = v
				}
			}
		}
		for _, k := range x.Match.Include {
			if v, ok := o.Labels[k]; ok {
				labels[k] = v
			}
		}
		res := metricSeries{Labels: labels}
		for _, p := range m.Points {
			b, ok := ov[p.T]
			if !ok {
				continue
			}
			a := p.V
			if swapped {
				a, b = b, a
			}
			if v, ok := binaryValue(x.Op, a, b, x.Bool); ok {
				if !x.Bool && isComparison(x.Op) {
					v = p.V
				}
				res.Points = append(res.Points, metricPoint{p.T, v})
			}
		}
		if len(res.Points) > 0 {
			out = append(out, res)
		}
	}
	return out
}
