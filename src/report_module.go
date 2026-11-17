package unidash

// Module widgets in reports: a module's layout in module.json (docs/modules.md, Layouts) turned into elements with the
// feed's data: its latest message, its kept messages and its history over the report's range. A module without a
// layout shows its latest message as a table, a log module its kept lines. The browser reads layouts the same way
// (web/layout-data.js); testdata/layouts holds the cases both must agree on (layout_conformance_test.go).

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// layoutElements are the element names a layout may use; interactiveElements are drawn only on screen.
var layoutElements = map[string]bool{"text": true, "label": true, "stat": true, "bar": true, "stackedBar": true, "gauge": true,
	"indicator": true, "badge": true, "keyValue": true, "table": true, "list": true, "chart": true, "sparkline": true, "columns": true,
	"logs": true, "markdown": true, "stateTimeline": true, "statusHistory": true, "histogram": true, "worldMap": true, "flame": true,
	"alertList": true, "divider": true, "empty": true, "row": true, "col": true, "grid": true}

var interactiveElements = map[string]bool{"button": true, "select": true, "input": true}

// checkLayout checks a module's layout when it's loaded, so mistakes show there and not on a screen or in a report.
func checkLayout(list []map[string]any, depth int) error {
	if depth > 4 {
		return errors.New("rows, columns and grids nest up to 4 deep")
	}
	if len(list) > 50 {
		return errors.New("more than 50 elements")
	}
	for i, el := range list {
		name, _ := el["element"].(string)
		if !layoutElements[name] && !interactiveElements[name] {
			return fmt.Errorf("element %d: %q isn't one of the layout elements", i+1, name)
		}
		if name == "button" && optS(el, "action") == "" {
			return fmt.Errorf("element %d: a button needs an action", i+1)
		}
		if items, ok := el["items"].([]any); ok && (name == "row" || name == "col" || name == "grid") {
			kids := make([]map[string]any, 0, len(items))
			for _, it := range items {
				m, ok := it.(map[string]any)
				if !ok {
					return fmt.Errorf("element %d: items are elements", i+1)
				}
				kids = append(kids, m)
			}
			if err := checkLayout(kids, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// feedData for a module widget: its messages, oldest first, with their times when they say, and its history.
type modData struct {
	msgs  []any
	times []int64 // ms, 0 when a message doesn't say
	hist  map[string][][2]float64
	from  int64
	to    int64
	logs  bool // a log module: messages are lines
}

// newModData is a widget's data from its feed's kept messages, oldest first, and its history as /api/history answers
// it (nil for none): the messages' times from their ts, time or t, a log module's lines in time order.
func newModData(msgs []any, history []byte, from, to int64, logs bool) *modData {
	md := &modData{from: from, to: to, logs: logs, hist: map[string][][2]float64{}}
	for _, msg := range msgs {
		t := int64(0)
		if obj, ok := msg.(map[string]any); ok {
			for _, k := range []string{"ts", "time", "t"} {
				if tt, ok := timeOf(obj[k]); ok && obj[k] != nil {
					t = tt.UnixMilli()
					break
				}
			}
		}
		md.msgs, md.times = append(md.msgs, msg), append(md.times, t)
	}
	if logs { // log lines in time order, whichever machines they're from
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
	var h struct {
		Points []struct {
			T float64              `json:"t"`
			V map[string][]float64 `json:"v"`
		} `json:"points"`
	}
	if history != nil && json.Unmarshal(history, &h) == nil {
		for _, p := range h.Points {
			for f, v := range p.V {
				if len(v) > 0 {
					md.hist[f] = append(md.hist[f], [2]float64{p.T * 1000, v[0]})
				}
			}
		}
	}
	return md
}

func (m *modData) latest() any {
	if len(m.msgs) == 0 {
		return nil
	}
	return m.msgs[len(m.msgs)-1]
}

var tplRe = regexp.MustCompile(`\{([\w.@-]+)(?:\|(\w+))?\}`)

// fill puts the values of a template's {path} and {path|format} in, from msg.
func fillTpl(s string, msg any) string {
	if !strings.Contains(s, "{") {
		return s
	}
	return tplRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := tplRe.FindStringSubmatch(m)
		v, ok := lookup(msg, strings.Split(sub[1], "."))
		if !ok || v == nil {
			return "—"
		}
		return formatAs(v, sub[2])
	})
}

// formatAs writes a value in one of a layout's formats: decimals, bytes, kb, duration, time, day or upper.
func formatAs(v any, how string) string {
	if b, ok := v.(bool); ok {
		return strconv.FormatBool(b)
	}
	n, isNum := toNum(v)
	if d, err := strconv.Atoi(how); err == nil && isNum {
		return fmtNum(n, min(d, 10), "")
	}
	switch how {
	case "bytes", "kb":
		if !isNum {
			break
		}
		if how == "kb" {
			n *= 1024
		}
		switch {
		case n < 1024:
			return fmtNum(n, 0, "B")
		case n < 1<<20:
			return fmtNum(n/1024, 1, "KB")
		case n < 1<<30:
			return fmtNum(n/(1<<20), 1, "MB")
		case n < 1<<40:
			return fmtNum(n/(1<<30), 1, "GB")
		}
		return fmtNum(n/(1<<40), 1, "TB")
	case "duration":
		if !isNum {
			break
		}
		s := int64(n)
		dd, h, m := s/86400, s%86400/3600, s%3600/60
		switch {
		case dd > 0:
			return fmt.Sprintf("%dd %dh", dd, h)
		case h > 0:
			return fmt.Sprintf("%dh %dm", h, m)
		}
		return fmt.Sprintf("%dm", m)
	case "time", "day":
		t, ok := timeOf(v)
		if !ok {
			break
		}
		if how == "day" {
			return t.Format("Mon")
		}
		return t.Format("Jan 2 15:04")
	case "upper":
		return strings.ToUpper(fmtVal(v, -1, ""))
	case "series": // a series' labels as a data source widget names it: name{k="v", …}
		m, ok := v.(map[string]any)
		if !ok {
			break
		}
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if k != "name" && k != "feed" && k != "module" && k != "agent" && k != "level" {
				parts = append(parts, fmt.Sprintf("%s=%q", k, fmtRaw(m[k])))
			}
		}
		name := fmtRaw(cmp.Or(m["name"], any("")))
		if len(parts) == 0 {
			return cmp.Or(name, "—")
		}
		return name + "{" + strings.Join(parts, ",") + "}"
	}
	if isNum {
		if _, isStr := v.(string); !isStr {
			return fmtNum(n, -1, "")
		}
	}
	return fmtVal(v, -1, "")
}

// reportLoc is the time zone templates write times in; the report sets it while it builds its elements.
var reportLoc = time.UTC

// timeOf reads a time: Unix seconds or milliseconds, or ISO text (a date alone is noon, so its weekday is right).
func timeOf(v any) (time.Time, bool) {
	if n, ok := toNum(v); ok {
		if _, isStr := v.(string); !isStr || n > 1e8 {
			if n < 1e11 {
				n *= 1000
			}
			return time.UnixMilli(int64(n)).In(reportLoc), true
		}
	}
	s, _ := v.(string)
	for _, f := range []string{time.RFC3339Nano, "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02"} {
		t, err := time.ParseInLocation(f, s, reportLoc)
		if err == nil {
			if f == "2006-01-02" {
				t = t.Add(12 * time.Hour)
			}
			return t.In(reportLoc), true
		}
	}
	return time.Time{}, false
}

// moduleElems builds a layout's elements.
func moduleElems(layout []map[string]any, md *modData) []*elem {
	var out []*elem
	for _, spec := range layout {
		if e := md.build(spec); e != nil {
			out = append(out, e)
		}
	}
	return out
}

// textKeys are the options that are templates.
var textKeys = []string{"text", "label", "detail", "sub", "unit", "empty", "title"}

func (md *modData) build(spec map[string]any) *elem {
	msg := md.latest()
	if w, ok := spec["when"].(string); ok {
		v, found := lookup(msg, strings.Split(w, "."))
		if s, isS := v.(string); !found || v == nil || v == false || isS && s == "" {
			return nil
		}
		if m, isM := v.(map[string]any); isM && len(m) == 0 {
			return nil
		}
	}
	kind, _ := spec["element"].(string)
	if interactiveElements[kind] { // buttons, selects and inputs are for screens
		return nil
	}
	e := &elem{kind: kind, o: map[string]any{}}
	for k, v := range spec {
		e.o[k] = v
	}
	for _, k := range textKeys {
		if s, ok := spec[k].(string); ok {
			e.o[k] = fillTpl(s, msg)
		}
	}
	path, _ := spec["value"].(string)
	if path != "" {
		e.value, _ = lookup(msg, strings.Split(path, "."))
	}
	// map and tones: a value's text and tone
	pick := func(m any) (string, bool) { return mapped(m, e.value) }
	if t, ok := pick(spec["tones"]); ok {
		e.o["tone"] = t
		if kind == "indicator" {
			e.value = t
		}
	}
	if t, ok := pick(spec["map"]); ok {
		switch kind {
		case "indicator":
			if _, set := spec["label"]; !set {
				e.o["label"] = t
			}
		case "badge", "text":
			e.o["text"] = t
		default:
			e.value = t
		}
	}
	if kind == "badge" && e.o["text"] == nil {
		e.o["text"] = fmtVal(e.value, -1, "")
	}
	switch kind {
	case "row", "col", "grid":
		items, _ := spec["items"].([]any)
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				if k := md.build(m); k != nil {
					e.kids = append(e.kids, k)
				}
			}
		}
	case "keyValue":
		if items, ok := spec["items"].([]any); ok {
			for _, it := range items {
				pair, _ := it.([]any)
				if len(pair) == 2 {
					e.rows = append(e.rows, map[string]any{"label": fmtRaw(pair[0]), "value": fillTpl(fmtRaw(pair[1]), msg)})
				}
			}
		} else if items, ok := spec["items"].(map[string]any); ok { // an object: its labels in alphabetical order
			for _, k := range slices.Sorted(maps.Keys(items)) {
				e.rows = append(e.rows, map[string]any{"label": k, "value": fillTpl(fmtRaw(items[k]), msg)})
			}
		} else if obj, ok := e.value.(map[string]any); ok {
			for _, k := range slices.Sorted(maps.Keys(obj)) { // with the layout's format and unit, like {"format": "0", "unit": "°C"}
				e.rows = append(e.rows, map[string]any{"label": k, "value": withUnit(formatAs(obj[k], optS(spec, "format")), optS(e.o, "unit"))})
			}
		}
	case "table":
		md.table(e, spec)
	case "list", "alertList":
		rows := md.rows(spec)
		item, _ := spec["item"].(map[string]any)
		for _, r := range rows {
			it := map[string]any{}
			if kind == "alertList" {
				m, _ := r.(map[string]any)
				it["label"] = fmtRaw(cmp.Or(m["name"], any("")))
				state := fmtRaw(cmp.Or(m["state"], any("")))
				it["tone"] = map[string]string{"firing": "bad", "pending": "warn"}[state]
				if it["tone"] == "" {
					it["tone"] = "good"
				}
				if l, ok := m["labels"].(map[string]any); ok {
					parts := []string{}
					for _, k := range slices.Sorted(maps.Keys(l)) {
						parts = append(parts, k+"="+fmtRaw(l[k]))
					}
					it["sub"] = strings.Join(parts, ", ")
				}
				it["value"] = state
			} else if item == nil {
				it["label"] = formatAs(r, "")
			} else {
				for k, v := range item {
					if s, ok := v.(string); ok {
						it[k] = fillTpl(s, r)
					}
				}
				if t, ok := mapped(item["tones"], it["tone"]); ok {
					it["tone"] = t
				}
			}
			e.rows = append(e.rows, it)
		}
	case "stackedBar":
		parts, _ := spec["parts"].([]any)
		for _, p := range parts {
			m, _ := p.(map[string]any)
			v, _ := lookup(msg, strings.Split(optS(m, "value"), "."))
			e.rows = append(e.rows, map[string]any{"label": fillTpl(optS(m, "label"), msg), "value": v, "tone": optS(m, "tone")})
		}
	case "chart":
		md.chart(e, spec)
	case "sparkline":
		e.series = []series{{pts: md.over(path)}}
	case "columns":
		e.series = []series{{}}
		for i, v := range md.array(spec["value"]) {
			n, ok := toNum(v)
			if !ok {
				n = math.NaN()
			}
			e.series[0].pts = append(e.series[0].pts, [2]float64{float64(i), n})
		}
		for _, l := range md.array(spec["labels"]) {
			e.labels = append(e.labels, formatAs(l, optS(spec, "labelFormat")))
		}
	case "histogram":
		if arr := md.array(spec["value"]); len(arr) > 0 {
			for _, v := range arr {
				if n, ok := toNum(v); ok {
					e.vals = append(e.vals, n)
				}
			}
		} else {
			for _, p := range md.over(path) {
				e.vals = append(e.vals, p[1])
			}
		}
	case "stateTimeline":
		r := tlRow{label: cmp.Or(optS(e.o, "label"), path)}
		for i, m := range md.msgs {
			v, ok := lookup(m, strings.Split(path, "."))
			if !ok || md.times[i] == 0 {
				continue
			}
			s := formatAs(v, "")
			if len(r.points) == 0 || r.points[len(r.points)-1].state != s {
				r.points = append(r.points, tlPoint{float64(md.times[i]), s})
			}
		}
		if len(r.points) > 0 {
			e.tl = []tlRow{r}
		}
	case "statusHistory":
		r := shRow{label: cmp.Or(optS(e.o, "label"), path)}
		for _, p := range md.over(path) {
			e.buckets = append(e.buckets, p[0])
			r.values = append(r.values, p[1])
		}
		if len(r.values) > 0 {
			e.sh = []shRow{r}
		}
	case "worldMap":
		switch v := e.value.(type) {
		case map[string]any:
			e.regions = map[string]float64{}
			for k, x := range v {
				if n, ok := toNum(x); ok {
					e.regions[k] = n
				}
			}
		case []any:
			for _, x := range v {
				m, _ := x.(map[string]any)
				p := mapPoint{lat: optOr(m, "lat", math.NaN()), lon: optOr(m, "lon", math.NaN()), value: optOr(m, "value", 0), label: optS(m, "label")}
				if c, ok := countryCenter(optS(m, "at")); ok && math.IsNaN(p.lat) {
					p.lat, p.lon = c.lat, c.lon
				}
				if !math.IsNaN(p.lat) && !math.IsNaN(p.lon) {
					e.points = append(e.points, p)
				}
			}
		}
	case "flame":
		if b, err := json.Marshal(e.value); err == nil {
			json.Unmarshal(b, &e.flame)
		}
	case "logs":
		md.logLines(e, spec)
	}
	return e
}

