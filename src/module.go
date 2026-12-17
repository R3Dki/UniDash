package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	nameRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	keyRe     = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	kindRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`) // a widget's name: also a JS export and part of a tag
	programRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

	errNotFound  = errors.New("not found")
	errOffline   = errors.New("agent is offline")
	errTurnedOff = errors.New("turned off in settings")
)

// Manifest is a module's module.json.
type Manifest struct {
	API         int              `json:"api,omitempty"` // its format: manifestAPI, or 0 for one written before formats had numbers
	Name        string           `json:"name"`
	Version     string           `json:"version,omitempty"`
	Description string           `json:"description,omitempty"`
	Interval    float64          `json:"interval,omitempty"` // seconds between runs, for scripts that exit
	Keep        int              `json:"keep,omitempty"`     // recent messages kept for new viewers
	Size        [2]int           `json:"size,omitempty"`     // default widget width and height
	Min         [2]int           `json:"min,omitempty"`      // smallest widget width and height
	Scale       string           `json:"scale,omitempty"`    // "zoom": the widget grows and shrinks with its card, like a picture
	Widgets     []WidgetKind     `json:"widgets,omitempty"`  // the widgets it offers; one from size, min and scale when it lists none
	Options     []WidgetOption   `json:"options,omitempty"`  // its widgets' options and choices, for those without their own
	Choices     []WidgetOption   `json:"choices,omitempty"`
	Settings    []Setting        `json:"settings,omitempty"`
	Actions     []Action         `json:"actions,omitempty"`
	Widget      bool             `json:"widget,omitempty"` // has a widget.js; set when loading
	Layout      []map[string]any `json:"layout,omitempty"` // what its widget shows, on screen (ui-layout.js) and in reports (report_module.go)
	Report      []map[string]any `json:"report,omitempty"` // the old name of Layout, still read; moved to Layout when loading

	// Elements are its own layout elements, expanded into its layouts as it loads (layout_custom.go); ElementsJS says
	// it has an elements.js drawing its script elements, set when loading.
	Elements   map[string]*ElementDef `json:"elements,omitempty"`
	ElementsJS bool                   `json:"elementsJS,omitempty"`

	Runs         []string `json:"runs,omitempty"`         // "server" and/or "agent": where it runs; none = both
	Capabilities []string `json:"capabilities,omitempty"` // what it can do, from the capabilities table
	Requires     []string `json:"requires,omitempty"`     // programs it needs on the machine
	Depends      []string `json:"depends,omitempty"`      // modules it needs on the same machine
	Blocked      string   `json:"blocked,omitempty"`      // why it can't run here; set when loading

	// What its messages save to the log database: column → int, real, text or bool. Without
	// these its messages are shown but not saved. A message naming one of Tables in its "table"
	// key goes there instead of Table; a table "from" an array gets a row per element of it.
	Table  Columns              `json:"table,omitempty"`
	Tables map[string]TableSpec `json:"tables,omitempty"`
	// History says how its tables are compressed: their key columns' values keep points of their own (history.go).
	History *HistorySpec `json:"history,omitempty"`
	// Logs says its messages are log lines, kept in the log store instead (see logstore.go).
	Logs *LogSpec `json:"logs,omitempty"`
	// Traces and Profiles say it may print {"spans": [...]} and {"profiles": [...]}, kept in the log store's span and
	// profile streams (spanstore.go).
	Traces   *SignalSpec `json:"traces,omitempty"`
	Profiles *SignalSpec `json:"profiles,omitempty"`
	// Push says its server sources take pushes from devices (devpush.go): "message" makes each one a message as it
	// is, "stdin" hands each one to the run script as a JSON line on its standard input.
	Push string `json:"push,omitempty"`
	// Backfill says its messages may carry past points, {"backfill": [{"ts": …, …}, …]}, saved to its history at their
	// own times (backfill.go): readings a device or a cloud kept that the module fetches later.
	Backfill bool `json:"backfill,omitempty"`
	// Records are tables of rows that are edited rather than appended, like a network map's devices: each feed of
	// the module has its own rows in each (records.go).
	Records map[string]RecordTable `json:"records,omitempty"`
	// Forms edit rows of its records tables in a dialog, opened by its layouts' buttons (forms.go).
	Forms map[string]Form `json:"forms,omitempty"`
}

// RecordTable is one of a module's "records": its columns' types (text, int, real, bool or json), the text column
// that keys its rows, and the action whose permission lets dashboard users write it ("": only the module writes).
type RecordTable struct {
	Key     string            `json:"key"`
	Write   string            `json:"write,omitempty"`
	Columns map[string]string `json:"columns"`
}

// HistorySpec is a module's "history": Key names text columns, like a probe's check, whose every value keeps its own
// points when rows are averaged, so each check's history stays apart for as long as it's kept. A key is a column of
// any of the module's tables (check), or of one of them (filesystems/mount).
type HistorySpec struct {
	Key []string `json:"key"`
}

// historyKey says whether column col of table extra ("" for the main one) is one of keys.
func historyKey(keys []string, extra, col string) bool {
	return slices.Contains(keys, col) || extra != "" && slices.Contains(keys, extra+"/"+col)
}

// TableSpec is one of a module's "tables": its columns, or {"from": path, "columns": {…}} for a table whose rows are
// the elements of the array at path in each message, its columns being paths into the element.
type TableSpec struct {
	From    string
	Columns Columns
}

func (t *TableSpec) UnmarshalJSON(b []byte) error {
	var spec struct {
		From    string          `json:"from"`
		Columns json.RawMessage `json:"columns"`
	}
	if json.Unmarshal(b, &spec) == nil && bytes.HasPrefix(spec.Columns, []byte("{")) {
		t.From = spec.From
		return json.Unmarshal(spec.Columns, &t.Columns)
	}
	t.From = ""
	return json.Unmarshal(b, &t.Columns) // columns alone, as before tables had "from"
}

func (t TableSpec) MarshalJSON() ([]byte, error) {
	if t.From == "" {
		return json.Marshal(t.Columns)
	}
	return json.Marshal(struct {
		From    string  `json:"from"`
		Columns Columns `json:"columns"`
	}{t.From, t.Columns})
}

// maxRowsPerTable is how many elements of a message's array a table from it saves: the rest are left out.
const maxRowsPerTable = 256

// renameReport moves "report", the old name of "layout", to Layout, the module's and each widget's, when they have no
// layout: in manifests as modules write them and in dashboards saved in snapshots before the rename.
func (m *Manifest) renameReport() {
	if len(m.Layout) == 0 {
		m.Layout = m.Report
	}
	m.Report = nil
	for i := range m.Widgets {
		if k := &m.Widgets[i]; len(k.Layout) == 0 {
			k.Layout = k.Report
		}
		m.Widgets[i].Report = nil
	}
}

// spools says whether an agent keeps the module's messages until the server says they're saved: those of modules
// with logs, traces or profiles.
func (m *Manifest) spools() bool { return m.Logs != nil || m.Traces != nil || m.Profiles != nil }

// Columns maps a column, a key of the module's messages or a path into them like "temps.cpu",
// to its type.
type Columns map[string]string

var columnRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)*$`)

