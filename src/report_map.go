package unidash

// worldMap, simplified for reports: the countries of web/world.json (TopoJSON) on a flat map, lit up by value, with
// points at their places, or a grid of the weather as colors with arrows. Country codes and centers, and the
// weather's colors, come from ui-map.js's own tables, so both read the same.
// shortcut: no links, zoom, highlight or glow; draw links as straight lines if reports need them.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"sync"
)

type country struct {
	num      string // ISO numeric id, as world.json has it
	lat, lon float64
}

// worldData are the countries' outlines by numeric id, in [lon, lat], and the table of codes.
var worldData = sync.OnceValues(func() (map[string][][][2]float64, map[string]country) {
	shapes, codes := map[string][][][2]float64{}, map[string]country{}
	if js, err := fs.ReadFile(webFiles, "web/ui-map.js"); err == nil {
		s := string(js)
		if i := strings.Index(s, "const COUNTRIES = `"); i >= 0 {
			s = s[i+len("const COUNTRIES = `"):]
			s, _, _ = strings.Cut(s, "`")
			for _, l := range strings.Split(s, "\n") {
				f := strings.Fields(l)
				if len(f) < 5 {
					continue
				}
				lat, _ := strconv.ParseFloat(f[3], 64)
				lon, _ := strconv.ParseFloat(f[4], 64)
				codes[f[0]] = country{num: strings.TrimLeft(f[1], "0"), lat: lat, lon: lon}
			}
		}
	}
	b, err := fs.ReadFile(webFiles, "web/world.json")
	if err != nil {
		return shapes, codes
	}
	var topo struct {
		Transform *struct{ Scale, Translate [2]float64 }
		Arcs      [][][2]float64
		Objects   map[string]struct {
			Geometries []struct {
				Type string
				ID   any
				Arcs json.RawMessage
			}
		}
	}
	if json.Unmarshal(b, &topo) != nil {
		return shapes, codes
	}
	arcs := make([][][2]float64, len(topo.Arcs)) // decoded: quantized and delta-encoded when there's a transform
	for i, a := range topo.Arcs {
		var x, y float64
		for _, p := range a {
			if topo.Transform != nil {
				x, y = x+p[0], y+p[1]
				arcs[i] = append(arcs[i], [2]float64{x*topo.Transform.Scale[0] + topo.Transform.Translate[0], y*topo.Transform.Scale[1] + topo.Transform.Translate[1]})
			} else {
				arcs[i] = append(arcs[i], p)
			}
		}
	}
	ring := func(ids []int) (out [][2]float64) {
		for _, id := range ids {
			a := id
			if id < 0 {
				a = ^id
			}
			if a >= len(arcs) {
				continue
			}
			pts := arcs[a]
			if id < 0 {
				for j := len(pts) - 1; j >= 0; j-- {
					out = append(out, pts[j])
				}
			} else {
				out = append(out, pts...)
			}
		}
		return out
	}
	for name, obj := range topo.Objects {
		if _, ok := topo.Objects["countries"]; ok && name != "countries" { // world-atlas has the land as one shape too, drawn over the countries
			continue
		}
		for _, g := range obj.Geometries {
			id := strings.TrimLeft(strings.Trim(jsonText(g.ID), `"`), "0")
			var polys [][][]int
			switch g.Type {
			case "Polygon":
				var p [][]int
				json.Unmarshal(g.Arcs, &p)
				polys = [][][]int{p}
			case "MultiPolygon":
				json.Unmarshal(g.Arcs, &polys)
			}
			for _, p := range polys {
				for _, r := range p {
					shapes[id] = append(shapes[id], ring(r))
				}
			}
		}
	}
	return shapes, codes
})

