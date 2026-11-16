package main

// Rendering a report: a snapshot of a dashboard (takeSnapshot) laid out as its grid has it, a card per widget with its
// elements, on PDF pages (A4 or Letter, upright or landscape, widgets never split between pages) or one PNG.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // dashboard backgrounds
	_ "image/jpeg"
	_ "image/png"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// renderOpts say how a report looks.
type renderOpts struct {
	Format    string // "pdf" or "png"
	Paper     string // "a4" or "letter"
	Landscape bool
	Width     int    // a PNG's width in pixels
	Theme     string // "" for the dashboard's, or a preset (Daylight for paper)
	Loc       *time.Location
}

// reportData is a snapshot and what a report needs on top: answers of panels a snapshot doesn't record (traces,
// profiles, the service graph) by widget id, and the dashboard list as its maker sees it.
type reportData struct {
	sn         *snapshot
	bg         []byte
	answers    map[string]*panelAnswer
	builtin    map[string]json.RawMessage // what built-in on-call widgets show (reportBuiltins)
	dashboards []dashItem
}

type dashItem struct {
	Slug string   `json:"slug"`
	Name string   `json:"name"`
	Tags []string `json:"tags"`
	Star bool     `json:"favorite"`
}

// boardView is the snapshot's dashboard, as the page gets it.
type boardView struct {
	Name      string               `json:"name"`
	Theme     map[string]string    `json:"theme"`
	Widgets   []Widget             `json:"widgets"`
	Modules   map[string]*Manifest `json:"modules"`
	Variables []*Variable          `json:"variables"`
}

// card is a widget on its page, in CSS pixels, with what it shows.
type card struct {
	b     rect
	title string
	elems []*elem
}