func (c Columns) check(extra bool) error {
	if len(c) > 200 {
		return errors.New("more than 200 columns")
	}
	for col, typ := range c {
		if len(col) > 64 || !columnRe.MatchString(col) || col == "t" || col == "feed" || extra && col == "table" {
			return fmt.Errorf("bad column name %q", col)
		}
		if _, ok := sqlTypes[typ]; !ok {
			return fmt.Errorf("column %q: type must be int, real, text or bool, not %q", col, typ)
		}
	}
	return nil
}

// capabilities is what a module can declare it does, with the risk shown to people installing it.
type capability struct{ Name, Risk, Meaning string }

var capabilities = []capability{
	{"read", "normal", "only reports data"},
	{"network", "normal", "contacts other hosts"},
	{"power", "high", "wakes, shuts down or restarts machines"},
	{"control", "high", "changes the machine: services, files, settings"},
	{"shell", "critical", "runs any command or opens a terminal"},
	{"remote-desktop", "critical", "sees the screen or sends keyboard and mouse input"},
}

// WidgetKind is one of the widgets a module offers. Sizes are in grid units: columns and rows.
type WidgetKind struct {
	Name        string           `json:"name"` // its class's export name in widget.js; "" is the default export
	Label       string           `json:"label,omitempty"`
	Description string           `json:"description,omitempty"`
	Size        [2]int           `json:"size,omitempty"`
	Min         [2]int           `json:"min,omitempty"`
	Scale       string           `json:"scale,omitempty"`
	Layout      []map[string]any `json:"layout,omitempty"`  // what it shows; none = the module's
	Report      []map[string]any `json:"report,omitempty"`  // the old name of Layout, still read
	Options     []WidgetOption   `json:"options,omitempty"` // set in its card's Edit dialog; none = the module's
	Choices     []WidgetOption   `json:"choices,omitempty"` // picked by each viewer, kept in their browser; none = the module's
}

// WidgetOption is one of a widget's options or choices, read by its layout as opt.<key> (docs/modules.md, Options and
// choices): a fixed list, a list from the data, or a number, text or switch.
type WidgetOption struct {
	Key      string `json:"key"`
	Label    string `json:"label,omitempty"`
	Hint     string `json:"hint,omitempty"`
	Default  any    `json:"default,omitempty"`
	Options  []any  `json:"options,omitempty"`  // a fixed list: values, or [value, label] pairs
	Multiple bool   `json:"multiple,omitempty"` // several of the list
	Type     string `json:"type,omitempty"`     // number, text or bool, for one that isn't a list
	From     string `json:"from,omitempty"`     // a list from the data: a path to an array in the latest message, or history:<key>
	Value    string `json:"value,omitempty"`    // with from: the path of each item's value in its element
	Text     string `json:"text,omitempty"`     // with from: what each item shows, like "{mount} ({type})"
	Show     string `json:"show,omitempty"`     // a choice: "bar" (at the top of the widget, the default) or "menu"
}

// optionItem is one of a fixed list's entries: its value and its label.
func optionItem(it any) (any, string, bool) {
	if pair, ok := it.([]any); ok && len(pair) == 2 {
		l, isS := pair[1].(string)
		return pair[0], l, isS && scalar(pair[0])
	}
	return it, fmtRaw(it), scalar(it)
}

func scalar(v any) bool {
	switch v.(type) {
	case string, float64, bool:
		return true
	}
	return false
}

