package unidash

import (
	"encoding/json"
	"image/color"
	"testing"
	"time"
)

// TestReportHbar: an hbar chart draws a bar sideways for each row, as long as its value, not a line.
func TestReportHbar(t *testing.T) {
	var layout []map[string]any
	json.Unmarshal([]byte(`[{"element": "chart", "type": "hbar", "rows": "top", "x": "name", "series": [{"key": "n"}]}]`), &layout)
	var msg any
	json.Unmarshal([]byte(`{"top": [{"name": "alpha", "n": 10}, {"name": "beta", "n": 40}, {"name": "gamma", "n": 20}]}`), &msg)
	e := moduleElems(layout, &modData{msgs: []any{msg}, times: []int64{0}})[0]
	th := themeOf(map[string]string{}, "")
	c := newPNGCanvas(400, 150, 1, th.card)
	d := &dc{c: c, th: th, loc: time.UTC}
	d.chart(e, rect{0, 0, 400, 150})
	bar := th.paint("", 0, 1)
	long := func(y int) int { // how many of the row's pixels are the bar's
		n := 0
		for x := range 400 {
			r, g, b, _ := c.img.At(x, y).RGBA()
			if (color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}) == bar {
				n++
			}
		}
		return n
	}
	// the rows' middles: 126 px of rows from y 4, a third each
	a, b, g := long(25), long(67), long(109)
	if a < 10 || b < 3*a || g < a+a/2 || g > b {
		t.Errorf("bars of 10, 40 and 20 are %d, %d and %d px long", a, b, g)
	}
}

// TestReportFlameRecords: a flame graph of a records table draws the tree of the row its where picks.
func TestReportFlameRecords(t *testing.T) {
	var layout []map[string]any
	json.Unmarshal([]byte(`[{"element": "flame", "rows": "records:flames", "where": {"service": "api"}, "value": "tree"}]`), &layout)
	var rows []any
	json.Unmarshal([]byte(`[{"service": "web", "tree": {"names": ["total"], "nodes": [[0, 0, 1, 1]], "total": 1}},
		{"service": "api", "tree": {"names": ["total", "main.serve"], "nodes": [[0, 0, 0, 20], [1, 1, 20, 20]], "total": 20}}]`), &rows)
	md := &modData{records: map[string][]any{"flames": rows}}
	e := moduleElems(layout, md)[0]
	if e.flame == nil || e.flame.Total != 20 || len(e.flame.Nodes) != 2 {
		t.Fatalf("flame: %+v", e.flame)
	}
	md.records["flames"] = rows[:1] // no row of api's: nothing to draw
	if e := moduleElems(layout, md)[0]; e.flame != nil || e.value != nil {
		t.Errorf("no row, yet a flame graph: %+v", e.flame)
	}
}

// TestModcheckFlameRows:a flame graph of records rows reads its tree and its where in a row, not in the messages.
func TestModcheckFlameRows(t *testing.T) {
	el := map[string]any{"element": "flame", "rows": "records:flames", "where": map[string]any{"service": "{opt.service}"}, "value": "tree"}
	var got []string
	layoutRefs(el, func(path, rows string, hist bool) { got = append(got, path+" in "+rows) })
	want := []string{"records:flames in ", "tree in records:flames", "service in records:flames"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