func render(rd *reportData, ro renderOpts) ([]byte, error) {
	sn := rd.sn
	var bv boardView
	if err := json.Unmarshal(sn.Dashboard, &bv); err != nil {
		return nil, err
	}
	if ro.Loc == nil {
		ro.Loc = time.UTC
	}
	reportLoc = ro.Loc
	th := themeOf(bv.Theme, ro.Theme)
	cards, rows := layoutCards(rd, &bv, th, ro)
	var bg image.Image
	if len(rd.bg) > 0 && ro.Theme == "" {
		if img, _, err := image.Decode(bytes.NewReader(rd.bg)); err == nil {
			bg = shrink(img, 1600)
		}
	}
	title := cmp.Or(sn.Name, bv.Name)
	switch ro.Format {
	case "png":
		const virtual = 1200.0 // the dashboard is laid out this wide, then scaled to the width asked
		width := cmp.Or(ro.Width, 1200)
		k := float64(width) / virtual
		head := 72.0
		height := head + float64(rows)*(th.row+th.gap) + th.gap
		if int(height*k) > 20000 {
			return nil, errors.New("the dashboard is too tall for one PNG: ask for a PDF, or a smaller width")
		}
		c := newPNGCanvas(width, int(math.Ceil((height+24)*k)), k, th.base) // room for a note on missing characters, cut off without one
		d := &dc{c: c, th: th, loc: ro.Loc, from: sn.From, to: sn.To, notes: sn.Notes}
		if bg != nil {
			drawCover(c, rect{0, 0, virtual, height}, bg)
		}
		d.header(rect{th.gap, th.gap, virtual - 2*th.gap, head - th.gap}, title, sn)
		for _, cd := range cards {
			cd.b = layoutBox(cd, th, virtual, head)
			d.card(cd, bg != nil)
		}
		if note := missingNote(c.miss); note != "" {
			d.say(rect{th.gap, height, virtual - 2*th.gap, 18}, note, d.f(11), th.muted, 0)
			height += 24
		}
		c.img = c.img.SubImage(image.Rect(0, 0, width, int(math.Ceil(height*k)))).(*image.RGBA)
		return c.encode()
	case "pdf":
		size, ok := pageSizes[cmp.Or(ro.Paper, "a4")]
		if !ok {
			return nil, fmt.Errorf("paper is a4 or letter, not %q", ro.Paper)
		}
		if ro.Landscape {
			size[0], size[1] = size[1], size[0]
		}
		const margin = 24.0
		virtual := map[bool]float64{false: 960, true: 1280}[ro.Landscape]
		k := (size[0] - 2*margin) / virtual
		pageH := (size[1] - 2*margin) / k
		head, foot := 72.0, 22.0
		c := newPDFCanvas(size[0], size[1], k, margin, title)
		pages := paginate(cards, th, pageH-head-foot, pageH-foot)
		for i, pg := range pages {
			c.startPage()
			d := &dc{c: c, th: th, loc: ro.Loc, from: sn.From, to: sn.To, notes: sn.Notes}
			full := rect{-margin / k, -margin / k, size[0] / k, size[1] / k}
			c.fill(box(full, 0), th.base)
			if bg != nil {
				c.image(full, bg)
			}
			top := 0.0
			if i == 0 {
				d.header(rect{0, 0, virtual, head - th.gap}, title, sn)
				top = head
			}
			for _, cd := range pg.cards {
				cd.b = layoutBox(cd, th, virtual, top-float64(pg.row)*(th.row+th.gap)+th.gap)
				cd.b.x -= th.gap // the page's margin is the grid's padding
				cd.b.w = min(cd.b.w, virtual-cd.b.x)
				cd.b.h = min(cd.b.h, pageH-foot-cd.b.y) // a card taller than a page is cut there
				d.card(cd, bg != nil)
			}
			d.say(rect{0, pageH - 14, virtual / 2, 14}, title, d.f(10), th.muted, 0)
			d.say(rect{virtual / 2, pageH - 14, virtual / 2, 14}, fmt.Sprintf("Page %d of %d", i+1, len(pages)), d.f(10), th.muted, 2)
			if note := missingNote(c.miss); note != "" && i == len(pages)-1 { // known once every page is drawn
				d.say(rect{0, pageH - 30, virtual, 14}, note, d.f(10), th.muted, 0)
			}
		}
		if len(pages) == 0 {
			c.startPage()
			d := &dc{c: c, th: th, loc: ro.Loc, from: sn.From, to: sn.To}
			c.fill(box(rect{-margin / k, -margin / k, size[0] / k, size[1] / k}, 0), th.base)
			d.header(rect{0, 0, virtual, head - th.gap}, title, sn)
			d.empty(rect{0, head, virtual, 100}, "This dashboard has no widgets")
		}
		return c.finish(), nil
	}
	return nil, fmt.Errorf("the format is pdf or png, not %q", ro.Format)
}

// layoutBox is a card's box on a canvas virtual pixels wide, the grid starting at top. The card's grid spot is in
// its rect for now: x, y, w, h in grid units.
func layoutBox(cd *card, th *theme, virtual, top float64) rect {
	colW := (virtual - th.gap*(th.cols+1)) / th.cols
	g := cd.b
	return rect{th.gap + g.x*(colW+th.gap), top + g.y*(th.row+th.gap), g.w*colW + (g.w-1)*th.gap, g.h*th.row + (g.h-1)*th.gap}
}

type page struct {
	row   int // the grid row it starts at
	cards []*card
}

// paginate puts cards on pages, each whole on one page (as CSS's break-inside: avoid): a page starts at the top of
// the highest card left and takes the cards that fit under it; a card taller than a page gets one, cut at its bottom.
func paginate(cards []*card, th *theme, first, rest float64) []page {
	var pages []page
	left := slices.Clone(cards)
	for avail := first; len(left) > 0; avail = rest {
		start := int(left[0].b.y)
		for _, c := range left {
			start = min(start, int(c.b.y))
		}
		fit := max(1, int((avail+th.gap)/(th.row+th.gap)))
		pg := page{row: start}
		left = slices.DeleteFunc(left, func(c *card) bool {
			y, h := int(c.b.y), int(c.b.h)
			if y == start || y > start && y+h <= start+fit {
				pg.cards = append(pg.cards, c)
				return true
			}
			return false
		})
		pages = append(pages, pg)
	}
	return pages
}

