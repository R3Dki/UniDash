package unidash

// TraceQL (docs/traces.md): the part of Grafana Tempo's query language its data source and people use. The parser
// reuses LogQL's (logql.go) tokens, errors with positions and depth guard. Evaluation looks at one trace at a time
// (tqTrace); running a query on the log store's span streams is at the end.

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ---- AST

// tqQuery is a parsed query: a spanset expression, the metrics function that ends it, if any, and its hints
// (with (sample=0.1)); hints UniDash doesn't know are kept and ignored.
type tqQuery struct {
	Set     tqSet
	Metrics *tqMetrics // nil for a search
	Hints   map[string]tqValue
}

// tqSet is a spanset expression: *tqFilter, *tqSetOp or *tqPipe.
type tqSet interface{ String() string }

// tqFilter is { Cond }: the spans Cond holds for; nil Cond is every span. When Cond looks at events' (or links')
// fields, it holds for a span if it holds for one of its events (links).
type tqFilter struct {
	Cond   tqCond
	ev, ln bool
}

// tqSetOp joins spansets: && (both, in one trace), || (either), or structural: > (R spans that are children of L
// spans), >> (descendants), < (parents), << (ancestors), ~ (siblings), !>, !>>, !<, !<<, !~ (R spans that aren't),
// and &>, &>>, &<, &<<, &~ (those R spans and the L spans they're related to).
type tqSetOp struct {
	Op   string
	L, R tqSet
}

// tqPipe runs In's spansets through Stages.
type tqPipe struct {
	In     tqSet
	Stages []tqStage
}

// tqStage is a pipeline stage: *tqFilter, *tqAgg or *tqFields.
type tqStage interface{ String() string }

// tqAgg keeps the spansets whose Fn (count, avg, min, max, sum) of Field compares with Val.
type tqAgg struct {
	Fn    string
	Field *tqField // nil for count
	Op    string
	Val   tqValue
}

// tqFields is select(Fields…), by(Fields…) or coalesce().
type tqFields struct {
	Fn     string
	Fields []tqField
}

// tqCond is a span condition: *tqCondOp, *tqNot, *tqBool, *tqCmp or *tqCalc.
type tqCond interface{ String() string }

type tqCondOp struct {
	Op   string // && or ||
	L, R tqCond
}

type tqNot struct{ C tqCond }

type tqBool struct{ V bool }

// tqCmp compares a field with a value: = != > >= < <= =~ !~ (Re is the fully anchored regexp).
type tqCmp struct {
	Field tqField
	Op    string
	Val   tqValue
	Re    *regexp.Regexp
}

// tqCalc compares two operands that aren't a field and a value: arithmetic, fields on both sides, or a value first.
type tqCalc struct {
	L  tqOperand
	Op string
	R  tqOperand
}

// tqOperand is a side of a tqCalc: tqField, tqValue or *tqArith.
type tqOperand interface{ String() string }

// tqArith is L Op R, Op one of + - * / % ^, on numbers (durations in ns).
type tqArith struct {
	Op   string
	L, R tqOperand
}

// tqField is an intrinsic (Scope "") or an attribute: Scope "span", "resource", "event", "link",
// "instrumentation", or "." for the span's, else the resource's.
type tqField struct{ Scope, Name string }

// tqValue is a literal. Kind is string, number, duration (N in ns), bool, nil, status or kind (S the name).
type tqValue struct {
	Kind string
	S    string
	N    float64
	B    bool
}

// tqMetrics turns the matching spans into series: rate, count_over_time, avg/min/max/sum_over_time(Field),
// quantile_over_time(Field, Qs…) or histogram_over_time(Field), by the By fields; or compare(Filter, N, From, To).
// Top (topk or bottomk) then keeps the K biggest or smallest series at each step.
type tqMetrics struct {
	Fn       string
	Field    *tqField
	Qs       []float64
	By       []tqField
	Filter   *tqFilter // compare's selection
	N        int       // compare's values per attribute
	From, To int64     // compare's selection's time, unix ns; 0 for the query's
	Top      string
	K        int
}

// tqIntrinsics are the intrinsic fields and the kind of value each compares with.
var tqIntrinsics = map[string]string{"name": "string", "status": "status", "statusMessage": "string", "kind": "kind",
	"duration": "duration", "rootName": "string", "rootServiceName": "string", "traceDuration": "duration",
	"trace:id": "string", "span:id": "string", "event:name": "string", "event:timeSinceStart": "duration",
	"link:traceID": "string", "link:spanID": "string", "instrumentation:name": "string", "instrumentation:version": "string",
	"span:parentID": "string", "span:childCount": "number"}

// tqAliases are Tempo's scoped spellings of intrinsics.
var tqAliases = map[string]string{"span:name": "name", "span:status": "status", "span:statusMessage": "statusMessage",
	"span:kind": "kind", "span:duration": "duration", "trace:rootName": "rootName", "trace:rootService": "rootServiceName",
	"trace:duration": "traceDuration"}

// tqTraceLevel are the intrinsics that need the whole trace.
var tqTraceLevel = map[string]bool{"rootName": true, "rootServiceName": true, "traceDuration": true, "span:childCount": true}

var (
	tqStatuses   = map[string]bool{"ok": true, "error": true, "unset": true}
	tqKinds      = map[string]bool{"server": true, "client": true, "producer": true, "consumer": true, "internal": true, "unspecified": true}
	tqMetricFns  = map[string]bool{"rate": true, "count_over_time": true, "avg_over_time": true, "min_over_time": true, "max_over_time": true, "sum_over_time": true, "quantile_over_time": true, "histogram_over_time": true, "compare": true}
	tqCmpOps     = map[string]bool{"=": true, "!=": true, ">": true, ">=": true, "<": true, "<=": true, "=~": true, "!~": true}
	tqStructural = map[string]bool{">": true, ">>": true, "<": true, "<<": true, "~": true, "!>": true, "!>>": true, "!<": true, "!<<": true, "!~": true,
		"&>": true, "&>>": true, "&<": true, "&<<": true, "&~": true}
	tqArithPrec = map[string]int{"+": 1, "-": 1, "*": 2, "/": 2, "%": 2, "^": 3}
	tqScopes    = map[string]bool{"span": true, "resource": true, "event": true, "link": true, "instrumentation": true}
)

// ---- canonical printing

func (q *tqQuery) String() string {
	s := q.Set.String()
	if q.Metrics != nil {
		s += " | " + q.Metrics.String()
	}
	if len(q.Hints) > 0 {
		var hs []string
		for _, k := range slices.Sorted(maps.Keys(q.Hints)) {
			hs = append(hs, k+"="+q.Hints[k].String())
		}
		s += " with (" + strings.Join(hs, ", ") + ")"
	}
	return s
}

func (f *tqFilter) String() string {
	if f.Cond == nil {
		return "{}"
	}
	return "{ " + f.Cond.String() + " }"
}

func (o *tqSetOp) String() string { return tqSetSide(o.L) + " " + o.Op + " " + tqSetSide(o.R) }

// tqSetSide prints an operand of a spanset operator, in parentheses unless it's a filter.
func tqSetSide(s tqSet) string {
	if _, ok := s.(*tqFilter); ok {
		return s.String()
	}
	return "(" + s.String() + ")"
}

func (p *tqPipe) String() string {
	s := p.In.String()
	if _, ok := p.In.(*tqPipe); ok {
		s = "(" + s + ")"
	}
	for _, st := range p.Stages {
		s += " | " + st.String()
	}
	return s
}

func (a *tqAgg) String() string {
	f := ""
	if a.Field != nil {
		f = a.Field.String()
	}
	return a.Fn + "(" + f + ") " + a.Op + " " + a.Val.String()
}

func (f *tqFields) String() string { return f.Fn + "(" + tqFieldList(f.Fields) + ")" }

func tqFieldList(fs []tqField) string {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = f.String()
	}
	return strings.Join(parts, ", ")
}

func (c *tqCondOp) String() string {
	side := func(x tqCond) string {
		if o, ok := x.(*tqCondOp); ok && o.Op == "||" && c.Op == "&&" {
			return "(" + o.String() + ")"
		}
		return x.String()
	}
	return side(c.L) + " " + c.Op + " " + side(c.R)
}

func (n *tqNot) String() string {
	if _, ok := n.C.(*tqCondOp); ok {
		return "!(" + n.C.String() + ")"
	}
	return "!" + n.C.String()
}

func (b *tqBool) String() string { return strconv.FormatBool(b.V) }

func (c *tqCmp) String() string { return c.Field.String() + " " + c.Op + " " + c.Val.String() }

func (c *tqCalc) String() string { return c.L.String() + " " + c.Op + " " + c.R.String() }

