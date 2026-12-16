package unidash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Custom elements expand when a module loads, the same again when loaded twice, and wrong ones are errors there.
func TestCustomElements(t *testing.T) {
	load := func(manifest string) (*Manifest, error) {
		var m Manifest
		if err := json.Unmarshal([]byte(manifest), &m); err != nil {
			t.Fatal(err)
		}
		return &m, m.check("x")
	}
	m, err := load(`{"name": "x", "actions": [{"name": "go"}],
		"elements": {
			"pct-bar": {"params": {"value": null, "warn": 80}, "layout": [{"element": "bar", "value": "{param.value}", "warn": "{param.warn}"}]},
			"two-bars": {"params": {"a": null, "b": null}, "layout": [{"element": "pct-bar", "value": "{param.a}"}, {"element": "pct-bar", "value": "{param.b}", "warn": 90}]},
			"core-grid": {"script": true, "params": {"cores": "{coreUse}"}, "fallback": [{"element": "pct-bar", "value": "cpu"}]}},
		"layout": [{"element": "two-bars", "a": "cpu", "b": "mem", "when": "mem"}, {"element": "row", "items": [{"element": "core-grid"}]}],
		"widgets": [{"name": "w", "layout": [{"element": "pct-bar", "value": "gpu", "when": "gpu"}]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"element":"col","items":[{"element":"bar","value":"cpu","warn":80},{"element":"bar","value":"mem","warn":90}],"when":"mem"},` +
		`{"element":"row","items":[{"element":"script","items":[{"element":"bar","value":"cpu","warn":80}],"name":"core-grid","params":{"cores":"{coreUse}"}}]}]`
	if got, _ := json.Marshal(m.Layout); string(got) != want {
		t.Errorf("layout:\n got %s\nwant %s", got, want)
	}
	if got, _ := json.Marshal(m.Widgets[0].Layout); string(got) != `[{"element":"bar","value":"gpu","warn":80,"when":"gpu"}]` {
		t.Errorf("widget's layout: %s", got)
	}
	again, _ := json.Marshal(m) // a manifest an agent sends is checked again
	m2, err := load(string(again))
	if err != nil {
		t.Fatal(err)
	}
	if a, b := fmt.Sprint(m.Layout), fmt.Sprint(m2.Layout); a != b {
		t.Errorf("checked twice:\n%s\n%s", a, b)
	}

	loop := `{"element": "a-a"}`
	for i := 0; i < 4; i++ {
		loop = fmt.Sprintf(`{"element": "row", "items": [%s, %s, %s, %s, %s, %s]}`, loop, loop, loop, loop, loop, loop)
	}
	for _, c := range []struct{ elements, layout, want string }{
		{`{"bad": {"params": {}, "layout": [{"element": "text"}]}}`, `[]`, "with a dash"},
		{`{"a-a": {"params": {}}}`, `[]`, "a template needs a layout"},
		{`{"a-a": {"script": true, "layout": [{"element": "text"}]}}`, `[]`, "not a layout"},
		{`{"a-a": {"params": {"when": 1}, "layout": [{"element": "text"}]}}`, `[]`, "isn't a parameter name"},
		{`{"a-a": {"params": {}, "layout": [{"element": "text", "text": "{param.nope}"}]}}`, `[]`, "{param.nope} isn't one of its params"},
		{`{"a-a": {"params": {"v": null}, "layout": [{"element": "text"}]}}`, `[{"element": "a-a"}]`, `a-a needs "v"`},
		{`{"a-a": {"params": {}, "layout": [{"element": "text"}]}}`, `[{"element": "a-a", "v": 1}]`, `"v" isn't one of its params`},
		{`{"a-a": {"params": {}, "layout": [{"element": "b-b"}]}, "b-b": {"params": {}, "layout": [{"element": "a-a"}]}}`, `[{"element": "a-a"}]`, "a-a uses itself (a-a → b-b → a-a)"},
		{`{"a-a": {"params": {}, "layout": [` + strings.Repeat(`{"element": "text"},`, 5) + `{"element": "text"}]}}`, `[` + loop + `]`, "more than 1000 elements"},
		{`{"a-a": {"params": {}, "layout": [{"element": "nope"}]}}`, `[{"element": "a-a"}]`, `"nope" isn't one of the layout elements`},
		{`{}`, `[{"element": "script", "name": "a-a"}]`, `"a-a" isn't one of the module's script elements`},
	} {
		_, err := load(`{"name": "x", "elements": ` + c.elements + `, "layout": ` + c.layout + `}`)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: want %q, got %v", c.elements, c.layout, c.want, err)
		}
	}
}

// module check: script elements need elements.js, which exports them by name; unused elements are said.
func TestModuleCheckElements(t *testing.T) {
	dir := t.TempDir()
	d := writeModule(t, dir, "ring", `{"api": 1, "name": "Ring", "version": "1", "capabilities": ["read"],
		"elements": {"load-ring": {"script": true, "params": {"value": "{load}"}, "fallbak": []}, "spare-part": {"params": {}, "layout": [{"element": "divider"}]}},
		"layout": [{"element": "load-ring"}]}`)
	m, issues := checkModule(d, true)
	for _, want := range []struct {
		file, key, what string
		warn            bool
	}{
		{"module.json", "elements", "need elements.js", false},
		{"module.json", "elements.spare-part", "no layout uses it", true},
		{"module.json", "elements.load-ring.fallbak", "a typo?", false},
	} {
		if !has(issues, want.file, want.key, want.what, want.warn) {
			t.Errorf("want %+v in %v", want, issues)
		}
	}
	if m.ElementsJS {
		t.Error("ElementsJS without elements.js")
	}
	os.WriteFile(filepath.Join(d, "elements.js"), []byte("import x from './x.js';\nexport const y = 1;\n"), 0o644)
	m, issues = checkModule(d, true)
	for _, want := range []string{"export default an object", "doesn't name load-ring", "only elements.js is served"} {
		if !strings.Contains(fmt.Sprint(issues), want) {
			t.Errorf("want %q in %v", want, issues)
		}
	}
	if !m.ElementsJS {
		t.Error("elements.js not seen")
	}
}
