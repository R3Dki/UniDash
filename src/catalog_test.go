package unidash

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeTestModule makes a module folder dir/id at version ver.
func writeTestModule(t *testing.T, dir, id, ver string) string {
	t.Helper()
	d := filepath.Join(dir, id)
	os.MkdirAll(filepath.Join(d, "lib"), 0o755)
	os.WriteFile(filepath.Join(d, "module.json"), []byte(`{"name":"`+id+`","version":"`+ver+`","runs":["agent"]}`), 0o644)
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\necho '{\"v\":\""+ver+"\"}'\nsleep 60\n"), 0o755)
	os.WriteFile(filepath.Join(d, "lib", "a-b.txt"), []byte("data"), 0o644)
	os.WriteFile(filepath.Join(d, "lib-c.txt"), []byte("more"), 0o644) // sorts before lib/ as a path, after it as a walk
	return d
}

func publisherKey(t *testing.T) (string, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pub), priv
}

func TestModuleSignatureAndTrust(t *testing.T) {
	dir := t.TempDir()
	m, err := loadModule(writeTestModule(t, dir, "hello", "1.0"))
	if err != nil {
		t.Fatal(err)
	}
	pub, priv := publisherKey(t)
	other, _ := publisherKey(t)
	if sig, err := checkSig(m); sig != nil || err != nil {
		t.Fatalf("unsigned: %v %v", sig, err)
	}
	p := &Policy{Enforce: true, Modules: map[string]Approval{}}
	if why := p.blocks(m); !strings.Contains(why, "not approved") {
		t.Fatalf("unsigned, unapproved: %q", why)
	}
	if err := signModule(m, "Tony", priv); err != nil {
		t.Fatal(err)
	}
	text, _ := sigText(m)
	if !strings.Contains(string(text), "name hello\nversion 1.0\n") || strings.Index(string(text), "  lib-c.txt") > strings.Index(string(text), "  lib/a-b.txt") {
		t.Fatalf("signed text:\n%s", text)
	}
	sig, err := checkSig(m)
	if err != nil || sig.Key != pub || sig.Publisher != "Tony" {
		t.Fatalf("signed: %+v %v", sig, err)
	}
	if why := p.blocks(m); !strings.Contains(why, `signed by "Tony"`) {
		t.Fatalf("signed by an untrusted key: %q", why)
	}
	p.Trust = []TrustedKey{{Publisher: "Someone", Key: other}}
	if why := p.blocks(m); why == "" {
		t.Fatal("ran with another publisher's key trusted")
	}
	p.Trust = append(p.Trust, TrustedKey{Publisher: "Tony", Key: pub})
	if why := p.blocks(m); why != "" {
		t.Fatalf("trusted: %q", why)
	}
	os.WriteFile(filepath.Join(m.Dir, "lib", "a-b.txt"), []byte("changed"), 0o644)
	if _, err := checkSig(m); err == nil {
		t.Fatal("a changed file kept its signature")
	}
	if why := p.blocks(m); !strings.Contains(why, "signature doesn't hold") {
		t.Fatalf("changed and trusted: %q", why)
	}
	if err := p.approve(m); err != nil { // root's approval still works on its own
		t.Fatal(err)
	}
	if why := p.blocks(m); why != "" {
		t.Fatalf("approved: %q", why)
	}

	// a catalog folder: catalog.json's key must be the signing key, and every module gets signed
	cat := t.TempDir()
	writeTestModule(t, filepath.Join(cat, "modules"), "one", "2")
	writeTestModule(t, filepath.Join(cat, "modules"), "two", "3")
	os.WriteFile(filepath.Join(cat, "catalog.json"), []byte(`{"publisher":"Tony","key":"`+other+`","modules":"modules"}`), 0o644)
	if err := signDirs([]string{cat}, "", priv, io.Discard); err == nil || !strings.Contains(err.Error(), pub) {
		t.Fatalf("signed with a key catalog.json doesn't name: %v", err)
	}
	os.WriteFile(filepath.Join(cat, "catalog.json"), []byte(`{"publisher":"Tony","key":"`+pub+`","modules":"modules"}`), 0o644)
	if err := signDirs([]string{cat}, "", priv, io.Discard); err != nil {
		t.Fatal(err)
	}
	_, mods, err := readCatalog(cat)
	if err != nil || len(mods) != 2 {
		t.Fatalf("catalog: %v %v", mods, err)
	}
	for _, m := range mods {
		if sig, err := checkSig(m); err != nil || sig == nil || sig.Publisher != "Tony" {
			t.Errorf("%s: %+v %v", m.ID, sig, err)
		}
	}
}

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1.10", "1.9", true}, {"1.9", "1.10", false}, {"2", "1.9.9", true}, {"1.0", "1", false}, {"2026.11.16", "2026.11.2", true}, {"1.0b", "1.0a", true}, {"", "1", false}} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// TestCatalogFromGit clones a catalog from a local bare repository, lists its modules with their signatures, installs
// one, and sees an update after a new commit.
func TestCatalogFromGit(t *testing.T) {
	if !gitInstalled() {
		t.Skip("git isn't installed")
	}
	pub, priv := publisherKey(t)
	work, bare := t.TempDir(), filepath.Join(t.TempDir(), "cat.git")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	writeTestModule(t, filepath.Join(work, "modules"), "hello", "1.0")
	writeTestModule(t, filepath.Join(work, "modules"), "plain", "1.0") // never signed
	os.WriteFile(filepath.Join(work, "catalog.json"), []byte(`{"publisher":"Tony","key":"`+pub+`","modules":"modules"}`), 0o644)
	m, _ := loadModule(filepath.Join(work, "modules", "hello"))
	signModule(m, "Tony", priv)
	git(work, "init", "-q")
	git(work, "add", ".")
	git(work, "commit", "-qm", "one")
	git(work, "clone", "-q", "--bare", work, bare)

	pol := filepath.Join(t.TempDir(), "policy.json")
	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{},"trust":[{"publisher":"Tony","key":"`+pub+`"}]}`), 0o644)
	s := testServer(t, func(st *State) { st.Catalogs = []Catalog{{Name: "tony", URL: "file://" + bare}} })
	s.policy, s.modDir = pol, t.TempDir()
	s.pullCatalogs("")
	list := func() map[string]catalogModule {
		t.Helper()
		w := httptest.NewRecorder()
		s.listCatalogs(w, httptest.NewRequest("GET", "/api/catalogs", nil))
		var out struct {
			Git      bool
			Catalogs []struct {
				Error, Publisher, Commit string
				Modules                  []catalogModule
			}
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		if !out.Git || len(out.Catalogs) != 1 || out.Catalogs[0].Error != "" || out.Catalogs[0].Commit == "" || out.Catalogs[0].Publisher != "Tony" {
			t.Fatalf("catalogs: %s", w.Body)
		}
		got := map[string]catalogModule{}
		for _, m := range out.Catalogs[0].Modules {
			got[m.ID] = m
		}
		return got
	}
	got := list()
	if h := got["hello"]; h.Signature != "valid" || !h.Trusted || h.Installed != "" || h.Blocked != "" {
		t.Fatalf("hello: %+v", h)
	}
	if p := got["plain"]; p.Signature != "unsigned" || p.Trusted {
		t.Fatalf("plain: %+v", p)
	}

	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("name", "tony")
	r.SetPathValue("id", "hello")
	w := httptest.NewRecorder()
	s.installFromCatalog(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"restarting":false`) {
		t.Fatalf("install: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(s.installedDir(), "hello", sigFile)); err != nil {
		t.Fatal("not installed:", err)
	}
	// the server loads the installed copy over root's, as its policy trusts the publisher
	os.MkdirAll(filepath.Join(s.modDir, "hello"), 0o755)
	writeTestModule(t, s.modDir, "hello", "0.9")
	if mods, _ := loadAll(s.modDir, s.installedDir(), "agent", pol); mods["hello"] == nil || mods["hello"].Version != "1.0" || mods["hello"].Blocked != "" {
		t.Fatalf("loaded: %+v", mods["hello"])
	}

	// a new version in the repository shows as an update; a pinned other key makes it the wrong key
	writeTestModule(t, filepath.Join(work, "modules"), "hello", "1.1")
	m, _ = loadModule(filepath.Join(work, "modules", "hello"))
	signModule(m, "Tony", priv)
	git(work, "commit", "-qam", "two")
	git(work, "push", "-q", bare, "HEAD:main")
	s.pullCatalogs("tony")
	if h := list()["hello"]; h.Version != "1.1" || h.Installed != "1.0" || !h.Update || h.Signature != "valid" {
		t.Fatalf("after a new commit: %+v", h)
	}
	other, _ := publisherKey(t)
	s.st.update(func(st *State) error { st.Catalogs[0].Key = other; return nil })
	if h := list()["hello"]; h.Signature != "wrong key" {
		t.Fatalf("pinned another key: %+v", h)
	}
	// installing it is refused, unless anyway; an unsigned module installs; a changed file is refused too
	install := func(id, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/catalogs/tony/modules/"+id+"/install"+query, nil)
		r.SetPathValue("name", "tony")
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		s.installFromCatalog(w, r)
		return w
	}
	if w := install("hello", ""); w.Code != 409 || !strings.Contains(w.Body.String(), "signed by Tony with another key") {
		t.Fatalf("installed with the wrong key: %d %s", w.Code, w.Body)
	}
	if m, _ := loadModule(filepath.Join(s.installedDir(), "hello")); m == nil || m.Version != "1.0" {
		t.Fatal("the refused install changed the installed copy")
	}
	if w := install("hello", "?anyway=1"); w.Code != 200 {
		t.Fatalf("anyway: %d %s", w.Code, w.Body)
	}
	if what, _, _ := describeFleet(func() *http.Request {
		r := httptest.NewRequest("POST", "/api/catalogs/tony/modules/hello/install?anyway=1", nil)
		r.Pattern = "POST /api/catalogs/{name}/modules/{id}/install"
		r.SetPathValue("name", "tony")
		r.SetPathValue("id", "hello")
		return r
	}()); !strings.Contains(what, "anyway") {
		t.Errorf("the audit log doesn't say anyway: %q", what)
	}
	if w := install("plain", ""); w.Code != 200 {
		t.Fatalf("unsigned: %d %s", w.Code, w.Body)
	}
	s.st.update(func(st *State) error { st.Catalogs[0].Key = ""; return nil })
	os.WriteFile(filepath.Join(s.catalogDir("tony"), "modules", "hello", "run"), []byte("#!/bin/sh\necho changed\n"), 0o755)
	if w := install("hello", ""); w.Code != 409 || !strings.Contains(w.Body.String(), "changed since it was signed") {
		t.Fatalf("installed a changed module: %d %s", w.Code, w.Body)
	}
	if err := checkCatalogs([]Catalog{{Name: "x", URL: "--upload-pack=evil"}}); err == nil {
		t.Fatal("took a URL that is an option")
	}
	if err := checkCatalogs([]Catalog{{Name: "x", URL: "https://example.com/a.git", Branch: "-x"}}); err == nil {
		t.Fatal("took a branch that is an option")
	}
}