// rows are a table's or list's rows: the array at its "rows" path, or with "*" the kept messages, newest first,
// only the newest of each value of its "unique" path when it has one (like each query's latest value).
func (md *modData) rows(spec map[string]any) []any {
	if optS(spec, "rows") != "*" {
		return md.array(spec["rows"])
	}
	var out []any
	seen, u := map[string]bool{}, optS(spec, "unique")
	for i := len(md.msgs) - 1; i >= 0; i-- {
		if u != "" {
			v, _ := lookup(md.msgs[i], strings.Split(u, "."))
			if k := fmtRaw(v); seen[k] {
				continue
			} else {
				seen[k] = true
			}
		}
		out = append(out, md.msgs[i])
	}
	return out
}

// mapped is a value's text by a layout's map (or tone by its tones): the value's own key, else a range of numbers it's
// in ("1-2", "45-48"), else "*".
func mapped(m any, v any) (string, bool) {
	mm, _ := m.(map[string]any)
	if len(mm) == 0 {
		return "", false
	}
	key := ""
	if v != nil {
		key = fmtRaw(v)
	}
	if x, ok := mm[key]; ok {
		return fmtRaw(x), true
	}
	if n, ok := toNum(v); ok {
		for k, x := range mm {
			if r := mapRange.FindStringSubmatch(k); r != nil {
				lo, _ := strconv.ParseFloat(r[1], 64)
				hi, _ := strconv.ParseFloat(r[2], 64)
				if n >= lo && n <= hi {
					return fmtRaw(x), true
				}
			}
		}
	}
	if x, ok := mm["*"]; ok {
		return fmtRaw(x), true
	}
	return "", false
}

