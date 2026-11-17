package unidash

// LogQL subset parser (Loki-compatible syntax): lexer, recursive-descent parser, AST with a canonical,
// re-parseable String() on every node, and parse-time validation. Execution type-switches on these nodes.

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"text/template/parse"
	"time"
	"unicode"
	"unicode/utf8"
)

// ---- AST ----

// lqExpr is a parsed query: *lqLogExpr (a log query) or a metric expression
// (*lqRangeAgg, *lqVectorAgg, *lqBinOp, *lqNumber, *lqVectorLit, *lqLabelReplace).
type lqExpr interface{ String() string }

// lqStage is one pipeline stage: *lqLineFilter, *lqParserStage, *lqFilterOp, *lqFilterCmp,
// *lqLineFormat, *lqLabelFormat, *lqKeepDrop or *lqDecolorize.
type lqStage interface{ String() string }

// lqFilter is a label filter expression: *lqFilterOp or *lqFilterCmp.
type lqFilter interface{ String() string }

// lqLogExpr is a log query: the stream selector, then the stages each line goes through in order.
type lqLogExpr struct {
	Matchers []lqMatcher
	Pipeline []lqStage
}

// lqMatcher tests one label. Op is =, !=, =~ or !~ (Re is the fully anchored regexp for =~ and !~).
// In keep/drop an empty Op means "this label, whatever its value".
type lqMatcher struct {
	Name, Op, Value string
	Re              *regexp.Regexp
}

// lqLineFilter filters lines by content. Op is |= (contains), != (does not contain), |~ / !~ (unanchored
// regexp) or |> / !> (pattern). Values are or-ed: a positive filter keeps a line matching any of them, a negative
// one drops it. Res holds the compiled regexp for each value of the ~ and > ops.
type lqLineFilter struct {
	Op     string
	Values []string
	Res    []*regexp.Regexp
}

// lqParserStage extracts labels from the line. Kind is json, logfmt, regexp, pattern or unpack.
type lqParserStage struct {
	Kind              string
	Params            []lqExtract    // json/logfmt: extract only these; empty extracts everything
	Strict, KeepEmpty bool           // logfmt --strict / --keep-empty
	Expr              string         // regexp/pattern source text
	Re                *regexp.Regexp // regexp/pattern compiled; its named groups are the labels
}

// lqExtract is one json/logfmt parameter: label Label from Expr. Path is Expr split into keys and
// array indexes for json (`a.b[0]["c d"]` -> a, b, 0, c d), or the single key for logfmt.
type lqExtract struct {
	Label, Expr string
	Path        []string
}

// lqFilterOp joins two label filters with Op "and" or "or".
type lqFilterOp struct {
	Op   string
	L, R lqFilter
}

// lqFilterCmp compares a label with a value. Kind "string" uses the embedded matcher (=, !=, =~, !~);
// kinds "number", "duration" (Num in seconds) and "bytes" compare Num with ==, !=, >, >=, <, <=,
// and Value keeps the literal as written.
type lqFilterCmp struct {
	lqMatcher
	Kind string
	Num  float64
}

// lqLineFormat replaces the line with Tmpl (text/template syntax, validated) rendered over the labels.
type lqLineFormat struct{ Tmpl string }

// lqLabelFormat renames labels (dst=src) or sets them from templates (dst="{{...}}").
type lqLabelFormat struct{ Items []lqLabelFmt }

// lqLabelFmt is one label_format item: Dst from label Src, or from template Src when Tmpl.
type lqLabelFmt struct {
	Dst, Src string
	Tmpl     bool
}

// lqKeepDrop keeps (or with Drop, removes) the labels matching any of Labels.
type lqKeepDrop struct {
	Drop   bool
	Labels []lqMatcher
}

// lqDecolorize strips ANSI color codes from the line.
type lqDecolorize struct{}

// lqUnwrap takes a range aggregation's sample values from label Label, converted by Conv ("" plain number,
// "duration"/"duration_seconds" to seconds, "bytes" to bytes); Filters then run on the samples' labels.
type lqUnwrap struct {
	Label, Conv string
	Filters     []lqFilter
}

// lqRangeAgg aggregates each stream's lines (or unwrapped values) over the Range window ending Offset before
// each step. Param is quantile_over_time's φ. Grouping (allowed only with unwrap) merges streams by labels.
type lqRangeAgg struct {
	Op       string
	Param    float64
	Log      *lqLogExpr
	Unwrap   *lqUnwrap
	Range    time.Duration
	Offset   time.Duration
	Grouping *lqGrouping
}

// lqGrouping is by (Labels), or without (Labels) when Without.
type lqGrouping struct {
	Without bool
	Labels  []string
}

// lqVectorAgg aggregates the series at each step: sum, avg, min, max, count, stddev, stdvar,
// topk/bottomk (Param is k), sort, sort_desc.
type lqVectorAgg struct {
	Op       string
	Param    float64
	Grouping *lqGrouping
	Inner    lqExpr
}

// lqBinOp is L Op R: arithmetic (+ - * / % ^), comparison (== != > >= < <=; Bool returns 0/1 instead of
// filtering) or set (and, or, unless). Match is the on/ignoring clause, or nil to match on all labels.
type lqBinOp struct {
	Op    string
	Bool  bool
	Match *lqVecMatch
	L, R  lqExpr
}

// lqVecMatch says how series pair up in a binary operation.
type lqVecMatch struct {
	On      bool // on: match only Labels; ignoring: match all but Labels
	Labels  []string
	Group   string   // "", "group_left" or "group_right" (many-to-one)
	Include []string // labels copied over from the "one" side
}

