package unidash

// Report drawers: one Go drawer per ui element type, drawing an elem (the element with its data, read from the
// snapshot by report_panel.go and report_module.go) into a box on a canvas, looking as ui.js and style.css draw it.

import (
	"cmp"
	"fmt"
	"hash/fnv"
	"image/color"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// elem is one element with its data, ready to draw.
type elem struct {
	kind    string
	o       map[string]any // its options, text options already filled in
	value   any            // what it shows: a number, bool, string or object
	series  []series       // chart, sparkline (the first), columns
	cols    []column       // table
	rows    []map[string]any
	lines   []repLine
	tl      []tlRow     // stateTimeline
	sh      []shRow     // statusHistory
	buckets []float64   // statusHistory's columns' times (ms)
	vals    []float64   // histogram
	labels  []string    // columns' labels, a chart's categories
	kids    []*elem     // row, col, grid
	flame   *flameGraph // flame
	regions map[string]float64
	points  []mapPoint
	net     *netGraph // network
}

type series struct {
	name   string
	labels map[string]string
	pts    [][2]float64 // [ms (or a category's index), value]; NaN is a gap
	tone   string
	unit   string
	axis   string // "right"
}

type column struct {
	key, label, unit, typ string
	digits                int // -1: automatic
	right                 bool
	tones                 map[string]string // a badge's tone by the text it shows, from its value's (a layout's tones)
}

// cell is a table value with its own text and tone, like a threshold's color.
type cell struct {
	text, tone string
}

type repLine struct {
	t            int64 // ms
	level, src   string
	text         string
	hasT, hasLvl bool
}

type tlRow struct {
	label  string
	points []tlPoint
	end    float64
}

type tlPoint struct {
	t     float64
	state string
}

type shRow struct {
	label  string
	values []any
}

type mapPoint struct {
	lat, lon, value float64
	label, set      string
}

type flameGraph struct {
	Names  []string  `json:"names"`
	Nodes  [][]int64 `json:"nodes"` // [name, depth, self, total], depth first; a diff's add self2, total2
	Total  int64     `json:"total"`
	Total2 int64     `json:"total2"` // a diff's second range
	Diff   bool      `json:"diff"`
}

// dc is what drawing needs besides the canvas: the theme, the time zone and range, and the annotations.
type dc struct {
	c        canvas
	th       *theme
	loc      *time.Location
	from, to int64 // ms
	notes    []annotation
}

func (d *dc) f(size float64) face    { return face{size: size} }
func (d *dc) bold(size float64) face { return face{size: size, bold: true} }
func (d *dc) mono(size float64) face { return face{size: size, mono: true} }
func (d *dc) say(b rect, s string, f face, col color.NRGBA, align int) {
	write(d.c, b, s, f, col, align)
}

// ---- options

func optS(o map[string]any, k string) string {
	switch v := o[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func optF(o map[string]any, k string) (float64, bool) {
	switch v := o[k].(type) {
	case float64:
		return v, !math.IsNaN(v)
	case int:
		return float64(v), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

func optOr(o map[string]any, k string, def float64) float64 {
	if v, ok := optF(o, k); ok {
		return v
	}
	return def
}

func optB(o map[string]any, k string) bool { v, _ := o[k].(bool); return v }

func optDigits(o map[string]any) int {
	for _, k := range []string{"digits", "decimals"} {
		if v, ok := optF(o, k); ok {
			return int(min(max(v, 0), 10))
		}
	}
	return -1
}

// number reads a value as a number, as JavaScript's + would for the values reports see.
func toNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case bool:
		return map[bool]float64{false: 0, true: 1}[x], true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && strings.TrimSpace(x) != ""
	}
	return 0, false
}

// ---- formatting, as ui.format writes values

// fmtNum writes v with digits decimals (-1: none for whole numbers and 100 or more, else one), thousands
// separated, and the unit after a space (none before % and °).
func fmtNum(v float64, digits int, unit string) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "—"
	}
	if digits < 0 {
		digits = 1
		if v == math.Trunc(v) || math.Abs(v) >= 100 {
			digits = 0
		}
	}
	p := math.Pow(10, float64(digits))
	if math.Abs(v*p) < 1<<53 { // halves away from zero, as toLocaleString rounds; past that, v has no decimals to round
		v = math.Round(v*p) / p
	}
	s := strconv.FormatFloat(v, 'f', digits, 64)
	if s == "-0" || strings.Trim(s, "-0.") == "" && strings.HasPrefix(s, "-") {
		s = s[1:]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	neg := strings.HasPrefix(intPart, "-")
	intPart = strings.TrimPrefix(intPart, "-")
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	s = b.String()
	if frac != "" {
		s += "." + frac
	}
	if neg {
		s = "-" + s
	}
	return withUnit(s, unit)
}

func withUnit(s, unit string) string {
	if unit == "" {
		return s
	}
	if strings.HasPrefix(unit, "%") || strings.HasPrefix(unit, "°") {
		return s + unit
	}
	return s + " " + unit
}

// fmtVal writes any value: numbers as fmtNum, missing ones as —.
func fmtVal(v any, digits int, unit string) string {
	switch x := v.(type) {
	case nil:
		return "—"
	case float64, int, int64:
		f, _ := toNum(x)
		return fmtNum(f, digits, unit)
	case string:
		if x == "" {
			return "—"
		}
		return withUnit(x, unit)
	case bool:
		return strconv.FormatBool(x)
	case cell:
		return x.text
	}
	return fmtRaw(v)
}

// compact writes big numbers short, as Intl's compact notation: 12K, 1.5M.
func compact(v float64) string {
	a := math.Abs(v)
	for _, u := range []struct {
		n float64
		s string
	}{{1e12, "T"}, {1e9, "B"}, {1e6, "M"}, {1e3, "K"}} {
		if a >= u.n {
			s := strconv.FormatFloat(math.Round(v/u.n*10)/10, 'f', -1, 64)
			return s + u.s
		}
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// level is the tone a value has passed: bad past bad, warn past warn; lower is worse when bad is below warn.
func level(v float64, o map[string]any) string {
	warn, hw := optF(o, "warn")
	bad, hb := optF(o, "bad")
	up := !(hw && hb && bad < warn)
	past := func(t float64, has bool) bool { return has && (up && v >= t || !up && v <= t) }
	switch {
	case past(bad, hb):
		return "bad"
	case past(warn, hw):
		return "warn"
	}
	return ""
}

// ticks picks round values from lo to hi in about n steps, as ui.js's ticks does.
func ticks(lo, hi float64, n int, fixLo, fixHi bool) (out []float64, step, a, b float64) {
	if hi <= lo {
		hi = lo + 1
	}
	raw := (hi - lo) / float64(max(1, n))
	p := math.Pow(10, math.Floor(math.Log10(raw)))
	step = 10 * p
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if m*p >= raw*0.999 {
			step = m * p
			break
		}
	}
	ka, kb := math.Floor(lo/step+1e-9), math.Ceil(hi/step-1e-9)
	if fixLo {
		ka = math.Ceil(lo/step - 1e-9)
	}
	if fixHi {
		kb = math.Floor(hi/step + 1e-9)
	}
	for k := ka; k <= kb && len(out) < 60; k++ {
		out = append(out, k*step)
	}
	a, b = ka*step, kb*step
	if fixLo {
		a = lo
	}
	if fixHi {
		b = hi
	}
	return out, step, a, b
}

func tickText(v, step float64, unit string) string {
	if math.Abs(v) >= 1e4 {
		return withUnit(compact(v), unit)
	}
	d := 0
	if s := strconv.FormatFloat(step, 'f', -1, 64); strings.Contains(s, ".") {
		d = min(4, len(s)-strings.Index(s, ".")-1)
	}
	return fmtNum(v, d, unit)
}

// timeText labels a moment on a time axis: the date for spans over two days, seconds when points are under a minute
// apart, as panel.js's timeFmt does.
func timeText(ms int64, span, step float64, loc *time.Location) string {
	t := time.UnixMilli(ms).In(loc)
	switch {
	case span > 2*864e5 && step < 864e5:
		return t.Format("Jan 2 15:04")
	case span > 2*864e5:
		return t.Format("Jan 2")
	case step < 60e3:
		return t.Format("15:04:05")
	}
	return t.Format("15:04")
}

// ---- sizes and layout

// tabPages are a tabs element on paper: each page under its tab's name, one after another.
func tabPages(e *elem) []*elem {
	var out []*elem
	for _, k := range e.kids {
		if l := optS(k.o, "label"); l != "" {
			out = append(out, &elem{kind: "label", o: map[string]any{"text": l}})
		}
		out = append(out, k)
	}
	return out
}

// fills says whether an element takes a share of the free height, like ui.js's height: 'fill'.
func fills(e *elem) bool {
	if _, ok := optF(e.o, "height"); ok {
		return false
	}
	switch e.kind {
	case "chart", "table", "list", "logs", "stateTimeline", "statusHistory", "histogram", "worldMap", "flame", "alertList", "empty", "network":
		return true
	case "panelGrid":
		return true
	case "row", "grid":
		return slices.ContainsFunc(e.kids, fills)
	case "col", "tabs":
		return slices.ContainsFunc(e.kids, fills)
	case "script": // its fallback, else a placeholder
		_, fb := e.o["items"]
		return !fb || slices.ContainsFunc(e.kids, fills)
	}
	return false
}

// natural is the height an element needs at width w; for a filling one, the least it should get.
func (d *dc) natural(e *elem, w float64) float64 {
	if h, ok := optF(e.o, "height"); ok && e.kind != "gauge" {
		return h
	}
	switch e.kind {
	case "text", "markdown":
		return d.textBlock(e, rect{0, 0, w, 1e6}, false)
	case "label":
		return 16
	case "stat":
		h := d.statSize(e) * 1.15
		if optS(e.o, "label") != "" {
			h += 18
		}
		if optS(e.o, "sub") != "" {
			h += 18
		}
		return h
	case "bar":
		if optS(e.o, "label") != "" || e.o["detail"] != false {
			return 26
		}
		return 6
	case "stackedBar":
		return 30
	case "gauge":
		s := min(w, optOr(e.o, "size", 120))
		return s
	case "indicator", "badge":
		return 20
	case "keyValue":
		return float64(len(e.rows)) * 20
	case "sparkline":
		return 40
	case "columns":
		h := 64.0
		if len(e.labels) > 0 {
			h += 14
		}
		return h
	case "divider":
		return 9
	case "row":
		h := 0.0
		for _, k := range e.kids {
			h = max(h, d.natural(k, w/float64(max(1, len(e.kids)))))
		}
		return h
	case "col", "script":
		h := 0.0
		for i, k := range e.kids {
			h += d.natural(k, w) + float64(min(i, 1))*8
		}
		return h
	case "tabs":
		return d.natural(&elem{kind: "col", o: map[string]any{}, kids: tabPages(e)}, w)
	case "grid":
		n := int(max(1, optOr(e.o, "n", 2)))
		h := 0.0
		for i := 0; i < len(e.kids); i += n {
			rh := 0.0
			for _, k := range e.kids[i:min(i+n, len(e.kids))] {
				rh = max(rh, d.natural(k, w/float64(n)))
			}
			h += rh + 8
		}
		return max(0, h-8)
	}
	return 60
}

// stack lays elements out top to bottom in b, as a card's widget column: each takes what it needs and the filling
// ones share what's left, at least 60 pixels each.
func (d *dc) stack(b rect, list []*elem, gap float64) {
	if len(list) == 0 {
		return
	}
	need, nfill := 0.0, 0
	hs := make([]float64, len(list))
	for i, e := range list {
		if fills(e) {
			nfill++
			continue
		}
		hs[i] = d.natural(e, b.w)
		need += hs[i]
	}
	need += gap * float64(len(list)-1)
	// the filling ones share what's left, but one that needs less (a short table or list) takes only that
	share, left := 0.0, b.h-need
	for n := nfill; n > 0; {
		share = max(60, left/float64(n))
		changed := false
		for i, e := range list {
			if w := d.want(e); fills(e) && hs[i] == 0 && w < share {
				hs[i], left, n, changed = max(w, 1), left-w, n-1, true
			}
		}
		if !changed {
			break
		}
	}
	y := b.y
	for i, e := range list {
		h := hs[i]
		if fills(e) && h == 0 {
			h = share
		}
		d.draw(e, rect{b.x, y, b.w, min(h, max(0, b.y+b.h-y))})
		y += h + gap
		if y > b.y+b.h {
			break
		}
	}
}

// want is the most height a filling element can use: all its rows for a table, list or logs; else no limit.
func (d *dc) want(e *elem) float64 {
	switch e.kind {
	case "table":
		return 24 + 22*float64(max(1, len(e.rows)))
	case "list", "alertList":
		h := 0.0
		for _, it := range e.rows {
			h += map[bool]float64{true: 42, false: 34}[fmt.Sprint(cmp.Or(it["sub"], any(""))) != ""]
		}
		return max(h, 34)
	case "logs":
		rows := 0
		for _, l := range e.lines {
			rows += 1 + strings.Count(strings.TrimRight(l.text, "\r\n"), "\n")
		}
		switch optS(e.o, "style") {
		case "counts":
			return math.Inf(1)
		case "both":
			return 15*float64(max(2, rows)) + logBars + 6
		}
		return 15 * float64(max(2, rows))
	}
	return math.Inf(1)
}

func (d *dc) draw(e *elem, b rect) {
	if b.w <= 0 || b.h <= 0 {
		return
	}
	switch e.kind {
	case "text", "markdown":
		d.textBlock(e, b, true)
	case "label":
		d.say(rect{b.x, b.y, b.w, 16}, strings.ToUpper(optS(e.o, "text")), d.bold(11), d.th.muted, 0)
	case "stat":
		d.stat(e, b)
	case "bar":
		d.bar(e, b)
	case "stackedBar":
		d.stackedBar(e, b)
	case "gauge":
		d.gauge(e, b)
	case "indicator":
		d.indicator(e, b)
	case "badge":
		d.badge(b, optS(e.o, "text"), optS(e.o, "tone"))
	case "keyValue":
		d.keyValue(e, b)
	case "table":
		d.table(e, b)
	case "list", "alertList":
		d.list(e, b)
	case "chart":
		d.chart(e, b)
	case "sparkline":
		if len(e.series) > 0 {
			d.sparkline(b, e.series[0].pts, d.th.tone(optS(e.o, "tone")), e.o)
		}
	case "columns":
		d.columns(e, b)
	case "logs":
		d.logs(e, b)
	case "stateTimeline":
		d.timeline(e, b)
	case "statusHistory":
		d.statusHistory(e, b)
	case "histogram":
		d.histogram(e, b)
	case "worldMap":
		d.worldMap(e, b)
	case "flame":
		d.flameGraph(e, b)
	case "network":
		d.netDraw(e, b)
	case "divider":
		d.c.fill(box(rect{b.x, b.y + 4, b.w, 1}, 0), d.th.line)
	case "empty":
		d.empty(b, cmp.Or(optS(e.o, "text"), "Nothing to show"))
	case "row":
		n := float64(max(1, len(e.kids)))
		w := (b.w - 12*(n-1)) / n
		for i, k := range e.kids {
			d.stack(rect{b.x + float64(i)*(w+12), b.y, w, b.h}, []*elem{k}, 0)
		}
	case "col":
		d.stack(b, e.kids, 8)
	case "script": // drawn by the module's elements.js on dashboards: here its fallback, else a placeholder saying so
		if _, fb := e.o["items"]; fb {
			d.stack(b, e.kids, 8)
		} else {
			d.empty(b, optS(e.o, "name")+" is drawn on dashboards")
		}
	case "tabs":
		d.stack(b, tabPages(e), 8)
	case "panelGrid": // a query panel's stats or gauges: tiles sharing the box, as many across as its shape suits
		n := len(e.kids)
		if n == 0 {
			return
		}
		cols := max(1, min(n, int(math.Round(math.Sqrt(float64(n)*b.w/max(1, b.h))))))
		if e.kids[0].kind == "stat" {
			cols = max(1, min(n, int(b.w/120)))
		}
		rows := (n + cols - 1) / cols
		w, h := b.w/float64(cols), b.h/float64(rows)
		for i, k := range e.kids {
			cb := rect{b.x + float64(i%cols)*w, b.y + float64(i/cols)*h, w, h}.inset(4, 4)
			d.c.clip(cb)
			d.draw(k, cb)
			d.c.unclip()
		}
	case "grid":
		n := int(max(1, optOr(e.o, "n", 2)))
		w := (b.w - 8*float64(n-1)) / float64(n)
		y := b.y
		for i := 0; i < len(e.kids); i += n {
			rh := 0.0
			for _, k := range e.kids[i:min(i+n, len(e.kids))] {
				rh = max(rh, d.natural(k, w))
			}
			if fills(e) {
				rows := float64((len(e.kids) + n - 1) / n)
				rh = max(rh, (b.h-8*(rows-1))/rows)
			}
			for j, k := range e.kids[i:min(i+n, len(e.kids))] {
				d.stack(rect{b.x + float64(j)*(w+8), y, w, rh}, []*elem{k}, 0)
			}
			y += rh + 8
		}
	}
}

func (d *dc) empty(b rect, s string) {
	lines := wrap(d.c, s, d.f(13), b.w)
	y := b.y + (b.h-float64(len(lines))*18)/2
	for _, l := range lines {
		d.say(rect{b.x, y, b.w, 18}, l, d.f(13), d.th.muted, 1)
		y += 18
	}
}

// ---- text and markdown

// textBlock draws (or, without draw, measures) text or Markdown: headings, paragraphs, lists, quotes, code and
// tables, wrapped to the width. It returns the height used. shortcut: inline bold, italics and links show as plain
// text; draw them as runs of their own if reports need them.
func (d *dc) textBlock(e *elem, b rect, draw bool) float64 {
	src := optS(e.o, "text")
	if e.kind == "text" {
		size := map[string]float64{"sm": 12, "lg": 18, "xl": 24}[optS(e.o, "size")]
		if size == 0 {
			size = 14
		}
		f := face{size: size, mono: optB(e.o, "mono"), bold: optS(e.o, "weight") == "bold" || optS(e.o, "weight") == "600"}
		col := d.th.text
		if optB(e.o, "muted") {
			col = d.th.muted
		}
		if t := optS(e.o, "tone"); t != "" {
			col = d.th.tone(t)
		}
		lines := wrap(d.c, src, f, b.w)
		lh := size * 1.35
		if draw {
			for i, l := range lines {
				d.c.text(b.x, b.y+float64(i)*lh+size, l, f, col)
			}
		}
		return float64(len(lines)) * lh
	}
	y := b.y
	put := func(s string, f face, col color.NRGBA, indent float64, lead string) {
		lines := wrap(d.c, s, f, b.w-indent)
		for i, l := range lines {
			if draw && y+f.size <= b.y+b.h+f.size {
				if i == 0 && lead != "" {
					d.c.text(b.x+indent-d.c.width(lead+" ", f), y+f.size, lead, f, d.th.muted)
				}
				d.c.text(b.x+indent, y+f.size, l, f, col)
			}
			y += f.size * 1.45
		}
	}
	inline := func(s string) string {
		s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(mdLink.ReplaceAllString(s, "$1"))
		return mdEmph.ReplaceAllString(s, "$1$2")
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r", ""), "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimRight(lines[i], " ")
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			y += 6
		case strings.HasPrefix(t, "```"):
			start := y
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				code = append(code, lines[i])
			}
			h := float64(len(code))*12*1.45 + 12
			if draw {
				d.c.fill(box(rect{b.x, start, b.w, h}, 6), d.th.field)
			}
			y += 6
			for _, c := range code {
				if draw {
					d.c.text(b.x+8, y+12, fit(d.c, c, d.mono(12), b.w-16), d.mono(12), d.th.text)
				}
				y += 12 * 1.45
			}
			y += 6 + 6
		case strings.HasPrefix(t, "#"):
			n := len(t) - len(strings.TrimLeft(t, "#"))
			size := map[int]float64{1: 22, 2: 18, 3: 16}[n]
			if size == 0 {
				size = 14
			}
			y += 4
			put(inline(strings.TrimSpace(t[n:])), d.bold(size), d.th.text, 0, "")
			y += 2
		case strings.HasPrefix(t, "---") || strings.HasPrefix(t, "***"):
			if draw {
				d.c.fill(box(rect{b.x, y + 6, b.w, 1}, 0), d.th.line)
			}
			y += 13
		case strings.HasPrefix(t, "> "):
			start := y
			put(inline(t[2:]), d.f(14), d.th.muted, 12, "")
			if draw {
				d.c.fill(box(rect{b.x, start, 3, y - start}, 1.5), d.th.line)
			}
		case strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "+ "):
			put(inline(t[2:]), d.f(14), d.th.text, 16, "•")
		case mdNumbered.MatchString(t):
			m := mdNumbered.FindStringSubmatch(t)
			put(inline(m[2]), d.f(14), d.th.text, 20, m[1]+".")
		case strings.HasPrefix(t, "|"):
			var rows [][]string
			for ; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|"); i++ {
				cells := strings.Split(strings.Trim(strings.TrimSpace(lines[i]), "|"), "|")
				if strings.Trim(strings.Join(cells, ""), " -:") == "" {
					continue // the line under the headings
				}
				for j := range cells {
					cells[j] = inline(strings.TrimSpace(cells[j]))
				}
				rows = append(rows, cells)
			}
			i--
			if len(rows) > 0 {
				cw := b.w / float64(len(rows[0]))
				for r, cells := range rows {
					f := d.f(13)
					if r == 0 {
						f = d.bold(13)
					}
					for j, c := range cells {
						if draw {
							d.say(rect{b.x + float64(j)*cw, y, cw - 6, 20}, c, f, d.th.text, 0)
						}
					}
					y += 20
					if draw && r == 0 {
						d.c.fill(box(rect{b.x, y - 1, b.w, 1}, 0), d.th.line)
					}
				}
			}
		default:
			para := t
			for i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" && !mdBlock.MatchString(strings.TrimSpace(lines[i+1])) {
				i++
				para += " " + strings.TrimSpace(lines[i])
			}
			put(inline(para), d.f(14), d.th.text, 0, "")
			y += 4
		}
	}
	return y - b.y
}