var mapRange = regexp.MustCompile(`^\s*(-?\d+(?:\.\d+)?)\s*-\s*(-?\d+(?:\.\d+)?)\s*$`)

// array is the array at a path in the latest message.
func (md *modData) array(p any) []any {
	s, _ := p.(string)
	if s == "" {
		return nil
	}
	v, _ := lookup(md.latest(), strings.Split(s, "."))
	a, _ := v.([]any)
	return a
}

// over is a field's values over the range: its history, else its value in each kept message.
func (md *modData) over(path string) [][2]float64 {
	if pts := md.hist[path]; len(pts) > 0 {
		return pts
	}
	var out [][2]float64
	n := len(md.msgs)
	for i, m := range md.msgs {
		v, ok := lookup(m, strings.Split(path, "."))
		x, isNum := toNum(v)
		if !ok || !isNum {
			continue
		}
		t := md.times[i]
		if t == 0 { // no time of its own: spread out to the end of the range
			t = md.to - int64(n-1-i)*max(1, (md.to-md.from)/int64(max(1, n)))
		}
		out = append(out, [2]float64{float64(t), x})
	}
	return out
}

func (md *modData) chart(e *elem, spec map[string]any) {
	list, _ := spec["series"].([]any)
	var specs []map[string]any
	for _, s := range list {
		switch x := s.(type) {
		case string:
			specs = append(specs, map[string]any{"key": x})
		case map[string]any:
			specs = append(specs, x)
		}
	}
	if rows := md.array(spec["rows"]); len(rows) > 0 { // rows in the message, like a forecast: x and a value per key
		xk := cmp.Or(optS(spec, "x"), "x")
		for i, r := range rows {
			xv, _ := lookup(r, strings.Split(xk, "."))
			e.labels = append(e.labels, formatAs(xv, optS(spec, "xFormat")))
			for j, sp := range specs {
				if len(e.series) <= j {
					e.series = append(e.series, series{name: cmp.Or(optS(sp, "label"), optS(sp, "key")), tone: optS(sp, "tone"), unit: optS(sp, "unit")})
				}
				v, _ := lookup(r, strings.Split(optS(sp, "key"), "."))
				n, ok := toNum(v)
				if !ok {
					n = math.NaN()
				}
				e.series[j].pts = append(e.series[j].pts, [2]float64{float64(i), n})
			}
		}
		return
	}
	if len(specs) == 0 { // every field of the history
		for _, k := range slices.Sorted(maps.Keys(md.hist)) {
			specs = append(specs, map[string]any{"key": k})
		}
	}
	for _, sp := range specs {
		key := optS(sp, "key")
		e.series = append(e.series, series{name: cmp.Or(optS(sp, "label"), key), tone: optS(sp, "tone"), unit: optS(sp, "unit"), axis: optS(sp, "axis"), pts: md.over(key)})
	}
	if _, ok := e.o["type"]; !ok {
		e.o["type"] = "line"
	}
}