// lqNumber is a number literal (a scalar).
type lqNumber struct{ Val float64 }

// lqVectorLit is vector(n): one series with no labels and the value n.
type lqVectorLit struct{ Val float64 }

// lqLabelReplace is label_replace(Inner, Dst, Repl, Src, Regex): where Src fully matches Re, Dst = Repl with $1… expanded.
type lqLabelReplace struct {
	Inner                 lqExpr
	Dst, Repl, Src, Regex string
	Re                    *regexp.Regexp
}

// Matches reports whether label value v passes the matcher (always true for a bare keep/drop name).
func (m lqMatcher) Matches(v string) bool {
	switch m.Op {
	case "=":
		return v == m.Value
	case "!=":
		return v != m.Value
	case "=~":
		return m.Re.MatchString(v)
	case "!~":
		return !m.Re.MatchString(v)
	}
	return true
}

// ---- canonical printing ----

func (e *lqLogExpr) String() string {
	ms := make([]string, len(e.Matchers))
	for i, m := range e.Matchers {
		ms[i] = m.String()
	}
	s := "{" + strings.Join(ms, ", ") + "}"
	for _, st := range e.Pipeline {
		if _, ok := st.(*lqLineFilter); ok {
			s += " " + st.String()
		} else {
			s += " | " + st.String()
		}
	}
	return s
}

func (m lqMatcher) String() string {
	if m.Op == "" {
		return m.Name
	}
	return m.Name + m.Op + lqQuote(m.Value)
}

func (f *lqLineFilter) String() string {
	vs := make([]string, len(f.Values))
	for i, v := range f.Values {
		vs[i] = lqQuote(v)
	}
	return f.Op + " " + strings.Join(vs, " or ")
}

func (s *lqParserStage) String() string {
	out := s.Kind
	if s.Strict {
		out += " --strict"
	}
	if s.KeepEmpty {
		out += " --keep-empty"
	}
	if s.Kind == "regexp" || s.Kind == "pattern" {
		out += " " + lqQuote(s.Expr)
	}
	for i, x := range s.Params {
		if i == 0 {
			out += " "
		} else {
			out += ", "
		}
		out += x.String()
	}
	return out
}

func (x lqExtract) String() string {
	if x.Expr == x.Label {
		return x.Label
	}
	return x.Label + "=" + lqQuote(x.Expr)
}

func (f *lqFilterOp) String() string {
	side := func(c lqFilter) string {
		if o, ok := c.(*lqFilterOp); ok && o.Op == "or" && f.Op == "and" {
			return "(" + o.String() + ")"
		}
		return c.String()
	}
	return side(f.L) + " " + f.Op + " " + side(f.R)
}

func (f *lqFilterCmp) String() string {
	if f.Kind == "string" {
		return f.lqMatcher.String()
	}
	return f.Name + " " + f.Op + " " + f.Value
}

func (f *lqLineFormat) String() string { return "line_format " + lqQuote(f.Tmpl) }

func (f *lqLabelFormat) String() string {
	parts := make([]string, len(f.Items))
	for i, it := range f.Items {
		if it.Tmpl {
			parts[i] = it.Dst + "=" + lqQuote(it.Src)
		} else {
			parts[i] = it.Dst + "=" + it.Src
		}
	}
	return "label_format " + strings.Join(parts, ", ")
}

func (k *lqKeepDrop) String() string {
	parts := make([]string, len(k.Labels))
	for i, m := range k.Labels {
		parts[i] = m.String()
	}
	if k.Drop {
		return "drop " + strings.Join(parts, ", ")
	}
	return "keep " + strings.Join(parts, ", ")
}

func (*lqDecolorize) String() string { return "decolorize" }

func (u *lqUnwrap) String() string {
	s := "| unwrap " + u.Label
	if u.Conv != "" {
		s = "| unwrap " + u.Conv + "(" + u.Label + ")"
	}
	for _, f := range u.Filters {
		s += " | " + f.String()
	}
	return s
}

func (r *lqRangeAgg) String() string {
	s := r.Op + "("
	if r.Op == "quantile_over_time" {
		s += lqFmtNum(r.Param) + ", "
	}
	s += r.Log.String()
	if r.Unwrap != nil {
		s += " " + r.Unwrap.String()
	}
	if len(r.Log.Pipeline) > 0 || r.Unwrap != nil {
		s += " "
	}
	s += "[" + lqFmtDur(r.Range) + "]"
	if r.Offset != 0 {
		s += " offset " + lqFmtDur(r.Offset)
	}
	s += ")"
	if r.Grouping != nil {
		s += " " + r.Grouping.String()
	}
	return s
}

func (g *lqGrouping) String() string {
	kw := "by"
	if g.Without {
		kw = "without"
	}
	return kw + " (" + strings.Join(g.Labels, ", ") + ")"
}

func (v *lqVectorAgg) String() string {
	s := v.Op
	if v.Grouping != nil {
		s += " " + v.Grouping.String() + " "
	}
	s += "("
	if v.Op == "topk" || v.Op == "bottomk" {
		s += lqFmtNum(v.Param) + ", "
	}
	return s + v.Inner.String() + ")"
}

func (b *lqBinOp) String() string {
	op := b.Op
	if b.Bool {
		op += " bool"
	}
	if b.Match != nil {
		op += " " + b.Match.String()
	}
	return lqSide(b.L, b.Op, false) + " " + op + " " + lqSide(b.R, b.Op, true)
}

