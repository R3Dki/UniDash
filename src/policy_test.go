package unidash

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeModule(t *testing.T, dir, id, manifest string) string {
	t.Helper()
	d := filepath.Join(dir, id)
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "module.json"), []byte(manifest), 0o644)
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\necho 1\n"), 0o755)
	return d
}

func TestPolicy(t *testing.T) {
	dir := t.TempDir()
	mods := filepath.Join(dir, "modules")
	path := filepath.Join(dir, "policy.json")
	term := writeModule(t, mods, "term", `{"name":"Term","capabilities":["shell"]}`)
	writeModule(t, mods, "other", `{"name":"Other"}`)

	blocked := func() map[string]string {
		out := map[string]string{}
		ms := loadModules(mods)
		applyPolicy(ms, path)
		for id, m := range ms {
			out[id] = m.Blocked
		}
		return out
	}
	if b := blocked(); b["term"] != "" || b["other"] != "" {
		t.Fatalf("no policy file should mean no checks: %v", b)
	}

	p := readPolicyForUpdate(path)
	ms := loadModules(mods)
	if err := p.approve(ms["term"]); err != nil {
		t.Fatal(err)
	}
	savePolicy(path, p)
	if b := blocked(); b["term"] != "" || !strings.Contains(b["other"], "not approved") {
		t.Fatalf("only the approved module should run: %v", b)
	}
	if got := p.Modules["term"].Capabilities; len(got) != 1 || got[0] != "shell" {
		t.Fatalf("approval should record the capabilities: %v", got)
	}

	os.WriteFile(filepath.Join(term, "run"), []byte("#!/bin/sh\necho 2\n"), 0o755)
	if b := blocked(); !strings.Contains(b["term"], "changed") {
		t.Fatalf("a changed module should be blocked: %v", b)
	}
	os.WriteFile(filepath.Join(term, "run"), []byte("#!/bin/sh\necho 1\n"), 0o755) // back as approved
	if b := blocked(); b["term"] != "" {
		t.Fatalf("the module as approved should run again: %v", b)
	}
	os.WriteFile(filepath.Join(term, "extra.sh"), nil, 0o644)
	if b := blocked(); !strings.Contains(b["term"], "changed") {
		t.Fatalf("an added file should count as a change: %v", b)
	}

	p.Enforce = false
	savePolicy(path, p)
	if b := blocked(); b["term"] != "" || b["other"] != "" {
		t.Fatalf("a policy turned off should block nothing: %v", b)
	}

	os.WriteFile(path, []byte("{broken"), 0o644)
	if b := blocked(); b["term"] == "" || b["other"] == "" {
		t.Fatalf("an unreadable policy should block everything: %v", b)
	}
}

func TestCapabilitiesAndRequirements(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadModule(writeModule(t, dir, "bad", `{"capabilities":["everything"]}`)); err == nil {
		t.Fatal("an unknown capability should be refused")
	}
	m, err := loadModule(writeModule(t, dir, "plain", `{"actions":[{"name":"go","label":"Go"}]}`))
	if err != nil || len(m.Capabilities) != 1 || m.Capabilities[0] != "control" {
		t.Fatalf("a module with actions and no capabilities counts as control: %v %v", m, err)
	}
	m, err = loadModule(writeModule(t, dir, "needy", `{"requires":["sh","no-such-program-here"],
		"actions":[{"name":"go","label":"Go"}]}`))
	if err != nil || !strings.Contains(m.Blocked, "no-such-program-here") || strings.Contains(m.Blocked, "sh,") {
		t.Fatalf("a missing program should block the module: %+v %v", m, err)
	}
	if _, err := m.act(context.Background(), nil, "go", nil); err == nil || !strings.Contains(err.Error(), "needs") {
		t.Fatalf("a blocked module's actions should fail: %v", err)
	}

	a := newAgent(context.Background(), "http://127.0.0.1:1", "x", map[string]*Module{"needy": m})
	a.configure(nil)
	st := a.moduleStates()
	if len(a.runs) != 0 || len(st) != 1 || st[0].Status != "blocked" || st[0].Error != m.Blocked || a.errs["needy"] != m.Blocked {
		t.Fatalf("the agent should not run a blocked module and should report why: %+v %v", st, a.errs)
	}
}

