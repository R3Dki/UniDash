package unidash

// The drawing surface reports are drawn on: one small interface with a PDF (report_pdf.go) and a PNG (report_png.go)
// behind it, so every element is drawn by the same code. Drawers work in CSS pixels, y going down, as the browser
// lays the dashboard out; each canvas scales them to its page.

import (
	"cmp"
	"image/color"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type canvas interface {
	fill(p shape, c color.NRGBA)
	stroke(p shape, c color.NRGBA, width float64)
	text(x, y float64, s string, f face, c color.NRGBA) // y is the baseline
	width(s string, f face) float64
	clip(b rect) // drawing stays inside b until unclip; clips nest
	unclip()
}

type rect struct{ x, y, w, h float64 }

func (r rect) inset(dx, dy float64) rect {
	return rect{r.x + dx, r.y + dy, max(0, r.w-2*dx), max(0, r.h-2*dy)}
}

// cut takes h off the top of r: the part cut off, and what's left under it.
func (r rect) cut(h float64) (rect, rect) {
	h = min(max(h, 0), r.h)
	return rect{r.x, r.y, r.w, h}, rect{r.x, r.y + h, r.w, r.h - h}
}

// ---- paths

type pathOp struct {
	op  byte // 'M', 'L', 'C' (a cubic Bézier to p[2]) or 'Z'
	pts [3][2]float64
}

type shape []pathOp

func (p *shape) moveTo(x, y float64) { *p = append(*p, pathOp{op: 'M', pts: [3][2]float64{{x, y}}}) }
func (p *shape) lineTo(x, y float64) { *p = append(*p, pathOp{op: 'L', pts: [3][2]float64{{x, y}}}) }
func (p *shape) curveTo(x1, y1, x2, y2, x, y float64) {
	*p = append(*p, pathOp{op: 'C', pts: [3][2]float64{{x1, y1}, {x2, y2}, {x, y}}})
}
func (p *shape) close() { *p = append(*p, pathOp{op: 'Z'}) }

// arc adds a circular arc around (cx, cy) from angle a0 to a1 (radians, clockwise on the page since y goes down), in
// Bézier pieces of up to 90°; it starts with a line from the current point, or a move when there's none.
func (p *shape) arc(cx, cy, r, a0, a1 float64) {
	n := max(1, int(math.Ceil(math.Abs(a1-a0)/(math.Pi/2)-1e-9)))
	step := (a1 - a0) / float64(n)
	k := 4.0 / 3 * math.Tan(step/4) * r
	x, y := cx+r*math.Cos(a0), cy+r*math.Sin(a0)
	if len(*p) == 0 || (*p)[len(*p)-1].op == 'Z' {
		p.moveTo(x, y)
	} else {
		p.lineTo(x, y)
	}
	for i := range n {
		b0, b1 := a0+float64(i)*step, a0+float64(i+1)*step
		x0, y0, x1, y1 := cx+r*math.Cos(b0), cy+r*math.Sin(b0), cx+r*math.Cos(b1), cy+r*math.Sin(b1)
		p.curveTo(x0-k*math.Sin(b0), y0+k*math.Cos(b0), x1+k*math.Sin(b1), y1-k*math.Cos(b1), x1, y1)
	}
}

// box is a rectangle with corners rounded by r.
func box(b rect, r float64) shape {
	var p shape
	r = min(r, b.w/2, b.h/2)
	if r <= 0.01 {
		p.moveTo(b.x, b.y)
		p.lineTo(b.x+b.w, b.y)
		p.lineTo(b.x+b.w, b.y+b.h)
		p.lineTo(b.x, b.y+b.h)
		p.close()
		return p
	}
	p.arc(b.x+b.w-r, b.y+r, r, -math.Pi/2, 0)
	p.arc(b.x+b.w-r, b.y+b.h-r, r, 0, math.Pi/2)
	p.arc(b.x+r, b.y+b.h-r, r, math.Pi/2, math.Pi)
	p.arc(b.x+r, b.y+r, r, math.Pi, 3*math.Pi/2)
	p.close()
	return p
}

func circle(cx, cy, r float64) shape {
	var p shape
	p.arc(cx, cy, r, 0, 2*math.Pi)
	p.close()
	return p
}

func line(pts ...[2]float64) shape {
	var p shape
	for i, q := range pts {
		if i == 0 {
			p.moveTo(q[0], q[1])
		} else {
			p.lineTo(q[0], q[1])
		}
	}
	return p
}

// flatten turns p into polylines (closed ones end where they start), curves cut into pieces of about tol.
func (p shape) flatten(tol float64) (out [][][2]float64, closed []bool) {
	var cur [][2]float64
	end := func(c bool) {
		if len(cur) > 1 {
			out, closed = append(out, cur), append(closed, c)
		}
		cur = nil
	}
	for _, op := range p {
		switch op.op {
		case 'M':
			end(false)
			cur = [][2]float64{op.pts[0]}
		case 'L':
			cur = append(cur, op.pts[0])
		case 'C':
			if len(cur) == 0 {
				continue
			}
			a := cur[len(cur)-1]
			l := math.Hypot(op.pts[0][0]-a[0], op.pts[0][1]-a[1]) + math.Hypot(op.pts[1][0]-op.pts[0][0], op.pts[1][1]-op.pts[0][1]) +
				math.Hypot(op.pts[2][0]-op.pts[1][0], op.pts[2][1]-op.pts[1][1])
			n := min(64, max(2, int(l/tol)))
			for i := 1; i <= n; i++ {
				t := float64(i) / float64(n)
				u := 1 - t
				x := u*u*u*a[0] + 3*u*u*t*op.pts[0][0] + 3*u*t*t*op.pts[1][0] + t*t*t*op.pts[2][0]
				y := u*u*u*a[1] + 3*u*u*t*op.pts[0][1] + 3*u*t*t*op.pts[1][1] + t*t*t*op.pts[2][1]
				cur = append(cur, [2]float64{x, y})
			}
		case 'Z':
			if len(cur) > 0 {
				cur = append(cur, cur[0])
			}
			start := cur
			end(true)
			if len(start) > 0 {
				cur = [][2]float64{start[0]}
			}
		}
	}
	end(false)
	return out, closed
}

// ---- colors and themes

// cssColor reads the colors themes and options use: #rgb, #rgba, #rrggbb, #rrggbbaa, rgb()/rgba() with commas or
// spaces and a / alpha, and a few names. shortcut: no hsl(), color-mix() or most names; add them if themes use them.
func cssColor(s string) (color.NRGBA, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if c, ok := namedColors[s]; ok {
		return c, true
	}
	if h, ok := strings.CutPrefix(s, "#"); ok {
		var v []uint8
		switch len(h) {
		case 3, 4:
			for i := range len(h) {
				n, err := strconv.ParseUint(h[i:i+1], 16, 8)
				if err != nil {
					return color.NRGBA{}, false
				}
				v = append(v, uint8(n*17))
			}
		case 6, 8:
			for i := 0; i < len(h); i += 2 {
				n, err := strconv.ParseUint(h[i:i+2], 16, 8)
				if err != nil {
					return color.NRGBA{}, false
				}
				v = append(v, uint8(n))
			}
		default:
			return color.NRGBA{}, false
		}
		if len(v) == 3 {
			v = append(v, 255)
		}
		return color.NRGBA{v[0], v[1], v[2], v[3]}, true
	}
	if m := rgbRe.FindStringSubmatch(s); m != nil {
		f := strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' || r == '/' })
		if len(f) < 3 {
			return color.NRGBA{}, false
		}
		var v [4]float64
		v[3] = 1
		for i := 0; i < len(f) && i < 4; i++ {
			pct := strings.HasSuffix(f[i], "%")
			n, err := strconv.ParseFloat(strings.TrimSuffix(f[i], "%"), 64)
			if err != nil {
				return color.NRGBA{}, false
			}
			switch {
			case pct && i < 3:
				n = n * 255 / 100
			case pct:
				n /= 100
			}
			v[i] = n
		}
		b := func(x float64) uint8 { return uint8(min(max(math.Round(x), 0), 255)) }
		return color.NRGBA{b(v[0]), b(v[1]), b(v[2]), b(v[3] * 255)}, true
	}
	return color.NRGBA{}, false
}

var rgbRe = regexp.MustCompile(`^rgba?\(([^)]*)\)$`)

var namedColors = map[string]color.NRGBA{"black": {0, 0, 0, 255}, "white": {255, 255, 255, 255}, "red": {255, 0, 0, 255},
	"green": {0, 128, 0, 255}, "blue": {0, 0, 255, 255}, "orange": {255, 165, 0, 255}, "yellow": {255, 255, 0, 255},
	"purple": {128, 0, 128, 255}, "gray": {128, 128, 128, 255}, "grey": {128, 128, 128, 255}, "transparent": {}}

// mix is a at share t over b, as color-mix(in srgb, a t, b) would give it, opaque when b is.
func mix(a, b color.NRGBA, t float64) color.NRGBA {
	t *= float64(a.A) / 255
	m := func(x, y uint8) uint8 { return uint8(math.Round(float64(x)*t + float64(y)*(1-t))) }
	return color.NRGBA{m(a.R, b.R), m(a.G, b.G), m(a.B, b.B), max(b.A, uint8(math.Round(float64(a.A)*t+float64(b.A)*(1-t))))}
}

func luminance(c color.NRGBA) float64 {
	return (0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)) / 255
}

