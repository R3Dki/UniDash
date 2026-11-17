package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestAgentInfo runs a real agent and checks its built-in module: the default message, module
// statuses, a new standing selection, one-off requests, the public address and validation.
func TestAgentInfo(t *testing.T) {
	var lookups atomic.Int32
	old := fetchPublicIP
	fetchPublicIP = func(context.Context) string { lookups.Add(1); return "203.0.113.7" }
	t.Cleanup(func() { fetchPublicIP = old })
	state := t.TempDir()
	t.Setenv("STATE_DIRECTORY", state)

	g := newRig(t, nil)
	addModule := func(id, manifest, run string) {
		os.MkdirAll(filepath.Join(g.mods, id), 0o755)
		os.WriteFile(filepath.Join(g.mods, id, "module.json"), []byte(manifest), 0o644)
		os.WriteFile(filepath.Join(g.mods, id, "run"), []byte(run), 0o755)
	}
	addModule("crash", `{"name":"Crash","version":"2.1"}`, "#!/bin/sh\necho boom >&2\nexit 3\n")
	addModule("agent", `{"name":"Fake"}`, "#!/bin/sh\necho '{}'\n") // the id is reserved
	if loadModules(g.mods)["agent"] != nil {
		t.Fatal("the reserved agent folder was loaded")
	}
	g.agent()

	msg := func(what string, ok func(m map[string]any) bool) map[string]any {
		t.Helper()
		var m map[string]any
		g.wait("pc/agent", what, func(f feedState) bool {
			m = nil
			json.Unmarshal([]byte(f.last()), &m)
			return m != nil && ok(m)
		})
		return m
	}
	mod := func(m map[string]any, id string) map[string]any {
		list, _ := m["modules"].([]any)
		for _, x := range list {
			if o, _ := x.(map[string]any); o["id"] == id {
				return o
			}
		}
		return nil
	}
	keys := func(m map[string]any) string { return strings.Join(slices.Sorted(maps.Keys(m)), ",") }
	whole := func(v any) bool { f, ok := v.(float64); return ok && f >= 0 && f == math.Trunc(f) }

	// The default message, sent on connect and again when the crashing module's status changes.
	m := msg("reported the crash", func(m map[string]any) bool { c := mod(m, "crash"); return c != nil && c["status"] == "crashed" })
	if got, want := keys(m), strings.Join(slices.Sorted(slices.Values(defaultFields)), ","); got != want {
		t.Errorf("default keys: %s, want %s", got, want)
	}
	if _, err := time.Parse(time.RFC3339, fmt.Sprint(m["time"])); err != nil {
		t.Errorf("time: %v", err)
	}
	ips, ok := m["ips"].([]any)
	for _, ip := range ips {
		if _, isStr := ip.(string); !isStr {
			ok = false
		}
	}
	if m["name"] != "pc" || m["version"] != "dev" || m["arch"] != runtime.GOOS+"/"+runtime.GOARCH ||
		m["status"] != "running" || !whole(m["uptime"]) || m["uptime"] == 0.0 || !whole(m["agentUptime"]) ||
		!whole(m["sent"]) || !whole(m["received"]) || m["received"] == 0.0 || !ok {
		t.Errorf("default message: %v", m)
	}
	if _, ok := m["timezone"].(string); !ok {
		t.Errorf("timezone: %v", m["timezone"])
	}
	c, p := mod(m, "crash"), mod(m, "probe")
	if list := m["modules"].([]any); len(list) != 2 || c["version"] != "2.1" || c["error"] != "exit status 3: boom" || !whole(c["restarts"]) ||
		p == nil || p["status"] != "active" || p["version"] != "" || p["error"] != "" || p["restarts"] != 0.0 {
		t.Errorf("modules: %v", m["modules"])
	}

	// A module turned off shows as disabled; with fields set, a module's messages keep only those keys.
	put := func(path, body string, code int) {
		t.Helper()
		if got, msg := g.call("PUT", path, "sess", body); got != code {
			t.Fatalf("PUT %s %s: got %d %s, want %d", path, body, got, msg, code)
		}
	}
	put("/api/agents/pc/config", `{"modules":{"probe":{"disabled":true}}}`, 204)
	m = msg("reported the turned-off module", func(m map[string]any) bool { p := mod(m, "probe"); return p != nil && p["status"] == "disabled" })
	if p := mod(m, "probe"); p["error"] != "" {
		t.Errorf("disabled module: %v", p)
	}
	put("/api/agents/pc/config", `{"modules":{"probe":{"fields":["mode","nothere"]}}}`, 204)
	g.wait("pc/probe", "filtered", func(f feedState) bool { return f.last() == `{"mode":""}` })
	if _, body := g.call("GET", "/api/agents/pc/config", "sess", ""); !strings.Contains(body, `"fields":["mode","nothere"]`) || !strings.Contains(body, `"fields":[]`) {
		t.Errorf("GET config: %s", body)
	}

	// A new standing selection changes the messages, and the agent saves it.
	put("/api/agents/pc/fields", `{"fields":["time","modules","time"],"every":5}`, 204)
	msg("sent the new selection", func(m map[string]any) bool { return keys(m) == "modules,time" })
	if _, body := g.call("GET", "/api/agents/pc/fields", "sess", ""); !strings.HasPrefix(body, `{"available":[{"key":"name","label":"Agent name","default":true},`) ||
		!strings.Contains(body, `{"key":"publicIP","label":"Public address","default":false}`) || !strings.HasSuffix(body, `"every":5,"fields":["time","modules"]}`+"\n") {
		t.Errorf("GET fields: %s", body)
	}
	saved := ""
	for start := time.Now(); time.Since(start) < 5*time.Second && !strings.Contains(saved, `"every":5`); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(state, "config.json"))
		saved = string(b)
	}
	if !strings.Contains(saved, `"_agent":{"name":"pc","fields":["time","modules"],"every":5,"spool":268435456,"acks":true}`) || !strings.Contains(saved, `"probe":{"disabled":false,"settings":{},"fields":["mode","nothere"]}`) {
		t.Errorf("config.json: %s", saved)
	}
	b := newAgent(context.Background(), "http://127.0.0.1:1", "x", nil)
	if cfg := b.loadConfig(); b.setup.Load().Every != 5 || cfg["_agent"] != nil || cfg["probe"] == nil {
		t.Errorf("saved setup not loaded: %+v %v", b.setup.Load(), cfg)
	}

	// One-off requests: chosen fields, the standing set, or the selection itself.
	info := func(auth, body string, code int, want string) {
		t.Helper()
		got, resp := g.call("POST", "/api/agents/pc/info", auth, body)
		var m map[string]any
		json.Unmarshal([]byte(resp), &m)
		if got != code || code == 200 && keys(m) != want || code != 200 && !strings.Contains(resp, want) {
			t.Errorf("info %s: got %d %s, want %d %s", body, got, resp, code, want)
		}
	}
	info("sess", `{"fields":["name","version","unknown"]}`, 400, "unknown field")
	info("sess", `{"fields":["name","version"]}`, 200, "name,version")
	info("sess", "", 200, "modules,time")
	info("pc-token", `{"fields":null}`, 200, "modules,time")
	info(g.s.internal, `{}`, 200, "modules,time")
	info("", "", 401, "")
	if code, body := g.call("POST", "/api/agents/pc/info", "sess", `{"fields":["fields"]}`); code != 200 || body != `{"fields":["time","modules"]}` {
		t.Errorf("selection: %d %s", code, body)
	}
	if code, _ := g.call("POST", "/api/agents/nope/info", "sess", ""); code != 409 {
		t.Errorf("offline agent: %d", code)
	}

	// The public address is only looked up when asked for, then cached.
	if n := lookups.Load(); n != 0 {
		t.Errorf("public address looked up %d times unasked", n)
	}
	for range 2 {
		if code, body := g.call("POST", "/api/agents/pc/info", "sess", `{"fields":["publicIP"]}`); code != 200 || body != `{"publicIP":"203.0.113.7"}` {
			t.Errorf("publicIP: %d %s", code, body)
		}
	}
	if n := lookups.Load(); n != 1 {
		t.Errorf("public address looked up %d times, want 1", n)
	}

	_, body := g.call("GET", "/api/agents", "sess", "")
	if !strings.Contains(body, `"address":"127.0.0.1","info":{"modules":[`) {
		t.Errorf("GET /api/agents: %s", body)
	}

	for _, c := range []struct{ path, body string }{
		{"/api/agents/pc/fields", `{"fields":["uptime","nope"],"every":30}`},
		{"/api/agents/pc/fields", `{"fields":null,"every":3}`},
		{"/api/agents/pc/fields", `{"every":86401}`},
		{"/api/agents/pc/fields", `{"every":-5}`},
		{"/api/agents/pc/config", `{"modules":{"probe":{"fields":[""]}}}`},
		{"/api/agents/pc/config", `{"modules":{"probe":{"fields":["a\u0001b"]}}}`},
		{"/api/agents/pc/config", `{"modules":{"probe":{"fields":["` + strings.Repeat("k", 65) + `"]}}}`},
		{"/api/agents/pc/config", `{"modules":{"probe":{"fields":[` + strings.Repeat(`"k",`, 50) + `"k"]}}}`},
	} {
		put(c.path, c.body, 400)
	}
	put("/api/agents/nope/fields", `{"every":0}`, 404)
	put("/api/agents/pc/fields", `{"fields":null,"every":0}`, 204)
}

func TestKeepFields(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1,"b":{"c":2},"d":3}`: `{"b":{"c":2},"d":3}`,
		`{"a":1}`:                   `{}`,
		`"text"`:                    `"text"`,
		`[{"b":1}]`:                 `[{"b":1}]`,
		`null`:                      `null`,
		`7`:                         `7`,
	} {
		if got := string(keepFields([]byte(in), []string{"b", "d"})); got != want {
			t.Errorf("keepFields(%s) = %s, want %s", in, got, want)
		}
	}
}