// lqSide prints an operand of parent, in parentheses when precedence or associativity needs them.
func lqSide(e lqExpr, parent string, right bool) string {
	c, ok := e.(*lqBinOp)
	if !ok {
		return e.String()
	}
	pp, cp := lqBinPrec[parent], lqBinPrec[c.Op]
	if cp < pp || cp == pp && right != (parent == "^") {
		return "(" + c.String() + ")"
	}
	return c.String()
}

func (m *lqVecMatch) String() string {
	s := "ignoring"
	if m.On {
		s = "on"
	}
	s += " (" + strings.Join(m.Labels, ", ") + ")"
	if m.Group != "" {
		s += " " + m.Group
		if len(m.Include) > 0 {
			s += " (" + strings.Join(m.Include, ", ") + ")"
		}
	}
	return s
}

func (n *lqNumber) String() string    { return lqFmtNum(n.Val) }
func (v *lqVectorLit) String() string { return "vector(" + lqFmtNum(v.Val) + ")" }

func (l *lqLabelReplace) String() string {
	return "label_replace(" + l.Inner.String() + ", " + lqQuote(l.Dst) + ", " + lqQuote(l.Repl) + ", " +
		lqQuote(l.Src) + ", " + lqQuote(l.Regex) + ")"
}

// lqQuote quotes s, as a raw `string` when that reads better (backslashes or quotes, e.g. regexps).
func lqQuote(s string) string {
	if strings.ContainsAny(s, `\"`) && !strings.Contains(s, "\t") && strconv.CanBackquote(s) {
		return "`" + s + "`"
	}
	return strconv.Quote(s)
}