// ---- values

func (d *dc) statSize(e *elem) float64 {
	if s := map[string]float64{"lg": 24, "md": 18, "sm": 14}[optS(e.o, "size")]; s > 0 {
		return s
	}
	return 32
}

// stat is a big value with its unit, a label over it and a line under it, and a sparkline behind when it has one.
func (d *dc) stat(e *elem, b rect) {
	size := d.statSize(e)
	if b.h > 0 && optS(e.o, "size") == "fit" { // a query panel's tile: as large as its box allows, like its CSS
		size = min(max(18, b.h*0.34), max(18, b.w*0.22), 96)
	}
	tone := optS(e.o, "tone")
	n, isNum := toNum(e.value)
	if isNum && tone == "" {
		tone = level(n, e.o)
	}
	if len(e.series) > 0 && len(e.series[0].pts) > 1 {
		sh := min(36, b.h/2)
		d.sparkline(rect{b.x - 6, b.y + b.h - sh, b.w + 12, sh}, e.series[0].pts, mix(d.th.tone(cmp.Or(tone, "accent")), d.th.card, 0.55), map[string]any{})
	}
	val := fmtVal(e.value, optDigits(e.o), "")
	if s, ok := e.value.(string); ok {
		val = s
	}
	unit := optS(e.o, "unit")
	if e.value == nil {
		unit = ""
	}
	label, sub := optS(e.o, "label"), optS(e.o, "sub")
	h := size * 1.15
	if label != "" {
		h += 18
	}
	if sub != "" {
		h += 18
	}
	y := b.y
	if optS(e.o, "size") == "fit" {
		y += max(0, (b.h-h)/2)
	}
	if label != "" {
		d.say(rect{b.x, y, b.w, 16}, label, d.f(12), d.th.muted, 0)
		y += 18
	}
	col := d.th.text
	if tone != "" {
		col = d.th.tone(tone)
	}
	vf, uf := d.bold(size), d.f(max(12, size*0.42))
	uw := 0.0
	if unit != "" {
		uw = d.c.width(" "+unit, uf)
	}
	val = fit(d.c, val, vf, max(10, b.w-uw))
	d.c.text(b.x, y+size*0.95, val, vf, col)
	if unit != "" {
		d.c.text(b.x+d.c.width(val, vf)+4, y+size*0.95, unit, uf, d.th.muted)
	}
	y += size * 1.15
	if sub != "" {
		d.say(rect{b.x, y, b.w, 16}, sub, d.f(12), d.th.muted, 0)
	}
}

