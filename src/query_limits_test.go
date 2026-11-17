package unidash

// What one query may cost: line templates, TraceQL's structural operators, steps.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestLineTemplateBudget(t *testing.T) {
	line := strings.Repeat("ab-", 20_000) // 60 KB
	render := func(src string) (string, error) {
		lt, err := newLineTemplate(src)
		if err != nil {
			return "", err
		}
		return lt.render(&lineCtx{line: line, labels: map[string]string{"app": "shop", "n": "3"}})
	}
	for _, src := range []string{
		`{{ repeat 5000000 (repeat 2000 "x") }}`,
		`{{ $x := repeat 4000 "x" }}{{ replace "x" $x $x }}`,
		`{{ replace "" "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" __line__ }}`,
		`{{ Replace __line__ "-" (repeat 200 "-") -1 }}`,
		`{{ regexReplaceAll "(.*)" __line__ (repeat 40 "$1") }}`,
		`{{ regexReplaceAllLiteral "" __line__ "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" }}`,
		`{{ printf "%999999d%999999d%999999d%999999d%999999d" 1 2 3 4 5 }}`,
		`{{ printf "%*d" 999999 1 }}{{ printf "%*d" 999999 1 }}`,
		`{{ $x := "ab" }}{{ range 40 }}{{ $x = printf "%s%s" $x $x }}{{ end }}{{ $x }}`,
		`{{ $x := "ab" }}{{ range 40 }}{{ $x = print $x $x }}{{ end }}{{ $x }}`,
		`{{ range 1000000000 }}{{ end }}`,
		`{{ range 100000 }}{{ range 100000 }}{{ end }}{{ end }}`,
		`{{ range 10000 }}{{ contains "zz" __line__ }}{{ end }}`,
		`{{ range 1000000 }}x{{ end }}`,
	} {
		var err error
		boundedT(t, src, 64<<20, 2*time.Second, func() { _, err = render(src) })
		if err == nil {
			t.Errorf("%s: want it stopped", src)
		}
	}
	for _, src := range []string{`{{ define "x" }}{{ template "x" }}{{ template "x" }}{{ end }}{{ template "x" }}`, `{{ block "b" . }}x{{ end }}`} {
		if _, err := newLineTemplate(src); err == nil {
			t.Errorf("%s: want refused", src)
		}
	}
	// What templates are for still works, ranges and regexes included.
	for src, want := range map[string]string{
		`{{ .app | upper }} {{ len __line__ }}`:                      "SHOP 60000",
		`{{ range $k, $v := . }}{{ $k }}={{ $v }} {{ end }}`:         "app=shop n=3 ",
		`{{ range $i, $e := fromJson "[1,2]" }}{{ $e }}{{ end }}`:    "12",
		`{{ range 3 }}x{{ end }}{{ printf "%05d" 42 }}`:              "xxx00042",
		`{{ repeat 3 "ab" }}{{ replace "a" "A" "banana" }}`:          "abababbAnAnA",
		`{{ regexReplaceAll "a(b)" "xabyab" "[$1]" }}`:               "x[b]y[b]",
		`{{ regexReplaceAllLiteral "-" (substr 0 6 __line__) "+" }}`: "ab+ab+",
	} {
		if got, err := render(src); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", src, got, err, want)
		}
	}
	// The regex functions give what the regexp package does, empty matches and all.
	for _, c := range [][3]string{{"a*", "baaac", "<$0>"}, {"", "abc", "-"}, {`(\w+)@(\w+)`, "x a@b c@d", "$2.$1"}, {"x*", "", "!"}, {"^", "ab", "^"}} {
		lt, _ := newLineTemplate(`{{ regexReplaceAll .re .s .repl }}|{{ regexReplaceAllLiteral .re .s .repl }}`)
		got, err := lt.render(&lineCtx{labels: map[string]string{"re": c[0], "s": c[1], "repl": c[2]}})
		re := regexp.MustCompile(c[0])
		if want := re.ReplaceAllString(c[1], c[2]) + "|" + re.ReplaceAllLiteralString(c[1], c[2]); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", c, got, err, want)
		}
	}
}

