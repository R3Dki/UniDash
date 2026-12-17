package unidash

// The layout conformance suite: each case in testdata/layouts is a layout and a feed's data with the elements it
// must make. Reports' reading of layouts (moduleElems) is checked here, the browser's (web/layout-data.js) by
// layout_conformance_test.mjs, which TestLayoutConformanceNode runs, so the two can't drift apart. Buttons, selects
// and inputs (and tables' columns of buttons) are left out of reports, so the expected elements here are without them.

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type layoutCase struct {
	Name    string           `json:"name"`
	Layout  []map[string]any `json:"layout"`
	Options []WidgetOption   `json:"options"` // the widget's options and choices, as module.json declares them
	Data    struct {
		Msgs    []any             `json:"msgs"`
		Feeds   map[string][]any  `json:"feeds"` // kept messages by feed, for msgs: a */ feed's every machine's (feedMsgs)
		History json.RawMessage   `json:"history"`
		From    int64             `json:"from"`
		To      int64             `json:"to"`
		Logs    bool              `json:"logs"`
		Records map[string][]any  `json:"records"`    // the feed's records, rows by table
		RecKeys map[string]string `json:"recordKeys"` // each records table's key column, by table
		Values  map[string]any    `json:"values"`     // the card's options and a viewer's choices
		Feed    string            `json:"feed"`       // the widget's feed, for logs elements' queries
		Volume  map[string]any    `json:"volume"`     // the log store's counts by level, by query
	} `json:"data"`
	Expect []any          `json:"expect"`
	Opts   map[string]any `json:"opts"`   // the options and choices they make, when given
	Lists  map[string]any `json:"lists"`  // what each option's list offers, [value, text] pairs, when given
	Keys   map[string]any `json:"keys"`   // the history keys and fields the layout reads, when given
	Tables any            `json:"tables"` // the records tables the layout reads, when given
	// Elements are the module's custom elements, expanded into the layout first (layout_custom.go)
	Elements map[string]*ElementDef `json:"elements"`
}

func TestLayoutConformance(t *testing.T) {
	files, _ := filepath.Glob("testdata/layouts/*.json")
	if len(files) == 0 {
		t.Fatal("no cases in testdata/layouts")
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var cases []layoutCase
		if err := json.Unmarshal(raw, &cases); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, c := range cases {
			t.Run(filepath.Base(f)+"/"+c.Name, func(t *testing.T) {
				l, err := expandLayout(c.Layout, c.Elements)
				if err != nil {
					t.Fatalf("the custom elements don't expand: %v", err)
				}
				c.Layout = l
				if err := checkLayout(c.Layout, 0); err != nil {
					t.Fatalf("the layout doesn't load: %v", err)
				}
				var hist []byte
				if len(c.Data.History) > 0 {
					hist = c.Data.History
				}
				msgs := c.Data.Msgs
				if c.Data.Feeds != nil {
					msgs = feedMsgs(c.Data.Feeds, c.Data.Feed, c.Data.Logs)
				}
				md := newModData(msgs, hist, c.Data.From, c.Data.To, c.Data.Logs)
				maps.Copy(md.records, c.Data.Records)
				maps.Copy(md.recKeys, c.Data.RecKeys)
				md.feed, md.volume = c.Data.Feed, c.Data.Volume
				md.setOpts(c.Options, c.Data.Values)
				var got []any
				for _, e := range moduleElems(c.Layout, md) {
					got = append(got, elemTree(e))
				}
				lists := map[string]any{}
				for i := range c.Options {
					l := []any{}
					for _, it := range md.optList(&c.Options[i]) {
						l = append(l, []any{it.value, it.text})
					}
					lists[c.Options[i].Key] = l
				}
				keys, fields := md.historyKeys(c.Layout)
				for _, x := range []struct {
					want, got any
					what      string
				}{{c.Expect, got, "elements"}, {c.Opts, md.opts, "opts"}, {c.Lists, lists, "lists"}, {c.Keys, map[string]any{"keys": keys, "fields": fields}, "keys"},
					{c.Tables, md.recordTables(c.Layout), "tables"}} {
					if x.what != "elements" && x.want == nil {
						continue
					}
					b, err := json.Marshal(x.got) // as the browser's would be: JSON
					if err != nil {
						t.Fatal(err)
					}
					var norm any
					json.Unmarshal(b, &norm)
					if norm == nil {
						norm = []any{}
					}
					want := x.want
					if x.what == "elements" {
						want = screenOnly(c.Expect)
					}
					if err := matchTree(want, norm, x.what); err != nil {
						t.Error(err)
					}
				}
			})
		}
	}
}

