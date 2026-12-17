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
	"alertList": true, "divider": true, "empty": true, "row": true, "col": true, "grid": true, "tabs": true, "network": true, "script": true}

// containerElements hold more elements in "items"; a tab of tabs is one of them, named by its label. A script element's
// items are its fallback, drawn in reports (layout_custom.go).
var containerElements = map[string]bool{"row": true, "col": true, "grid": true, "tabs": true, "script": true}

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
		if name == "button" && optS(el, "action") == "" && optS(el, "form") == "" && optS(el, "remove") == "" {
			return fmt.Errorf("element %d: a button needs an action, a form or a table to delete from (remove)", i+1)
		}
		if items, ok := el["items"].([]any); ok && containerElements[name] {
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

// feedData for a module widget: its messages, oldest first, with their times when they say, its history, and its
// options and choices.
type modData struct {
	msgs    []any
	times   []int64 // ms, 0 when a message doesn't say
	hist    map[string][][2]float64
	keyed   map[string][]keyedPoints // a field's history split by the values of its table's history keys
	keyVals map[string][]string      // every value each history key had (/api/history with keys)
	from    int64
	to      int64
	logs    bool              // a log module: messages are lines
	opts    map[string]any    // its options and choices, by key (setOpts): opt.<key> in its layout
	decls   []WidgetOption    // the options and choices they are
	records map[string][]any  // its feed's rows of its module's records tables, by table: records:<table> in its layout
	recKeys map[string]string // each records table's key column, by table, for records:<table>/<key>: id when it doesn't say
	feed    string            // the widget's feed, for its logs elements' LogQL
	volume  map[string]any    // the log store's counts by level for its logs elements' queries, as /api/query/volume answers, by query
}

// keyedPoints are a field's points for one value of its history keys: key holds them by their fields
// (filesystems/mount), short by their columns (mount), for labels.
type keyedPoints struct {
	field string // as /api/history names it: used{"filesystems/mount":"/"}
	key   map[string]string
	short map[string]any
	pts   [][2]float64
}

// newModData is a widget's data from its feed's kept messages, oldest first, and its history as /api/history answers
// it (nil for none), with keys or without: the messages' times from their ts, time or t, a log module's lines in time
// order.
func newModData(msgs []any, history []byte, from, to int64, logs bool) *modData {
	md := &modData{from: from, to: to, logs: logs, hist: map[string][][2]float64{}, keyed: map[string][]keyedPoints{}, opts: map[string]any{}, records: map[string][]any{}, recKeys: map[string]string{}}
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
		Keys map[string][]string `json:"keys"`
	}
	if history != nil && json.Unmarshal(history, &h) == nil {
		keyed := map[string][][2]float64{}
		for _, p := range h.Points {
			for f, v := range p.V {
				switch {
				case len(v) == 0:
				case strings.Contains(f, "{"):
					keyed[f] = append(keyed[f], [2]float64{p.T * 1000, v[0]})
				default:
					md.hist[f] = append(md.hist[f], [2]float64{p.T * 1000, v[0]})
				}
			}
		}
		for _, f := range slices.Sorted(maps.Keys(keyed)) {
			name, key := pointField(f)
			short := map[string]any{}
			for k, v := range key {
				if _, col, ok := strings.Cut(k, "/"); ok {
					k = col
				}
				short[k] = v
			}
			md.keyed[name] = append(md.keyed[name], keyedPoints{f, key, short, keyed[f]})
		}
		md.keyVals = h.Keys
	}
	return md
}

// get reads a path: opt.<key> from the options and choices, records:<table> the feed's rows of that table
// (records:<table>/<key>.<path> into the row of that key: the shortest key before a dot that names one), anything
// else from the latest message.
func (md *modData) get(path string) (any, bool) {
	if rest, ok := strings.CutPrefix(path, "opt."); ok {
		return lookup(md.opts, strings.Split(rest, "."))
	}
	if s, ok := strings.CutPrefix(path, "records:"); ok {
		t, rest, one := strings.Cut(s, "/")
		rows, ok := md.records[t]
		switch {
		case !one && !ok:
			return nil, false
		case !one:
			return rows, true
		}
		col := cmp.Or(md.recKeys[t], "id")
		for end := 0; ; end++ { // the key ends at each dot in turn, then at the end
			if k := strings.IndexByte(rest[end:], '.'); k >= 0 {
				end += k
			} else {
				end = len(rest)
			}
			for _, r := range rows {
				if m, _ := r.(map[string]any); m[col] != nil && fmtRaw(m[col]) == rest[:end] {
					if end == len(rest) {
						return m, true
					}
					return lookup(m, strings.Split(rest[end+1:], "."))
				}
			}
			if end == len(rest) {
				return nil, false
			}
		}
	}
	return lookup(md.latest(), strings.Split(path, "."))
}

