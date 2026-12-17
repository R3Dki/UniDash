package unidash

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

// TestNetTreeLayout: a network hangs from its ISP whichever way its links point, parents over their children, a
// loop left out of the tree, and nodes with no links on a row of their own at the bottom.
func TestNetTreeLayout(t *testing.T) {
	nodes := []netNode{{id: "h1"}, {id: "sw", kind: "switch"}, {id: "h2"}, {id: "r", kind: "router"}, {id: "isp", kind: "isp"}, {id: "lone"}}
	links := []netLink{{from: "sw", to: "h1"}, {from: "h2", to: "sw"}, {from: "r", to: "sw"}, {from: "isp", to: "r"}, {from: "h2", to: "r"}}
	p := netTreeLayout(nodes, links)
	if p["isp"][1] != 0 || p["r"][1] >= p["sw"][1] || p["lone"][1] != 1 {
		t.Errorf("rows: isp %v, router %v, switch %v, lone %v", p["isp"], p["r"], p["sw"], p["lone"])
	}
	// h2 links to the router too: it hangs from the router (the nearer way to the root), beside the switch
	if p["h2"][1] != p["sw"][1] || p["h1"][1] <= p["sw"][1] {
		t.Errorf("h2 %v should be on the switch's row %v, h1 %v under it", p["h2"], p["sw"], p["h1"])
	}
	if math.Abs(p["r"][0]-(p["sw"][0]+p["h2"][0])/2) > 1e-9 || p["isp"][0] != p["r"][0] {
		t.Errorf("parents sit over their children: isp %v, router %v, switch %v, h2 %v", p["isp"], p["r"], p["sw"], p["h2"])
	}
}

// TestNetGroups: a node's leaves, when it has enough, are one node with one link carrying their total.
func TestNetGroups(t *testing.T) {
	nodes := []netNode{{id: "sw"}, {id: "up"}, {id: "isp"}}
	links := []netLink{{from: "up", to: "sw"}, {from: "isp", to: "up"}}
	for i := range 10 {
		n := netNode{id: fmt.Sprint("h", i)}
		if i == 3 {
			n.tone = "warn"
		}
		nodes = append(nodes, n)
		links = append(links, netLink{from: n.id, to: "sw", value: 2, hasValue: true})
	}
	ns, ls := netGroups(nodes, links, 8)
	if len(ns) != 4 || ns[3].label != "10 hosts" || ns[3].tone != "warn" || len(ns[3].group) != 10 {
		t.Fatalf("nodes: %+v", ns)
	}
	if len(ls) != 3 || ls[2].from != "sw" || ls[2].to != ns[3].id || ls[2].value != 20 {
		t.Errorf("links: %+v", ls)
	}
	if ns, _ := netGroups(nodes, links, 11); len(ns) != 13 {
		t.Errorf("fewer leaves than the least: %d nodes", len(ns))
	}
}

// TestNetDraw: a network of a few hundred nodes draws, its root's ring where the tree puts it.
func TestNetDraw(t *testing.T) {
	th := themeOf(map[string]string{}, "")
	c := newPNGCanvas(600, 400, 1, th.card)
	d := &dc{c: c, th: th, loc: time.UTC}
	g := &netGraph{nodes: []netNode{{id: "isp", label: "ISP", kind: "isp"}, {id: "r", label: "router", kind: "router", tone: "bad", stats: []netStat{{"Loss", "7%", "bad"}}}}}
	g.links = []netLink{{from: "isp", to: "r", kind: "wifi", label: "wan"}}
	for s := range 4 {
		g.nodes = append(g.nodes, netNode{id: fmt.Sprint("s", s), label: fmt.Sprint("switch ", s)})
		g.links = append(g.links, netLink{from: "r", to: fmt.Sprint("s", s), kind: "virtual"})
		for h := range 60 {
			g.nodes = append(g.nodes, netNode{id: fmt.Sprint("h", s, h), label: "host", sub: "10.0.0.1"})
			g.links = append(g.links, netLink{from: fmt.Sprint("s", s), to: fmt.Sprint("h", s, h), value: 1, hasValue: true})
		}
	}
	d.netDraw(&elem{kind: "network", net: g, o: map[string]any{}}, rect{0, 0, 600, 400})
	// the ISP is at the top, in the middle: its ring 18px around (300, 26)
	r, gg, b, _ := c.img.At(300, 26-18).RGBA()
	bg, _, _, _ := c.img.At(5, 5).RGBA()
	if r == bg && gg == bg && b == bg {
		t.Error("no ring drawn at the root")
	}
	d.netDraw(&elem{kind: "network", net: &netGraph{}, o: map[string]any{}}, rect{0, 0, 600, 400}) // nothing to show: says so
}