// TestLayoutConformanceNode runs the same cases against the browser's reading of layouts, when node is installed.
func TestLayoutConformanceNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node isn't installed")
	}
	cmd := exec.Command(node, "--test", "layout_conformance_test.mjs", "form_data_test.mjs", "term_screen_test.mjs", "settings_search_test.mjs")
	cmd.Env = append(os.Environ(), "TZ=UTC")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// screenOnly leaves out what reports don't draw: buttons, selects and inputs, tables' columns of buttons and their
// links, and the drawing options a chart's series take on screens (spec).
func screenOnly(list []any) []any {
	out := []any{}
	for _, x := range list {
		m, _ := x.(map[string]any)
		if interactiveElements[optS(m, "element")] {
			continue
		}
		if items, ok := m["items"].([]any); ok {
			c := maps.Clone(m)
			c["items"] = screenOnly(items)
			x = c
		}
		if cols, ok := m["columns"].([]any); ok && optS(m, "element") == "table" {
			c, keep, drop := maps.Clone(m), []any{}, []string{}
			for _, col := range cols {
				if cm, _ := col.(map[string]any); optS(cm, "type") == "buttons" {
					drop = append(drop, optS(cm, "key"))
				} else {
					keep = append(keep, col)
				}
			}
			c["columns"] = keep
			delete(c, "links")
			if list, ok := m["rows"].([]any); ok {
				rows := []any{}
				for _, r := range list {
					rm, _ := r.(map[string]any)
					rm = maps.Clone(rm)
					for _, k := range drop {
						delete(rm, k)
					}
					rows = append(rows, rm)
				}
				c["rows"] = rows
			}
			x = c
		}
		if list, ok := m["series"].([]any); ok && optS(m, "element") == "chart" {
			c, plain := maps.Clone(m), []any{}
			for _, s := range list {
				sm, _ := s.(map[string]any)
				sm = maps.Clone(sm)
				delete(sm, "spec")
				plain = append(plain, sm)
			}
			c["series"] = plain
			x = c
		}
		out = append(out, x)
	}
	return out
}

