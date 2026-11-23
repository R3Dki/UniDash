package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamAndSourceKeys(t *testing.T) {
	g := newRig(t, func(st *State) {
		st.Instances["p"] = &Instance{Module: "probe", Settings: map[string]string{"mode": "fast"}}
		st.Instances["limited"] = &Instance{Module: "probe", RunAs: "kid"}
		st.Users["kid"] = &User{Modules: []string{"probe"}, Dashboards: map[string]string{}}
		st.Rules.AgentRead = false
	})
	full, limited := g.s.sourceKey("p"), g.s.sourceKey("limited")

	// The stream: the feed's kept data and status first, then new data as it comes.
	open := func(q, token string) (*http.Response, *bufio.Scanner) {
		t.Helper()
		req, _ := http.NewRequestWithContext(g.ctx, "GET", g.url+"/api/stream?feeds="+q, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp, bufio.NewScanner(resp.Body)
	}
	resp, sc := open("server/p", limited)
	if resp.StatusCode != 200 {
		t.Fatalf("a source running as kid may read probe feeds: %s", resp.Status)
	}
	var status, data int
	for start := time.Now(); data < 3 && time.Since(start) < 10*time.Second && sc.Scan(); {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, `{"f":"server/p","m":"probe","off":false`):
			status++
		case strings.HasPrefix(line, `{"f":"server/p","m":"probe","d":{"role":"server","mode":"fast"`):
			data++
		}
	}
	resp.Body.Close()
	if status != 1 || data < 3 {
		t.Fatalf("want the status and a stream of data, got %d status and %d data lines", status, data)
	}
	if resp, sc := open("self/probe", full); resp.StatusCode != 200 || !sc.Scan() || !strings.HasPrefix(sc.Text(), `{"f":"server/p","m":"probe"`) {
		t.Errorf("a source follows its own feed as self/<module>: %s %s", resp.Status, sc.Text())
	} else {
		resp.Body.Close()
	}
	for q, want := range map[string]int{"": 400, "server/nope": 400, "bad": 400} {
		if resp, _ := open(q, full); resp.StatusCode != want {
			t.Errorf("stream %q: %d, want %d", q, resp.StatusCode, want)
		}
	}
	if resp, _ := open("server/p", "pc-token"); resp.StatusCode != 403 {
		t.Errorf("agents may not read while the rules say so: %d", resp.StatusCode)
	}

	// Runs as: only what kid may do. Full access: anything. Both show in the audit log.
	if code, _ := g.call("POST", "/api/feeds/server/p/actions/show", limited, ""); code != 403 {
		t.Errorf("kid may not press show, so neither may a source running as kid: %d", code)
	}
	if code, _ := g.call("GET", "/api/users", limited, ""); code != 403 {
		t.Errorf("a source running as kid is not an admin: %d", code)
	}
	if code, body := g.call("POST", "/api/feeds/server/p/actions/show", full, ""); code != 200 || !strings.Contains(body, "show role=server") {
		t.Errorf("a full-access source may press any button: %d %s", code, body)
	}
	g.s.st.update(func(st *State) error {
		nu := *st.Users["kid"]
		nu.Actions = []string{"probe/show"}
		st.Users["kid"] = &nu
		return nil
	})
	if code, _ := g.call("POST", "/api/feeds/server/p/actions/show", limited, ""); code != 200 {
		t.Errorf("now kid may press show: %d", code)
	}
	entries := g.s.auditEntries(10, "1")
	var lines []string
	for _, e := range entries {
		lines = append(lines, e.User+"|"+e.Via+"|"+e.What)
	}
	got := strings.Join(lines, "\n")
	for _, want := range []string{"kid|source limited|Pressed Show on server/p", "|source p|Pressed Show on server/p"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit log lacks %q:\n%s", want, got)
		}
	}
	if code, _ := g.call("GET", "/api/me", g.s.internal, ""); code != 200 {
		t.Errorf("the internal token still works: %d", code)
	}
	g.s.dropKey("limited")
	if code, _ := g.call("GET", "/api/feeds/server/p", limited, ""); code != 403 {
		t.Errorf("a removed source's key stops working: %d", code)
	}
}

func TestWatchFollow(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(st *State) { st.Instances["p"] = &Instance{Module: "probe"} })
	ctx, cancel := context.WithTimeout(g.ctx, 2*time.Second)
	defer cancel()
	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- follow(ctx, g.url+"/api/stream?feeds=server/p", g.s.sourceKey("p"), func(b []byte) { buf.Write(b); buf.WriteByte('\n') })
	}()
	<-done
	if n := strings.Count(buf.String(), `"d":{"role":"server"`); n < 2 || strings.Contains(buf.String(), "\n\n") {
		t.Fatalf("watch should print one line per message, no heartbeats: %q", buf.String())
	}
}

// TestWatchTick: with a tick, watch prints {"tick":...} lines among the stream's, whole, also while it waits to
// reconnect.
func TestWatchTick(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "{\"f\":\"a/b\",\"d\":%d}\n\n", n.Add(1)) // one message and a heartbeat, then the connection drops
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond) // the first reconnect waits a second
	defer cancel()
	var buf bytes.Buffer
	watch(ctx, srv.URL+"/api/stream?feeds=a/b", "key", 100*time.Millisecond, &buf)
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	first, second, ticks := slices.Index(lines, `{"f":"a/b","d":1}`), slices.Index(lines, `{"f":"a/b","d":2}`), 0
	for i, l := range lines {
		var v struct{ Tick int64 }
		switch {
		case json.Unmarshal([]byte(l), &v) != nil:
			t.Fatalf("line %d isn't JSON: %q", i, l)
		case v.Tick != 0 && (v.Tick < time.Now().Unix()-5 || v.Tick > time.Now().Unix()):
			t.Errorf("a tick is the time in Unix seconds: %q", l)
		case v.Tick != 0 && i > first && i < second:
			ticks++
		}
	}
	if first < 0 || second < first || ticks < 5 {
		t.Fatalf("want the first message, ticks while reconnecting, then the second message:\n%s", buf.String())
	}
}
