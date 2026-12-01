package unidash

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestMovedSetting: a setting whose list moved into records stays as the source has it whatever a save sends, and
// only the module itself takes it away, for its own feed, without the source starting again.
func TestMovedSetting(t *testing.T) {
	t.Parallel()
	const js = `{"api": 1, "name": "Checks",
		"actions": [{"name": "edit", "label": "Edit", "hidden": true}],
		"records": {"checks": {"key": "id", "write": "edit", "columns": {"id": "text", "url": "text"}}},
		"settings": [{"key": "checks", "label": "Checks", "lines": true, "moved": "checks"}, {"key": "every", "label": "Every"}]}`
	var m Manifest
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatal(err)
	}
	if err := m.check("checks"); err != nil {
		t.Fatal(err)
	}
	if set, err := checkSettings(&m, map[string]string{"every": "5"}, map[string]string{"checks": "a\nb", "every": "1"}, "server"); err != nil || set["checks"] != "a\nb" || set["every"] != "5" {
		t.Errorf("a save that leaves it out: %v %v", set, err)
	}
	if set, _ := checkSettings(&m, map[string]string{"checks": "new"}, nil, "server"); set["checks"] != "" {
		t.Errorf("nobody sets it any more: %v", set)
	}
	if set, _ := checkSettings(&m, map[string]string{"checks": "a"}, movedOf(&m, map[string]string{"checks": "a"}), "agent"); set["checks"] != "a" {
		t.Errorf("settings that arrive whole (an agent's, a provisioning file's) keep it: %v", set)
	}
	bad := m
	bad.Settings = []Setting{{Key: "x", Label: "X", Moved: "nope"}}
	if err := bad.check("checks"); err == nil || !strings.Contains(err.Error(), "moved") {
		t.Errorf("a table it hasn't: %v", err)
	}

	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	s := newServer(t.Context(), st, map[string]*Module{"checks": {ID: "checks", Manifest: m}}, "")
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Logins[hashToken("admin")] = &Login{User: "admin"}
		st.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token"), Modules: []string{"checks"},
			Config: map[string]*AgentModule{"checks": {Settings: map[string]string{"checks": "a", "every": "1"}}}}
		return nil
	})
	h := s.handler()
	call := func(path, auth string) int {
		req := httptest.NewRequest("DELETE", path, nil)
		if tok, ok := strings.CutPrefix(auth, "Bearer "); ok {
			req.Header.Set("Authorization", "Bearer "+tok)
		} else {
			req.AddCookie(&http.Cookie{Name: "session", Value: auth})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := call("/api/feeds/pc/checks/settings/checks", "admin"); code != http.StatusForbidden {
		t.Errorf("a user, even an admin: %d", code)
	}
	if code := call("/api/feeds/self/checks/settings/every", "Bearer pc-token"); code != http.StatusNotFound {
		t.Errorf("a setting that didn't move: %d", code)
	}
	if code := call("/api/feeds/self/checks/settings/checks", "Bearer pc-token"); code != http.StatusNoContent {
		t.Fatalf("the module itself: %d", code)
	}
	s.st.view(func(st *State) {
		if set := st.Agents["pc"].Config["checks"].Settings; set["checks"] != "" || set["every"] != "1" {
			t.Errorf("left: %v", set)
		}
	})
}

// TestStreamSelfAgent: an agent's module follows its own feed's stream (its records' changes) even where agents may
// not read feeds, and still may not read its other feeds by name.
func TestStreamSelfAgent(t *testing.T) {
	t.Parallel()
	s, _ := recordsRig(t)
	r := *s.rule()
	r.AgentRead = false
	s.rules.Store(&r)
	h := s.handler()
	code := func(feeds string) int {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		req := httptest.NewRequest("GET", "/api/stream?feeds="+feeds, nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer pc-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req) // returns when the stream's context ends
		return rec.Code
	}
	if c := code("self/net"); c != http.StatusOK {
		t.Errorf("its own feed: %d", c)
	}
	if c := code("server/home"); c != http.StatusForbidden {
		t.Errorf("a feed it may not read: %d", c)
	}
}