// chainT is a trace of n spans, each the child of the one before; the first is named root, the others a.
func chainT(n int) []*traceSpan {
	spans := make([]*traceSpan, n)
	for i := range spans {
		sp := &traceSpan{TraceID: strings.Repeat("1", 32), SpanID: fmt.Sprintf("%016x", i+1), Start: int64(i + 1), Name: "a"}
		if i > 0 {
			sp.ParentID = spans[i-1].SpanID
		} else {
			sp.Name = "root"
		}
		spans[i] = sp
	}
	return spans
}

func TestTraceQLStructuralLinear(t *testing.T) {
	tr := newTQTrace(chainT(100_000))
	for q, want := range map[string]int{
		`{ name = "root" } >> { name = "a" }`:  99_999,
		`{ name = "a" } << { name = "root" }`:  1,
		`{ name = "a" } << { name = "a" }`:     99_998,
		`{ name = "root" } !>> { name = "a" }`: 0,
		`{ name = "a" } !<< { }`:               1, // the last span is no one's ancestor
		`{ name = "root" } &>> { name = "a" }`: 100_000,
		`{ } ~ { }`:                            0,
	} {
		tq, err := parseTraceQL(q)
		if err != nil {
			t.Fatal(err)
		}
		var sets []tqSpanset
		boundedT(t, q, 256<<20, 3*time.Second, func() { sets = tr.eval(tq.Set) })
		if got := len(tr.union(sets)); got != want {
			t.Errorf("%s: %d spans, want %d", q, got, want)
		}
	}
	// A broken trace that loops ends too.
	loop := chainT(3)
	loop[0].ParentID = loop[2].SpanID
	tq, _ := parseTraceQL(`{ name = "root" } >> { }`)
	if got := len(newTQTrace(loop).union(newTQTrace(loop).eval(tq.Set))); got != 3 {
		t.Errorf("a loop: %d spans", got)
	}
	// A query whose context has ended stops.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tr = newTQTrace(chainT(100_000))
	tr.ctx = ctx
	tq, _ = parseTraceQL(`{ } >> { }`)
	if sets := tr.eval(tq.Set); len(sets) != 0 || !tr.halted {
		t.Errorf("an ended query: %d spansets, halted %v", len(sets), tr.halted)
	}
}

func TestQueryStep(t *testing.T) {
	const s = int64(time.Second)
	for v, want := range map[string]int64{"": s, "1e-3": int64(time.Millisecond), "1m": 60 * s, "1e300": 1e18} {
		if got, err := queryStep(v, 0, 10*s, s); err != nil || got != want {
			t.Errorf("step %q: %d, %v; want %d", v, got, err, want)
		}
	}
	for _, v := range []string{"1e-10", "0.0005", "0", "-1", "NaN", "x"} {
		if _, err := queryStep(v, 0, 1000*s, s); err == nil {
			t.Errorf("step %q: want refused", v)
		}
	}
	if _, err := queryStep("0.01", 0, 1000*s, s); err == nil {
		t.Error("100000 steps: want refused")
	}
}

// TestWholeTracesCap: a trace fetched whole holds as many spans as the Spans read rule lets a query read.
func TestWholeTracesCap(t *testing.T) {
	s, _ := queryRig(t)
	now := time.Now().UnixNano()
	id := strings.Repeat("ab", 16)
	var spans []traceSpan
	for i := range 30 {
		spans = append(spans, traceSpan{TraceID: id, SpanID: fmt.Sprintf("%016x", i+1), Start: now - int64(time.Minute) + int64(i), Dur: 1, Name: "a",
			Resource: map[string]any{"service.name": "api"}})
	}
	ls := s.hub.logs.Load()
	if _, err := ls.appendSpans(1, "desk/otel", "otlp", spans, nil); err != nil {
		t.Fatal(err)
	}
	for most, want := range map[int]int{10: 10, 100: 30} {
		q := (&runQuery{ls: ls, see: func(*logStream) bool { return true }, from: now - int64(time.Hour), to: now + int64(time.Hour)}).traceQL()
		q.maxSpans = most
		traces, err := q.wholeTraces(context.Background(), []string{id}, q.from, q.to)
		if err != nil || len(traces[id]) != want || q.partial != (want < 30) {
			t.Errorf("Spans read %d: %d spans, partial %v, %v", most, len(traces[id]), q.partial, err)
		}
	}
}