// checkOptions checks a widget's options or choices (key says which, like widgets[1].choices).
func (m *Manifest) checkOptions(list []WidgetOption, key string, bad func(key, format string, a ...any)) {
	if len(list) > 20 {
		bad(key, "up to 20")
	}
	seen := map[string]bool{}
	for i := range list {
		o, k := &list[i], fmt.Sprintf("%s[%d]", key, i)
		if !keyRe.MatchString(o.Key) || seen[o.Key] {
			bad(k+".key", "bad or repeated key %q: lowercase letters, digits and _", o.Key)
		}
		seen[o.Key] = true
		o.Label, o.Hint, o.Text = clip(o.Label, 100), clip(o.Hint, 500), clip(o.Text, 200)
		if o.Label == "" {
			o.Label = o.Key
		}
		kinds := 0
		for _, has := range []bool{len(o.Options) > 0 || o.From != "", o.Type != ""} { // a list from the data may start with fixed items, like All
			if has {
				kinds++
			}
		}
		switch {
		case kinds != 1:
			bad(k, "give it one of options (a list), from (a list from the data, after any options) or type (number, text or bool)")
		case o.Type != "" && o.Type != "number" && o.Type != "text" && o.Type != "bool":
			bad(k+".type", "must be number, text or bool, not %q", o.Type)
		case o.Multiple && o.Type != "":
			bad(k+".multiple", "is for lists")
		case (o.Value != "" || o.Text != "") && o.From == "":
			bad(k, "value and text are for lists from the data")
		}
		if len(o.Options) > 100 {
			bad(k+".options", "up to 100")
		}
		var values []string
		for j, it := range o.Options {
			v, l, ok := optionItem(it)
			if !ok || len(fmtRaw(v)) > 100 || len(l) > 100 {
				bad(fmt.Sprintf("%s.options[%d]", k, j), "a value, or [value, label], of up to 100 bytes")
			}
			values = append(values, fmtRaw(v))
		}
		if hist, ok := strings.CutPrefix(o.From, "history:"); ok {
			if !m.isHistoryKey(hist) {
				bad(k+".from", "%s isn't one of the history's keys (history.key)", hist)
			}
		} else if rec, ok := strings.CutPrefix(o.From, "records:"); ok {
			if _, has := m.Records[rec]; !has {
				bad(k+".from", "%s isn't one of its records tables", rec)
			}
		} else if o.From != "" && o.From != "*" && (len(o.From) > 200 || !columnRe.MatchString(o.From)) {
			bad(k+".from", "a path to an array in the messages, like filesystems, * (the kept messages), records:<table>, or history:<table>/<key>")
		}
		if o.Value != "" && !columnRe.MatchString(o.Value) {
			bad(k+".value", "a path into each element, like mount")
		}
		if o.Show != "" && (!strings.HasSuffix(key, "choices") || o.Show != "bar" && o.Show != "menu") {
			bad(k+".show", "is bar or menu, for choices")
		}
		if o.From != "" {
			values = nil // its default may be one of the data's
		}
		if o.Default != nil && !optionFits(o, o.Default, values) {
			bad(k+".default", "isn't a value it can have")
		}
	}
}

// optionFits says whether v is a value option o can have: one of values, for a fixed list.
func optionFits(o *WidgetOption, v any, values []string) bool {
	one := func(x any) bool {
		switch {
		case !scalar(x) || len(fmtRaw(x)) > 200:
			return false
		case len(values) > 0:
			return slices.Contains(values, fmtRaw(x))
		case o.Type == "number":
			_, ok := x.(float64)
			return ok
		case o.Type == "bool":
			_, ok := x.(bool)
			return ok
		}
		return true
	}
	if o.Multiple {
		list, ok := v.([]any)
		return ok && len(list) <= 100 && !slices.ContainsFunc(list, func(x any) bool { return !one(x) })
	}
	return one(v)
}

// isHistoryKey says whether key, a table's column (filesystems/mount, or mount for the main table), is one of the
// history's keys.
func (m *Manifest) isHistoryKey(key string) bool {
	if m.History == nil {
		return false
	}
	extra, col, ok := strings.Cut(key, "/")
	if !ok {
		extra, col = "", key
	}
	cols := m.Table
	if extra != "" {
		cols = m.Tables[extra].Columns
	}
	return cols[col] == "text" && historyKey(m.History.Key, extra, col)
}

type Setting struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Hint     string   `json:"hint,omitempty"`
	Required bool     `json:"required,omitempty"`
	Secret   bool     `json:"secret,omitempty"`
	Options  []string `json:"options,omitempty"` // the value must be "" (the module's default) or one of these
	Role     string   `json:"role,omitempty"`    // "server" or "agent" when the setting only applies there
	Lines    bool     `json:"lines,omitempty"`   // several lines of text, like a list of rules
	// Moved names the records table this setting's list moved into: settings dialogs leave it out and nobody sets it
	// any more; a source that still has it keeps it, and the module gets it as before, until the module has copied
	// it into the table and deletes it (DELETE /api/feeds/self/<module>/settings/<key>, settings.go).
	Moved string `json:"moved,omitempty"`
	// Independent: a secret that stays when other settings change, as it isn't sent where they say. Other secrets
	// must be given again then, or whoever may edit the source could send a saved token to their own address.
	Independent bool `json:"independent,omitempty"`
}

type Action struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Confirm bool   `json:"confirm,omitempty"`
	Hidden  bool   `json:"hidden,omitempty"`  // no button, but callable through the feeds API
	Returns string `json:"returns,omitempty"` // "json": its output is data for the widget, not a message
	Cache   int    `json:"cache,omitempty"`   // seconds an answer is reused for the same arguments; only for actions that just read
	// Terminal: it runs in a pseudo-terminal the viewer types into, opened from the browser (terminal.go)
	Terminal bool `json:"terminal,omitempty"`
}

// manifestAPI is the newest module.json format ("api") this UniDash reads. A module without "api" is api 0, read as
// before formats had numbers.
const manifestAPI = 1

// A manifestError is one problem check finds, with where it is in module.json, like settings[2].role.
type manifestError struct{ key, msg string }

func (e *manifestError) Error() string { return e.key + ": " + e.msg }