// feedMsgs are the kept messages a widget's feed shows, from every feed's (msgs): its own, or on a */ feed every
// machine's of the module, each with its machine as agent (a log line's agent label, but not the server's, as the log
// store labels them), by machine name backwards, so "rows": "*" lists them in name order (layout-data.js's feedMsgs).
func feedMsgs(msgs map[string][]any, feed string, logs bool) []any {
	if !strings.HasPrefix(feed, "*/") {
		return msgs[feed]
	}
	var out []any
	for _, f := range slices.Backward(slices.Sorted(maps.Keys(msgs))) {
		if !strings.HasSuffix(f, feed[1:]) {
			continue
		}
		src, _, _ := strings.Cut(f, "/")
		for _, x := range msgs[f] {
			if m, ok := x.(map[string]any); ok && !(logs && src == "server") {
				m = maps.Clone(m)
				if logs {
					labels, _ := m["labels"].(map[string]any)
					labels = maps.Clone(labels)
					if labels == nil {
						labels = map[string]any{}
					}
					labels["agent"], m["labels"] = src, labels
				} else {
					m["agent"] = src
				}
				x = m
			}
			out = append(out, x)
		}
	}
	return out
}

// widgetKind is the module's widget a card shows: the one it names, else the first.
func widgetKind(m *Manifest, kind string) *WidgetKind {
	i := slices.IndexFunc(m.Widgets, func(k WidgetKind) bool { return k.Name == kind })
	if i < 0 && len(m.Widgets) > 0 {
		i = 0
	}
	if i < 0 {
		return nil
	}
	return &m.Widgets[i]
}

// optItem is one entry of an option's list: its value and what it shows.
type optItem struct {
	value any
	text  string
}

// optList is what an option or choice offers: its fixed list, then the values from the data: in the latest message's
// array (each element's value path, shown by its text template), in the kept messages (from "*", sorted, so a list
// being picked from stays as it is), or those a history key has had, up to maxRowsPerTable.
func (md *modData) optList(d *WidgetOption) (out []optItem) {
	seen := map[string]bool{}
	for _, it := range d.Options {
		v, l, _ := optionItem(it)
		out = append(out, optItem{v, l})
		seen[fmtRaw(v)] = true
	}
	var list []any
	if key, ok := strings.CutPrefix(d.From, "history:"); ok {
		col := key[strings.Index(key, "/")+1:]
		for _, v := range md.keyVals[key] {
			list = append(list, map[string]any{col: v})
		}
		d = &WidgetOption{Value: col, Text: d.Text}
	} else if d.From == "*" { // the kept messages: the newest, past maxRowsPerTable of them
		list = slices.Clone(md.msgs)
		slices.Reverse(list)
	} else if d.From != "" {
		v, _ := md.get(d.From)
		list, _ = v.([]any)
	}
	for _, el := range list {
		v := el
		if d.Value != "" {
			v, _ = lookup(el, strings.Split(d.Value, "."))
		}
		if !scalar(v) || seen[fmtRaw(v)] || len(out) == maxRowsPerTable {
			continue
		}
		s := fmtRaw(v)
		seen[s] = true
		out = append(out, optItem{s, s})
		if d.Text != "" {
			out[len(out)-1].text = fillTpl(d.Text, el)
		}
	}
	if d.From == "*" {
		data := out[len(d.Options):]
		sort.SliceStable(data, func(i, j int) bool { return fmtRaw(data[i].value) < fmtRaw(data[j].value) })
	}
	return out
}

// setOpts works out the widget's options and choices from values (the card's options, a viewer's choices over them):
// one it can't have takes its default (for a list from the data, a value that's no longer there too), and without a
// default a list's first item, none of a multiple one, no number, empty text or off.
func (md *modData) setOpts(decls []WidgetOption, values map[string]any) {
	md.decls, md.opts = decls, map[string]any{}
	for i := range decls {
		d := &decls[i]
		var vals []string
		items := md.optList(d)
		for _, it := range items {
			vals = append(vals, fmtRaw(it.value))
		}
		v, ok := values[d.Key]
		switch {
		case ok && optionFits(d, v, vals):
		case d.Default != nil:
			v = d.Default
		case d.Multiple:
			v = []any{}
		case d.Type == "bool":
			v = false
		case d.Type == "text":
			v = ""
		case d.Type == "" && len(items) > 0:
			v = items[0].value
		default:
			v = nil
		}
		md.opts[d.Key] = v
	}
}