func (a *tqArith) String() string {
	side := func(o tqOperand, right bool) string {
		if c, ok := o.(*tqArith); ok && (tqArithPrec[c.Op] < tqArithPrec[a.Op] || tqArithPrec[c.Op] == tqArithPrec[a.Op] && right != (a.Op == "^")) {
			return "(" + c.String() + ")"
		}
		return o.String()
	}
	return side(a.L, false) + " " + a.Op + " " + side(a.R, true)
}

func (f tqField) String() string {
	if f.Scope == "" {
		return f.Name
	}
	name := f.Name
	if strings.IndexFunc(name, func(r rune) bool { return !tqAttrRune(r) }) >= 0 || name == "" {
		name = strconv.Quote(name)
	}
	if f.Scope == "." {
		return "." + name
	}
	return f.Scope + "." + name
}

func (v tqValue) String() string {
	switch v.Kind {
	case "string":
		return lqQuote(v.S)
	case "number":
		return lqFmtNum(v.N)
	case "duration":
		return lqFmtDur(time.Duration(v.N))
	case "bool":
		return strconv.FormatBool(v.B)
	case "nil":
		return "nil"
	}
	return v.S
}

func (m *tqMetrics) String() string {
	args := ""
	if m.Field != nil {
		args = m.Field.String()
	}
	for _, q := range m.Qs {
		args += ", " + lqFmtNum(q)
	}
	if m.Filter != nil {
		args = m.Filter.String() + ", " + strconv.Itoa(m.N)
		if m.From != 0 || m.To != 0 {
			args += fmt.Sprintf(", %d, %d", m.From, m.To)
		}
	}
	s := m.Fn + "(" + args + ")"
	if len(m.By) > 0 {
		s += " by (" + tqFieldList(m.By) + ")"
	}
	if m.Top != "" {
		s += fmt.Sprintf(" | %s(%d)", m.Top, m.K)
	}
	return s
}

// ---- lexer

const tqAttr = 100 // token kind of an attribute: val is "span.x", "resource.x" or ".x", the name unquoted

type tqParser struct{ lqParser }

var tqPuncts = []string{"!>>", "!<<", "&>>", "&<<", "&>", "&<", "&~", "&&", "||", "!=", "!~", "!>", "!<", "=~", ">=", "<=", ">>", "<<", "{", "}", "(", ")", ",", "|",
	"=", ">", "<", "~", "!", "-", "+", "*", "/", "%", "^"}

// tqAttrRune says whether r may be part of an attribute's name, as in Tempo: anything but space and operators.
func tqAttrRune(r rune) bool {
	return !unicode.IsSpace(r) && !strings.ContainsRune("{}()=~!<>&|^,\"`", r)
}