func lqFmtNum(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// lqFmtDur prints d like Go but without zero tails: 5m, 1h30m, 1.5s, 24h.
func lqFmtDur(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

// ---- values ----

var lqDurUnits = map[string]time.Duration{
	"ns": time.Nanosecond, "us": time.Microsecond, "µs": time.Microsecond, "μs": time.Microsecond,
	"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour,
	"d": 24 * time.Hour, "w": 7 * 24 * time.Hour, "y": 365 * 24 * time.Hour,
}

var lqByteUnits = map[string]float64{
	"b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12, "pb": 1e15, "eb": 1e18,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40, "pib": 1 << 50, "eib": 1 << 60,
}

// lqParseDuration parses Loki durations: one or more number+unit parts (1h30m, 1.5s, 250ms, 2d, 1w, 1y).
func lqParseDuration(s string) (time.Duration, bool) {
	isNum := func(r rune) bool { return r >= '0' && r <= '9' || r == '.' }
	var total float64
	parts := 0
	for s != "" {
		i := strings.IndexFunc(s, func(r rune) bool { return !isNum(r) })
		if i <= 0 {
			return 0, false
		}
		j := strings.IndexFunc(s[i:], isNum)
		if j < 0 {
			j = len(s) - i
		}
		n, err := strconv.ParseFloat(s[:i], 64)
		unit, ok := lqDurUnits[s[i:i+j]]
		if err != nil || !ok {
			return 0, false
		}
		total += n * float64(unit)
		s = s[i+j:]
		parts++
	}
	return time.Duration(math.Round(total)), parts > 0 && total <= math.MaxInt64
}

// lqParseBytes parses byte sizes like 20KB (1000s) or 1.5MiB (1024s), units case-insensitive.
func lqParseBytes(s string) (float64, bool) {
	i := strings.IndexFunc(s, unicode.IsLetter)
	if i <= 0 {
		return 0, false
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	u, ok := lqByteUnits[strings.ToLower(s[i:])]
	return n * u, err == nil && ok
}

// ---- lexer ----

const (
	lqEOF = iota
	lqIdent
	lqStr
	lqNum
	lqDur
	lqBytes
	lqFlag
	lqPunct
)

var lqKindNames = map[int]string{lqNum: "number", lqDur: "duration", lqBytes: "bytes"}

type lqTok struct {
	kind int
	val  string // identifier, unquoted string, number text, flag or punctuation
	pos  int    // byte offset in the query
}

// Two-character operators first, so the longest match wins.
var lqPuncts = []string{"|=", "|~", "|>", "!=", "!~", "!>", "=~", "==", ">=", "<=",
	"|", "=", ">", "<", "{", "}", "(", ")", "[", "]", ",", "+", "-", "*", "/", "%", "^"}

func lqIsLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' }
func lqIsDigit(c byte) bool  { return c >= '0' && c <= '9' }

func (p *lqParser) lex() {
	s := p.src
	for i := 0; i < len(s); {
		c, start := s[i], i
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '"':
			for i++; i < len(s) && s[i] != '"' && s[i] != '\n'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
			if i >= len(s) || s[i] != '"' {
				p.fail(start, "unterminated string")
			}
			i++
			lit := s[start:i]
			v, err := strconv.Unquote(lit)
			if err != nil && json.Unmarshal([]byte(lit), &v) != nil {
				p.fail(start, "invalid escape in string %s", lit)
			}
			p.toks = append(p.toks, lqTok{lqStr, v, start})
		case c == '`':
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				p.fail(start, "unterminated raw string")
			}
			p.toks = append(p.toks, lqTok{lqStr, s[i+1 : i+1+j], start})
			i += j + 2
		case lqIsLetter(c):
			for i < len(s) && (lqIsLetter(s[i]) || lqIsDigit(s[i])) {
				i++
			}
			p.toks = append(p.toks, lqTok{lqIdent, s[start:i], start})
		case lqIsDigit(c) || c == '.' && i+1 < len(s) && lqIsDigit(s[i+1]):
			// A number with any unit suffix (5m, 1h30m, 20KB, 1e+06), classified as a whole.
			for i < len(s) {
				r, w := utf8.DecodeRuneInString(s[i:])
				exp := (r == '+' || r == '-') && (s[i-1] == 'e' || s[i-1] == 'E') && i+1 < len(s) && lqIsDigit(s[i+1])
				if !exp && r != '.' && !unicode.IsLetter(r) && !lqIsDigit(s[i]) {
					break
				}
				i += w
			}
			text, kind := s[start:i], lqNum
			if _, err := strconv.ParseFloat(text, 64); err != nil {
				if _, ok := lqParseDuration(text); ok {
					kind = lqDur
				} else if _, ok := lqParseBytes(text); ok {
					kind = lqBytes
				} else {
					p.fail(start, "invalid number or unit %q", text)
				}
			}
			p.toks = append(p.toks, lqTok{kind, text, start})
		case strings.HasPrefix(s[i:], "--") && i+2 < len(s) && lqIsLetter(s[i+2]):
			for i += 2; i < len(s) && (lqIsLetter(s[i]) || s[i] == '-'); i++ {
			}
			p.toks = append(p.toks, lqTok{lqFlag, s[start:i], start})
		default:
			for _, op := range lqPuncts {
				if strings.HasPrefix(s[i:], op) {
					p.toks = append(p.toks, lqTok{lqPunct, op, start})
					i += len(op)
					break
				}
			}
			if i == start {
				r, _ := utf8.DecodeRuneInString(s[i:])
				p.fail(start, "unexpected character %q", r)
			}
		}
	}
	p.toks = append(p.toks, lqTok{kind: lqEOF, pos: len(s)})
}

// ---- parser ----

type lqParser struct {
	src   string
	toks  []lqTok
	i     int
	depth int
}

type lqFail struct{ err error }

const lqNeedMetric = "binary operations need metric expressions; wrap the log query in a range aggregation like count_over_time({...}[5m])"

var (
	lqLabelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	lqCapture   = regexp.MustCompile(`<(_|[a-zA-Z_][a-zA-Z0-9_]*)>`)
	lqBinPrec   = map[string]int{"or": 1, "and": 2, "unless": 2, "==": 3, "!=": 3, ">": 3, ">=": 3, "<": 3, "<=": 3,
		"+": 4, "-": 4, "*": 5, "/": 5, "%": 5, "^": 6}
	lqLineOps  = map[string]bool{"|=": true, "!=": true, "|~": true, "!~": true, "|>": true, "!>": true}
	lqCmpOps   = map[string]bool{"=": true, "==": true, "!=": true, "=~": true, "!~": true, ">": true, ">=": true, "<": true, "<=": true}
	lqStrOps   = map[string]bool{"=": true, "!=": true, "=~": true, "!~": true}
	lqStageKws = map[string]bool{"json": true, "logfmt": true, "regexp": true, "pattern": true, "unpack": true,
		"decolorize": true, "line_format": true, "label_format": true, "keep": true, "drop": true, "unwrap": true}
	// 1: never unwrapped, 2: unwrap optional, 3: unwrap required.
	lqRangeOps = map[string]int{"count_over_time": 1, "bytes_over_time": 1, "bytes_rate": 1,
		"rate": 2, "absent_over_time": 2, "present_over_time": 2,
		"rate_counter": 3, "sum_over_time": 3, "avg_over_time": 3, "min_over_time": 3, "max_over_time": 3,
		"stddev_over_time": 3, "stdvar_over_time": 3, "quantile_over_time": 3, "first_over_time": 3, "last_over_time": 3}
	lqVectorOps = map[string]bool{"sum": true, "avg": true, "min": true, "max": true, "count": true, "stddev": true,
		"stdvar": true, "topk": true, "bottomk": true, "sort": true, "sort_desc": true}
)

// parseLogQL parses a LogQL query into a log query (*lqLogExpr) or a metric expression.
// Errors read like `parse error at 1:17: expected "}" or ",", got "|"`.
func parseLogQL(q string) (e lqExpr, err error) {
	p := &lqParser{src: q}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(lqFail)
			if !ok {
				panic(r)
			}
			e, err = nil, f.err
		}
	}()
	p.lex()
	e = p.binExpr(0)
	if t := p.peek(); t.kind != lqEOF {
		if _, ok := e.(*lqLogExpr); ok && p.is("[") {
			p.fail(t.pos, "a range like [5m] only goes inside a range aggregation, like count_over_time({...}[5m])")
		}
		p.expected("end of query")
	}
	return e, nil
}

func (p *lqParser) fail(pos int, format string, args ...any) {
	line := 1 + strings.Count(p.src[:pos], "\n")
	col := 1 + utf8.RuneCountInString(p.src[strings.LastIndexByte(p.src[:pos], '\n')+1:pos])
	panic(lqFail{fmt.Errorf("parse error at %d:%d: %s", line, col, fmt.Sprintf(format, args...))})
}

func (p *lqParser) peek() lqTok { return p.toks[p.i] }

func (p *lqParser) at(n int) lqTok {
	if p.i+n < len(p.toks) {
		return p.toks[p.i+n]
	}
	return p.toks[len(p.toks)-1]
}

func (p *lqParser) next() lqTok {
	t := p.toks[p.i]
	if t.kind != lqEOF {
		p.i++
	}
	return t
}

func (p *lqParser) isAt(n int, v string) bool {
	t := p.at(n)
	return (t.kind == lqPunct || t.kind == lqIdent) && t.val == v
}

