package unidash

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDocker serves the parts of the Docker Engine API that docker-logs uses on a unix socket.
type fakeDocker struct {
	mu      sync.Mutex
	running map[string]bool
	since   map[string]string // container id → the since it asked for
	events  chan string
}

func dockerTS(sec int) string {
	return time.Unix(1_800_000_000+int64(sec), 1).UTC().Format(time.RFC3339Nano)
}

func podTS(sec int) string { return time.Unix(1_800_000_000+int64(sec), 0).UTC().Format(time.RFC3339) }

func dockerFrame(stream byte, s string) []byte {
	b := make([]byte, 8, 8+len(s))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(s)))
	return append(b, s...)
}

func (f *fakeDocker) handler() http.Handler {
	type config struct {
		Image  string
		Tty    bool
		Labels map[string]string
	}
	containers := map[string]struct {
		name string
		cfg  config
		logs []byte
	}{
		"aaa": {"/web", config{"nginx:1", false, map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "web"}},
			append(append(append(append(
				dockerFrame(1, dockerTS(1)+" first\n"),
				dockerFrame(2, dockerTS(2)+" oops\n")...),
				dockerFrame(1, dockerTS(3)+" long-")...), // a long line comes in pieces
				dockerFrame(1, dockerTS(4)+" line\n")...),
				dockerFrame(1, dockerTS(5)+" a\n"+dockerTS(6)+" b\n")...)},
		"bbb": {"/tty", config{"alpine", true, nil}, []byte(dockerTS(1) + " hello tty\r\n" + dockerTS(2) + " world\r\n")},
		"ccc": {"/later", config{"busybox", false, nil}, dockerFrame(1, dockerTS(7)+" started\n")},
		// Podman writes its times in whole seconds, and podman-compose labels of its own
		"ppp": {"/pod", config{"redis", false, map[string]string{"io.podman.compose.project": "cache", "io.podman.compose.service": "redis"}},
			dockerFrame(1, podTS(1)+" before\n"+podTS(2)+" same second, sent\n"+podTS(2)+" same second, new\n"+podTS(3)+" after\n")},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []map[string]string
		for id := range containers {
			state := "exited"
			if f.running[id] {
				state = "running"
			}
			list = append(list, map[string]string{"Id": id, "State": state})
		}
		json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("GET /containers/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		c, ok := containers[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		running := f.running[r.PathValue("id")]
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"Name": c.name, "Config": c.cfg, "State": map[string]bool{"Running": running}})
	})
	mux.HandleFunc("GET /containers/{id}/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("follow") != "1" || q.Get("stdout") != "1" || q.Get("stderr") != "1" || q.Get("timestamps") != "1" {
			http.Error(w, "bad query "+r.URL.RawQuery, 400)
			return
		}
		f.mu.Lock()
		f.since[r.PathValue("id")] = q.Get("since")
		f.mu.Unlock()
		w.Write(containers[r.PathValue("id")].logs) // all of it: since includes lines at that time anyway
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filters") != `{"type":["container"],"event":["start","destroy","remove"]}` {
			http.Error(w, "bad filters", 400)
			return
		}
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case id := <-f.events:
				f.mu.Lock()
				f.running[id] = true
				f.mu.Unlock()
				fmt.Fprintf(w, `{"Type":"container","Action":"start","Actor":{"ID":%q}}`+"\n", id)
				w.(http.Flusher).Flush()
			}
		}
	})
	return mux
}