// check validates a manifest, which may come from an agent, and fills in defaults. It returns every problem it finds,
// joined (manifestErrors in modcheck.go lists them for module check).
func (m *Manifest) check(id string) error {
	var errs []error
	bad := func(key, format string, a ...any) {
		errs = append(errs, &manifestError{key, fmt.Sprintf(format, a...)})
	}
	if m.API < 0 || m.API > manifestAPI {
		bad("api", "this module needs a newer UniDash: it's written for module.json api %d, and this UniDash (version %s) reads up to api %d", m.API, version, manifestAPI)
		return errors.Join(errs...) // the rest may mean something else in a newer format
	}
	m.Name = clip(m.Name, 100)
	if m.Name == "" {
		m.Name = id
	}
	m.Version, m.Description = clip(m.Version, 50), clip(m.Description, 500)
	m.Keep = min(max(m.Keep, 1), 100_000)
	m.Interval = max(m.Interval, 0)
	fixSizes(&m.Size, &m.Min, [2]int{4, 2})
	if m.Scale != "" && m.Scale != "zoom" {
		bad("scale", "must be zoom or left out, not %q", m.Scale)
	}
	if len(m.Widgets) == 0 {
		m.Widgets = []WidgetKind{{Label: m.Name, Size: m.Size, Min: m.Min, Scale: m.Scale}}
	}
	m.checkOptions(m.Options, "options", bad)
	m.checkOptions(m.Choices, "choices", bad)
	if len(m.Widgets) > 20 {
		bad("widgets", "more than 20 widgets")
	}
	kinds := map[string]bool{}
	for i := range m.Widgets {
		k := &m.Widgets[i]
		if !kindRe.MatchString(k.Name) && (k.Name != "" || len(m.Widgets) > 1) || kinds[k.Name] {
			bad(fmt.Sprintf("widgets[%d].name", i), "bad or repeated widget name %q: lowercase letters, digits and _, starting with a letter", k.Name)
		}
		kinds[k.Name] = true
		k.Label, k.Description = clip(k.Label, 100), clip(k.Description, 300)
		if k.Label == "" {
			k.Label = k.Name
		}
		if k.Size == [2]int{} {
			k.Size = m.Size
		}
		if k.Min == [2]int{} {
			k.Min = m.Min
		}
		fixSizes(&k.Size, &k.Min, m.Size)
		if k.Scale == "" {
			k.Scale = m.Scale
		}
		if k.Scale != "zoom" && k.Scale != "" {
			bad(fmt.Sprintf("widgets[%d].scale", i), "must be zoom or left out, not %q", k.Scale)
		}
		if k.Options == nil {
			k.Options = m.Options
		} else {
			m.checkOptions(k.Options, fmt.Sprintf("widgets[%d].options", i), bad)
		}
		if k.Choices == nil {
			k.Choices = m.Choices
		} else {
			m.checkOptions(k.Choices, fmt.Sprintf("widgets[%d].choices", i), bad)
		}
	}
	m.renameReport()
	m.expandElements(bad)
	layout := func(list []map[string]any, key string) {
		if err := checkLayout(list, 0); err != nil {
			bad(key, "%v", err)
			return
		}
		button := func(k string, el map[string]any) {
			form, remove := optS(el, "form"), optS(el, "remove")
			switch {
			case form != "":
				if _, ok := m.Forms[form]; !ok {
					bad(k+".form", "%q isn't one of the module's forms", form)
				}
			case remove != "":
				if rt, ok := m.Records[remove]; !ok || rt.Write == "" {
					bad(k+".remove", "%q isn't one of the module's records tables with a write action", remove)
				}
				if optS(el, "key") == "" {
					bad(k+".key", "a delete button needs the key of the row it deletes, like {id}")
				}
			case !m.hasAction(optS(el, "action")):
				bad(k+".action", "%q isn't one of the module's actions", optS(el, "action"))
			}
			if f, ok := el["feed"]; ok && !buttonFeed(f) {
				bad(k+".feed", "is a feed of the module, like desk/power, or {path}s making one, like {feed}")
			}
		}
		walkLayout(list, key, func(k string, el map[string]any) bool { // inputs need the module's actions and args
			switch name := optS(el, "element"); {
			case name == "button":
				button(k, el)
			case (name == "select" || name == "input") && !keyRe.MatchString(optS(el, "arg")):
				bad(k+".arg", "a %s needs the argument it fills, named with lowercase letters, digits and _", name)
			case name == "table":
				cols, _ := el["columns"].([]any)
				for i, c := range cols {
					c, _ := c.(map[string]any)
					if b, ok := c["buttons"]; ok {
						if _, ok := b.([]any); !ok {
							bad(fmt.Sprintf("%s.columns[%d].buttons", k, i), "is a list of buttons")
						}
					}
				}
				rowButtons(el, func(bk string, b map[string]any) { button(k+bk, b) })
			case name == "alertList":
				rowButtons(el, func(bk string, b map[string]any) { button(k+bk, b) })
			case name == "script":
				if d := m.Elements[optS(el, "name")]; d == nil || !d.Script {
					bad(k+".name", "%q isn't one of the module's script elements", optS(el, "name"))
				}
			}
			return true
		})
	}
	layout(m.Layout, "layout")
	for i := range m.Widgets {
		layout(m.Widgets[i].Layout, fmt.Sprintf("widgets[%d].layout", i))
	}
	for i, a := range m.Actions {
		if a.Returns != "" && a.Returns != "json" {
			bad(fmt.Sprintf("actions[%d].returns", i), "must be json or left out")
		}
		if a.Cache != 0 && (a.Returns != "json" || a.Cache < 0 || a.Cache > 3600) {
			bad(fmt.Sprintf("actions[%d].cache", i), "is up to 3600 seconds, and only for actions that return json")
		}
		if a.Terminal && (a.Returns != "" || !slices.Contains(m.Capabilities, "shell")) {
			bad(fmt.Sprintf("actions[%d].terminal", i), "needs the shell capability, and no returns")
		}
	}
	if m.Logs != nil {
		if err := m.Logs.check(); err != nil {
			bad("logs", "%s", strings.TrimPrefix(err.Error(), "logs: "))
		}
	}
	for _, sig := range []struct {
		what string
		sp   *SignalSpec
	}{{"traces", m.Traces}, {"profiles", m.Profiles}} {
		if sig.sp != nil {
			if err := sig.sp.check(sig.what); err != nil {
				bad(sig.what, "%s", strings.TrimPrefix(err.Error(), sig.what+": "))
			}
		}
	}
	// Its other messages are lines, spans and profiles, so its figures go only in tables from arrays, from messages
	// naming one (hub.figures): rows of other tables would come back among its kept lines after a restart.
	if m.Logs != nil || m.Traces != nil || m.Profiles != nil {
		if len(m.Table) > 0 {
			bad("table", "a module with logs, traces or profiles can't have a table: it keeps figures in tables from arrays")
		}
		for _, name := range slices.Sorted(maps.Keys(m.Tables)) {
			if m.Tables[name].From == "" {
				bad("tables."+name+".from", "a module with logs, traces or profiles takes tables from arrays only")
			}
		}
	}
	for _, l := range []struct {
		key    string
		n, max int
	}{{"settings", len(m.Settings), 50}, {"actions", len(m.Actions), 20}, {"capabilities", len(m.Capabilities), len(capabilities)},
		{"requires", len(m.Requires), 20}, {"depends", len(m.Depends), 20}} {
		if l.n > l.max {
			bad(l.key, "at most %d", l.max)
		}
	}
	for i, c := range m.Capabilities {
		if _, ok := capabilityInfo(c); !ok {
			bad(fmt.Sprintf("capabilities[%d]", i), "unknown capability %q", c)
		}
	}
	if m.Capabilities == nil { // undeclared: assume the least that fits
		m.Capabilities = []string{"read"}
		if len(m.Actions) > 0 {
			m.Capabilities = []string{"control"}
		}
	}
	for i, r := range m.Runs {
		if r != "server" && r != "agent" {
			bad(fmt.Sprintf("runs[%d]", i), "runs lists server and/or agent, not %q", r)
		}
	}
	switch {
	case m.Push != "" && m.Push != "message" && m.Push != "stdin":
		bad("push", `must be "message" or "stdin", or left out`)
	case m.Push != "" && len(m.Runs) > 0 && !slices.Contains(m.Runs, "server"):
		bad("push", "pushes reach server sources: a module that takes them must run on the server")
	}
	for i, p := range m.Requires {
		if !programRe.MatchString(p) {
			bad(fmt.Sprintf("requires[%d]", i), "bad required program %q", p)
		}
	}
	for i, d := range m.Depends {
		if !nameRe.MatchString(d) || d == id || d == "agent" {
			bad(fmt.Sprintf("depends[%d]", i), "bad dependency %q: a module id, not its own or agent", d)
		}
	}
	m.Blocked = clip(m.Blocked, 300)
	if err := m.Table.check(len(m.Tables) > 0); err != nil {
		bad("table", "%v", err)
	}
	if len(m.Tables) > 10 {
		bad("tables", "more than 10 tables")
	}
	for _, name := range slices.Sorted(maps.Keys(m.Tables)) {
		if !keyRe.MatchString(name) {
			bad("tables."+name, "bad table name %q", name)
		}
		if err := m.Tables[name].Columns.check(true); err != nil {
			bad("tables."+name, "%v", err)
		}
		if f := m.Tables[name].From; f != "" && (len(f) > 200 || !columnRe.MatchString(f)) {
			bad("tables."+name+".from", "a path to an array in the messages, like filesystems")
		}
	}
	if h := m.History; h != nil {
		perTable := map[string]int{} // keys tell one table's rows apart, so the limit is each table's: "" for unqualified
		for _, k := range h.Key {
			t, _, _ := strings.Cut(k, "/")
			if !strings.Contains(k, "/") {
				t = ""
			}
			if perTable[t]++; perTable[t] == 5 {
				bad("history.key", "up to 4 key columns for each table")
			}
		}
		for i, k := range h.Key {
			text := false
			if extra, col, ok := strings.Cut(k, "/"); ok {
				text = m.Tables[extra].Columns[col] == "text"
			} else {
				text = m.Table[k] == "text"
				for _, t := range m.Tables {
					text = text || t.Columns[k] == "text"
				}
			}
			if !text {
				bad(fmt.Sprintf("history.key[%d]", i), "key %q isn't a text column of its table or tables (one table's is table/column)", k)
			}
		}
	}
	if len(m.Records) > 10 {
		bad("records", "more than 10 tables")
	}
	for _, name := range slices.Sorted(maps.Keys(m.Records)) {
		rt, k := m.Records[name], "records."+name
		if !keyRe.MatchString(name) {
			bad(k, "bad table name %q: lowercase letters, digits and _", name)
		}
		if len(rt.Columns) == 0 || len(rt.Columns) > 32 {
			bad(k+".columns", "1 to 32 columns")
		}
		for _, c := range slices.Sorted(maps.Keys(rt.Columns)) {
			switch typ := rt.Columns[c]; {
			case !keyRe.MatchString(c) || c == "feed" || c == "key" && rt.Key != "key":
				bad(k+".columns."+c, "bad column name: lowercase letters, digits and _, not feed, and key only for the key column")
			case !slices.Contains(recordTypes, typ):
				bad(k+".columns."+c, "type must be text, int, real, bool or json, not %q", typ)
			}
		}
		if rt.Columns[rt.Key] != "text" {
			bad(k+".key", "%q isn't a text column of the table", rt.Key)
		}
		if rt.Write != "" && !m.hasAction(rt.Write) {
			bad(k+".write", "%q isn't one of the module's actions", rt.Write)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Forms)) {
		m.checkForm(name, m.Forms[name], bad)
	}
	seen := map[string]bool{}
	for i := range m.Settings {
		s := &m.Settings[i]
		if !keyRe.MatchString(s.Key) || seen[s.Key] {
			bad(fmt.Sprintf("settings[%d].key", i), "bad or repeated setting key %q: lowercase letters, digits and _", s.Key)
		}
		seen[s.Key] = true
		if len(s.Options) > 50 || slices.ContainsFunc(s.Options, func(o string) bool { return len(o) > 100 }) {
			bad(fmt.Sprintf("settings[%d].options", i), "up to 50 options of up to 100 bytes")
		}
		if s.Role != "" && s.Role != "server" && s.Role != "agent" {
			bad(fmt.Sprintf("settings[%d].role", i), "must be server or agent, not %q", s.Role)
		}
		if _, ok := m.Records[s.Moved]; s.Moved != "" && (!ok || s.Required) {
			bad(fmt.Sprintf("settings[%d].moved", i), "one of the module's records tables, for a setting that isn't required")
		}
		s.Label, s.Hint = clip(s.Label, 100), clip(s.Hint, 500)
		if s.Label == "" {
			s.Label = s.Key
		}
	}
	for i := range m.Actions {
		a := &m.Actions[i]
		if !nameRe.MatchString(a.Name) || seen["!"+a.Name] {
			bad(fmt.Sprintf("actions[%d].name", i), "bad or repeated action %q: lowercase letters, digits and dashes", a.Name)
		}
		seen["!"+a.Name] = true
		a.Label = clip(a.Label, 50)
	}
	return errors.Join(errs...)
}