func (p *lqParser) is(v string) bool { return p.isAt(0, v) }
func (p *lqParser) isCmpAt(n int) bool {
	t := p.at(n)
	return t.kind == lqPunct && lqCmpOps[t.val]
}

func (p *lqParser) accept(v string) bool {
	if p.is(v) {
		p.next()
		return true
	}
	return false
}

func (p *lqParser) expected(what string) {
	t := p.peek()
	got := strconv.Quote(t.val)
	switch t.kind {
	case lqEOF:
		got = "end of query"
	case lqStr:
		got = "string " + lqQuote(t.val)
	}
	p.fail(t.pos, "expected %s, got %s", what, got)
}

func (p *lqParser) expect(vs ...string) lqTok {
	for _, v := range vs {
		if p.is(v) {
			return p.next()
		}
	}
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = strconv.Quote(v)
	}
	p.expected(strings.Join(q, " or "))
	return lqTok{}
}

func (p *lqParser) ident() string {
	if p.peek().kind != lqIdent {
		p.expected("a label name")
	}
	return p.next().val
}

func (p *lqParser) str() lqTok {
	if p.peek().kind != lqStr {
		p.expected("a string")
	}
	return p.next()
}

func (p *lqParser) number() float64 {
	sign := 1.0
	if (p.is("-") || p.is("+")) && p.at(1).kind == lqNum {
		if p.next().val == "-" {
			sign = -1
		}
	}
	if p.peek().kind != lqNum {
		p.expected("a number")
	}
	v, _ := strconv.ParseFloat(p.next().val, 64)
	return sign * v
}

func (p *lqParser) duration() time.Duration {
	if p.peek().kind != lqDur {
		p.expected("a duration like 5m")
	}
	d, _ := lqParseDuration(p.next().val)
	return d
}

// enter guards against stack exhaustion from deeply nested queries; queries come from users.
func (p *lqParser) enter() {
	if p.depth++; p.depth > 200 {
		p.fail(p.peek().pos, "query is nested too deeply")
	}
}

func (p *lqParser) leave() { p.depth-- }

func lqIsScalar(e lqExpr) bool {
	switch e := e.(type) {
	case *lqNumber:
		return true
	case *lqBinOp:
		return lqIsScalar(e.L) && lqIsScalar(e.R)
	}
	return false
}

// binExpr parses operators by precedence climbing: or < and/unless < comparisons < + - < * / % < ^ (right-assoc).
func (p *lqParser) binExpr(minPrec int) lqExpr {
	p.enter()
	defer p.leave()
	l := p.primary()
	for {
		t := p.peek()
		prec, ok := lqBinPrec[t.val]
		if !ok || prec < minPrec || t.kind != lqPunct && t.kind != lqIdent {
			return l
		}
		p.next()
		if _, isLog := l.(*lqLogExpr); isLog {
			p.fail(t.pos, lqNeedMetric)
		}
		b := &lqBinOp{Op: t.val, L: l}
		if p.is("bool") {
			if prec != 3 {
				p.fail(p.peek().pos, "bool is only allowed with comparison operators")
			}
			p.next()
			b.Bool = true
		}
		if p.is("on") || p.is("ignoring") {
			b.Match = &lqVecMatch{On: p.next().val == "on", Labels: p.labelList()}
			if p.is("group_left") || p.is("group_right") {
				if prec <= 2 {
					p.fail(p.peek().pos, "%s is not allowed with %s", p.peek().val, t.val)
				}
				b.Match.Group = p.next().val
				if p.is("(") {
					b.Match.Include = p.labelList()
				}
			}
		}
		next := prec + 1
		if t.val == "^" {
			next = prec
		}
		rpos := p.peek().pos
		b.R = p.binExpr(next)
		if _, isLog := b.R.(*lqLogExpr); isLog {
			p.fail(rpos, lqNeedMetric)
		}
		ls, rs := lqIsScalar(b.L), lqIsScalar(b.R)
		switch {
		case prec <= 2 && (ls || rs):
			p.fail(t.pos, "%s needs metric expressions on both sides, not numbers", t.val)
		case prec == 3 && ls && rs && !b.Bool:
			p.fail(t.pos, "comparing two numbers needs bool, like 1 %s bool 0", t.val)
		case b.Match != nil && (ls || rs):
			p.fail(t.pos, "on/ignoring needs metric expressions on both sides")
		}
		l = b
	}
}

func (p *lqParser) primary() lqExpr {
	t := p.peek()
	switch t.kind {
	case lqPunct:
		switch t.val {
		case "(":
			p.next()
			e := p.binExpr(0)
			p.expect(")")
			return e
		case "{":
			e := p.selector()
			e.Pipeline, _ = p.pipeline(false)
			return e
		case "-", "+":
			return &lqNumber{p.number()}
		}
	case lqNum:
		return &lqNumber{p.number()}
	case lqIdent:
		if _, ok := lqRangeOps[t.val]; ok {
			return p.rangeAgg()
		}
		if lqVectorOps[t.val] {
			return p.vectorAgg()
		}
		switch t.val {
		case "vector":
			p.next()
			p.expect("(")
			v := p.number()
			p.expect(")")
			return &lqVectorLit{v}
		case "label_replace":
			return p.labelReplace()
		}
		if p.isAt(1, "(") {
			p.fail(t.pos, "unknown function %q", t.val)
		}
	}
	p.expected(`a stream selector like {feed="x"}, a function, a number or "("`)
	return nil
}

