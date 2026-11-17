package unidash

// worldMap, simplified for reports: the countries of web/world.json (TopoJSON) on a flat map, lit up by value, with
// points at their places. Country codes and centers come from ui-map.js's own table, so both read the same codes.
// shortcut: no links, zoom, highlight or glow; draw links as straight lines if reports need them.

import (
	"cmp"
	"encoding/json"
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
	for _, obj := range topo.Objects {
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
	for _, pt := range e.points {
		x, y := at(pt.lon, pt.lat)
		r := 3.0
		if top5 > 0 {
			r += 4 * math.Sqrt(pt.value/top5)
		}
		d.c.fill(circle(x, y, r*1.8), mix(pc, d.th.card, 0.25))
		d.c.fill(circle(x, y, r), pc)
	}
}

// countryCenter is a country code's place, for points given with at: 'IT'.
func countryCenter(code string) (country, bool) {
	_, codes := worldData()
	c, ok := codes[strings.ToUpper(code)]
	return c, ok
}
