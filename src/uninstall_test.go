package unidash

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestUninstallModule takes catalog-installed modules off the server: refused while sources, agents or other modules
// use one, unless remove=1 (then its sources go, and a roll-out uninstalls it from the agents); never what root put
// there; and the other instances of a cluster take their copy away too.
func TestUninstallModule(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Instances["srv"] = &Instance{Module: "srv", Settings: map[string]string{}}
		st.Instances["both"] = &Instance{Module: "both", Settings: map[string]string{}}
		st.Agents["pc"] = &AgentInfo{Token: hashToken("token-pc")}
	})
	s.modDir, s.policy = t.TempDir(), filepath.Join(t.TempDir(), "none.json")
	s.restart = func() { t.Error("the server restarted") }
	defer s.stopRunner("srv")
	defer s.stopRunner("both")
	cat := s.catalogDir("local")
	os.MkdirAll(cat, 0o755)
	os.WriteFile(filepath.Join(cat, "catalog.json"), []byte(`{"publisher":"Tony","key":""}`), 0o644)
	module := func(dir, id, runs, depends string) {
		d := filepath.Join(dir, id)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "module.json"), []byte(`{"name":"`+id+`","version":"1.0","runs":["`+runs+`"]`+depends+`}`), 0o644)
		os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\necho '{\"v\":1}'\nsleep 60\n"), 0o755)
	}
	install := func(id string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("name", "local")
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		if s.installFromCatalog(w, r); w.Code != 200 {
			t.Fatalf("install %s: %d %s", id, w.Code, w.Body)
		}
	}
	uninstall := func(id, query string, code int, want string) map[string]any {
		t.Helper()
		r := httptest.NewRequest("DELETE", "/api/modules/"+id+query, nil)
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.uninstallModule(w, r)
		if w.Code != code || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("uninstall %s%s: %d %s, want %d %q", id, query, w.Code, w.Body, code, want)
		}
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	gone := func(id string) bool {
		_, err := os.Stat(filepath.Join(s.installedDir(), id))
		return os.IsNotExist(err)
	}

	module(cat, "srv", "server", "")
	install("srv")
	uninstall("srv", "", 409, "sources srv use it")
	if gone("srv") || s.mod("srv") == nil {
		t.Fatal("a refused uninstall took the module away")
	}
	if out := uninstall("srv", "?remove=1", 200, `"restarting":false`); out["sources"].([]any)[0] != "srv" {
		t.Fatalf("answer: %v", out)
	}
	var inst *Instance
	var rec *InstalledModule
	s.st.view(func(st *State) { inst, rec = st.Instances["srv"], st.Installed["srv"] })
	if !gone("srv") || s.mod("srv") != nil || inst != nil || rec == nil || !rec.Removed {
		t.Fatalf("still there: dir gone %v, loaded %v, source %v, record %+v", gone("srv"), s.mod("srv"), inst, rec)
	}
	uninstall("srv", "", 404, "isn't installed")

	// what root installed: refused, and once a catalog's copy is on top, only that goes; its source keeps running
	module(s.modDir, "both", "server", "")
	s.reloadModules()
	uninstall("both", "", 409, "only root can remove it")
	module(cat, "both", "server", "")
	install("both")
	if out := uninstall("both", "", 200, `"rootCopy":true`); len(out["sources"].([]any)) != 0 {
		t.Fatalf("root's copy is there, yet: %v", out)
	}
	if _, err := os.Stat(filepath.Join(s.modDir, "both")); err != nil || s.mod("both") == nil {
		t.Fatal("root's copy went too")
	}

	// a module another depends on: refused, remove=1 or not
	module(cat, "base", "agent", "")
	module(cat, "uses", "agent", `,"depends":["base"]`)
	install("base")
	install("uses")
	uninstall("base", "?remove=1", 409, "modules uses depend on it")

	// an agent runs it: refused; with remove=1 a roll-out uninstalls it there
	fakeAgent(s, "pc", "1.0", "")
	s.mu.Lock()
	s.agents["pc"].mods["uses"] = &Manifest{Version: "1.0"}
	s.mu.Unlock()
	defer fakeAgent(s, "pc", "", "")
	uninstall("uses", "", 409, "agents pc run it")
	out := uninstall("uses", "?remove=1", 200, `"rollout":"`)
	id := out["rollout"].(string)
	var ro *Rollout
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		s.fleetStep()
		if s.st.view(func(st *State) { ro = st.Rollouts[id] }); ro.State == "done" {
			break
		}
	}
	if ro.Kind != "uninstall" || ro.State != "done" || ro.status("pc").State != "removed" {
		t.Fatalf("roll-out: %+v %+v", ro, ro.status("pc"))
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", id)
	r.SetPathValue("op", "rollback")
	if s.rolloutOp(w, r); w.Code != 400 || !strings.Contains(w.Body.String(), "can't be rolled back") {
		t.Fatalf("rolled back an uninstall: %d %s", w.Code, w.Body)
	}

	// another instance of a cluster: the state says removed, so its copy goes
	copyModule(filepath.Join(cat, "base"), filepath.Join(s.installedDir(), "uses"))
	s.syncInstalled()
	if !gone("uses") {
		t.Fatal("syncInstalled kept an uninstalled module")
	}
}

// TestAgentUninstallModule: an agent removes the copy the fleet installed, and the one kept for a roll-back, but
// never root's.
func TestAgentUninstallModule(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", t.TempDir())
	dir := agentInstalledDir()
	writeTestModule(t, dir, "hello", "1.0")
	writeTestModule(t, filepath.Join(dir, ".prev"), "hello", "0.9")
	a := newAgent(context.Background(), "https://localhost:1", "token", map[string]*Module{"rooted": {}})
	if _, err := a.uninstallModule("rooted"); err == nil || !strings.Contains(err.Error(), "refused: root installed rooted") {
		t.Fatalf("removed root's: %v", err)
	}
	if out, err := a.uninstallModule("nope"); err != nil || out != "it isn't installed here" {
		t.Fatalf("not installed: %q %v", out, err)
	}
	if _, err := a.uninstallModule("hello"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(dir, "hello"), filepath.Join(dir, ".prev", "hello")} {
		if _, err := os.Stat(d); err == nil {
			t.Fatal("still there:", d)
		}
	}
}