func (p *lqParser) labelList() []string {
	p.expect("(")
	var ls []string
	for !p.is(")") {
		ls = append(ls, p.ident())
		if !p.accept(",") {
			break
		}
	}
	p.expect(")")
	return ls
}

func (p *lqParser) grouping() *lqGrouping {
	g := &lqGrouping{Without: p.next().val == "without"}
	g.Labels = p.labelList()
	return g
}

func (p *lqParser) rangeDur() time.Duration {
	p.expect("[")
	t := p.peek()
	d := p.duration()
	if d <= 0 {
		p.fail(t.pos, "range must be longer than 0")
	}
	p.expect("]")
	return d
}

func (p *lqParser) rangeAgg() lqExpr {
	name := p.next()
	r := &lqRangeAgg{Op: name.val}
	p.expect("(")
	if r.Op == "quantile_over_time" {
		r.Param = p.number()
		p.expect(",")
	}
	if !p.is("{") {
		p.expected(`a stream selector like {feed="x"}`)
	}
	r.Log = p.selector()
	ranged := p.is("[") // Loki also accepts the range before the pipeline
	if ranged {
		r.Range = p.rangeDur()
	}
	r.Log.Pipeline, r.Unwrap = p.pipeline(true)
	if !ranged {
		if !p.is("[") {
			p.fail(p.peek().pos, "%s needs a range like [5m] after the log query", r.Op)
		}
		r.Range = p.rangeDur()
	}
	if p.accept("offset") {
		r.Offset = p.duration()
	}
	p.expect(")")
	switch need := lqRangeOps[r.Op]; {
	case need == 3 && r.Unwrap == nil:
		p.fail(name.pos, "%s needs | unwrap <label> before the range, like %s({...} | unwrap latency [5m])", r.Op, r.Op)
	case need == 1 && r.Unwrap != nil:
		p.fail(name.pos, "%s does not take unwrap; use sum_over_time, avg_over_time or similar", r.Op)
	}
	if p.is("by") || p.is("without") {
		if r.Unwrap == nil {
			p.fail(p.peek().pos, "by/without after %s is only allowed with unwrap; group in an outer aggregation like sum by (...) (...)", r.Op)
		}
		r.Grouping = p.grouping()
	}
	return r
}

func (p *lqParser) vectorAgg() lqExpr {
	name := p.next()
	v := &lqVectorAgg{Op: name.val}
	if p.is("by") || p.is("without") {
		v.Grouping = p.grouping()
	}
	p.expect("(")
	if v.Op == "topk" || v.Op == "bottomk" {
		t := p.peek()
		v.Param = p.number()
		if v.Param < 1 || v.Param != math.Trunc(v.Param) {
			p.fail(t.pos, "%s needs a positive whole number first, like %s(5, ...)", v.Op, v.Op)
		}
		p.expect(",")
	}
	v.Inner = p.metricArg(v.Op)
	p.expect(")")
	if p.is("by") || p.is("without") {
		if v.Grouping != nil {
			p.fail(p.peek().pos, "%s already has by/without", v.Op)
		}
		v.Grouping = p.grouping()
	}
	return v
}

// metricArg parses a function argument that must be a metric expression, not a log query or a number.
func (p *lqParser) metricArg(fn string) lqExpr {
	t := p.peek()
	e := p.binExpr(0)
	if _, ok := e.(*lqLogExpr); ok {
		p.fail(t.pos, "%s needs a metric expression, not a log query; wrap it like count_over_time({...}[5m])", fn)
	}
	if lqIsScalar(e) {
		p.fail(t.pos, "%s needs a metric expression, not a number", fn)
	}
	return e
}

func (p *lqParser) labelReplace() lqExpr {
	p.next()
	p.expect("(")
	l := &lqLabelReplace{Inner: p.metricArg("label_replace")}
	var args [4]lqTok
	for i := range args {
		p.expect(",")
		args[i] = p.str()
	}
	p.expect(")")
	l.Dst, l.Repl, l.Src, l.Regex = args[0].val, args[1].val, args[2].val, args[3].val
	if !lqLabelName.MatchString(l.Dst) {
		p.fail(args[0].pos, "invalid label name %q", l.Dst)
	}
	l.Re = p.regex(args[3], true)
	return l
}

func (p *lqParser) selector() *lqLogExpr {
	open := p.expect("{")
	e := &lqLogExpr{}
	if p.is("}") {
		p.fail(p.peek().pos, `a stream selector needs at least one matcher, like {feed="desk/logs"}`)
	}
	for {
		name := p.ident()
		op := p.expect("=", "!=", "=~", "!~")
		e.Matchers = append(e.Matchers, p.matcher(name, op.val, p.str()))
		if p.expect("}", ",").val == "}" || p.accept("}") {
			break
		}
	}
	for _, m := range e.Matchers {
		if !m.Matches("") {
			return e
		}
	}
	p.fail(open.pos, `a stream selector needs a matcher that cannot match an empty value, like {feed="desk/logs"}`)
	return nil
}

func (p *lqParser) matcher(name, op string, val lqTok) lqMatcher {
	m := lqMatcher{Name: name, Op: op, Value: val.val}
	if op == "=~" || op == "!~" {
		m.Re = p.regex(val, true)
	}
	return m
}

// regex compiles a string token, fully anchored when anchor is set (label matchers, as in Loki).
func (p *lqParser) regex(t lqTok, anchor bool) *regexp.Regexp {
	re, err := regexp.Compile(t.val)
	if err == nil && anchor {
		re, err = regexp.Compile("^(?:" + t.val + ")$")
	}
	if err != nil {
		p.fail(t.pos, "invalid regexp %s: %v", lqQuote(t.val), err)
	}
	return re
}

