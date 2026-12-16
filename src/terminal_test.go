package unidash

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const termJSON = `{"api":1,"name":"Term","version":"1.0.0","capabilities":["shell"],
	"actions":[{"name":"sh","label":"Shell","terminal":true},{"name":"plain","label":"Plain"}]}`

// It says its size and argument, whether it has a terminal, then echoes what's typed.
const termRun = `#!/bin/sh
if [ "$1" = sh ]; then echo "size=$(stty size) arg=$ARG_X term=$TERM tty=$(tty >/dev/null && echo yes)"; exec cat; fi
if [ -n "$1" ]; then echo "$1 ran"; exit 0; fi
while :; do echo '{"a":1}'; sleep 1; done
`

// termClient is one terminal opened through the API, as the browser does.
type termClient struct {
	t      *testing.T
	g      *rig
	path   string
	id     string
	lines  *bufio.Scanner
	cancel context.CancelFunc
	got    strings.Builder
	exit   string
}

func openTerm(t *testing.T, g *rig, feed, auth, body string) (*termClient, int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", g.url+"/api/feeds/"+feed+"/terminal/sh", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: auth})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		var b strings.Builder
		bufio.NewReader(resp.Body).WriteTo(&b)
		resp.Body.Close()
		cancel()
		return nil, resp.StatusCode, b.String()
	}
	c := &termClient{t: t, g: g, path: "/api/feeds/" + feed + "/terminal/sh/", lines: bufio.NewScanner(resp.Body), cancel: func() { cancel(); resp.Body.Close() }}
	var first struct{ ID string }
	if !c.lines.Scan() || json.Unmarshal(c.lines.Bytes(), &first) != nil || first.ID == "" {
		t.Fatalf("no id first: %q", c.lines.Text())
	}
	c.id = first.ID
	return c, 200, ""
}

// until reads output until it holds want, or the terminal ends.
func (c *termClient) until(want string) bool {
	c.t.Helper()
	done := make(chan bool, 1)
	go func() {
		for !strings.Contains(c.got.String(), want) && c.lines.Scan() {
			var m termMsg
			json.Unmarshal(c.lines.Bytes(), &m)
			c.got.Write(m.O)
			if m.Exit != nil {
				c.exit = *m.Exit
				break
			}
		}
		done <- strings.Contains(c.got.String(), want)
	}()
	select {
	case ok := <-done:
		return ok
	case <-time.After(10 * time.Second):
		c.t.Fatalf("no %q in %q", want, c.got.String())
		return false
	}
}

func (c *termClient) send(body string) int {
	code, _ := c.g.call("POST", c.path+c.id, "sess", body)
	return code
}

func TestTerminals(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(s *State) {
		s.Instances["t"] = &Instance{Module: "term"}
		s.Users["viewer"] = &User{Modules: []string{"*"}, Actions: []string{"term/plain"}}
		s.Logins[hashToken("vsess")] = &Login{User: "viewer"}
	})
	dir := filepath.Join(g.mods, "term")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "module.json"), []byte(termJSON), 0o644)
	os.WriteFile(filepath.Join(dir, "run"), []byte(termRun), 0o755)
	g.s.modDir = g.mods
	if why := g.s.reloadModules("term"); why != "" {
		t.Fatal(why)
	}
	g.agent()
	g.wait("pc/term", "ran on the agent", func(f feedState) bool { return f.Connected && len(f.Data) > 0 })

	for _, feed := range []string{"server/t", "pc/term"} {
		c, code, msg := openTerm(t, g, feed, "sess", `{"args":{"x":"hi"},"cols":100,"rows":30}`)
		if c == nil {
			t.Fatalf("%s: %d %s", feed, code, msg)
		}
		if !c.until("size=30 100 arg=hi term=xterm-256color tty=yes") {
			t.Fatalf("%s: %q (%s)", feed, c.got.String(), c.exit)
		}
		if code := c.send(`{"in":"hello there\n","cols":120,"rows":40}`); code != 204 {
			t.Fatalf("%s: typing: %d", feed, code)
		}
		if !c.until("hello there\r\nhello there") { // the terminal's echo, then cat's
			t.Fatalf("%s: %q", feed, c.got.String())
		}
		if code := c.send(`{"in":"\u0004"}`); code != 204 { // ^D ends cat, and the terminal with it
			t.Fatalf("%s: ^D: %d", feed, code)
		}
		if c.until("never"); c.exit != "exited" {
			t.Errorf("%s: ended as %q", feed, c.exit)
		}
		c.cancel()
		if code := c.send(`{"in":"x"}`); code != 404 {
			t.Errorf("%s: typed into a closed terminal: %d", feed, code)
		}

		// Closing the request closes it, and the process.
		c, _, _ = openTerm(t, g, feed, "sess", `{}`)
		c.until("size=24 80")
		c.cancel()
		for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
			if _, ok := terminals.Load(c.id); !ok {
				break
			}
			if time.Since(start) > 5*time.Second {
				t.Fatalf("%s: still open after the browser left", feed)
			}
		}
	}

	// Who may: the action's permission, logged in; a terminal action never runs as a plain one, nor the other way.
	if _, code, _ := openTerm(t, g, "server/t", "vsess", `{}`); code != 403 {
		t.Errorf("a viewer without the action opened it: %d", code)
	}
	if code, _ := g.call("POST", "/api/feeds/server/t/terminal/sh", g.s.internal, `{}`); code != 403 {
		t.Errorf("a token without a user opened it: %d", code)
	}
	if code, body := g.call("POST", "/api/feeds/server/t/terminal/plain", "sess", `{}`); code != 404 {
		t.Errorf("a plain action as a terminal: %d %s", code, body)
	}
	if code, body := g.call("POST", "/api/feeds/server/t/actions/sh", "sess", `{}`); code == 200 || !strings.Contains(body, "opens a terminal") {
		t.Errorf("a terminal action pressed as a button: %d %s", code, body)
	}
	if code, body := g.call("POST", "/api/feeds/server/t/terminal/sh", "sess", `{"args":{"x":"a\rb"}}`); code != 400 {
		t.Errorf("a bad argument: %d %s", code, body)
	}
	if code, _ := g.call("POST", "/api/feeds/server/t/terminal/sh/nope", "sess", `{"in":"x"}`); code != 404 {
		t.Errorf("typed into no terminal: %d", code)
	}

	e := g.s.auditEntries(50, "1")
	for _, want := range []string{"Opened a terminal: Shell on server/t (x=hi)", "Closed a terminal after", "Opened a terminal: Shell on pc/term"} {
		if !slices.ContainsFunc(e, func(e auditEntry) bool { return strings.HasPrefix(e.What, want) }) {
			t.Errorf("no %q in the audit log", want)
		}
	}
	if slices.ContainsFunc(e, func(e auditEntry) bool {
		return strings.Contains(e.What, "hello") || strings.Contains(e.What, "/terminal/")
	}) {
		t.Errorf("what was typed is in the audit log: %+v", e)
	}
}

func TestTerminalManifest(t *testing.T) {
	for _, c := range []struct{ json, want string }{
		{`{"api":1,"name":"X","capabilities":["control"],"actions":[{"name":"sh","label":"Sh","terminal":true}]}`, "needs the shell capability"},
		{`{"api":1,"name":"X","capabilities":["shell"],"actions":[{"name":"sh","label":"Sh","terminal":true,"returns":"json"}]}`, "needs the shell capability, and no returns"},
	} {
		var m Manifest
		json.Unmarshal([]byte(c.json), &m)
		if err := m.check("x"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.json, err)
		}
	}
}
