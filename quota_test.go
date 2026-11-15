package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// usageOf reads an organization's usage from GET /api/orgs, as a server admin sees it.
func usageOf(t *testing.T, do func(method, path, auth, body string, hdr ...string) (int, string), org int) Usage {
	t.Helper()
	_, b := do("GET", "/api/orgs", "admin", "")
	var v struct{ Orgs []orgView }
	json.Unmarshal([]byte(b), &v)
	for _, o := range v.Orgs {
		if o.ID == org {
			return o.Usage
		}
	}
	t.Fatalf("no organization %d: %s", org, b)
	return Usage{}
}

func setLimits(t *testing.T, do func(method, path, auth, body string, hdr ...string) (int, string), org int, name, limits string) {
	t.Helper()
	if code, b := do("PUT", fmt.Sprint("/api/orgs/", org), "admin", fmt.Sprintf(`{"name":%q,"limits":%s}`, name, limits)); code != 204 {
		t.Fatalf("limits of %d: %d %s", org, code, b)
	}
}

func TestQuotaCounts(t *testing.T) {
	s, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"dashboards":1,"agents":1,"users":2}`)
	for _, c := range []struct{ method, path, body, limit string }{
		{"POST", "/api/dashboards", `{"name":"More"}`, "limit of 1 dashboards"},
		{"POST", "/api/dashboards/import", `{"unidash":"dashboard","version":1,"name":"More","widgets":[]}`, "limit of 1 dashboards"},
		{"POST", "/api/agents", `{"name":"pc9"}`, "limit of 1 agents"},
		{"PUT", "/api/org/members/alice", `{"modules":["*"]}`, "limit of 2 users"},
	} {
		if code, b := do(c.method, c.path, "bob", c.body); code != 429 || !strings.Contains(b, "the organization's "+c.limit) {
			t.Errorf("%s %s over organization 2's limits: %d %s", c.method, c.path, code, b)
		}
	}
	if u := usageOf(t, do, 2); u.Dashboards != 1 || u.Agents != 1 || u.Users != 2 {
		t.Errorf("organization 2's usage: %+v", u)
	}
	if _, b := do("GET", "/api/org", "bob", ""); !strings.Contains(b, `"dashboards":1`) {
		t.Errorf("organization 2's usage for its admin: %s", b)
	}
	// Organization 1 still makes them, and its users limit holds for new users too (they're in 1).
	if code, b := do("POST", "/api/agents", "dave", `{"name":"pc9"}`); code != 200 {
		t.Errorf("organization 1 adds an agent: %d %s", code, b)
	}
	setLimits(t, do, 1, "Main", `{"users":4}`)
	if code, b := do("PUT", "/api/users/zed", "admin", `{"password":"12345678"}`); code != 429 || !strings.Contains(b, "limit of 4 users") {
		t.Errorf("a fifth user in organization 1: %d %s", code, b)
	}
	// A user's own limit on the dashboards they own.
	if code, b := do("PUT", "/api/users/alice/limits", "admin", `{"dashboards":1,"streams":5}`); code != 204 {
		t.Fatalf("alice's limits: %d %s", code, b)
	}
	if code, b := do("POST", "/api/dashboards", "alice", `{"name":"A1"}`); code != 200 {
		t.Fatalf("alice's first dashboard: %d %s", code, b)
	}
	if code, b := do("POST", "/api/dashboards", "alice", `{"name":"A2"}`); code != 429 || !strings.Contains(b, "your limit of 1 dashboards") {
		t.Errorf("alice's second dashboard: %d %s", code, b)
	}
	if _, b := do("GET", "/api/users/alice/limits", "admin", ""); !strings.Contains(b, `"limits":{"dashboards":1}`) || !strings.Contains(b, `"dashboards":1`) {
		t.Errorf("alice's limits and usage (streams are organizations' only): %s", b)
	}
	// Alert rules: the rules of an organization's scheduler sources.
	rule := `{"id":"%s","when":{"week":{"mon":["07:00"]}},"do":[{"notify":"hi"}]}`
	two := `[` + fmt.Sprintf(rule, "a") + `,` + fmt.Sprintf(rule, "b") + `]`
	s.st.update(func(st *State) error {
		st.Orgs["2"].Limits.AlertRules = 2
		st.Instances["sched"] = &Instance{Module: "scheduler", Settings: map[string]string{"rules": two}, Org: 2}
		return nil
	})
	s.st.view(func(st *State) {
		if n := alertRules(st, 2); n != 2 {
			t.Errorf("organization 2's alert rules: %d", n)
		}
		more := &Instance{Module: "scheduler", Settings: map[string]string{"rules": `[` + fmt.Sprintf(rule, "c") + `]`}}
		if err := alertRulesQuota(st, 2, "sched2", more); err == nil || !strings.Contains(err.Error(), "limit of 2 alert rules") {
			t.Errorf("a third alert rule: %v", err)
		}
		if err := alertRulesQuota(st, 2, "sched", &Instance{Module: "scheduler", Settings: map[string]string{"rules": two}}); err != nil {
			t.Errorf("saving the same two again: %v", err)
		}
		if err := alertRulesQuota(st, 1, "sched2", more); err != nil {
			t.Errorf("organization 1 has no limit: %v", err)
		}
	})
}

func TestQuotaQueries(t *testing.T) {
	s, do := orgsRig(t)
	now := time.Now().Unix()
	query := func(who string, from int64, hdr ...string) (int, string) {
		return do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", url.QueryEscape(`{module="logs"}`), from, now), who, "", hdr...)
	}
	setLimits(t, do, 1, "Main", `{"queriesPerMin":2}`)
	for i, want := range []int{200, 200, 429} {
		if code, b := query("alice", now-60); code != want || want == 429 && !strings.Contains(b, "the organization's limit of 2 queries a minute") {
			t.Errorf("query %d: %d %s", i+1, code, b)
		}
	}
	if code, _ := do("GET", "/api/query/labels", "alice", ""); code != 200 {
		t.Errorf("label lists aren't queries: %d", code)
	}
	if code, _ := query("bob", now-60); code != 200 {
		t.Errorf("organization 2 has its own count: %d", code)
	}
	if _, b := do("GET", "/api/org", "dave", ""); !strings.Contains(b, `"queriesPerMin":2`) {
		t.Errorf("organization 1's usage: %s", b)
	}
	setLimits(t, do, 2, "Customers", `{"queryRange":3600}`)
	if code, b := query("bob", now-7200); code != 400 || !strings.Contains(b, "limit of 3600 seconds a query may span") {
		t.Errorf("a query over organization 2's range: %d %s", code, b)
	}
	if code, b := do("GET", fmt.Sprintf("/loki/api/v1/query_range?query=%s&start=%d&end=%d", url.QueryEscape(`{module="logs"}`), now-7200, now), "udt_bob", ""); code != 400 {
		t.Errorf("a Loki query over organization 2's range: %d %s", code, b)
	}
	if code, b := query("bob", now-1800); code != 200 {
		t.Errorf("a query within the range: %d %s", code, b)
	}
	// At once: the organization's and the user's own.
	do("PUT", "/api/users/carol/limits", "admin", `{"queries":1}`)
	req := func(session string) *http.Request { // in organization 2, whose queries a minute have no limit
		r := httptest.NewRequest("GET", "/api/query", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: session})
		r.AddCookie(&http.Cookie{Name: "org", Value: "2"})
		return r
	}
	end, err := s.queryQuota(req("carol"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.queryQuota(req("carol")); err == nil || err.Error() != "over your limit of 1 queries at once" {
		t.Errorf("carol's second query at once: %v", err)
	}
	end()
	if end, err := s.queryQuota(req("carol")); err != nil {
		t.Errorf("carol's query once the first ended: %v", err)
	} else {
		end()
	}
	setLimits(t, do, 2, "Customers", `{"queries":1}`)
	end, err = s.queryQuota(req("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if u := usageOf(t, do, 2); u.Queries != 1 {
		t.Errorf("organization 2's queries running: %+v", u)
	}
	if _, err := s.queryQuota(req("bob")); err == nil || !strings.Contains(err.Error(), "the organization's limit of 1 queries at once") {
		t.Errorf("organization 2's second query at once: %v", err)
	}
	end()
}

func TestQuotaIngest(t *testing.T) {
	s, do := orgsRig(t)
	push := func(token string, lines int, text string) (int, string) {
		var vals []string
		for i := range lines {
			vals = append(vals, fmt.Sprintf(`["%d","%s %d"]`, time.Now().UnixNano()+int64(i), text, i))
		}
		return do("POST", "/loki/api/v1/push", token, `{"streams":[{"stream":{"job":"x"},"values":[`+strings.Join(vals, ",")+`]}]}`, "Content-Type", "application/json")
	}
	setLimits(t, do, 2, "Customers", `{"linesPerSec":10}`)
	if code, b := push("udt_bob", 20, "burst"); code != 204 {
		t.Fatalf("a burst: %d %s", code, b)
	}
	if code, b := push("udt_bob", 1, "more"); code != 429 || !strings.Contains(b, "the organization's limit of 10 lines a second") {
		t.Errorf("pushing on while over organization 2's rate: %d %s", code, b)
	}
	if code, b := push("udt_alice", 5, "other"); code != 204 {
		t.Errorf("organization 1 pushes meanwhile: %d %s", code, b)
	}
	if u := usageOf(t, do, 2); u.LinesPerSec <= 0 {
		t.Errorf("organization 2's lines a second: %+v", u)
	}
	// An agent's lines over the rate wait instead.
	f := s.hub.ensure("pc2/logs", "logs", false)
	start := time.Now()
	s.hub.publish(f, journal(time.Now().Unix(), "6", "app.service", "waits"))
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Errorf("an agent's line over organization 2's rate went in after %v", d)
	}
	// A user's own rate.
	do("PUT", "/api/users/alice/limits", "admin", `{"bytesPerSec":10}`)
	if code, b := push("udt_alice", 1, strings.Repeat("x", 50)); code != 204 {
		t.Fatalf("alice's first push: %d %s", code, b)
	}
	if code, b := push("udt_alice", 1, "y"); code != 429 || !strings.Contains(b, "your limit of 10 bytes a second") {
		t.Errorf("alice over her own rate: %d %s", code, b)
	}
	if _, b := do("GET", "/api/users/alice/limits", "admin", ""); !strings.Contains(b, `"bytesPerSec":`) || strings.Contains(b, `"bytesPerSec":0}`) {
		t.Errorf("alice's usage: %s", b)
	}
}

func TestQuotaStreams(t *testing.T) {
	s, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"streams":2}`)
	f := s.hub.ensure("pc2/logs", "logs", false)
	for i := range 4 {
		s.hub.publish(f, journal(time.Now().Unix(), "6", fmt.Sprintf("u%d.service", i), "line"))
	}
	if _, b := do("GET", "/api/feeds/pc2/logs", "bob", ""); !strings.Contains(b, "over the organization's limit of 2 streams") {
		t.Errorf("organization 2 over its streams: %s", b)
	}
	ls := s.hub.logs.Load()
	ls.mu.Lock()
	n := ls.perOrg[2]
	ls.mu.Unlock()
	if n != 3 { // its two, and the one lines over it go to with their labels as fields
		t.Errorf("organization 2 has %d streams", n)
	}
	if u := usageOf(t, do, 2); u.Streams != n {
		t.Errorf("organization 2's streams in its usage: %+v", u)
	}
	f1 := s.hub.ensure("pc1/logs", "logs", false)
	for i := range 4 {
		s.hub.publish(f1, journal(time.Now().Unix(), "6", fmt.Sprintf("u%d.service", i), "line"))
	}
	if _, b := do("GET", "/api/feeds/pc1/logs", "alice", ""); strings.Contains(b, "limit") {
		t.Errorf("organization 1 has no limit: %s", b)
	}
}