// optLabel is the label of value in the fixed list of the option at path (opt.<key>), or "".
func (md *modData) optLabel(path, value string) string {
	key, _ := strings.CutPrefix(path, "opt.")
	for i := range md.decls {
		if d := &md.decls[i]; d.Key == key && len(d.Options) > 0 {
			for _, it := range md.optList(d) {
				if fmtRaw(it.value) == value {
					return it.text
				}
			}
		}
	}
	return ""
}

var optRe = regexp.MustCompile(`\{opt\.([\w.@-]+)(?:\|(\w+))?\}`)

// withOpts is v with each {opt.key} (or {opt.key|format}) in its texts replaced by that option's value, as it is (a
// list's joined by ", ") or in that format, so an option can pick what a path reads ("gpus.{opt.gpu}.busy") as well as
// what a text says. A missing one is —.
func (md *modData) withOpts(v any) any {
	switch x := v.(type) {
	case string:
		if !strings.Contains(x, "{opt.") {
			return x
		}
		return optRe.ReplaceAllStringFunc(x, func(m string) string {
			sub := optRe.FindStringSubmatch(m)
			o, ok := lookup(md.opts, strings.Split(sub[1], "."))
			list, isList := o.([]any)
			switch {
			case !ok || o == nil:
				return "—"
			case sub[2] != "":
				return formatAs(o, sub[2])
			case isList:
				parts := make([]string, len(list))
				for i, it := range list {
					parts[i] = fmtRaw(it)
				}
				return strings.Join(parts, ", ")
			}
			return fmtRaw(o)
		})
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = md.withOpts(x[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[k] = md.withOpts(y)
		}
		return out
	}
	return v
}

// shows says whether an element is drawn by its "when": a path whose value is there (not missing, null, empty text,
// an empty object or false), or {path: value} or {path: [values]}, each path's value being one of those (a list's
// having one).
func (md *modData) shows(when any) bool {
	switch w := when.(type) {
	case string:
		v, found := md.get(w)
		s, isS := v.(string)
		m, isM := v.(map[string]any)
		return found && v != nil && v != false && !(isS && s == "") && !(isM && len(m) == 0)
	case map[string]any:
		for path, want := range w {
			if v, _ := md.get(path); !wanted(v, want) {
				return false
			}
		}
	}
	return true
}

// wanted says whether v is what a when or a where asks of it: a value, or one of a list of them (a list v having
// one), or with {"not": …} none of those.
func wanted(v, want any) bool {
	if m, ok := want.(map[string]any); ok {
		if not, ok := m["not"]; ok {
			return !wanted(v, not)
		}
		if p, ok := m["ports"]; ok {
			return inPorts(v, p)
		}
	}
	wants, ok := want.([]any)
	if !ok {
		wants = []any{want}
	}
	vals, ok := v.([]any)
	if !ok {
		vals = []any{v}
	}
	return slices.ContainsFunc(vals, func(x any) bool {
		return slices.ContainsFunc(wants, func(y any) bool { return fmtRaw(x) == fmtRaw(y) })
	})
}

// inPorts says whether v (a number, or a list having one) is in spec, port numbers and ranges like "22, 80, 8000-8100";
// an empty spec, or an option without a value, lets everything through. The same as layout-data.js's inPorts.
func inPorts(v, spec any) bool {
	if !isSet(spec) || strings.TrimSpace(fmtRaw(spec)) == "" {
		return true
	}
	vals, ok := v.([]any)
	if !ok {
		vals = []any{v}
	}
	for _, x := range vals {
		n, ok := toNum(x)
		if !ok {
			continue
		}
		for _, part := range strings.Split(fmtRaw(spec), ",") {
			lo, hi, isRange := strings.Cut(strings.TrimSpace(part), "-")
			if !isRange {
				hi = lo
			}
			a, err1 := strconv.ParseFloat(strings.TrimSpace(lo), 64)
			b, err2 := strconv.ParseFloat(strings.TrimSpace(hi), 64)
			if err1 == nil && err2 == nil && n >= a && n <= b {
				return true
			}
		}
	}
	return false
}

// keyOf is the field of a history key named by its column in a where or each, for the field it splits: mount of
// filesystems/used is filesystems/mount.
func keyOf(field, col string) string {
	if t, _, ok := strings.Cut(field, "/"); ok {
		return t + "/" + col
	}
	return col
}

// matches says whether kp is the points of the key values in where: {column: value}.
func (kp keyedPoints) matches(field string, where map[string]any) bool {
	for col, want := range where {
		if v, ok := kp.key[keyOf(field, col)]; !ok || v != fmtRaw(want) {
			return false
		}
	}
	return true
}

// pointsOf is a field's points over the range: of the key values in where, or over all of them (over).
func (md *modData) pointsOf(field string, where any) [][2]float64 {
	w, _ := where.(map[string]any)
	if len(w) == 0 {
		return md.over(field)
	}
	for _, kp := range md.keyed[field] {
		if kp.matches(field, w) {
			return kp.pts
		}
	}
	return nil
}

// eachOf are a field's points for each value of the key named by its column, among those of where, by that value.
func (md *modData) eachOf(field, col string, where any) []keyedPoints {
	w, _ := where.(map[string]any)
	var out []keyedPoints
	for _, kp := range md.keyed[field] {
		if _, ok := kp.key[keyOf(field, col)]; ok && kp.matches(field, w) {
			out = append(out, kp)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].key[keyOf(field, col)] < out[j].key[keyOf(field, col)] })
	return out
}