// bar is a label and value over a meter from min to max, in its level's tone past warn or bad.
func (d *dc) bar(e *elem, b rect) {
	n, ok := toNum(e.value)
	lo, hi := optOr(e.o, "min", 0), optOr(e.o, "max", 100)
	tone := optS(e.o, "tone")
	if ok {
		tone = cmp.Or(level(n, e.o), tone)
	}
	label := optS(e.o, "label")
	detail := ""
	if dv, has := e.o["detail"]; has && dv != false {
		detail = fmt.Sprint(dv)
	} else if !has && ok {
		detail = fmtNum(n, optDigits(e.o), cmp.Or(optS(e.o, "unit"), "%"))
		if _, set := e.o["unit"]; set {
			detail = fmtNum(n, optDigits(e.o), optS(e.o, "unit"))
		}
	}
	track := rect{b.x, b.y, b.w, 6}
	if label != "" || detail != "" {
		dw := d.c.width(detail, d.f(13))
		d.say(rect{b.x, b.y, max(0, b.w-dw-8), 16}, label, d.f(13), d.th.text, 0)
		d.say(rect{b.x + b.w - dw, b.y, dw, 16}, detail, d.f(13), d.th.muted, 2)
		track.y += 20
	}
	d.c.fill(box(track, 3), d.th.field)
	if ok && hi > lo {
		p := min(max((n-lo)/(hi-lo), 0), 1)
		if p > 0 {
			d.c.fill(box(rect{track.x, track.y, track.w * p, 6}, 3), d.th.tone(tone))
		}
	}
}

func (d *dc) stackedBar(e *elem, b rect) {
	sum := 0.0
	for _, p := range e.rows {
		v, _ := toNum(p["value"])
		sum += v
	}
	total := optOr(e.o, "max", max(sum, 1e-9))
	track := rect{b.x, b.y, b.w, 8}
	d.c.fill(box(track, 4), d.th.field)
	d.c.clip(track)
	x := b.x
	tones := []string{"accent", "good", "warn", "bad", "neutral"}
	for i, p := range e.rows {
		v, _ := toNum(p["value"])
		w := max(0, v/total*b.w)
		d.c.fill(box(rect{x, b.y, w, 8}, 0), d.th.tone(cmp.Or(fmt.Sprint(cmp.Or(p["tone"], any(""))), tones[i%len(tones)])))
		x += w
	}
	d.c.unclip()
	x = b.x
	for i, p := range e.rows {
		v, _ := toNum(p["value"])
		tone := cmp.Or(fmt.Sprint(cmp.Or(p["tone"], any(""))), tones[i%len(tones)])
		s := fmt.Sprint(p["label"]) + " " + fmtNum(v, optDigits(e.o), optS(e.o, "unit"))
		w := d.c.width(s, d.f(12)) + 18
		if x+w > b.x+b.w && x > b.x {
			break
		}
		d.c.fill(circle(x+4, b.y+20, 4), d.th.tone(tone))
		d.c.text(x+12, b.y+24, s, d.f(12), d.th.muted)
		x += w
	}
}

// gauge is a 270° dial open at the bottom with the value in the middle, and its zones on a thin outer ring.
func (d *dc) gauge(e *elem, b rect) {
	size := min(b.w, b.h, optOr(e.o, "size", 120))
	if size < 20 {
		return
	}
	cx, cy, r := b.x+b.w/2, b.y+b.h/2, size/2*0.8
	lo, hi := optOr(e.o, "min", 0), optOr(e.o, "max", 100)
	n, ok := toNum(e.value)
	tone := optS(e.o, "tone")
	if ok {
		tone = cmp.Or(level(n, e.o), tone)
	}
	a0, a1 := math.Pi*0.75, math.Pi*2.25
	w := size * 0.08
	var track shape
	track.arc(cx, cy, r, a0, a1)
	d.c.stroke(track, d.th.field, w)
	if ok && hi > lo {
		if p := min(max((n-lo)/(hi-lo), 0), 1); p > 0 {
			var v shape
			v.arc(cx, cy, r, a0, a0+(a1-a0)*p)
			d.c.stroke(v, d.th.tone(tone), w)
		}
	}
	zones, _ := e.o["zones"].([]any)
	if zones == nil {
		warn, hw := optF(e.o, "warn")
		bad, hb := optF(e.o, "bad")
		if hw || hb {
			up := !(hw && hb && bad < warn)
			wv := cmp.Or(map[bool]float64{true: warn, false: bad}[hw], 0)
			bv := map[bool]float64{true: bad, false: hi}[hb]
			if up {
				zones = []any{map[string]any{"to": wv, "tone": "good"}}
				if hw {
					zones = append(zones, map[string]any{"to": bv, "tone": "warn"})
				}
				zones = append(zones, map[string]any{"tone": "bad"})
			} else {
				zones = []any{map[string]any{"to": bv, "tone": "bad"}, map[string]any{"to": wv, "tone": "warn"}, map[string]any{"tone": "good"}}
			}
		}
	}
	from := 0.0
	for _, z := range zones {
		zm, _ := z.(map[string]any)
		to := 1.0
		if t, ok := optF(zm, "to"); ok && hi > lo {
			to = min(max((t-lo)/(hi-lo), 0), 1)
		}
		if to > from {
			var zp shape
			zp.arc(cx, cy, size/2*0.94, a0+(a1-a0)*from, a0+(a1-a0)*(to-0.006))
			d.c.stroke(zp, d.th.tone(optS(zm, "tone")), size*0.025)
		}
		from = max(from, to)
	}
	digits := optDigits(e.o)
	if digits < 0 && hi-lo >= 10 {
		digits = 0
	}
	txt := fmtVal(e.value, digits, cmp.Or(optS(e.o, "unit"), "%"))
	if _, set := e.o["unit"]; set {
		txt = fmtVal(e.value, digits, optS(e.o, "unit"))
	}
	if s := optS(e.o, "text"); s != "" {
		txt = s
	}
	vs := size * 0.2
	d.say(rect{cx - r, cy - vs*0.7, 2 * r, vs}, txt, d.bold(vs), d.th.text, 1)
	if l := optS(e.o, "label"); l != "" {
		ls := max(11, size*0.09)
		d.say(rect{cx - r, cy + vs*0.45, 2 * r, ls * 1.2}, l, d.f(ls), d.th.muted, 1)
	}
}