// TestInstallWithoutRestart installs and updates a server module from a catalog: it's loaded and its source restarts
// on the new version while the server keeps running. A module only for agents isn't run, but its widget and report
// layout are served, unless it's an installed copy the local policy doesn't let run.
func TestInstallWithoutRestart(t *testing.T) {
	s := testServer(t, func(st *State) { st.Instances["srv"] = &Instance{Module: "srv", Settings: map[string]string{}} })
	s.modDir, s.policy = t.TempDir(), filepath.Join(t.TempDir(), "none.json")
	s.restart = func() { t.Error("the server restarted") }
	cat := s.catalogDir("local")
	os.MkdirAll(filepath.Join(cat, "modules"), 0o755)
	os.WriteFile(filepath.Join(cat, "catalog.json"), []byte(`{"publisher":"Tony","key":"","modules":"modules"}`), 0o644)
	module := func(id, ver, runs string) {
		d := filepath.Join(cat, "modules", id)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "module.json"), []byte(`{"name":"`+id+`","version":"`+ver+`","runs":["`+runs+`"],"report":[{"element":"table"}]}`), 0o644)
		os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\necho '{\"v\":\""+ver+"\"}'\nsleep 60\n"), 0o755)
		os.WriteFile(filepath.Join(d, "widget.js"), []byte("export default class {}\n"), 0o644)
	}
	install := func(id string) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("name", "local")
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		if s.installFromCatalog(w, r); w.Code != 200 || !strings.Contains(w.Body.String(), `"restarting":false`) || !strings.Contains(w.Body.String(), `"why":""`) {
			t.Fatalf("install %s: %d %s", id, w.Code, w.Body)
		}
	}
	running := func() string {
		s.mu.Lock()
		defer s.mu.Unlock()
		if r := s.runners["srv"]; r != nil {
			return r.mod.Version
		}
		return ""
	}
	defer s.stopRunner("srv")
	widget := func(id string) int {
		r := httptest.NewRequest("GET", "/modules/"+id+"/widget.js", nil)
		r.SetPathValue("name", id)
		w := httptest.NewRecorder()
		s.widgetJS(w, r)
		return w.Code
	}

	module("srv", "1.0", "server")
	install("srv")
	if m := s.mod("srv"); m == nil || m.Version != "1.0" || running() != "1.0" {
		t.Fatalf("not loaded and running: %+v %q", m, running())
	}
	module("srv", "1.1", "server")
	install("srv")
	if running() != "1.1" {
		t.Fatalf("the source still runs %q", running())
	}

	module("aw", "2.0", "agent")
	install("aw")
	if s.mod("aw") != nil {
		t.Fatal("a module for agents only runs on the server")
	}
	if m := s.manifest("aw"); widget("aw") != 200 || m == nil || len(m.Layout) == 0 {
		t.Fatalf("agent-only module: widget %d, manifest %+v", widget("aw"), m)
	}

	// with a policy that approves nothing, no blocked module has its widget, not even root's copy; once approved, it does
	writeTestModule(t, s.modDir, "rootw", "1.0")
	os.WriteFile(filepath.Join(s.modDir, "rootw", "widget.js"), []byte("export default class {}\n"), 0o644)
	os.WriteFile(s.policy, []byte(`{"enforce":true,"modules":{}}`), 0o644)
	s.reloadModules()
	if widget("rootw") != 404 || widget("aw") != 404 {
		t.Fatalf("with a policy: root's unapproved widget %d, unapproved installed widget %d", widget("rootw"), widget("aw"))
	}
	p := readPolicyForUpdate(s.policy)
	rootw, _ := loadModule(filepath.Join(s.modDir, "rootw"))
	p.approve(rootw)
	savePolicy(s.policy, p)
	s.reloadModules()
	if widget("rootw") != 200 {
		t.Fatalf("root's approved widget: %d", widget("rootw"))
	}
}
