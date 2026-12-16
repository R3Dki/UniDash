package unidash

// unidash module check: a module checked without running it, by the rules the server loads it with (Manifest.check
// and loadModule share checkModule) plus an author's: unknown keys, texts and sizes the server cuts, layout options
// and paths, run's #! line and the files it names, widget.js's exports, and module.sig. Errors from the server's
// rules stop a module loading; the author's errors fail module check, not the server.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// An issue is one problem module check finds: where (a file of the module, and a key in it like settings[2].role),
// what, and whether it's only a warning.
type issue struct {
	File, Key, Msg string
	Warn           bool
}

func (i issue) Error() string {
	if i.Key == "" {
		return i.File + ": " + i.Msg
	}
	return i.File + ": " + i.Key + ": " + i.Msg
}

// line is the issue as module check prints it, its file under dir.
func (i issue) line(dir string) string {
	level := "error"
	if i.Warn {
		level = "warning"
	}
	at := filepath.Join(dir, i.File)
	if i.Key != "" {
		at += ": " + i.Key
	}
	return at + ": " + level + ": " + i.Msg
}

// manifestErrors are check's errors as issues of module.json.
func manifestErrors(err error) (out []issue) {
	if err == nil {
		return nil
	}
	list := []error{err}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		list = j.Unwrap()
	}
	for _, e := range list {
		var me *manifestError
		if errors.As(e, &me) {
			out = append(out, issue{File: "module.json", Key: me.key, Msg: me.msg})
		} else {
			out = append(out, issue{File: "module.json", Msg: e.Error()})
		}
	}
	return out
}

// checkModule checks the module in dir: the server's rules, and with author the rest. m is nil when module.json
// can't be read as a manifest at all.
func checkModule(dir string, author bool) (*Module, []issue) {
	m := &Module{ID: filepath.Base(dir), Dir: dir}
	b, err := os.ReadFile(filepath.Join(dir, "module.json"))
	if err != nil {
		return nil, []issue{{File: "module.json", Msg: "can't be read: " + strings.TrimPrefix(err.Error(), "open "+filepath.Join(dir, "module.json")+": ")}}
	}
	if err := json.Unmarshal(b, &m.Manifest); err != nil {
		is := issue{File: "module.json", Msg: err.Error()}
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			is.Key, is.Msg = te.Field, fmt.Sprintf("must be %s, not a JSON %s", jsonKind(te.Type), te.Value)
		}
		return nil, []issue{is}
	}
	var orig Manifest // as written, before check fills in defaults
	json.Unmarshal(b, &orig)
	m.Blocked = ""
	out := manifestErrors(m.check(m.ID))
	if st, err := os.Stat(filepath.Join(dir, "run")); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
		out = append(out, issue{File: "run", Msg: "is missing or not executable (chmod +x run)"})
	}
	_, err = os.Stat(filepath.Join(dir, "widget.js"))
	m.Widget = err == nil
	_, err = os.Stat(filepath.Join(dir, "elements.js"))
	m.ElementsJS = err == nil
	if author && orig.API <= manifestAPI {
		out = append(out, authorIssues(m, &orig, b)...)
	}
	return m, out
}

// jsonKind names a Go type as JSON calls it, for type errors.
func jsonKind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "a string"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int64, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "a list"
	}
	return "an object"
}