func (d *dc) indicator(e *elem, b rect) {
	tone := "off"
	switch v := e.value.(type) {
	case bool:
		tone = map[bool]string{true: "good", false: "off"}[v]
	case string:
		tone = cmp.Or(v, "off")
	}
	tone = cmp.Or(optS(e.o, "tone"), tone)
	d.c.fill(circle(b.x+5, b.y+10, 5), d.th.tone(tone))
	d.say(rect{b.x + 16, b.y, b.w - 16, 20}, optS(e.o, "label"), d.f(14), d.th.text, 0)
}

func (d *dc) badge(b rect, text, tone string) float64 {
	f := d.f(12)
	w := min(b.w, d.c.width(text, f)+26)
	col := d.th.tone(cmp.Or(tone, "neutral"))
	d.c.fill(box(rect{b.x, b.y + 1, w, 18}, 9), mix(col, d.th.card, 0.16))
	d.c.fill(circle(b.x+9, b.y+10, 3), col)
	d.say(rect{b.x + 16, b.y + 1, w - 20, 18}, text, f, d.th.text, 0)
	return w
}

func (d *dc) keyValue(e *elem, b rect) {
	kw := 0.0
	for _, r := range e.rows {
		kw = max(kw, d.c.width(fmt.Sprint(r["label"]), d.f(13)))
	}
	kw = min(kw, b.w*0.45)
	for i, r := range e.rows {
		y := b.y + float64(i)*20
		if y+16 > b.y+b.h {
			break
		}
		d.say(rect{b.x, y, kw, 18}, fmt.Sprint(r["label"]), d.f(13), d.th.muted, 0)
		d.say(rect{b.x + kw + 12, y, b.w - kw - 12, 18}, fmtVal(r["value"], -1, ""), d.f(13), d.th.text, 0)
	}
}

// ---- tables and lists

func (d *dc) table(e *elem, b rect) {
	if len(e.rows) == 0 {
		d.empty(b, cmp.Or(optS(e.o, "empty"), "Nothing yet"))
		return
	}
	f, hf := d.f(12.5), d.bold(11.5)
	text := func(c column, v any) (string, string) {
		switch x := v.(type) {
		case cell:
			return x.text, x.tone
		case bool:
			if c.typ == "check" { // shortcut: no ✓ and ✕, which the Go fonts don't have
				return map[bool]string{true: "Yes", false: "No"}[x], map[bool]string{true: "good", false: "bad"}[x]
			}
		}
		if c.typ == "badge" {
			s := fmtVal(v, c.digits, c.unit)
			return s, cmp.Or(c.tones[s], "neutral")
		}
		if ms, ok := v.(float64); ok && c.typ == "time" {
			return time.UnixMilli(int64(ms)).In(d.loc).Format("Jan 2 15:04:05"), ""
		}
		return fmtVal(v, c.digits, c.unit), ""
	}
	// widths: by the longest text in each column (of the rows that show), shrunk to fit
	ws := make([]float64, len(e.cols))
	for i, c := range e.cols {
		ws[i] = d.c.width(strings.ToUpper(c.label), hf)
		for _, r := range e.rows[:min(len(e.rows), 60)] {
			s, _ := text(c, r[c.key])
			ws[i] = max(ws[i], min(d.c.width(s, f), 360))
		}
		if c.typ == "check" || c.typ == "badge" {
			ws[i] += 26 // a badge's dot and padding
		}
		ws[i] += 14
	}
	total := 0.0
	for _, w := range ws {
		total += w
	}
	if total > b.w {
		for i := range ws {
			ws[i] *= b.w / total
		}
	} else if len(ws) > 0 { // the first column, usually the names, takes the rest
		ws[0] += b.w - total
	}
	y := b.y
	x := b.x
	for i, c := range e.cols {
		al := map[bool]int{true: 2, false: 0}[c.right]
		d.say(rect{x, y, ws[i] - 10, 22}, strings.ToUpper(c.label), hf, d.th.muted, al)
		x += ws[i]
	}
	y += 24
	d.c.fill(box(rect{b.x, y - 1, b.w, 1}, 0), d.th.line)
	rh := 22.0
	fitRows := int((b.y + b.h - y) / rh)
	shown := e.rows
	if len(shown) > fitRows {
		shown = shown[:max(0, fitRows-1)]
	}
	for ri, r := range shown {
		x = b.x
		if optB(e.o, "striped") && ri%2 == 1 {
			d.c.fill(box(rect{b.x, y, b.w, rh}, 4), d.th.field)
		}
		for i, c := range e.cols {
			s, tone := text(c, r[c.key])
			cb := rect{x, y, ws[i] - 10, rh}
			switch {
			case tone != "" && (c.typ == "badge" || c.typ == "check"):
				d.badge(rect{cb.x, cb.y + 1, cb.w, cb.h}, s, tone)
			case tone != "":
				d.say(cb, s, d.bold(12.5), d.th.tone(tone), map[bool]int{true: 2, false: 0}[c.right])
			default:
				d.say(cb, s, f, d.th.text, map[bool]int{true: 2, false: 0}[c.right])
			}
			x += ws[i]
		}
		y += rh
		d.c.fill(box(rect{b.x, y - 1, b.w, 1}, 0), mix(d.th.line, d.th.card, 0.6))
	}
	if left := len(e.rows) - len(shown); left > 0 {
		d.say(rect{b.x, y, b.w, rh}, fmt.Sprintf("… and %d more %s", left, map[bool]string{true: "row", false: "rows"}[left == 1]), d.f(12), d.th.muted, 0)
	}
}

func (d *dc) list(e *elem, b rect) {
	if len(e.rows) == 0 {
		d.empty(b, cmp.Or(optS(e.o, "empty"), "Nothing yet"))
		return
	}
	y := b.y
	for i, it := range e.rows {
		sub := fmt.Sprint(cmp.Or(it["sub"], any("")))
		if sub == "—" { // a missing value: no line for it
			sub = ""
		}
		h := map[bool]float64{true: 42, false: 34}[sub != ""]
		if y+h > b.y+b.h+2 {
			if left := len(e.rows) - i; left > 0 {
				d.say(rect{b.x, y, b.w, 20}, fmt.Sprintf("… and %d more", left), d.f(12), d.th.muted, 0)
			}
			return
		}
		if i > 0 {
			d.c.fill(box(rect{b.x, y, b.w, 1}, 0), d.th.line)
		}
		x := b.x + 4
		if t, ok := it["tone"]; ok {
			tone := fmt.Sprint(t)
			if tb, isB := t.(bool); isB {
				tone = map[bool]string{true: "good", false: "off"}[tb]
			}
			d.c.fill(circle(x+5, y+h/2, 5), d.th.tone(cmp.Or(tone, "off")))
			x += 22
		}
		val := ""
		if v, ok := it["value"]; ok && v != nil {
			val = fmtVal(v, -1, "")
		}
		vw := 0.0
		if val != "" {
			vw = min(d.c.width(val, d.f(13)), b.w*0.4)
			d.say(rect{b.x + b.w - vw - 4, y, vw, h}, val, d.f(13), d.th.muted, 2)
		}
		tw := b.x + b.w - x - vw - 12
		if sub != "" {
			d.say(rect{x, y + 5, tw, 18}, fmt.Sprint(it["label"]), d.f(14), d.th.text, 0)
			d.say(rect{x, y + 22, tw, 16}, sub, d.f(12), d.th.muted, 0)
		} else {
			d.say(rect{x, y, tw, h}, fmt.Sprint(it["label"]), d.f(14), d.th.text, 0)
		}
		y += h
	}
}

const logBars = 72.0 // the height of a logs element's counts over its lines, as on a dashboard

// logs draws a logs element: its counts by level as stacked bars (style counts or both) and its lines.
func (d *dc) logs(e *elem, b rect) {
	if style := optS(e.o, "style"); style == "counts" || style == "both" && len(e.series) > 0 {
		h := b.h
		if style == "both" {
			h = min(logBars, b.h/2)
		}
		d.chart(&elem{kind: "chart", series: e.series, o: map[string]any{"type": "bar", "stacked": "true", "legend": false}}, rect{b.x, b.y, b.w, h}) // the lines' colors say which is which
		if style == "counts" {
			return
		}
		b.y, b.h = b.y+h+6, b.h-h-6
	}
	if len(e.lines) == 0 {
		d.empty(b, "No log lines in this time range")
		return
	}
	f := d.mono(11)
	lh := 15.0
	n := max(0, int(b.h/lh))
	var lines []repLine
	for _, l := range e.lines { // an entry of several lines, like a stack trace, a row each, as on a dashboard
		for i, text := range strings.Split(strings.TrimRight(l.text, "\r\n"), "\n") {
			if i > 0 {
				l = repLine{level: l.level}
			}
			l.text = strings.TrimSuffix(text, "\r")
			lines = append(lines, l)
		}
	}
	if len(lines) > n { // the latest that fit, oldest at the top
		lines = lines[len(lines)-n:]
	}
	lv := map[string]color.NRGBA{"error": d.th.bad, "warn": d.th.warn, "info": d.th.accent, "debug": d.th.muted}
	for i, l := range lines {
		y := b.y + float64(i)*lh + 11
		x := b.x
		if l.hasT {
			ts := time.UnixMilli(l.t).In(d.loc).Format(map[bool]string{true: "Jan 2 15:04:05", false: "15:04:05"}[d.to-d.from > 864e5])
			d.c.text(x, y, ts, f, d.th.muted)
			x += d.c.width(ts+" ", f)
		}
		if l.hasLvl {
			tag := map[string]string{"error": "ERROR", "warn": "WARN ", "info": "INFO ", "debug": "DEBUG"}[l.level]
			if tag != "" {
				d.c.text(x, y, tag, f, lv[l.level])
				x += d.c.width(tag+" ", f)
			}
		}
		if l.src != "" {
			d.c.text(x, y, l.src, f, d.th.accent)
			x += d.c.width(l.src+" ", f)
		}
		col := d.th.text
		if l.level == "error" || l.level == "warn" {
			col = lv[l.level]
		} else if l.level == "debug" {
			col = d.th.muted
		}
		d.c.text(x, y, fit(d.c, strings.ReplaceAll(l.text, "\t", "    "), f, b.x+b.w-x), f, col)
	}
}

// ---- small charts

