package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuditAndModuleLogs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "tick"), 0o755)
	os.WriteFile(filepath.Join(dir, "tick", "module.json"), []byte(`{"name":"Tick","actions":[{"name":"hello","label":"Say hello"},{"name":"bye","label":"Bye"}]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "tick", "run"), []byte("#!/bin/sh\necho \"did $1\"\n"), 0o755)
	hash := hashPassword("password1")
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Password: hash, Admin: true}
		st.Users["kid"] = &User{Password: hash, Modules: []string{"tick"}, Actions: []string{"tick/hello"}, Dashboards: map[string]string{"*": "view"}}
		st.Instances["tick"] = &Instance{Module: "tick"}
		st.Agents["desk"] = &AgentInfo{Token: hashToken("desk-token")}
	})
	s.setModules(loadModules(dir), nil)
	s.openLogDB()
	defer s.closeLogDB()
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	call := func(method, path, auth, body string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if strings.HasPrefix(auth, "Bearer ") {
			req.Header.Set("Authorization", auth)
		} else if auth != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: auth})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		cookie := ""
		for _, c := range resp.Cookies() {
			cookie = c.Value
		}
		return resp.StatusCode, string(b), cookie
	}
	call("POST", "/api/login", "", `{"user":"kid","password":"wrong-one"}`)
	_, _, kid := call("POST", "/api/login", "", `{"user":"kid","password":"password1"}`)
	_, _, admin := call("POST", "/api/login", "", `{"user":"admin","password":"password1","remember":true}`)
	call("POST", "/api/feeds/server/tick/actions/hello", kid, `{"args":{"mac":"aa:bb"}}`)
	call("POST", "/api/feeds/server/tick/actions/bye", kid, "")
	call("POST", "/api/feeds/server/tick/actions/hello", "Bearer "+s.internal, "") // a module: not a user's doing
	call("POST", "/api/dashboards", admin, `{"name":"Living room"}`)
	call("PUT", "/api/agents/desk/config", admin, `{"modules":{}}`)
	call("GET", "/api/dashboards", admin, "")

	_, body, _ := call("GET", "/api/audit", admin, "")
	var entries []auditEntry
	json.Unmarshal([]byte(body), &entries)
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%s|%s|%v|%s", e.User, e.What, e.OK, e.Target))
	}
	want := []string{
		"admin|Changed the modules of agent desk|true|agent:desk",
		`admin|Created dashboard "Living room"|true|`,
		"kid|Pressed Bye on server/tick|false|feed:server/tick",
		"kid|Pressed Say hello on server/tick (mac=aa:bb)|true|feed:server/tick",
		"admin|Logged in, automatically from now on on this device|true|",
		"kid|Logged in|true|",
		"kid|Failed to log in|false|",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit log:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(entries) > 2 && (entries[2].Error == "" || !strings.Contains(entries[2].Device, "127.0.0.1")) {
		t.Errorf("a refused action should say why and from where: %+v", entries[2])
	}
	if _, body, _ := call("GET", "/api/audit?user=kid&limit=2", admin, ""); strings.Count(body, `"user":"kid"`) != 2 || strings.Contains(body, "admin") {
		t.Errorf("filtered audit: %s", body)
	}
	if code, _, _ := call("GET", "/api/audit", kid, ""); code != 403 {
		t.Errorf("only admins read the audit log: %d", code)
	}

	// The module log: a failing module, the same error again, the agent going away, working again.
	f := s.hub.ensure("desk/power", "power", true)
	s.hub.setStatus(f, false, "boom")
	s.hub.setStatus(f, false, "boom")
	s.hub.setStatus(f, true, "")
	s.hub.setStatus(f, false, "boom")
	s.hub.setStatus(f, false, "")
	s.record(1, "desk", true, "")
	logs := func(q string) []logLine {
		t.Helper()
		_, body, _ := call("GET", "/api/logs?"+q, admin, "")
		var out []logLine
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatalf("%s: %s", q, body)
		}
		return out
	}
	kinds := func(ls []logLine) (out []string) {
		for _, l := range ls {
			out = append(out, l.Kind+" "+l.Text)
		}
		return out
	}
	if k := kinds(logs("agent=desk")); strings.Join(k, "|") != "ok Working again|error boom|change Changed the modules of agent desk|online connected" {
		t.Errorf("agent log: %q", k)
	}
	if k := kinds(logs("feed=server/tick")); len(k) != 2 || !strings.HasPrefix(k[0], "action Pressed Bye on server/tick: failed") {
		t.Errorf("feed log: %q", k)
	}
	if code, _, _ := call("GET", "/api/logs?feed=x", admin, ""); code != 400 {
		t.Errorf("a bad feed should be refused: %d", code)
	}
}

func TestAuditFeedAndForwarding(t *testing.T) {
	t.Parallel()
	s, get := queryRig(t)
	s.st.update(func(st *State) error {
		st.Users["bob"] = &User{Modules: []string{"*"}}
		st.Logins[hashToken("bob")] = &Login{User: "bob"}
		return nil
	})
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	put := func(body string) {
		t.Helper()
		req, _ := http.NewRequest("PUT", ts.URL+"/api/audit/settings", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 204 {
			t.Fatalf("audit settings %s: %v %v", body, resp, err)
		}
	}
	if keep := s.logsKeep(s.historySettings())("server/audit", "audit"); keep != 365*86400 {
		t.Errorf("the audit feed keeps a year by default, got %d s", keep)
	}

	// syslog over UDP
	udp, _ := net.ListenPacket("udp", "127.0.0.1:0")
	defer udp.Close()
	put(`{"keep":86400,"forward":"udp://` + udp.LocalAddr().String() + `"}`)
	udp.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4096)
	n, _, err := udp.ReadFrom(buf)
	if msg := string(buf[:n]); err != nil || !strings.HasPrefix(msg, "<110>1 ") || !strings.Contains(msg, " unidash - change - {") || !strings.Contains(msg, `"what":"Changed the audit settings"`) {
		t.Errorf("syslog: %q %v", msg, err)
	}
	if keep := s.logsKeep(s.historySettings())("server/audit", "audit"); keep != 86400 {
		t.Errorf("keep: %d", keep)
	}

	// a JSON webhook, with its Authorization header kept from browsers
	got := make(chan string, 4)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- r.Header.Get("Authorization") + " " + string(b)
	}))
	defer hook.Close()
	put(`{"keep":86400,"forward":"` + hook.URL + `","auth":"Bearer x"}`)
	select {
	case m := <-got:
		if !strings.HasPrefix(m, "Bearer x {") || !strings.Contains(m, `"user":"admin"`) || !strings.Contains(m, `"kind":"change"`) {
			t.Errorf("webhook: %s", m)
		}
	case <-time.After(5 * time.Second):
		t.Error("nothing reached the webhook")
	}
	if _, body := get("/api/audit/settings", "sess"); strings.Contains(body, "Bearer") || !strings.Contains(body, `"hasAuth":true`) {
		t.Errorf("settings: %s", body)
	}

	// searchable in the log store, by admins only
	s.hub.logs.Load().sync()
	q := "/api/query?q=" + url.QueryEscape(`{feed="server/audit", kind="change", user="admin", ok="true"}`)
	if _, body := get(q, "sess"); !strings.Contains(body, `"line":"Changed the audit settings"`) {
		t.Errorf("admin's search: %s", body)
	}
	if _, body := get(q, "bob"); strings.Contains(body, "Changed") {
		t.Errorf("bob sees every module, but not the audit feed: %s", body)
	}
	if code, _ := get("/api/feeds/server/audit", "bob"); code < 400 {
		t.Errorf("bob read the audit feed: %d", code)
	}
}

// TestURLPasswordsHidden (security review): the results cache's, catalogs' and the audit webhook's URLs go to
// browsers without their passwords, the same hidden URL back keeps the saved one, and the webhook's Authorization
// header doesn't follow the entries to another address.
func TestURLPasswordsHidden(t *testing.T) {
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer hook.Close()
	s, call := orgRig(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Catalogs = []Catalog{{Name: "c", URL: "https://u:t0ken@git.example/c.git"}}
	})
	put := func(path, body string) {
		t.Helper()
		if code, b := call("PUT", path, "admin", body); code != 204 {
			t.Fatalf("PUT %s %s: %d %s", path, body, code, b)
		}
	}
	saved := func() (r Rules, a AuditSettings) {
		s.st.view(func(st *State) { r, a = st.Rules, st.Audit })
		return
	}

	put("/api/rules", `{"queryCacheUrl":"redis://u:pa55@127.0.0.1:1"}`)
	_, b := call("GET", "/api/rules", "admin", "")
	var rules struct{ QueryCacheURL string }
	if json.Unmarshal([]byte(b), &rules); strings.Contains(b, "pa55") || rules.QueryCacheURL != "redis://u:xxxxx@127.0.0.1:1" {
		t.Errorf("rules: %s", b)
	}
	put("/api/rules", `{"queryCacheUrl":"`+rules.QueryCacheURL+`"}`)
	if r, _ := saved(); r.QueryCacheURL != "redis://u:pa55@127.0.0.1:1" {
		t.Errorf("the hidden URL back didn't keep the password: %s", r.QueryCacheURL)
	}
	put("/api/rules", `{"queryCacheUrl":"redis://u:xxxxx@elsewhere:6379"}`)
	if r, _ := saved(); strings.Contains(r.QueryCacheURL, "pa55") {
		t.Errorf("the password followed the URL elsewhere: %s", r.QueryCacheURL)
	}

	withPw := strings.Replace(hook.URL, "http://", "http://u:pa55@", 1)
	put("/api/audit/settings", `{"forward":"`+withPw+`","auth":"Bearer x"}`)
	if _, b := call("GET", "/api/audit/settings", "admin", ""); strings.Contains(b, "pa55") || !strings.Contains(b, "u:xxxxx@") {
		t.Errorf("audit settings: %s", b)
	}
	put("/api/audit/settings", `{"forward":"`+hideURLPassword(withPw)+`"}`)
	if _, a := saved(); a.Forward != withPw || a.Auth != "Bearer x" {
		t.Errorf("the same address, hidden: %+v", a)
	}
	put("/api/audit/settings", `{"forward":"https://elsewhere.example/hook"}`)
	if _, a := saved(); a.Auth != "" {
		t.Errorf("the Authorization header followed the entries elsewhere: %+v", a)
	}

	w := httptest.NewRecorder()
	s.listCatalogs(w, httptest.NewRequest("GET", "/api/catalogs", nil))
	if strings.Contains(w.Body.String(), "t0ken") || !strings.Contains(w.Body.String(), "https://u:xxxxx@git.example/c.git") {
		t.Errorf("catalogs: %s", w.Body.String())
	}
	if got := keepURLPassword("https://u:xxxxx@git.example/c.git", "https://u:t0ken@git.example/c.git"); got != "https://u:t0ken@git.example/c.git" {
		t.Errorf("keep: %s", got)
	}
}