// table fills a table from an array of objects (rows) or an array per column.
func (md *modData) table(e *elem, spec map[string]any) {
	cols, _ := spec["columns"].([]any)
	rows := md.rows(spec)
	parallel := 0
	for i, c := range cols {
		m, _ := c.(map[string]any)
		col := column{key: cmp.Or(optS(m, "key"), "c"+strconv.Itoa(i)), label: cmp.Or(optS(m, "label"), optS(m, "key")), unit: optS(m, "unit"), typ: optS(m, "type"), digits: -1}
		if d, ok := optF(m, "digits"); ok {
			col.digits = int(d)
		}
		e.cols = append(e.cols, col)
		if p := optS(m, "value"); p != "" {
			parallel = max(parallel, len(md.array(p)))
		}
	}
	if len(cols) == 0 && len(rows) > 0 { // every key of the first row
		if m, ok := rows[0].(map[string]any); ok {
			for _, k := range slices.Sorted(maps.Keys(m)) {
				e.cols = append(e.cols, column{key: k, label: k, digits: -1})
			}
		}
	}
	cell := func(c column, m map[string]any, v any) any {
		f := optS(m, "format")
		if f == "" && c.typ == "time" { // a time column writes its times as the time format does
			f = "time"
		}
		if v == nil {
			return nil
		}
		if t, ok := mapped(m["map"], v); ok {
			return t
		}
		if f != "" {
			return formatAs(v, f)
		}
		if b, ok := v.(bool); ok && c.typ == "check" {
			return b
		}
		if n, ok := v.(float64); ok {
			return n
		}
		return fmtRaw(v)
	}
	for i := range e.cols {
		if i < len(cols) {
			m, _ := cols[i].(map[string]any)
			e.cols[i].right = optS(m, "align") == "right"
		}
	}
	if parallel > 0 {
		for r := range parallel {
			row := map[string]any{}
			for i, c := range e.cols {
				m, _ := cols[i].(map[string]any)
				if a := md.array(optS(m, "value")); r < len(a) {
					row[c.key] = cell(c, m, a[r])
				}
			}
			e.rows = append(e.rows, row)
		}
	} else {
		for _, r := range rows {
			row := map[string]any{}
			for i, c := range e.cols {
				var m map[string]any
				if i < len(cols) {
					m, _ = cols[i].(map[string]any)
				}
				v, _ := lookup(r, strings.Split(c.key, "."))
				row[c.key] = cell(c, m, v)
			}
			e.rows = append(e.rows, row)
		}
	}
	for i, c := range e.cols { // numbers are right-aligned, as ui.table does
		if !c.right && len(e.rows) > 0 {
			_, isNum := e.rows[0][c.key].(float64)
			e.cols[i].right = isNum
		}
	}
}