// maxSeries is how many series a chart draws: it says how many more it left out.
const maxSeries = 32

// seriesSpecs are a chart's series: keys, or objects, the series option being one of them too, where one with "keys"
// (a path to a list, like opt.metrics) stands for a series of each key in it, labeled by its "labels", else by the
// option's list.
func (md *modData) seriesSpecs(spec map[string]any) []map[string]any {
	list, _ := spec["series"].([]any)
	if m, ok := spec["series"].(map[string]any); ok {
		list = []any{m}
	}
	var out []map[string]any
	for _, s := range list {
		switch x := s.(type) {
		case string:
			out = append(out, map[string]any{"key": x})
		case map[string]any:
			path, ok := x["keys"].(string)
			if !ok {
				out = append(out, x)
				break
			}
			v, _ := md.get(path)
			keys, _ := v.([]any)
			labels, _ := x["labels"].(map[string]any)
			for _, k := range keys {
				sp := maps.Clone(x)
				delete(sp, "keys")
				delete(sp, "labels")
				key := fmtRaw(k)
				sp["key"], sp["label"] = key, cmp.Or(optS(labels, key), md.optLabel(path, key), key)
				out = append(out, sp)
			}
		}
	}
	return out
}

// historyKeys are the history keys a layout splits the history by (a series' or an element's where and each, a list
// from history:), and the fields it reads so: what to ask /api/history with keys for.
func (md *modData) historyKeys(layout []map[string]any) (keys, fields []string) {
	keys, fields = []string{}, []string{}
	add := func(list *[]string, s string) {
		if s != "" && !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	split := func(sp map[string]any) {
		field, where := optS(sp, "key"), sp["where"]
		if field == "" {
			field = optS(sp, "value")
		}
		w, _ := where.(map[string]any)
		for _, col := range slices.Sorted(maps.Keys(w)) {
			add(&keys, keyOf(field, col))
		}
		if each := optS(sp, "each"); each != "" {
			add(&keys, keyOf(field, each))
		}
		if len(w) > 0 || optS(sp, "each") != "" {
			add(&fields, field)
		}
	}
	for _, d := range md.decls {
		if key, ok := strings.CutPrefix(d.From, "history:"); ok {
			add(&keys, key)
		}
	}
	walkLayout(layout, "", func(_ string, el map[string]any) bool {
		el, _ = md.withOpts(el).(map[string]any)
		switch optS(el, "element") {
		case "chart":
			if optS(el, "rows") == "" {
				for _, sp := range md.seriesSpecs(el) {
					split(sp)
				}
			}
		case "sparkline", "statusHistory", "histogram":
			split(el)
		}
		return true
	})
	return keys, fields
}

func (m *modData) latest() any {
	if len(m.msgs) == 0 {
		return nil
	}
	return m.msgs[len(m.msgs)-1]
}

var tplRe = regexp.MustCompile(`\{([\w.@—-]+)(?:\|(\w+))?\}`) // — where a missing option was: that path is missing too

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

// formatAs writes a value in one of a layout's formats: decimals, bytes, kb, duration, time, day, upper, series or join.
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
	case "join": // a list as text: 1.1.1.1, 8.8.8.8
		l, ok := v.([]any)
		if !ok {
			break
		}
		if len(l) == 0 {
			return "—"
		}
		parts := make([]string, len(l))
		for i, x := range l {
			parts[i] = fmtVal(x, -1, "")
		}
		return strings.Join(parts, ", ")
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
	s := make(map[string]any, len(spec))
	for k, v := range spec { // the options in: the items get theirs as they're built
		if s[k] = v; k != "items" {
			s[k] = md.withOpts(v)
		}
	}
	spec = s
	if !md.shows(spec["when"]) {
		return nil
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
		e.value, _ = md.get(path)
	}
	// map and tones: a value's text and tone
	given := e.value // the text is the value's (an indicator's becomes its tone below), else its tone's
	pick := func(m any) (string, bool) { return mapped(m, given) }
	tone, toned := pick(spec["tones"])
	if toned {
		e.o["tone"] = tone
		if kind == "indicator" {
			e.value = tone
		}
	}
	t, ok := pick(spec["map"])
	if !ok && kind == "indicator" && toned {
		t, ok = mapped(spec["map"], tone)
	}
	if ok {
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
	case "row", "col", "grid", "tabs", "script":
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
			v, _ := md.get(optS(m, "value"))
			e.rows = append(e.rows, map[string]any{"label": fillTpl(optS(m, "label"), msg), "value": v, "tone": optS(m, "tone")})
		}
	case "chart":
		md.chart(e, spec)
	case "sparkline":
		e.series = []series{{pts: md.pointsOf(path, spec["where"])}}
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
			for _, p := range md.pointsOf(path, spec["where"]) {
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
		for _, p := range md.pointsOf(path, spec["where"]) {
			e.buckets = append(e.buckets, p[0])
			r.values = append(r.values, p[1])
		}
		if len(r.values) > 0 {
			e.sh = []shRow{r}
		}
	case "worldMap":
		if optS(spec, "rows") != "" {
			md.mapRows(e, spec)
			break
		}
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
				p := mapPoint{lat: optOr(m, "lat", math.NaN()), lon: optOr(m, "lon", math.NaN()), value: optOr(m, "value", 0), label: optS(m, "label"), set: optS(m, "set")}
				if c, ok := countryCenter(optS(m, "at")); ok && math.IsNaN(p.lat) {
					p.lat, p.lon = c.lat, c.lon
				}
				if !math.IsNaN(p.lat) && !math.IsNaN(p.lon) {
					e.points = append(e.points, p)
				}
			}
		}
	case "flame":
		if optS(spec, "rows") != "" { // a tree in a row, like a records table's: the first row where lets through, its value path
			e.value = nil
			if rows := md.rows(spec); len(rows) > 0 && path != "" {
				e.value, _ = lookup(rows[0], strings.Split(path, "."))
			}
		}
		if b, err := json.Marshal(e.value); err == nil {
			json.Unmarshal(b, &e.flame)
		}
	case "logs":
		md.logsElem(e, spec)
	case "network":
		e.net = md.graph(spec)
	}
	return e
}

