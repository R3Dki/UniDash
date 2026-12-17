package unidash

// The network layout element (docs/modules.md, Layouts): nodes and links read from rows by templates, placed by a
// view's positions or laid out automatically, with stat lines from metrics. graph reads it as web/layout-data.js's
// graph does (testdata/layouts holds the cases both agree on); netDraw draws it still, as ui.network does at its
// first zoom: the tree or flow layout, a node's leaves as one node in a big graph, details where there's room.

import (
	"cmp"
	"fmt"
	"image/color"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type netNode struct {
	id, label, sub, kind, icon, tone string
	x, y                             float64
	placed                           bool // x and y from the view
	stats                            []netStat
	group                            []netNode // a group's members: a node's leaves shown as one
	parent                           string    // a group's node
}

type netStat struct{ label, text, tone string }

type netLink struct {
	id, from, to, label, kind, tone string
	value                           float64
	hasValue, guess                 bool      // guess: its kind is only likely
	tips                            []netStat // fields only the hover readout shows
}

type netHidden struct{ id, label, why string }

type netGraph struct {
	view   string
	views  []string
	nodes  []netNode
	links  []netLink
	hidden []netHidden
}

// kindIcons, netNode and netLink defaults and the main view are layout-data.js's KIND_ICONS, NODE, LINK and MAIN_VIEW.
var (
	kindIcons = map[string]string{"router": "router", "switch": "switch", "ap": "access-point", "firewall": "firewall", "server": "server",
		"pc": "desktop", "laptop": "laptop", "printer": "printer", "phone": "smartphone", "iot": "cpu", "nas": "nas", "camera": "camera",
		"isp": "globe", "unknown": "help"}
	nodeTpl  = map[string]any{"id": "{id}", "label": "{name}", "sub": "{ip}", "icon": "{icon}", "kind": "{kind}", "tone": "{tone}", "hidden": "hidden"}
	linkTpl  = map[string]any{"id": "{id}", "from": "{from}", "to": "{to}", "label": "", "kind": "{kind}", "tone": "{tone}", "hidden": "hidden", "guess": "guess"}
	oneTpl   = regexp.MustCompile(`^\{([\w.@-]+)\}$`)
	mainView = "Main"
)

// itemVal is a node's or link's value from its row by a template: one {path} is the value itself, as text ("" when
// missing), so ids keep their digits; anything else is filled in as texts are ("" for a lone —).
func itemVal(tpl any, row any) string {
	s, _ := tpl.(string)
	if s == "" {
		return ""
	}
	if m := oneTpl.FindStringSubmatch(s); m != nil {
		v, ok := lookup(row, strings.Split(m[1], "."))
		if !ok || v == nil {
			return ""
		}
		return fmtRaw(v)
	}
	if f := fillTpl(s, row); f != "—" {
		return f
	}
	return ""
}

// isTrue is how a hidden column reads: true, 1 or "true".
func isTrue(v any) bool { return v == true || v == float64(1) || v == "true" }

// realNum is a value as a number, but not a bool.
func realNum(v any) (float64, bool) {
	if _, isB := v.(bool); isB {
		return 0, false
	}
	return toNum(v)
}

// withStats is an item's row with its metrics' row over it, for templates that read either.
func withStats(r, st map[string]any) map[string]any {
	if st == nil {
		return r
	}
	m := maps.Clone(r)
	maps.Copy(m, st)
	return m
}

func worstTone(tones []string) string {
	switch {
	case slices.Contains(tones, "bad"):
		return "bad"
	case slices.Contains(tones, "warn"):
		return "warn"
	}
	return ""
}

// graph is a network element's nodes and links: rows read by its node and link templates, with the positions of its
// view, the stat lines of its fields from the metrics' rows by id, and the hidden nodes and the views there are.
func (md *modData) graph(spec map[string]any) *netGraph {
	rows := func(p any) (out []map[string]any) {
		for _, r := range md.array(p) {
			if m, ok := r.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	tpls := func(def map[string]any, own any) map[string]any {
		t := maps.Clone(def)
		if m, ok := own.(map[string]any); ok {
			maps.Copy(t, m)
		}
		return t
	}
	T, L := tpls(nodeTpl, spec["node"]), tpls(linkTpl, spec["link"])
	g := &netGraph{view: optS(spec, "view")}
	if g.view == "" || g.view == "—" {
		g.view = mainView
	}
	at, hide := map[string][2]float64{}, map[string]bool{}
	text := func(v any) string {
		if v == nil {
			return ""
		}
		return fmtRaw(v)
	}
	for _, r := range rows(spec["positions"]) {
		v, id := text(r["view"]), text(r["element"])
		if v != "" && !slices.Contains(g.views, v) {
			g.views = append(g.views, v)
		}
		if v != g.view || id == "" {
			continue
		}
		x, okx := realNum(r["x"])
		y, oky := realNum(r["y"])
		if isTrue(r["hidden"]) {
			hide[id] = true
		} else if okx && oky {
			at[id] = [2]float64{min(1, max(0, x)), min(1, max(0, y))}
		}
	}
	byID := func(p any) map[string]map[string]any {
		m := map[string]map[string]any{}
		for _, r := range rows(p) {
			if r["id"] != nil {
				if _, ok := m[fmtRaw(r["id"])]; !ok {
					m[fmtRaw(r["id"])] = r
				}
			}
		}
		return m
	}
	fields := func(p any) (out []map[string]any) {
		list, _ := p.([]any)
		for _, f := range list {
			if m, ok := f.(map[string]any); ok && optS(m, "key") != "" && md.shows(m["when"]) {
				out = append(out, m)
			}
		}
		return out
	}
	from := func(key string, rs ...map[string]any) map[string]any { // the metrics' row, else the item's own
		for _, r := range rs {
			if v, _ := lookup(r, strings.Split(key, ".")); r != nil && v != nil {
				return r
			}
		}
		return nil
	}
	line := func(f map[string]any, rs ...map[string]any) (netStat, bool) {
		key := optS(f, "key")
		r := from(key, rs...)
		if r == nil {
			return netStat{}, false
		}
		v, _ := lookup(r, strings.Split(key, "."))
		s := netStat{label: cmp.Or(optS(f, "label"), key), text: withUnit(formatAs(v, optS(f, "format")), optS(f, "unit"))}
		if n, ok := realNum(v); ok {
			s.tone = level(n, f)
		}
		return s, true
	}
	toned := func(tpl map[string]any, r map[string]any) string {
		t := itemVal(tpl["tone"], r)
		if m, ok := mapped(tpl["tones"], t); ok {
			return m
		}
		return t
	}
	flag := func(tpl map[string]any, key string, r map[string]any) bool { // a path to true, 1 or "true"
		p, _ := tpl[key].(string)
		v, _ := lookup(r, strings.Split(p, "."))
		return p != "" && isTrue(v)
	}
	gone := func(tpl map[string]any, r map[string]any) bool { return flag(tpl, "hidden", r) }
	nstats, nfields, seen, shown := byID(spec["nodeStats"]), fields(spec["nodeFields"]), map[string]bool{}, map[string]bool{}
	for _, r := range rows(spec["nodes"]) {
		id := itemVal(T["id"], r)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		n := netNode{id: id, label: cmp.Or(itemVal(T["label"], r), id), sub: itemVal(T["sub"], r), kind: itemVal(T["kind"], r), icon: itemVal(T["icon"], r), stats: []netStat{}}
		if n.icon == "" && n.kind != "" {
			n.icon = cmp.Or(kindIcons[n.kind], kindIcons["unknown"])
		}
		if del := gone(T, r); del || hide[id] {
			g.hidden = append(g.hidden, netHidden{id, n.label, map[bool]string{true: "deleted", false: "view"}[del]})
			continue
		}
		if p, ok := at[id]; ok {
			n.x, n.y, n.placed = p[0], p[1], true
		}
		var tones []string
		for _, f := range nfields {
			if s, ok := line(f, nstats[id], r); ok {
				n.stats, tones = append(n.stats, s), append(tones, s.tone)
			}
		}
		n.tone = cmp.Or(toned(T, withStats(r, nstats[id])), worstTone(tones)) // its metrics' values win, like a state
		g.nodes, shown[id] = append(g.nodes, n), true
	}
	lstats, lfields, flow := byID(spec["linkStats"]), fields(spec["linkFields"]), optS(spec, "flow")
	for _, r := range rows(spec["links"]) {
		a, b := itemVal(L["from"], r), itemVal(L["to"], r)
		if a == b || !shown[a] || !shown[b] || gone(L, r) {
			continue
		}
		l := netLink{id: cmp.Or(itemVal(L["id"], r), a+"|"+b), from: a, to: b, kind: itemVal(L["kind"], r), guess: flag(L, "guess", r)}
		st := lstats[l.id]
		parts, tones := []string{itemVal(L["label"], r)}, []string{}
		for _, f := range lfields { // a link's stat lines are its label, each with its field's label, if it has one
			if s, ok := line(f, st, r); ok && f["tip"] == true {
				l.tips, tones = append(l.tips, s), append(tones, s.tone)
			} else if ok {
				parts, tones = append(parts, map[bool]string{true: s.label + " " + s.text, false: s.text}[optS(f, "label") != ""]), append(tones, s.tone)
			}
		}
		l.label = strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
		l.tone = cmp.Or(toned(L, withStats(r, st)), worstTone(tones))
		if fr := from(flow, st, r); flow != "" && fr != nil {
			v, _ := lookup(fr, strings.Split(flow, "."))
			l.value, l.hasValue = realNum(v)
		}
		g.links = append(g.links, l)
	}
	if !slices.Contains(g.views, g.view) {
		g.views = append(g.views, g.view)
	}
	return g
}

// netTree is the element as the conformance cases write it, the same shape layout-data.js's graph makes.
func (g *netGraph) tree(m map[string]any) {
	nodes, links, hidden := []any{}, []any{}, []any{}
	statTree := func(list []netStat) []any {
		out := []any{}
		for _, s := range list {
			x := map[string]any{"label": s.label, "text": s.text}
			if s.tone != "" {
				x["tone"] = s.tone
			}
			out = append(out, x)
		}
		return out
	}
	for _, n := range g.nodes {
		x := map[string]any{"id": n.id, "label": n.label, "stats": statTree(n.stats)}
		for k, v := range map[string]string{"sub": n.sub, "kind": n.kind, "icon": n.icon, "tone": n.tone} {
			if v != "" {
				x[k] = v
			}
		}
		if n.placed {
			x["x"], x["y"] = n.x, n.y
		}
		nodes = append(nodes, x)
	}
	for _, l := range g.links {
		x := map[string]any{"id": l.id, "from": l.from, "to": l.to}
		for k, v := range map[string]string{"label": l.label, "kind": l.kind, "tone": l.tone} {
			if v != "" {
				x[k] = v
			}
		}
		if l.hasValue {
			x["value"] = l.value
		}
		if l.guess {
			x["guess"] = true
		}
		if len(l.tips) > 0 {
			x["tips"] = statTree(l.tips)
		}
		links = append(links, x)
	}
	for _, h := range g.hidden {
		hidden = append(hidden, map[string]any{"id": h.id, "label": h.label, "why": h.why})
	}
	m["view"], m["views"], m["nodes"], m["links"], m["hidden"] = g.view, append([]string{}, g.views...), nodes, links, hidden
}

// ---- automatic layout, as ui-graphs.js lays a network out

// netRoots are the kinds a network's tree hangs from, the first there is.
var netRoots = []string{"isp", "firewall", "router"}

// netTreeLayout lays a network out top down as a tidy tree, whichever way its links point (ui-graphs.js tree).
func netTreeLayout(nodes []netNode, links []netLink) map[string][2]float64 {
	nb := map[string][]string{}
	for _, l := range links {
		nb[l.from], nb[l.to] = append(nb[l.from], l.to), append(nb[l.to], l.from)
	}
	rank := func(n netNode) int {
		if i := slices.Index(netRoots, n.kind); i >= 0 {
			return i + 1
		}
		return len(netRoots) + 1
	}
	order := make([]int, len(nodes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(rank(nodes[a])-rank(nodes[b]), len(nb[nodes[b].id])-len(nb[nodes[a].id]), a-b)
	})
	depth, kids := map[string]int{}, map[string][]string{}
	var roots, alone []string
	deepest := 0
	for _, i := range order {
		id := nodes[i].id
		if _, ok := depth[id]; ok {
			continue
		}
		if len(nb[id]) == 0 {
			alone = append(alone, id)
			continue
		}
		roots, depth[id] = append(roots, id), 0
		for q := []string{id}; len(q) > 0; q = q[1:] {
			u := q[0]
			kids[u] = []string{}
			for _, v := range nb[u] {
				if _, ok := depth[v]; ok {
					continue
				}
				depth[v] = depth[u] + 1
				deepest = max(deepest, depth[v])
				kids[u] = append(kids[u], v)
				q = append(q, v)
			}
		}
	}
	x, slot := map[string]float64{}, 0.0
	for _, r := range roots {
		type frame struct {
			id string
			i  int
		}
		for stack := []frame{{r, 0}}; len(stack) > 0; {
			top := &stack[len(stack)-1]
			c := kids[top.id]
			if top.i < len(c) {
				top.i++
				stack = append(stack, frame{c[top.i-1], 0})
				continue
			}
			u := top.id
			stack = stack[:len(stack)-1]
			if len(c) > 0 {
				x[u] = (x[c[0]] + x[c[len(c)-1]]) / 2
			} else {
				x[u], slot = slot, slot+1
			}
		}
	}
	rows := float64(deepest)
	if len(alone) > 0 && len(roots) > 0 {
		rows++
	}
	out := map[string][2]float64{}
	for id, d := range depth {
		y := 0.5
		if rows > 0 {
			y = float64(d) / rows
		}
		out[id] = [2]float64{(x[id] + 0.5) / slot, y}
	}
	for i, id := range alone {
		y := 0.5
		if len(roots) > 0 {
			y = 1
		}
		out[id] = [2]float64{(float64(i) + 0.5) / float64(len(alone)), y}
	}
	return out
}

// netFlowLayout lays nodes out left to right in layers along the links, ordered to cross less (ui-graphs.js place):
// a small graph whose links loop is spread by forces, a big one leaves the loops out of the layers.
func netFlowLayout(ids []string, links []netLink) map[string][2]float64 {
	out := map[string][]int{}
	for i, l := range links {
		out[l.from] = append(out[l.from], i)
	}
	state, back, done := map[string]int{}, map[int]bool{}, []string{}
	var visit func(id string)
	visit = func(id string) {
		state[id] = 1
		for _, i := range out[id] {
			l := links[i]
			if state[l.to] == 1 {
				back[i] = true
			} else if state[l.to] == 0 {
				visit(l.to)
			}
		}
		state[id] = 2
		done = append(done, id)
	}
	for _, id := range ids {
		if state[id] == 0 {
			visit(id)
		}
	}
	if len(back) > 0 && len(ids) <= 150 {
		return netSpring(ids, links)
	}
	depth := map[string]int{}
	for i := len(done) - 1; i >= 0; i-- {
		id := done[i]
		for _, j := range out[id] {
			if !back[j] {
				depth[links[j].to] = max(depth[links[j].to], depth[id]+1)
			}
		}
	}
	var cols [][]string
	for _, id := range ids {
		for len(cols) <= depth[id] {
			cols = append(cols, nil)
		}
		cols[depth[id]] = append(cols[depth[id]], id)
	}
	// untangle: each column by the average place of what it links to, weighted by value, swept right, left and right
	col, pos := map[string]int{}, map[string]float64{}
	index := func(c []string) {
		for i, id := range c {
			pos[id] = (float64(i) + 0.5) / float64(len(c))
		}
	}
	for k, c := range cols {
		for _, id := range c {
			col[id] = k
		}
		index(c)
	}
	sortCol := func(k int, backward bool) {
		acc := map[string][2]float64{}
		for _, l := range links {
			me, them := l.to, l.from
			if backward {
				me, them = l.from, l.to
			}
			if col[me] != k || col[them] == k {
				continue
			}
			w := 1.0
			if l.hasValue && l.value != 0 {
				w = l.value
			}
			a := acc[me]
			acc[me] = [2]float64{a[0] + pos[them]*w, a[1] + w}
		}
		at := func(id string) float64 {
			if a, ok := acc[id]; ok {
				return a[0] / a[1]
			}
			return pos[id]
		}
		slices.SortStableFunc(cols[k], func(a, b string) int { return cmp.Compare(at(a), at(b)) })
		index(cols[k])
	}
	for pass := range 3 {
		for k := 1; k < len(cols); k++ {
			if pass%2 == 1 {
				sortCol(len(cols)-1-k, true)
			} else {
				sortCol(k, false)
			}
		}
	}
	res := map[string][2]float64{}
	for x, c := range cols {
		for i, id := range c {
			u := 0.5
			if len(cols) > 1 {
				u = float64(x) / float64(len(cols)-1)
			}
			res[id] = [2]float64{u, (float64(i) + 0.5) / float64(len(c))}
		}
	}
	return res
}

// netSpring spreads a small graph with loops by forces (ui-graphs.js spring), the same from the same graph.
func netSpring(ids []string, links []netLink) map[string][2]float64 {
	n := len(ids)
	at := map[string]int{}
	for i, id := range ids {
		at[id] = i
	}
	K := math.Sqrt(1 / float64(max(1, n)))
	P := make([][2]float64, n)
	for i := range P {
		a := 2 * math.Pi * float64(i) / float64(n)
		P[i] = [2]float64{0.5 + 0.4*math.Cos(a), 0.5 + 0.4*math.Sin(a)}
	}
	T := 0.1
	for it := 0; it < 300; it, T = it+1, T*0.985 {
		D := make([][2]float64, n)
		push := func(a, b int, f func(d float64) float64) {
			dx, dy := P[a][0]-P[b][0], P[a][1]-P[b][1]
			d := math.Hypot(dx, dy)
			if d == 0 {
				d = 1e-3
			}
			s := f(d) / d
			D[a][0], D[a][1], D[b][0], D[b][1] = D[a][0]+dx*s, D[a][1]+dy*s, D[b][0]-dx*s, D[b][1]-dy*s
		}
		for a := range n {
			for b := a + 1; b < n; b++ {
				push(a, b, func(d float64) float64 { return K * K / d })
			}
		}
		for _, l := range links {
			push(at[l.from], at[l.to], func(d float64) float64 { return -d * d / K })
		}
		for i := range P {
			d := math.Hypot(D[i][0], D[i][1])
			if d == 0 {
				d = 1
			}
			m := min(d, T)
			P[i][0] += D[i][0] / d * m
			P[i][1] += D[i][1] / d * m
		}
	}
	x0, x1, y0, y1 := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
	for _, p := range P {
		x0, x1, y0, y1 = min(x0, p[0]), max(x1, p[0]), min(y0, p[1]), max(y1, p[1])
	}
	out := map[string][2]float64{}
	for i, id := range ids {
		u, v := 0.5, 0.5
		if x1 > x0 {
			u = (P[i][0] - x0) / (x1 - x0)
		}
		if y1 > y0 {
			v = (P[i][1] - y0) / (y1 - y0)
		}
		out[id] = [2]float64{u, v}
	}
	return out
}

// netGroups shows a node's leaves (nodes linked to it alone) as one node when it has min of them or more (ui-graphs.js
// regroup), with one link to it.
func netGroups(nodes []netNode, links []netLink, least int) ([]netNode, []netLink) {
	if least <= 0 {
		return nodes, links
	}
	nb := map[string]map[string]bool{}
	for _, n := range nodes {
		nb[n.id] = map[string]bool{}
	}
	for _, l := range links {
		nb[l.from][l.to], nb[l.to][l.from] = true, true
	}
	under, parents := map[string][]netNode{}, []string{}
	for _, n := range nodes {
		if len(nb[n.id]) != 1 {
			continue
		}
		for p := range nb[n.id] {
			if len(nb[p]) > 1 {
				if under[p] == nil {
					parents = append(parents, p)
				}
				under[p] = append(under[p], n)
			}
		}
	}
	in := map[string]string{}
	var groups []netNode
	for _, p := range parents {
		kids := under[p]
		if len(kids) < least {
			continue
		}
		var tones []string
		for _, k := range kids {
			in[k.id] = p
			tones = append(tones, k.tone)
		}
		groups = append(groups, netNode{id: "\x01" + p, label: fmt.Sprintf("%d hosts", len(kids)), tone: worstTone(tones), group: kids, parent: p})
	}
	var ns []netNode
	for _, n := range nodes {
		if in[n.id] == "" {
			ns = append(ns, n)
		}
	}
	var ls []netLink
	sums := map[string]*netLink{}
	for _, l := range links {
		p := cmp.Or(in[l.from], in[l.to])
		if p == "" {
			ls = append(ls, l)
			continue
		}
		if sums[p] == nil {
			sums[p] = &netLink{from: p, to: "\x01" + p}
		}
		if l.hasValue {
			sums[p].value, sums[p].hasValue = sums[p].value+l.value, true
		}
	}
	for _, g := range groups {
		ls = append(ls, *sums[g.parent])
	}
	return append(ns, groups...), ls
}

// ---- drawing

func netTextW(s string) float64 { return float64(utf8.RuneCountInString(s))*6.4 + 2 } // ui.js's textW: about how wide 11px text is

// netDraw draws a network element still: its nodes where its view places them, the rest laid out as ui.network does,
// rings with their names, second lines and stats where there's room, links as lines (dashed for wifi and vpn, dotted
// for virtual ones, fainter for guesses, glowing as the theme says) with their labels where they cover nothing.
func (d *dc) netDraw(e *elem, b rect) {
	g := e.net
	if g == nil || len(g.nodes) == 0 {
		d.empty(b, cmp.Or(optS(e.o, "empty"), "No data yet"))
		return
	}
	least := 0
	if v, ok := optF(e.o, "group"); ok {
		least = int(v)
	} else if len(g.nodes) > 40 {
		least = 8
	}
	nodes, links := netGroups(g.nodes, g.links, least)
	flow := optS(e.o, "layout") == "flow"
	var auto map[string][2]float64
	if flow {
		ids := make([]string, len(nodes))
		for i, n := range nodes {
			ids[i] = n.id
		}
		auto = netFlowLayout(ids, links)
	} else {
		auto = netTreeLayout(nodes, links)
	}
	pos := map[string][2]float64{}
	for _, n := range nodes {
		if n.placed {
			pos[n.id] = [2]float64{n.x, n.y}
		} else if n.group == nil {
			pos[n.id] = auto[n.id]
		}
	}
	for _, n := range nodes { // a group under its node when that one has a place of its own
		if n.group == nil {
			continue
		}
		if i := slices.IndexFunc(nodes, func(m netNode) bool { return m.id == n.parent }); i >= 0 && nodes[i].placed {
			p := pos[n.parent]
			pos[n.id] = [2]float64{p[0], map[bool]float64{true: p[1] - 0.15, false: p[1] + 0.15}[p[1] > 0.8]}
		} else {
			pos[n.id] = auto[n.id]
		}
	}
	pw := 0.0
	for _, n := range nodes[:min(len(nodes), 200)] {
		pw = max(pw, netTextW(n.label)+12)
	}
	pw = math.Min(b.w/4, pw/2)
	sw := 0.0
	statW := func(n netNode) float64 {
		w := 0.0
		for _, s := range n.stats {
			w = max(w, netTextW(s.label+" "+s.text))
		}
		return w
	}
	if len(nodes) <= 60 {
		for _, n := range nodes {
			sw = max(sw, statW(n))
		}
	}
	left, right, top, bottom := max(26, pw+6), max(26, pw+6), 26.0, 46.0
	if sw > 0 {
		right = max(right, math.Min(b.w/4, sw+30))
	}
	w, h := max(1, b.w-left-right), max(1, b.h-top-bottom)
	at := make([][2]float64, len(nodes))
	index := map[string]int{}
	for i, n := range nodes {
		index[n.id] = i
		p := pos[n.id]
		at[i] = [2]float64{b.x + left + p[0]*w, b.y + top + p[1]*h}
	}
	room := make([]float64, len(nodes)) // to the nearest node; shortcut: every pair, fine for the few hundred grouping leaves, use ui-graphs.js's grid (nearest) if reports draw thousands ungrouped
	for i := range at {
		room[i] = 400
		for j := range at {
			if i != j {
				room[i] = math.Min(room[i], math.Hypot(at[i][0]-at[j][0], at[i][1]-at[j][1]))
			}
		}
	}
	radius := func(i int) float64 { return math.Min(18, math.Max(4, room[i]*0.3)) }
	type looks struct {
		r            float64
		name, sub    string
		stats        []netStat
		statW, nameW float64
		color        colorPair
	}
	look := func(i int) looks {
		n, s := nodes[i], room[i]
		l := looks{r: radius(i)}
		if mw := math.Min(s, 240) - 16; mw > 6.4*4 {
			l.name = fit(d.c, n.label, d.f(11), mw-12)
			l.nameW = d.c.width(l.name, d.f(11)) + 12
		}
		if l.name != "" && s >= 70 && n.sub != "" && n.group == nil {
			l.sub = fit(d.c, n.sub, d.f(10), math.Min(s, 240)-8)
		}
		if sw := statW(n); len(n.stats) > 0 && s >= max(110, l.r+30+sw) {
			l.stats, l.statW = n.stats, sw
		}
		c := d.th.accent
		if n.tone != "" {
			c = d.th.tone(n.tone)
		}
		l.color = colorPair{c, mix(c, d.th.card, 0.14)}
		return l
	}
	L := make([]looks, len(nodes))
	var taken [][4]float64
	for i := range nodes {
		L[i] = look(i)
		x, y, l := at[i][0], at[i][1], L[i]
		hw := math.Max(l.r, l.nameW/2)
		if l.sub != "" {
			hw = math.Max(hw, d.c.width(l.sub, d.f(10))/2)
		}
		bottom := l.r
		if l.sub != "" {
			bottom += 38
		} else if l.name != "" {
			bottom += 22
		}
		right := hw
		if l.stats != nil {
			right = l.r + 8 + l.statW
		}
		taken = append(taken, [4]float64{x - hw, y - l.r, x + right, y + bottom})
	}
	free := func(r [4]float64) bool {
		for _, a := range taken {
			if a[0] < r[2] && r[0] < a[2] && a[1] < r[3] && r[1] < a[3] {
				return false
			}
		}
		taken = append(taken, r)
		return true
	}
	d.c.clip(b)
	defer d.c.unclip()
	ink := mix(d.th.text, d.th.card, 0.32)
	for _, l := range links {
		ia, ib := index[l.from], index[l.to]
		ax, ay, bx, by := at[ia][0], at[ia][1], at[ib][0], at[ib][1]
		dd := math.Max(1e-9, math.Hypot(bx-ax, by-ay))
		ux, uy := (bx-ax)/dd, (by-ay)/dd
		ra, rb := L[ia].r+3, L[ib].r+3
		curve, dash := d.th.linkLook(l.kind)
		lineShape := d.th.linkShape(l.kind, e.o["lines"], curve)
		sgn := -1.0 // a curve bends the same way whichever way the link points, upward read left to right, as ui.network's
		if ax > bx || ax == bx && ay > by {
			sgn = 1
		}
		bend := 0.0
		if lineShape == "curved" {
			bend = cmp.Or(curve, 0.2) * dd * sgn
		}
		pts := trimRoute(linkRoute(lineShape, ax, ay, bx, by, bend), ra, rb)
		if pts == nil {
			pts = [][2]float64{{ax + ux*ra, ay + uy*ra}, {bx - ux*rb, by - uy*rb}}
		}
		x0, y0, x1, y1 := pts[0][0], pts[0][1], pts[len(pts)-1][0], pts[len(pts)-1][1]
		ex, ey := ux, uy // reaching b
		if len(pts) > 2 {
			px, py := pts[len(pts)-2][0], pts[len(pts)-2][1]
			n := math.Max(1e-9, math.Hypot(x1-px, y1-py))
			ex, ey = (x1-px)/n, (y1-py)/n
		}
		col := ink
		if l.tone != "" {
			col = d.th.tone(l.tone)
		}
		if l.guess {
			col = mix(col, d.th.card, d.th.linkGuess)
		}
		length := 0.0
		for i := 1; i < len(pts); i++ {
			length += math.Hypot(pts[i][0]-pts[i-1][0], pts[i][1]-pts[i-1][1])
		}
		crowd := math.Min(room[ia], room[ib]) < 40
		width := map[bool]float64{true: 1, false: 1.5}[crowd]
		p := line(pts...)
		if len(dash) > 0 {
			p = dashes(pts, dash)
		}
		if g := d.th.linkGlow; g > 0 { // the theme's glow: wider, fainter strokes under the line, in its tone, else the accent
			gc := d.th.accent
			if l.tone != "" {
				gc = d.th.tone(l.tone)
			}
			if d.th.linkGlowColor != nil {
				gc = *d.th.linkGlowColor
			}
			for _, w := range []float64{2, 1.2, 0.6} {
				d.c.stroke(p, mix(gc, d.th.card, 0.18), width+g*w)
			}
		}
		d.c.stroke(p, col, width)
		if flow && !crowd && length > 14 {
			hx, hy := x1-7*ex, y1-7*ey
			var p shape
			p.moveTo(x1, y1)
			p.lineTo(hx-4*ey, hy+4*ex)
			p.lineTo(hx+4*ey, hy-4*ex)
			p.close()
			d.c.fill(p, col)
		}
		t := l.label
		if t == "" && l.hasValue {
			t = fmtNum(l.value, -1, "")
		}
		if t == "" || crowd {
			continue
		}
		tw := d.c.width(t, d.f(10)) + 12
		mx, my := x0+ux*length/2, y0+uy*length/2
		if len(pts) > 2 { // halfway along
			for i, run := 1, 0.0; i < len(pts); i++ {
				seg := math.Hypot(pts[i][0]-pts[i-1][0], pts[i][1]-pts[i-1][1])
				if run+seg >= length/2 {
					t := (length/2 - run) / math.Max(seg, 1e-9)
					mx, my = pts[i-1][0]+(pts[i][0]-pts[i-1][0])*t, pts[i-1][1]+(pts[i][1]-pts[i-1][1])*t
					break
				}
				run += seg
			}
		}
		if length > tw+40 && free([4]float64{mx - tw/2, my - 8, mx + tw/2, my + 8}) {
			d.c.fill(box(rect{mx - tw/2, my - 8, tw, 16}, 8), d.th.card)
			d.c.stroke(box(rect{mx - tw/2, my - 8, tw, 16}, 8), d.th.line, 1)
			d.say(rect{mx - tw/2, my - 8, tw, 16}, t, d.f(10), d.th.muted, 1)
		}
	}
	for i, n := range nodes {
		x, y, l := at[i][0], at[i][1], L[i]
		if n.group != nil {
			d.c.fill(circle(x+l.r*0.3, y-l.r*0.3, l.r), d.th.card)
			d.c.stroke(circle(x+l.r*0.3, y-l.r*0.3, l.r), mix(l.color.ink, d.th.card, 0.7), 1.5)
		}
		d.c.fill(circle(x, y, l.r), l.color.fill)
		d.c.stroke(circle(x, y, l.r), l.color.ink, math.Max(1, math.Min(2.5, l.r*0.14)))
		switch {
		case n.group != nil && l.r >= 9:
			d.say(rect{x - l.r, y - 7, 2 * l.r, 14}, fmt.Sprint(len(n.group)), d.bold(10), l.color.ink, 1)
		case l.r >= 6:
			d.c.fill(circle(x, y, l.r*0.28), l.color.ink)
		}
		if l.name != "" {
			pb := rect{x - l.nameW/2, y + l.r + 3, l.nameW, 18}
			d.c.fill(box(pb, 9), d.th.card)
			d.c.stroke(box(pb, 9), d.th.line, 1)
			d.say(pb, l.name, face{size: 11, bold: true}, d.th.text, 1)
		}
		if l.sub != "" {
			d.say(rect{x - 120, y + l.r + 25, 240, 12}, l.sub, d.f(10), d.th.muted, 1)
		}
		for j, s := range l.stats {
			sy := y + 4 - float64(len(l.stats)-1)*6.5 + float64(j)*13 - 10 // the baseline, as ui.network's
			kw := d.c.width(s.label, d.f(11))
			d.say(rect{x + l.r + 8, sy, kw, 12}, s.label, d.f(11), d.th.muted, 0)
			col := d.th.text
			if s.tone != "" {
				col = d.th.tone(s.tone)
			}
			d.say(rect{x + l.r + 13 + kw, sy, l.statW, 12}, s.text, face{size: 11, bold: true}, col, 0)
		}
	}
}

type colorPair struct{ ink, fill color.NRGBA }

// dashes is a line through pts in a dash pattern of on and off pairs (an odd SVG pattern written twice), repeated.
func dashes(pts [][2]float64, pattern []float64) shape {
	var p shape
	total := 0.0
	for _, v := range pattern {
		total += v
	}
	if total <= 0 || len(pts) < 2 {
		return line(pts...)
	}
	i, left, on, pen := 0, pattern[0], true, false // the pattern's step, what's left of it, drawing or not
	for k := 1; k < len(pts); k++ {
		ax, ay, bx, by := pts[k-1][0], pts[k-1][1], pts[k][0], pts[k][1]
		seg := math.Hypot(bx-ax, by-ay)
		for at := 0.0; at < seg; {
			step := math.Min(left, seg-at)
			x0, y0 := ax+(bx-ax)*at/seg, ay+(by-ay)*at/seg
			at += step
			x1, y1 := ax+(bx-ax)*at/seg, ay+(by-ay)*at/seg
			if on {
				if !pen {
					p.moveTo(x0, y0)
					pen = true
				}
				p.lineTo(x1, y1)
			}
			if left -= step; left <= 1e-9 {
				i = (i + 1) % len(pattern)
				left, on, pen = pattern[i], !on, false
			}
		}
	}
	return p
}

// lineShapes are ui-graphs.js's LINE_SHAPES: how a network's links can run.
var lineShapes = []string{"straight", "curved", "s", "elbow", "rounded"}

// linkShape is how a link of kind runs, as ui.network's shapeOf: the element's lines (one shape, or by kind with link
// for every other), else the theme's --<kind>-shape or --link-shape, else curved when it has a curve.
func (th *theme) linkShape(kind string, lines any, curve float64) string {
	want := []string{}
	switch v := lines.(type) {
	case string:
		want = append(want, v)
	case map[string]any:
		w, ok := v[kind].(string)
		if !ok {
			w, _ = v["link"].(string)
		}
		want = append(want, w)
	}
	if v := th.linkVars[kind+"-shape"]; kind != "" && v != "" {
		want = append(want, v)
	} else {
		want = append(want, th.linkVars["link-shape"])
	}
	for _, w := range want {
		if slices.Contains(lineShapes, w) {
			return w
		}
	}
	if curve != 0 {
		return "curved"
	}
	return "straight"
}

// linkRoute is the points a link runs through from a to b, as ui-graphs.js's route: two for a straight line, an elbow's
// corners, or enough along a curve to look smooth; bend is a bow's height, up or down by its sign.
func linkRoute(shape string, ax, ay, bx, by, bend float64) [][2]float64 {
	dx, dy := bx-ax, by-ay
	d := math.Max(1e-9, math.Hypot(dx, dy))
	across := math.Abs(dx) >= math.Abs(dy)
	mx, my := (ax+bx)/2, (ay+by)/2
	curve := func(c1x, c1y, c2x, c2y float64) [][2]float64 {
		out := make([][2]float64, 0, 25)
		for i := 0; i <= 24; i++ {
			t := float64(i) / 24
			q := 1 - t
			out = append(out, [2]float64{q*q*q*ax + 3*q*q*t*c1x + 3*q*t*t*c2x + t*t*t*bx, q*q*q*ay + 3*q*q*t*c1y + 3*q*t*t*c2y + t*t*t*by})
		}
		return out
	}
	corners := [][2]float64{{ax, ay}, {mx, ay}, {mx, by}, {bx, by}}
	if !across {
		corners = [][2]float64{{ax, ay}, {ax, my}, {bx, my}, {bx, by}}
	}
	flat := math.Abs(dy) < 1
	if !across {
		flat = math.Abs(dx) < 1
	}
	switch {
	case shape == "curved":
		cx, cy := mx-dy/d*bend, my+dx/d*bend
		return curve(ax+2.0/3*(cx-ax), ay+2.0/3*(cy-ay), bx+2.0/3*(cx-bx), by+2.0/3*(cy-by))
	case shape == "s" && across:
		return curve(mx, ay, mx, by)
	case shape == "s":
		return curve(ax, my, bx, my)
	case shape == "elbow" && !flat:
		return corners
	case shape == "rounded" && !flat:
		out := [][2]float64{corners[0]}
		for _, i := range []int{1, 2} {
			p, c, n := corners[i-1], corners[i], corners[i+1]
			r := math.Min(14, math.Min(math.Hypot(c[0]-p[0], c[1]-p[1])/2, math.Hypot(n[0]-c[0], n[1]-c[1])/2))
			ux, uy := sign(c[0]-p[0]), sign(c[1]-p[1])
			vx, vy := sign(n[0]-c[0]), sign(n[1]-c[1])
			ox, oy := c[0]-ux*r+vx*r, c[1]-uy*r+vy*r
			for j := 0; j <= 6; j++ {
				a := float64(j) / 6 * math.Pi / 2
				out = append(out, [2]float64{ox - vx*r*math.Cos(a) + ux*r*math.Sin(a), oy - vy*r*math.Cos(a) + uy*r*math.Sin(a)})
			}
		}
		return append(out, corners[3])
	}
	return [][2]float64{{ax, ay}, {bx, by}}
}

func sign(v float64) float64 {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

// trimRoute cuts ra off pts' start and rb off its end, measured straight from each end, as ui-graphs.js's trim; nil
// when nothing is left.
func trimRoute(pts [][2]float64, ra, rb float64) [][2]float64 {
	cut := func(ps [][2]float64, r float64) [][2]float64 {
		x0, y0 := ps[0][0], ps[0][1]
		for i := 1; i < len(ps); i++ {
			d := math.Hypot(ps[i][0]-x0, ps[i][1]-y0)
			if d < r {
				continue
			}
			p := ps[i-1]
			dp := math.Hypot(p[0]-x0, p[1]-y0)
			t := (r - dp) / math.Max(d-dp, 1e-9)
			return append([][2]float64{{p[0] + (ps[i][0]-p[0])*t, p[1] + (ps[i][1]-p[1])*t}}, ps[i:]...)
		}
		return nil
	}
	a := cut(pts, ra)
	if len(a) < 2 {
		return nil
	}
	slices.Reverse(a)
	b := cut(a, rb)
	if len(b) < 2 {
		return nil
	}
	slices.Reverse(b)
	return b
}

// linkLooks are links' looks unless the theme says otherwise: each kind's curve and dash pattern, as ui-graphs.js's
// LINK_LOOK and KIND_LOOK.
var linkLooks = map[string][2]string{"wifi": {"0.2", "none"}, "vpn": {"0", "5 4"}, "virtual": {"0", "1 4"}, "": {"0", "none"}}

// linkLook is a kind of link's curve and dash pattern: the theme's --<kind>-curve and -dash, else --link-…, else its default.
func (th *theme) linkLook(kind string) (curve float64, dash []float64) {
	def, ok := linkLooks[kind]
	if !ok {
		def = linkLooks[""]
	}
	get := func(name, d string) string {
		if v := th.linkVars[kind+"-"+name]; kind != "" && v != "" {
			return v
		}
		return cmp.Or(th.linkVars["link-"+name], d)
	}
	if c, err := strconv.ParseFloat(get("curve", def[0]), 64); err == nil && c >= -2 && c <= 2 {
		curve = c
	}
	for _, f := range strings.FieldsFunc(get("dash", def[1]), func(r rune) bool { return r == ' ' || r == ',' }) {
		if n, err := strconv.ParseFloat(strings.TrimSuffix(f, "px"), 64); err == nil && n >= 0 {
			dash = append(dash, n)
		}
	}
	if slices.ContainsFunc(dash, func(n float64) bool { return n > 0 }) {
		if len(dash)%2 == 1 {
			dash = append(dash, dash...)
		}
		return curve, dash
	}
	return curve, nil
}