// authorIssues are the checks for authors on top of the server's.
func authorIssues(m *Module, orig *Manifest, raw []byte) (out []issue) {
	add := func(warn bool, file, key, format string, a ...any) {
		out = append(out, issue{File: file, Key: key, Msg: fmt.Sprintf(format, a...), Warn: warn})
	}
	if orig.API == 0 {
		add(true, "module.json", "api", `add "api": %d: without it, module.json is read as the format before versions`, manifestAPI)
	}
	unknownKeys(raw, reflect.TypeOf(Manifest{}), "", func(key string) {
		add(orig.API == 0, "module.json", key, "isn't a key module.json has: a typo?")
	})
	var defs struct {
		Elements map[string]json.RawMessage `json:"elements"`
	}
	json.Unmarshal(raw, &defs)
	for _, name := range slices.Sorted(maps.Keys(defs.Elements)) {
		unknownKeys(defs.Elements[name], reflect.TypeOf(ElementDef{}), "elements."+name+".", func(key string) {
			add(false, "module.json", key, "isn't a key a custom element has: a typo?")
		})
	}
	if orig.Version == "" {
		add(true, "module.json", "version", "give it a version, and raise it with every change: installs and roll-outs compare them")
	}
	if orig.Capabilities == nil {
		add(true, "module.json", "capabilities", "say what it does (read, network, power, control, shell, remote-desktop): without them it counts as %s", m.Capabilities[0])
	}
	clipped(orig, &m.Manifest, func(key, format string, a ...any) { add(true, "module.json", key, format, a...) })
	for i, s := range orig.Settings {
		if s.Hint == "" && !s.Required {
			add(true, "module.json", fmt.Sprintf("settings[%d].hint", i), "say what an empty %s means", s.Key)
		}
	}
	// layouts: "report" is the old name of "layout"
	name := func(l, r []map[string]any) string {
		if len(l) == 0 && len(r) > 0 {
			return "report"
		}
		return "layout"
	}
	oldName := func(key string, l, r []map[string]any) {
		switch {
		case len(l) > 0 && len(r) > 0:
			add(true, "module.json", key+"report", "both layout and report are given: report, the old name of layout, is ignored")
		case len(r) > 0 && orig.API >= 1:
			add(true, "module.json", key+"report", "call it layout: report is its old name")
		}
	}
	oldName("", orig.Layout, orig.Report)
	decls := slices.Concat(m.Options, m.Choices) // the module's layout draws the widgets without their own
	for _, k := range m.Widgets {
		if len(k.Layout) == 0 {
			decls = slices.Concat(decls, k.Options, k.Choices)
		}
	}
	layoutIssues(m.Layout, name(orig.Layout, orig.Report), &m.Manifest, decls, add)
	for i, k := range m.Widgets {
		key := fmt.Sprintf("widgets[%d].", i)
		if i < len(orig.Widgets) {
			oldName(key, orig.Widgets[i].Layout, orig.Widgets[i].Report)
			layoutIssues(k.Layout, key+name(orig.Widgets[i].Layout, orig.Widgets[i].Report), &m.Manifest, slices.Concat(k.Options, k.Choices), add)
		}
	}
	widgetIssues(m, add)
	elementsIssues(m, raw, add)
	runIssues(m, add)
	for _, p := range m.missing() {
		add(true, "module.json", "requires", "%s isn't on this machine's PATH: here the module would be blocked", p)
	}
	if _, err := os.Stat(filepath.Join(m.Dir, sigFile)); err == nil {
		if _, err := checkSig(m); err != nil {
			add(false, sigFile, "", "%s", strings.TrimPrefix(err.Error(), sigFile+": "))
		}
	}
	return out
}

// loadedKeys are Manifest fields UniDash sets when loading a module, not keys of module.json.
var loadedKeys = map[string]bool{"widget": true, "elementsJS": true, "blocked": true}

// unknownKeys calls bad with the path of every key of the JSON object raw that t, a struct, doesn't have, also in
// the objects and lists of objects its fields hold.
func unknownKeys(raw []byte, t reflect.Type, at string, bad func(key string)) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return
	}
	fields := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			fields[name] = f.Type
		}
	}
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		ft, ok := fields[k]
		if !ok || at == "" && loadedKeys[k] {
			bad(at + k)
			continue
		}
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case ft.Kind() == reflect.Struct:
			unknownKeys(obj[k], ft, at+k+".", bad)
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			var list []json.RawMessage
			json.Unmarshal(obj[k], &list)
			for i, it := range list {
				unknownKeys(it, ft.Elem(), fmt.Sprintf("%s%s[%d].", at, k, i), bad)
			}
		}
	}
}