// mapRows is a world map of rows, like a firewall's traffic by place and port: those its where lets through, each
// row's "value" key (default value) summed by place: by its "region" key's country code when it has one, else as
// points by lat and lon, rounded to an "area" grid of that many degrees when it has one. As layout-data.js's mapRows.
func (md *modData) mapRows(e *elem, spec map[string]any) {
	vk, region, area, sk := cmp.Or(optS(spec, "value"), "value"), optS(spec, "region"), optOr(spec, "area", 0.0), optS(spec, "set")
	e.value = nil
	type at struct {
		lat, lon float64
		set      string // each set its own points, even at one place
	}
	sums, labels, order := map[at]float64{}, map[at]string{}, []at{}
	for _, r := range md.rows(spec) {
		m, _ := r.(map[string]any)
		n, ok := toNum(m[vk])
		if !ok {
			continue
		}
		if region != "" {
			if c := optS(m, region); c != "" {
				if e.regions == nil {
					e.regions = map[string]float64{}
				}
				e.regions[c] += n
			}
			continue
		}
		p := at{optOr(m, "lat", math.NaN()), optOr(m, "lon", math.NaN()), ""}
		if math.IsNaN(p.lat) || math.IsNaN(p.lon) {
			continue
		}
		if area > 0 {
			p = at{math.Floor(p.lat/area)*area + area/2, math.Floor(p.lon/area)*area + area/2, ""}
		}
		if sk != "" {
			p.set = optS(m, sk)
		}
		if _, seen := sums[p]; !seen {
			order = append(order, p)
			labels[p] = optS(m, "label")
		}
		sums[p] += n
	}
	for _, p := range order {
		e.points = append(e.points, mapPoint{lat: p.lat, lon: p.lon, value: sums[p], label: labels[p], set: p.set})
	}
}