// A theme's glow and guess fade reach a report: a guessed link is fainter than a sure one, and a glow paints beside
// the line where there was nothing.
func TestNetLinkLook(t *testing.T) {
	th := themeOf(map[string]string{"sheet": ".ui-network { --link-glow: 6px; --link-guess: 0.3; --link-glow-color: #ff0000 }"}, "")
	if th.linkGlow != 6 || th.linkGuess != 0.3 || th.linkGlowColor == nil || th.linkGlowColor.R != 255 {
		t.Fatalf("theme: glow %v guess %v color %v", th.linkGlow, th.linkGuess, th.linkGlowColor)
	}
	draw := func(th *theme, guess bool) *pngCanvas {
		c := newPNGCanvas(400, 300, 1, th.card)
		d := &dc{c: c, th: th, loc: time.UTC}
		g := &netGraph{nodes: []netNode{{id: "a", label: "a", x: 0.5, y: 0, placed: true}, {id: "b", label: "b", x: 0.5, y: 1, placed: true}},
			links: []netLink{{from: "a", to: "b", kind: "cable", guess: guess}}}
		d.netDraw(&elem{kind: "network", net: g, o: map[string]any{}}, rect{0, 0, 400, 300})
		return c
	}
	plain := themeOf(map[string]string{}, "")
	dist := func(c *pngCanvas, x, y int) int { // how far a pixel is from the card
		r, g, b, _ := c.img.At(x, y).RGBA()
		cr, cg, cb := int(plain.card.R), int(plain.card.G), int(plain.card.B)
		abs := func(n int) int { return max(n, -n) }
		return abs(int(r>>8)-cr) + abs(int(g>>8)-cg) + abs(int(b>>8)-cb)
	}
	sure, guessed := draw(plain, false), draw(plain, true)
	if dist(guessed, 200, 150) >= dist(sure, 200, 150) {
		t.Errorf("a guess isn't fainter: %d vs %d", dist(guessed, 200, 150), dist(sure, 200, 150))
	}
	glowing := draw(themeOf(map[string]string{"sheet": ".ui-network { --link-glow: 6px }"}, ""), false)
	if dist(sure, 204, 150) != 0 || dist(glowing, 204, 150) == 0 {
		t.Errorf("glow beside the line: %d without, %d with", dist(sure, 204, 150), dist(glowing, 204, 150))
	}
}

