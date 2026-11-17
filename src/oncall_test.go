package unidash

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustRota(t *testing.T, sc *OnCallSchedule) *rota {
	t.Helper()
	r, err := sc.compile()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func shiftText(list []Shift) string {
	var out []string
	for _, s := range list {
		out = append(out, s.User+" "+s.From.Format("01-02 15:04 -07")+"→"+s.To.Format("01-02 15:04 -07"))
	}
	return strings.Join(out, "\n")
}

// Hand-overs stay at their time of day across DST; one the clock skips happens when it jumps.
func TestRotaDST(t *testing.T) {
	loc := rome(t)
	r := mustRota(t, &OnCallSchedule{Zone: "Europe/Rome", Layers: []Layer{{People: []string{"a", "b", "c"}, Start: "2026-03-27T09:00", Days: 1}}})
	got := shiftText(r.shifts(time.Date(2026, 3, 28, 0, 0, 0, 0, loc), time.Date(2026, 3, 31, 0, 0, 0, 0, loc)))
	want := `a 03-28 00:00 +01→03-28 09:00 +01
b 03-28 09:00 +01→03-29 09:00 +02
c 03-29 09:00 +02→03-30 09:00 +02
a 03-30 09:00 +02→03-31 00:00 +02`
	if got != want {
		t.Errorf("spring:\n%s\nwant\n%s", got, want)
	}
	if u, _ := r.at(time.Date(2026, 3, 27, 8, 59, 0, 0, loc)); u != "" {
		t.Errorf("before its start: %q", u)
	}

	w := mustRota(t, &OnCallSchedule{Zone: "Europe/Rome", Layers: []Layer{{People: []string{"a", "b"}, Start: "2026-03-22T02:30", Days: 7}}})
	if b := w.layers[0].begin(1); !b.Equal(time.Date(2026, 3, 29, 3, 0, 0, 0, loc)) {
		t.Errorf("skipped hand-over: %v", b)
	}
	if u, _ := w.at(time.Date(2026, 3, 29, 3, 0, 0, 0, loc)); u != "b" {
		t.Errorf("after the jump: %q", u)
	}
	a := mustRota(t, &OnCallSchedule{Zone: "Europe/Rome", Layers: []Layer{{People: []string{"a", "b"}, Start: "2026-10-18T02:30", Days: 7}}})
	b := a.layers[0].begin(1)
	if l := b.In(loc); l.Day() != 25 || l.Hour() != 2 || l.Minute() != 30 {
		t.Errorf("autumn hand-over: %v", l)
	}
	if u, _ := a.at(b.Add(-time.Second)); u != "a" {
		t.Errorf("before the autumn hand-over: %q", u)
	}
	if u, _ := a.at(b.Add(time.Hour + time.Second)); u != "b" {
		t.Errorf("an hour into it (the clock went back): %q", u)
	}
	if got := shiftText(a.shifts(b.Add(-time.Hour), b.Add(8*24*time.Hour))); strings.Count(got, "\n") != 2 {
		t.Errorf("one hand-over a week, also in autumn:\n%s", got)
	}
}

// The last layer with someone on call wins, restricted to its hours; overrides beat them all.
func TestRotaLayers(t *testing.T) {
	loc := rome(t)
	sc := &OnCallSchedule{Zone: "Europe/Rome", Layers: []Layer{
		{Name: "nights", People: []string{"ann", "bob"}, Start: "2026-11-16T09:00", Days: 7},
		{Name: "office", People: []string{"cat"}, Start: "2026-11-16", Days: 1, Only: []Window{{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "09:00", To: "17:00"}}},
	}, Overrides: []Override{{User: "dan", From: "2026-11-17T12:00", To: "2026-11-17T14:00"}}}
	r := mustRota(t, sc)
	for _, c := range []struct {
		at, user, layer string
	}{{"2026-11-16T08:00", "", ""}, {"2026-11-16T10:00", "cat", "office"}, {"2026-11-16T18:00", "ann", "nights"},
		{"2026-11-17T12:30", "dan", "override"}, {"2026-11-21T10:00", "ann", "nights"}, {"2026-11-23T10:00", "cat", "office"},
		{"2026-11-23T08:59", "ann", "nights"}, {"2026-11-23T09:00", "cat", "office"}, {"2026-11-23T17:00", "bob", "nights"}} {
		at, _, _ := whenOf(c.at, loc)
		if u, l := r.at(at); u != c.user || l != c.layer {
			t.Errorf("%s: %s (%s), want %s (%s)", c.at, u, l, c.user, c.layer)
		}
	}
	from, _, _ := whenOf("2026-11-17T00:00", loc)
	got := shiftText(r.shifts(from, from.Add(24*time.Hour)))
	want := `ann 11-17 00:00 +01→11-17 09:00 +01
cat 11-17 09:00 +01→11-17 12:00 +01
dan 11-17 12:00 +01→11-17 14:00 +01
cat 11-17 14:00 +01→11-17 17:00 +01
ann 11-17 17:00 +01→11-18 00:00 +01`
	if got != want {
		t.Errorf("shifts:\n%s\nwant\n%s", got, want)
	}
	now, next := r.nowNext(from)
	if now.User != "ann" || next.User != "cat" || !next.From.Equal(now.To) {
		t.Errorf("now %+v next %+v", now, next)
	}
	for _, bad := range []OnCallSchedule{{Layers: []Layer{{People: []string{"a"}, Start: "2026-11-16", Days: 0}}},
		{Zone: "Mars/Base", Layers: []Layer{{People: []string{"a"}, Start: "2026-11-16", Days: 1}}},
		{Layers: []Layer{{People: []string{"a"}, Start: "2026-11-16", Days: 1, Only: []Window{{From: "9", To: "17:00"}}}}},
		{Layers: []Layer{{People: []string{"a"}, Start: "2026-11-16", Days: 1}}, Overrides: []Override{{User: "a", From: "2026-11-17T10:00", To: "2026-11-17T09:00"}}}} {
		if _, err := bad.compile(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

type sentPage struct {
	feed string
	args map[string]string
}

// onCallRig is a server with users tony (admin), amy and ben (in group ops), a notify source, contact routes and
// on-call sends recorded instead of made.
func onCallRig(t *testing.T) (*Server, func() []sentPage) {
	t.Helper()
	s := testServer(t, func(st *State) {
		st.Users["tony"] = &User{Admin: true}
		st.Users["amy"] = &User{Modules: []string{}}
		st.Users["ben"] = &User{Groups: []string{"ops"}}
		st.Groups["ops"] = &Group{}
		st.Instances["notify"] = &Instance{Module: "notify"}
		st.Instances["power"] = &Instance{Module: "power"}
		for _, u := range []string{"tony", "amy", "ben"} {
			st.Logins[hashToken(u)] = &Login{User: u}
		}
		st.Contacts = map[string]map[int][]Contact{"tony": {1: {{Source: "notify", Channel: "tg", To: "1234"}}},
			"ben": {1: {{Source: "notify"}, {Source: "notify", To: "ntfy://ntfy.sh/ben-secret"}}}}
	})
	s.modules()["notify"] = &Module{ID: "notify", Manifest: Manifest{Actions: []Action{{Name: "send"}}}}
	s.modules()["power"] = &Module{ID: "power", Manifest: Manifest{Actions: []Action{{Name: "off"}}}}
	var mu sync.Mutex
	var sent []sentPage
	old := oncallSend
	oncallSend = func(_ *Server, _ context.Context, feed string, args map[string]string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, sentPage{feed, args})
		return "tg: sent", nil
	}
	t.Cleanup(func() { oncallSend = old })
	return s, func() []sentPage {
		mu.Lock()
		defer mu.Unlock()
		out := sent
		sent = nil
		slices.SortFunc(out, func(a, b sentPage) int { return strings.Compare(a.args["to"], b.args["to"]) })
		return out
	}
}

func onCallSetup(t *testing.T, s *Server) {
	t.Helper()
	err := s.st.update(func(st *State) error {
		st.Schedules = map[string]*OnCallSchedule{"platform": {Layers: []Layer{{People: []string{"tony"}, Start: "2026-01-01", Days: 7}}}}
		st.Chains = map[string]*Chain{"platform": {Steps: []ChainStep{{Schedule: "platform", Wait: "10m"}, {Group: "ops", Users: []string{"amy"}, Wait: "15m"}}, Repeat: 1}}
		if err := checkSchedule(st, 1, st.Schedules["platform"]); err != nil {
			return err
		}
		return checkChain(st, 1, st.Chains["platform"])
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEscalation(t *testing.T) {
	s, sent := onCallRig(t)
	onCallSetup(t, s)
	if _, err := s.page(1, "nope", Page{Title: "x"}); err == nil {
		t.Fatal("paged a chain that isn't there")
	}
	id, err := s.page(1, "platform", Page{Title: "API down", Text: "5xx at 40%", Key: "e|{unit=\"api\"}", Link: "https://dash/explore?q=x"})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.page(1, "platform", Page{Title: "API down", Key: "e|{unit=\"api\"}"}); again != id {
		t.Fatalf("the same key joins the open page: %s, %s", again, id)
	}
	t0 := s.pageOf(id).Next
	s.escalate(t0)
	got := sent()
	if len(got) != 1 || got[0].feed != "server/notify" || got[0].args["to"] != "1234" || got[0].args["channels"] != "tg" ||
		got[0].args["title"] != "API down" || got[0].args["severity"] != "critical" || !strings.Contains(got[0].args["text"], "https://dash/explore?q=x") {
		t.Fatalf("step 1 notifies who's on call: %+v", got)
	}
	tok := strings.TrimPrefix(got[0].args["link"], "/oncall/p/")
	if got[0].args["ack"] != "/api/oncall/ack/"+tok || got[0].args["resolve"] != "/api/oncall/resolve/"+tok || len(tok) != 35 {
		t.Fatalf("links: %+v", got[0].args)
	}
	if p := s.pageOf(id); p.Step != 1 || !p.Next.Equal(t0.Add(10*time.Minute)) || !slices.Equal(p.People, []string{"tony"}) {
		t.Fatalf("after step 1: %+v", p)
	}
	s.escalate(t0.Add(9 * time.Minute))
	if len(sent()) != 0 {
		t.Fatal("step 2 waits 10 minutes")
	}
	s.escalate(t0.Add(10 * time.Minute))
	got = sent()
	if len(got) != 2 || got[0].args["to"] != "" || got[1].args["to"] != "ntfy://ntfy.sh/ben-secret" {
		t.Fatalf("step 2: ben's two routes: %+v", got)
	}
	p := s.pageOf(id)
	if !slices.Equal(p.People, []string{"tony", "amy", "ben"}) || !slices.ContainsFunc(p.Log, func(e PageEvent) bool { return e.User == "amy" && e.Text == "has no contact routes" }) {
		t.Fatalf("amy can't be reached: %+v", p)
	}

	// tony's link acknowledges, as tony: escalation stops
	pg, user, err := s.readToken(tok, time.Now())
	if err != nil || pg.ID != id || user != "tony" {
		t.Fatalf("token: %v %v %q", pg, err, user)
	}
	h := s.handler()
	req := httptest.NewRequest("POST", "/api/oncall/ack/"+tok, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "Acknowledged" {
		t.Fatalf("ack: %d %s", rec.Code, rec.Body)
	}
	if p := s.pageOf(id); p.State != "acknowledged" || p.AckBy != "tony" || !p.Next.IsZero() {
		t.Fatalf("acknowledged: %+v", p)
	}
	s.escalate(t0.Add(time.Hour))
	if len(sent()) != 0 {
		t.Fatal("an acknowledged page doesn't escalate")
	}
	if _, _, err := s.readToken(tok[:30]+"AAAAA", time.Now()); err == nil {
		t.Error("a changed token is refused")
	}
	if _, _, err := s.readToken(tok, time.Now().Add(8*24*time.Hour)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("an old link has expired: %v", err)
	}

	// the alert is over: the scheduler resolves the page by its key
	req = httptest.NewRequest("POST", "/api/oncall/chains/platform/page", strings.NewReader(`{"key": "e|{unit=\"api\"}", "state": "resolved"}`))
	req.AddCookie(&http.Cookie{Name: "session", Value: "tony"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if p := s.pageOf(id); rec.Code != 200 || p.State != "resolved" || p.DoneBy != "" {
		t.Fatalf("resolved by its alert: %d %s %+v", rec.Code, rec.Body, p)
	}

	// nobody acknowledges: the chain runs twice (repeat 1), then stops
	id2, _ := s.page(1, "platform", Page{Title: "Disk full", Severity: "warning"})
	t1 := s.pageOf(id2).Next
	for _, at := range []time.Duration{0, 10 * time.Minute, 25 * time.Minute, 35 * time.Minute, 50 * time.Minute, 2 * time.Hour} {
		s.escalate(t1.Add(at))
	}
	if n := len(sent()); n != 6 {
		t.Errorf("two rounds of three sends: %d", n)
	}
	if p := s.pageOf(id2); p.State != "triggered" || !p.Next.IsZero() || p.Round != 1 || p.Log[len(p.Log)-1].Text != "Nobody acknowledged it, and the chain has no more steps" {
		t.Errorf("the chain ended: %+v", p)
	}
	if msg, _ := s.resolvePage(id2, "amy", "the on-call page"); msg != "Resolved" {
		t.Error(msg)
	}
	if msg, _ := s.ackPage(id2, "amy", ""); msg != "It was resolved already by amy" {
		t.Error(msg)
	}
}

// Another instance carries on where the page is, as the state has it: a step cut short runs again, once.
func TestEscalationFailover(t *testing.T) {
	s, sent := onCallRig(t)
	onCallSetup(t, s)
	id, _ := s.page(1, "platform", Page{Title: "API down"})
	t0 := s.pageOf(id).Next
	s.escalate(t0)
	sent()
	s2 := newServer(context.Background(), s.st, s.modules(), "") // the same state, as a cluster's instances share it
	s2.escalate(t0.Add(time.Minute))
	if len(sent()) != 0 {
		t.Fatal("the next instance waits for the step's time too")
	}
	s2.escalate(t0.Add(10 * time.Minute))
	if got := sent(); len(got) != 2 {
		t.Fatalf("it runs step 2: %+v", got)
	}
	s.escalate(t0.Add(10 * time.Minute))
	if len(sent()) != 0 {
		t.Fatal("a step runs once")
	}
}

func onCallCall(t *testing.T, h http.Handler, user, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if user != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: user})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, strings.TrimSpace(string(b))
}

type personView struct {
	Name      string
	Reachable bool
}

func TestOnCallAPI(t *testing.T) {
	s, sent := onCallRig(t)
	h := s.handler()
	for _, c := range []struct {
		user, method, path, body string
		code                     int
	}{
		{"amy", "PUT", "/api/oncall/schedules/platform", `{"layers": [{"people": ["amy"], "start": "2026-11-16T09:00", "days": 7}]}`, 403},
		{"tony", "PUT", "/api/oncall/schedules/Bad", `{}`, 400},
		{"tony", "PUT", "/api/oncall/schedules/platform", `{"layers": [{"people": ["amy", "zed"], "start": "2026-11-16T09:00", "days": 7}]}`, 400},
		{"tony", "PUT", "/api/oncall/schedules/platform", `{"layers": [{"people": ["amy"], "start": "2026-11-16T09:00", "days": 7}], "extra": 1}`, 400},
		{"tony", "PUT", "/api/oncall/schedules/platform", `{"zone": "Europe/Rome", "layers": [{"people": ["amy", "tony"], "start": "2026-11-16T09:00", "days": 7}]}`, 204},
		{"tony", "PUT", "/api/oncall/chains/platform", `{"steps": [{"schedule": "nope"}]}`, 400},
		{"tony", "PUT", "/api/oncall/chains/platform", `{"steps": [{"schedule": "platform", "wait": "30s"}]}`, 400},
		{"tony", "PUT", "/api/oncall/chains/platform", `{"steps": [{"schedule": "platform", "wait": "10m"}, {"group": "ops"}]}`, 204},
		{"tony", "DELETE", "/api/oncall/schedules/platform", ``, 400}, // the chain uses it
		{"amy", "POST", "/api/oncall/schedules/platform/overrides", `{"user": "ben", "from": "2026-11-20T18:00", "to": "2026-11-21T08:00"}`, 204},
		{"ben", "POST", "/api/oncall/schedules/platform/overrides", `{"user": "ben", "from": "2026-11-22T18:00", "to": "2026-11-23T08:00"}`, 403},
		{"amy", "GET", "/api/oncall/contacts/tony", ``, 403},
		{"amy", "PUT", "/api/oncall/contacts/amy", `[{"source": "power"}]`, 400},
		{"amy", "PUT", "/api/oncall/contacts/amy", `[{"source": "notify", "to": "ftp://x"}]`, 400},
		{"amy", "PUT", "/api/oncall/contacts/amy", `[{"source": "notify", "channel": "mail", "to": "amy@example.com"}, {"source": "notify", "to": "ntfy://:tk_secret@ntfy.example/amy"}]`, 204},
		{"amy", "POST", "/api/oncall/chains/platform/page", `{"title": "x"}`, 403},
		{"", "GET", "/api/oncall", ``, 401},
	} {
		if code, body := onCallCall(t, h, c.user, c.method, c.path, c.body); code != c.code {
			t.Errorf("%s %s %s: %d %s, want %d", c.user, c.method, c.path, code, body, c.code)
		}
	}
	_, body := onCallCall(t, h, "amy", "GET", "/api/oncall/contacts/amy", "")
	if body != `[{"source":"notify","channel":"mail","to":"amy@example.com"},{"source":"notify","to":"ntfy://…"}]` {
		t.Errorf("a channel of one's own is masked: %s", body)
	}
	if code, _ := onCallCall(t, h, "amy", "PUT", "/api/oncall/contacts/amy", body); code != 204 {
		t.Fatal(code)
	}
	s.st.view(func(st *State) {
		if to := st.Contacts["amy"][1][1].To; to != "ntfy://:tk_secret@ntfy.example/amy" {
			t.Errorf("saving the masked list keeps the channel: %s", to)
		}
	})
	if code, body := onCallCall(t, h, "amy", "POST", "/api/oncall/contacts/amy/test", ""); code != 200 || !strings.Contains(body, "notified through notify/mail: tg: sent") || len(sent()) != 2 {
		t.Errorf("test: %d %s", code, body)
	}

	var view struct {
		CanEdit   bool
		Schedules []struct {
			Name      string
			Now, Next *Shift
			Overrides []Override
		}
		People  []personView
		Sources []sourceView
	}
	_, body = onCallCall(t, h, "amy", "GET", "/api/oncall", "")
	json.Unmarshal([]byte(body), &view)
	if view.CanEdit || len(view.Schedules) != 1 || view.Schedules[0].Now == nil || view.Schedules[0].Next == nil ||
		len(view.Schedules[0].Overrides) != 1 || view.Schedules[0].Overrides[0].By != "amy" || len(view.Sources) != 1 || view.Sources[0].Name != "notify" {
		t.Errorf("view: %s", body)
	}
	if !slices.ContainsFunc(view.People, func(p personView) bool { return p.Name == "amy" && p.Reachable }) {
		t.Errorf("amy is reachable: %+v", view.People)
	}
	code, body := onCallCall(t, h, "amy", "GET", "/api/oncall/schedules/platform/shifts?from=2026-11-16T00:00:00Z&to=2026-11-30T00:00:00Z", "")
	var shifts []Shift
	json.Unmarshal([]byte(body), &shifts)
	if code != 200 || len(shifts) != 5 || shifts[0].User != "" || shifts[1].User != "amy" || shifts[2].User != "ben" || shifts[2].Layer != "override" {
		t.Errorf("shifts: %d %s", code, body)
	}

	// paging, acknowledging from the page and from Telegram; amy covers today, whatever time it is
	if code, body := onCallCall(t, h, "amy", "POST", "/api/oncall/schedules/platform/overrides", `{"user": "amy", "from": "2026-01-01T00:00", "to": "2036-01-01T00:00"}`); code != 204 {
		t.Fatal(code, body)
	}
	code, body = onCallCall(t, h, "tony", "POST", "/api/oncall/chains/platform/page", `{"title": "Disk full", "severity": "warning"}`)
	var pg struct{ ID, State string }
	json.Unmarshal([]byte(body), &pg)
	if code != 200 || pg.State != "triggered" {
		t.Fatalf("page: %d %s", code, body)
	}
	s.escalate(s.pageOf(pg.ID).Next)
	got := sent()
	if len(got) != 2 {
		t.Fatalf("whoever is on call now: %+v", got)
	}
	tok := strings.TrimPrefix(got[0].args["link"], "/oncall/p/")
	code, body = onCallCall(t, h, "", "GET", "/api/oncall/link/"+tok, "")
	if code != 401 {
		t.Errorf("the link's page needs a login: %d", code)
	}
	code, body = onCallCall(t, h, "ben", "GET", "/api/oncall/link/"+tok, "")
	if code != 200 || !strings.Contains(body, `"title":"Disk full"`) {
		t.Errorf("link: %d %s", code, body)
	}
	code, body = onCallCall(t, h, "", "POST", "/api/oncall/telegram", `{"update_id": 1, "callback_query": {"id": "cb1", "from": {"username": "amyz"}, "data": "ack:`+tok+`"}}`)
	if code != 200 || body != `{"callback_query_id":"cb1","method":"answerCallbackQuery","text":"Acknowledged"}` {
		t.Errorf("telegram: %d %s", code, body)
	}
	if p := s.pageOf(pg.ID); p.State != "acknowledged" || !strings.Contains(p.Log[len(p.Log)-1].Text, "Telegram, @amyz") {
		t.Errorf("acknowledged from Telegram: %+v", p)
	}
	_, body = onCallCall(t, h, "", "POST", "/api/oncall/telegram", `{"callback_query": {"id": "cb2", "data": "ack:bogus"}}`)
	if !strings.Contains(body, "isn't valid") {
		t.Errorf("a bad token: %s", body)
	}
	if code, body = onCallCall(t, h, "ben", "POST", "/api/oncall/pages/"+pg.ID+"/resolve", ""); code != 200 || body != "Resolved" || s.pageOf(pg.ID).DoneBy != "ben" {
		t.Errorf("resolve: %d %s", code, body)
	}
}

// A route with a chain pages it for each alert, and resolves the page when the alert is over; quiet hours don't
// hold it.
func TestSchedulerChainRoute(t *testing.T) {
	s := testScheduler(t, `{"rules": [{"id": "e", "name": "Errors", "when": {"query": "q", "op": ">", "value": 1, "resolved": true},
		"do": [{"notify": "{{.labels.unit}} at {{.value}}", "tone": "bad", "send": "route"}]}],
	 "routes": [{"match": {"severity": "critical"}, "chain": "platform"}],
	 "quiet": [{"from": "00:00", "to": "23:59"}]}`)
	var got []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in map[string]string
		json.NewDecoder(req.Body).Decode(&in)
		in["path"] = req.URL.Path
		got = append(got, in)
		io.WriteString(w, `{"id": "abc", "state": "triggered"}`)
	}))
	t.Cleanup(srv.Close)
	s.base, s.client = srv.URL, srv.Client()
	f := &fakeQuery{series: []seriesValue{sv(2, "unit", "api")}}
	s.query = f.run
	at := fakeClock(s, time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC))
	at(0)
	if len(got) != 1 || got[0]["path"] != "/api/oncall/chains/platform/page" || got[0]["key"] != `e|{unit="api"}` || got[0]["state"] != "firing" ||
		got[0]["severity"] != "critical" || got[0]["text"] != "api at 2" || s.history[0].Steps[0].Result != "paged platform" {
		t.Fatalf("paged: %+v %+v", got, s.history[0])
	}
	f.series = nil
	at(time.Minute)
	if len(got) != 2 || got[1]["state"] != "resolved" || got[1]["key"] != `e|{unit="api"}` {
		t.Fatalf("resolved: %+v", got)
	}
	for _, bad := range []string{`{"chain": "platform", "send": "server/x"}`, `{"chain": "Not A Name"}`} {
		var rt route
		json.Unmarshal([]byte(bad), &rt)
		if rt.check(nil) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestProvisionOnCall(t *testing.T) {
	s, p, write := provTest(t)
	s.st.update(func(st *State) error {
		st.Users["amy"] = &User{}
		st.Logins[hashToken("amy")] = &Login{User: "amy"}
		return nil
	})
	write("schedules/oncall.json", `{"name": "platform", "zone": "Europe/Rome", "layers": [{"people": ["admin", "amy"], "start": "2026-11-16T09:00", "days": 7}],
		"overrides": [{"user": "amy", "from": "2026-11-20T18:00", "to": "2026-11-21T08:00"}]}`)
	write("chains/oncall.json", `[{"name": "platform", "steps": [{"schedule": "platform"}, {"users": ["admin"], "wait": "30m"}], "repeat": 2}]`)
	p.pass(s, false)
	s.st.view(func(st *State) {
		if sc, c := st.Schedules["platform"], st.Chains["platform"]; sc == nil || sc.Provisioned != "schedules/oncall.json" || sc.Overrides[0].ID != "file-1" ||
			c == nil || c.Repeat != 2 || c.Provisioned != "chains/oncall.json" {
			t.Fatalf("provisioned: %+v %+v", sc, c)
		}
	})
	h := s.handler()
	if code, body := onCallCall(t, h, "admin", "PUT", "/api/oncall/chains/platform", `{"steps": [{"users": ["admin"]}]}`); code != 409 {
		t.Errorf("a provisioned chain is read-only: %d %s", code, body)
	}
	if code, body := onCallCall(t, h, "amy", "POST", "/api/oncall/schedules/platform/overrides", `{"user": "amy", "from": "2026-11-27T18:00", "to": "2026-11-28T08:00"}`); code != 204 {
		t.Fatalf("its people still add overrides: %d %s", code, body)
	}
	write("schedules/oncall.json", `{"name": "platform", "layers": [{"people": ["amy"], "start": "2026-11-16T09:00", "days": 1}]}`)
	p.pass(s, false)
	s.st.view(func(st *State) {
		if sc := st.Schedules["platform"]; sc.Layers[0].Days != 1 || len(sc.Overrides) != 1 || sc.Overrides[0].By != "amy" {
			t.Errorf("a changed file keeps the UI's overrides: %+v", sc)
		}
	})
	write("chains/oncall.json", `[{"name": "platform", "steps": [{"schedule": "nope"}]}]`)
	p.pass(s, false)
	s.st.view(func(st *State) {
		if c := st.Chains["platform"]; c.Repeat != 2 {
			t.Errorf("a bad file keeps its last good version: %+v", c)
		}
	})
	write("chains/oncall.json", `[]`)
	write("schedules/oncall.json", `[]`)
	p.pass(s, false)
	s.st.view(func(st *State) {
		if len(st.Chains) != 0 || len(st.Schedules) != 0 {
			t.Errorf("gone from the files: %v %v", st.Chains, st.Schedules)
		}
	})
}

// Two instances sharing their state in PostgreSQL: a page opened on one escalates on the other, the next step runs
// on the first after the other is gone, and a link signed by one is good on the other.
func TestEscalationPG(t *testing.T) {
	u := pgURL(t)
	a, b := pgStore(t, t.TempDir(), u), pgStore(t, t.TempDir(), u)
	sa, sb := newServer(t.Context(), a, map[string]*Module{}, ""), newServer(t.Context(), b, map[string]*Module{}, "")
	a.update(func(st *State) error {
		st.Users["tony"], st.Users["amy"], st.Users["ben"] = &User{Admin: true}, &User{}, &User{Groups: []string{"ops"}}
		st.Groups["ops"] = &Group{}
		st.Contacts = map[string]map[int][]Contact{"tony": {1: {{Source: "notify"}}}, "ben": {1: {{Source: "notify"}}}}
		return nil
	})
	onCallSetup(t, sa)
	var mu sync.Mutex
	var sent []map[string]string
	old := oncallSend
	oncallSend = func(_ *Server, _ context.Context, _ string, args map[string]string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, args)
		return "sent", nil
	}
	t.Cleanup(func() { oncallSend = old })
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(sent)
	}

	id, err := sa.page(1, "platform", Page{Title: "API down"})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "b to see the page", func() bool { return sb.pageOf(id) != nil })
	t0 := sb.pageOf(id).Next
	sb.escalate(t0)
	within(t, "a to see step 1 done", func() bool { return sa.pageOf(id).Step == 1 })
	if count() != 1 {
		t.Fatalf("step 1 sent %d", count())
	}
	sa.escalate(t0.Add(10 * time.Minute)) // b is gone: a carries on from the state
	if count() != 2 {
		t.Fatalf("step 2 sent %d in all", count())
	}
	tok := strings.TrimPrefix(sent[1]["link"], "/oncall/p/")
	within(t, "b to see step 2 done", func() bool { return sb.pageOf(id).Step == 2 })
	_, user, err := sb.readToken(tok, time.Now())
	if err != nil || user != "ben" {
		t.Fatalf("a's link on b: %q %v", user, err)
	}
	if msg, err := sb.ackPage(id, user, "test"); msg != "Acknowledged" || err != nil {
		t.Fatal(msg, err)
	}
	within(t, "a to see it acknowledged", func() bool { return sa.pageOf(id).State == "acknowledged" })
	sa.escalate(t0.Add(time.Hour))
	sb.escalate(t0.Add(time.Hour))
	if count() != 2 {
		t.Errorf("acknowledged: no more sends, %d", count())
	}
}

// A deleted user leaves their contact routes, rotations, chains and overrides; what named them goes on without them
// and is flagged, pages they acknowledged escalate again, and their links only work for someone logged in.
func TestOnCallForgetUser(t *testing.T) {
	s, sent := onCallRig(t)
	onCallSetup(t, s)
	s.st.update(func(st *State) error {
		st.Contacts["amy"] = map[int][]Contact{1: {{Source: "notify"}}}
		st.Schedules["platform"].Layers = []Layer{{People: []string{"tony", "amy"}, Start: "2026-01-01", Days: 7}, {Name: "amy only", People: []string{"amy"}, Start: "2026-01-01", Days: 1}}
		st.Schedules["platform"].Overrides = []Override{{ID: "o1", User: "amy", From: "2026-01-01T00:00", To: "2036-01-01T00:00"}}
		st.Chains["platform"].Steps = []ChainStep{{Users: []string{"amy"}}, {Schedule: "platform"}}
		return nil
	})
	id, _ := s.page(1, "platform", Page{Title: "API down"})
	s.escalate(s.pageOf(id).Next)
	tok := strings.TrimPrefix(sent()[0].args["link"], "/oncall/p/")
	s.ackPage(id, "amy", "test")
	h := s.handler()
	if code, body := onCallCall(t, h, "tony", "DELETE", "/api/users/amy", ""); code != 204 {
		t.Fatal(code, body)
	}
	s.st.view(func(st *State) {
		sc, c := st.Schedules["platform"], st.Chains["platform"]
		if st.Contacts["amy"] != nil || len(sc.Overrides) != 0 || !slices.Equal(sc.Layers[0].People, []string{"tony"}) || len(sc.Layers[1].People) != 0 ||
			!slices.Equal(sc.Removed, []string{"amy"}) || len(c.Steps) != 1 || c.Steps[0].Schedule != "platform" || !slices.Equal(c.Removed, []string{"amy"}) {
			t.Fatalf("forgotten: %+v %+v %v", sc, c, st.Contacts)
		}
		if u, _ := mustRota(t, sc).at(time.Now()); u != "tony" {
			t.Errorf("the schedule goes on without her: %q", u)
		}
	})
	if p := s.pageOf(id); p.State != "triggered" || p.Step != 0 || p.AckBy != "" {
		t.Fatalf("her acknowledged page escalates again: %+v", p)
	}
	if code, _ := onCallCall(t, h, "", "POST", "/api/oncall/ack/"+tok, ""); code != 403 {
		t.Errorf("her link without a login: %d", code)
	}
	if code, body := onCallCall(t, h, "ben", "POST", "/api/oncall/ack/"+tok, ""); code != 200 || s.pageOf(id).AckBy != "ben" {
		t.Errorf("her link for someone logged in: %d %s", code, body)
	}
	if code, body := onCallCall(t, h, "tony", "PUT", "/api/oncall/schedules/platform", `{"layers": [{"people": ["tony"], "start": "2026-01-01", "days": 7}]}`); code != 204 {
		t.Fatal(code, body)
	}
	s.st.view(func(st *State) {
		if st.Schedules["platform"].Removed != nil {
			t.Error("saving clears the flag")
		}
	})

	// leaving an organization takes them out of its on-call
	if code, body := onCallCall(t, h, "tony", "DELETE", "/api/org/members/ben", ""); code != 204 {
		t.Fatal(code, body)
	}
	s.st.view(func(st *State) {
		if st.Contacts["ben"] != nil {
			t.Errorf("ben's routes: %v", st.Contacts["ben"])
		}
	})
}

func TestOnCallDeleteOrg(t *testing.T) {
	s, sent := onCallRig(t)
	s.st.update(func(st *State) error {
		st.OrgsOn, st.Orgs = true, map[string]*Org{"2": {Name: "Two"}}
		st.Users["amy"] = setMember(st.Users["amy"], 2, &Membership{})
		st.Instances["notify2"] = &Instance{Module: "notify", Org: 2}
		st.Contacts["amy"] = map[int][]Contact{2: {{Source: "notify2"}}}
		st.Schedules = map[string]*OnCallSchedule{"two": {Org: 2, Layers: []Layer{{People: []string{"amy"}, Start: "2026-01-01", Days: 7}}}}
		st.Chains = map[string]*Chain{"two": {Org: 2, Steps: []ChainStep{{Schedule: "two"}}}}
		return nil
	})
	id, err := s.page(2, "two", Page{Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	s.escalate(s.pageOf(id).Next)
	tok := strings.TrimPrefix(sent()[0].args["link"], "/oncall/p/")
	h := s.handler()
	if _, body := onCallCall(t, h, "tony", "GET", "/api/orgs", ""); !strings.Contains(body, `"on-call schedules":1`) {
		t.Errorf("counted: %s", body)
	}
	if code, body := onCallCall(t, h, "tony", "DELETE", "/api/orgs/2", ""); code != 204 {
		t.Fatal(code, body)
	}
	s.st.view(func(st *State) {
		if len(st.Schedules)+len(st.Chains)+len(st.Pages) != 0 || st.Contacts["amy"] != nil {
			t.Errorf("left: %v %v %v %v", st.Schedules, st.Chains, st.Pages, st.Contacts)
		}
	})
	if code, _ := onCallCall(t, h, "", "POST", "/api/oncall/ack/"+tok, ""); code != 404 {
		t.Errorf("its links stop working: %d", code)
	}
}

func TestOnCallPrune(t *testing.T) {
	s, _ := onCallRig(t)
	now := time.Now()
	s.st.update(func(st *State) error {
		st.Pages = map[string]*Page{"old": {ID: "old", State: "resolved", DoneAt: now.Add(-40 * 24 * time.Hour)},
			"recent": {ID: "recent", State: "resolved", DoneAt: now.Add(-10 * 24 * time.Hour)},
			"open":   {ID: "open", State: "triggered", Created: now.Add(-90 * 24 * time.Hour)}}
		st.OnCall.KeepDays = 60
		if prunePages(st, now) {
			t.Error("kept for 60 days")
		}
		st.OnCall.KeepDays = 0
		if !prunePages(st, now) || st.Pages["old"] != nil || st.Pages["recent"] == nil || st.Pages["open"] == nil {
			t.Errorf("30 days by default: %v", st.Pages)
		}
		return nil
	})
	h := s.handler()
	if code, _ := onCallCall(t, h, "tony", "PUT", "/api/oncall/settings", `{"keepDays": 4000}`); code != 400 {
		t.Errorf("too long: %d", code)
	}
	if code, _ := onCallCall(t, h, "amy", "PUT", "/api/oncall/settings", `{"keepDays": 5}`); code != 403 {
		t.Errorf("server admins only: %d", code)
	}
	if code, _ := onCallCall(t, h, "tony", "PUT", "/api/oncall/settings", `{"keepDays": 5}`); code != 204 || s.pageOf("recent") != nil {
		t.Errorf("a shorter time prunes at once: %d", code)
	}
}

// Due pages escalate side by side, at most escalations at a time.
func TestEscalationParallel(t *testing.T) {
	s, _ := onCallRig(t)
	onCallSetup(t, s)
	var mu sync.Mutex
	running, most := 0, 0
	oncallSend = func(_ *Server, _ context.Context, _ string, _ map[string]string) (string, error) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return "sent", nil
	}
	for i := range 20 {
		s.page(1, "platform", Page{Title: "x", Key: strconv.Itoa(i)})
	}
	start := time.Now()
	s.escalate(time.Now())
	if took := time.Since(start); most != escalations || took > 500*time.Millisecond {
		t.Errorf("at most %d at once, took %s (one after the other: 1s)", most, took)
	}
}

// Memberships changed by a users file or the users form (not a deletion) take the user out of on-call in the
// organizations they're no longer in, and only there.
func TestOnCallMembershipsChanged(t *testing.T) {
	s, p, write := provTest(t)
	s.st.update(func(st *State) error {
		st.OrgsOn, st.Orgs = true, map[string]*Org{"2": {Name: "Two"}}
		st.Users["boss"] = &User{Admin: true, NoMain: true}
		st.Instances["n1"], st.Instances["n2"] = &Instance{Module: "notify"}, &Instance{Module: "notify", Org: 2}
		st.Contacts = map[string]map[int][]Contact{"amy": {1: {{Source: "n1"}}, 2: {{Source: "n2"}}}}
		st.Schedules = map[string]*OnCallSchedule{
			"one": {Layers: []Layer{{People: []string{"amy"}, Start: "2026-01-01", Days: 7}}},
			"two": {Org: 2, Layers: []Layer{{People: []string{"amy", "boss"}, Start: "2026-01-01", Days: 7}}}}
		return nil
	})
	write("users/amy.json", `{"name": "amy", "password": "longpassword1", "orgs": {"2": {"modules": []}}}`)
	p.pass(s, false)
	write("users/amy.json", `{"name": "amy", "password": "longpassword1"}`) // out of organization 2
	p.pass(s, false)
	s.st.view(func(st *State) {
		if c := st.Contacts["amy"]; c[1] == nil || c[2] != nil {
			t.Errorf("routes: %v", c)
		}
		if one, two := st.Schedules["one"], st.Schedules["two"]; len(one.Layers[0].People) != 1 || one.Removed != nil ||
			!slices.Equal(two.Layers[0].People, []string{"boss"}) || !slices.Equal(two.Removed, []string{"amy"}) {
			t.Errorf("schedules: %+v %+v", one, two)
		}
	})
	// boss, no longer an admin, isn't in organization 2 any more
	if code, body := onCallCall(t, s.handler(), "admin", "PUT", "/api/users/boss", `{"admin": false, "modules": [], "actions": [], "dashboards": {}}`); code != 204 {
		t.Fatal(code, body)
	}
	s.st.view(func(st *State) {
		if two := st.Schedules["two"]; len(two.Layers[0].People) != 0 || !slices.Equal(two.Removed, []string{"amy", "boss"}) {
			t.Errorf("boss left: %+v", two)
		}
	})
}