// rows are a table's or list's rows: the array at its "rows" path, or with "*" the kept messages, newest first,
// only the newest of each value of its "unique" path when it has one (like each query's latest value).
func (md *modData) rows(spec map[string]any) []any {
	var out []any
	if optS(spec, "rows") != "*" {
		out = md.array(spec["rows"])
	} else {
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
	}
	w, _ := spec["where"].(map[string]any) // then the rows it lets through: each path's value what it asks, but for an empty one (an option without a value)
	if len(w) == 0 {
		return out
	}
	return slices.DeleteFunc(slices.Clone(out), func(r any) bool {
		for p, want := range w {
			if v, _ := lookup(r, strings.Split(p, ".")); isSet(want) && !wanted(v, want) {
				return true
			}
		}
		return false
	})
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
	v, _ := md.get(s)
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
	specs := md.seriesSpecs(spec)
	if rows := md.array(spec["rows"]); len(rows) > 0 { // rows in the message, like a forecast: x and a value per key
		xk := cmp.Or(optS(spec, "x"), "x")
		for i, r := range rows {
			xv, _ := lookup(r, strings.Split(xk, "."))
			e.labels = append(e.labels, formatAs(xv, optS(spec, "xFormat")))
			for j, sp := range specs {
				if len(e.series) <= j {
					e.series = append(e.series, series{name: cmp.Or(optS(sp, "label"), optS(sp, "key")), tone: optS(sp, "tone"), unit: optS(sp, "unit"), axis: optS(sp, "axis")})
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
	_, one := spec["series"].(map[string]any)
	if list, _ := spec["series"].([]any); len(list) == 0 && !one { // every field of the history (not when keys picked none)
		for _, k := range slices.Sorted(maps.Keys(md.hist)) {
			specs = append(specs, map[string]any{"key": k})
		}
	}
	for _, sp := range specs {
		key, each := optS(sp, "key"), optS(sp, "each")
		s := series{name: cmp.Or(optS(sp, "label"), key), tone: optS(sp, "tone"), unit: optS(sp, "unit"), axis: optS(sp, "axis")}
		if each == "" {
			s.pts = md.pointsOf(key, sp["where"])
			e.series = append(e.series, s)
			continue
		}
		for _, kp := range md.eachOf(key, each, sp["where"]) { // a series of each value of the key, labeled by them
			s.name, s.pts = fillTpl(cmp.Or(optS(sp, "label"), "{"+each+"}"), kp.short), kp.pts
			e.series = append(e.series, s)
		}
	}
	if n := len(e.series) - maxSeries; n > 0 {
		e.series, e.o["cut"] = e.series[:maxSeries], float64(n)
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
	var buttons []string // the keys of columns of buttons, which are for screens
	for i, c := range cols {
		m, _ := c.(map[string]any)
		col := column{key: cmp.Or(optS(m, "key"), "c"+strconv.Itoa(i)), label: optS(m, "key"), unit: optS(m, "unit"), typ: optS(m, "type"), digits: -1}
		if l, ok := m["label"].(string); ok { // "": no header
			col.label = l
		}
		if d, ok := optF(m, "digits"); ok {
			col.digits = int(d)
		}
		if _, ok := m["buttons"].([]any); ok {
			buttons = append(buttons, col.key)
		}
		e.cols = append(e.cols, col)
		if p := optS(m, "value"); p != "" {
			parallel = max(parallel, len(md.array(p)))
		}
	}
	if len(cols) == 0 { // every row's keys, sorted: a records row leaves out its empty columns
		keys := map[string]bool{}
		for _, r := range rows {
			m, _ := r.(map[string]any)
			for k := range m {
				keys[k] = true
			}
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			e.cols = append(e.cols, column{key: k, label: k, digits: -1})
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
				if t, ok := mapped(m["tones"], v); ok && row[c.key] != nil { // its tone by its value, kept by the text it shows
					if e.cols[i].tones == nil {
						e.cols[i].tones = map[string]string{}
					}
					e.cols[i].tones[fmtVal(row[c.key], c.digits, c.unit)] = t
				}
			}
			e.rows = append(e.rows, row)
		}
	}
	e.cols = slices.DeleteFunc(e.cols, func(c column) bool { return slices.Contains(buttons, c.key) })
	for _, r := range e.rows {
		for _, k := range buttons {
			delete(r, k)
		}
	}
	for i, c := range e.cols { // numbers are right-aligned, as ui.table does
		if !c.right && len(e.rows) > 0 {
			_, isNum := e.rows[0][c.key].(float64)
			e.cols[i].right = isNum
		}
	}
}

// logLevels are what a log line's level counts as in a logs element, and logRanks those it filters and counts by,
// lowest first: a line of any other level (notice, unknown, none) counts as info.
var (
	logLevels  = map[string]string{"critical": "error", "error": "error", "warn": "warn", "warning": "warn", "info": "info", "debug": "debug", "trace": "debug"}
	logRanks   = []string{"debug", "info", "warn", "error"}
	logCounts  = [][3]string{{"error", "Errors", "bad"}, {"warn", "Warnings", "warn"}, {"info", "Info", "accent"}, {"debug", "Debug", "neutral"}}
	logLabelRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

const countBars = 60 // a logs element's counts: this many bars over the range at most

func logRank(lv any) int {
	s, _ := lv.(string)
	if i := slices.Index(logRanks, logLevels[strings.ToLower(s)]); i >= 0 {
		return i
	}
	return 1
}

// logFilter is what a logs element lets through (layout-data.js's logFilter): where (label → the value it must
// have, sorted), level (the lowest shown), search (text the line holds, in any case), the newest limit of them.
type logFilter struct {
	where         [][2]string
	level, search string
	limit         int
}

// isSet says whether an option's value is there: an option with no value yet writes —.
func isSet(v any) bool {
	if s, ok := v.(string); ok {
		return s != "" && s != "—"
	}
	return v != nil
}

func newLogFilter(spec map[string]any) logFilter {
	var f logFilter
	w, _ := spec["where"].(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(w)) {
		if isSet(w[k]) {
			f.where = append(f.where, [2]string{k, fmtRaw(w[k])})
		}
	}
	if lv := optS(spec, "level"); slices.Contains(logRanks, lv) {
		f.level = lv
	}
	if isSet(spec["search"]) {
		f.search = fmtRaw(spec["search"])
	}
	if n, ok := toNum(spec["limit"]); ok && n >= 1 {
		f.limit = int(n)
	}
	return f
}

// logQuery is the LogQL of a logs element's lines in the log store: the feed's (a */ feed's: its module's), with its
// filter's labels, levels and search, as layout-data.js's logQuery writes it.
func logQuery(feed string, f logFilter) string {
	src, name, ok := strings.Cut(feed, "/")
	if feed == "" || !ok {
		return ""
	}
	q := func(s string) string { return jsonText(s) }
	m := []string{"feed=" + q(feed)}
	if src == "*" {
		m[0] = "module=" + q(name)
	}
	for _, kv := range f.where {
		if logLabelRe.MatchString(kv[0]) {
			m = append(m, kv[0]+"="+q(kv[1]))
		}
	}
	switch f.level {
	case "error":
		m = append(m, `level=~"critical|error"`)
	case "warn":
		m = append(m, `level=~"critical|error|warn"`)
	case "info":
		m = append(m, `level!~"debug|trace"`)
	}
	out := "{" + strings.Join(m, ", ") + "}"
	if f.search != "" {
		out += " |~ " + q("(?i)"+regexp.QuoteMeta(f.search))
	}
	return out
}

// countSteps are a logs element's bars over the range: their length in ms (whole seconds, as the log store counts)
// and how many.
func (md *modData) countSteps() (step int64, n int) {
	step = max(1000, int64(math.Ceil(float64(md.to-md.from)/countBars/1000))*1000)
	if md.to > md.from {
		n = int((md.to - md.from + step - 1) / step)
	}
	return step, n
}

// logsElem fills a logs element (layout-data.js's logsElem): its lines, a log module's kept lines ({ ts, line, level,
// labels }) oldest first as its filter lets them through, each with its source (the labels named that it has, "a|b"
// the first of those), and its counts by level over the range in e.series, from the log store's (md.volume) or its
// lines'. Its style is lines, counts or both.
func (md *modData) logsElem(e *elem, spec map[string]any) {
	f := newLogFilter(spec)
	style := optS(spec, "style")
	if style != "counts" && style != "both" {
		style = "lines"
	}
	var srcs [][]string
	list, isList := spec["source"].([]any)
	if !isList {
		list = []any{spec["source"]}
	}
	for _, x := range list {
		if s := optS(map[string]any{"s": x}, "s"); s != "" {
			srcs = append(srcs, strings.Split(s, "|"))
		}
	}
	type line struct {
		repLine
		rank   int
		labels map[string]any
	}
	var all []line
	for i, m := range md.msgs {
		obj, _ := m.(map[string]any)
		if obj != nil && obj["line"] == nil { // not a line: a receiver's counts, kept beside its lines
			continue
		}
		text := fmtRaw(cmp.Or(obj["line"], any("")))
		if obj == nil {
			text = jsonText(m)
		}
		labels, _ := obj["labels"].(map[string]any)
		l := line{repLine{t: md.times[i], hasT: md.times[i] > 0, text: text}, logRank(obj["level"]), labels}
		if lv, ok := obj["level"].(string); ok {
			l.level, l.hasLvl = logLevels[strings.ToLower(lv)], true
		}
		var parts []string
		for _, alt := range srcs {
			for _, k := range alt {
				if v := labels[k]; v != nil && fmtRaw(v) != "" {
					parts = append(parts, fmtRaw(v))
					break
				}
			}
		}
		l.src = strings.Join(parts, " ")
		all = append(all, l)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].t < all[j].t })
	want, minRank := strings.ToLower(f.search), slices.Index(logRanks, f.level)
	var lines []line
	for _, l := range all {
		ok := l.rank >= minRank && (want == "" || strings.Contains(strings.ToLower(l.text), want))
		for _, kv := range f.where {
			ok = ok && fmtRaw(cmp.Or(l.labels[kv[0]], any(""))) == kv[1]
		}
		if ok {
			lines = append(lines, l)
		}
	}
	e.o["style"] = style
	e.o["query"] = ""
	if md.feed != "" {
		e.o["query"] = logQuery(md.feed, f)
	}
	delete(e.o, "search")
	if f.search != "" {
		e.o["search"] = f.search
	}
	if style != "counts" {
		first := 0
		if f.limit > 0 {
			first = max(0, len(lines)-f.limit)
		}
		for _, l := range lines[first:] {
			e.lines = append(e.lines, l.repLine)
		}
	}
	if style == "lines" {
		return
	}
	step, n := md.countSteps()
	by := make([][]float64, len(logCounts))
	for i := range by {
		by[i] = make([]float64, n)
	}
	add := func(rank int, k int, v float64) {
		if k >= 1 && k <= n {
			by[3-rank][k-1] += v
		}
	}
	if vol, ok := md.volume[optS(e.o, "query")].(map[string]any); ok && vol["kind"] == "series" { // the store's, with no series when it counted none
		list, _ := vol["series"].([]any)
		for _, s := range list {
			sm, _ := s.(map[string]any)
			labels, _ := sm["labels"].(map[string]any)
			pts, _ := sm["points"].([]any)
			for _, p := range pts {
				pm, _ := p.(map[string]any)
				t, v := optOr(pm, "t", math.NaN()), optOr(pm, "v", 0)
				if !math.IsNaN(t) {
					add(logRank(labels["level"]), int(math.Round((t/1e6-float64(md.from))/float64(step))), v)
				}
			}
		}
	} else {
		for _, l := range lines {
			if l.t != 0 {
				add(l.rank, int(math.Ceil(float64(l.t-md.from)/float64(step))), 1)
			}
		}
	}
	for i, c := range logCounts {
		if !slices.ContainsFunc(by[i], func(v float64) bool { return v > 0 }) {
			continue
		}
		s := series{name: c[1], tone: c[2], labels: map[string]string{"level": c[0]}}
		for k, v := range by[i] {
			s.pts = append(s.pts, [2]float64{float64(md.from + int64(k+1)*step), v})
		}
		e.series = append(e.series, s)
	}
}

// fallbackElems is what a module without a layout shows: its kept lines for a log module, else its latest message
// as a table of its keys, nested ones as paths.
func fallbackElems(md *modData) []*elem {
	if md.logs {
		e := &elem{kind: "logs", o: map[string]any{}}
		md.logsElem(e, map[string]any{})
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
