package unidash

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shippedCopy copies the module id of UniDash-Modules into a temporary folder, as a test's own to change.
func shippedCopy(t *testing.T, id string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), id)
	if err := os.CopyFS(dst, os.DirFS(filepath.Join(modulesRepo(t), id))); err != nil {
		t.Fatal(err)
	}
	return dst
}

// has says whether issues has one at key whose text holds what, an error or with warn a warning.
func has(issues []issue, file, key, what string, warn bool) bool {
	for _, is := range issues {
		if is.File == file && is.Key == key && is.Warn == warn && strings.Contains(is.Msg, what) {
			return true
		}
	}
	return false
}

// The shipped modules pass module check: no errors, and they still load as the server loads them.
func TestModuleCheckShipped(t *testing.T) {
	for _, id := range []string{"system", "power", "scheduler", "probe", "load", "logs", "otlp", "influxdb"} {
		dir := shippedCopy(t, id)
		m, issues := checkModule(dir, true)
		for _, is := range issues {
			if !is.Warn {
				t.Errorf("%s: %v", id, is)
			}
		}
		if m == nil || m.API == 0 && !has(issues, "module.json", "api", `add "api": 1`, true) {
			t.Errorf("%s: no warning to add api: %v", id, issues)
		}
		if _, err := loadModule(dir); err != nil {
			t.Errorf("%s doesn't load: %v", id, err)
		}
	}
}