// theme is a dashboard's colors, worked out as theme.css and app.js work them out, but opaque: the page is drawn
// on its base color, so cards and the colors mixed with see-through ones are blended over it.
type theme struct {
	base, text, accent, card, good, warn, bad, muted, line, field, off color.NRGBA
	series                                                             [8]color.NRGBA
	light                                                              bool
	radius                                                             float64
	flat                                                               bool // no cards: widgets on the page's background
	cols, row, gap                                                     float64
	linkGlow, linkGuess                                                float64           // network links: the theme's --link-glow (px) and --link-guess (opacity)
	linkGlowColor                                                      *color.NRGBA      // --link-glow-color; nil: each line's own
	linkVars                                                           map[string]string // --<kind or link>-curve and -dash, as the sheet writes them
}

// themePresets are ui.js's PRESETS (their glow isn't drawn).
var themePresets = map[string]map[string]string{
	"Midnight": {"base": "#0a0d14", "cardColor": "#121826", "text": "#e9edf5", "accent": "#7c9cff", "good": "#4ade80", "warn": "#fbbf24", "bad": "#f87171"},
	"Daylight": {"base": "#eef1f7", "cardColor": "#ffffff", "text": "#1a2130", "accent": "#3b6cf6", "good": "#16a34a", "warn": "#d97706", "bad": "#dc2626"},
	"Ember":    {"base": "#140d0a", "cardColor": "#1e1512", "text": "#f5ebe6", "accent": "#ff8a4c", "good": "#86efac", "warn": "#fbbf24", "bad": "#fb7185"},
	"Forest":   {"base": "#0b120f", "cardColor": "#121c17", "text": "#e6f0ea", "accent": "#5eead4", "good": "#86efac", "warn": "#fbbf24", "bad": "#fca5a5"},
	"Mono":     {"base": "#0c0c0c", "cardColor": "#171717", "text": "#f2f2f2", "accent": "#f2f2f2", "good": "#d4d4d4", "warn": "#e5e5e5", "bad": "#a3a3a3"},
}