// clipped warns about what check cuts or replaces without failing: texts over their limit, sizes off the grid, keep
// and interval out of range.
func clipped(orig, m *Manifest, warn func(key, format string, a ...any)) {
	long := func(key, s string, n int) {
		if len(s) > n {
			warn(key, "longer than %d bytes: it's cut there", n)
		}
	}
	long("name", orig.Name, 100)
	long("version", orig.Version, 50)
	long("description", orig.Description, 500)
	size := func(key string, was, is [2]int) {
		if was != [2]int{} && was != is {
			warn(key, "%v is off the grid (1 to 12 columns, 1 to 50 rows) or under the minimum: it's %v", was, is)
		}
	}
	size("size", orig.Size, m.Size)
	for i, k := range orig.Widgets {
		key := fmt.Sprintf("widgets[%d].", i)
		long(key+"label", k.Label, 100)
		long(key+"description", k.Description, 300)
		if i < len(m.Widgets) {
			size(key+"size", k.Size, m.Widgets[i].Size)
		}
	}
	for i, s := range orig.Settings {
		long(fmt.Sprintf("settings[%d].label", i), s.Label, 100)
		long(fmt.Sprintf("settings[%d].hint", i), s.Hint, 500)
	}
	for i, a := range orig.Actions {
		long(fmt.Sprintf("actions[%d].label", i), a.Label, 50)
	}
	if orig.Keep > 100_000 || orig.Keep < 0 {
		warn("keep", "is 1 to 100000: it's %d", m.Keep)
	}
	if orig.Interval < 0 {
		warn("interval", "can't be negative: it's 0, so a script that exits is started again after 5 seconds")
	}
}

// layoutOptions are the options layout elements take, as the report renderer (report_draw.go, report_module.go)
// and the browser's ui-layout.js and ui.js read them; any other is likely a typo.
var layoutOptions = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`element value label text detail sub unit empty title when map tones tone items rows
		unique columns item parts series type stacked min max zones warn bad curve legend labels labelFormat x xFormat
		source n height size muted format digits decimals align color colors gradient log mono striped weight axis
		rightUnit states marks annotations buckets pointColor start end from to schedule at lat lon key name icon trend
		steps values gap style action args confirm options placeholder arg kind small where feed nodes links positions view
		node link nodeStats linkStats nodeFields linkFields flow edit layout group form remove copy buttons level search limit icicle
		layer particles region area credit creditLink params`) {
		layoutOptions[k] = true
	}
}

var (
	layoutPathRe = regexp.MustCompile(`^[^.\s{}|]+(\.[^.\s{}|]+)*$`)
	historyElems = map[string]bool{"sparkline": true, "statusHistory": true}
)

// walkLayout calls fn with each element of a layout and its key (layout[2], layout[0].items[1]), also those inside
// rows, columns and grids unless fn returns false.
func walkLayout(list []map[string]any, key string, fn func(key string, el map[string]any) bool) {
	for i, el := range list {
		k := fmt.Sprintf("%s[%d]", key, i)
		if !fn(k, el) {
			continue
		}
		items, _ := el["items"].([]any)
		var kids []map[string]any
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				kids = append(kids, m)
			}
		}
		if containerElements[optS(el, "element")] {
			walkLayout(kids, k+".items", fn)
		}
	}
}

