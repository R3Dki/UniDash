package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// provTest is a server with a "prom" module (url, and a secret auth) and a provisioning folder.
func provTest(t *testing.T) (*Server, *provisioner, func(rel, content string)) {
	t.Helper()
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("admin")] = &Login{User: "admin"}
		st.Dashboards["mine"] = &Dashboard{Slug: "mine", Name: "Mine", Theme: map[string]string{}, Widgets: []*Widget{}}
		st.Instances["ui"] = &Instance{Module: "prom", Settings: map[string]string{"url": "http://ui"}}
		st.Recording = []RecordingRule{{Name: "ui", Query: "vector(1)", Every: 60}}
	})
	s.mods["prom"] = &Module{ID: "prom", Manifest: Manifest{Blocked: "not in tests", Settings: []Setting{
		{Key: "url", Label: "URL", Required: true}, {Key: "auth", Label: "Authorization", Secret: true}}}}
	dir := t.TempDir()
	p := &provisioner{dir: dir, del: true, files: map[string]*provFile{}}
	n := 0
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(path), 0o750)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		n++ // a new mtime each time, as quick rewrites can share one
		os.Chtimes(path, time.Now(), time.Now().Add(time.Duration(n)*time.Second))
	}
	return s, p, write
}

func TestProvisioning(t *testing.T) {
	s, p, write := provTest(t)
	t.Setenv("PROV_TEST_AUTH", "Bearer s3cret")
	write("secret.txt", "http://prom:9090\n")
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops","slug":"ops","public":true,
		"widgets":[{"id":"w1","feed":"server/prom","x":0,"y":0,"w":4,"h":3}]}`)
	write("sources/all.json", `[{"name":"prom","module":"prom","settings":{"url":"$__file{secret.txt}","auth":"${PROV_TEST_AUTH}"}},
		{"name":"alerts","module":"prom","settings":{"url":"http://a"},"editable":true}]`)
	write("recording/rules.json", `{"name":"errors","query":"vector(1)","every":60}`)
	write("dashboards/notes.txt", "not json, not read")
	p.pass(s, true)

	var st State
	view := func() {
		s.st.view(func(x *State) {
			st = *x
		})
	}
	view()
	d := st.Dashboards["ops"]
	if d == nil || d.Name != "Ops" || !d.Public || d.Provisioned != "dashboards/ops.json" || d.Editable || len(d.Widgets) != 1 {
		t.Fatalf("dashboard: %+v", d)
	}
	in := st.Instances["prom"]
	if in == nil || in.Settings["url"] != "http://prom:9090" || in.Settings["auth"] != "Bearer s3cret" || in.Provisioned != "sources/all.json" {
		t.Fatalf("source: %+v", in)
	}
	if a := st.Instances["alerts"]; a == nil || !a.Editable {
		t.Fatalf("editable source: %+v", a)
	}
	if len(st.Recording) != 2 || st.Recording[0].Name != "ui" || st.Recording[1].Provisioned != "recording/rules.json" {
		t.Fatalf("recording: %+v", st.Recording)
	}
	if st.Dashboards["mine"] == nil || st.Instances["ui"] == nil || st.Dashboards["mine"].Provisioned != "" {
		t.Fatal("items made in the UI were touched")
	}
	if e := s.auditEntries(10, "via = ?", "provisioning"); len(e) != 4 || !strings.Contains(e[0].What+e[1].What+e[2].What+e[3].What, "Added dashboard ops from dashboards/ops.json") {
		t.Fatalf("audit log: %+v", e)
	}

	// The API refuses changes to provisioned items, but not to editable ones or UI-made ones.
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	call := func(method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: "admin"})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/dashboards/ops", `{"name":"Hacked","widgets":[]}`},
		{"DELETE", "/api/dashboards/ops", ""},
		{"PUT", "/api/instances/prom", `{"module":"prom","settings":{"url":"http://evil"}}`},
		{"DELETE", "/api/instances/prom", ""},
		{"PUT", "/api/recording", `{"rules":[{"name":"ui","query":"vector(1)","every":60}]}`},                                                  // drops errors
		{"PUT", "/api/recording", `{"rules":[{"name":"ui","query":"vector(1)","every":60},{"name":"errors","query":"vector(2)","every":60}]}`}, // changes it
	} {
		code, body := call(c.method, c.path, c.body)
		if code != http.StatusConflict || !strings.Contains(body, "provisioned from ") || !strings.Contains(body, "change the file instead") {
			t.Errorf("%s %s: %d %s", c.method, c.path, code, body)
		}
	}
	if code, body := call("PUT", "/api/recording", `{"rules":[{"name":"ui","query":"vector(3)","every":60},{"name":"errors","query":"vector(1)","every":60,"provisioned":""}]}`); code != http.StatusNoContent {
		t.Errorf("saving the rules with the provisioned one as it is: %d %s", code, body)
	}
	if code, body := call("PUT", "/api/instances/alerts", `{"module":"prom","settings":{"url":"http://changed"}}`); code != http.StatusNoContent {
		t.Errorf("editable source: %d %s", code, body)
	}
	if code, body := call("PUT", "/api/instances/ui", `{"module":"prom","settings":{"url":"http://ui2"},"provisioned":"x"}`); code != http.StatusNoContent {
		t.Errorf("UI source: %d %s", code, body)
	}
	if code, body := call("GET", "/api/instances", ""); strings.Contains(body, "s3cret") || !strings.Contains(body, `"provisioned":"sources/all.json"`) {
		t.Errorf("sources list: %d %s", code, body)
	}
	if code, body := call("GET", "/api/dashboards/ops", ""); !strings.Contains(body, `"edit":false`) || !strings.Contains(body, `"provisioned":"dashboards/ops.json"`) {
		t.Errorf("a provisioned dashboard offered editing: %d %s", code, body)
	}
	view()
	if st.Instances["ui"].Provisioned != "" || st.Instances["alerts"].Settings["url"] != "http://changed" || st.Instances["alerts"].Provisioned == "" {
		t.Fatalf("after the API: %+v %+v", st.Instances["ui"], st.Instances["alerts"])
	}

	// An unchanged folder changes nothing, so the editable source keeps its UI change.
	p.pass(s, true)
	view()
	if st.Instances["alerts"].Settings["url"] != "http://changed" {
		t.Fatal("an editable source was reset without its file changing")
	}

	// Changing a secret file reloads the source that reads it; changing its file resets the editable one.
	write("secret.txt", "http://prom2:9090")
	write("sources/all.json", `[{"name":"prom","module":"prom","settings":{"url":"$__file{secret.txt}","auth":"${PROV_TEST_AUTH}"}},
		{"name":"alerts","module":"prom","settings":{"url":"http://a"},"editable":true}]`)
	p.pass(s, true)
	view()
	if st.Instances["prom"].Settings["url"] != "http://prom2:9090" || st.Instances["alerts"].Settings["url"] != "http://a" {
		t.Fatalf("reload: %+v %+v", st.Instances["prom"], st.Instances["alerts"])
	}

	// A bad file keeps its last good version; the others still load.
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops"`)
	write("sources/all.json", `[{"name":"prom","module":"prom","settings":{"url":"${PROV_TEST_UNSET}"}}]`)
	write("recording/rules.json", `{"name":"errors","query":"vector(5)","every":60}`)
	p.pass(s, true)
	view()
	if st.Dashboards["ops"] == nil || st.Instances["prom"].Settings["url"] != "http://prom2:9090" || st.Instances["alerts"] == nil {
		t.Fatal("a bad file's items weren't kept")
	}
	if st.Recording[1].Query != "vector(5)" {
		t.Fatalf("a good file next to bad ones wasn't loaded: %+v", st.Recording)
	}

	// After a restart with a bad file, its items stay too.
	p2 := &provisioner{dir: p.dir, del: true, files: map[string]*provFile{}}
	p2.pass(s, false)
	view()
	if st.Dashboards["ops"] == nil || st.Instances["prom"] == nil {
		t.Fatal("a file that was bad at start lost its items")
	}

	// A file name conflict: the first file by path keeps the item.
	write("dashboards/ops.json", `{"unidash":"dashboard","version":1,"name":"Ops","slug":"ops"}`)
	write("dashboards/z.json", `[{"unidash":"dashboard","version":1,"name":"Other","slug":"ops"},{"unidash":"dashboard","version":1,"name":"Mine 2","slug":"mine"}]`)
	p.pass(s, true)
	view()
	if st.Dashboards["ops"].Name != "Ops" || st.Dashboards["mine"].Name != "Mine 2" || st.Dashboards["mine"].Provisioned != "dashboards/z.json" {
		t.Fatalf("conflicts: %+v %+v", st.Dashboards["ops"], st.Dashboards["mine"])
	}

	// A missing folder changes nothing.
	dir := p.dir
	p.dir = filepath.Join(dir, "gone")
	p.pass(s, true)
	p.dir = dir
	view()
	if st.Dashboards["mine"] == nil || st.Dashboards["ops"] == nil || st.Instances["prom"] == nil {
		t.Fatal("a missing folder removed items")
	}

	// Removed files: their items go, unless another file has them; UI-made ones stay.
	os.Remove(filepath.Join(dir, "dashboards/ops.json"))
	os.Remove(filepath.Join(dir, "sources/all.json"))
	p.pass(s, true)
	view()
	if st.Instances["prom"] != nil || st.Instances["alerts"] != nil || st.Instances["ui"] == nil {
		t.Fatal("removed sources stayed, or a UI-made one went")
	}
	if d := st.Dashboards["ops"]; d == nil || d.Name != "Other" || d.Provisioned != "dashboards/z.json" {
		t.Fatalf("the dashboard should now come from the other file: %+v", d)
	}
	os.Remove(filepath.Join(dir, "dashboards/z.json"))
	p.pass(s, true)
	view()
	if st.Dashboards["ops"] != nil || st.Dashboards["mine"] != nil {
		t.Fatal("removed dashboards stayed")
	}

	// With deleteRemoved off they only lose the mark.
	p.del = false
	os.RemoveAll(filepath.Join(dir, "recording"))
	p.pass(s, true)
	view()
	if len(st.Recording) != 2 || st.Recording[1].Name != "errors" || st.Recording[1].Provisioned != "" {
		t.Fatalf("with deleteRemoved off, the rule should stay, unmarked: %+v", st.Recording)
	}
}

func TestExpandSecrets(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "pw"), []byte("hunter2\n"), 0o600)
	t.Setenv("PROV_USER", "ann")
	var deps []string
	got, err := expandSecrets("ntfy://${PROV_USER}:$__file{pw}@ntfy.example.com/alerts $5 ${lower_ok}x", dir, &deps)
	if err == nil {
		t.Fatal("an unset variable wasn't an error")
	}
	got, err = expandSecrets("ntfy://${PROV_USER}:$__file{pw}@ntfy.example.com/alerts $5", dir, &deps)
	if err != nil || got != "ntfy://ann:hunter2@ntfy.example.com/alerts $5" || len(deps) != 2 || deps[1] != filepath.Join(dir, "pw") {
		t.Fatalf("%q %v %v", got, err, deps)
	}
	if _, err := expandSecrets("$__file{/nonexistent/x}", dir, &deps); err == nil {
		t.Fatal("a missing file wasn't an error")
	}
}
