package unidash

import (
	"encoding/json"
	"image/color"
	"math"
	"os"
	"testing"
	"time"
)

// TestReportFieldMap: a worldMap of a weather grid draws its layer's colors (ui-map.js's, cold blue to warm red) at
// the report's hour, and reads the layer from the options.
func TestReportFieldMap(t *testing.T) {
	if defs := fieldDefs(); len(defs) < 6 || defs["temp"].Unit != "°C" {
		t.Fatalf("ui-map.js's FIELDS: %v", defs)
	}
	// 2×3 points around the North Sea: cold in the west, warm in the east; an hour later it's the other way round
	var msg any
	json.Unmarshal([]byte(`{"map": {"lat": [60, 50], "lon": [-10, 5, 20], "times": [1764500400, 1764504000],
		"units": {"temp": "°C", "wind": "km/h"}, "place": {"name": "Sea", "lat": 55, "lon": 5},
		"temp": [[-20, 5, 30, -20, 5, 30], [30, 5, -20, 30, 5, -20]],
		"wind": [[20, 20, 20, 20, 20, 20], [0, 0, 0, 0, 0, 0]], "windDir": [[270, 270, 270, 270, 270, 270], [0, 0, 0, 0, 0, 0]]}}`), &msg)
	var layout []map[string]any
	json.Unmarshal([]byte(`[{"element": "worldMap", "value": "map", "layer": "{opt.layer}"}]`), &layout)
	md := newModData([]any{msg}, nil, 0, 0, false)
	md.setOpts([]WidgetOption{{Key: "layer", Options: []any{"temp", "wind"}}}, map[string]any{"layer": "temp"})
	els := moduleElems(layout, md)
	if len(els) != 1 || optS(els[0].o, "layer") != "temp" || readField(els[0].value) == nil {
		t.Fatalf("elements: %+v", els)
	}
	th := themeOf(map[string]string{}, "")
	draw := func(to int64) func(x int) color.NRGBA {
		c := newPNGCanvas(400, 200, 1, th.card)
		d := &dc{c: c, th: th, loc: time.UTC, to: to * 1000}
		d.worldMap(els[0], rect{0, 0, 400, 200})
		if b, err := c.encode(); err == nil && os.Getenv("UNIDASH_SAVE_PNG") != "" {
			os.WriteFile(os.Getenv("UNIDASH_SAVE_PNG"), b, 0o644)
		}
		return func(x int) color.NRGBA {
			r, g, b, _ := c.img.At(x, 100).RGBA() // clear of the legend, the place and the arrows
			return color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}
		}
	}
	at := draw(1764500400 + 600)
	if w, e := at(8), at(392); !(w.B > w.R+40 && e.R > e.B+40) {
		t.Errorf("the first hour: west should be blue (%v), east red (%v)", w, e)
	}
	at = draw(1764504000 + 600)
	if w, e := at(8), at(392); !(w.R > w.B+40 && e.B > e.R+40) {
		t.Errorf("the next hour: west should be red (%v), east blue (%v)", w, e)
	}
	if readField(map[string]any{"IT": 3.0}) != nil || readField([]any{}) != nil {
		t.Error("countries' values or points aren't a grid")
	}
}

// TestCutRing: a ring across the date line is cut in two, each piece ending on its edge; others stay whole.
func TestCutRing(t *testing.T) {
	ring := [][2]float64{{170, 0}, {-170, 0}, {-170, 10}, {170, 10}, {170, 0}}
	pieces := cutRing(ring)
	if len(pieces) != 2 {
		t.Fatalf("pieces: %v", pieces)
	}
	for _, p := range pieces {
		for _, q := range p {
			if (q[0] > 0) != (p[0][0] > 0) {
				t.Errorf("a piece on both sides: %v", p)
			}
		}
	}
	if len(cutRing([][2]float64{{0, 0}, {10, 0}, {10, 10}, {0, 0}})) != 1 {
		t.Error("a ring away from the date line is cut")
	}
}

// TestReportFieldWorld: a grid of the whole world is drawn on the browser's Equal Earth map, its colors inside the
// earth's outline and none in the box's corners; and the projection goes back and forth.
func TestReportFieldWorld(t *testing.T) {
	for _, q := range [][2]float64{{0, 0}, {12.5, 41.9}, {-170, -55}, {179, 80}} {
		x, y := eeProject(q[0], q[1])
		th := eeTheta(y)
		if lon, lat := x*eeLonPer(th), eeLat(th); math.Abs(lon-q[0]) > 1e-6 || math.Abs(lat-q[1]) > 1e-6 {
			t.Errorf("%v comes back as %v, %v", q, lon, lat)
		}
	}
	var msg map[string]any
	json.Unmarshal([]byte(`{"lat": [84, 12, -60], "lon": [-180, -90, 0, 90], "times": [1764500400], "units": {"temp": "°C"},
		"temp": [[30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30, 30]]}`), &msg)
	th := themeOf(map[string]string{}, "")
	c := newPNGCanvas(400, 200, 1, th.card)
	(&dc{c: c, th: th, loc: time.UTC, to: 1764500400 * 1000}).worldMap(&elem{value: msg, o: map[string]any{"layer": "temp"}}, rect{0, 0, 400, 200})
	at := func(x, y int) color.NRGBA {
		r, g, b, _ := c.img.At(x, y).RGBA()
		return color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}
	}
	if mid, card := at(200, 120), (color.NRGBA{th.card.R, th.card.G, th.card.B, 255}); mid.R < mid.B+60 || at(3, 3) != card || at(396, 20) != card {
		t.Errorf("warm in the middle (%v), the card in the corners (%v, %v; the card %v)", mid, at(3, 3), at(396, 20), card)
	}
}

// TestReportMapSets: points of each set are drawn in their set's color, a given tone, else the chart colors in turn.
func TestReportMapSets(t *testing.T) {
	th := themeOf(map[string]string{}, "")
	c := newPNGCanvas(360, 142, 1, th.card)
	(&dc{c: c, th: th, loc: time.UTC}).worldMap(&elem{o: map[string]any{"sets": map[string]any{"Bad": "bad"}, "legend": false}, points: []mapPoint{
		{lat: 0, lon: -90, value: 1, set: "Bad"}, {lat: 0, lon: 90, value: 1, set: "Other"}}}, rect{0, 0, 360, 142})
	at := func(lon float64) color.NRGBA { // a dot's center: one pixel a degree, the equator 84 from the top
		r, g, b, _ := c.img.At(int(lon+180), 84).RGBA()
		return color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), 255}
	}
	if got, want := at(-90), (color.NRGBA{th.bad.R, th.bad.G, th.bad.B, 255}); got != want {
		t.Errorf("the Bad set's point is %v, not bad's %v", got, want)
	}
	if got, want := at(90), (color.NRGBA{th.series[0].R, th.series[0].G, th.series[0].B, 255}); got != want {
		t.Errorf("the first set without a color is %v, not the first chart color %v", got, want)
	}
}