// layoutRefs calls fn with each path an element reads: rows is "" for a path into a message, else the path of the
// array of objects it's in; hist says it's drawn from the history. Paths into the options (opt.<key>), and those an
// option picks ("gpus.{opt.gpu}.busy"), are left out: optRefs checks them.
func layoutRefs(el map[string]any, report func(path, rows string, hist bool)) {
	fn := func(path, rows string, hist bool) {
		if !strings.HasPrefix(path, "opt.") && !strings.Contains(path, "{opt.") && !strings.Contains(rows, "{opt.") {
			report(path, rows, hist)
		}
	}
	name, rows := optS(el, "element"), optS(el, "rows")
	if w, ok := el["when"].(map[string]any); ok {
		for _, p := range slices.Sorted(maps.Keys(w)) {
			if w[p] != nil { // {"agent": null} asks for a value that isn't there
				fn(p, "", false)
			}
		}
	}
	tpl := func(s, rows string) {
		for _, m := range tplRe.FindAllStringSubmatch(s, -1) {
			fn(m[1], rows, false)
		}
	}
	each := func(k string, f func(m map[string]any)) {
		list, _ := el[k].([]any)
		for _, it := range list {
			if m, ok := it.(map[string]any); ok {
				f(m)
			}
		}
	}
	in := rows // where a table's columns and a list's items are: "*" is each kept message
	if in == "*" {
		in = ""
	}
	if rows != "" && rows != "*" {
		fn(rows, "", false)
	}
	if w, _ := el["where"].(map[string]any); rows != "" && (name == "table" || name == "list" || name == "alertList") { // paths in each row
		for _, p := range slices.Sorted(maps.Keys(w)) {
			fn(p, in, false)
		}
	}
	for _, k := range []string{"when", "unique"} {
		if s := optS(el, k); s != "" {
			fn(s, "", false)
		}
	}
	if v := optS(el, "value"); v != "" && (name != "flame" && name != "worldMap" || rows == "") {
		fn(v, "", historyElems[name])
	} else if v != "" { // a flame graph or world map of rows reads its tree or values, and what its where compares, in a row
		fn(v, in, false)
		w, _ := el["where"].(map[string]any)
		for _, p := range slices.Sorted(maps.Keys(w)) {
			fn(p, in, false)
		}
	}
	if l := optS(el, "labels"); l != "" && name == "columns" {
		fn(l, "", false)
	}
	for _, k := range textKeys {
		tpl(optS(el, k), "")
	}
	switch name {
	case "keyValue":
		switch items := el["items"].(type) {
		case []any:
			for _, it := range items {
				if pair, ok := it.([]any); ok && len(pair) == 2 {
					s, _ := pair[1].(string)
					tpl(s, "")
				}
			}
		case map[string]any:
			for _, v := range items {
				s, _ := v.(string)
				tpl(s, "")
			}
		}
	case "stackedBar":
		each("parts", func(m map[string]any) {
			if v := optS(m, "value"); v != "" {
				fn(v, "", false)
			}
			tpl(optS(m, "label"), "")
		})
	case "chart":
		list, _ := el["series"].([]any)
		for _, s := range list {
			key, _ := s.(string)
			if m, ok := s.(map[string]any); ok {
				key = optS(m, "key")
			}
			if key != "" {
				fn(key, rows, rows == "")
			}
		}
		if x := optS(el, "x"); x != "" && rows != "" {
			fn(x, rows, false)
		}
	case "table":
		each("columns", func(m map[string]any) {
			if v := optS(m, "value"); v != "" {
				fn(v, "", false)
			} else if k := optS(m, "key"); k != "" && rows != "" {
				fn(k, in, false)
			}
			if rows != "" {
				tpl(optS(m, "link"), in)
			}
		})
		rowButtons(el, func(_ string, b map[string]any) { // they read the row
			for _, k := range []string{"label", "confirm", "feed", "key", "copy"} {
				tpl(optS(b, k), in)
			}
			args, _ := b["args"].(map[string]any)
			for _, k := range slices.Sorted(maps.Keys(args)) {
				s, _ := args[k].(string)
				tpl(s, in)
			}
			w, _ := b["when"].(map[string]any)
			for _, p := range slices.Sorted(maps.Keys(w)) {
				fn(p, in, false)
			}
			if s := optS(b, "when"); s != "" {
				fn(s, in, false)
			}
		})
	case "list":
		item, _ := el["item"].(map[string]any)
		for _, v := range item {
			s, _ := v.(string)
			tpl(s, in)
		}
	case "network": // paths into the message, and the templates of what they hold; records: tables aren't in messages
		for _, k := range []string{"nodes", "links", "positions", "nodeStats", "linkStats"} {
			if p := optS(el, k); p != "" && !strings.HasPrefix(p, "records:") {
				fn(p, "", false)
			}
		}
		for k, rows := range map[string]string{"node": optS(el, "nodes"), "link": optS(el, "links")} {
			t, _ := el[k].(map[string]any)
			if rows == "" || strings.HasPrefix(rows, "records:") {
				continue
			}
			for _, f := range slices.Sorted(maps.Keys(t)) {
				if s, _ := t[f].(string); f == "hidden" && s != "" {
					fn(s, rows, false)
				} else if f != "tones" {
					tpl(s, rows)
				}
			}
		}
	}
}