func (d *dc) sparkline(b rect, pts [][2]float64, col color.NRGBA, o map[string]any) {
	var v []float64
	for _, p := range pts {
		if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
			v = append(v, p[1])
		}
	}
	if len(v) < 2 {
		return
	}
	lo, hi := slices.Min(v), slices.Max(v)
	lo, hi = optOr(o, "min", lo), optOr(o, "max", hi)
	span := hi - lo
	if span == 0 {
		span = 1
	}
	var ln shape
	under := shape{}
	under.moveTo(b.x, b.y+b.h)
	for i, x := range v {
		px := b.x + float64(i)/float64(len(v)-1)*b.w
		py := b.y + b.h - 2 - (x-lo)/span*(b.h-4)
		if i == 0 {
			ln.moveTo(px, py)
		} else {
			ln.lineTo(px, py)
		}
		under.lineTo(px, py)
	}
	under.lineTo(b.x+b.w, b.y+b.h)
	under.close()
	d.c.fill(under, mix(col, d.th.card, 0.18))
	d.c.stroke(ln, col, 1.5)
}

func (d *dc) columns(e *elem, b rect) {
	var v []float64
	if len(e.series) > 0 {
		for _, p := range e.series[0].pts {
			v = append(v, p[1])
		}
	}
	if len(v) == 0 {
		return
	}
	hi := optOr(e.o, "max", max(slices.Max(v), 1e-9))
	ch := b.h
	if len(e.labels) > 0 {
		ch -= 14
	}
	w := b.w / float64(len(v))
	for i, x := range v {
		p := min(max(x/hi, 0), 1)
		tone := cmp.Or(level(x, e.o), optS(e.o, "tone"))
		d.c.fill(box(rect{b.x + float64(i)*w + w*0.15, b.y + ch*(1-p), w * 0.7, ch * p}, 2), d.th.tone(tone))
		if i < len(e.labels) {
			d.say(rect{b.x + float64(i)*w, b.y + ch, w, 14}, e.labels[i], d.f(10), d.th.muted, 1)
		}
	}
}

// ---- charts

// chart draws lines, areas, bars (grouped or stacked, or as shares), scatter points, a heatmap or a pie, with axes,
// gridlines, zones, annotations and a legend, as ui.chart does.
func (d *dc) chart(e *elem, b rect) {
	typ := cmp.Or(optS(e.o, "type"), "line")
	S := slices.DeleteFunc(slices.Clone(e.series), func(s series) bool { return len(s.pts) == 0 })
	if len(S) == 0 {
		d.empty(b, "No data in this time range")
		return
	}
	if n, ok := optF(e.o, "cut"); ok { // series past maxSeries
		d.say(rect{b.x, b.y + b.h - 16, b.w, 16}, fmt.Sprintf("%d more not shown", int(n)), d.f(12), d.th.muted, 0)
		b.h -= 20
	}
	if typ == "pie" || typ == "donut" {
		d.pie(e, S, b, typ == "donut")
		return
	}
	plot := b
	// the legend: a list of keys, or a table with stats
	legend := optS(e.o, "legend")
	if legend == "" {
		legend = map[bool]string{true: "list", false: "none"}[len(S) > 1]
		if v, ok := e.o["legend"].(bool); ok && !v {
			legend = "none"
		}
	}
	if legend == "true" {
		legend = "list"
	}
	if typ == "heatmap" {
		legend = "none"
	}
	if legend == "table" {
		rows := min(len(S), max(1, int(b.h*0.35/18)))
		h := float64(rows+1) * 18
		plot.h -= h + 6
		d.legendTable(e, S[:rows], rect{b.x, b.y + b.h - h, b.w, h})
	} else if legend == "list" {
		h := d.legendList(S, rect{b.x, 0, b.w, 0}, false)
		plot.h -= h + 6
		d.legendList(S, rect{b.x, b.y + b.h - h, b.w, h}, true)
	}
	unit := optS(e.o, "unit")
	cat := len(e.labels) > 0 // categories along x, else times (ms)
	if typ == "heatmap" {
		d.heatmap(e, S, plot)
		return
	}
	// the value range: stacked sums, zero for bars and areas
	stacked := optS(e.o, "stacked")
	stacked = map[string]string{"true": "true", "percent": "percent"}[stacked]
	if typ == "line" || typ == "scatter" {
		stacked = ""
	}
	xs := map[float64]bool{}
	for _, s := range S {
		for _, p := range s.pts {
			xs[p[0]] = true
		}
	}
	xl := slices.Sorted(maps.Keys(xs))
	lo, hi := math.Inf(1), math.Inf(-1)
	rlo, rhi := math.Inf(1), math.Inf(-1)
	if stacked != "" {
		for _, x := range xl {
			pos, neg, tot := 0.0, 0.0, 0.0
			for _, s := range S {
				if v := valAt(s, x); !math.IsNaN(v) {
					tot += math.Abs(v)
					if v >= 0 {
						pos += v
					} else {
						neg += v
					}
				}
			}
			if stacked == "percent" {
				pos, neg = 100*pos/max(tot, 1e-12), 100*neg/max(tot, 1e-12)
			}
			lo, hi = min(lo, neg), max(hi, pos)
		}
		if stacked == "percent" {
			unit = "%"
		}
	} else {
		for _, s := range S {
			for _, p := range s.pts {
				if math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
					continue
				}
				if s.axis == "right" {
					rlo, rhi = min(rlo, p[1]), max(rhi, p[1])
				} else {
					lo, hi = min(lo, p[1]), max(hi, p[1])
				}
			}
		}
	}
	if math.IsInf(lo, 1) {
		lo, hi = 0, 1
	}
	if typ == "bar" || typ == "hbar" || typ == "area" || stacked != "" {
		lo, hi = min(lo, 0), max(hi, 0)
	}
	if v, ok := optF(e.o, "min"); ok {
		lo = v
	}
	if v, ok := optF(e.o, "max"); ok {
		hi = v
	}
	if hi <= lo {
		hi = lo + 1
	}
	if typ == "hbar" {
		d.hbars(e, S, plot, xl, lo, hi, stacked, unit)
		return
	}
	nt := max(2, int(plot.h/40))
	_, hasMin := optF(e.o, "min")
	_, hasMax := optF(e.o, "max")
	tk, step, lo, hi := ticks(lo, hi, nt, hasMin, hasMax)
	ax := 0.0
	for _, t := range tk {
		ax = max(ax, d.c.width(tickText(t, step, unit), d.f(10.5)))
	}
	right := slices.ContainsFunc(S, func(s series) bool { return s.axis == "right" })
	var rtk []float64
	var rstep, rax float64
	if right {
		if math.IsInf(rlo, 1) {
			rlo, rhi = 0, 1
		}
		rtk, rstep, rlo, rhi = ticks(rlo, rhi, nt, false, false)
		for _, t := range rtk {
			rax = max(rax, d.c.width(tickText(t, rstep, optS(e.o, "rightUnit")), d.f(10.5)))
		}
	}
	p := rect{plot.x + ax + 6, plot.y + 4, plot.w - ax - 6 - map[bool]float64{true: rax + 6, false: 0}[right], plot.h - 4 - 16}
	if p.w < 20 || p.h < 20 {
		return
	}
	yOf := func(v float64) float64 { return p.y + p.h - (v-lo)/(hi-lo)*p.h }
	ryOf := func(v float64) float64 { return p.y + p.h - (v-rlo)/(rhi-rlo)*p.h }
	x0, x1 := float64(d.from), float64(d.to)
	if cat || len(xl) > 0 && (xl[0] < x0 || xl[len(xl)-1] > x1) {
		x0, x1 = xl[0], xl[len(xl)-1]
	}
	slots := 0.0
	if typ == "bar" { // bars need a slot each; lines run from edge to edge, categories too
		slots = float64(len(xl))
	}
	xOf := func(x float64) float64 {
		if slots > 0 {
			i, _ := slices.BinarySearch(xl, x)
			return p.x + (float64(i)+0.5)*p.w/slots
		}
		if x1 == x0 { // one category in the middle; a lone point in time starts the line at the left, as on screens
			if cat {
				return p.x + p.w/2
			}
			return p.x
		}
		return p.x + (x-x0)/(x1-x0)*p.w
	}
	// zones behind, then gridlines and axes
	for _, z := range zonesOf(e.o) {
		zl, zh := max(z.from, lo), min(z.to, hi)
		if zh > zl {
			d.c.fill(box(rect{p.x, yOf(zh), p.w, yOf(zl) - yOf(zh)}, 0), mix(d.th.tone(z.tone), d.th.card, 0.12))
		}
	}
	for _, t := range tk {
		y := yOf(t)
		d.c.fill(box(rect{p.x, y - 0.5, p.w, 1}, 0), d.th.line)
		d.say(rect{plot.x, y - 7, ax, 14}, tickText(t, step, unit), d.f(10.5), d.th.muted, 2)
	}
	for _, t := range rtk {
		d.say(rect{p.x + p.w + 6, ryOf(t) - 7, rax, 14}, tickText(t, rstep, optS(e.o, "rightUnit")), d.f(10.5), d.th.muted, 0)
	}
	// x labels
	if cat {
		every := max(1, int(math.Ceil(float64(len(xl))*60/p.w)))
		for i, x := range xl {
			if i%every == 0 && int(x) < len(e.labels) {
				d.say(rect{xOf(x) - p.w/slots*float64(every)/2, p.y + p.h + 2, p.w / slots * float64(every), 14}, e.labels[int(x)], d.f(10.5), d.th.muted, 1)
			}
		}
	} else {
		span := x1 - x0
		stepMS := span / float64(max(1, len(xl)))
		for _, t := range timeTicks(int64(x0), int64(x1), max(2, int(p.w/60)), d.loc) {
			x := xOf(float64(t))
			if slots > 0 {
				x = p.x + (float64(t)-x0)/max(1, x1-x0)*p.w
			}
			s := timeText(t, span, stepMS, d.loc)
			w := d.c.width(s, d.f(10.5))
			if x-w/2 >= p.x-4 && x+w/2 <= p.x+p.w+4 {
				d.c.text(x-w/2, p.y+p.h+13, s, d.f(10.5), d.th.muted)
			}
		}
		// annotations: a line, or a band to its end, in its tone
		if e.o["annotations"] != false {
			for _, a := range d.notes {
				at, end := float64(a.Time), float64(a.End)
				if at > x1 || max(at, end) < x0 {
					continue
				}
				col := d.th.tone(cmp.Or(a.Tone, "neutral"))
				if end > at {
					xa, xb := max(xOf(at), p.x), min(xOf(end), p.x+p.w)
					d.c.fill(box(rect{xa, p.y, xb - xa, p.h}, 0), mix(col, d.th.card, 0.12))
				}
				if at >= x0 {
					d.c.fill(box(rect{xOf(at) - 0.5, p.y, 1, p.h}, 0), mix(col, d.th.card, 0.7))
					d.c.fill(circle(xOf(at), p.y+3, 3), col)
				}
			}
		}
	}
	d.c.clip(rect{p.x - 2, p.y - 2, p.w + 4, p.h + 4})
	defer d.c.unclip()
	n := len(S)
	color := func(i int) color.NRGBA { return d.th.paint(S[i].tone, i, n) }
	byValue := optS(e.o, "color") == "value"
	if typ == "bar" {
		sw := p.w / max(1, slots)
		for xi, x := range xl {
			pos, neg, tot := 0.0, 0.0, 0.0
			if stacked == "percent" {
				for _, s := range S {
					if v := valAt(s, x); !math.IsNaN(v) {
						tot += math.Abs(v)
					}
				}
			}
			for i, s := range S {
				v := valAt(s, x)
				if math.IsNaN(v) {
					continue
				}
				if stacked == "percent" {
					v = 100 * v / max(tot, 1e-12)
				}
				col := color(i)
				if byValue {
					col = d.th.tone(cmp.Or(zoneTone(e.o, v), level(v, e.o), S[i].tone, "accent"))
				} else if l := level(v, e.o); l != "" {
					col = d.th.tone(l)
				}
				var bx, bw, y0, y1 float64
				if stacked != "" {
					bx, bw = p.x+float64(xi)*sw+sw*0.15, sw*0.7
					if v >= 0 {
						y0, y1 = yOf(pos), yOf(pos+v)
						pos += v
					} else {
						y0, y1 = yOf(neg), yOf(neg+v)
						neg += v
					}
				} else {
					gw := sw * 0.8 / float64(n)
					bx, bw = p.x+float64(xi)*sw+sw*0.1+float64(i)*gw, max(0.5, gw-1)
					y0, y1 = yOf(max(lo, 0)), yOf(v)
				}
				top, h := min(y0, y1), math.Abs(y1-y0)
				d.c.fill(box(rect{bx, top, bw, h}, min(3, bw/4)), col)
			}
		}
		return
	}
	// lines and areas, stacked from the bottom when asked
	base := map[float64]float64{}
	for i := range S {
		s := S[i]
		col := color(i)
		yf := yOf
		if s.axis == "right" {
			yf = ryOf
		}
		var runs [][][2]float64
		var run [][2]float64
		var bases [][]float64
		var rb []float64
		for _, x := range xl {
			v := valAt(s, x)
			if math.IsNaN(v) && stacked == "" {
				if len(run) > 0 {
					runs, bases = append(runs, run), append(bases, rb)
				}
				run, rb = nil, nil
				continue
			}
			if math.IsNaN(v) {
				v = 0
			}
			b0 := base[x]
			if stacked == "percent" {
				tot := 0.0
				for _, t := range S {
					if w := valAt(t, x); !math.IsNaN(w) {
						tot += math.Abs(w)
					}
				}
				v = 100 * v / max(tot, 1e-12)
			}
			if stacked != "" {
				base[x] = b0 + v
				v += b0
			}
			run = append(run, [2]float64{xOf(x), yf(v)})
			rb = append(rb, yf(map[bool]float64{true: b0, false: max(lo, 0)}[stacked != ""]))
		}
		if len(run) > 0 {
			runs, bases = append(runs, run), append(bases, rb)
		}
		for ri, r := range runs {
			if typ == "scatter" {
				for _, q := range r {
					d.c.fill(circle(q[0], q[1], 2.5), col)
				}
				continue
			}
			ln := curve(r, optS(e.o, "curve"))
			if typ == "area" || stacked != "" || optB(e.o, "gradient") {
				area := slices.Clone(ln)
				for j := len(r) - 1; j >= 0; j-- {
					area.lineTo(r[j][0], bases[ri][j])
				}
				area.close()
				d.c.fill(area, mix(col, d.th.card, map[bool]float64{true: 0.35, false: 0.2}[stacked != ""]))
			}
			if len(r) == 1 {
				d.c.fill(circle(r[0][0], r[0][1], 2), col)
			}
			d.c.stroke(ln, col, 1.75)
		}
	}
}

