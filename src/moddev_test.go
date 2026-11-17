package unidash

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuf is a bytes.Buffer the dev instance writes to while the test reads it.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// waitUntil fails the test unless ok holds within 10 seconds.
func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for start := time.Now(); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// A dev instance serves its module's dashboard after the one-time link logs in, reloads the module and the page
// when its files change, shows why they don't load, and removes everything when it stops.
func TestModuleDev(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "hello")
	if err := newModule(dir, "data"); err != nil {
		t.Fatal(err)
	}
	out := &lockedBuf{}
	d, err := startDev(dir, 0, map[string]string{"every": "1"}, "", out)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			d.stop()
		}
	}()
	if !strings.HasPrefix(d.URL, "http://127.0.0.1:") || !strings.Contains(out.String(), d.Link) {
		t.Fatalf("url %s, printed %q", d.URL, out.String())
	}

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := c.Get(d.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := get("/api/dashboards/hello"); code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("before logging in: %d", code)
	}
	resp, err := c.Get(d.Link)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Request.URL.Path != "/d/hello" {
		t.Fatalf("link: %d at %s", resp.StatusCode, resp.Request.URL)
	}
	if code, _ := (&http.Client{}).Get(d.Link); code == nil || code.StatusCode != http.StatusGone {
		t.Fatal("the link works twice")
	}

	code, body := get("/api/dashboards/hello")
	var dash struct {
		Widgets []Widget
		Modules map[string]*Manifest
	}
	json.Unmarshal([]byte(body), &dash)
	if code != 200 || len(dash.Widgets) != 1 || dash.Widgets[0].Feed != "server/hello" || dash.Modules["hello"] == nil {
		t.Fatalf("dashboard: %d %s", code, body)
	}
	waitUntil(t, "the module's data", func() bool {
		_, b := get("/api/feeds/server/hello")
		return strings.Contains(b, `"load"`)
	})

	// The page's event stream gets the dev frames.
	resp, err = c.Get(d.URL + "/api/dashboards/hello/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if strings.Contains(sc.Text(), `"dev"`) {
				frames <- sc.Text()
			}
		}
	}()
	next := func(want string) {
		t.Helper()
		select {
		case f := <-frames:
			if !strings.Contains(f, want) {
				t.Fatalf("frame %s, want %s", f, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no frame with %s; printed %s", want, out.String())
		}
	}

	mj := filepath.Join(dir, "module.json")
	good, _ := os.ReadFile(mj)
	os.WriteFile(mj, bytes.Replace(good, []byte(`"0.1.0"`), []byte(`"0.2.0"`), 1), 0o644)
	next(`"reload":true`)
	if v := d.s.mod("hello").Version; v != "0.2.0" {
		t.Fatalf("version %s after reload", v)
	}

	os.WriteFile(mj, []byte(`{"name": `), 0o644)
	next(`"error"`)
	if !strings.Contains(out.String(), "didn't load") || d.s.mod("hello").Version != "0.2.0" {
		t.Fatalf("broken module.json: printed %s", out.String())
	}

	// A second widget lays the dashboard out again.
	two := bytes.Replace(good, []byte(`"size": [4, 3],`), []byte(`"widgets": [{"name": "big", "size": [6, 4]}, {"name": "small", "size": [3, 2]}],`), 1)
	os.WriteFile(mj, two, 0o644)
	next(`"reload":true`)
	_, body = get("/api/dashboards/hello")
	json.Unmarshal([]byte(body), &dash)
	if len(dash.Widgets) != 2 || dash.Widgets[1].Kind != "small" {
		t.Fatalf("dashboard after adding a widget: %s", body)
	}

	// A crash shows in the terminal with what the script said.
	os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\necho 'it broke' >&2\nexit 3\n"), 0o755)
	next(`"reload":true`)
	waitUntil(t, "the crash printed", func() bool { return strings.Contains(out.String(), "it broke") })

	data := d.data
	d.stop()
	stopped = true
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatalf("%s still there: %v", data, err)
	}
	if _, err := http.Get(d.URL + "/"); err == nil {
		t.Fatal("still serving after stop")
	}
}

// For a module that runs on agents, the dev instance runs a local agent with it, and restarts it on change.
func TestModuleDevAgent(t *testing.T) {
	t.Setenv("STATE_DIRECTORY", "") // startDev points it at its own folder
	dir := filepath.Join(t.TempDir(), "hello")
	if err := newModule(dir, "data"); err != nil {
		t.Fatal(err)
	}
	mj := filepath.Join(dir, "module.json")
	b, _ := os.ReadFile(mj)
	os.WriteFile(mj, bytes.Replace(b, []byte(`"capabilities"`), []byte(`"runs": ["agent"], "capabilities"`), 1), 0o644)
	if _, err := startDev(dir, 0, nil, "server", io.Discard); err == nil || !strings.Contains(err.Error(), "-role agent") {
		t.Fatalf("-role server for an agent module: %v", err)
	}
	d, err := startDev(dir, 0, map[string]string{"every": "1"}, "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer d.stop()
	if d.feed != "dev/hello" {
		t.Fatalf("feed %s", d.feed)
	}
	latest := func() string {
		f := d.s.hub.lookup(d.feed)
		if f == nil {
			return ""
		}
		return string(f.latest())
	}
	waitUntil(t, "the agent's data", func() bool { return strings.Contains(latest(), `"load"`) })
	os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\nwhile :; do echo '{\"load\": 1, \"load5\": 2, \"changed\": true}'; sleep 1; done\n"), 0o755)
	waitUntil(t, "the restarted agent's data", func() bool { return strings.Contains(latest(), `"changed"`) })
}