// historyFields are the fields a module's history keeps: its tables' number columns, those of tables other than its
// main one named table/column.
func historyFields(m *Manifest) map[string]bool {
	out := map[string]bool{}
	add := func(prefix string, cols Columns) {
		for c, t := range cols {
			if t == "int" || t == "real" {
				out[prefix+c] = true
			}
		}
	}
	add("", m.Table)
	for name, t := range m.Tables {
		add(name+"/", t.Columns)
	}
	return out
}

var optUse = regexp.MustCompile(`["{]opt\.([A-Za-z0-9_]+)`)

// optRefs checks what an element reads of the options and choices (opt.<key>, {opt.<key>}) is among decls, and that
// its where and each name history keys.
func optRefs(el map[string]any, k string, m *Manifest, decls []WidgetOption, add func(warn bool, file, key, format string, a ...any)) {
	own := maps.Clone(el)
	delete(own, "items")
	b, _ := json.Marshal(own)
	seen := map[string]bool{}
	for _, mm := range optUse.FindAllStringSubmatch(string(b), -1) {
		if !seen[mm[1]] && !slices.ContainsFunc(decls, func(d WidgetOption) bool { return d.Key == mm[1] }) {
			add(true, "module.json", k, "reads opt.%s, which isn't one of the widget's options or choices", mm[1])
		}
		seen[mm[1]] = true
	}
	split := func(at string, sp map[string]any) {
		field := cmp.Or(optS(sp, "key"), optS(sp, "value"))
		w, _ := sp["where"].(map[string]any)
		cols := slices.Sorted(maps.Keys(w))
		if each := optS(sp, "each"); each != "" {
			cols = append(cols, each)
		}
		for _, c := range cols {
			if key := keyOf(field, c); field != "" && !strings.Contains(key, "{") && !m.isHistoryKey(key) { // keys picked by an option aren't known here
				add(true, "module.json", at, "%s isn't one of the history's keys (history.key): where and each read the history each key's values keep", key)
			}
		}
	}
	switch optS(el, "element") {
	case "chart":
		list, _ := el["series"].([]any)
		if one, ok := el["series"].(map[string]any); ok {
			list = []any{one}
		}
		for i, s := range list {
			if sp, ok := s.(map[string]any); ok {
				split(fmt.Sprintf("%s.series[%d]", k, i), sp)
			}
		}
	case "sparkline", "statusHistory", "histogram":
		split(k, el)
	}
}

// layoutIssues checks a layout's options, its paths' spelling and that what charts draw is in the history. decls are
// the options and choices of the widgets it draws.
func layoutIssues(list []map[string]any, key string, m *Manifest, decls []WidgetOption, add func(warn bool, file, key, format string, a ...any)) {
	fields := historyFields(m)
	walkLayout(list, key, func(k string, el map[string]any) bool {
		name := optS(el, "element")
		if !layoutElements[name] && !interactiveElements[name] {
			return false // check says so
		}
		typos := func(at string, el map[string]any) {
			for _, opt := range slices.Sorted(maps.Keys(el)) {
				if !layoutOptions[opt] {
					add(true, "module.json", at+"."+opt, "isn't an option layout elements take: a typo?")
				}
			}
		}
		typos(k, el)
		rowButtons(el, func(bk string, b map[string]any) { typos(k+bk, b) })
		optRefs(el, k, m, decls, add)
		layoutRefs(el, func(path, rows string, hist bool) {
			switch t, isRec := strings.CutPrefix(path, "records:"); {
			case isRec && rows == "":
				if _, ok := m.Records[strings.SplitN(t, "/", 2)[0]]; !ok { // records:<table>, or records:<table>/<key>.<path>
					add(true, "module.json", k, "reads %s, which isn't one of the module's records tables", path)
				}
			case !layoutPathRe.MatchString(path):
				add(true, "module.json", k, "%q isn't a path: keys joined by dots, like temps.cpu or load.0", path)
			case !hist || m.Logs != nil:
			case len(fields) == 0:
				add(true, "module.json", k, "%s draws %s from the history, and the module has no table: only its %d kept messages show", name, path, m.Keep)
			case !fields[path]:
				add(true, "module.json", k, "%s draws %s from the history, which isn't a number column of its tables: only its %d kept messages show", name, path, m.Keep)
			}
		})
		return true
	})
}

