package unidash

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func newAvailServer(t *testing.T, st *store) (*Server, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	s := newServer(ctx, st, nil, "")
	s.openLogDB()
	t.Cleanup(func() { cancel(); s.wg.Wait(); s.closeLogDB() })
	return s, cancel
}

func newAvailStore(t *testing.T) *store {
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func availLog(s *Server) []availEvent { return s.availQuery("ORDER BY rowid") }

func checkEvents(t *testing.T, got []availEvent, want ...string) {
	t.Helper()
	var g []string
	for _, e := range got {
		g = append(g, fmt.Sprintf("%s %v %s", e.Who, e.Up, e.Note))
	}
	if strings.Join(g, "|") != strings.Join(want, "|") {
		t.Fatalf("events:\n got %q\nwant %q", g, want)
	}
}

func TestAvailabilityRecordsChangesOnly(t *testing.T) {
	s, stop := newAvailServer(t, newAvailStore(t))
	s.record(1, "pc", true, "")
	s.record(2, "pc", true, "again")
	s.record(3, "nas", false, "first")
	s.record(4, "pc", false, "off")
	s.record(5, "pc", false, "still off")

	c := &agentConn{name: "pc"}
	s.agentUp(c)
	s.agentDown(c)
	s.agentUp(c)
	old := "" // an older agent's goodbye has no reason
	c.bye.Store(&old)
	s.agentDown(c)
	c = &agentConn{name: "pc"}
	s.agentUp(c)
	stop()
	s.agentDown(c)
	checkEvents(t, availLog(s), "pc true ", "nas false first", "pc false off",
		"pc true ", "pc false connection lost", "pc true ", "pc false shut down", "pc true ", "pc false server stopped")
}

func TestAvailabilityStartStop(t *testing.T) {
	t.Parallel()
	st := newAvailStore(t)
	s, _ := newAvailServer(t, st)
	s.record(100, "server", true, "")
	s.record(150, "pc", true, "")
	s.record(160, "nas", false, "shut down")
	os.WriteFile(s.heartbeatPath(), []byte("200"), 0o600)
	start := time.Now().Unix()
	s.availabilityStart()
	events := availLog(s)
	checkEvents(t, events[3:], "server false stopped unexpectedly (crash or power loss)",
		"pc false unknown while the server was off", "server true ")
	if events[3].T != 200 || events[4].T != 200 || events[5].T < start {
		t.Fatalf("wrong times: %+v", events[3:])
	}
	if hb := s.lastHeartbeat(); hb < start {
		t.Fatalf("heartbeat %d wasn't written at start", hb)
	}

	// A clean stop, with an agent connected, and a restart don't count as a crash.
	c := &agentConn{name: "pc"}
	s.mu.Lock()
	s.agents["pc"] = c
	s.mu.Unlock()
	s.agentUp(c)
	s.availabilityStop("stopped")
	s2, _ := newAvailServer(t, st)
	s2.availabilityStart()
	checkEvents(t, availLog(s)[6:], "pc true ", "pc false server stopped", "server false stopped", "server true ")
}

// TestAvailabilityAgents runs real agents against the server: a shutdown with bye, a lost
// connection, and the API.
func TestAvailabilityAgents(t *testing.T) {
	t.Parallel()
	st := newAvailStore(t)
	token := "agent-token"
	st.update(func(s *State) error {
		s.Users["admin"] = &User{Admin: true}
		s.Logins[hashToken("sess")] = &Login{User: "admin"}
		s.Agents["pc"] = &AgentInfo{Token: hashToken(token)}
		s.Agents["nas"] = &AgentInfo{Token: hashToken("nas-token")}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	s := newServer(ctx, st, nil, "")
	ts := httptest.NewServer(s.handler())
	actx, acancel := context.WithCancel(context.Background())
	defer func() {
		acancel()
		cancel()
		ts.Close()
		s.wg.Wait()
		s.closeLogDB()
	}()
	s.start()

	call := func(method, path, tok, cookie string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "session", Value: cookie})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	type result struct {
		Machines []struct {
			Who   string
			Up    bool
			Since int64
			Note  string
		}
		Events []availEvent
	}
	get := func(query string) (r result) {
		t.Helper()
		code, body := call("GET", "/api/availability"+query, "", "sess")
		if code != 200 || json.Unmarshal([]byte(body), &r) != nil {
			t.Fatalf("GET /api/availability%s: %d %s", query, code, body)
		}
		return r
	}
	waitFor := func(up bool, note string) {
		t.Helper()
		for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
			if ev := get("?who=pc&limit=1").Events; len(ev) == 1 && ev[0].Up == up && ev[0].Note == note {
				return
			}
		}
		t.Fatalf("pc never went up=%v with note %q: %+v", up, note, get("").Events)
	}
	connect := func() (*agent, context.CancelFunc) {
		ctx, cancel := context.WithCancel(actx)
		a := newAgent(ctx, ts.URL, token, map[string]*Module{})
		go a.loop()
		waitFor(true, "")
		return a, cancel
	}

	a, stop := connect()
	a.leave("reboot")
	stop()
	waitFor(false, "machine rebooting")
	if f := s.hub.lookup("pc/agent"); f == nil || !strings.Contains(string(f.latest()), `"status":"rebooting"`) {
		t.Errorf("the agent's last message should say it is rebooting: %v", f)
	}
	_, stop = connect()
	stop()
	waitFor(false, "connection lost")

	if code, _ := call("POST", "/api/agent/bye", "wrong", ""); code != 401 {
		t.Errorf("bye with a wrong token: %d", code)
	}
	if code, _ := call("POST", "/api/agent/bye", "nas-token", ""); code != 204 {
		t.Errorf("bye from an offline agent: %d", code)
	}

	code, body := call("GET", "/api/availability", "", "sess")
	if code != 200 || !strings.HasPrefix(body, `{"events":[{"t":`) || !strings.Contains(body, `"who":"pc","up":false,"note":"connection lost"}`) ||
		!strings.Contains(body, `"machines":[{"who":"server","up":true,"since":`) {
		t.Fatalf("unexpected JSON: %d %s", code, body)
	}
	r := get("")
	checkEvents(t, r.Events, "pc false connection lost", "pc true ", "pc false machine rebooting", "pc true ", "server true ")
	m := r.Machines
	if len(m) != 3 || m[0].Who != "server" || !m[0].Up || m[0].Since != r.Events[4].T ||
		m[1].Who != "nas" || m[1].Up || m[1].Since != 0 || m[1].Note != "" ||
		m[2].Who != "pc" || m[2].Up || m[2].Since != r.Events[0].T || m[2].Note != "connection lost" {
		t.Fatalf("machines: %+v", m)
	}
	checkEvents(t, get("?who=server").Events, "server true ")
	checkEvents(t, get("?limit=2").Events, "pc false connection lost", "pc true ")
	for _, q := range []string{"?limit=0", "?limit=x"} {
		if code, _ := call("GET", "/api/availability"+q, "", "sess"); code != 400 {
			t.Errorf("%s: got %d, want 400", q, code)
		}
	}
	if code, _ := call("GET", "/api/availability", "", ""); code != 401 {
		t.Errorf("anonymous: got %d, want 401", code)
	}
}