// logLines are a log module's kept lines ({ ts, line, level, labels }), oldest first.
func (md *modData) logLines(e *elem, spec map[string]any) {
	src := optS(spec, "source")
	for i, m := range md.msgs {
		obj, _ := m.(map[string]any)
		line := fmtRaw(cmp.Or(obj["line"], any("")))
		if obj == nil {
			line = jsonText(m)
		}
		l := repLine{t: md.times[i], hasT: md.times[i] > 0, text: line}
		if lv, ok := obj["level"].(string); ok {
			l.level, l.hasLvl = map[string]string{"critical": "error", "error": "error", "warn": "warn", "warning": "warn", "info": "info", "debug": "debug", "trace": "debug"}[strings.ToLower(lv)], true
		}
		if labels, ok := obj["labels"].(map[string]any); ok && src != "" {
			l.src = fmtRaw(cmp.Or(labels[src], any("")))
		}
		e.lines = append(e.lines, l)
	}
	sort.SliceStable(e.lines, func(i, j int) bool { return e.lines[i].t < e.lines[j].t })
}

// fallbackElems is what a module without a layout shows: its kept lines for a log module, else its latest message
// as a table of its keys, nested ones as paths.
func fallbackElems(md *modData) []*elem {
	if md.logs {
		e := &elem{kind: "logs", o: map[string]any{}}
		md.logLines(e, map[string]any{})
		return []*elem{e}
	}
	msg := md.latest()
	if msg == nil {
		return []*elem{{kind: "empty", o: map[string]any{"text": "No data yet"}}}
	}
	e := &elem{kind: "keyValue", o: map[string]any{}}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		if m, ok := v.(map[string]any); ok && len(e.rows) < 40 {
			for _, k := range slices.Sorted(maps.Keys(m)) {
				walk(strings.TrimPrefix(prefix+"."+k, "."), m[k])
			}
			return
		}
		if len(e.rows) < 40 {
			s := formatAs(v, "")
			if a, ok := v.([]any); ok {
				b, _ := json.Marshal(a)
				s = clip(string(b), 200)
			}
			e.rows = append(e.rows, map[string]any{"label": cmp.Or(prefix, "value"), "value": s})
		}
	}
	walk("", msg)
	return []*elem{e}
}

