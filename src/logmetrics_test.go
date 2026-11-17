package unidash

import (
	"fmt"
	"math"
	"testing"
)

func points(ps []metricPoint) string {
	s := ""
	for _, p := range ps {
		s += fmt.Sprintf("%d:%g ", p.T/1e9, p.V)
	}
	return s
}

func TestRangeFunctions(t *testing.T) {
	var ss []sample
	for _, x := range [][2]float64{{1, 10}, {2, 20}, {3, 30}, {6, 60}, {7, 70}} {
		ss = append(ss, sample{int64(x[0] * 1e9), x[1]})
	}
	at := steps(0, 8e9, 2e9) // 0 2 4 6 8
	for _, c := range []struct {
		fn    string
		param float64
		want  string
	}{
		{"count_over_time", 0, "2:2 4:2 6:1 8:2 "}, // windows (t-3s, t]: 2 has 1,2; 4 has 2,3; 6 has 6; 8 has 6,7
		{"rate", 0, "2:10 4:16.666666666666668 6:20 8:43.333333333333336 "},
		{"sum_over_time", 0, "2:30 4:50 6:60 8:130 "},
		{"avg_over_time", 0, "2:15 4:25 6:60 8:65 "},
		{"max_over_time", 0, "2:20 4:30 6:60 8:70 "},
		{"first_over_time", 0, "2:10 4:20 6:60 8:60 "},
		{"last_over_time", 0, "2:20 4:30 6:60 8:70 "},
		{"quantile_over_time", 0.5, "2:15 4:25 6:60 8:65 "},
		{"stddev_over_time", 0, "2:5 4:5 6:0 8:5 "},
	} {
		if got := points(rangeSeries(c.fn, ss, at, 3e9, c.param)); got != c.want {
			t.Errorf("%s = %s, want %s", c.fn, got, c.want)
		}
	}
	if got := points(absentSeries([][]sample{ss}, at, 2e9)); got != "0:1 " {
		t.Errorf("absent_over_time = %s", got)
	}
	if q := quantile(0.9, []float64{1, 2, 3, 4, 5}); math.Abs(q-4.6) > 1e-9 {
		t.Errorf("quantile 0.9 = %g", q)
	}
}

func TestVectorAggregation(t *testing.T) {
	s := func(unit, agent string, vs ...float64) metricSeries {
		ms := metricSeries{Labels: map[string]string{"unit": unit, "agent": agent}}
		for i, v := range vs {
			ms.Points = append(ms.Points, metricPoint{int64(i) * 1e9, v})
		}
		return ms
	}
	in := []metricSeries{s("a", "desk", 1, 2), s("b", "desk", 10, 20), s("a", "nas", 100, 200)}
	by := func(op string, labels ...string) string {
		out := ""
		for _, ms := range vectorAggregate(op, in, labels, false, 2) {
			out += fmt.Sprint(ms.Labels, " ", points(ms.Points), "| ")
		}
		return out
	}
	if got := by("sum", "agent"); got != "map[agent:desk] 0:11 1:22 | map[agent:nas] 0:100 1:200 | " {
		t.Errorf("sum by agent: %s", got)
	}
	if got := by("count"); got != "map[] 0:3 1:3 | " {
		t.Errorf("count: %s", got)
	}
	if got := by("topk"); got != "map[agent:desk unit:b] 0:10 1:20 | map[agent:nas unit:a] 0:100 1:200 | " {
		t.Errorf("topk 2: %s", got)
	}
	if got := vectorAggregate("sum", in, []string{"unit"}, true, 0); len(got) != 2 {
		t.Errorf("sum without unit: %v", got)
	}
	gt := binaryScalar(">", in, 15, false, false)
	if len(gt) != 2 || points(gt[0].Points) != "1:20 " {
		t.Errorf("> 15 keeps values over it: %+v", gt)
	}
	if b := binaryScalar(">", in[:1], 1, false, true); points(b[0].Points) != "0:0 1:1 " {
		t.Errorf("> bool: %+v", b)
	}
	if d := binaryScalar("/", in[:1], 100, true, false); points(d[0].Points) != "0:100 1:50 " {
		t.Errorf("100 / x: %+v", d)
	}
	ratio := binaryVectors("/", in, []metricSeries{s("a", "desk", 2, 4)}, false)
	if len(ratio) != 1 || points(ratio[0].Points) != "0:0.5 1:0.5 " {
		t.Errorf("one to one: %+v", ratio)
	}
	if u := binaryVectors("unless", in, in[:1], false); len(u) != 2 {
		t.Errorf("unless: %+v", u)
	}
	if st := steps(0, 10, 3); fmt.Sprint(st) != "[0 3 6 9]" {
		t.Errorf("steps: %v", st)
	}
}