// pattern compiles a Loki pattern ("<ip> - <_> <status>") to a regexp anchored at the line start: literals match
// exactly, each capture lazily up to the next literal, a capture at the very end takes the rest of the line.
func (p *lqParser) pattern(t lqTok, needNamed bool) *regexp.Regexp {
	s := t.val
	var b strings.Builder
	b.WriteString(`(?s)^`)
	last, named := 0, 0
	for i, m := range lqCapture.FindAllStringSubmatchIndex(s, -1) {
		if i > 0 && m[0] == last {
			p.fail(t.pos, "pattern %s has two captures in a row; put literal text between them", lqQuote(s))
		}
		b.WriteString(regexp.QuoteMeta(s[last:m[0]]))
		g := ".*?"
		if m[1] == len(s) {
			g = ".*"
		}
		if name := s[m[2]:m[3]]; name == "_" {
			b.WriteString("(?:" + g + ")")
		} else {
			named++
			b.WriteString("(?P<" + name + ">" + g + ")")
		}
		last = m[1]
	}
	b.WriteString(regexp.QuoteMeta(s[last:]))
	if needNamed && named == 0 {
		p.fail(t.pos, "pattern needs at least one named capture, like <status>")
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		p.fail(t.pos, "invalid pattern %s: %v", lqQuote(s), err)
	}
	return re
}

// template checks a line_format/label_format template parses; functions are checked when it runs.
func (p *lqParser) template(t lqTok) {
	tr := parse.New("template")
	tr.Mode = parse.SkipFuncCheck
	if _, err := tr.Parse(t.val, "", "", map[string]*parse.Tree{}); err != nil {
		p.fail(t.pos, "invalid template %s: %v", lqQuote(t.val), err)
	}
}

// jsonPath splits a json parameter expression (a.b[0]["c d"]) into keys and indexes.
func (p *lqParser) jsonPath(t lqTok) []string {
	s := t.val
	bad := func() {
		p.fail(t.pos, "invalid json expression %s; use keys, dots and [index], like servers[0].name", lqQuote(s))
	}
	var path []string
	for i := 0; i < len(s); {
		if s[i] == '[' {
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				bad()
			}
			in := s[i+1 : i+end]
			if k, err := strconv.Unquote(in); err == nil && strings.HasPrefix(in, `"`) {
				path = append(path, k)
			} else if _, err := strconv.Atoi(in); err == nil {
				path = append(path, in)
			} else {
				bad()
			}
			i += end + 1
			continue
		}
		if s[i] == '.' {
			if len(path) == 0 || i+1 >= len(s) {
				bad()
			}
			i++
		}
		j := i
		for j < len(s) && s[j] != '.' && s[j] != '[' {
			j++
		}
		if j == i {
			bad()
		}
		path = append(path, s[i:j])
		i = j
	}
	if len(path) == 0 {
		bad()
	}
	return path
}

// pipeline parses stages until something that isn't one. With allowUnwrap, an unwrap ends the pipeline
// proper and only label filters may follow it (they go into the unwrap).
func (p *lqParser) pipeline(allowUnwrap bool) (stages []lqStage, uw *lqUnwrap) {
	for {
		t := p.peek()
		if t.kind == lqPunct && lqLineOps[t.val] {
			if uw != nil {
				p.fail(t.pos, "only label filters can follow unwrap")
			}
			stages = append(stages, p.lineFilter())
			continue
		}
		if !p.accept("|") {
			return stages, uw
		}
		t = p.peek()
		kw := ""
		if t.kind == lqIdent && lqStageKws[t.val] && !p.isCmpAt(1) {
			kw = t.val
		}
		if uw != nil {
			if kw != "" {
				p.fail(t.pos, "only label filters can follow unwrap")
			}
			uw.Filters = append(uw.Filters, p.filterOr())
			continue
		}
		switch kw {
		case "":
			if t.kind == lqIdent && !p.isCmpAt(1) {
				p.fail(t.pos, "unknown stage %q: expected json, logfmt, regexp, pattern, unpack, line_format, "+
					"label_format, keep, drop, decolorize, unwrap or a label filter like status >= 500", t.val)
			}
			stages = append(stages, p.filterOr())
		case "unwrap":
			if !allowUnwrap {
				p.fail(t.pos, "unwrap is only allowed inside a range aggregation, like sum_over_time({...} | unwrap latency [5m])")
			}
			uw = p.unwrap()
		default:
			stages = append(stages, p.stage())
		}
	}
}

func (p *lqParser) lineFilter() lqStage {
	f := &lqLineFilter{Op: p.next().val}
	for {
		s := p.str()
		f.Values = append(f.Values, s.val)
		switch f.Op[1] {
		case '~':
			f.Res = append(f.Res, p.regex(s, false))
		case '>':
			f.Res = append(f.Res, p.pattern(s, false))
		}
		if !p.is("or") || p.at(1).kind != lqStr {
			return f
		}
		p.next()
	}
}

func (p *lqParser) unwrap() *lqUnwrap {
	p.next()
	u := &lqUnwrap{}
	if t := p.peek(); t.kind == lqIdent && p.isAt(1, "(") {
		if t.val != "duration" && t.val != "duration_seconds" && t.val != "bytes" {
			p.fail(t.pos, "unknown unwrap conversion %s(); use duration(), duration_seconds() or bytes()", t.val)
		}
		p.next()
		p.next()
		u.Conv, u.Label = t.val, p.ident()
		p.expect(")")
		return u
	}
	u.Label = p.ident()
	return u
}

