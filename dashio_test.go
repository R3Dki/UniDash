package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDashboardExportImport(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Edit: true, Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}
		st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"*": "view"}}
		for _, u := range []string{"admin", "ann", "bob"} {
			st.Logins[hashToken(u)] = &Login{User: u}
		}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home", Public: true, Theme: map[string]string{"accent": "#ff8a4c"},
			CSS: ".card { color: red }", Background: "image/png",
			Widgets: []*Widget{{ID: "w1", Feed: "server/weather", Title: "Weather", X: 1, Y: 1, W: 4, H: 2}}}
	})
	os.MkdirAll(s.backgroundPath(""), 0o750)
	os.WriteFile(s.backgroundPath("home"), png, 0o600)
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	call := func(method, path, who, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if who != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: who})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, _ := call("GET", "/api/dashboards/home/export", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("a guest exported a public dashboard: %d", code)
	}
	code, file := call("GET", "/api/dashboards/home/export", "bob", "")
	if code != 200 || !strings.Contains(file, `"unidash": "dashboard"`) || strings.Contains(file, "public") {
		t.Fatalf("export: %d %s", code, file)
	}
	if code, _ := call("POST", "/api/dashboards/import", "bob", file); code != http.StatusForbidden {
		t.Fatalf("a viewer imported: %d", code)
	}
	code, body := call("POST", "/api/dashboards/import", "ann", file)
	var d Dashboard
	json.Unmarshal([]byte(body), &d)
	if code != 200 || d.Slug != "home-2" || d.Owner != "ann" || d.Public || d.Theme["accent"] != "#ff8a4c" || len(d.Widgets) != 1 || d.Background != "image/png" {
		t.Fatalf("import: %d %s", code, body)
	}
	if b, _ := os.ReadFile(s.backgroundPath("home-2")); string(b) != string(png) {
		t.Fatal("the background wasn't copied")
	}
	for _, bad := range []string{`{"name":"x"}`, `{"unidash":"dashboard","version":9,"name":"x"}`, `{"unidash":"dashboard","version":1,"name":""}`,
		`{"unidash":"dashboard","version":1,"name":"x","background":{"type":"image/png","data":"bm9wZQ=="}}`, `not json`} {
		if code, _ := call("POST", "/api/dashboards/import", "admin", bad); code != http.StatusBadRequest {
			t.Errorf("imported %s: %d", bad, code)
		}
	}
}