func (d *dc) header(b rect, title string, sn *snapshot) {
	d.say(rect{b.x, b.y, b.w * 0.7, 28}, title, d.bold(22), d.th.text, 0)
	from, to := time.UnixMilli(sn.From).In(d.loc), time.UnixMilli(sn.To).In(d.loc)
	span := from.Format("Jan 2, 2006 15:04") + " – " + to.Format("Jan 2, 2006 15:04") + " (" + d.loc.String() + ")"
	if from.Format("20060102") == to.Format("20060102") {
		span = from.Format("Jan 2, 2006 15:04") + " – " + to.Format("15:04") + " (" + d.loc.String() + ")"
	}
	keys := slices.Sorted(maps.Keys(sn.Vars))
	var vars []string
	for _, k := range keys {
		vars = append(vars, k+": "+strings.Join(sn.Vars[k], ", "))
	}
	if len(vars) > 0 {
		span += " · " + strings.Join(vars, " · ")
	}
	d.say(rect{b.x, b.y + 32, b.w, 18}, span, d.f(13), d.th.muted, 0)
	made := "Made " + time.Unix(cmp.Or(sn.Created, time.Now().Unix()), 0).In(d.loc).Format("Jan 2, 2006 15:04")
	d.say(rect{b.x + b.w*0.6, b.y + 6, b.w * 0.4, 16}, made, d.f(11), d.th.muted, 2)
}

// card draws a widget's card: its background, its title and its elements, cut at its edges.
func (d *dc) card(cd *card, seeThrough bool) {
	col := d.th.card
	if seeThrough {
		col.A = 225
	}
	d.c.fill(box(cd.b, d.th.radius), col)
	d.c.stroke(box(cd.b, d.th.radius), d.th.line, 1)
	in := rect{cd.b.x + 16, cd.b.y + 14, cd.b.w - 32, cd.b.h - 28}
	if cd.title != "" {
		d.say(rect{in.x, in.y, in.w, 18}, strings.ToUpper(cd.title), d.bold(11), d.th.muted, 0)
		in.y, in.h = in.y+28, in.h-28
	}
	d.c.clip(rect{cd.b.x + 2, in.y - 2, cd.b.w - 4, in.h + 4})
	d.stack(in, cd.elems, 10)
	d.c.unclip()
}

