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

// TestAgentConfig sets an agent's module settings from the server, turns the module off and on
// again, and checks that the agent keeps the last settings in $STATE_DIRECTORY.
func TestAgentConfig(t *testing.T) {
	state := t.TempDir()
	t.Setenv("STATE_DIRECTORY", state)
	g := newRig(t, nil)
	g.agent()
	g.wait("pc/probe", "ran", func(f feedState) bool { return f.Connected && strings.Contains(f.last(), `"mode":""`) })

	put := func(body string, code int) {
		t.Helper()
		if got, msg := g.call("PUT", "/api/agents/pc/config", "sess", body); got != code {
			t.Fatalf("PUT %s: got %d %s, want %d", body, got, msg, code)
		}
	}
	put(`{"modules":{"probe":{"settings":{"mode":"medium"}}}}`, 400)
	put(`{"modules":{"Bad":{}}}`, 400)
	if code, _ := g.call("PUT", "/api/agents/nope/config", "sess", `{"modules":{}}`); code != 404 {
		t.Errorf("unknown agent: %d", code)
	}
	if code, _ := g.call("PUT", "/api/agents/pc/config", "pc-token", `{"modules":{}}`); code != 401 {
		t.Errorf("an agent's token set settings: %d", code)
	}

	put(`{"modules":{"probe":{"settings":{"mode":"slow","pass":"s3cret"}},"other":{"disabled":true,"settings":{"x":"1"}}}}`, 204)
	g.wait("pc/probe", "restarted with the new settings", func(f feedState) bool {
		return f.Connected && strings.Contains(f.last(), `"mode":"slow","pass":"s3cret"`)
	})
	if code, body := g.call("POST", "/api/feeds/pc/probe/actions/show", g.s.internal, ""); code != 200 || !strings.Contains(body, "mode=slow pass=s3cret") {
		t.Errorf("action: %d %s", code, body)
	}
	code, body := g.call("GET", "/api/agents/pc/config", "sess", "")
	var cfg struct {
		Online  bool
		Modules map[string]struct {
			Manifest *Manifest
			Disabled bool
			Settings map[string]string
		}
	}
	json.Unmarshal([]byte(body), &cfg)
	p, o := cfg.Modules["probe"], cfg.Modules["other"]
	if code != 200 || !cfg.Online || p.Manifest == nil || p.Manifest.Name != "Probe" || p.Settings["mode"] != "slow" ||
		strings.Contains(body, "s3cret") || o.Manifest != nil || !o.Disabled || o.Settings["x"] != "1" {
		t.Errorf("GET config: %d %s", code, body)
	}

	// Turned off: the module stops, its feed says so, and its actions are refused. The blank
	// secret keeps its saved value.
	put(`{"modules":{"probe":{"disabled":true,"settings":{"mode":"slow","pass":""}}}}`, 204)
	g.wait("pc/probe", "stopped", func(f feedState) bool { return !f.Connected && f.Error == "turned off in settings" && f.Age > 0.5 })
	if code, body := g.call("POST", "/api/feeds/pc/probe/actions/show", g.s.internal, ""); code != 502 || !strings.Contains(body, "turned off in settings") {
		t.Errorf("action while turned off: %d %s", code, body)
	}
	_, body = g.call("GET", "/api/feeds", g.s.internal, "")
	if !strings.Contains(body, `"id":"pc/probe","label":"pc · Probe","module":"probe","online":false`) {
		t.Errorf("feed list while turned off: %s", body)
	}
	saved := ""
	for start := time.Now(); time.Since(start) < 5*time.Second && !strings.Contains(saved, `"disabled":true`); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(state, "config.json"))
		saved = string(b)
	}
	if !strings.Contains(saved, `"probe":{"disabled":true,"settings":{"mode":"slow","pass":"s3cret"}}`) {
		t.Errorf("config.json: %s", saved)
	}

	// An empty config turns everything back on with no settings.
	put(`{"modules":{}}`, 204)
	g.wait("pc/probe", "started again", func(f feedState) bool {
		return f.Connected && f.Error == "" && f.Age < 0.3 && strings.Contains(f.last(), `"mode":"","pass":""`)
	})

	// At start, the agent goes by the saved config before it reaches the server.
	os.WriteFile(filepath.Join(state, "config.json"), []byte(`{"probe":{"disabled":true,"settings":{}}}`), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	a := newAgent(ctx, "http://127.0.0.1:1", "x", loadModules(g.mods))
	a.configure(a.loadConfig())
	if a.runs["probe"] != nil {
		t.Error("a module turned off in the saved config started")
	}
	os.WriteFile(filepath.Join(state, "config.json"), []byte(`{"probe":{"settings":{"mode":"fast"}}}`), 0o600)
	a.configure(a.loadConfig())
	if r := a.runs["probe"]; r == nil || r.settings["mode"] != "fast" {
		t.Errorf("saved settings not used: %+v", r)
	}
	cancel()
	a.wg.Wait()
}
