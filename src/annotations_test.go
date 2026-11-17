package unidash

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// annotationRig serves the annotation routes for admin, ann (sees system only, views home), ed
// (edits home) and two tokens, and returns a request helper: auth is a session or "Bearer …".
func annotationRig(t *testing.T) (*Server, func(method, path, auth, body string) (int, string)) {
	t.Helper()
	s := newLogTestServer(t, t.TempDir())
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Modules: []string{"system"}, Dashboards: map[string]string{"home": "view"}}
		st.Users["ed"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"home": "edit"}}
		for _, n := range []string{"admin", "ann", "ed"} {
			st.Logins[hashToken(n)] = &Login{User: n}
		}
		st.Tokens[hashToken("udt_full")] = &APIToken{ID: "f", Name: "deploys", User: "ed", Scope: "full"}
		st.Tokens[hashToken("udt_read")] = &APIToken{ID: "r", Name: "grafana", User: "ed", Scope: "read"}
		st.Dashboards["home"] = &Dashboard{Slug: "home", Name: "Home"}
		st.Dashboards["secret"] = &Dashboard{Slug: "secret", Name: "Secret"}
		return nil
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/annotations", s.getAnnotations)
	mux.HandleFunc("POST /api/annotations", s.postAnnotation)
	mux.HandleFunc("DELETE /api/annotations/{id}", s.deleteAnnotation)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return s, func(method, path, auth, body string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if a, ok := strings.CutPrefix(auth, "Bearer "); ok {
			req.Header.Set("Authorization", "Bearer "+a)
		} else if auth != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: auth})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(b))
	}
}