var (
	exportDefaultRe = regexp.MustCompile(`\bexport\s+default\b`)
	exportNamedRe   = regexp.MustCompile(`\bexport\s+(?:class|function\*?|const|let|var)\s+([A-Za-z_$][\w$]*)`)
	exportListRe    = regexp.MustCompile(`\bexport\s*\{([^}]*)\}`)
	localImportRe   = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*)['"](\./[^'"]+)['"]`)
)

// widgetIssues checks widget.js against the widgets: the browser takes each widget's class by its name, else the
// default export, and only widget.js itself is served.
func widgetIssues(m *Module, add func(warn bool, file, key, format string, a ...any)) {
	b, err := os.ReadFile(filepath.Join(m.Dir, "widget.js"))
	if err != nil {
		if len(m.Layout) == 0 && m.Logs == nil && !slices.ContainsFunc(m.Widgets, func(k WidgetKind) bool { return len(k.Layout) > 0 }) {
			add(true, "module.json", "layout", "neither a layout nor widget.js: its cards show the latest message as a table")
		}
		return
	}
	src := string(b)
	names := map[string]bool{"": exportDefaultRe.MatchString(src)}
	for _, mm := range exportNamedRe.FindAllStringSubmatch(src, -1) {
		names[mm[1]] = true
	}
	for _, mm := range exportListRe.FindAllStringSubmatch(src, -1) {
		for _, part := range strings.Split(mm[1], ",") {
			f := strings.Fields(part) // "x" or "x as y"
			if len(f) > 0 {
				names[f[len(f)-1]] = true
			}
		}
	}
	used := false
	for i, k := range m.Widgets {
		if names[""] || names[k.Name] {
			used = true
		} else if len(k.Layout) == 0 && len(m.Layout) == 0 {
			add(true, "widget.js", fmt.Sprintf("widgets[%d]", i), "exports neither a class named %s nor a default one, and there's no layout: its cards show the latest message as a table", k.Name)
		}
	}
	if !used {
		add(true, "widget.js", "", "exports no default class and none named like the widgets: it's never used")
	}
	for _, mm := range localImportRe.FindAllStringSubmatch(src, -1) {
		add(false, "widget.js", "", "imports %s, but only widget.js is served: put it in widget.js", mm[1])
	}
}

// elementsIssues checks the custom elements against elements.js (docs/modules.md, Custom elements): it exports a
// default object holding each script element by its name, only elements.js itself is served, and each element is
// used by a layout.
func elementsIssues(m *Module, raw []byte, add func(warn bool, file, key, format string, a ...any)) {
	var used struct {
		Layout   any `json:"layout"`
		Report   any `json:"report"`
		Widgets  any `json:"widgets"`
		Elements any `json:"elements"`
	}
	json.Unmarshal(raw, &used)
	uses, _ := json.Marshal(used)
	scripts := 0
	for _, name := range slices.Sorted(maps.Keys(m.Elements)) {
		if d := m.Elements[name]; d != nil && d.Script {
			scripts++
		}
		if !bytes.Contains(uses, []byte(`"element":"`+name+`"`)) {
			add(true, "module.json", "elements."+name, "no layout uses it")
		}
	}
	b, err := os.ReadFile(filepath.Join(m.Dir, "elements.js"))
	switch {
	case err != nil && scripts > 0:
		add(false, "module.json", "elements", "its script elements need elements.js, which draws them on dashboards")
		return
	case err != nil:
		return
	case scripts == 0:
		add(true, "elements.js", "", "the module has no script elements (\"script\": true in elements): it's never used")
	}
	src := string(b)
	if !exportDefaultRe.MatchString(src) {
		add(false, "elements.js", "", "export default an object with each script element by its name: export default { 'temp-dial': { render(params, ctx) { … } } }")
	}
	for _, name := range slices.Sorted(maps.Keys(m.Elements)) {
		if d := m.Elements[name]; d != nil && d.Script && !strings.Contains(src, `'`+name+`'`) && !strings.Contains(src, `"`+name+`"`) {
			add(true, "elements.js", "", "doesn't name %s: dashboards draw it from export default { '%s': { render } }", name, name)
		}
	}
	for _, mm := range localImportRe.FindAllStringSubmatch(src, -1) {
		add(false, "elements.js", "", "imports %s, but only elements.js is served: put it in elements.js", mm[1])
	}
}

var runFileRe = regexp.MustCompile(`(?:^|[\s"'=(])((?:\$\{?\w+\}?/|\./)?[\w-][\w./-]*\.(?:py|sh|js|mjs|rb|pl|jq|awk|lua|php|tcl))(?:$|[\s"';)|&])`)

// runIssues checks run's first line, which the system starts it by, and the scripts it names in its folder.
func runIssues(m *Module, add func(warn bool, file, key, format string, a ...any)) {
	f, err := os.Open(filepath.Join(m.Dir, "run"))
	if err != nil {
		return // check said so
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	switch {
	case bytes.HasPrefix(b, []byte("\x7fELF")):
		return
	case !bytes.HasPrefix(b, []byte("#!")):
		if bytes.IndexByte(b[:min(len(b), 512)], 0) < 0 {
			add(false, "run", "", "a script without a #! line: UniDash starts it directly, which fails (exec format error); start it with #!/bin/sh")
		} else {
			add(true, "run", "", "neither a #! script nor an ELF program: it may not start here")
		}
		return
	}
	first, _, _ := bytes.Cut(b, []byte("\n"))
	if bytes.HasSuffix(first, []byte("\r")) {
		add(false, "run", "", `its #! line ends in a carriage return (Windows line ends): the system looks for an interpreter with "\r" in its name; save it with Unix line ends`)
		first = bytes.TrimRight(first, "\r")
	}
	words := strings.Fields(string(first[2:]))
	if len(words) == 0 {
		add(false, "run", "", "its #! line names no interpreter")
		return
	}
	prog := words[0]
	if _, err := os.Stat(prog); err != nil {
		add(true, "run", "", "its interpreter %s isn't on this machine", prog)
	}
	if filepath.Base(prog) == "env" {
		prog = ""
		for _, w := range words[1:] {
			if !strings.HasPrefix(w, "-") {
				prog = w
				break
			}
		}
		if _, err := exec.LookPath(prog); err != nil && prog != "" {
			add(true, "run", "", "its interpreter %s isn't on this machine's PATH", prog)
		}
	}
	if p := filepath.Base(prog); prog != "" && p != "sh" && !slices.Contains(m.Requires, p) {
		add(true, "module.json", "requires", "list %s, run's interpreter: machines without it then block the module and say why", p)
	}
	seen := map[string]bool{}
	for _, mm := range runFileRe.FindAllStringSubmatch(string(b), -1) {
		name := mm[1]
		if i := strings.Index(name, "/"); strings.HasPrefix(name, "$") && i > 0 {
			name = name[i+1:]
		}
		name = strings.TrimPrefix(name, "./")
		if seen[name] || strings.Contains(name, "$") || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "..") {
			continue
		}
		seen[name] = true
		if _, err := os.Stat(filepath.Join(m.Dir, name)); err != nil {
			add(true, "run", "", "names %s, which isn't in the module's folder", name)
		}
	}
}

// printIssues prints a module's issues and a line that sums them up, and counts them.
func printIssues(w io.Writer, dir string, issues []issue) (errs, warns int) {
	for _, is := range issues {
		fmt.Fprintln(w, is.line(dir))
		if is.Warn {
			warns++
		} else {
			errs++
		}
	}
	return errs, warns
}

func moduleCheckCmd(args []string) {
	fl := flag.NewFlagSet("module check", flag.ExitOnError)
	strict := fl.Bool("strict", false, "fail on warnings too")
	dirs := flagsAnywhere(fl, args)
	if len(dirs) == 0 {
		log.Fatal("usage: unidash module check [-strict] DIR...")
	}
	failed := false
	for _, dir := range dirs {
		_, issues := checkModule(strings.TrimRight(dir, "/"), true)
		errs, warns := printIssues(os.Stdout, dir, issues)
		verdict := "ok"
		if errs > 0 || *strict && warns > 0 {
			verdict, failed = "FAIL", true
		}
		fmt.Printf("%s: %s, %s, %s\n", dir, verdict, plural(errs, "error"), plural(warns, "warning"))
	}
	if failed {
		os.Exit(1)
	}
}