// seriesColors are theme.css's --s1…--s8: for light themes, for dark ones.
var seriesColors = [8][2]string{{"#2a78d6", "#3987e5"}, {"#eb6834", "#d95926"}, {"#1baf7a", "#199e70"}, {"#eda100", "#c98500"},
	{"#e87ba4", "#d55181"}, {"#008300", "#008300"}, {"#6250d6", "#9085e9"}, {"#e34948", "#e66767"}}

var (
	sheetVar = regexp.MustCompile(`--(base|text|accent|panel|card-line|card|good|warn|bad|radius|link-glow-color|link-glow|link-guess)\s*:\s*([^;}]+)`)
	linkVar  = regexp.MustCompile(`--([\w-]+-(?:curve|dash))\s*:\s*([^;}]+)`) // network links' look: --wifi-curve, --link-dash…
)

// themeOf works out the colors of a dashboard's theme settings (Dashboard.Theme), or of a preset by name instead.
// An imported theme's sheet gives its variables first; the style settings go on top, as in the browser.
func themeOf(t map[string]string, preset string) *theme {
	grid := t // the grid isn't part of a theme: a preset keeps the dashboard's
	if p := themePresets[preset]; p != nil {
		t = p
	}
	vars := map[string]string{"base": "#0a0d14", "text": "#e9edf5", "accent": "#7c9cff", "panel": "#121826", "card": "rgb(18 24 38 / 0.72)",
		"good": "#4ade80", "warn": "#fbbf24", "bad": "#f87171", "radius": "16px"}
	for _, m := range sheetVar.FindAllStringSubmatch(t["sheet"], -1) {
		vars[m[1]] = strings.TrimSpace(m[2])
	}
	for k, v := range map[string]string{"base": t["base"], "text": t["text"], "accent": t["accent"], "good": t["good"], "warn": t["warn"], "bad": t["bad"]} {
		if v != "" {
			vars[k] = v
		}
	}
	if t["cardColor"] != "" || t["cardOpacity"] != "" {
		c, _ := cssColor(cmp.Or(t["cardColor"], "#121826"))
		op, err := strconv.ParseFloat(t["cardOpacity"], 64)
		if err != nil {
			op = 72
		}
		c.A = uint8(min(max(op, 0), 100) * 255 / 100)
		vars["card"] = "rgb(" + strconv.Itoa(int(c.R)) + " " + strconv.Itoa(int(c.G)) + " " + strconv.Itoa(int(c.B)) + " / " + strconv.FormatFloat(float64(c.A)/255, 'f', 2, 64) + ")"
	}
	get := func(k, def string) color.NRGBA {
		c, ok := cssColor(vars[k])
		if !ok {
			c, _ = cssColor(def)
		}
		return c
	}
	th := &theme{base: get("base", "#0a0d14"), text: get("text", "#e9edf5"), accent: get("accent", "#7c9cff"),
		good: get("good", "#4ade80"), warn: get("warn", "#fbbf24"), bad: get("bad", "#f87171"), radius: 16, cols: 12, row: 80, gap: 12}
	th.base.A = 255
	th.light = luminance(th.base) > 0.5
	th.card = mix(get("card", "#121826"), th.base, 1)
	th.muted = mix(th.text, th.card, 0.6)
	th.line = mix(th.text, th.card, 0.1)
	th.field = mix(th.text, th.card, 0.12)
	th.off = mix(th.text, th.card, 0.25)
	for i, s := range seriesColors {
		th.series[i], _ = cssColor(s[map[bool]int{true: 0, false: 1}[th.light]])
	}
	px := func(k string, def float64) float64 {
		if n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(grid[k]), "px"), 64); err == nil && n >= 0 {
			return n
		}
		return def
	}
	if n, err := strconv.ParseFloat(strings.TrimSuffix(vars["radius"], "px"), 64); err == nil {
		th.radius = n
	}
	if r, err := strconv.ParseFloat(t["radius"], 64); err == nil && r >= 0 {
		th.radius = r
	}
	th.row, th.gap = max(20, px("row", 80)), px("gap", 12)
	th.cols = max(4, px("cols", 12))
	th.flat = t["cards"] == "off" || strings.TrimSpace(vars["card-line"]) == "transparent" && strings.TrimSpace(vars["card"]) == "transparent"
	th.linkGuess = 0.5
	if n, err := strconv.ParseFloat(strings.TrimSpace(vars["link-guess"]), 64); err == nil && n >= 0 && n <= 1 {
		th.linkGuess = n
	}
	if n, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(vars["link-glow"]), "px"), 64); err == nil && n > 0 {
		th.linkGlow = min(n, 40)
	}
	if c, ok := cssColor(strings.TrimSpace(vars["link-glow-color"])); ok {
		th.linkGlowColor = &c
	}
	th.linkVars = map[string]string{}
	for _, m := range linkVar.FindAllStringSubmatch(t["sheet"], -1) {
		th.linkVars[m[1]] = strings.TrimSpace(m[2])
	}
	return th
}