// builtinElems are what the built-in SLO, incidents, on-call and assistant widgets show in a report, from the answer
// of their API (reportBuiltins).
func builtinElems(kind string, data json.RawMessage, o map[string]any) []*elem {
	none := func(s string) []*elem { return []*elem{{kind: "empty", o: map[string]any{"text": s}}} }
	if kind == "assistant" {
		return none("The assistant chats live: it isn't in reports")
	}
	if data == nil {
		return none("Not available")
	}
	switch kind {
	case "slo":
		var v struct {
			Name, Window string
			Target       float64
			Status       struct {
				SLI       *float64
				Remaining float64
				Points    []struct {
					T         float64
					SLI       *float64
					Remaining float64
				}
				Problem string
			}
		}
		json.Unmarshal(data, &v)
		st := v.Status
		tone := map[bool]string{true: "bad", false: map[bool]string{true: "warn", false: "good"}[st.Remaining < 0.25]}[st.Remaining <= 0]
		var sli any
		if st.SLI != nil { // to three decimals at most, as the SLO page writes it
			sli = strconv.FormatFloat(math.Round(*st.SLI*1000)/1000, 'f', -1, 64)
		}
		left := series{name: "Budget left", tone: tone}
		for _, p := range st.Points {
			left.pts = append(left.pts, [2]float64{p.T, p.Remaining * 100})
		}
		out := []*elem{
			{kind: "stat", value: sli, o: map[string]any{"label": v.Name, "unit": "%", "sub": fmt.Sprintf("objective %s %% over %s", strconv.FormatFloat(v.Target, 'f', -1, 64), v.Window)}},
			{kind: "bar", value: max(0, min(100, st.Remaining*100)), o: map[string]any{"label": "Error budget left", "detail": fmtNum(st.Remaining*100, 1, "%"), "tone": tone}},
		}
		if len(left.pts) > 1 {
			out = append(out, &elem{kind: "chart", series: []series{left}, o: map[string]any{"type": "area", "unit": "%", "legend": "none", "annotations": false}})
		}
		if st.Problem != "" {
			out = append(out, &elem{kind: "text", o: map[string]any{"text": st.Problem, "tone": "bad", "size": "sm"}})
		}
		return out
	case "incidents":
		var list []struct {
			Title, Severity, Status string
			Start                   float64
		}
		json.Unmarshal(data, &list)
		e := &elem{kind: "table", o: map[string]any{"empty": "No open incidents"}, cols: []column{{key: "title", label: "Incident", digits: -1},
			{key: "severity", label: "Severity", digits: -1, typ: "badge"}, {key: "status", label: "Status", digits: -1}, {key: "start", label: "Since", digits: -1, typ: "time"}}}
		for _, it := range list {
			sev := map[string]string{"critical": "bad", "major": "warn"}[it.Severity]
			e.rows = append(e.rows, map[string]any{"title": it.Title, "severity": cell{it.Severity, cmp.Or(sev, "neutral")}, "status": it.Status, "start": it.Start})
		}
		return []*elem{e}
	case "oncall":
		var v struct {
			Schedules []struct {
				Name      string
				Now, Next *struct {
					User     string
					From, To time.Time
				}
			}
		}
		json.Unmarshal(data, &v)
		e := &elem{kind: "list", o: map[string]any{"empty": "No on-call schedules"}}
		for _, s := range v.Schedules {
			if want := optS(o, "schedule"); want != "" && s.Name != want {
				continue
			}
			it := map[string]any{"label": s.Name, "value": "nobody", "tone": "off"}
			if s.Now != nil {
				it["value"], it["tone"] = s.Now.User, "good"
			}
			if s.Next != nil {
				it["sub"] = "next: " + s.Next.User + " from " + s.Next.From.In(reportLoc).Format("Mon Jan 2 15:04")
			}
			e.rows = append(e.rows, it)
		}
		return []*elem{e}
	}
	return none("Not available")
}