func TestAnnotationAPI(t *testing.T) {
	s, do := annotationRig(t)
	now := time.Now().UnixMilli()
	post := func(auth, body string) (int, int64) {
		code, b := do("POST", "/api/annotations", auth, body)
		var r struct{ ID int64 }
		json.Unmarshal([]byte(b), &r)
		if code != 200 {
			t.Logf("POST %s as %s: %d %s", body, auth, code, b)
		}
		return code, r.ID
	}
	list := func(auth, query string) []annotation {
		code, b := do("GET", "/api/annotations?"+query, auth, "")
		var out []annotation
		if code != 200 || json.Unmarshal([]byte(b), &out) != nil {
			t.Fatalf("GET %s as %s: %d %s", query, auth, code, b)
		}
		return out
	}
	texts := func(l []annotation) (out []string) {
		for _, a := range l {
			out = append(out, a.Text)
		}
		return out
	}

	_, deploy := post("ed", fmt.Sprintf(`{"time": %d, "text": "deploy v2", "tags": ["deploy", "web"], "tone": "accent"}`, now-60_000))
	_, outage := post("admin", fmt.Sprintf(`{"time": "%s", "end": %d, "text": "outage", "tags": ["incident"], "tone": "bad"}`,
		time.UnixMilli(now-30*60_000).UTC().Format(time.RFC3339Nano), (now-20*60_000)/1000))
	_, _ = post("ed", `{"text": "home note", "dashboard": "home"}`)
	_, _ = post("Bearer udt_full", `{"text": "nas reboot", "feed": "nas/system", "tags": ["reboot"]}`)
	_, _ = post("admin", `{"text": "logs only", "feed": "desk/logs"}`)
	if deploy == 0 || outage == 0 {
		t.Fatal("not added")
	}

	all := list("admin", "")
	if got := strings.Join(texts(all), "|"); got != "outage|deploy v2|home note|nas reboot|logs only" {
		t.Errorf("admin sees %q", got)
	}
	if a := all[0]; a.Time != now-30*60_000 || a.End != (now-20*60_000)/1000*1000 || a.Tone != "bad" || a.User != "admin" || a.Tags[0] != "incident" {
		t.Errorf("outage: %+v", a)
	}
	if a := all[1]; a.Time != now-60_000 || a.End != 0 || a.User != "ed" || len(a.Tags) != 2 {
		t.Errorf("deploy: %+v", a)
	}
	// ann sees system feeds and views home, but not desk/logs (the logs module)
	if got := strings.Join(texts(list("ann", "")), "|"); got != "outage|deploy v2|home note|nas reboot" {
		t.Errorf("ann sees %q", got)
	}
	if got := strings.Join(texts(list("admin", "tags=deploy,web")), "|"); got != "deploy v2" {
		t.Errorf("tags: %q", got)
	}
	if got := strings.Join(texts(list("admin", "feed=nas/system")), "|"); got != "outage|deploy v2|home note|nas reboot" {
		t.Errorf("feed: %q", got)
	}
	if got := strings.Join(texts(list("admin", "dashboard=other")), "|"); got != "outage|deploy v2|nas reboot|logs only" {
		t.Errorf("another dashboard: %q", got)
	}
	// a range counts when it overlaps: 25 to 22 minutes ago catches the outage only
	if got := strings.Join(texts(list("Bearer udt_read", fmt.Sprintf("from=%d&to=%d", (now-25*60_000)/1000, (now-22*60_000)/1000))), "|"); got != "outage" {
		t.Errorf("window: %q", got)
	}
	if code, _ := do("GET", "/api/annotations?feed=desk/logs", "ann", ""); code != 403 {
		t.Errorf("ann asked for a feed she can't read: %d", code)
	}
	if code, _ := do("GET", "/api/annotations", "", ""); code != 401 {
		t.Errorf("no login: %d", code)
	}

	for _, c := range []struct {
		auth, body string
		code       int
	}{
		{"", `{"text": "x"}`, 401},
		{"Bearer udt_read", `{"text": "x"}`, 401},
		{"ann", `{"text": "x", "dashboard": "home"}`, 403}, // only views it
		{"ed", `{"text": "x", "dashboard": "secret"}`, 403},
		{"ed", `{"text": "x", "dashboard": "nope"}`, 404},
		{"ann", `{"text": "x", "feed": "desk/logs"}`, 403},
		{"ann", `{"text": ""}`, 400},
		{"ann", `{"text": "` + strings.Repeat("a", 2049) + `"}`, 400},
		{"ann", `{"text": "x", "tags": ["1","2","3","4","5","6","7","8","9","10","11"]}`, 400},
		{"ann", `{"text": "x", "tags": ["` + strings.Repeat("a", 65) + `"]}`, 400},
		{"ann", `{"text": "x", "tags": ["a,b"]}`, 400},
		{"ann", `{"text": "x", "tone": "red; background: url(x)"}`, 400},
		{"ann", `{"text": "x", "time": 2000, "end": 1000}`, 400},
		{"ann", `{"text": "x", "time": "yesterday"}`, 400},
	} {
		if code, b := do("POST", "/api/annotations", c.auth, c.body); code != c.code {
			t.Errorf("POST %.60s as %q: %d %s, want %d", c.body, c.auth, code, b, c.code)
		}
	}

	if code, _ := do("DELETE", fmt.Sprint("/api/annotations/", deploy), "ann", ""); code != 403 {
		t.Errorf("ann deleted ed's: %d", code)
	}
	if code, _ := do("DELETE", fmt.Sprint("/api/annotations/", deploy), "Bearer udt_full", ""); code != 204 {
		t.Errorf("ed's token couldn't delete ed's: %d", code)
	}
	if code, _ := do("DELETE", fmt.Sprint("/api/annotations/", outage), "admin", ""); code != 204 {
		t.Errorf("admin couldn't delete: %d", code)
	}
	if code, _ := do("DELETE", fmt.Sprint("/api/annotations/", outage), "admin", ""); code != 404 {
		t.Errorf("deleted twice: %d", code)
	}
	if got := len(list("admin", "")); got != 3 {
		t.Errorf("%d left, want 3", got)
	}

	// retention: older than the history's Delete setting goes, ranges by their end
	day := int64(86400)
	s.addAnnotation(annotation{Time: (now/1000 - 800*day) * 1000, Text: "ancient"})
	s.addAnnotation(annotation{Time: (now/1000 - 800*day) * 1000, End: (now/1000 - 100*day) * 1000, Text: "long range"})
	s.pruneAnnotations(now / 1000)
	if got := strings.Join(texts(list("admin", fmt.Sprintf("from=%d", now/1000-900*day))), "|"); got != "long range|home note|nas reboot|logs only" {
		t.Errorf("after pruning: %q", got)
	}
}