// tone is a tone's color (accent, good, warn, bad, neutral, off) or a CSS color; else the accent.
func (th *theme) tone(t string) color.NRGBA {
	switch t {
	case "", "accent":
		return th.accent
	case "good":
		return th.good
	case "warn":
		return th.warn
	case "bad":
		return th.bad
	case "neutral":
		return th.muted
	case "off":
		return th.off
	}
	if c, ok := cssColor(t); ok {
		return mix(c, th.card, 1)
	}
	return th.accent
}

// paint is series i of n's color, as ui.js picks it: its own tone, the accent when it's alone, else a chart color.
func (th *theme) paint(tone string, i, n int) color.NRGBA {
	switch {
	case tone != "":
		return th.tone(tone)
	case n == 1:
		return th.accent
	case i < 8:
		return th.series[i]
	}
	return th.muted
}

// ---- text

// fit cuts s with an … so it's at most w wide.
func fit(c canvas, s string, f face, w float64) string {
	if c.width(s, f) <= w {
		return s
	}
	rs := []rune(s)
	lo, hi := 0, len(rs)
	for lo < hi { // the most runes that fit with the …
		mid := (lo + hi + 1) / 2
		if c.width(string(rs[:mid])+"…", f) <= w {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return ""
	}
	return strings.TrimRight(string(rs[:lo]), " ") + "…"
}

// wrap breaks s into lines at most w wide, at spaces where it can, and in words that are too long themselves.
func wrap(c canvas, s string, f face, w float64) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		cur := ""
		for _, word := range strings.Fields(para) {
			try := strings.TrimLeft(cur+" "+word, " ")
			if c.width(try, f) <= w {
				cur = try
				continue
			}
			if cur != "" {
				out = append(out, cur)
			}
			for c.width(word, f) > w && utf8.RuneCountInString(word) > 1 { // a word wider than the line
				rs := []rune(word)
				n := len(rs) - 1
				for n > 1 && c.width(string(rs[:n]), f) > w {
					n--
				}
				out = append(out, string(rs[:n]))
				word = string(rs[n:])
			}
			cur = word
		}
		out = append(out, cur)
	}
	return out
}

// write draws s in b: align 0 left, 1 centered, 2 right; vertically centered in b. It's cut to fit.
func write(c canvas, b rect, s string, f face, col color.NRGBA, align int) {
	s = fit(c, s, f, b.w)
	x := b.x
	switch align {
	case 1:
		x += (b.w - c.width(s, f)) / 2
	case 2:
		x += b.w - c.width(s, f)
	}
	c.text(x, b.y+b.h/2+f.size*0.35, s, f, col)
}