func TestModuleCheckBroken(t *testing.T) {
	dir := t.TempDir()
	d := writeModule(t, dir, "broken", `{"api": 1, "name": "Broken", "setings": [], "keep": 200000,
		"settings": [{"key": "Bad Key", "label": "x", "role": "both", "hnt": "x"}],
		"actions": [{"name": "go", "label": "Go", "returns": "text"}],
		"capabilities": ["everything"], "size": [20, 2],
		"table": {"cpu": "real", "t": "int"}, "history": {"key": ["cpu"]},
		"report": [{"element": "bar", "vlaue": "cpu"}, {"element": "chart", "series": ["mem"]},
			{"element": "text", "text": "x"}, {"element": "stat", "value": "{cpu}"}, {"element": "sparkle"}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/usr/bin/env no-such-python\r\nexec python3 helper.py\n"), 0o755)
	os.WriteFile(filepath.Join(d, "widget.js"), []byte(`import x from "./lib.js"; export class other extends HTMLElement {}`), 0o644)
	m, issues := checkModule(d, true)
	if m == nil {
		t.Fatal(issues)
	}
	for _, want := range []struct {
		file, key, what string
		warn            bool
	}{
		{"module.json", "layout", `"sparkle" isn't one of the layout elements`, false}, // the server's rules
		{"module.json", "actions[0].returns", "must be json", false},
		{"module.json", "capabilities[0]", `"everything"`, false},
		{"module.json", "table", `bad column name "t"`, false},
		{"module.json", "history.key[0]", "isn't a text column", false},
		{"module.json", "settings[0].key", `"Bad Key"`, false},
		{"module.json", "settings[0].role", "server or agent", false},
		{"module.json", "setings", "isn't a key", false}, // api 1: unknown keys are errors
		{"module.json", "settings[0].hnt", "isn't a key", false},
		{"module.json", "version", "give it a version", true},
		{"module.json", "size", "off the grid", true},
		{"module.json", "keep", "1 to 100000", true},
		{"module.json", "report", "call it layout", true},
		{"module.json", "report[0].vlaue", "isn't an option", true},
		{"module.json", "report[1]", "isn't a number column", true},
		{"module.json", "report[3]", `"{cpu}" isn't a path`, true},
		{"widget.js", "", "never used", true},
		{"widget.js", "", "only widget.js is served", false},
		{"run", "", "carriage return", false},
		{"run", "", "no-such-python isn't on this machine's PATH", true},
		{"module.json", "requires", "list no-such-python", true},
		{"run", "", "names helper.py", true},
	} {
		if !has(issues, want.file, want.key, want.what, want.warn) {
			t.Errorf("no %s %s %q (warn %v) in:\n%v", want.file, want.key, want.what, want.warn, issues)
		}
	}
	if _, err := loadModule(d); err == nil || !strings.Contains(err.Error(), "settings[0].role") || strings.Contains(err.Error(), "setings") {
		t.Errorf("the server should refuse it for its rules only, all of them: %v", err)
	}

	// api 0: unknown keys are only warnings, and the server loads it; a newer api is refused with what to do
	old := writeModule(t, dir, "old", `{"name": "Old", "reprot": []}`)
	if _, issues := checkModule(old, true); !has(issues, "module.json", "reprot", "isn't a key", true) {
		t.Errorf("api 0: %v", issues)
	}
	newer := writeModule(t, dir, "newer", `{"api": 2, "name": "Newer"}`)
	if _, err := loadModule(newer); err == nil || !strings.Contains(err.Error(), "needs a newer UniDash") {
		t.Errorf("api 2 loaded: %v", err)
	}
	typed := writeModule(t, dir, "typed", `{"name": "Typed", "keep": "many"}`)
	if m, issues := checkModule(typed, true); m != nil || !has(issues, "module.json", "keep", "must be a number", false) {
		t.Errorf("a string for keep: %v", issues)
	}
	plain := writeModule(t, dir, "plain", `{"api": 1, "version": "1", "capabilities": ["read"], "layout": [{"element": "text", "text": "hi"}]}`)
	os.WriteFile(filepath.Join(plain, "run"), []byte("echo '{}'\n"), 0o755)
	if _, issues := checkModule(plain, true); !has(issues, "run", "", "without a #! line", false) || len(issues) != 1 {
		t.Errorf("a script without #!: %v", issues)
	}
	os.Chmod(filepath.Join(plain, "run"), 0o644)
	if _, err := loadModule(plain); err == nil || !strings.Contains(err.Error(), "not executable") {
		t.Errorf("run not executable: %v", err)
	}

	// buttons, selects and inputs: the server refuses one that names no action of the module, or fills no argument
	inputs := writeModule(t, dir, "inputs", `{"api": 1, "actions": [{"name": "go", "label": "Go"}], "widgets": [{"name": "a"}, {"name": "b",
		"layout": [{"element": "row", "items": [{"element": "input", "arg": "who"}, {"element": "select", "options": ["x"]}, {"element": "button", "action": "go"}]},
			{"element": "button", "action": "stop"}]}]}`)
	_, issues = checkModule(inputs, false)
	if len(issues) != 2 || !has(issues, "module.json", "widgets[1].layout[0].items[1].arg", "a select needs the argument", false) ||
		!has(issues, "module.json", "widgets[1].layout[1].action", `"stop" isn't one of the module's actions`, false) {
		t.Errorf("inputs: %v", issues)
	}
	if _, err := loadModule(inputs); err == nil {
		t.Error("a button for no action loaded")
	}

	// a table's buttons, each row's: the module's actions, on a feed of it or {path}s making one, their options and
	// the row's paths checked
	rows := writeModule(t, dir, "rows", `{"api": 1, "actions": [{"name": "on", "label": "On"}], "options": [{"key": "buttons", "options": ["on"], "multiple": true}],
		"layout": [{"element": "table", "rows": "pcs", "columns": [{"key": "name"}, {"label": "", "buttons": [
			{"label": "On {name}", "action": "on", "feed": "{feed}", "confirm": "On {name}?", "args": {"pc": "{name}"}, "when": {"opt.buttons": "on", "state": "off"}},
			{"action": "on", "feed": "{agent}/power"}, {"action": "on", "feed": "desk/power"},
			{"action": "off", "feed": "*/power", "lable": "x", "args": {"x": "{a..b}"}, "when": {"opt.gone": 1}}]},
			{"label": "", "buttons": {"action": "on"}}]}]}`)
	_, issues = checkModule(rows, true)
	for _, want := range []struct {
		key, what string
		warn      bool
	}{
		{"layout[0].columns[1].buttons[3].action", `"off" isn't one of the module's actions`, false},
		{"layout[0].columns[1].buttons[3].feed", "is a feed of the module", false},
		{"layout[0].columns[2].buttons", "is a list of buttons", false},
		{"layout[0].columns[1].buttons[3].lable", "isn't an option", true},
		{"layout[0]", `"a..b" isn't a path`, true},
		{"layout[0]", "reads opt.gone", true},
	} {
		if !has(issues, "module.json", want.key, want.what, want.warn) {
			t.Errorf("rows: no %s %q (warn %v) in:\n%v", want.key, want.what, want.warn, issues)
		}
	}
	for _, is := range issues {
		if strings.Contains(is.Key, "buttons[0]") || strings.Contains(is.Key, "buttons[1]") || strings.Contains(is.Key, "buttons[2]") || strings.Contains(is.Msg, "opt.buttons") {
			t.Errorf("rows: a good button: %v", is)
		}
	}

	// module.sig: checked when it's there
	signed := writeModule(t, dir, "signed", `{"api": 1, "name": "Signed", "version": "1", "capabilities": ["read"]}`)
	_, priv := publisherKey(t)
	sm, _ := loadModule(signed)
	if err := signModule(sm, "me", priv); err != nil {
		t.Fatal(err)
	}
	if _, issues := checkModule(signed, true); has(issues, sigFile, "", "", false) {
		t.Errorf("a good signature: %v", issues)
	}
	os.WriteFile(filepath.Join(signed, "run"), []byte("#!/bin/sh\necho changed\n"), 0o755)
	if _, issues := checkModule(signed, true); !has(issues, sigFile, "", "changed since it was signed", false) {
		t.Errorf("a broken signature: %v", issues)
	}
}