func TestDockerLogs(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeDocker{running: map[string]bool{"aaa": true, "bbb": true, "ppp": true}, since: map[string]string{}, events: make(chan string)}
	srv := httptest.NewUnstartedServer(fake.handler())
	srv.Listener = l
	srv.Start()
	defer srv.Close()

	// aaa's first line was sent before a restart; ddd is gone and forgotten.
	os.WriteFile(filepath.Join(dir, "containers.json"), []byte(`{"aaa":"`+dockerTS(1)+`","ddd":"`+dockerTS(1)+`","ppp":"`+podTS(2)+`"}`), 0o600)
	d := newDockerTail(sock, dir, time.Unix(1_700_000_000, 5))
	d.retry = 50 * time.Millisecond
	out := &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.run(ctx, out); close(done) }()
	defer func() { cancel(); <-done }()

	waitEntries(t, out, 9)
	fake.events <- "ccc"
	waitEntries(t, out, 10)
	got := map[string]sourceEntry{}
	for _, e := range tailEntries(t, out) {
		got[e.Line] = e
	}
	want := map[string]struct {
		ts     string
		labels string
	}{
		"oops":      {dockerTS(2), `{"compose_project":"shop","compose_service":"web","container":"web","image":"nginx:1","stream":"stderr"}`},
		"long-line": {dockerTS(3), `{"compose_project":"shop","compose_service":"web","container":"web","image":"nginx:1","stream":"stdout"}`},
		"a":         {dockerTS(5), ""},
		"b":         {dockerTS(6), ""},
		"hello tty": {dockerTS(1), `{"container":"tty","image":"alpine","stream":"stdout"}`},
		"world":     {dockerTS(2), ""},
		"started":   {dockerTS(7), `{"container":"later","image":"busybox","stream":"stdout"}`},
		// the second it stopped in is sent again, for the log store to keep once: a line of it may not have been sent
		"same second, sent": {podTS(2), `{"compose_project":"cache","compose_service":"redis","container":"pod","image":"redis","stream":"stdout"}`},
		"same second, new":  {podTS(2), ""},
		"after":             {podTS(3), ""},
	}
	if _, ok := got["before"]; ok {
		t.Error("a line from before the second it stopped in was sent again")
	}
	for line, w := range want {
		e, ok := got[line]
		labels, _ := json.Marshal(e.Labels)
		if !ok || e.TS != w.ts || w.labels != "" && string(labels) != w.labels {
			t.Errorf("%q: got %+v (labels %s), want %+v", line, e, labels, w)
		}
	}
	fake.mu.Lock()
	if fake.since["aaa"] != "1800000001.000000001" || fake.since["bbb"] != "1700000000.000000005" {
		t.Errorf("asked for logs since %v", fake.since)
	}
	fake.mu.Unlock()

	cancel()
	<-done
	b, _ := os.ReadFile(filepath.Join(dir, "containers.json"))
	var last map[string]string
	json.Unmarshal(b, &last)
	if len(last) != 4 || last["aaa"] != dockerTS(6) || last["bbb"] != dockerTS(2) || last["ccc"] != dockerTS(7) || last["ppp"] != podTS(3) {
		t.Errorf("containers.json is %s", b)
	}
}

func TestDockerSocket(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///x/docker.sock")
	if p, err := dockerSocket(); p != "/x/docker.sock" || err != nil {
		t.Errorf("DOCKER_HOST gave %q, %v", p, err)
	}
	t.Setenv("DOCKER_HOST", "tcp://h:2375")
	if _, err := dockerSocket(); err == nil {
		t.Error("a tcp:// DOCKER_HOST should fail")
	}
	t.Setenv("DOCKER_HOST", "")
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		t.Skip("the system socket comes first here")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))
	// Each one comes before the ones made before it.
	for _, p := range []string{"run/podman/podman.sock", ".docker/desktop/docker.sock", ".docker/run/docker.sock", "run/docker.sock"} {
		p = filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, nil, 0o600)
		if got, err := dockerSocket(); got != p {
			t.Errorf("found %q (%v), want %s", got, err, p)
		}
	}
}

func TestJoinTTYPieces(t *testing.T) {
	long := strings.Repeat("y", 2*dockerPiece+5)
	in := dockerTS(1) + " " + long[:dockerPiece] + dockerTS(2) + " " + long[dockerPiece:2*dockerPiece] + dockerTS(3) + " " + long[2*dockerPiece:] + "\r\n"
	if got, want := string(joinTTYPieces([]byte(in))), dockerTS(1)+" "+long+"\r\n"; got != want {
		t.Errorf("pieces: got %d bytes, want %d", len(got), len(want))
	}
	for _, same := range []string{
		dockerTS(1) + " " + strings.Repeat("z", dockerPiece) + "\r\n",                  // exactly one piece
		dockerTS(1) + " " + strings.Repeat("z", dockerPiece) + "not a time at all\r\n", // longer, but no time where a piece ends
		"no time\r\n",
	} {
		if got := string(joinTTYPieces([]byte(same))); got != same {
			t.Errorf("changed %.60q", same)
		}
	}
}
