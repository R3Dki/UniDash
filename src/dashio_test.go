package unidash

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
			CSS: ".card { color: red }", Background: "image/png", Time: &TimeRange{"now-1h", "now"}, Variables: []*Variable{{Name: "src", Kind: "custom", Values: []string{"weather"}}},
			Widgets: []*Widget{{ID: "w1", Feed: "server/$src", Title: "Weather", X: 1, Y: 1, W: 4, H: 2, Options: json.RawMessage(`{"units":"metric"}`)}}}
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
	if code != 200 || d.Slug != "home-2" || d.Owner != "ann" || d.Public || d.Theme["accent"] != "#ff8a4c" || len(d.Widgets) != 1 || d.Background != "image/png" ||
		d.Time == nil || d.Time.From != "now-1h" || len(d.Variables) != 1 || string(d.Widgets[0].Options) != `{"units":"metric"}` {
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

// TestDashboardFileVariables checks that the time range, variables and widget options travel with a dashboard,
// and that files from before them still import.
func TestDashboardFileVariables(t *testing.T) {
	d := &Dashboard{Name: "Hosts", Time: &TimeRange{"now-24h", "now"},
		Variables: []*Variable{{Name: "host", Label: "Host", Kind: "agent", Default: "pc"}, {Name: "unit", Kind: "values", LabelName: "unit", Query: `{module="logs"}`, Multi: true}},
		Widgets:   []*Widget{{ID: "a", Feed: "$host/system", W: 4, H: 2, Options: json.RawMessage(`{"unit":"°C"}`)}, {ID: "q", Feed: "query", W: 6, H: 4}}}
	b, _ := json.Marshal(dashboardFile{Kind: "dashboard", Version: 1, Name: d.Name, Theme: d.Theme, Widgets: d.Widgets, Time: d.Time, Variables: d.Variables})
	var f dashboardFile
	json.Unmarshal(b, &f)
	got, _, err := f.dashboard()
	if err != nil {
		t.Fatal(err)
	}
	want := &Dashboard{Name: d.Name, Theme: map[string]string{}, Widgets: d.Widgets, Time: d.Time, Variables: d.Variables}
	if !strings.Contains(string(b), `"options":{"unit":"°C"}`) || mustJSON(got) != mustJSON(want) {
		t.Fatalf("round trip:\n got %s\nwant %s", mustJSON(got), mustJSON(want))
	}
	old := `{"unidash":"dashboard","version":1,"name":"Old","theme":{},"widgets":[{"id":"w1","feed":"server/weather","title":"","x":0,"y":0,"w":4,"h":2}]}`
	if f = (dashboardFile{}); json.Unmarshal([]byte(old), &f) != nil {
		t.Fatal("bad test file")
	}
	if got, _, err := f.dashboard(); err != nil || got.Time != nil || got.Variables != nil || got.Widgets[0].Options != nil {
		t.Fatalf("old file: %v %+v", err, got)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