// layoutCards makes a card for each widget, with its grid spot in its rect, and says how many grid rows there are.
func layoutCards(rd *reportData, bv *boardView, th *theme, ro renderOpts) ([]*card, int) {
	sn := rd.sn
	vars := map[string]string{}
	for _, v := range bv.Variables {
		if v != nil {
			vars[v.Name] = v.Default
		}
	}
	for k, v := range sn.Vars {
		if len(v) > 0 {
			vars[k] = v[0]
		}
	}
	msgs := map[string][]any{}
	for _, f := range sn.Frames {
		var fr struct {
			F string          `json:"f"`
			D json.RawMessage `json:"d"`
		}
		if json.Unmarshal(f, &fr) != nil || fr.D == nil {
			continue
		}
		var v any
		if json.Unmarshal(fr.D, &v) == nil {
			msgs[fr.F] = append(msgs[fr.F], v)
		}
	}
	rows := 0
	var cards []*card
	ws := slices.Clone(bv.Widgets)
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].Y < ws[j].Y || ws[i].Y == ws[j].Y && ws[i].X < ws[j].X })
	for _, w := range ws {
		x := min(max(w.X, 0), int(th.cols)-1)
		cd := &card{b: rect{float64(x), float64(max(w.Y, 0)), float64(min(max(1, w.W), int(th.cols)-x)), float64(max(1, w.H))},
			title: fillVars(w.Title, wrapVars(vars))}
		rows = max(rows, max(w.Y, 0)+max(1, w.H))
		var o map[string]any
		json.Unmarshal(w.Options, &o)
		if o == nil {
			o = map[string]any{}
		}
		switch {
		case w.Feed == "query" && (w.Kind == "slo" || w.Kind == "incidents" || w.Kind == "oncall" || w.Kind == "assistant"):
			cd.elems = builtinElems(w.Kind, rd.builtinFor(w, o), o)
		case w.Feed == "query" && w.Kind == "dashboards":
			e := &elem{kind: "list", o: map[string]any{"empty": "No dashboards"}}
			tag := optS(o, "tag")
			for _, it := range rd.dashboards {
				if tag != "" && !slices.Contains(it.Tags, tag) || optB(o, "starred") && !it.Star {
					continue
				}
				e.rows = append(e.rows, map[string]any{"label": it.Name, "sub": strings.Join(it.Tags, " · ")})
			}
			cd.elems = []*elem{e}
		case w.Feed == "query":
			cd.elems = []*elem{panelElem(o, rd.answerFor(w, o, vars), sn.Vars, sn.To)}
		default:
			cd.elems = moduleCard(sn, bv, w, vars, msgs)
		}
		cards = append(cards, cd)
	}
	return cards, rows
}

func wrapVars(v map[string]string) map[string][]string {
	out := map[string][]string{}
	for k, x := range v {
		out[k] = []string{x}
	}
	return out
}

// builtinFor is what a built-in SLO, incidents or on-call widget shows: the SLO's and incidents' answers as the
// snapshot recorded them (incidents.go's recordOps, by the path asked), the on-call widget's as the report asked.
func (rd *reportData) builtinFor(w Widget, o map[string]any) json.RawMessage {
	key := ""
	switch w.Kind {
	case "slo":
		key = "/api/slos/" + optS(o, "slo")
	case "incidents":
		key = "/api/incidents?limit=50" + map[bool]string{false: "&status=open", true: ""}[optB(o, "all")]
	default:
		return rd.builtin[w.ID]
	}
	if a, ok := rd.sn.APIs[key]; ok && a.Error == "" {
		return a.Data
	}
	return nil
}

// answerFor finds a query panel's answer: recorded by the report for traces and profiles, else the snapshot's, by
// the key recordPanel gives it (the query with the variables in, and its step and limit), else one with the nearest
// step, as snapshot.js picks it.
func (rd *reportData) answerFor(w Widget, o map[string]any, vars map[string]string) *panelAnswer {
	if a := rd.answers[w.ID]; a != nil {
		return a
	}
	q := strings.TrimSpace(fillVars(optS(o, "query"), rd.sn.Vars))
	if q == "" {
		return nil
	}
	prefix := "q:" + q
	if src := optS(o, "source"); src != "" {
		prefix = "s:" + src + " " + q
	}
	var best *answer
	for k, a := range rd.sn.Queries {
		if strings.HasPrefix(k, prefix+"\n") {
			best = &a
			break
		}
	}
	if best == nil {
		return nil
	}
	pa := &panelAnswer{Error: best.Error}
	if best.Error == "" && json.Unmarshal(best.Data, pa) != nil {
		pa.Error = "the answer isn't what a query panel reads"
	}
	return pa
}

