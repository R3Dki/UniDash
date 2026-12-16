package unidash

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestDrain: a draining instance answers 503 on /ready at once (also without the web role), leaves the cluster so
// the others stop sending it work, ends its agents' sessions after the wait for load balancers and turns new ones
// away, and an admin's drain reaches the instance named.
func TestDrain(t *testing.T) {
	fastGossip(t)
	a := newNode(t, "a", nodeOpts{roles: "ingest"})
	b := newNode(t, "b", nodeOpts{peers: []string{a.host()}})
	waitForT(t, "a and b to see each other", func() bool { return a.state("b") == "alive" && b.state("a") == "alive" })

	connect := func(n *node) *http.Response {
		req, _ := http.NewRequest("POST", n.url+"/api/agent/connect", strings.NewReader(`{"modules":{}}`))
		req.Header.Set("Authorization", "Bearer pc-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	agent := connect(a)
	if agent.StatusCode != http.StatusOK {
		t.Fatalf("agent connect: %s", agent.Status)
	}
	ended := make(chan time.Time, 1)
	go func() {
		io.Copy(io.Discard, bufio.NewReader(agent.Body))
		ended <- time.Now()
	}()

	// An admin asks b to drain a: b passes it on, and a's serveCmd would take it.
	req, _ := http.NewRequest("POST", b.url+"/api/cluster/drain?name=a", nil)
	req.Header.Set("Cookie", "session=sess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted || !strings.Contains(string(body), `"name":"a"`) || len(a.s.drain.ask) != 1 || len(b.s.drain.ask) != 0 {
		t.Fatalf("drain a through b: %s %s, asked a %d b %d", resp.Status, body, len(a.s.drain.ask), len(b.s.drain.ask))
	}

	const wait = 300 * time.Millisecond
	start := time.Now()
	go a.s.drainNow(wait)
	waitForT(t, "a's /ready to fail", func() bool { code, _ := a.get(t, "/ready", nil); return code == http.StatusServiceUnavailable })
	if code, _ := b.get(t, "/ready", nil); code != http.StatusOK {
		t.Errorf("b's /ready: %d", code)
	}
	waitForT(t, "b to see a leave", func() bool { return b.state("a") == "left" })
	select {
	case at := <-ended:
		if d := at.Sub(start); d < wait {
			t.Errorf("the agent's session ended %s into the drain, before load balancers had %s", d, wait)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the agent's session didn't end")
	}
	if resp := connect(a); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("an agent connecting to a draining instance: %s", resp.Status)
	} else {
		resp.Body.Close()
	}
	// b no longer passes a's work to it.
	if ms := b.s.cluster.alive("ingest"); len(ms) != 1 || ms[0].Name != "b" {
		t.Errorf("b's live ingesters: %v", ms)
	}
}