func (p *tqParser) lex() {
	s := p.src
	for i := 0; i < len(s); {
		c, start := s[i], i
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '"' || c == '`':
			var v string
			v, i = p.lexString(i)
			p.toks = append(p.toks, lqTok{lqStr, v, start})
		case lqIsLetter(c):
			for i < len(s) && (lqIsLetter(s[i]) || lqIsDigit(s[i]) || s[i] == ':' && i+1 < len(s) && lqIsLetter(s[i+1])) {
				i++
			}
			word := s[start:i]
			if tqScopes[word] && i < len(s) && s[i] == '.' {
				var name string
				name, i = p.lexAttrName(i + 1)
				p.toks = append(p.toks, lqTok{tqAttr, word + "." + name, start})
				continue
			}
			p.toks = append(p.toks, lqTok{lqIdent, word, start})
		case lqIsDigit(c) || c == '.' && i+1 < len(s) && lqIsDigit(s[i+1]):
			for i < len(s) {
				r, w := utf8.DecodeRuneInString(s[i:])
				if r != '.' && !unicode.IsLetter(r) && !lqIsDigit(s[i]) {
					break
				}
				i += w
			}
			text, kind := s[start:i], lqNum
			if _, err := strconv.ParseFloat(text, 64); err != nil {
				if _, ok := lqParseDuration(text); !ok {
					p.fail(start, "invalid number or duration %q", text)
				}
				kind = lqDur
			}
			p.toks = append(p.toks, lqTok{kind, text, start})
		case c == '.':
			var name string
			name, i = p.lexAttrName(i + 1)
			p.toks = append(p.toks, lqTok{tqAttr, "." + name, start})
		default:
			for _, op := range tqPuncts {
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

// lexString reads the string starting at i ("…" with escapes, or `…`), returning it and where it ends.
func (p *tqParser) lexString(i int) (string, int) {
	s, start := p.src, i
	if s[i] == '`' {
		j := strings.IndexByte(s[i+1:], '`')
		if j < 0 {
			p.fail(start, "unterminated raw string")
		}
		return s[i+1 : i+1+j], i + j + 2
	}
	for i++; i < len(s) && s[i] != '"' && s[i] != '\n'; i++ {
		if s[i] == '\\' {
			i++
		}
	}
	if i >= len(s) || s[i] != '"' {
		p.fail(start, "unterminated string")
	}
	v, err := strconv.Unquote(s[start : i+1])
	if err != nil {
		p.fail(start, "invalid escape in string %s", s[start:i+1])
	}
	return v, i + 1
}

// lexAttrName reads an attribute's name from i: quoted, or up to a space or an operator.
func (p *tqParser) lexAttrName(i int) (string, int) {
	if i < len(p.src) && p.src[i] == '"' {
		return p.lexString(i)
	}
	j := i
	for j < len(p.src) {
		r, w := utf8.DecodeRuneInString(p.src[j:])
		if !tqAttrRune(r) {
			break
		}
		j += w
	}
	if j == i {
		p.fail(i, "an attribute needs a name after the dot, like span.http.method")
	}
	return p.src[i:j], j
}

// ---- parser

// parseTraceQL parses a TraceQL query. Errors read like LogQL's: `parse error at 1:9: expected "}", got "|"`.
func parseTraceQL(q string) (_ *tqQuery, err error) {
	defer tqCatch(&err)
	p := &tqParser{lqParser{src: q}}
	p.lex()
	tq := &tqQuery{}
	tq.Set, tq.Metrics = p.pipeline(true)
	if p.accept("with") {
		tq.Hints = p.hints()
	}
	if p.peek().kind != lqEOF {
		p.expected("end of query")
	}
	return tq, nil
}

// hints parses with's (name = value, …). sample, the one UniDash uses, is true or a share between 0 and 1.
func (p *tqParser) hints() map[string]tqValue {
	p.expect("(")
	hs := map[string]tqValue{}
	for !p.is(")") {
		t := p.peek()
		if t.kind != lqIdent {
			p.expected("a hint's name, like sample")
		}
		p.next()
		p.expect("=")
		vt := p.peek()
		v := p.value()
		if t.val == "sample" && !(v.Kind == "bool" || v.Kind == "number" && v.N > 0 && v.N <= 1) {
			p.fail(vt.pos, "sample is true, false or a share between 0 and 1, like 0.1")
		}
		hs[t.val] = v
		if !p.accept(",") {
			break
		}
	}
	p.expect(")")
	return hs
}

// parseTQField parses a field on its own, like resource.service.name or duration.
func parseTQField(s string) (_ tqField, err error) {
	defer tqCatch(&err)
	p := &tqParser{lqParser{src: s}}
	p.lex()
	f := p.field()
	if p.peek().kind != lqEOF {
		p.expected("end of the field")
	}
	return f, nil
}

// tqCatch turns a parse failure into the error it carries.
func tqCatch(err *error) {
	if r := recover(); r != nil {
		f, ok := r.(lqFail)
		if !ok {
			panic(r)
		}
		*err = f.err
	}
}

// pipeline parses a spanset expression and its stages; at the top, a metrics function may end it.
func (p *tqParser) pipeline(top bool) (tqSet, *tqMetrics) {
	p.enter()
	defer p.leave()
	in := p.setOp(0)
	var stages []tqStage
	wrap := func() tqSet {
		if len(stages) == 0 {
			return in
		}
		return &tqPipe{in, stages}
	}
	for p.accept("|") {
		if t := p.peek(); t.kind == lqIdent && tqMetricFns[t.val] {
			if !top {
				p.fail(t.pos, "%s() goes at the end of the query, outside parentheses", t.val)
			}
			m := p.metrics()
			if p.is("|") {
				p.fail(p.peek().pos, "%s() ends the query", m.Fn)
			}
			return wrap(), m
		}
		stages = append(stages, p.stage())
	}
	return wrap(), nil
}

// tqSetPrec: || binds loosest, then &&, then the structural operators.
func tqSetPrec(t lqTok) int {
	if t.kind != lqPunct {
		return 0
	}
	switch {
	case t.val == "||":
		return 1
	case t.val == "&&":
		return 2
	case tqStructural[t.val]:
		return 3
	}
	return 0
}

func (p *tqParser) setOp(minPrec int) tqSet {
	l := p.setPrimary()
	for {
		t := p.peek()
		prec := tqSetPrec(t)
		if prec == 0 || prec < minPrec {
			return l
		}
		p.next()
		l = &tqSetOp{Op: t.val, L: l, R: p.setOp(prec + 1)}
	}
}

func (p *tqParser) setPrimary() tqSet {
	p.enter()
	defer p.leave()
	switch {
	case p.is("{"):
		return p.filter()
	case p.accept("("):
		s, _ := p.pipeline(false)
		p.expect(")")
		return s
	}
	p.expected(`a spanset like { name = "GET /" }, or "("`)
	return nil
}

func (p *tqParser) filter() *tqFilter {
	p.expect("{")
	f := &tqFilter{}
	if p.accept("}") {
		return f
	}
	f.Cond = p.condOr()
	if !p.accept("}") {
		p.expected(`"&&", "||" or "}"`)
	}
	walkTQ(&tqQuery{Set: f}, func(x any) {
		if fl, ok := x.(tqField); ok {
			f.ev = f.ev || fl.Scope == "event" || strings.HasPrefix(fl.Name, "event:")
			f.ln = f.ln || fl.Scope == "link" || strings.HasPrefix(fl.Name, "link:")
		}
	})
	return f
}

func (p *tqParser) condOr() tqCond {
	l := p.condAnd()
	for p.accept("||") {
		l = &tqCondOp{"||", l, p.condAnd()}
	}
	return l
}

func (p *tqParser) condAnd() tqCond {
	l := p.condUnary()
	for p.accept("&&") {
		l = &tqCondOp{"&&", l, p.condUnary()}
	}
	return l
}

func (p *tqParser) condUnary() tqCond {
	p.enter()
	defer p.leave()
	switch {
	case p.accept("!"):
		return &tqNot{p.condUnary()}
	case p.is("(") && !p.operandParen():
		p.next()
		c := p.condOr()
		p.expect(")")
		return c
	case (p.is("true") || p.is("false")) && !p.isTQCmpAt(1):
		return &tqBool{p.next().val == "true"}
	}
	return p.cmp()
}

func (p *tqParser) isTQCmpAt(n int) bool {
	t := p.at(n)
	return t.kind == lqPunct && tqCmpOps[t.val]
}

// operandParen says whether the "(" here groups arithmetic, (span.a + span.b) > 10, rather than conditions: what
// follows its ")" is a comparison or an arithmetic operator.
func (p *tqParser) operandParen() bool {
	depth := 0
	for n := 0; p.at(n).kind != lqEOF; n++ {
		switch t := p.at(n); {
		case t.kind == lqPunct && t.val == "(":
			depth++
		case t.kind == lqPunct && t.val == ")":
			if depth--; depth == 0 {
				next := p.at(n + 1)
				return next.kind == lqPunct && (tqCmpOps[next.val] || tqArithPrec[next.val] > 0)
			}
		}
	}
	return false
}

// fieldKind is what a field compares with: an intrinsic's kind, or "attribute".
func fieldKind(f tqField) string {
	if f.Scope == "" {
		return tqIntrinsics[f.Name]
	}
	return "attribute"
}

func (p *tqParser) cmp() tqCond {
	ft := p.peek()
	l := p.operand(0, false)
	if !p.isTQCmpAt(0) {
		p.expected("a comparison like =, !=, >, >= or =~")
	}
	op := p.next().val
	vt := p.peek()
	r := p.operand(0, true)
	f, isField := l.(tqField)
	v, isValue := r.(tqValue)
	if !isField || !isValue {
		switch _, lv := l.(tqValue); {
		case op == "=~" || op == "!~":
			p.fail(vt.pos, "%s needs a field on the left and a string on the right", op)
		case lv && l.(tqValue).Kind == "nil" || isValue && v.Kind == "nil":
			p.fail(vt.pos, "nil compares with a field, like span.x = nil")
		}
		return &tqCalc{l, op, r}
	}
	c := &tqCmp{Field: f, Op: op, Val: v}
	kind, order := fieldKind(f), op != "=" && op != "!="
	switch {
	case op == "=~" || op == "!~":
		if v.Kind != "string" {
			p.fail(vt.pos, "%s needs a string (a regular expression)", op)
		}
		if kind != "string" && kind != "attribute" {
			p.fail(ft.pos, "%s compares with %s values, not a regular expression", f, kind)
		}
		c.Re = p.regex(vt, true)
	case v.Kind == "nil" || v.Kind == "bool":
		if order {
			p.fail(vt.pos, "%s only goes with = and !=", v)
		}
		if kind != "attribute" && !(v.Kind == "nil" && f.Name == "span:parentID") { // a root has no parent
			p.fail(vt.pos, "%s is never %s", f, v)
		}
	case kind == "status" || kind == "kind":
		if v.Kind != kind {
			p.fail(vt.pos, "%s compares with %s", f, map[string]string{"status": "ok, error or unset",
				"kind": "server, client, producer, consumer, internal or unspecified"}[kind])
		}
		if order {
			p.fail(vt.pos, "%s only goes with = and !=", f)
		}
	case kind == "duration":
		if v.Kind != "duration" {
			p.fail(vt.pos, "%s compares with a duration, like 100ms or 1.5s", f)
		}
	case kind == "string":
		if v.Kind != "string" {
			p.fail(vt.pos, "%s compares with a string", f)
		}
	case kind == "number":
		if v.Kind != "number" {
			p.fail(vt.pos, "%s compares with a number", f)
		}
	case v.Kind != "string" && v.Kind != "number":
		p.fail(vt.pos, "%s compares with a string, a number, true, false or nil", f)
	}
	return c
}

func (p *tqParser) field() tqField {
	t := p.peek()
	switch t.kind {
	case tqAttr:
		p.next()
		if name, ok := strings.CutPrefix(t.val, "."); ok {
			return tqField{".", name}
		}
		scope, name, _ := strings.Cut(t.val, ".")
		return tqField{scope, name}
	case lqIdent:
		name := t.val
		if a, ok := tqAliases[name]; ok {
			name = a
		}
		if tqIntrinsics[name] != "" {
			p.next()
			return tqField{"", name}
		}
		if !strings.Contains(name, ":") {
			p.fail(t.pos, "unknown field %q: attributes need a scope, like span.%s, resource.%s or .%s", t.val, t.val, t.val, t.val)
		}
		p.fail(t.pos, "unknown field %q", t.val)
	}
	p.expected("a field like name, duration, span.http.status_code or resource.service.name")
	return tqField{}
}

// operand parses a side of a comparison: fields, values and arithmetic, by precedence (^ binds tightest, from the
// right). An unknown word is a bad field on the left, a bad value on the right, for the errors.
func (p *tqParser) operand(minPrec int, right bool) tqOperand {
	p.enter()
	defer p.leave()
	l := p.operandPrimary(right)
	for {
		t := p.peek()
		prec := tqArithPrec[t.val]
		if t.kind != lqPunct || prec == 0 || prec < minPrec {
			return l
		}
		p.next()
		next := prec + 1
		if t.val == "^" {
			next = prec
		}
		a := &tqArith{t.val, l, p.operand(next, right)}
		for _, o := range []tqOperand{a.L, a.R} {
			if !tqNumeric(o) {
				p.fail(t.pos, "%s isn't a number: arithmetic takes numbers, durations and attributes", o)
			}
		}
		l = a
	}
}

func (p *tqParser) operandPrimary(right bool) tqOperand {
	t := p.peek()
	lit := map[string]bool{"true": true, "false": true, "nil": true}
	switch {
	case p.accept("("):
		o := p.operand(0, right)
		p.expect(")")
		return o
	case t.kind == tqAttr, t.kind == lqIdent && (tqIntrinsics[t.val] != "" || tqAliases[t.val] != ""):
		return p.field()
	case t.kind == lqIdent && !right && !lit[t.val] && !tqStatuses[t.val] && !tqKinds[t.val]:
		return p.field()
	case p.is("-") && p.at(1).kind != lqNum && p.at(1).kind != lqDur:
		p.next()
		return &tqArith{"-", tqValue{Kind: "number"}, p.operandPrimary(right)}
	}
	return p.value()
}

// tqNumeric says whether an operand may be a number: a number or duration, a field of numbers, or arithmetic.
func tqNumeric(o tqOperand) bool {
	switch x := o.(type) {
	case tqField:
		k := fieldKind(x)
		return k == "duration" || k == "attribute" || k == "number"
	case tqValue:
		return x.Kind == "number" || x.Kind == "duration"
	}
	return true
}

// numField parses a field a number comes from: duration, traceDuration, span:childCount or an attribute.
func (p *tqParser) numField() *tqField {
	t := p.peek()
	f := p.field()
	if !tqNumeric(f) {
		p.fail(t.pos, "%s isn't a number: use duration, traceDuration, span:childCount or an attribute", f)
	}
	return &f
}

func (p *tqParser) value() tqValue {
	neg := 1.0
	if p.is("-") && (p.at(1).kind == lqNum || p.at(1).kind == lqDur) {
		p.next()
		neg = -1
	}
	t := p.peek()
	switch t.kind {
	case lqStr:
		if neg == 1 {
			p.next()
			return tqValue{Kind: "string", S: t.val}
		}
	case lqNum:
		p.next()
		n, _ := strconv.ParseFloat(t.val, 64)
		return tqValue{Kind: "number", N: neg * n}
	case lqDur:
		p.next()
		d, _ := lqParseDuration(t.val)
		return tqValue{Kind: "duration", N: neg * float64(d)}
	case lqIdent:
		switch v := t.val; {
		case v == "true" || v == "false":
			p.next()
			return tqValue{Kind: "bool", B: v == "true"}
		case v == "nil":
			p.next()
			return tqValue{Kind: "nil"}
		case tqStatuses[v]:
			p.next()
			return tqValue{Kind: "status", S: v}
		case tqKinds[v]:
			p.next()
			return tqValue{Kind: "kind", S: v}
		}
	}
	p.expected("a value: a string, number, duration, true, false, nil, a status or a kind")
	return tqValue{}
}

func (p *tqParser) cmpOp() string {
	if t := p.peek(); t.kind != lqPunct || !tqCmpOps[t.val] || t.val == "=~" || t.val == "!~" {
		p.expected("a comparison like =, !=, >, >=, < or <=")
	}
	return p.next().val
}

func (p *tqParser) fieldList(atLeast bool) []tqField {
	p.expect("(")
	var fs []tqField
	for !p.is(")") {
		fs = append(fs, p.field())
		if !p.accept(",") {
			break
		}
	}
	if atLeast && len(fs) == 0 {
		p.expected("a field")
	}
	p.expect(")")
	return fs
}

func (p *tqParser) stage() tqStage {
	t := p.peek()
	if p.is("{") {
		return p.filter()
	}
	if t.kind == lqIdent {
		switch t.val {
		case "count", "avg", "min", "max", "sum":
			p.next()
			a := &tqAgg{Fn: t.val}
			p.expect("(")
			if t.val != "count" {
				a.Field = p.numField()
			}
			p.expect(")")
			a.Op = p.cmpOp()
			vt := p.peek()
			a.Val = p.value()
			want := "number"
			if a.Field != nil && fieldKind(*a.Field) == "duration" {
				want = "duration"
			}
			if a.Val.Kind != want {
				p.fail(vt.pos, "%s() compares with a %s", t.val, want)
			}
			return a
		case "select", "by":
			p.next()
			return &tqFields{Fn: t.val, Fields: p.fieldList(true)}
		case "coalesce":
			p.next()
			p.expect("(")
			p.expect(")")
			return &tqFields{Fn: "coalesce"}
		}
	}
	p.expected("a pipeline stage: { … }, count(), avg(…), min(…), max(…), sum(…), select(…), by(…), coalesce() or a metrics function like rate()")
	return nil
}

func (p *tqParser) metrics() *tqMetrics {
	m := &tqMetrics{Fn: p.next().val}
	p.expect("(")
	switch m.Fn {
	case "rate", "count_over_time":
	case "compare":
		m.Filter, m.N = p.filter(), 10
		if p.accept(",") {
			t := p.peek()
			if m.N = int(p.number()); m.N < 1 {
				p.fail(t.pos, "compare keeps at least 1 value per attribute")
			}
		}
		if p.accept(",") {
			m.From = int64(p.number())
			p.expect(",")
			m.To = int64(p.number())
		}
	default:
		m.Field = p.numField()
	}
	for m.Fn == "quantile_over_time" && p.accept(",") {
		t := p.peek()
		q := p.number()
		if q < 0 || q > 1 {
			p.fail(t.pos, "a quantile is between 0 and 1, like 0.99")
		}
		m.Qs = append(m.Qs, q)
	}
	if m.Fn == "quantile_over_time" && len(m.Qs) == 0 {
		p.expected(`"," and a quantile, like quantile_over_time(duration, 0.99)`)
	}
	p.expect(")")
	if by := p.peek(); p.accept("by") {
		if m.Fn == "compare" {
			p.fail(by.pos, "compare() splits by every attribute already")
		}
		m.By = p.fieldList(true)
	}
	if p.is("|") && (p.isAt(1, "topk") || p.isAt(1, "bottomk")) {
		p.next()
		m.Top = p.next().val
		p.expect("(")
		t := p.peek()
		if m.K = int(p.number()); m.K < 1 {
			p.fail(t.pos, "%s needs a positive whole number, like %s(5)", m.Top, m.Top)
		}
		p.expect(")")
	}
	return m
}

// asTraceQL parses q as TraceQL when LogQL couldn't (lqErr): recording rules take either. It returns nil and lqErr
// for LogQL, or when both fail and LogQL's parser got further, so the error fits what was meant.
func asTraceQL(q string, lqErr error) (*tqQuery, error) {
	if lqErr == nil {
		return nil, nil
	}
	tq, err := parseTraceQL(q)
	if err == nil {
		return tq, nil
	}
	at := func(e error) (pos [2]int) {
		fmt.Sscanf(e.Error(), "parse error at %d:%d", &pos[0], &pos[1])
		return pos
	}
	if a, b := at(err), at(lqErr); a[0] > b[0] || a[0] == b[0] && a[1] > b[1] {
		return nil, err
	}
	return nil, lqErr
}

// ---- evaluating on a trace

// tqTrace is one trace's spans as a query sees them.
type tqTrace struct {
	spans      []*traceSpan
	byID       map[string]*traceSpan
	kids       map[string]int // children of each span id
	root       *traceSpan     // nil when the root span isn't among them
	start, end int64
	ev         *spanEvent // the event, and the link, event and link fields are of while a filter looks at them
	ln         *spanLink
	ctx        context.Context // the query's; nil: never ends
	looked     int             // spans looked at, to check ctx every so often
	halted     bool            // ctx ended: eval gives what it has
}

// stopped says if the query's context has ended, checking every few thousand spans looked at: a big trace takes a
// while.
func (t *tqTrace) stopped() bool {
	if t.looked++; t.ctx != nil && t.looked&4095 == 0 && t.ctx.Err() != nil {
		t.halted = true
	}
	return t.halted
}

func newTQTrace(spans []*traceSpan) *tqTrace {
	t := &tqTrace{spans: spans, byID: make(map[string]*traceSpan, len(spans)), kids: map[string]int{}, start: math.MaxInt64}
	for _, sp := range spans {
		t.byID[sp.SpanID] = sp
		t.kids[sp.ParentID]++
		if sp.ParentID == "" && (t.root == nil || sp.Start < t.root.Start) {
			t.root = sp
		}
		t.start, t.end = min(t.start, sp.Start), max(t.end, sp.Start+sp.Dur)
	}
	return t
}

// get is a field's value on a span: string, float64 (durations in ns) or bool; false when it has none.
func (t *tqTrace) get(sp *traceSpan, f tqField) (any, bool) {
	switch f.Scope {
	case "span":
		v, ok := sp.Attrs[f.Name]
		return v, ok
	case "resource":
		v, ok := sp.Resource[f.Name]
		return v, ok
	case ".":
		if v, ok := sp.Attrs[f.Name]; ok {
			return v, true
		}
		v, ok := sp.Resource[f.Name]
		return v, ok
	case "event":
		if t.ev != nil {
			v, ok := t.ev.Attrs[f.Name]
			return v, ok
		}
		return nil, false
	case "link":
		if t.ln != nil {
			v, ok := t.ln.Attrs[f.Name]
			return v, ok
		}
		return nil, false
	case "instrumentation":
		v, ok := sp.ScopeAttrs[f.Name]
		return v, ok
	}
	switch f.Name {
	case "name":
		return sp.Name, true
	case "status":
		return cmp.Or(sp.Status, "unset"), true
	case "statusMessage":
		return sp.StatusMsg, true
	case "kind":
		return cmp.Or(sp.Kind, "unspecified"), true
	case "duration":
		return float64(sp.Dur), true
	case "trace:id":
		return sp.TraceID, true
	case "span:id":
		return sp.SpanID, true
	case "traceDuration":
		return float64(t.end - t.start), true
	case "rootName":
		if t.root != nil {
			return t.root.Name, true
		}
	case "rootServiceName":
		if t.root != nil {
			return t.root.service(), true
		}
	case "span:parentID":
		return sp.ParentID, sp.ParentID != ""
	case "span:childCount":
		return float64(t.kids[sp.SpanID]), true
	case "instrumentation:name":
		return sp.Scope, true
	case "instrumentation:version":
		return sp.ScopeVer, true
	case "event:name", "event:timeSinceStart":
		if t.ev == nil {
			return nil, false
		}
		if f.Name == "event:name" {
			return t.ev.Name, true
		}
		return float64(t.ev.T - sp.Start), true
	case "link:traceID", "link:spanID":
		if t.ln == nil {
			return nil, false
		}
		if f.Name == "link:traceID" {
			return t.ln.TraceID, true
		}
		return t.ln.SpanID, true
	}
	return nil, false
}

// num is a field's value as a number for aggregates and metrics: durations in seconds when seconds, else ns.
func (t *tqTrace) num(sp *traceSpan, f tqField, seconds bool) (float64, bool) {
	v, ok := t.get(sp, f)
	x, isNum := v.(float64)
	if seconds && fieldKind(f) == "duration" {
		x /= 1e9
	}
	return x, ok && isNum
}

func tqOrder(op string, c int) bool {
	switch op {
	case "=":
		return c == 0
	case "!=":
		return c != 0
	case ">":
		return c > 0
	case ">=":
		return c >= 0
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	}
	return false
}

func (t *tqTrace) match(c *tqCmp, sp *traceSpan) bool {
	v, ok := t.get(sp, c.Field)
	if c.Val.Kind == "nil" {
		return ok == (c.Op == "!=")
	}
	if !ok {
		return false // a missing attribute matches nothing, != included, as in Tempo
	}
	if c.Re != nil {
		re := func(e any, op string) bool { s, ok := e.(string); return ok && c.Re.MatchString(s) == (op == "=~") }
		if list, ok := v.([]any); ok {
			return tqAny(c.Op, list, re)
		}
		return re(v, c.Op)
	}
	lit, _ := t.operand(c.Val, sp)
	return tqCompare(c.Op, v, lit)
}

// operand is an operand's value on a span, as get gives them; false when a field is missing or arithmetic can't be
// done (not numbers, or dividing by 0).
func (t *tqTrace) operand(o tqOperand, sp *traceSpan) (any, bool) {
	switch x := o.(type) {
	case tqField:
		return t.get(sp, x)
	case tqValue:
		switch x.Kind {
		case "number", "duration":
			return x.N, true
		case "bool":
			return x.B, true
		case "nil":
			return nil, false
		}
		return x.S, true
	case *tqArith:
		l, ok1 := t.operand(x.L, sp)
		r, ok2 := t.operand(x.R, sp)
		a, isA := l.(float64)
		b, isB := r.(float64)
		if !ok1 || !ok2 || !isA || !isB || b == 0 && (x.Op == "/" || x.Op == "%") {
			return nil, false
		}
		switch x.Op {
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
		}
		return math.Pow(a, b), true
	}
	return nil, false
}

// tqCompare compares two values of the same type; a list matches when one of its items does (for != and !~, when
// none of them is equal or matches).
func tqCompare(op string, l, r any) bool {
	if list, ok := l.([]any); ok {
		return tqAny(op, list, func(e any, op string) bool { return tqCompare(op, e, r) })
	}
	if list, ok := r.([]any); ok {
		return tqAny(op, list, func(e any, op string) bool { return tqCompare(op, l, e) })
	}
	switch a := l.(type) {
	case string:
		b, ok := r.(string)
		return ok && tqOrder(op, strings.Compare(a, b))
	case float64:
		b, ok := r.(float64)
		return ok && tqOrder(op, cmp.Compare(a, b))
	case bool:
		b, ok := r.(bool)
		return ok && (op == "=" || op == "!=") && (a == b) == (op == "=")
	}
	return false
}

func tqAny(op string, list []any, f func(e any, op string) bool) bool {
	if pos := map[string]string{"!=": "=", "!~": "=~"}[op]; pos != "" {
		return !slices.ContainsFunc(list, func(e any) bool { return f(e, pos) })
	}
	return slices.ContainsFunc(list, func(e any) bool { return f(e, op) })
}

// holds says whether a filter takes a span: for one about events or links, whether it holds for one of them.
func (t *tqTrace) holds(f *tqFilter, sp *traceSpan) bool {
	if !f.ev && !f.ln {
		return t.cond(f.Cond, sp)
	}
	defer func() { t.ev, t.ln = nil, nil }()
	evs, lns := []*spanEvent{nil}, []*spanLink{nil} // none: its fields are missing
	if f.ev && len(sp.Events) > 0 {
		evs = evs[:0]
		for i := range sp.Events {
			evs = append(evs, &sp.Events[i])
		}
	}
	if f.ln && len(sp.Links) > 0 {
		lns = lns[:0]
		for i := range sp.Links {
			lns = append(lns, &sp.Links[i])
		}
	}
	for _, t.ev = range evs {
		for _, t.ln = range lns {
			if t.cond(f.Cond, sp) {
				return true
			}
		}
	}
	return false
}

func (t *tqTrace) cond(c tqCond, sp *traceSpan) bool {
	switch x := c.(type) {
	case nil:
		return true
	case *tqCondOp:
		if x.Op == "&&" {
			return t.cond(x.L, sp) && t.cond(x.R, sp)
		}
		return t.cond(x.L, sp) || t.cond(x.R, sp)
	case *tqNot:
		return !t.cond(x.C, sp)
	case *tqBool:
		return x.V
	case *tqCmp:
		return t.match(x, sp)
	case *tqCalc:
		l, ok1 := t.operand(x.L, sp)
		r, ok2 := t.operand(x.R, sp)
		return ok1 && ok2 && tqCompare(x.Op, l, r)
	}
	return false
}

// tqSpanset is a set of a trace's spans a query gives, with the values of by() that made it.
type tqSpanset struct {
	spans []*traceSpan
	by    []tqKV
}

type tqKV struct {
	key string
	val any // nil when the span had none
}

// union is every span of the spansets once, in the trace's order.
func (t *tqTrace) union(sets ...[]tqSpanset) []*traceSpan {
	in := map[*traceSpan]bool{}
	for _, ss := range sets {
		for _, s := range ss {
			for _, sp := range s.spans {
				in[sp] = true
			}
		}
	}
	var out []*traceSpan
	for _, sp := range t.spans {
		if in[sp] {
			out = append(out, sp)
		}
	}
	return out
}

func tqOne(spans []*traceSpan) []tqSpanset {
	if len(spans) == 0 {
		return nil
	}
	return []tqSpanset{{spans: spans}}
}

// eval is what a spanset expression gives on the trace.
func (t *tqTrace) eval(s tqSet) []tqSpanset {
	switch x := s.(type) {
	case *tqFilter:
		var out []*traceSpan
		for _, sp := range t.spans {
			if t.stopped() {
				return nil
			}
			if t.holds(x, sp) {
				out = append(out, sp)
			}
		}
		return tqOne(out)
	case *tqSetOp:
		l := t.eval(x.L)
		if len(l) == 0 && (x.Op == "&&" || tqStructural[x.Op] && x.Op[0] != '!') {
			return nil
		}
		r := t.eval(x.R)
		switch x.Op {
		case "||":
			return tqOne(t.union(l, r))
		case "&&":
			if len(r) == 0 {
				return nil
			}
			return tqOne(t.union(l, r))
		}
		return tqOne(t.related(x.Op, t.union(l), t.union(r)))
	case *tqPipe:
		ss := t.eval(x.In)
		for _, st := range x.Stages {
			if len(ss) == 0 {
				break
			}
			ss = t.stage(st, ss)
		}
		return ss
	}
	return nil
}

// ancestors calls f with each ancestor of sp, nearest first, until f returns true.
func (t *tqTrace) ancestors(sp *traceSpan, f func(*traceSpan) bool) bool {
	for range len(t.spans) { // a broken trace may loop
		if sp = t.byID[sp.ParentID]; sp == nil {
			return false
		}
		if f(sp) {
			return true
		}
	}
	return false
}

// below says if an ancestor of sp is in inL. It remembers the answer for sp and the spans on the way up in memo, so
// a trace's spans take one walk up in all.
func (t *tqTrace) below(sp *traceSpan, inL, memo map[*traceSpan]bool) bool {
	var path []*traceSpan
	under := false
	for range len(t.spans) + 1 { // a broken trace may loop
		if v, ok := memo[sp]; ok {
			under = v
			break
		}
		path = append(path, sp)
		p := t.byID[sp.ParentID]
		if p == nil {
			break
		}
		if inL[p] {
			under = true
			break
		}
		sp = p
	}
	for _, x := range path {
		memo[x] = under
	}
	return under
}

// related is the spans of r that stand in op's relation to a span of l (for !>, !>>, …: that don't; for &>, &>>, …:
// those, and the spans of l they stand in it to). Each takes time linear in the trace's spans.
func (t *tqTrace) related(op string, l, r []*traceSpan) []*traceSpan {
	if pos, neg := strings.CutPrefix(op, "!"); neg {
		in := map[*traceSpan]bool{}
		for _, sp := range t.related(pos, l, r) {
			in[sp] = true
		}
		return slices.DeleteFunc(slices.Clone(r), func(sp *traceSpan) bool { return in[sp] })
	}
	if pos, both := strings.CutPrefix(op, "&"); both {
		in := t.related(pos, l, r)
		back := map[string]string{">": "<", ">>": "<<", "<": ">", "<<": ">>", "~": "~"}[pos] // l's spans related to those
		return t.union([]tqSpanset{{spans: in}, {spans: t.related(back, in, l)}})
	}
	inL := map[*traceSpan]bool{}
	for _, sp := range l {
		inL[sp] = true
	}
	var keep func(sp *traceSpan) bool
	switch op {
	case ">":
		keep = func(sp *traceSpan) bool { return inL[t.byID[sp.ParentID]] }
	case ">>":
		memo := map[*traceSpan]bool{}
		keep = func(sp *traceSpan) bool { return t.below(sp, inL, memo) }
	case "<":
		parents := map[string]bool{}
		for _, sp := range l {
			parents[sp.ParentID] = true
		}
		keep = func(sp *traceSpan) bool { return parents[sp.SpanID] }
	case "<<":
		anc := map[*traceSpan]bool{}
		for _, sp := range l { // up to one marked already: its ancestors are too
			t.ancestors(sp, func(a *traceSpan) bool { done := anc[a]; anc[a] = true; return done })
		}
		keep = func(sp *traceSpan) bool { return anc[sp] }
	case "~":
		kids := map[string]int{}
		for _, sp := range l {
			if sp.ParentID != "" {
				kids[sp.ParentID]++
			}
		}
		keep = func(sp *traceSpan) bool {
			n := kids[sp.ParentID]
			if inL[sp] {
				n-- // a span isn't its own sibling
			}
			return sp.ParentID != "" && n > 0
		}
	}
	var out []*traceSpan
	for _, sp := range r {
		if t.stopped() {
			return nil
		}
		if keep(sp) {
			out = append(out, sp)
		}
	}
	return out
}

func (t *tqTrace) stage(st tqStage, ss []tqSpanset) []tqSpanset {
	var out []tqSpanset
	switch x := st.(type) {
	case *tqFilter:
		for _, s := range ss {
			var keep []*traceSpan
			for _, sp := range s.spans {
				if t.holds(x, sp) {
					keep = append(keep, sp)
				}
			}
			if len(keep) > 0 {
				out = append(out, tqSpanset{keep, s.by})
			}
		}
	case *tqAgg:
		for _, s := range ss {
			if v, ok := t.aggregate(x, s.spans); ok && tqOrder(x.Op, cmp.Compare(v, x.Val.N)) {
				out = append(out, s)
			}
		}
	case *tqFields:
		switch x.Fn {
		case "select":
			return ss
		case "coalesce":
			return tqOne(t.union(ss))
		}
		for _, s := range ss { // by: split each spanset by the fields' values
			groups := map[string]int{}
			for _, sp := range s.spans {
				by := slices.Clone(s.by)
				for _, f := range x.Fields {
					v, _ := t.get(sp, f)
					by = append(by, tqKV{f.String(), v})
				}
				key := fmt.Sprintf("%#v", by)
				i, ok := groups[key]
				if !ok {
					i = len(out)
					groups[key] = i
					out = append(out, tqSpanset{by: by})
				}
				out[i].spans = append(out[i].spans, sp)
			}
		}
	}
	return out
}

// aggregate is count() of the spans, or avg, min, max or sum of a field over those that have it (durations in ns).
func (t *tqTrace) aggregate(a *tqAgg, spans []*traceSpan) (float64, bool) {
	if a.Fn == "count" {
		return float64(len(spans)), true
	}
	var vs []float64
	for _, sp := range spans {
		if v, ok := t.num(sp, *a.Field, false); ok {
			vs = append(vs, v)
		}
	}
	if len(vs) == 0 {
		return 0, false
	}
	switch a.Fn {
	case "avg":
		return sum(vs) / float64(len(vs)), true
	case "min":
		return slices.Min(vs), true
	case "max":
		return slices.Max(vs), true
	}
	return sum(vs), true
}

// ---- what a query needs

// walkTQ calls f with every filter, stage, condition and field of the query.
func walkTQ(tq *tqQuery, f func(x any)) {
	var cond func(c tqCond)
	cond = func(c tqCond) {
		f(c)
		switch x := c.(type) {
		case *tqCondOp:
			cond(x.L)
			cond(x.R)
		case *tqNot:
			cond(x.C)
		case *tqCmp:
			f(x.Field)
		case *tqCalc:
			var operand func(o tqOperand)
			operand = func(o tqOperand) {
				switch y := o.(type) {
				case tqField:
					f(y)
				case *tqArith:
					operand(y.L)
					operand(y.R)
				}
			}
			operand(x.L)
			operand(x.R)
		}
	}
	var set func(s tqSet)
	set = func(s tqSet) {
		f(s)
		switch x := s.(type) {
		case *tqFilter:
			cond(x.Cond)
		case *tqSetOp:
			set(x.L)
			set(x.R)
		case *tqPipe:
			set(x.In)
			for _, st := range x.Stages {
				f(st)
				switch y := st.(type) {
				case *tqFilter:
					cond(y.Cond)
				case *tqAgg:
					if y.Field != nil {
						f(*y.Field)
					}
				case *tqFields:
					for _, fl := range y.Fields {
						f(fl)
					}
				}
			}
		}
	}
	set(tq.Set)
	if m := tq.Metrics; m != nil {
		if m.Field != nil {
			f(*m.Field)
		}
		for _, fl := range m.By {
			f(fl)
		}
		if m.Filter != nil {
			set(m.Filter)
		}
	}
}

// spanLevel says whether a query's metrics can be counted span by span: one filter, nothing about whole traces.
func (tq *tqQuery) spanLevel() bool {
	if _, ok := tq.Set.(*tqFilter); !ok {
		return false
	}
	simple := true
	walkTQ(tq, func(x any) {
		if f, ok := x.(tqField); ok && f.Scope == "" && tqTraceLevel[f.Name] {
			simple = false
		}
	})
	return simple
}

// fields are the fields the query looks at (its conditions, select and by), which search results show.
func (tq *tqQuery) fields() []tqField {
	var out []tqField
	walkTQ(tq, func(x any) {
		if f, ok := x.(tqField); ok && !slices.Contains(out, f) {
			out = append(out, f)
		}
	})
	return out
}

// leaves are the filters whose spans a query starts from (stages only narrow them down).
func tqLeaves(s tqSet) []*tqFilter {
	switch x := s.(type) {
	case *tqFilter:
		return []*tqFilter{x}
	case *tqSetOp:
		return append(tqLeaves(x.L), tqLeaves(x.R)...)
	case *tqPipe:
		return tqLeaves(x.In)
	}
	return nil
}

// streamMatch picks the span streams a query reads: those of every leaf. A condition all of a leaf's spans must meet
// on a resource attribute that a stream carries as a label (labelOf: service.name as service_name, and the span
// labels) skips the stream if its label says otherwise; streams without the label are read, as their spans may
// have the attribute anyway.
func streamMatch(s tqSet, labelOf func(labels map[string]string, attr string) string) func(labels map[string]string) bool {
	type must struct {
		attr string
		m    lqMatcher
	}
	var each [][]must
	for _, leaf := range tqLeaves(s) {
		var ms []must
		var walk func(c tqCond)
		walk = func(c tqCond) {
			switch x := c.(type) {
			case *tqCondOp:
				if x.Op == "&&" {
					walk(x.L)
					walk(x.R)
				}
			case *tqCmp:
				if x.Field.Scope == "resource" && x.Val.Kind == "string" && (x.Op == "=" || x.Op == "=~") {
					ms = append(ms, must{x.Field.Name, lqMatcher{Op: x.Op, Value: x.Val.S, Re: x.Re}})
				}
			}
		}
		walk(leaf.Cond)
		each = append(each, ms)
	}
	return func(labels map[string]string) bool {
		if labels["__kind"] != "span" {
			return false
		}
	leaves:
		for _, ms := range each {
			for _, m := range ms {
				if v, ok := labels[labelOf(labels, m.attr)]; ok && !m.m.Matches(v) {
					continue leaves
				}
			}
			return true
		}
		return false
	}
}

// spanLabel is the label of a span stream that carries a resource attribute, "" for none: service_name for
// service.name, else one the module's span labels setting makes from it.
func (ls *logStore) spanLabel(labels map[string]string, attr string) string {
	if attr == "service.name" {
		return "service_name"
	}
	tr, _ := ls.signalSpecs(labels["module"])
	for name, path := range tr.labels() {
		if cmp.Or(path, strings.ReplaceAll(name, "_", ".")) == attr {
			return name
		}
	}
	return ""
}

// loose says whether a span may be part of a query's answer: it meets a leaf's conditions (a leaf about whole
// traces takes every span; the whole trace decides later).
func loose(s tqSet) func(sp *traceSpan) bool {
	var leaves []*tqFilter
	for _, leaf := range tqLeaves(s) {
		traceLevel := false
		walkTQ(&tqQuery{Set: leaf}, func(x any) {
			if f, ok := x.(tqField); ok && f.Scope == "" && tqTraceLevel[f.Name] {
				traceLevel = true
			}
		})
		if traceLevel || leaf.Cond == nil {
			return func(*traceSpan) bool { return true }
		}
		leaves = append(leaves, leaf)
	}
	t := &tqTrace{}
	return func(sp *traceSpan) bool {
		return slices.ContainsFunc(leaves, func(f *tqFilter) bool { return t.holds(f, sp) })
	}
}

// ---- running on the store

// traceMargin widens a range when fetching whole traces, for spans that started before or after the matched ones.
const traceMargin = int64(10 * time.Minute)

// traceLookups is how many traces are fetched one by one, through the chunks' trace id filters; more are read in
// one pass over every span stream in the range.
const traceLookups = 50

// tqRun is one TraceQL query's run: a runQuery's store, visibility and range, and the spans it may still read.
type tqRun struct {
	*runQuery
	maxSpans int
	partial  bool // it stopped at maxSpans
	traces   int  // traces looked at
}

// traceQL starts a TraceQL run of q, held to the Spans read rule.
func (q *runQuery) traceQL() *tqRun {
	n := q.ls.rules.Load().MaxSpansRead
	if n <= 0 {
		n = math.MaxInt
	}
	return &tqRun{runQuery: q, maxSpans: int(min(n, math.MaxInt))}
}

// spanStreams are the span streams matching (nil: all) that the query may read.
func (q *tqRun) spanStreams(match func(labels map[string]string) bool) []*logStream {
	out := slices.DeleteFunc(q.ls.spanStreams(0, nil), func(s *logStream) bool { return match != nil && !match(s.labels) || !q.see(s) })
	q.stats.Streams = max(q.stats.Streams, len(out)) // whole-trace fetches read them again
	return out
}

// spans calls fn with each span of the streams in [from, to) (newest first if backward), counting what it reads,
// until fn returns false or the query has read its most spans (then partial is set). Given a trace id, it skips
// chunks whose filter says they don't hold it, and isn't held to the most: the filters bound what it reads.
func (q *tqRun) spans(ctx context.Context, streams []*logStream, from, to int64, backward bool, trace string, fn func(e *logEntry) bool) error {
	return q.ls.linesOf(ctx, streams, from, to, backward, trace, func(_ *logStream, e *logEntry) bool {
		if trace == "" && q.stats.Lines >= q.maxSpans {
			q.partial = true
			return false
		}
		q.stats.Lines++
		q.stats.Bytes += int64(len(e.line) + len(e.fields))
		return fn(e)
	})
}

// spanTraceID reads an entry's trace id without decoding the rest: it comes first in a span's fields.
func spanTraceID(e *logEntry) string {
	const prefix = `{"trace_id":"`
	if len(e.fields) >= len(prefix)+33 && bytes.HasPrefix(e.fields, []byte(prefix)) {
		return string(e.fields[len(prefix) : len(prefix)+32])
	}
	if sp, err := spanOf(e); err == nil {
		return sp.TraceID
	}
	return ""
}

// wholeTraces reads every span of the traces ids from [from, to) widened by traceMargin: a few by their ids, through
// the chunks' trace id filters, more in one pass. A trace holds as many spans as the query may read at most: past
// that, the rest of it is left out and the run is partial.
func (q *tqRun) wholeTraces(ctx context.Context, ids []string, from, to int64) (map[string][]*traceSpan, error) {
	want := map[string]bool{}
	out := map[string][]*traceSpan{}
	keep := func(e *logEntry) bool {
		if id := spanTraceID(e); want[id] { // a filter may be wrong, and heads hold every trace
			if len(out[id]) >= q.maxSpans {
				q.partial = true
				return len(want) > 1 // read by its id, the trace is done
			}
			if sp, err := spanOf(e); err == nil {
				out[id] = append(out[id], sp)
			}
		}
		return true
	}
	streams := q.spanStreams(nil)
	from, to = max(from-traceMargin, 0), min(to, math.MaxInt64-traceMargin)+traceMargin
	if len(ids) > traceLookups {
		for _, id := range ids {
			want[id] = true
		}
		return out, q.spans(ctx, streams, from, to, false, "", keep)
	}
	for _, id := range ids {
		clear(want)
		want[id] = true
		if err := q.spans(ctx, streams, from, to, false, id, keep); err != nil {
			return out, err
		}
	}
	return out, nil
}

// tqFound is a trace a search found.
type tqFound struct {
	*tqTrace
	id   string
	sets []tqSpanset
}

// search finds up to limit traces matching the query in the range, newest first. Spans of the query's streams are
// read newest first; each trace one may belong to is fetched whole and the query decides on it.
func (q *tqRun) search(ctx context.Context, tq *tqQuery, limit int) ([]*tqFound, error) {
	if tq.Metrics != nil {
		return nil, errors.New("a metrics query gives series, not traces: run it as a metrics query")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	streams := q.spanStreams(streamMatch(tq.Set, q.ls.spanLabel))
	may := loose(tq.Set)
	seen := map[string]bool{}
	var pending []string
	var found []*tqFound
	resolve := func() error {
		traces, err := q.wholeTraces(ctx, pending, q.from, q.to)
		for _, id := range pending {
			if spans := traces[id]; len(spans) > 0 && ctx.Err() == nil {
				q.traces++
				t := newTQTrace(spans)
				t.ctx = ctx
				if sets := t.eval(tq.Set); len(sets) > 0 && !t.halted {
					found = append(found, &tqFound{t, id, sets})
				}
			}
		}
		err = cmp.Or(err, ctx.Err())
		pending = pending[:0]
		return err
	}
	var ferr error
	err := q.spans(ctx, streams, q.from, q.to, true, "", func(e *logEntry) bool {
		id := spanTraceID(e)
		if id == "" || seen[id] {
			return true
		}
		sp, err := spanOf(e)
		if err != nil || !may(sp) {
			return true
		}
		seen[id] = true
		if pending = append(pending, id); len(pending) >= limit-len(found) {
			ferr = resolve()
		}
		return ferr == nil && len(found) < limit
	})
	if err == nil && ferr == nil && len(pending) > 0 {
		ferr = resolve()
	}
	if err = cmp.Or(ferr, err); err != nil && !q.partial {
		return nil, err
	}
	slices.SortStableFunc(found, func(a, b *tqFound) int { return cmp.Compare(b.start, a.start) })
	return found[:min(len(found), limit)], nil
}

// tqSampleTarget is how many values with (sample=true) keeps before halving the share of traces it looks at.
const tqSampleTarget = 100_000

// tqExemplars is the most exemplars a series gets: the first span in each tenth of the range.
const tqExemplars = 10

// metrics runs a metrics query: a series per by() value (and quantile or bucket), a point every step, each over
// the step before it, as LogQL's range functions do with a range of one step. With (sample=…), it looks at a share of
// the traces, picked by trace id (sample=true: halved as often as needed to keep tqSampleTarget values), and scales
// counts, rates and sums up to match.
func (q *tqRun) metrics(ctx context.Context, tq *tqQuery) (*queryResult, error) {
	m := tq.Metrics
	if m == nil {
		return nil, errors.New("a search gives traces, not series: end it with a metrics function like | rate()")
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	at := steps(q.from, q.to, q.step)
	from, to := at[0]-q.step+1, at[len(at)-1]+1
	share, adaptive, shift := 1.0, false, 0
	if v, ok := tq.Hints["sample"]; ok && v.Kind == "bool" {
		adaptive = v.B
	} else if ok {
		share = v.N
	}
	keep := func(h uint64) bool { return float64(h>>11) < share*(1<<53) && h&(1<<shift-1) == 0 }
	type series struct {
		labels  map[string]string
		samples []sample
		traces  []uint64 // each sample's trace's hash, for sampling
		ex      []exemplar
		slots   int // the tenths of the range that have an exemplar, as bits
	}
	all, over, kept := map[string]*series{}, false, 0
	put := func(labels map[string]string, t int64, v float64, h uint64, sp *traceSpan) {
		key := labelKey(labels)
		s := all[key]
		if s == nil {
			if len(all) >= maxQuerySeries && m.Fn != "compare" { // compare keeps its top values at the end
				over = true
				return
			}
			s = &series{labels: labels}
			all[key] = s
		}
		s.samples, s.traces = append(s.samples, sample{t, v}), append(s.traces, h)
		q.stats.Matched++
		if slot := min(max(int((t-from)*tqExemplars/max(to-from, 1)), 0), tqExemplars-1); sp != nil && s.slots&(1<<slot) == 0 {
			s.slots |= 1 << slot
			s.ex = append(s.ex, exemplar{sp.TraceID, sp.SpanID, t, v})
		}
		kept++
		for adaptive && kept > tqSampleTarget && shift < 63 { // half as many traces, and their values only
			shift, kept = shift+1, 0
			for _, s := range all {
				j := 0
				for i := range s.samples {
					if keep(s.traces[i]) {
						s.samples[j], s.traces[j] = s.samples[i], s.traces[i]
						j++
					}
				}
				s.samples, s.traces = s.samples[:j], s.traces[:j]
				kept += j
			}
		}
	}
	add := func(t *tqTrace, sp *traceSpan, h uint64) {
		if sp.Start < from || sp.Start >= to || !keep(h) {
			return
		}
		if m.Fn == "compare" {
			sel := t.holds(m.Filter, sp) && (m.From == 0 && m.To == 0 || sp.Start >= m.From && sp.Start < m.To)
			kind := map[bool]string{true: "selection", false: "baseline"}[sel]
			attr := func(key string, v any) {
				switch v.(type) {
				case string, float64, bool:
					put(map[string]string{"__meta_type": kind, key: text(v)}, sp.Start, 1, h, nil)
					put(map[string]string{"__meta_type": kind + "_total", key: ""}, sp.Start, 1, h, nil)
				}
			}
			for k, v := range sp.Attrs {
				attr("span."+k, v)
			}
			for k, v := range sp.Resource {
				attr("resource."+k, v)
			}
			for _, f := range []string{"name", "kind", "status"} {
				v, _ := t.get(sp, tqField{"", f})
				attr(f, v)
			}
			return
		}
		v := 1.0
		if m.Field != nil {
			var ok bool
			if v, ok = t.num(sp, *m.Field, true); !ok {
				return
			}
		}
		labels := map[string]string{}
		for _, f := range m.By {
			if x, ok := t.get(sp, f); ok {
				labels[f.String()] = text(x)
			}
		}
		if m.Fn == "histogram_over_time" { // powers of 2 (of ns for durations), as Tempo's buckets
			unit, b := 1.0, 0.0
			if fieldKind(*m.Field) == "duration" {
				unit = 1e9
			}
			if v > 0 {
				b = math.Exp2(math.Ceil(math.Log2(v*unit))) / unit
			}
			labels["__bucket"], v = lqFmtNum(b), 1
		}
		put(labels, sp.Start, v, h, sp)
	}
	hash := func(id string) uint64 { h, _ := traceHash(id); return h }
	streams := q.spanStreams(streamMatch(tq.Set, q.ls.spanLabel))
	var err error
	if tq.spanLevel() {
		f, t := tq.Set.(*tqFilter), &tqTrace{}
		err = q.spans(ctx, streams, from, to, false, "", func(e *logEntry) bool {
			if h := hash(spanTraceID(e)); keep(h) {
				if sp, err := spanOf(e); err == nil && t.holds(f, sp) {
					add(t, sp, h)
				}
			}
			return true
		})
	} else {
		may, seen := loose(tq.Set), map[string]bool{}
		var ids []string
		err = q.spans(ctx, streams, from, to, false, "", func(e *logEntry) bool {
			if id := spanTraceID(e); id != "" && !seen[id] && keep(hash(id)) {
				if sp, err := spanOf(e); err == nil && may(sp) {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			return true
		})
		var traces map[string][]*traceSpan
		if err == nil && len(ids) > 0 {
			traces, err = q.wholeTraces(ctx, ids, from, to)
		}
		for _, id := range ids {
			if err != nil {
				break
			}
			t, h := newTQTrace(traces[id]), hash(id)
			t.ctx = ctx
			for _, sp := range t.union(t.eval(tq.Set)) {
				add(t, sp, h)
			}
			err = ctx.Err()
		}
	}
	if q.partial {
		return nil, fmt.Errorf("the query reads over %d spans (Spans read): make the range shorter, the query narrower, or add with (sample=true)", q.maxSpans)
	}
	if err != nil {
		return nil, err
	}
	if m.Fn == "compare" { // each attribute's most frequent values, of the baseline and of the selection
		groups := map[string][]string{}
		for key, s := range all {
			if kind := s.labels["__meta_type"]; kind == "baseline" || kind == "selection" {
				for k := range s.labels {
					if k != "__meta_type" {
						groups[kind+" "+k] = append(groups[kind+" "+k], key)
					}
				}
			}
		}
		for _, keys := range groups {
			slices.SortFunc(keys, func(a, b string) int {
				return cmp.Or(cmp.Compare(len(all[b].samples), len(all[a].samples)), cmp.Compare(a, b))
			})
			for _, k := range keys[min(m.N, len(keys)):] {
				delete(all, k)
			}
		}
		over = len(all) > maxQuerySeries
	}
	if over {
		return nil, fmt.Errorf("the query gives over %d series: group by fewer fields", maxQuerySeries)
	}
	fn, qs := map[string]string{"rate": "rate", "count_over_time": "count_over_time", "histogram_over_time": "count_over_time",
		"avg_over_time": "avg_over_time", "min_over_time": "min_over_time", "max_over_time": "max_over_time",
		"sum_over_time": "sum_over_time", "quantile_over_time": "quantile_over_time", "compare": "count_over_time"}[m.Fn], []float64{0}
	if m.Qs != nil {
		qs = m.Qs
	}
	scale := 1.0
	if fn == "rate" || fn == "count_over_time" || fn == "sum_over_time" {
		scale = 1 / share / math.Exp2(float64(shift))
	}
	res := &queryResult{Kind: "series"}
	for _, s := range all {
		slices.SortStableFunc(s.samples, func(a, b sample) int { return cmp.Compare(a.t, b.t) })
		slices.SortFunc(s.ex, func(a, b exemplar) int { return cmp.Compare(a.T, b.T) })
		for _, phi := range qs {
			labels := s.labels
			if m.Qs != nil {
				labels = maps.Clone(labels)
				labels["p"] = lqFmtNum(phi)
			}
			p := rangeSeries(fn, s.samples, at, q.step, phi)
			if len(p) == 0 {
				continue
			}
			for i := range p {
				p[i].V *= scale
			}
			ex := slices.Clone(s.ex)
			for i := range ex { // a count's exemplar sits on its point: the first step whose window holds it
				if j, _ := slices.BinarySearchFunc(p, ex[i].T, func(pt metricPoint, t int64) int { return cmp.Compare(pt.T, t) }); (fn == "rate" || fn == "count_over_time") && j < len(p) {
					ex[i].V = p[j].V
				}
			}
			res.Series = append(res.Series, metricSeries{Labels: labels, Points: p, Exemplars: ex})
		}
	}
	if m.Top != "" {
		ex := map[string][]exemplar{}
		for _, sr := range res.Series {
			ex[labelKey(sr.Labels)] = sr.Exemplars
		}
		res.Series = kSeries(m.Top == "topk", m.K, res.Series, nil, false)
		for i := range res.Series {
			res.Series[i].Exemplars = ex[labelKey(res.Series[i].Labels)]
		}
	}
	sortSeries(res.Series)
	return res, nil
}

// runTraceQL runs a TraceQL metrics query as run does a LogQL one: recording rules and /api/spans/query use it.
func (q *runQuery) runTraceQL(ctx context.Context, tq *tqQuery) (*queryResult, error) {
	start := time.Now()
	if time.Duration(q.to-q.from) > 400*24*time.Hour {
		return nil, errors.New("a metrics query covers at most 400 days")
	}
	run := q.traceQL()
	res, err := run.metrics(ctx, tq)
	if err != nil {
		return nil, err
	}
	run.done(start)
	res.Stats = q.stats
	return res, nil
}

// done records how long the run took in its stats and the store's self-monitoring.
func (q *tqRun) done(start time.Time) {
	q.stats.Millis = time.Since(start).Milliseconds()
	q.ls.queries.Add(1)
	q.ls.queryMs.Add(q.stats.Millis)
}