func TestModuleInstall(t *testing.T) {
	dir := t.TempDir()
	mods := filepath.Join(dir, "modules")
	os.MkdirAll(mods, 0o755)
	path := filepath.Join(dir, "policy.json")
	src := writeModule(t, filepath.Join(dir, "download"), "term", `{"name":"Term","version":"2","capabilities":["shell"]}`)
	os.WriteFile(filepath.Join(src, "widget.js"), []byte("export default class extends HTMLElement {}"), 0o644)

	moduleCmd([]string{"install", "-y", "-restart=false", "-modules", mods, "-policy", path, src})
	ms := loadModules(mods)
	applyPolicy(ms, path)
	if m := ms["term"]; m == nil || m.Blocked != "" || !m.Widget || m.Version != "2" {
		t.Fatalf("the installed module should load, approved: %+v", m)
	}
	if st, _ := os.Stat(filepath.Join(mods, "term", "run")); st.Mode()&0o111 == 0 {
		t.Fatal("run should stay executable")
	}

	os.WriteFile(filepath.Join(src, "module.json"), []byte(`{"name":"Term","version":"3","capabilities":["shell","read"]}`), 0o644)
	moduleCmd([]string{"install", "-y", "-restart=false", "-modules", mods, "-policy", path, src})
	ms = loadModules(mods)
	applyPolicy(ms, path)
	if m := ms["term"]; m == nil || m.Blocked != "" || m.Version != "3" {
		t.Fatalf("an update should replace the module and approve it again: %+v", m)
	}
}

func TestModuleDepends(t *testing.T) {
	dir := t.TempDir()
	src, mods, path := filepath.Join(dir, "src"), filepath.Join(dir, "modules"), filepath.Join(dir, "policy.json")
	ac := writeModule(t, src, "ac", `{"depends":["temp"]}`)
	temp := writeModule(t, src, "temp", `{"runs":["agent"]}`)
	fan := writeModule(t, src, "fan", `{"depends":["ac"]}`)
	installed := func() string {
		return strings.Join(slices.Sorted(maps.Keys(loadModules(mods))), ",")
	}

	if err := installModules(mods, path, []string{ac}, true); err == nil || !strings.Contains(err.Error(), "ac needs temp") {
		t.Errorf("a missing dependency should stop the install: %v", err)
	}
	if got := installed(); got != "" {
		t.Errorf("nothing should be installed: %s", got)
	}
	if err := installModules(mods, path, []string{ac, temp + "/"}, true); err != nil {
		t.Errorf("a dependency installed alongside: %v", err)
	}
	if err := installModules(mods, path, []string{fan}, true); err != nil {
		t.Errorf("a dependency installed before: %v", err)
	}
	if got := installed(); got != "ac,fan,temp" {
		t.Errorf("installed: %s", got)
	}
	if p := readPolicyForUpdate(path); len(p.Modules) != 3 {
		t.Errorf("all three should be approved: %v", p.Modules)
	}

	// temp runs on agents only, so on the server ac lacks it; fan still has ac.
	if b := onlyFor(loadModules(mods), "server"); !strings.Contains(b["ac"].Blocked, "temp") || b["fan"].Blocked != "" {
		t.Errorf("on the server: ac %q, fan %q", b["ac"].Blocked, b["fan"].Blocked)
	}
	os.RemoveAll(filepath.Join(mods, "temp"))
	if b := onlyFor(loadModules(mods), "agent"); !strings.Contains(b["ac"].Blocked, "temp") {
		t.Errorf("with temp removed, ac should be blocked: %q", b["ac"].Blocked)
	}

	for _, bad := range []string{`{"depends":["self"]}`, `{"depends":["Bad id"]}`, `{"depends":["agent"]}`} {
		if _, err := loadModule(writeModule(t, dir, "self", bad)); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
}
