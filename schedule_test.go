package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseRules(t *testing.T) {
	rules, err := parseRules(`
# notes are fine
every 90m: press server/desk-power wake
at 23:30 mon-fri: press server/desk-power shutdown
at 7:05: press server/lights on level=40 room=hall
when desk/system temps.cpu >= 95.5 for 3, wait 1h: press server/desk-power shutdown
when pc/power online = false: press server/pc-power wake`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 5 || rules[0].every != 90*time.Minute || rules[1].hour != 23 || !rules[1].days[time.Friday] || rules[1].days[time.Saturday] ||
		!rules[2].days[time.Sunday] || rules[2].args["level"] != "40" || rules[2].args["room"] != "hall" ||
		rules[3].op != ">=" || rules[3].num != 95.5 || rules[3].times != 3 || rules[3].wait != time.Hour || strings.Join(rules[3].field, ".") != "temps.cpu" ||
		rules[4].isNum || rules[4].str != "false" {
		t.Fatalf("parsed wrong: %+v %+v %+v %+v %+v", rules[0], rules[1], rules[2], rules[3], rules[4])
	}
	for _, bad := range []string{
		"", "every: press server/x y", "every 0s: press server/x y", "every 1h press server/x y", "every 1h: press desk/power wake",
		"at 25:00: press server/x y", "at 9:00 funday: press server/x y", "when */system cpu > 1: press server/x y",
		"when desk/system cpu > hot: press server/x y", "sometimes: press server/x y",
	} {
		if _, err := parseRules(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if d, err := parseDuration("1d12h"); err != nil || d != 36*time.Hour {
		t.Errorf("1d12h: %v %v", d, err)
	}
}

func TestRuleTiming(t *testing.T) {
	r, _ := parseRule("at 23:30 mon-fri: press server/x y")
	fri := time.Date(2026, 11, 6, 23, 0, 0, 0, time.Local) // a Friday
	if got := r.nextAt(fri); got.Day() != 6 || got.Hour() != 23 || got.Minute() != 30 {
		t.Errorf("later the same Friday: %v", got)
	}
	if got := r.nextAt(fri.Add(time.Hour)); got.Weekday() != time.Monday {
		t.Errorf("after Friday's run comes Monday: %v", got)
	}

	// for 2, wait 1h: fires on the second hot message, not again while it stays hot, then again
	// after cooling down only once the hour has passed.
	w, _ := parseRule("when a/b temps.cpu > 90 for 2, wait 1h: press server/x off")
	now := time.Now()
	msg := func(c float64) any { return map[string]any{"temps": map[string]any{"cpu": c}} }
	steps := []struct {
		cpu   float64
		after time.Duration
		fire  bool
	}{{95, 0, false}, {96, 0, true}, {97, 0, false}, {50, 0, false}, {95, time.Minute, false}, {95, time.Minute, false},
		{50, 2 * time.Hour, false}, {95, 2 * time.Hour, false}, {95, 2 * time.Hour, true}}
	for i, st := range steps {
		if got := w.check(msg(st.cpu), now.Add(st.after)); got != st.fire {
			t.Fatalf("step %d (cpu %v): fired %v, want %v", i, st.cpu, got, st.fire)
		}
		if st.fire {
			w.Last = now.Add(st.after)
		}
	}
	if w.check(map[string]any{"other": 1}, now) || w.Value != nil {
		t.Error("a missing field doesn't meet the condition")
	}
	if v, ok := lookup(map[string]any{"disks": []any{map[string]any{"used": 3.0}}}, []string{"disks", "0", "used"}); !ok || v != 3.0 {
		t.Errorf("lookup into a list: %v %v", v, ok)
	}
}

// syncBuf is a bytes.Buffer safe to write from the scheduler while the test reads it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestSchedulerRun(t *testing.T) {
	g := newRig(t, func(st *State) {
		st.Instances["p"] = &Instance{Module: "probe", Settings: map[string]string{"mode": "fast"}}
		st.Instances["sched"] = &Instance{Module: "scheduler", RunAs: "kid"}
		st.Users["kid"] = &User{Modules: []string{"probe"}, Actions: []string{"probe/show"}, Dashboards: map[string]string{}}
	})
	rules, err := parseRules("when server/p mode = fast for 2: press server/p show\nevery 1s: press server/p peek")
	if err != nil {
		t.Fatal(err)
	}
	var out syncBuf
	ctx, cancel := context.WithCancel(g.ctx)
	s := &scheduler{base: g.url, token: g.s.sourceKey("sched"), rules: rules, client: http.DefaultClient, out: &out}
	done := make(chan bool)
	go func() { s.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	var state struct{ Rules []map[string]any }
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		json.Unmarshal([]byte(lines[len(lines)-1]), &state)
		if len(state.Rules) == 2 && state.Rules[0]["result"] != nil && state.Rules[1]["result"] != nil {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("the rules never ran: %s", out.String())
		}
	}
	if r := state.Rules[0]["result"].(string); !strings.HasPrefix(r, "pressed show: show role=server") || state.Rules[0]["state"] != "met" {
		t.Errorf("when rule: %v", state.Rules[0])
	}
	if r := state.Rules[1]["result"].(string); !strings.Contains(r, "failed") || !strings.Contains(r, "403") {
		t.Errorf("kid may not press peek, so the scheduler may not either: %v", state.Rules[1])
	}
	time.Sleep(300 * time.Millisecond) // the condition stays true: it must not press again
	presses := g.s.auditEntries(100, "what = ?", "Pressed Show on server/p")
	if len(presses) != 1 || presses[0].User != "kid" || presses[0].Via != "source sched" {
		t.Errorf("want one press, by kid through the scheduler: %+v", presses)
	}
}