// Wi-Fi bends by default and the theme straightens or dashes any kind; the drawing follows: a vertical Wi-Fi link
// leaves the chord's middle empty and inks a point off to its side.
func TestNetLinkCurves(t *testing.T) {
	plain := themeOf(map[string]string{}, "")
	if c, d := plain.linkLook("wifi"); c != 0.2 || d != nil {
		t.Errorf("wifi: %v %v", c, d)
	}
	if c, d := plain.linkLook("vpn"); c != 0 || !slices.Equal(d, []float64{5, 4}) {
		t.Errorf("vpn: %v %v", c, d)
	}
	th := themeOf(map[string]string{"sheet": ".ui-network { --link-curve: 0.1; --wifi-dash: 3; --cable-dash: none; --vpn-curve: -0.3 }"}, "")
	for kind, want := range map[string]string{"wifi": "0.1 [3 3]", "cable": "0.1 []", "vpn": "-0.3 [5 4]", "other": "0.1 []"} {
		if c, d := th.linkLook(kind); fmt.Sprint(c, " ", d) != want {
			t.Errorf("%s: %v %v, not %s", kind, c, d, want)
		}
	}
	if n := len(dashes([][2]float64{{0, 0}, {10, 0}, {10, 10}}, []float64{3, 2})); n != 8 { // 4 dashes across the corner: a move and a line each
		t.Errorf("dashes: %d ops", n)
	}
	draw := func(th *theme) *pngCanvas {
		c := newPNGCanvas(400, 300, 1, th.card)
		d := &dc{c: c, th: th, loc: time.UTC}
		g := &netGraph{nodes: []netNode{{id: "a", label: "a", x: 0.5, y: 0, placed: true}, {id: "b", label: "b", x: 0.5, y: 1, placed: true}},
			links: []netLink{{from: "a", to: "b", kind: "wifi"}}}
		d.netDraw(&elem{kind: "network", net: g, o: map[string]any{}}, rect{0, 0, 400, 300})
		return c
	}
	ink := func(c *pngCanvas, x, y int) bool {
		for dx := -3; dx <= 3; dx++ {
			if r, g, b, _ := c.img.At(x+dx, y).RGBA(); uint8(r>>8) != plain.card.R || uint8(g>>8) != plain.card.G || uint8(b>>8) != plain.card.B {
				return true
			}
		}
		return false
	}
	curved, straight := draw(plain), draw(themeOf(map[string]string{"sheet": ".ui-network { --wifi-curve: 0 }"}, ""))
	if ink(curved, 200, 140) || !ink(straight, 200, 140) {
		t.Errorf("the chord's middle: curved %v, straight %v", ink(curved, 200, 140), ink(straight, 200, 140))
	}
	off := false
	for x := 150; x < 250; x++ {
		off = off || x != 200 && ink(curved, x, 140) && (x < 196 || x > 204)
	}
	if !off {
		t.Error("the curve isn't beside the chord")
	}
}

// TestLinkShapes: every shape runs from a to b, trimmed to the rings, and the element's lines beats the theme's.
func TestLinkShapes(t *testing.T) {
	for _, sh := range lineShapes {
		for _, ab := range [][4]float64{{0, 0, 100, 40}, {0, 0, 30, 100}, {100, 50, 0, 0}} {
			pts := trimRoute(linkRoute(sh, ab[0], ab[1], ab[2], ab[3], 10), 5, 5)
			if len(pts) < 2 {
				t.Fatalf("%s %v: %v", sh, ab, pts)
			}
			a, b := pts[0], pts[len(pts)-1]
			if da, db := math.Hypot(a[0]-ab[0], a[1]-ab[1]), math.Hypot(b[0]-ab[2], b[1]-ab[3]); math.Abs(da-5) > 0.01 || math.Abs(db-5) > 0.01 {
				t.Errorf("%s %v: ends %v %v are %.2f and %.2f from the centers, not 5", sh, ab, a, b, da, db)
			}
		}
	}
	if n := len(linkRoute("elbow", 0, 0, 100, 40, 0)); n != 4 {
		t.Errorf("an elbow has %d points, not 4", n)
	}
	th := &theme{linkVars: map[string]string{"link-shape": "elbow"}}
	for _, c := range []struct {
		kind  string
		lines any
		curve float64
		want  string
	}{{"cable", nil, 0, "elbow"}, {"cable", "s", 0, "s"}, {"wifi", map[string]any{"wifi": "rounded", "link": "s"}, 0.2, "rounded"},
		{"vpn", map[string]any{"wifi": "rounded", "link": "s"}, 0, "s"}, {"cable", "zigzag", 0, "elbow"}} {
		if got := th.linkShape(c.kind, c.lines, c.curve); got != c.want {
			t.Errorf("linkShape(%q, %v) = %q, want %q", c.kind, c.lines, got, c.want)
		}
	}
	if got := (&theme{linkVars: map[string]string{}}).linkShape("wifi", nil, 0.2); got != "curved" {
		t.Errorf("a curve without a shape is %q, not curved", got)
	}
}