// Options, choices, tables from arrays and keys of one table: the example in docs/modules.md passes, mistakes don't.
func TestModuleCheckOptions(t *testing.T) {
	dir := t.TempDir()
	good := writeModule(t, dir, "disks", `{"api": 1, "name": "Disks", "version": "1", "capabilities": ["read"],
		"tables": {"filesystems": {"from": "filesystems", "columns": {"mount": "text", "used": "int", "size": "int"}}},
		"history": {"key": ["filesystems/mount"]},
		"options": [{"key": "style", "label": "Style", "options": [["bars", "Bars"], ["gauges", "Gauges"]], "default": "bars"},
			{"key": "metrics", "label": "Chart", "multiple": true, "options": [["filesystems/used", "Used"], ["filesystems/size", "Size"]], "default": ["filesystems/used"]}],
		"choices": [{"key": "disk", "label": "Disk", "show": "menu", "from": "filesystems", "value": "mount", "text": "{mount}"},
			{"key": "past", "label": "Was", "from": "history:filesystems/mount"}],
		"layout": [{"element": "list", "rows": "filesystems", "item": {"label": "{mount}"}, "when": {"opt.style": "bars"}},
			{"element": "chart", "series": {"keys": "opt.metrics", "where": {"mount": "{opt.disk}"}}},
			{"element": "chart", "series": [{"key": "filesystems/used", "each": "mount", "label": "{mount}"}]},
			{"element": "sparkline", "value": "filesystems/used", "where": {"mount": "{opt.past}"}}]}`)
	os.WriteFile(filepath.Join(good, "run"), []byte("#!/bin/sh\necho '{}'\n"), 0o755)
	if _, issues := checkModule(good, true); len(issues) > 0 {
		t.Errorf("the example: %v", issues)
	}
	bad := writeModule(t, dir, "bad", `{"api": 1, "name": "Bad", "version": "1", "capabilities": ["read"],
		"tables": {"fs": {"from": "a..b", "columns": {"mount": "text", "used": "int"}}}, "history": {"key": ["fs/used", "nope/x"]},
		"widgets": [{"name": "a", "options": [{"key": "Bad"}, {"key": "x", "options": ["a"], "type": "text"}, {"key": "y", "type": "number", "default": "ten"},
			{"key": "z", "options": ["a", "b"], "default": "c", "show": "menu"}, {"key": "w", "type": "bool", "multiple": true}],
			"choices": [{"key": "c", "from": "history:fs/mount", "show": "side"}, {"key": "d", "options": [1, [2, "Two"], {"no": 1}]}],
			"layout": [{"element": "text", "text": "{opt.nope}", "when": {"opt.gone": 1}},
				{"element": "chart", "series": [{"key": "fs/used", "each": "mount"}]}]}]}`)
	os.WriteFile(filepath.Join(bad, "run"), []byte("#!/bin/sh\necho '{}'\n"), 0o755)
	_, issues := checkModule(bad, true)
	for _, want := range []struct{ key, what string }{
		{"tables.fs.from", "a path to an array"},
		{"history.key[0]", "isn't a text column"},
		{"history.key[1]", "isn't a text column"},
		{"widgets[0].options[0].key", `"Bad"`},
		{"widgets[0].options[0]", "give it one of options"},
		{"widgets[0].options[1]", "give it one of options"},
		{"widgets[0].options[2].default", "isn't a value it can have"},
		{"widgets[0].options[3].default", "isn't a value it can have"},
		{"widgets[0].options[3].show", "for choices"},
		{"widgets[0].options[4].multiple", "is for lists"},
		{"widgets[0].choices[0].from", "fs/mount isn't one of the history's keys"},
		{"widgets[0].choices[0].show", "is bar or menu"},
		{"widgets[0].choices[1].options[2]", "a value, or [value, label]"},
	} {
		if !has(issues, "module.json", want.key, want.what, false) {
			t.Errorf("no error %s %q in:\n%v", want.key, want.what, issues)
		}
	}
	for _, want := range []struct{ key, what string }{
		{"widgets[0].layout[0]", "reads opt.nope"},
		{"widgets[0].layout[0]", "reads opt.gone"},
		{"widgets[0].layout[1].series[0]", "fs/mount isn't one of the history's keys"},
	} {
		if !has(issues, "module.json", want.key, want.what, true) {
			t.Errorf("no warning %s %q in:\n%v", want.key, want.what, issues)
		}
	}
}