// curve is a path through points: straight, in steps, or smooth (monotone, never overshooting), as ui.js draws them.
func curve(p [][2]float64, kind string) shape {
	var out shape
	out.moveTo(p[0][0], p[0][1])
	switch {
	case kind == "step":
		for i := 1; i < len(p); i++ {
			out.lineTo(p[i][0], p[i-1][1])
			out.lineTo(p[i][0], p[i][1])
		}
	case kind == "smooth" && len(p) > 2:
		n := len(p)
		dd, m := make([]float64, n-1), make([]float64, n)
		for i := 0; i < n-1; i++ {
			dx := p[i+1][0] - p[i][0]
			if dx == 0 {
				dx = 1
			}
			dd[i] = (p[i+1][1] - p[i][1]) / dx
		}
		for i := range n {
			switch {
			case i == 0:
				m[i] = dd[0]
			case i == n-1:
				m[i] = dd[n-2]
			case dd[i-1]*dd[i] <= 0:
				m[i] = 0
			default:
				m[i] = 2 / (1/dd[i-1] + 1/dd[i])
			}
		}
		for i := 0; i < n-1; i++ {
			k := (p[i+1][0] - p[i][0]) / 3
			out.curveTo(p[i][0]+k, p[i][1]+m[i]*k, p[i+1][0]-k, p[i+1][1]-m[i+1]*k, p[i+1][0], p[i+1][1])
		}
	default:
		for _, q := range p[1:] {
			out.lineTo(q[0], q[1])
		}
	}
	return out
}

// valAt is series s's value at x, NaN if it has none there.
func valAt(s series, x float64) float64 {
	i := sort.Search(len(s.pts), func(i int) bool { return s.pts[i][0] >= x })
	if i < len(s.pts) && s.pts[i][0] == x {
		return s.pts[i][1]
	}
	return math.NaN()
}

type zone struct {
	from, to float64
	tone     string
}

// zonesOf reads a chart's zones: [{ from, to, tone }], or true for ones made from warn and bad.
func zonesOf(o map[string]any) []zone {
	var out []zone
	switch z := o["zones"].(type) {
	case []any:
		for _, x := range z {
			m, _ := x.(map[string]any)
			out = append(out, zone{optOr(m, "from", math.Inf(-1)), optOr(m, "to", math.Inf(1)), optS(m, "tone")})
		}
	case []zone:
		out = z
	case bool:
		warn, hw := optF(o, "warn")
		bad, hb := optF(o, "bad")
		if z && hw {
			out = append(out, zone{warn, map[bool]float64{true: bad, false: math.Inf(1)}[hb], "warn"})
		}
		if z && hb {
			out = append(out, zone{bad, math.Inf(1), "bad"})
		}
	}
	return out
}

func zoneTone(o map[string]any, v float64) string {
	for _, z := range zonesOf(o) {
		if v >= z.from && v < z.to {
			return z.tone
		}
	}
	return ""
}

// legendList draws (or measures) the keys of the series, wrapping to more lines as needed; it returns the height.
func (d *dc) legendList(S []series, b rect, draw bool) float64 {
	x, y := b.x, b.y
	f := d.f(11.5)
	for i, s := range S {
		w := min(d.c.width(s.name, f)+14, b.w)
		if x+w > b.x+b.w && x > b.x {
			x, y = b.x, y+16
		}
		if draw {
			d.c.fill(box(rect{x, y + 4, 10, 8}, 2), d.th.paint(s.tone, i, len(S)))
			d.c.text(x+14, y+12, fit(d.c, s.name, f, b.x+b.w-x-14), f, d.th.muted)
		}
		x += w + 6
	}
	return y - b.y + 16
}

func (d *dc) legendTable(e *elem, S []series, b rect) {
	f := d.f(11.5)
	cw := 70.0
	nw := b.w - 3*cw
	y := b.y
	for i, h := range []string{"Last", "Mean", "Max"} {
		d.say(rect{b.x + nw + float64(i)*cw, y, cw - 6, 16}, h, d.bold(11), d.th.muted, 2)
	}
	for i, s := range S {
		y += 18
		d.c.fill(box(rect{b.x, y + 4, 10, 8}, 2), d.th.paint(s.tone, i, len(S)))
		d.say(rect{b.x + 14, y, nw - 20, 16}, s.name, f, d.th.text, 0)
		var v []float64
		for _, p := range s.pts {
			if !math.IsNaN(p[1]) {
				v = append(v, p[1])
			}
		}
		if len(v) == 0 {
			continue
		}
		sum := 0.0
		for _, x := range v {
			sum += x
		}
		unit := cmp.Or(s.unit, optS(e.o, "unit"))
		for j, x := range []float64{v[len(v)-1], sum / float64(len(v)), slices.Max(v)} {
			d.say(rect{b.x + nw + float64(j)*cw, y, cw - 6, 16}, fmtNum(x, optDigits(e.o), unit), f, d.th.text, 2)
		}
	}
}

// timeTicks picks about n round moments from a to b (ms), on whole minutes, hours or days in loc.
func timeTicks(a, b int64, n int, loc *time.Location) []int64 {
	span := time.Duration(b-a) * time.Millisecond
	steps := []time.Duration{time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute,
		30 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 48 * time.Hour, 7 * 24 * time.Hour, 14 * 24 * time.Hour, 30 * 24 * time.Hour}
	step := steps[len(steps)-1]
	for _, s := range steps {
		if span/s <= time.Duration(n) {
			step = s
			break
		}
	}
	t := time.UnixMilli(a).In(loc)
	if step >= 24*time.Hour {
		t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	} else {
		_, off := t.Zone()
		z := time.Duration(off) * time.Second
		t = t.Add(z).Truncate(step).Add(-z)
	}
	var out []int64
	for ; t.UnixMilli() <= b && len(out) < 100; t = t.Add(step) {
		if step >= 24*time.Hour { // days stay at midnight across daylight saving changes
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		}
		if t.UnixMilli() >= a {
			out = append(out, t.UnixMilli())
		}
	}
	return out
}