// moduleCard is a module widget's elements, from its report layout and its feed's data in the snapshot.
func moduleCard(sn *snapshot, bv *boardView, w Widget, vars map[string]string, msgs map[string][]any) []*elem {
	m := bv.Modules[w.Module]
	if w.Module == "" || m == nil {
		return []*elem{{kind: "empty", o: map[string]any{"text": "Not available"}}}
	}
	feed := resolveFeed(w.Feed, func(n string) (string, bool) { v, ok := vars[n]; return v, ok })
	md := &modData{from: sn.From, to: sn.To, logs: m.Logs != nil, hist: map[string][][2]float64{}}
	if strings.HasPrefix(feed, "*/") { // every machine's feed of the module
		for f, list := range msgs {
			if strings.HasSuffix(f, feed[1:]) {
				md.msgs = append(md.msgs, list...)
			}
		}
	} else {
		md.msgs = msgs[feed]
	}
	for _, msg := range md.msgs {
		t := int64(0)
		if obj, ok := msg.(map[string]any); ok {
			for _, k := range []string{"ts", "time", "t"} {
				if tt, ok := timeOf(obj[k]); ok && obj[k] != nil {
					t = tt.UnixMilli()
					break
				}
			}
		}
		md.times = append(md.times, t)
	}
	if md.logs { // log lines in time order, whichever machines they're from
		idx := make([]int, len(md.msgs))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return md.times[idx[a]] < md.times[idx[b]] })
		ms, ts := make([]any, len(idx)), make([]int64, len(idx))
		for i, j := range idx {
			ms[i], ts[i] = md.msgs[j], md.times[j]
		}
		md.msgs, md.times = ms, ts
	}
	if raw := sn.History[feed]; raw != nil {
		var h struct {
			Points []struct {
				T float64              `json:"t"`
				V map[string][]float64 `json:"v"`
			} `json:"points"`
		}
		if json.Unmarshal(raw, &h) == nil {
			for _, p := range h.Points {
				for f, v := range p.V {
					if len(v) > 0 {
						md.hist[f] = append(md.hist[f], [2]float64{p.T * 1000, v[0]})
					}
				}
			}
		}
	}
	layout := m.Report
	for _, k := range m.Widgets {
		if k.Name == w.Kind && len(k.Report) > 0 || w.Kind == "" && len(m.Widgets) > 0 && k.Name == m.Widgets[0].Name && len(k.Report) > 0 {
			layout = k.Report
			break
		}
	}
	if len(layout) == 0 {
		return fallbackElems(md)
	}
	if len(md.msgs) == 0 && len(md.hist) == 0 {
		return []*elem{{kind: "empty", o: map[string]any{"text": "No data in this time range"}}}
	}
	return moduleElems(layout, md)
}

// shrink scales an image down to at most w pixels wide.
func shrink(img image.Image, w int) image.Image {
	b := img.Bounds()
	if b.Dx() <= w {
		return img
	}
	h := max(1, b.Dy()*w/b.Dx())
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
	return dst
}

// drawCover draws img over the whole of b, cut to b's shape, as CSS's background-size: cover.
func drawCover(c *pngCanvas, b rect, img image.Image) {
	ib := img.Bounds()
	s := max(b.w*c.k/float64(ib.Dx()), b.h*c.k/float64(ib.Dy()))
	w, h := int(float64(ib.Dx())*s), int(float64(ib.Dy())*s)
	dst := image.Rect(int(b.x*c.k)+(int(b.w*c.k)-w)/2, int(b.y*c.k)+(int(b.h*c.k)-h)/2, 0, 0)
	dst.Max = dst.Min.Add(image.Pt(w, h))
	xdraw.ApproxBiLinear.Scale(c.img, dst, img, ib, xdraw.Over, nil)
}

// rangeText is a report's range for messages: "Nov 15 00:00 – Nov 16 00:00".
func rangeText(from, to int64, loc *time.Location) string {
	return time.UnixMilli(from).In(loc).Format("Jan 2 15:04") + " – " + time.UnixMilli(to).In(loc).Format("Jan 2 15:04")
}

// fileName is a report file's name: the dashboard's and the day, like power-2026-11-16.pdf.
func fileName(slug string, t time.Time, format string) string {
	return slug + "-" + t.Format("2006-01-02") + "." + format
}