// testIn runs module test on dir with o, its preview in a temporary folder, and returns whether it passed and what
// it printed.
func testIn(t *testing.T, dir string, o testOpts) (bool, string) {
	t.Helper()
	if o.dur == 0 {
		o.dur = 3 * time.Second
	}
	o.bin = "/bin/false" // never this test binary: a module calling unidash would run the tests again
	var out bytes.Buffer
	ok := testModule(&out, dir, o)
	return ok, out.String()
}

// The system and power modules, run as an agent runs them: their messages fit their tables, the preview draws, and
// power's test.json cases pass and fail as they should (only actions that fail before doing anything).
func TestModuleTestShipped(t *testing.T) {
	t.Parallel()
	dir := shippedCopy(t, "system")
	pngPath := filepath.Join(t.TempDir(), "preview.png")
	ok, out := testIn(t, dir, testOpts{role: "agent", settings: map[string]string{"every": "1"}, preview: pngPath, pdf: true})
	m, err := loadModule(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !strings.Contains(out, fmt.Sprintf("drew %d widgets", len(m.Widgets))) || strings.Contains(out, "error:") {
		t.Fatalf("system:\n%s", out)
	}
	f, err := os.Open(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	if img, err := png.Decode(f); err != nil || img.Bounds().Dx() != 1200 {
		t.Errorf("preview: %v", err)
	}
	f.Close()
	if b, err := os.ReadFile(strings.TrimSuffix(pngPath, ".png") + ".pdf"); err != nil || !bytes.HasPrefix(b, []byte("%PDF")) {
		t.Errorf("no PDF: %v", err)
	}

	dir = shippedCopy(t, "power") // its own test.json: actions that fail before doing anything, and what it prints
	var cases struct{ Cases []json.RawMessage }
	if b, err := os.ReadFile(filepath.Join(dir, "test.json")); err != nil || json.Unmarshal(b, &cases) != nil || len(cases.Cases) == 0 {
		t.Fatalf("power's test.json: %v", err)
	}
	if ok, out := testIn(t, dir, testOpts{role: "agent", dur: 2 * time.Second}); !ok || strings.Count(out, "\nok    ") != len(cases.Cases) {
		t.Fatalf("power:\n%s", out)
	}
	os.WriteFile(filepath.Join(dir, "test.json"), []byte(`{"cases": [{"name": "wrong", "role": "agent", "for": "2s", "expect": {"values": {"online": false}}}]}`), 0o644)
	if ok, out := testIn(t, dir, testOpts{role: "agent", dur: time.Second}); ok || !strings.Contains(out, "FAIL  wrong") || !strings.Contains(out, "the last had true, not false") {
		t.Fatalf("power, failing on purpose:\n%s", out)
	}
}

// A module's messages are checked against its tables, logs, traces and profiles, and its layout's paths.
func TestModuleTestMessages(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := writeModule(t, dir, "rows", `{"api": 1, "version": "1", "capabilities": ["read"], "keep": 5,
		"table": {"cpu": "real", "host": "text"},
		"layout": [{"element": "stat", "value": "cpu"}, {"element": "text", "text": "{hots}"}, {"element": "text", "text": "{gone}", "when": "gone"}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte(`#!/bin/sh
echo '{"cpu": 1.5, "host": "a"}'
echo '{"cpu": "n/a", "host": "a"}'
echo '{"other": 1}'
echo 'not json'
`), 0o755)
	ok, out := testIn(t, d, testOpts{preview: filepath.Join(t.TempDir(), "p.png")})
	for _, want := range []string{
		"4 messages", "it exited by itself",
		`error: message 2: not saved: cpu must be real, not "n/a"`,
		"warning: message 3: has none of its table's columns",
		"error: message 4: not saved: only JSON objects can be saved",
		"warning: layout[1]: hots is in none of the messages",
		"drew 1 widget",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if ok || strings.Contains(out, "gone") {
		t.Errorf("passed, or warned about an element its when hides:\n%s", out)
	}

	d = writeModule(t, dir, "lines", `{"api": 1, "version": "1", "capabilities": ["read"], "logs": {"labels": {"job": "", "unit": ""}},
		"traces": {}, "layout": [{"element": "logs", "source": "job"}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte(`#!/bin/sh
echo '{"line": "ok", "level": "info", "labels": {"job": "x"}, "ts": "2026-11-17T10:00:00Z"}'
echo '{"lines": [{"msg": "no line"}, {"line": "bad time", "ts": "yesterday", "level": "loud"}]}'
echo 'plain text is a line too'
echo '{"spans": [{"trace_id": "0123456789abcdef0123456789abcdef", "span_id": "0123456789abcdef", "name": "GET /", "start": 1763373600000000000, "dur": 1000}]}'
echo '{"spans": [{"trace_id": "nope", "span_id": "0123456789abcdef", "name": "x", "start": 1, "dur": 1}]}'
echo '{"profiles": [{"pprof": "not base64!"}]}'
sleep 30
`), 0o755)
	ok, out = testIn(t, d, testOpts{dur: 1500 * time.Millisecond})
	for _, want := range []string{
		"warning: message 2: has no line: the whole message is kept as its line",
		"warning: message 2: ts yesterday isn't a time UniDash reads",
		`warning: message 2: level "loud" isn't one UniDash knows`,
		"error: message 5: 1 of 1 spans refused: a span needs a trace id",
		`error: message 6: has profiles, but module.json doesn't declare "profiles"`,
		"note: no line had the labels unit",
		"it was still running, and stopped",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if ok || strings.Contains(out, "message 1:") || strings.Contains(out, "message 3:") || strings.Contains(out, "message 4:") {
		t.Errorf("good lines and spans weren't taken as such:\n%s", out)
	}

	// a table from an array: a row per element, checked one by one, and a preview of each disk's history
	d = writeModule(t, dir, "arrays", `{"api": 1, "version": "1", "capabilities": ["read"], "history": {"key": ["fs/mount"]},
		"tables": {"fs": {"from": "fs", "columns": {"mount": "text", "used": "int"}}},
		"layout": [{"element": "chart", "series": [{"key": "fs/used", "each": "mount"}]}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte(`#!/bin/sh
echo '{"fs": [{"mount": "/", "used": 1}, {"mount": "/home", "used": 2}]}'
echo '{"fs": [{"mount": "/", "used": "full"}]}'
printf '{"fs": [' ; i=0; while [ $i -lt 256 ]; do printf '{"mount": "x", "used": 1},'; i=$((i+1)); done; echo '{}]}'
`), 0o755)
	_, out = testIn(t, d, testOpts{preview: filepath.Join(t.TempDir(), "p.png")})
	for _, want := range []string{
		`error: message 2: not saved: fs.0.used must be int, not "full"`,
		"warning: message 3: fs has 257 elements: table fs saves the first 256",
		"drew 1 widget",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

// test.json's cases: settings, an action's text or JSON answer, values, matches, expected errors; a misspelled
// expectation fails instead of checking nothing.
func TestModuleTestCases(t *testing.T) {
	t.Parallel()
	d := writeModule(t, t.TempDir(), "cases", `{"api": 1, "version": "1", "capabilities": ["control"],
		"settings": [{"key": "word", "label": "Word", "hint": "Default hi"}],
		"actions": [{"name": "say", "label": "Say"}, {"name": "data", "label": "Data", "returns": "json"}, {"name": "fail", "label": "Fail"}],
		"layout": [{"element": "text", "text": "{word}"}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte(`#!/bin/sh
case $1 in
say) echo "you said $ARG_WHAT"; exit ;;
data) echo '{"n": 3, "list": [{"k": "v"}]}'; exit ;;
fail) echo "no way" >&2; exit 1 ;;
esac
[ "$SETTING_WORD" = crash ] && { echo "crashed on purpose" >&2; exit 3; }
echo "{\"word\": \"${SETTING_WORD:-hi}\", \"n\": 2, \"role\": \"$UNIDASH_ROLE\", \"state\": \"$UNIDASH_STATE\"}"
sleep 30
`), 0o755)
	write := func(cases string) {
		os.WriteFile(filepath.Join(d, "test.json"), []byte(`{"cases": [`+cases+`]}`), 0o644)
	}
	write(`{"name": "default", "expect": {"values": {"word": "hi", "n": 2, "role": "server"}, "match": {"state": "^/"}}},
		{"name": "setting", "settings": {"word": "yo"}, "role": "agent", "expect": {"values": {"word": "yo", "role": "agent"}}},
		{"name": "say", "action": "say", "args": {"what": "this"}, "expect": {"output": "^you said this$"}},
		{"name": "data", "action": "data", "expect": {"values": {"n": 3}, "fields": ["list.0.k"]}},
		{"name": "fails", "action": "fail", "expect": {"error": "no way"}},
		{"name": "crashes", "settings": {"word": "crash"}, "expect": {"error": "on purpose"}}`)
	start := time.Now()
	ok, out := testIn(t, d, testOpts{dur: time.Second, preview: ""})
	if !ok || strings.Count(out, "\nok    ") != 6 {
		t.Fatalf("cases:\n%s", out)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("cases didn't end once they held: %s", time.Since(start))
	}
	write(`{"name": "a", "expect": {"values": {"word": "no"}}, "for": "1s"},
		{"name": "b", "action": "fail", "expect": {"output": "x"}, "for": "1s"},
		{"name": "c", "action": "say", "expect": {"error": "x"}, "for": "1s"},
		{"name": "d", "settings": {"word": "crash"}}`)
	ok, out = testIn(t, d, testOpts{dur: time.Second})
	for _, want := range []string{
		`FAIL  a (`, `no message has word like that; the last had "hi", not "no"`,
		`FAIL  b (`, "the action fail failed", `FAIL  c (`, "expected the action say to fail",
		`FAIL  d (`, "the run failed: exit status 3: crashed on purpose",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if ok {
		t.Error("failing cases passed")
	}
	write(`{"name": "typo", "expect": {"valeus": {"word": "hi"}}}`)
	if ok, out = testIn(t, d, testOpts{dur: time.Second}); ok || !strings.Contains(out, `unknown field "valeus"`) {
		t.Errorf("a misspelled expectation:\n%s", out)
	}
}

// The fake API answers the module's own feed and actions with its token, and nothing else.
func TestModuleTestFakeAPI(t *testing.T) {
	d := writeModule(t, t.TempDir(), "api", `{"name": "API", "keep": 2, "actions": [{"name": "ping", "label": "Ping"}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n[ \"$1\" = ping ] && echo pong\n"), 0o755)
	m, err := loadModule(d)
	if err != nil {
		t.Fatal(err)
	}
	a, err := startFakeAPI(m, "server/api")
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	a.setEnv(baseEnv(a.url, a.token, "server"))
	for _, msg := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`} {
		a.add([]byte(msg))
	}
	call := func(method, path, token string) (int, string) {
		req, _ := http.NewRequest(method, a.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	for _, c := range []struct {
		method, path, token string
		code                int
		body                string
	}{
		{"GET", "/api/feeds/server/api", a.token, 200, `"data":[{"n":2},{"n":3}]`},
		{"GET", "/api/feeds/server/api", "wrong", 401, "UNIDASH_TOKEN"},
		{"GET", "/api/feeds/desk/system", a.token, 404, "only this module's own feed"},
		{"GET", "/api/feeds", a.token, 200, `"id":"server/api"`},
		{"POST", "/api/feeds/server/api/actions/ping", a.token, 200, "pong"},
		{"POST", "/api/feeds/server/api/actions/nope", a.token, 404, "no action"},
		{"POST", "/api/feeds/server/api/refresh", a.token, 202, ""},
		{"GET", "/api/history?feed=server/api", a.token, 200, `"points":[]`},
		{"GET", "/api/query?q=x", a.token, 200, `"lines":[]`},
		{"GET", "/api/dashboards", a.token, 404, "not in unidash module test's API"},
	} {
		if code, body := call(c.method, c.path, c.token); code != c.code || !strings.Contains(body, c.body) {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	var out bytes.Buffer
	tt := &tester{w: &out}
	a.report(tt)
	if !strings.Contains(out.String(), "GET /api/feeds/server/api → 200") || !strings.Contains(out.String(), "without its token") || tt.warns != 1 {
		t.Errorf("report: %s", out.String())
	}
}

// What unidash module new writes passes check and test as written.
func TestModuleTestScaffolds(t *testing.T) {
	t.Parallel()
	for kind := range scaffolds {
		dir := filepath.Join(t.TempDir(), "my-"+kind)
		if err := newModule(dir, kind); err != nil {
			t.Fatal(err)
		}
		if _, issues := checkModule(dir, true); len(issues) > 0 {
			t.Errorf("%s: %v", kind, issues)
		}
		if ok, out := testIn(t, dir, testOpts{dur: 1500 * time.Millisecond, preview: filepath.Join(t.TempDir(), "p.png")}); !ok || strings.Contains(out, "warning:") {
			t.Errorf("%s:\n%s", kind, out)
		}
	}
}