// elemTree is an element as the conformance cases write it, the same shape web/layout-data.js makes.
func elemTree(e *elem) map[string]any {
	m := map[string]any{"element": e.kind}
	for _, k := range textKeys {
		if s, ok := e.o[k].(string); ok {
			m[k] = s
		}
	}
	if e.value != nil {
		m["value"] = e.value
	}
	if t := optS(e.o, "tone"); t != "" {
		m["tone"] = t
	}
	if t, ok := e.o["type"]; ok {
		m["type"] = t
	}
	num := func(f float64) any {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil
		}
		return f
	}
	pts := func(p [][2]float64) []any {
		out := []any{}
		for _, x := range p {
			out = append(out, []any{x[0], num(x[1])})
		}
		return out
	}
	rows := func() []any {
		out := []any{}
		for _, r := range e.rows {
			out = append(out, r)
		}
		return out
	}
	floats := func(fs []float64) []any {
		out := []any{}
		for _, f := range fs {
			out = append(out, num(f))
		}
		return out
	}
	switch e.kind {
	case "row", "col", "grid", "tabs", "script":
		items := []any{}
		for _, k := range e.kids {
			items = append(items, elemTree(k))
		}
		m["items"] = items
	case "keyValue", "list", "alertList":
		m["rows"] = rows()
	case "stackedBar":
		m["parts"] = rows()
	case "table":
		cols := []any{}
		for _, c := range e.cols {
			col := map[string]any{"key": c.key, "label": c.label, "unit": c.unit, "type": c.typ}
			if len(c.tones) > 0 {
				col["tones"] = c.tones
			}
			cols = append(cols, col)
		}
		m["columns"], m["rows"] = cols, rows()
	case "chart":
		list := []any{}
		for _, s := range e.series {
			x := map[string]any{"label": s.name, "points": pts(s.pts)}
			for k, v := range map[string]string{"tone": s.tone, "unit": s.unit, "axis": s.axis} {
				if v != "" {
					x[k] = v
				}
			}
			list = append(list, x)
		}
		m["series"] = list
		if e.labels != nil {
			m["labels"] = e.labels
		}
		if n, ok := e.o["cut"]; ok {
			m["cut"] = n
		}
	case "sparkline":
		m["points"] = pts(e.series[0].pts)
	case "columns":
		var ys []float64
		for _, p := range e.series[0].pts {
			ys = append(ys, p[1])
		}
		m["values"], m["labels"] = floats(ys), append([]string{}, e.labels...)
	case "histogram":
		m["values"] = floats(e.vals)
	case "stateTimeline":
		list := []any{}
		for _, r := range e.tl {
			ps := []any{}
			for _, p := range r.points {
				ps = append(ps, map[string]any{"t": p.t, "state": p.state})
			}
			list = append(list, map[string]any{"label": r.label, "points": ps})
		}
		m["rows"] = list
	case "statusHistory":
		list := []any{}
		for _, r := range e.sh {
			list = append(list, map[string]any{"label": r.label, "values": r.values})
		}
		m["buckets"], m["rows"] = floats(e.buckets), list
	case "worldMap":
		if e.regions != nil {
			m["regions"] = e.regions
		}
		if _, ok := e.value.([]any); ok || e.points != nil {
			list := []any{}
			for _, p := range e.points {
				pt := map[string]any{"lat": p.lat, "lon": p.lon, "value": p.value, "label": p.label}
				if p.set != "" {
					pt["set"] = p.set
				}
				list = append(list, pt)
			}
			m["points"] = list
		}
	case "network":
		e.net.tree(m)
	case "logs":
		list := []any{}
		for _, l := range e.lines {
			list = append(list, map[string]any{"t": l.t, "text": l.text, "level": l.level, "source": l.src})
		}
		m["lines"] = list
		for _, k := range []string{"style", "query", "search"} {
			if v, ok := e.o[k]; ok {
				m[k] = v
			}
		}
		if len(e.series) > 0 || optS(e.o, "style") != "lines" {
			counts := []any{}
			for _, s := range e.series {
				counts = append(counts, map[string]any{"level": s.labels["level"], "label": s.name, "tone": s.tone, "points": pts(s.pts)})
			}
			m["counts"] = counts
		}
	}
	return m
}

// matchTree checks got against want: every key want has (got may have more), arrays item by item, numbers to a
// billionth.
func matchTree(want, got any, at string) error {
	switch w := want.(type) {
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return fmt.Errorf("%s: want %d items, got %s", at, len(w), js(got))
		}
		for i := range w {
			if err := matchTree(w[i], g[i], fmt.Sprintf("%s[%d]", at, i)); err != nil {
				return err
			}
		}
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object, got %s", at, js(got))
		}
		for k, v := range w {
			if err := matchTree(v, g[k], at+"."+k); err != nil {
				return err
			}
		}
	case float64:
		g, ok := got.(float64)
		if !ok || math.Abs(g-w) > 1e-9*max(1, math.Abs(w)) {
			return fmt.Errorf("%s: want %v, got %s", at, w, js(got))
		}
	default:
		if want != got {
			return fmt.Errorf("%s: want %s, got %s", at, js(want), js(got))
		}
	}
	return nil
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
