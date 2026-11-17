package unidash

// Fuzz tests for the query languages, which any user who may read logs or spans writes: parsing, and running a log
// query's pipeline or a TraceQL query over traces, in bounded memory and time for the query's size.

import (
	"fmt"
	"testing"
	"time"
)

func FuzzLogQL(f *testing.F) {
	for _, q := range []string{
		`{feed="x"} |= "a" | logfmt | took_ms > 30 | line_format "{{.method}} {{ __line__ | upper }}"`,
		`{feed="x"} | json | label_format a="{{ repeat 3 .b }}" | line_format "{{ range $k, $v := . }}{{ $k }}={{ $v }} {{ end }}"`,
		`{feed="x"} | line_format "{{ regexReplaceAll \"(a+)\" __line__ \"[$1]\" }}{{ printf \"%5d\" 3 }}"`,
		`sum by (a) (rate({feed="x"} | regexp "(?P<a>\\w+)" | line_format "{{ range 3 }}x{{ end }}" [5m]))`,
		`{feed="x"} | line_format "{{ $x := \"ab\" }}{{ range 4 }}{{ $x = printf \"%s%s\" $x $x }}{{ end }}{{ $x }}"`,
		`{feed="x"} !~ "a|b" | pattern "<ip> - <_>" | keep ip | drop b`,
	} {
		f.Add(q, `level=info method=GET took_ms=42 msg="a b" {"b":"x"} 10.0.0.1 - aaa`)
	}
	f.Fuzz(func(t *testing.T, q, line string) {
		// each template stage renders within its budget, a few times that allocated
		boundedT(t, "logql", 64<<20+uint64(len(q))<<18+uint64(len(line))<<8, 5*time.Second, func() {
			e, err := parseLogQL(q)
			if err != nil {
				return
			}
			var le *lqLogExpr
			switch x := e.(type) {
			case *lqLogExpr:
				le = x
			case *lqRangeAgg:
				le = x.Log
			}
			if le == nil {
				return
			}
			steps, err := compilePipeline(le.Pipeline)
			if err != nil {
				return
			}
			for range 3 { // templates keep no state from line to line
				runSteps(steps, &lineCtx{ts: 1, line: line, labels: map[string]string{"feed": "x", "app": "shop"}})
			}
		})
	})
}

func FuzzTraceQL(f *testing.F) {
	for _, q := range []string{
		`{ name = "root" } >> { name = "a" }`, `{ .http.method = "GET" } && { status = error } | count() > 1`,
		`{ resource.service.name = "api" } !<< { kind = server } | by(name) | avg(duration) > 1ms`,
		`({ } ~ { name =~ "a.*" }) &> { } | select(span.db.system)`, `{ duration > 10ms || .cache.hit = true } | coalesce()`,
		`{ } !>> { } &<< { name != "x" }`,
	} {
		f.Add(q)
	}
	// a chain, a wide trace (one parent, many children) and a small real one
	wide := chainT(2)
	for i := range 2000 {
		sp := *wide[1]
		sp.SpanID = fmt.Sprintf("%016x", 1<<40+i)
		wide = append(wide, &sp)
	}
	traces := [][]*traceSpan{chainT(2000), wide, testTrace(1e18)}
	f.Fuzz(func(t *testing.T, q string) {
		tq, err := parseTraceQL(q)
		if err != nil || tq.Set == nil {
			return
		}
		for _, spans := range traces {
			tr := newTQTrace(spans)
			boundedT(t, "traceql", 64<<20+uint64(len(q))<<16, 5*time.Second, func() { tr.union(tr.eval(tq.Set)) })
			// filters and structural operators look at each span once per node of the query: linear, not quadratic
			if most := (len(q) + 2) * 2 * len(spans); tr.looked > most {
				t.Errorf("%d spans looked at %d times, over %d", len(spans), tr.looked, most)
			}
		}
	})
}
