package unidash

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
)

// pushedLines makes the lines that parse makes of pushHandler's JSON message, whatever the entries hold: invalid
// UTF-8, NUL bytes, labels too long to be labels, undeclared labels, fields of every JSON type, levels or none, times
// or none, lines past the longest.
func TestPushedLines(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
	text := func() string {
		return pick("GET /api 200", "level=error boom", `{"level":"warn","msg":"x"}`, "ERROR failed", "bad \xff\xfe utf8 \xed\xa0\x80",
			"nul\x00byte", "<b>&amp;</b>", "\u2028sep", "\ufffd valid replacement", strings.Repeat("long ", 300), "", "plain")
	}
	c := rcvConfig{kind: "loki", labels: map[string]bool{}}
	for _, l := range strings.Split(rcvDefaults["loki"][1], ",") {
		c.labels[l] = true
	}
	now := time.Now().UnixNano()
	var es []rcvEntry
	for range 3000 {
		e := rcvEntry{Line: text(), Labels: map[string]string{}}
		if r.IntN(4) > 0 {
			e.TS = rcvNanos(now - r.Int64N(1e12) + r.Int64N(2e12)) // some in the future, past futureLog
		}
		for _, k := range []string{"service_name", "job", "host", "container", "level", "detected_level", "pod", "team"} {
			if r.IntN(3) == 0 {
				e.Labels[k] = pick("api", "", "e", "WARNING", "4", strings.Repeat("x", 129), "a\x00b", "\xff", "db-1")
			}
		}
		if r.IntN(3) == 0 {
			e.Fields = map[string]any{"n": r.IntN(1000), "f": r.Float64() * 1e22, "b": true, "s": text(), "m": map[string]any{"k": []any{1, "two", nil}},
				"pod": "from fields", "big": int64(1) << 60}
		}
		c.keep(&e)
		es = append(es, e)
	}
	js := make([][]byte, len(es))
	for i := range es {
		js[i], _ = json.Marshal(es[i])
	}
	msg := append(append([]byte(`{"lines":[`), bytes.Join(js, []byte(","))...), "]}"...)
	want := pushManifest.Logs.parse(msg, now, 1000)
	got := pushedLines(es, now, 1000)
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("entry %d %+v:\n got %+v %s\nwant %+v %s", i, es[i], got[i], got[i].fields, want[i], want[i].fields)
		}
	}
}