func TestQuotaStorage(t *testing.T) {
	s, do := orgsRig(t)
	setLimits(t, do, 2, "Customers", `{"retention":3600}`)
	setLimits(t, do, 1, "Main", `{"storedBytes":1}`)
	now := time.Now().Unix()
	f2, f1 := s.hub.ensure("pc2/logs", "logs", false), s.hub.ensure("pc1/logs", "logs", false)
	ls := s.hub.logs.Load()
	s.hub.publish(f2, journal(now-7200, "6", "u0.service", "old in 2"))
	s.hub.publish(f1, journal(now-7200, "6", "u0.service", "old in 1"))
	ls.sync()
	ls.flushDue(true) // the old lines' chunks
	s.hub.publish(f2, journal(now, "6", "u0.service", "recent"))
	ls.sync()
	ls.flushDue(true)
	if u := usageOf(t, do, 1); u.StoredBytes == 0 {
		t.Errorf("organization 1 stores nothing: %+v", u)
	}
	s.retainOrgs(ls, now)
	query := func(who, feed string) string {
		_, b := do("GET", fmt.Sprintf("/api/query?q=%s&from=%d&to=%d&limit=1000", url.QueryEscape(`{feed="`+feed+`"}`), now-3*3600, now+60), who, "")
		return b
	}
	if b := query("bob", "pc2/logs"); !strings.Contains(b, "recent") || strings.Contains(b, "old in 2") {
		t.Errorf("organization 2 after its retention: %s", b)
	}
	if b := query("alice", "pc1/logs"); strings.Contains(b, "old in 1") {
		t.Errorf("organization 1 after its stored bytes: %s", b)
	}
	if u := usageOf(t, do, 1); u.StoredBytes > 1 {
		t.Errorf("organization 1's stored bytes after its limit: %+v", u)
	}
}