func (d *dc) pie(e *elem, S []series, b rect, donut bool) {
	type slice struct {
		name string
		v    float64
		tone string
	}
	var sl []slice
	total := 0.0
	for _, s := range S {
		v := s.pts[len(s.pts)-1][1]
		if math.IsNaN(v) || v <= 0 {
			continue
		}
		sl = append(sl, slice{s.name, v, s.tone})
		total += v
	}
	if total == 0 {
		d.empty(b, "No data in this time range")
		return
	}
	lw := min(b.w*0.4, 160.0)
	r := min(b.h, b.w-lw) / 2 * 0.9
	cx, cy := b.x+(b.w-lw)/2, b.y+b.h/2
	a := -math.Pi / 2
	unit := optS(e.o, "unit")
	for i, s := range sl {
		a1 := a + s.v/total*2*math.Pi
		var p shape
		if donut {
			p.arc(cx, cy, r, a, a1)
			p.arc(cx, cy, r*0.6, a1, a)
		} else {
			p.moveTo(cx, cy)
			p.arc(cx, cy, r, a, a1)
		}
		p.close()
		d.c.fill(p, d.th.paint(s.tone, i, len(sl)))
		d.c.stroke(p, d.th.card, 1.5)
		a = a1
	}
	if donut {
		d.say(rect{cx - r*0.55, cy - 10, r * 1.1, 20}, fmtNum(total, optDigits(e.o), unit), d.bold(min(18, r*0.3)), d.th.text, 1)
	}
	y := b.y + max(0, (b.h-float64(len(sl))*18)/2)
	for i, s := range sl {
		if y+16 > b.y+b.h {
			break
		}
		x := b.x + b.w - lw + 8
		d.c.fill(box(rect{x, y + 4, 10, 8}, 2), d.th.paint(s.tone, i, len(sl)))
		label := s.name + "  " + fmtNum(s.v/total*100, 1, "%")
		d.say(rect{x + 14, y, lw - 22, 16}, label, d.f(11.5), d.th.muted, 0)
		y += 18
	}
}

// hbars draws bars sideways, as ui.chart's hbar does: a row for each x, labeled on the left, the values along the
// bottom, the series side by side in a row or stacked (as shares of the row with stacked: percent).
func (d *dc) hbars(e *elem, S []series, b rect, xl []float64, lo, hi float64, stacked, unit string) {
	label := func(x float64) string {
		if len(e.labels) == 0 {
			return timeText(int64(x), xl[len(xl)-1]-xl[0], (xl[len(xl)-1]-xl[0])/float64(len(xl)), d.loc)
		}
		if i := int(x); i >= 0 && i < len(e.labels) {
			return e.labels[i]
		}
		return ""
	}
	lw := 4.0
	for _, x := range xl {
		lw = max(lw, d.c.width(label(x), d.f(10.5))+8)
	}
	lw = min(lw, b.w*0.4)
	p := rect{b.x + lw, b.y + 4, b.w - lw - 8, b.h - 4 - 20}
	if p.w < 20 || p.h < 8 {
		return
	}
	_, fixLo := optF(e.o, "min")
	_, fixHi := optF(e.o, "max")
	tk, step, lo, hi := ticks(lo, hi, max(1, int(p.w/64)), fixLo, fixHi)
	xOf := func(v float64) float64 { return p.x + (v-lo)/(hi-lo)*p.w }
	for i, t := range tk {
		x, u := xOf(t), ""
		if i == len(tk)-1 { // the unit once, on the last value
			u = unit
		}
		s := tickText(t, step, u)
		w := d.c.width(s, d.f(10.5))
		d.c.fill(box(rect{x - 0.5, p.y, 1, p.h}, 0), d.th.line)
		d.c.text(min(max(x-w/2, b.x), b.x+b.w-w), p.y+p.h+14, s, d.f(10.5), d.th.muted)
	}
	base := xOf(min(max(0, lo), hi))
	d.c.fill(box(rect{base - 0.5, p.y, 1, p.h}, 0), mix(d.th.text, d.th.card, 0.22))
	n, groups := len(S), len(S)
	if stacked != "" {
		groups = 1
	}
	band := p.h / float64(len(xl))
	bh := max(1, min(24, (band*0.8-2*float64(groups-1))/float64(groups)))
	for i, x := range xl {
		d.say(rect{b.x, p.y + band*(float64(i)+0.5) - 7, lw - 6, 14}, label(x), d.f(10.5), d.th.muted, 2)
	}
	d.c.clip(rect{p.x - 2, p.y - 2, p.w + 4, p.h + 4}) // past a max, bars end at the edge
	defer d.c.unclip()
	for i, x := range xl {
		cy := p.y + band*(float64(i)+0.5)
		pos, neg, tot := 0.0, 0.0, 0.0
		for _, s := range S {
			if v := valAt(s, x); !math.IsNaN(v) {
				tot += math.Abs(v)
			}
		}
		for j, s := range S {
			v := valAt(s, x)
			if math.IsNaN(v) {
				continue
			}
			col := d.th.paint(s.tone, j, n)
			if l := level(v, e.o); l != "" && n == 1 {
				col = d.th.tone(l)
			}
			x0, x1, y := base, xOf(v), cy-bh/2
			if stacked != "" {
				if stacked == "percent" {
					v = 100 * v / max(tot, 1e-12)
				}
				at := &pos // positive values stack to the right, negative ones to the left
				if v < 0 {
					at = &neg
				}
				x0, x1 = xOf(*at), xOf(*at+v)
				*at += v
			} else {
				y += (float64(j) - float64(groups-1)/2) * (bh + 2)
			}
			d.c.fill(box(rect{min(x0, x1), y, math.Abs(x1 - x0), bh}, min(3, bh/4)), col)
		}
	}
}

// heatmap is a row of cells per series over time, colored from the card to the accent (or colors) by value.
func (d *dc) heatmap(e *elem, S []series, b rect) {
	lw := 0.0
	for _, s := range S {
		lw = max(lw, d.c.width(s.name, d.f(10.5)))
	}
	lw = min(lw+6, b.w*0.3)
	xs := map[float64]bool{}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range S {
		for _, p := range s.pts {
			xs[p[0]] = true
			if !math.IsNaN(p[1]) {
				lo, hi = min(lo, p[1]), max(hi, p[1])
			}
		}
	}
	xl := slices.Sorted(maps.Keys(xs))
	p := rect{b.x + lw, b.y, b.w - lw, b.h - 16}
	rh := p.h / float64(len(S))
	cw := p.w / float64(max(1, len(xl)))
	logScale := optB(e.o, "log")
	norm := func(v float64) float64 {
		if logScale {
			return math.Log1p(max(0, v-lo)) / math.Log1p(max(hi-lo, 1e-12))
		}
		return (v - lo) / max(hi-lo, 1e-12)
	}
	stops := rampStops(d.th, e.o["colors"])
	for i, s := range S {
		y := p.y + float64(i)*rh
		d.say(rect{b.x, y, lw - 6, rh}, s.name, d.f(10.5), d.th.muted, 2)
		for _, q := range s.pts {
			if math.IsNaN(q[1]) {
				continue
			}
			j, _ := slices.BinarySearch(xl, q[0])
			d.c.fill(box(rect{p.x + float64(j)*cw, y, cw + 0.3, rh - 1}, 0), ramp(stops, norm(q[1])))
		}
	}
	span := float64(d.to - d.from)
	for _, t := range timeTicks(int64(xl[0]), int64(xl[len(xl)-1]), max(2, int(p.w/90)), d.loc) {
		x := p.x + (float64(t)-xl[0])/max(1, xl[len(xl)-1]-xl[0])*p.w
		s := timeText(t, span, span/float64(len(xl)), d.loc)
		w := d.c.width(s, d.f(10.5))
		if x-w/2 >= p.x && x+w/2 <= p.x+p.w {
			d.c.text(x-w/2, p.y+p.h+13, s, d.f(10.5), d.th.muted)
		}
	}
}

// rampStops are the colors of a value scale: tones or CSS colors from low to high, a named ramp, or the card to the
// accent.
func rampStops(th *theme, v any) []color.NRGBA {
	named := map[string][]string{"heat": {"#2c7bb6", "#abd9e9", "#ffffbf", "#fdae61", "#d7191c"}, "traffic": {"good", "warn", "bad"},
		"cool": {"#e0f3db", "#43a2ca", "#0868ac"}}
	var list []string
	switch x := v.(type) {
	case string:
		list = named[x]
	case []any:
		for _, c := range x {
			list = append(list, fmt.Sprint(c))
		}
	}
	if len(list) < 2 {
		return []color.NRGBA{mix(th.accent, th.card, 0.12), th.accent}
	}
	out := make([]color.NRGBA, len(list))
	for i, c := range list {
		out[i] = th.tone(c)
	}
	return out
}

func ramp(stops []color.NRGBA, t float64) color.NRGBA {
	t = min(max(t, 0), 1) * float64(len(stops)-1)
	k := min(int(t), len(stops)-2)
	return mix(stops[k+1], stops[k], t-float64(k))
}

// ---- timelines, status history and histograms

// stateColors gives each state its tone, or the next chart color in the order they first show.
func (d *dc) stateColors(states map[string]any, seen []string) map[string]color.NRGBA {
	out := map[string]color.NRGBA{}
	i := 0
	for _, s := range seen {
		if t, ok := states[s]; ok {
			out[s] = d.th.tone(fmt.Sprint(t))
			continue
		}
		out[s] = d.th.paint("", i, 2)
		i++
	}
	return out
}

func (d *dc) stateLegend(e *elem, seen []string, cols map[string]color.NRGBA, b rect) float64 {
	type key struct {
		col  color.NRGBA
		text string
	}
	var keys []key
	if l, ok := e.o["legend"].([]any); ok {
		for _, x := range l {
			if pair, ok := x.([]any); ok && len(pair) == 2 {
				keys = append(keys, key{d.th.tone(fmt.Sprint(pair[0])), fmt.Sprint(pair[1])})
			}
		}
	} else {
		for _, s := range seen {
			keys = append(keys, key{cols[s], s})
		}
	}
	x, y := b.x, b.y+b.h-16
	for _, k := range keys {
		w := d.c.width(k.text, d.f(11.5)) + 22
		if x+w > b.x+b.w {
			break
		}
		d.c.fill(box(rect{x, y + 4, 10, 8}, 2), k.col)
		d.c.text(x+14, y+12, k.text, d.f(11.5), d.th.muted)
		x += w
	}
	return 20
}