// fixSizes keeps a widget's size and minimum on a grid of up to 12 columns and 50 rows, with the size at
// least the minimum. A missing size is def.
func fixSizes(size, least *[2]int, def [2]int) {
	for i, top := range [2]int{12, 50} {
		if size[i] < 1 || size[i] > top {
			size[i] = def[i]
		}
		least[i] = min(max(least[i], 1), top)
		size[i] = max(size[i], least[i])
	}
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// hideURLPassword is a URL with its password hidden, as GET answers show it; keepURLPassword puts the saved one back
// when that form comes back as it was, so a form shows and saves the URL without having the password. A changed URL
// keeps nothing.
func hideURLPassword(s string) string {
	if u, err := url.Parse(s); err == nil && u.User != nil {
		if _, ok := u.User.Password(); ok {
			return u.Redacted()
		}
	}
	return s
}

func keepURLPassword(in, saved string) string {
	if in != saved && in == hideURLPassword(saved) {
		return saved
	}
	return in
}

// Module is a folder with module.json, an executable named run and optionally widget.js.
type Module struct {
	Manifest
	ID  string // folder name
	Dir string
}

func loadModules(dir string) map[string]*Module {
	mods := map[string]*Module{}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs // run scripts start in their own folder, so a relative path would break
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("modules: %v", err)
		return mods
	}
	for _, e := range entries {
		if !e.IsDir() || !nameRe.MatchString(e.Name()) {
			continue
		}
		if e.Name() == "agent" {
			log.Print("modules: skipping the folder agent, that id is reserved for the agent's built-in module")
			continue
		}
		m, err := loadModule(filepath.Join(dir, e.Name()))
		if err != nil {
			log.Printf("module %s: %v", e.Name(), err)
			continue
		}
		mods[m.ID] = m
	}
	return mods
}

