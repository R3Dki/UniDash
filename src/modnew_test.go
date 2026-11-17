package unidash

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every kind "unidash module new" writes loads as the server loads modules, and runs: its messages are JSON with
// the fields its table or logs declare, and the action kind's action answers.
func TestModuleNewKinds(t *testing.T) {
	t.Parallel()
	for kind := range scaffolds {
		t.Run(kind, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "my-"+kind)
			if err := newModule(dir, kind); err != nil {
				t.Fatal(err)
			}
			m, err := loadModule(dir)
			if err != nil {
				t.Fatal(err)
			}
			if m.Blocked != "" {
				t.Fatalf("blocked: %s", m.Blocked)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "module.json"))
			var top map[string]any
			json.Unmarshal(raw, &top)
			if top["api"] != 1.0 || top["layout"] == nil {
				t.Fatalf("module.json needs api 1 and a layout: %s", raw)
			}
			for _, f := range []string{"README.md", "test.json"} {
				if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || len(b) == 0 || strings.Contains(string(b), "{{") {
					t.Fatalf("%s: %v %q", f, err, b)
				}
			}
			var cases struct{ Cases []map[string]any }
			if b, _ := os.ReadFile(filepath.Join(dir, "test.json")); json.Unmarshal(b, &cases) != nil || len(cases.Cases) == 0 {
				t.Fatal("test.json has no cases")
			}

			env := m.env(baseEnv("http://127.0.0.1:1", "x", "server"), map[string]string{"every": "1", "path": dir})
			env = append(env, "UNIDASH_STATE="+t.TempDir())
			if m.Push == "" { // a push module's messages come from devices: its test.json pushes some
				ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
				defer cancel()
				out, _ := m.command(ctx, env).Output() // the looping kinds run until the timeout
				lines := strings.Split(strings.TrimSpace(string(out)), "\n")
				if len(lines) == 0 || lines[0] == "" {
					t.Fatal("printed nothing")
				}
				want := []string{}
				for col := range m.Table {
					want = append(want, col)
				}
				if m.Logs != nil {
					want = []string{"line", "level"}
				}
				for _, l := range lines {
					var msg map[string]any
					if err := json.Unmarshal([]byte(l), &msg); err != nil {
						t.Fatalf("%q isn't JSON: %v", l, err)
					}
					for _, k := range want {
						if _, ok := msg[k]; !ok {
							t.Fatalf("%q lacks %s", l, k)
						}
					}
				}
			}
			if kind == "action" {
				got, err := m.act(context.Background(), env, "hello", map[string]string{"name": "test"})
				if err != nil || got != "Hello, test!" {
					t.Fatalf("hello: %q %v", got, err)
				}
			}

			// unidash module check and test pass it as written, without a warning.
			if _, issues := checkModule(dir, true); len(issues) > 0 {
				t.Fatalf("module check: %v", issues)
			}
			var report strings.Builder
			if !testModule(&report, dir, testOpts{dur: 2 * time.Second, preview: filepath.Join(t.TempDir(), "preview.png"), strict: true}) {
				t.Fatalf("module test:\n%s", report.String())
			}
		})
	}
}

func TestModuleNewRefuses(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"Bad", "agent", "-x", "a_b"} {
		if err := newModule(filepath.Join(dir, name), "data"); err == nil {
			t.Errorf("%s: made", name)
		}
	}
	if err := newModule(filepath.Join(dir, "ok"), "nope"); err == nil {
		t.Error("kind nope: made")
	}
	if err := newModule(filepath.Join(dir, "ok"), "data"); err != nil {
		t.Fatal(err)
	}
	if err := newModule(filepath.Join(dir, "ok"), "data"); err == nil {
		t.Error("made over an existing folder")
	}
}