func (d *dc) timeline(e *elem, b rect) {
	if len(e.tl) == 0 {
		d.empty(b, "No data in this time range")
		return
	}
	var seen []string
	for _, r := range e.tl {
		for _, p := range r.points {
			if !slices.Contains(seen, p.state) {
				seen = append(seen, p.state)
			}
		}
	}
	states, _ := e.o["states"].(map[string]any)
	cols := d.stateColors(states, seen)
	lh := d.stateLegend(e, seen, cols, b)
	lw := 0.0
	for _, r := range e.tl {
		lw = max(lw, d.c.width(r.label, d.f(11.5)))
	}
	lw = min(lw+8, b.w*0.3)
	p := rect{b.x + lw, b.y, b.w - lw, b.h - lh - 16}
	start, end := optOr(e.o, "start", float64(d.from)), optOr(e.o, "end", float64(d.to))
	rh := min(28, p.h/float64(len(e.tl)))
	xOf := func(t float64) float64 { return p.x + (min(max(t, start), end)-start)/max(1, end-start)*p.w }
	for i, r := range e.tl {
		y := p.y + float64(i)*rh
		d.say(rect{b.x, y, lw - 8, rh}, r.label, d.f(11.5), d.th.muted, 0)
		for j, pt := range r.points {
			to := cmp.Or(r.end, end)
			if j+1 < len(r.points) {
				to = r.points[j+1].t
			}
			x0, x1 := xOf(pt.t), xOf(to)
			if x1 > x0 {
				d.c.fill(box(rect{x0, y + 2, x1 - x0, rh - 4}, 0), cols[pt.state])
				if w := x1 - x0; w > 30 {
					d.say(rect{x0 + 4, y + 2, w - 8, rh - 4}, pt.state, d.f(10.5), d.th.base, 0)
				}
			}
		}
	}
	span := end - start
	for _, t := range timeTicks(int64(start), int64(end), max(2, int(p.w/90)), d.loc) {
		x := xOf(float64(t))
		s := timeText(t, span, span/100, d.loc)
		w := d.c.width(s, d.f(10.5))
		if x-w/2 >= p.x && x+w/2 <= p.x+p.w {
			d.c.text(x-w/2, p.y+float64(len(e.tl))*rh+13, s, d.f(10.5), d.th.muted)
		}
	}
}

func (d *dc) statusHistory(e *elem, b rect) {
	if len(e.sh) == 0 {
		d.empty(b, "No data in this time range")
		return
	}
	states, _ := e.o["states"].(map[string]any)
	var seen []string
	for _, r := range e.sh {
		for _, v := range r.values {
			if s, ok := v.(string); ok && !slices.Contains(seen, s) {
				seen = append(seen, s)
			}
		}
	}
	cols := d.stateColors(states, seen)
	lh := 0.0
	if len(seen) > 0 || e.o["legend"] != nil {
		lh = d.stateLegend(e, seen, cols, b)
	}
	lw := 0.0
	for _, r := range e.sh {
		lw = max(lw, d.c.width(r.label, d.f(11.5)))
	}
	lw = min(lw+8, b.w*0.3)
	n := 0
	for _, r := range e.sh {
		n = max(n, len(r.values))
	}
	p := rect{b.x + lw, b.y, b.w - lw, b.h - lh - 16}
	rh, cw := min(28, p.h/float64(len(e.sh))), p.w/float64(max(1, n))
	stops := rampStops(d.th, e.o["colors"])
	_, hasW := optF(e.o, "warn")
	_, hasB := optF(e.o, "bad")
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, r := range e.sh {
		for _, v := range r.values {
			if f, ok := v.(float64); ok {
				lo, hi = min(lo, f), max(hi, f)
			}
		}
	}
	for i, r := range e.sh {
		y := p.y + float64(i)*rh
		d.say(rect{b.x, y, lw - 8, rh}, r.label, d.f(11.5), d.th.muted, 0)
		for j, v := range r.values {
			cb := rect{p.x + float64(j)*cw + 0.5, y + 1, max(0.5, cw-1), rh - 2}
			col := d.th.field
			switch x := v.(type) {
			case float64:
				switch {
				case hasW || hasB:
					col = d.th.tone(cmp.Or(level(x, e.o), "good"))
				default:
					col = ramp(stops, (x-lo)/max(hi-lo, 1e-12))
				}
			case string:
				col = cols[x]
			}
			d.c.fill(box(cb, min(3, cw/4)), col)
		}
	}
	if len(e.buckets) > 1 {
		a, z := e.buckets[0], e.buckets[len(e.buckets)-1]
		for _, t := range timeTicks(int64(a), int64(z), max(2, int(p.w/90)), d.loc) {
			x := p.x + (float64(t)-a)/max(1, z-a)*(p.w-cw) + cw/2
			s := timeText(t, z-a, (z-a)/float64(len(e.buckets)), d.loc)
			w := d.c.width(s, d.f(10.5))
			if x-w/2 >= p.x && x+w/2 <= p.x+p.w {
				d.c.text(x-w/2, p.y+float64(len(e.sh))*rh+13, s, d.f(10.5), d.th.muted)
			}
		}
	}
}

func (d *dc) histogram(e *elem, b rect) {
	var v []float64
	for _, x := range e.vals {
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			v = append(v, x)
		}
	}
	if len(v) == 0 {
		d.empty(b, "No data in this time range")
		return
	}
	sort.Float64s(v)
	lo, hi := optOr(e.o, "min", v[0]), optOr(e.o, "max", v[len(v)-1])
	if hi <= lo {
		hi = lo + 1
	}
	n := int(optOr(e.o, "buckets", 0))
	var edges []float64
	if n > 0 {
		for i := 0; i <= n; i++ {
			edges = append(edges, lo+(hi-lo)*float64(i)/float64(n))
		}
	} else {
		_, step, a, z := ticks(lo, hi, max(4, int(b.w/40)), false, false)
		for x := a; x <= z+step/2; x += step {
			edges = append(edges, x)
		}
		if len(edges) < 2 {
			edges = []float64{lo, hi}
		}
	}
	counts := make([]float64, len(edges)-1)
	for _, x := range v {
		i := sort.SearchFloat64s(edges, x)
		if i > 0 && (i >= len(edges) || edges[i] > x) {
			i--
		}
		counts[min(max(i, 0), len(counts)-1)]++
	}
	top := slices.Max(counts)
	unit := optS(e.o, "unit")
	p := rect{b.x, b.y + 14, b.w, b.h - 14 - 16}
	bw := p.w / float64(len(counts))
	for i, c := range counts {
		if c == 0 {
			continue
		}
		h := c / top * p.h
		tone := cmp.Or(level(edges[i], e.o), optS(e.o, "tone"))
		d.c.fill(box(rect{p.x + float64(i)*bw + 1, p.y + p.h - h, bw - 2, h}, min(3, bw/4)), d.th.tone(tone))
	}
	every := max(1, int(math.Ceil(float64(len(edges))*60/p.w)))
	for i := 0; i < len(edges); i += every {
		x := p.x + float64(i)*bw
		s := fmtNum(edges[i], optDigits(e.o), unit)
		w := d.c.width(s, d.f(10.5))
		d.c.text(min(max(x-w/2, p.x), p.x+p.w-w), p.y+p.h+13, s, d.f(10.5), d.th.muted)
	}
	if marks, ok := e.o["marks"].([]any); ok {
		for _, m := range marks {
			q, ok := toNum(m)
			if !ok {
				continue
			}
			x := v[min(len(v)-1, max(0, int(math.Ceil(q/100*float64(len(v))))-1))]
			px := p.x + (x-edges[0])/max(1e-12, edges[len(edges)-1]-edges[0])*p.w
			d.c.fill(box(rect{px - 0.5, p.y, 1, p.h}, 0), d.th.text)
			d.c.text(px+3, b.y+10, "p"+strconv.FormatFloat(q, 'f', -1, 64)+" "+fmtNum(x, optDigits(e.o), unit), d.f(10.5), d.th.muted)
		}
	}
}

// ---- flame graphs

// flameGraph draws the tree as an icicle, the root on top, each frame as wide as its share of the total, colored by
// package as ui.flame does. A diff (/api/profiles/diff) is as wide as both ranges' shares together, red where it
// grew and green where it shrank, by how much.
func (d *dc) flameGraph(e *elem, b rect) {
	g := e.flame
	if g == nil || g.Total <= 0 && g.Total2 <= 0 || len(g.Nodes) == 0 {
		d.empty(b, "No profiles in this time range")
		return
	}
	diff := g.Diff && g.Total2 > 0
	rt, rb := float64(max(g.Total, 1)), float64(max(g.Total2, 1)) // in a diff, now is the second range, the base the first
	if diff {
		rt, rb = rb, rt
	}
	width := func(n []int64) (now, base, w float64) {
		if !diff || len(n) < 6 {
			return float64(n[3]) / rt, 0, float64(n[3]) / rt
		}
		now, base = float64(n[5])/rt, float64(n[3])/rb
		return now, base, (now + base) / 2
	}
	rh := 17.0
	at := map[int64]float64{} // where the next frame at each depth starts, in shares of the total
	for _, n := range g.Nodes {
		if len(n) < 4 {
			continue
		}
		depth := n[1]
		now, base, share := width(n)
		x := at[depth]
		at[depth] = x + share
		at[depth+1] = x
		y := b.y + float64(depth)*rh
		if y+rh > b.y+b.h {
			continue
		}
		px, w := b.x+x*b.w, share*b.w
		if w < 0.4 {
			continue
		}
		name := ""
		if int(n[0]) < len(g.Names) {
			name = g.Names[n[0]]
		}
		var col color.NRGBA
		if diff {
			r := (now - base) / max(now, base, 1e-12)
			p := math.Round(math.Abs(r)*6) * 10
			switch {
			case p == 0:
				col = mix(d.th.text, d.th.card, 0.14)
			case r > 0:
				col = mix(d.th.bad, d.th.card, (20+p)/100)
			default:
				col = mix(d.th.good, d.th.card, (20+p)/100)
			}
		} else {
			h := fnv.New32a()
			h.Write([]byte(flamePkg(name)))
			col = mix(d.th.series[h.Sum32()%8], d.th.card, 0.6)
		}
		d.c.fill(box(rect{px, y, max(0.5, w-1), rh - 1}, 2), col)
		if w > 24 {
			d.say(rect{px + 3, y, w - 6, rh - 1}, name, d.f(10.5), d.th.text, 0)
		}
	}
}

// flamePkg is a function's package, as ui.flame colors by: the name up to its last . or ::, before any space or (.
func flamePkg(s string) string {
	if i := strings.IndexAny(s, " ("); i >= 0 {
		s = s[:i]
	}
	if i := max(strings.LastIndex(s, "."), strings.LastIndex(s, "::")); i > 0 {
		return s[:i]
	}
	return s
}