// loadModule loads the module in dir, refusing it for the errors module check reports by the server's rules.
func loadModule(dir string) (*Module, error) {
	m, issues := checkModule(dir, false)
	var errs []error
	for _, is := range issues {
		if !is.Warn {
			errs = append(errs, is)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if miss := m.missing(); len(miss) > 0 {
		m.Blocked = "needs " + strings.Join(miss, ", ") + ", not installed on this machine"
	}
	return m, nil
}

func capabilityInfo(name string) (capability, bool) {
	i := slices.IndexFunc(capabilities, func(c capability) bool { return c.Name == name })
	if i < 0 {
		return capability{}, false
	}
	return capabilities[i], true
}

// onlyFor drops the modules that don't run in this role ("server" or "agent"), then blocks the
// ones that depend on a module that isn't left.
func onlyFor(mods map[string]*Module, role string) map[string]*Module {
	for id, m := range mods {
		if len(m.Runs) > 0 && !slices.Contains(m.Runs, role) {
			delete(mods, id)
		}
	}
	for _, m := range mods {
		if miss := m.absent(func(id string) bool { return mods[id] != nil }); len(miss) > 0 && m.Blocked == "" {
			m.Blocked = "needs other modules that aren't on this machine: " + strings.Join(miss, ", ")
		}
	}
	return mods
}

// absent returns the modules m depends on that has says aren't there.
func (m *Manifest) absent(has func(id string) bool) (out []string) {
	for _, d := range m.Depends {
		if !has(d) {
			out = append(out, d)
		}
	}
	return out
}

// missing returns the required programs that aren't on the PATH.
func (m *Manifest) missing() (out []string) {
	for _, p := range m.Requires {
		if _, err := exec.LookPath(p); err != nil {
			out = append(out, p)
		}
	}
	return out
}

// rowButtons calls fn with each button in a table's columns of buttons, and its key in the table.
func rowButtons(el map[string]any, fn func(k string, b map[string]any)) {
	if optS(el, "element") == "alertList" { // a button for each alert
		list, _ := el["buttons"].([]any)
		for j, b := range list {
			m, _ := b.(map[string]any)
			fn(fmt.Sprintf(".buttons[%d]", j), m)
		}
		return
	}
	if optS(el, "element") != "table" {
		return
	}
	cols, _ := el["columns"].([]any)
	for i, c := range cols {
		c, _ := c.(map[string]any)
		list, _ := c["buttons"].([]any)
		for j, b := range list {
			m, _ := b.(map[string]any)
			fn(fmt.Sprintf(".columns[%d].buttons[%d]", i, j), m)
		}
	}
}

// buttonFeed says whether a button's feed is a feed's id, or {path}s that can make one: {feed}, {host}/power.
func buttonFeed(f any) bool {
	s, _ := f.(string)
	id := tplRe.ReplaceAllString(s, "x")
	return s != "" && (tplRe.FindString(s) == s || validFeed(id) && !strings.HasPrefix(id, "*/"))
}

func (m *Manifest) hasAction(name string) bool {
	return slices.ContainsFunc(m.Actions, func(a Action) bool { return a.Name == name })
}

func (m *Manifest) secret(key string) bool {
	return slices.ContainsFunc(m.Settings, func(s Setting) bool { return s.Key == key && s.Secret })
}

// checkSettings returns the settings to save: known keys only, values trimmed, blanks left out,
// and a blank secret replaced by its old value, unless another setting changed (see Setting.Independent).
// Without a manifest (a module not known here) any valid keys go.
// movedOf is what settings give for a manifest's moved settings, as the old values checkSettings keeps them by: for
// settings that arrive whole rather than as a save (from the server on an agent, a provisioning file, module dev).
func movedOf(m *Manifest, in map[string]string) map[string]string {
	out := map[string]string{}
	if m != nil {
		for _, d := range m.Settings {
			if d.Moved != "" && in[d.Key] != "" {
				out[d.Key] = in[d.Key]
			}
		}
	}
	return out
}

func checkSettings(m *Manifest, in, old map[string]string, role string) (map[string]string, error) {
	if m == nil {
		m = &Manifest{}
		for k := range in {
			if !keyRe.MatchString(k) || len(m.Settings) >= 50 {
				return nil, fmt.Errorf("bad setting %q, or too many", k)
			}
			m.Settings = append(m.Settings, Setting{Key: k, Label: k})
		}
	}
	set := map[string]string{}
	clean := func(v string) string { return strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n")) }
	changed := ""
	for _, def := range m.Settings {
		if !def.Secret && def.Moved == "" && (def.Role == "" || def.Role == role) && clean(in[def.Key]) != old[def.Key] {
			changed = def.Label
			break
		}
	}
	for _, def := range m.Settings {
		if def.Role != "" && def.Role != role {
			continue // the setting is for the module running elsewhere
		}
		if def.Moved != "" { // only the module takes it away, once it's in its records
			if v := old[def.Key]; v != "" {
				set[def.Key] = v
			}
			continue
		}
		v := clean(in[def.Key])
		if v == "" && def.Secret && old[def.Key] != "" { // left blank: keep the saved secret
			if changed != "" && !def.Independent {
				return nil, fmt.Errorf("%s changed, so give %s again: a saved secret doesn't follow changed settings", changed, def.Label)
			}
			v = old[def.Key]
		}
		limit := 4096
		if def.Lines {
			limit = 32 << 10
		}
		switch {
		case strings.ContainsRune(v, 0) || len(v) > limit || !def.Lines && strings.ContainsAny(v, "\r\n"):
			return nil, fmt.Errorf("bad value for %s", def.Label)
		case v == "" && def.Required:
			return nil, fmt.Errorf("%s is required", def.Label)
		case v != "" && len(def.Options) > 0 && !slices.Contains(def.Options, v):
			return nil, fmt.Errorf("%s must be one of: %s", def.Label, strings.Join(def.Options, ", "))
		}
		if v != "" {
			set[def.Key] = v
		}
	}
	return set, nil
}

// checkArgs validates an action's arguments, which come from the API and, on an agent, from the server.
// Line breaks are "\n" only: values arrive as environment variables, where those are safe.
func checkArgs(args map[string]string) error {
	if len(args) > 16 {
		return errors.New("at most 16 arguments")
	}
	for k, v := range args {
		if !keyRe.MatchString(k) || len(v) > 4096 || strings.ContainsAny(v, "\x00\r") {
			return fmt.Errorf("bad argument %q", k)
		}
	}
	return nil
}

// baseEnv is the environment every module gets: where the API is and a token for it, so a
// script can request any feed's data with curl, and its role ("server" or "agent").
func baseEnv(url, token, role string) []string {
	exe, _ := os.Executable()
	env := []string{"LANG=C.UTF-8", "UNIDASH_URL=" + url, "UNIDASH_TOKEN=" + token, "UNIDASH_BIN=" + exe, "UNIDASH_ROLE=" + role}
	for _, k := range []string{"PATH", "HOME", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if os.Getenv("PATH") == "" {
		env = append(env, "PATH=/usr/local/bin:/usr/bin:/bin")
	}
	return env
}

// env adds the module's settings as SETTING_<KEY> variables.
func (m *Module) env(base []string, settings map[string]string) []string {
	env := slices.Clone(base)
	for _, s := range m.Settings {
		if v, ok := settings[s.Key]; ok {
			env = append(env, "SETTING_"+strings.ToUpper(s.Key)+"="+v)
		}
	}
	return env
}

// killGrace is how long a run script has after SIGTERM before it and what it started are killed.
var killGrace = 5 * time.Second

// command prepares the run script. It gets its own process group so that stopping it
// also stops whatever it started.
func (m *Module) command(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, filepath.Join(m.Dir, "run"), args...)
	cmd.Dir = m.Dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = killGrace
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		// after WaitDelay Go kills only the script: this kills what it started too, if that ignored SIGTERM
		time.AfterFunc(cmd.WaitDelay, func() { syscall.Kill(-pid, syscall.SIGKILL) })
		return syscall.Kill(-pid, syscall.SIGTERM)
	}
	return cmd
}

// act runs "run <action>" with its arguments as ARG_<KEY> variables and returns its output.
// On failure the error includes the output.
func (m *Module) act(ctx context.Context, env []string, action string, args map[string]string) (string, error) {
	if !m.hasAction(action) {
		return "", errNotFound
	}
	if m.Blocked != "" {
		return "", errors.New(m.Blocked)
	}
	if m.isTerminal(action) {
		return "", errors.New(action + " opens a terminal: open it from a dashboard")
	}
	if err := checkArgs(args); err != nil {
		return "", err
	}
	env = slices.Clip(env) // shared with the runner and other actions, so append must copy
	for k, v := range args {
		env = append(env, "ARG_"+strings.ToUpper(k)+"="+v)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var out tail
	cmd := m.command(ctx, env, action)
	cmd.Stdout, cmd.Stderr = &out, &out
	if m.returnsJSON(action) { // data for a widget: all of stdout, up to a limit, with errors kept apart
		data := &cappedOutput{max: maxActionData}
		cmd.Stdout = data
		err := cmd.Run()
		if err == nil && data.over {
			err = fmt.Errorf("its answer is over %d MB", maxActionData>>20)
		}
		if err != nil {
			var e struct{ Error string }
			if json.Unmarshal(data.b, &e) == nil && e.Error != "" { // the module's own reason, like a query's syntax error
				return e.Error, errors.New(clip(e.Error, 2048))
			}
			msg := out.String()
			if msg == "" {
				msg = clip(strings.TrimSpace(string(data.b)), 2048)
			}
			return msg, fmt.Errorf("%v: %s", err, msg)
		}
		return string(data.b), nil
	}
	if err := cmd.Run(); err != nil {
		if msg := out.String(); msg != "" {
			return msg, fmt.Errorf("%v: %s", err, msg)
		}
		return "", err
	}
	return out.String(), nil
}

// runner keeps a module's script running. Every line it prints is one message, sent on at once.
// A script that exits is run again after the module's interval, or right away when poked.
type runner struct {
	mod     *Module
	env     []string
	limit   func() int // longest message
	out     func(line []byte)
	fail    func(msg string) // "" means it works again
	poke    chan struct{}
	changed func()       // optional: called when the status below changes
	in      chan []byte  // optional: lines for the script's standard input, pushes from devices (devpush.go)
	queued  atomic.Int64 // bytes waiting in in

	mu       sync.Mutex
	status   string // "active" (the script runs), "idle" (it exited fine) or "crashed" (it failed), until the next run
	err      string // the last error passed to fail
	restarts int    // runs after the first
}

// state returns what the module is doing, for the agent's report.
func (r *runner) state() (status, err string, restarts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status, r.err, r.restarts
}

func (r *runner) set(status string, restarted bool) {
	r.mu.Lock()
	r.status = status
	if restarted {
		r.restarts++
	}
	r.mu.Unlock()
	if r.changed != nil {
		r.changed()
	}
}

func (r *runner) failed(msg string) {
	r.mu.Lock()
	r.err = msg
	r.mu.Unlock()
	r.fail(msg)
}

func newRunner(m *Module, env []string, limit func() int, out func([]byte), fail func(string)) *runner {
	return &runner{mod: m, env: env, limit: limit, out: out, fail: fail, poke: make(chan struct{}, 1), status: "active"}
}

func (r *runner) wake() {
	select {
	case r.poke <- struct{}{}:
	default:
	}
}

// stdinQueue is how many bytes of pushes may wait for a run script to read them; one push always may.
const stdinQueue = 16 << 20

// push queues line for the script's standard input, starting the script now if it isn't running. false: the queue
// is full, as the script doesn't read as fast as pushes come.
func (r *runner) push(line []byte) bool {
	n := int64(len(line))
	if q := r.queued.Add(n); q > n && q > stdinQueue {
		r.queued.Add(-n)
		return false
	}
	select {
	case r.in <- line:
	default:
		r.queued.Add(-n)
		return false
	}
	r.wake() // also when it runs: if it's exiting, it runs again for the line
	return true
}

func (r *runner) run(ctx context.Context) {
	wait := time.Duration(r.mod.Interval * float64(time.Second))
	if wait <= 0 {
		wait = 5 * time.Second // a script meant to run forever stopped: restart it soon
	}
	failed := false
	for i := 0; ; i++ {
		r.set("active", i > 0)
		err := r.once(ctx)
		if ctx.Err() != nil {
			return
		}
		status := "idle"
		if err != nil {
			r.failed(err.Error())
			status = "crashed"
		} else if failed {
			r.failed("")
		}
		r.set(status, false)
		failed = err != nil
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-r.poke:
		}
	}
}

func (r *runner) once(ctx context.Context) error {
	cmd := r.mod.command(ctx, r.env)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr tail
	cmd.Stderr = &stderr
	var stdin io.WriteCloser
	if r.in != nil {
		if stdin, err = cmd.StdinPipe(); err != nil {
			return err
		}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if stdin != nil {
		done := make(chan struct{})
		defer close(done)
		go func() { // Wait closes stdin once the script exits, which ends a write it doesn't read
			for {
				select {
				case line := <-r.in:
					r.queued.Add(-int64(len(line)))
					if _, err := stdin.Write(line); err != nil {
						return
					}
				case <-done:
					return
				}
			}
		}()
	}
	limit := r.limit()
	eachLine(bufio.NewReaderSize(stdout, 64<<10), limit, func(line []byte, tooLong bool) bool {
		if tooLong {
			r.failed(fmt.Sprintf("dropped a message over the %d byte limit", limit))
		} else {
			r.out(toJSON(line))
		}
		return true
	})
	if err := cmd.Wait(); err != nil {
		if msg := stderr.String(); msg != "" {
			return fmt.Errorf("%v: %s", err, msg)
		}
		return err
	}
	return nil
}

// eachLine calls fn with every non-empty line of br, without its line ending, until fn returns
// false. A line longer than max is passed cut to max bytes with tooLong set.
func eachLine(br *bufio.Reader, max int, fn func(line []byte, tooLong bool) bool) error {
	var long []byte // a line that didn't fit in br's buffer
	for {
		chunk, err := br.ReadSlice('\n')
		line := chunk
		if long != nil || err == bufio.ErrBufferFull {
			if len(long) <= max {
				long = append(long, chunk...)
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			line, long = long, nil
		}
		line = bytes.TrimRight(line, "\r\n")
		ok := true
		if len(line) > max {
			ok = fn(line[:max], true)
		} else if len(line) > 0 {
			ok = fn(line, false)
		}
		if !ok || err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// toJSON returns line if it is JSON, or else line as a JSON string. Carriage returns become
// spaces because they would split a server-sent event.
func toJSON(line []byte) []byte {
	if !json.Valid(line) {
		b, _ := json.Marshal(string(line))
		return b
	}
	if bytes.IndexByte(line, '\r') >= 0 {
		return bytes.ReplaceAll(line, []byte{'\r'}, []byte{' '})
	}
	return line
}

// tail keeps the last 2 KB written to it.
// maxActionData is the most an action that returns data may print: under the 4 MB message
// limit even once quoted, as an agent sends it back.
const maxActionData = 2 << 20

func (m *Manifest) returnsJSON(action string) bool {
	for _, a := range m.Actions {
		if a.Name == action {
			return a.Returns == "json"
		}
	}
	return false
}

// cacheFor is how long an action's answers may be reused: 0 for most.
func (m *Manifest) cacheFor(action string) time.Duration {
	for _, a := range m.Actions {
		if a.Name == action {
			return time.Duration(a.Cache) * time.Second
		}
	}
	return 0
}

// cappedOutput keeps what's written up to max bytes, and notes when there was more.
type cappedOutput struct {
	b    []byte
	max  int
	over bool
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	if room := c.max - len(c.b); len(p) > room {
		c.b, c.over = append(c.b, p[:max(room, 0)]...), true
	} else {
		c.b = append(c.b, p...)
	}
	return len(p), nil
}

type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2048 {
		t.b = t.b[len(t.b)-2048:]
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.b)) }