// jsonText is v as JSON, as JavaScript's JSON.stringify writes it (without Go's escaping of <, > and &).
func jsonText(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

func (d *dc) worldMap(e *elem, b rect) {
	if g := readField(e.value); g != nil {
		d.fieldMap(e, g, b)
		return
	}
	shapes, codes := worldData()
	// fit lon −180…180, lat −58…84 (no Antarctica) in b, keeping the map's proportions
	const top, bottom = 84.0, -58.0
	k := min(b.w/360, b.h/(top-bottom))
	ox, oy := b.x+(b.w-360*k)/2, b.y+(b.h-(top-bottom)*k)/2
	at := func(lon, lat float64) (float64, float64) {
		return ox + (lon+180)*k, oy + (top-min(max(lat, bottom), top))*k
	}
	hi := 0.0
	byNum := map[string]float64{}
	for code, v := range e.regions {
		hi = max(hi, v)
		if c, ok := codes[strings.ToUpper(code)]; ok {
			byNum[c.num] = v
		} else {
			byNum[strings.TrimLeft(code, "0")] = v
		}
	}
	land := mix(d.th.text, d.th.card, 0.09)
	tone := d.th.tone(cmp.Or(optS(e.o, "tone"), "accent"))
	d.c.clip(b)
	defer d.c.unclip()
	for id, rings := range shapes {
		col := land
		if v, ok := byNum[id]; ok && hi > 0 {
			col = mix(tone, d.th.card, 0.25+0.75*v/hi)
		}
		var p shape
		for _, r := range rings {
			for i, q := range r {
				x, y := at(q[0], q[1])
				if i == 0 {
					p.moveTo(x, y)
				} else {
					p.lineTo(x, y)
				}
			}
			p.close()
		}
		d.c.fill(p, col)
	}
	top5 := 0.0
	for _, pt := range e.points {
		top5 = max(top5, pt.value)
	}
	pc := d.th.tone(cmp.Or(optS(e.o, "pointColor"), optS(e.o, "tone"), "accent"))
	// each set of points in its color, as ui-map.js's: the sets option's tone, else the chart colors in turn
	given, _ := e.o["sets"].(map[string]any)
	setColor, sets, auto := map[string]color.NRGBA{}, []string{}, 0
	for _, pt := range e.points {
		if _, ok := setColor[pt.set]; pt.set != "" && !ok {
			if t, _ := given[pt.set].(string); t != "" {
				setColor[pt.set] = d.th.tone(t)
			} else {
				setColor[pt.set] = d.th.series[auto%8]
				auto++
			}
			sets = append(sets, pt.set)
		}
	}
	for _, pt := range e.points {
		pc := pc
		if c, ok := setColor[pt.set]; ok {
			pc = c
		}
		x, y := at(pt.lon, pt.lat)
		r := 3.0
		if top5 > 0 {
			r += 4 * math.Sqrt(pt.value/top5)
		}
		d.c.fill(circle(x, y, r*1.8), mix(pc, d.th.card, 0.25))
		d.c.fill(circle(x, y, r), pc)
	}
	if lx := b.x + 6; len(sets) > 0 && e.o["legend"] != false { // the sets' names in their colors, along the top
		for _, name := range sets {
			w := d.c.width(name, d.f(9))
			if lx+14+w > b.x+b.w {
				break
			}
			d.c.fill(circle(lx+4, b.y+10, 4), setColor[name])
			d.say(rect{lx + 11, b.y + 4, w + 2, 12}, name, d.f(9), d.th.muted, 0)
			lx += 24 + w
		}
	}
	if c := optS(e.o, "credit"); c != "" { // where its data came from, like IP places' "IP geolocation by DB-IP"
		d.say(rect{b.x, b.y + b.h - 12, b.w - 4, 12}, c, d.f(8), d.th.muted, 2)
	}
}

// countryCenter is a country code's place, for points given with at: 'IT'.
func countryCenter(code string) (country, bool) {
	_, codes := worldData()
	c, ok := codes[strings.ToUpper(code)]
	return c, ok
}

// ---- weather fields: a worldMap whose value is a grid of the weather, as ui-map.js draws it (readGrid there), drawn
// still: its layer's colors at the report's hour, the borders over them, and arrows where the wind blows (on the
// waves layer, where the waves run).

// fieldDef is one of ui-map.js's FIELDS, the layers it knows: read from there, so both draw the same colors.
type fieldDef struct {
	Name   string  `json:"name"`
	Unit   string  `json:"unit"`
	Digits int     `json:"digits"`
	Alpha  bool    `json:"alpha"`
	Stops  [][]any `json:"stops"`
}

var fieldDefs = sync.OnceValue(func() map[string]fieldDef {
	out := map[string]fieldDef{}
	if js, err := fs.ReadFile(webFiles, "web/ui-map.js"); err == nil {
		if _, s, ok := strings.Cut(string(js), "const FIELDS = JSON.parse(`"); ok {
			s, _, _ = strings.Cut(s, "`)")
			json.Unmarshal([]byte(s), &out)
		}
	}
	return out
})

// toFieldUnit converts a value to the unit its layer's colors are given in, as ui-map.js's TO does.
func toFieldUnit(unit string, v float64) float64 {
	switch unit {
	case "°F":
		return (v - 32) / 1.8
	case "in":
		return v * 25.4
	case "ft":
		return v * 0.3048
	case "km/h":
		return v / 3.6
	case "mph":
		return v * 0.44704
	case "kn":
		return v * 0.514444
	}
	return v
}

type field struct {
	m                      map[string]any
	ny, nx                 int
	lat0, dlat, lon0, dlon float64
	round                  bool // its columns go all the way round
	times                  []float64
}

// readField is v as a grid ({ lat, lon, times, <key>: [[values by point] by hour] }), or nil.
func readField(v any) *field {
	m, _ := v.(map[string]any)
	lat, lon := floatList(m["lat"]), floatList(m["lon"])
	if len(lat) < 2 || len(lon) < 2 {
		return nil
	}
	g := &field{m: m, ny: len(lat), nx: len(lon), lat0: lat[0], lon0: lon[0], times: floatList(m["times"])}
	g.dlat = (lat[g.ny-1] - lat[0]) / float64(g.ny-1)
	g.dlon = math.Mod(math.Mod(lon[g.nx-1]-lon[0], 360)+360, 360) / float64(g.nx-1)
	if g.dlat == 0 || !(g.dlon > 0) {
		return nil
	}
	g.round = g.dlon*float64(g.nx) > 359.9 // the column after the last would be the first again
	return g
}

// floatList is a JSON list as numbers, NaN for what isn't one.
func floatList(v any) []float64 {
	list, _ := v.([]any)
	out := make([]float64, len(list))
	for i, x := range list {
		if n, ok := x.(float64); ok {
			out[i] = n
		} else {
			out[i] = math.NaN()
		}
	}
	return out
}

// vals are key's values at hour h, point by point, NaN where there's none; nil when it hasn't any.
func (g *field) vals(key string, h int) []float64 {
	hours, _ := g.m[key].([]any)
	if h >= len(hours) {
		return nil
	}
	a := floatList(hours[h])
	if len(a) != g.ny*g.nx {
		return nil
	}
	return a
}

// at is the value at lon, lat between the four points around it, those with a value weighed alone (ui-map.js's
// bilinear); NaN outside the grid, up to a cell beyond its edge counting as the edge.
func (g *field) at(a []float64, lon, lat float64) float64 {
	fy, span := (lat-g.lat0)/g.dlat, g.dlon*float64(g.nx-1)
	dx := math.Mod(math.Mod(lon-g.lon0, 360)+360, 360)
	if !g.round && dx > span+(360-span)/2 {
		dx -= 360
	}
	fx := dx / g.dlon
	if a == nil || !(fy >= -1 && fy <= float64(g.ny)) || !g.round && !(fx >= -1 && fx <= float64(g.nx)) {
		return math.NaN()
	}
	fy = min(max(fy, 0), float64(g.ny-1))
	if !g.round {
		fx = min(max(fx, 0), float64(g.nx-1))
	}
	i, j := min(int(fy), g.ny-2), int(fx)
	ty, tx := fy-float64(i), fx-float64(j)
	col := func(j int) int {
		if g.round {
			return (j%g.nx + g.nx) % g.nx
		}
		return min(j, g.nx-1)
	}
	s, w := 0.0, 0.0
	for _, c := range [4]struct{ k, v float64 }{{(1 - ty) * (1 - tx), a[i*g.nx+col(j)]}, {(1 - ty) * tx, a[i*g.nx+col(j+1)]},
		{ty * (1 - tx), a[(i+1)*g.nx+col(j)]}, {ty * tx, a[(i+1)*g.nx+col(j+1)]}} {
		if !math.IsNaN(c.v) {
			s, w = s+c.v*c.k, w+c.k
		}
	}
	if w < 1e-6 {
		return math.NaN()
	}
	return s / w
}

// fieldColor is a layer's color for v (in the layer's unit), from its stops, as an opaque color over the card.
func (d *dc) fieldColor(def fieldDef, v float64) color.NRGBA {
	n := len(def.Stops)
	stop := func(i int) (float64, color.NRGBA) {
		s := def.Stops[i]
		at, _ := s[0].(float64)
		c, _ := s[1].(string)
		if c == "text" {
			a, _ := s[2].(float64)
			col := d.th.text
			col.A = uint8(a * 255)
			return at, col
		}
		col := parseHex(c)
		return at, col
	}
	k := 0
	for k < n-2 {
		if at, _ := stop(k + 1); v <= at {
			break
		}
		k++
	}
	a0, c0 := stop(k)
	a1, c1 := stop(k + 1)
	t := min(max((v-a0)/max(a1-a0, 1e-9), 0), 1)
	c := color.NRGBA{lerp8(c0.R, c1.R, t), lerp8(c0.G, c1.G, t), lerp8(c0.B, c1.B, t), lerp8(c0.A, c1.A, t)}
	opacity := 0.86
	if def.Alpha {
		opacity = 1
	}
	return mix(c, d.th.card, opacity)
}

func lerp8(a, b uint8, t float64) uint8 {
	return uint8(math.Round(float64(a) + (float64(b)-float64(a))*t))
}

// parseHex reads #rrggbb or #rrggbbaa.
func parseHex(s string) color.NRGBA {
	c := color.NRGBA{A: 255}
	for i, p := range []*uint8{&c.R, &c.G, &c.B, &c.A} {
		if n, err := strconv.ParseUint(s[min(len(s), 1+2*i):min(len(s), 3+2*i)], 16, 8); err == nil {
			*p = uint8(n)
		}
	}
	return c
}

func (d *dc) fieldMap(e *elem, g *field, b rect) {
	hour := 0 // the hour under way at the report's end
	for hour < len(g.times)-1 && (g.times[hour]+3600)*1000 <= float64(d.to) {
		hour++
	}
	// The area, on the browser's Equal Earth map: a region's grid filling the box (a little cut off rather than empty
	// edges), the world fitting in it. Like ui-map.js's target('field').
	latN, latS := max(g.lat0, g.lat0+g.dlat*float64(g.ny-1)), min(g.lat0, g.lat0+g.dlat*float64(g.ny-1))
	var area [4]float64 // projected: x0, y0, x1, y1
	if g.round {
		area = [4]float64{-eeX180, eeY(latN), eeX180, eeY(latS)}
	} else {
		area = [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
		lon1 := g.lon0 + g.dlon*float64(g.nx-1)
		for i := range 9 {
			lon, lat := g.lon0+(lon1-g.lon0)*float64(i)/8, latS+(latN-latS)*float64(i)/8
			for _, q := range [][2]float64{{lon, latS}, {lon, latN}, {g.lon0, lat}, {lon1, lat}} {
				x, y := eeProject(q[0], q[1])
				area = [4]float64{min(area[0], x), min(area[1], y), max(area[2], x), max(area[3], y)}
			}
		}
		area[0], area[2] = max(area[0], -eeX180), min(area[2], eeX180) // shortcut: as in the browser, a region across the date line shows its side of it
	}
	k := max(b.w/(area[2]-area[0]), b.h/(area[3]-area[1]))
	if g.round {
		k = min(b.w/(area[2]-area[0]), b.h/(area[3]-area[1]))
	}
	mx, my, cx, cy := (area[0]+area[2])/2, (area[1]+area[3])/2, b.x+b.w/2, b.y+b.h/2
	at := func(lon, lat float64) (float64, float64) {
		x, y := eeProject(lon, lat)
		return cx + (x-mx)*k, cy + (y-my)*k
	}
	d.c.clip(b)
	defer d.c.unclip()

	layer, units, defs := optS(e.o, "layer"), map[string]string{}, fieldDefs()
	if u, ok := g.m["units"].(map[string]any); ok {
		for k, v := range u {
			units[k], _ = v.(string)
		}
	}
	def, known := defs[layer]
	conv := func(v float64) float64 {
		if known {
			return toFieldUnit(units[layer], v)
		}
		return v
	}
	a, lo, hi := g.vals(layer, hour), math.Inf(1), math.Inf(-1)
	for _, v := range a {
		if !math.IsNaN(v) {
			lo, hi = min(lo, v), max(hi, v)
		}
	}
	if !known && lo <= hi { // a layer ui-map.js doesn't know: faint to full accent, low to high
		acc := d.th.accent
		def = fieldDef{Name: layer, Digits: -1, Stops: [][]any{{lo, fmt.Sprintf("#%02x%02x%02x1e", acc.R, acc.G, acc.B)}, {hi, fmt.Sprintf("#%02x%02x%02xe6", acc.R, acc.G, acc.B)}}}
	}
	if lo <= hi && len(def.Stops) > 1 {
		// One sample a CSS pixel, as an image the renderers stretch smoothly over the box: no seams or steps, and small.
		w, h := max(1, min(int(math.Ceil(b.w)), 1600)), max(1, min(int(math.Ceil(b.h)), 1600))
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		for j := range h {
			py := my + (b.y+(float64(j)+0.5)*b.h/float64(h)-cy)/k
			if py < area[1] || py > area[3] {
				continue
			}
			t := eeTheta(py)
			lat, per := eeLat(t), eeLonPer(t)
			x0, x1 := max(area[0], -180/per), min(area[2], 180/per) // the colors' ends on this row: the box's, or the earth's
			for i := range w {
				px := mx + (b.x+(float64(i)+0.5)*b.w/float64(w)-cx)/k
				if px < x0 || px > x1 {
					continue
				}
				if v := g.at(a, px*per, lat); !math.IsNaN(v) {
					img.SetNRGBA(i, j, d.fieldColor(def, conv(v)))
				}
			}
		}
		d.c.image(b, img)
	}

	// The borders over the colors; on the waves layer the land hides them, as the sea has the waves. See-through colors
	// (rain, clouds) get the land faintly over them, as the browser has it under them, to tell land from sea.
	shapes, _ := worldData()
	edge, ground, tint := mix(d.th.text, d.th.card, 0.42), mix(d.th.text, d.th.card, 0.1), d.th.text
	tint.A = 23 // --land: the text at 9%
	for _, rings := range shapes {
		var p shape
		for _, r := range rings {
			for _, piece := range cutRing(r) {
				for i, q := range piece {
					if x, y := at(q[0], q[1]); i == 0 {
						p.moveTo(x, y)
					} else {
						p.lineTo(x, y)
					}
				}
				p.close()
			}
		}
		if layer == "wave" {
			d.c.fill(p, ground)
		} else if def.Alpha {
			d.c.fill(p, tint)
		}
		d.c.stroke(p, edge, 0.6)
	}

	// Arrows where the wind blows (or the waves run, at sea), longer the stronger, every so many pixels.
	sp, dir, toMS := g.vals("wind", hour), g.vals("windDir", hour), func(v float64) float64 { return toFieldUnit(units["wind"], v) }
	if layer == "wave" {
		sp, dir, toMS = g.vals("wavePeriod", hour), g.vals("waveDir", hour), func(v float64) float64 { return v * 0.8 }
	}
	if sp != nil && dir != nil {
		u, v := make([]float64, len(sp)), make([]float64, len(sp))
		for i := range sp { // the direction is where it comes from
			s := toMS(sp[i])
			u[i], v[i] = -s*math.Sin(dir[i]*math.Pi/180), -s*math.Cos(dir[i]*math.Pi/180)
		}
		ink := mix(d.th.text, d.th.card, 0.8)
		const step = 34.0
		for y := b.y + step/2; y < b.y+b.h; y += step {
			py := my + (y-cy)/k
			t := eeTheta(py)
			lat, per := eeLat(t), eeLonPer(t)
			for x := b.x + step/2; x < b.x+b.w; x += step {
				px := mx + (x-cx)/k
				lon := px * per
				if py < area[1] || py > area[3] || px < area[0] || px > area[2] || math.Abs(lon) > 180 {
					continue
				}
				ue, vn := g.at(u, lon, lat), g.at(v, lon, lat)
				s := math.Hypot(ue, vn)
				if math.IsNaN(s) || s < 0.3 {
					continue
				}
				// the arrow's way on the map, which turns with the meridians away from the middle
				x1, y1 := at(lon+ue/s*0.1/max(math.Cos(lat*math.Pi/180), 0.15), lat+vn/s*0.1)
				x0, y0 := at(lon, lat)
				l, n := min(6+s*1.1, 24)/2, math.Hypot(x1-x0, y1-y0)
				if n == 0 {
					continue
				}
				dx, dy := (x1-x0)/n*l, (y1-y0)/n*l
				d.c.stroke(line([2]float64{x - dx, y - dy}, [2]float64{x + dx, y + dy}), ink, 1)
				hx, hy := x+dx, y+dy // the head: two short strokes back from the tip
				for _, sgn := range []float64{1, -1} {
					c, sn := math.Cos(sgn*0.5), math.Sin(sgn*0.5)
					bx, by := -(dx*c-dy*sn)/l*4, -(dx*sn+dy*c)/l*4
					d.c.stroke(line([2]float64{hx, hy}, [2]float64{hx + bx, hy + by}), ink, 1)
				}
			}
		}
	}

	// The place, and the legend: the layer's colors over the values it has.
	if p, ok := g.m["place"].(map[string]any); ok {
		if plat, ok1 := p["lat"].(float64); ok1 {
			if plon, ok2 := p["lon"].(float64); ok2 {
				x, y := at(plon, plat)
				d.c.fill(circle(x, y, 4.5), d.th.card)
				d.c.fill(circle(x, y, 3), d.th.text)
				d.c.text(x+7, y+4, optS(p, "name"), d.bold(10), d.th.text)
			}
		}
	}
	if lo <= hi && len(def.Stops) > 1 {
		f := d.f(10)
		digits := def.Digits
		if !known {
			digits = -1
		}
		name, l, h := cmp.Or(def.Name, layer), fmtNum(lo, digits, ""), fmtNum(hi, digits, units[layer])
		w := d.c.width(name, d.bold(10)) + d.c.width(l, f) + d.c.width(h, f) + 80
		x, y := b.x+6, b.y+b.h-22
		d.c.fill(box(rect{x, y, w, 16}, 4), mix(d.th.card, d.th.text, 0.85))
		d.c.text(x+6, y+12, name, d.bold(10), d.th.text)
		x += 10 + d.c.width(name, d.bold(10))
		d.c.text(x, y+12, l, f, d.th.muted)
		x += d.c.width(l, f) + 4
		for i := range 6 {
			d.c.fill(box(rect{x + float64(i)*8, y + 4, 8.4, 8}, 0), d.fieldColor(def, conv(lo+(hi-lo)*(float64(i)+0.5)/6)))
		}
		d.c.text(x+52, y+12, h, f, d.th.muted)
	}
}

// Equal Earth, as ui-map.js projects (Šavrič, Patterson and Jenny, 2018): eeProject is lon, lat in degrees to x right,
// y down; eeTheta is its auxiliary angle for a y, eeLat that angle's latitude and eeLonPer the degrees of longitude per
// x on its line, which turn a point of the map back into lon, lat.
const eeA1, eeA2, eeA3, eeA4 = 1.340264, -0.081106, 0.000893, 0.003796

var eeM, eeX180 = math.Sqrt(3) / 2, 0.0

func init() { eeX180, _ = eeProject(180, 0) }

func eeProject(lon, lat float64) (float64, float64) {
	t := math.Asin(eeM * math.Sin(lat*math.Pi/180))
	t2 := t * t
	t6 := t2 * t2 * t2
	return 100 * lon * math.Pi / 180 * math.Cos(t) / (eeM * (eeA1 + 3*eeA2*t2 + t6*(7*eeA3+9*eeA4*t2))), -100 * t * (eeA1 + eeA2*t2 + t6*(eeA3+eeA4*t2))
}

func eeY(lat float64) float64 { _, y := eeProject(0, lat); return y }

func eeTheta(y float64) float64 {
	t := min(max(-y/100/eeA1, -1.0471), 1.0471)
	for range 12 { // Newton's method: y only depends on it
		t2 := t * t
		t6 := t2 * t2 * t2
		d := (-100*t*(eeA1+eeA2*t2+t6*(eeA3+eeA4*t2)) - y) / (-100 * (eeA1 + 3*eeA2*t2 + t6*(7*eeA3+9*eeA4*t2)))
		t = min(max(t-d, -1.0472), 1.0472)
		if math.Abs(d) < 1e-9 {
			break
		}
	}
	return t
}

func eeLat(t float64) float64 { return math.Asin(min(max(math.Sin(t)/eeM, -1), 1)) * 180 / math.Pi }

func eeLonPer(t float64) float64 {
	t2 := t * t
	t6 := t2 * t2 * t2
	return eeM * (eeA1 + 3*eeA2*t2 + t6*(7*eeA3+9*eeA4*t2)) / (100 * math.Pi / 180 * math.Cos(t))
}

// cutRing splits a ring that wraps across the date line into a piece on each side, each closed along the edge, as
// ui-map.js's cut does: world-atlas leaves a few whole, like Russia's. One crossing an odd number of times goes round
// a pole and stays as it is.
func cutRing(ring [][2]float64) [][][2]float64 {
	jump := func(i int) bool { return math.Abs(ring[i+1][0]-ring[i][0]) > 180 }
	n := 0
	for i := 0; i+1 < len(ring); i++ {
		if jump(i) {
			n++
		}
	}
	if n == 0 || n%2 == 1 {
		return [][][2]float64{ring}
	}
	var pieces [][][2]float64
	var cur [][2]float64
	for i := 0; i+1 < len(ring); i++ {
		p, q := ring[i], ring[i+1]
		cur = append(cur, p)
		if !jump(i) {
			continue
		}
		e := -180.0
		if p[0] > 0 {
			e = 180
		}
		lat := p[1]
		if dx := q[0] + 2*e - p[0]; dx != 0 { // 0: both on the edge
			lat = p[1] + (e-p[0])/dx*(q[1]-p[1])
		}
		pieces = append(pieces, append(cur, [2]float64{e, lat}))
		cur = [][2]float64{{-e, lat}}
	}
	pieces[0] = append(cur, pieces[0]...) // the last stretch runs on into the first
	return pieces
}