// stage parses a parser or formatting stage; the keyword is the current token.
func (p *lqParser) stage() lqStage {
	t := p.next()
	switch t.val {
	case "json", "logfmt":
		s := &lqParserStage{Kind: t.val}
		for t.val == "logfmt" && p.peek().kind == lqFlag {
			f := p.next()
			switch f.val {
			case "--strict":
				s.Strict = true
			case "--keep-empty":
				s.KeepEmpty = true
			default:
				p.fail(f.pos, "unknown logfmt flag %s; use --strict or --keep-empty", f.val)
			}
		}
		for p.peek().kind == lqIdent && !(p.is("offset") && p.at(1).kind == lqDur) {
			x := lqExtract{Label: p.next().val}
			x.Expr, x.Path = x.Label, []string{x.Label}
			if p.accept("=") {
				e := p.str()
				x.Expr, x.Path = e.val, []string{e.val}
				if s.Kind == "json" {
					x.Path = p.jsonPath(e)
				}
			}
			s.Params = append(s.Params, x)
			if !p.accept(",") {
				break
			}
		}
		return s
	case "regexp":
		e := p.str()
		s := &lqParserStage{Kind: "regexp", Expr: e.val, Re: p.regex(e, false)}
		named := 0
		for _, n := range s.Re.SubexpNames() {
			if n == "" {
				continue
			}
			if !lqLabelName.MatchString(n) {
				p.fail(e.pos, "capture name %q is not a valid label name", n)
			}
			named++
		}
		if named == 0 {
			p.fail(e.pos, "regexp needs at least one named capture, like (?P<status>[0-9]+)")
		}
		return s
	case "pattern":
		e := p.str()
		return &lqParserStage{Kind: "pattern", Expr: e.val, Re: p.pattern(e, true)}
	case "unpack":
		return &lqParserStage{Kind: "unpack"}
	case "decolorize":
		return &lqDecolorize{}
	case "line_format":
		e := p.str()
		p.template(e)
		return &lqLineFormat{Tmpl: e.val}
	case "label_format":
		lf := &lqLabelFormat{}
		seen := map[string]bool{}
		for {
			dst := p.peek()
			it := lqLabelFmt{Dst: p.ident()}
			if seen[it.Dst] {
				p.fail(dst.pos, "label_format sets %q more than once", it.Dst)
			}
			seen[it.Dst] = true
			p.expect("=")
			switch p.peek().kind {
			case lqStr:
				e := p.next()
				p.template(e)
				it.Src, it.Tmpl = e.val, true
			case lqIdent:
				it.Src = p.next().val
			default:
				p.expected("a label name or a template string")
			}
			lf.Items = append(lf.Items, it)
			if !p.accept(",") {
				return lf
			}
		}
	default: // keep, drop
		kd := &lqKeepDrop{Drop: t.val == "drop"}
		for {
			m := lqMatcher{Name: p.ident()}
			if op := p.peek(); op.kind == lqPunct && lqStrOps[op.val] {
				p.next()
				m = p.matcher(m.Name, op.val, p.str())
			}
			kd.Labels = append(kd.Labels, m)
			if !p.accept(",") {
				return kd
			}
		}
	}
}

// filterOr / filterAnd / filterCmp parse label filters: "or" binds looser than "and", and ",", "and"
// or two filters side by side all mean and, as in Loki.
func (p *lqParser) filterOr() lqFilter {
	p.enter()
	defer p.leave()
	l := p.filterAnd()
	for p.accept("or") {
		l = &lqFilterOp{Op: "or", L: l, R: p.filterAnd()}
	}
	return l
}

func (p *lqParser) filterAnd() lqFilter {
	l := p.filterCmp()
	for {
		switch {
		case p.is("and") || p.is(","):
			p.next()
		case p.peek().kind == lqIdent && p.isCmpAt(1):
		default:
			return l
		}
		l = &lqFilterOp{Op: "and", L: l, R: p.filterCmp()}
	}
}

func (p *lqParser) filterCmp() lqFilter {
	if p.accept("(") {
		f := p.filterOr()
		p.expect(")")
		return f
	}
	name := p.ident()
	if !p.isCmpAt(0) {
		p.expected("a comparison operator like =, != or >=")
	}
	op := p.next().val
	c := &lqFilterCmp{lqMatcher: lqMatcher{Name: name, Op: op}}
	sign := ""
	if p.is("-") {
		p.next()
		sign = "-"
	}
	v := p.peek()
	switch {
	case v.kind == lqStr && sign == "":
		if !lqStrOps[op] {
			p.fail(v.pos, "%s needs a number, duration or bytes value, not a string", op)
		}
		p.next()
		c.Kind, c.lqMatcher = "string", p.matcher(name, op, v)
	case v.kind == lqNum || v.kind == lqDur || v.kind == lqBytes:
		if op == "=~" || op == "!~" {
			p.fail(v.pos, "%s needs a string", op)
		}
		p.next()
		c.Kind, c.Value = lqKindNames[v.kind], sign+v.val
		switch v.kind {
		case lqNum:
			c.Num, _ = strconv.ParseFloat(v.val, 64)
		case lqDur:
			d, _ := lqParseDuration(v.val)
			c.Num = d.Seconds()
		case lqBytes:
			c.Num, _ = lqParseBytes(v.val)
		}
		if sign != "" {
			c.Num = -c.Num
		}
		if c.Op == "=" {
			c.Op = "=="
		}
	default:
		p.expected("a string, number, duration or bytes value")
	}
	return c
}
