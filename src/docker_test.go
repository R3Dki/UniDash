package unidash

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeEngine serves h on a unix socket, as the Docker Engine API does.
func fakeEngine(t *testing.T, h http.Handler) *dockerEngine {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	e, err := newDockerEngine("unix://" + sock)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// engineLog records the requests a fake engine got, "METHOD /path?query" and their bodies.
type engineLog struct {
	mu     sync.Mutex
	calls  []string
	bodies map[string]string
}

func (l *engineLog) add(r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	l.mu.Lock()
	defer l.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		call += "?" + r.URL.RawQuery
	}
	l.calls = append(l.calls, call)
	if l.bodies == nil {
		l.bodies = map[string]string{}
	}
	l.bodies[r.Method+" "+r.URL.Path] = string(b)
}

func (l *engineLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

func writeJSONTo(w http.ResponseWriter, v string) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, v)
}

const (
	fakeList = `[{"Id":"aaa111222333444","Names":["/web"],"Image":"nginx:latest","ImageID":"sha256:img1","Created":1700000000,"State":"running",
	  "Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"IP":"::","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":443,"Type":"tcp"}],
	  "Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"web","com.docker.compose.project.working_dir":"/srv/shop","com.docker.compose.project.config_files":"/srv/shop/compose.yaml"}},
	 {"Id":"bbb111222333444","Names":["/db"],"Image":"postgres:16","ImageID":"sha256:img2","Created":1700000001,"State":"exited","Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"db"}}]`
	fakeInspectWeb = `{"Id":"aaa111222333444","Name":"/web","Image":"sha256:img1","RestartCount":2,
	  "State":{"Running":true,"ExitCode":0,"StartedAt":"2026-12-01T10:00:00Z","FinishedAt":"0001-01-01T00:00:00Z","Health":{"Status":"healthy"}},
	  "HostConfig":{"RestartPolicy":{"Name":"unless-stopped"},"Binds":["/srv/www:/usr/share/nginx/html:ro"]},
	  "Mounts":[{"Type":"bind","Source":"/srv/www","Destination":"/usr/share/nginx/html","RW":false},{"Type":"volume","Name":"0123anon","Destination":"/cache","RW":true}],
	  "NetworkSettings":{"Networks":{"shop_default":{"IPAddress":"172.18.0.2","Aliases":["web","aaa111222333"]}}},
	  "Config":{"Image":"nginx:latest","Hostname":"aaa111222333","Cmd":["nginx","-g","daemon off;"],"Entrypoint":["/docker-entrypoint.sh"]}}`
	fakeInspectDB = `{"Id":"bbb111222333444","Name":"/db","State":{"Running":false,"ExitCode":137,"OOMKilled":true,"StartedAt":"2026-12-01T09:00:00Z","FinishedAt":"2026-12-01T11:00:00Z"},
	  "HostConfig":{"RestartPolicy":{"Name":"no"}},"Mounts":[{"Type":"volume","Name":"pgdata","Destination":"/var/lib/postgresql/data","RW":true}],
	  "NetworkSettings":{"Networks":{}},"Config":{"Image":"postgres:16","Cmd":"postgres"}}`
)

func fakeStats(cpu, sys, rx uint64) string {
	return fmt.Sprintf(`{"cpu_stats":{"cpu_usage":{"total_usage":%d},"system_cpu_usage":%d,"online_cpus":4},
	  "memory_stats":{"usage":110000000,"limit":1000000000,"stats":{"inactive_file":10000000}},
	  "networks":{"eth0":{"rx_bytes":%d,"tx_bytes":500}},"blkio_stats":{"io_service_bytes_recursive":[{"op":"read","value":4096},{"op":"write","value":0}]},
	  "pids_stats":{"current":5}}`, cpu, sys, rx)
}

func TestDockerWatch(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	statsN := 0
	eng := http.NewServeMux()
	for path, body := range map[string]string{
		"GET /info":                            `{"Name":"box","ServerVersion":"27.1","OperatingSystem":"Debian","NCPU":4,"MemTotal":8000000000,"ContainersRunning":1,"ContainersStopped":1,"Driver":"overlay2"}`,
		"GET /version":                         `{"Version":"27.1.0","ApiVersion":"1.46","Platform":{"Name":"Docker Engine - Community"}}`,
		"GET /containers/json":                 fakeList,
		"GET /containers/aaa111222333444/json": fakeInspectWeb,
		"GET /containers/bbb111222333444/json": fakeInspectDB,
		"GET /images/json":                     `[{"Id":"sha256:img1","RepoTags":["nginx:latest"],"Size":190000000,"Created":1690000000},{"Id":"sha256:img3","RepoTags":["<none>:<none>"],"Size":5}]`,
		"GET /volumes":                         `{"Volumes":[{"Name":"pgdata","Driver":"local","Mountpoint":"/var/lib/docker/volumes/pgdata/_data","Labels":{"com.docker.compose.project":"shop"}},{"Name":"old","Driver":"local"}]}`,
		"GET /networks":                        `[{"Id":"n1","Name":"shop_default","Driver":"bridge","Scope":"local","IPAM":{"Config":[{"Subnet":"172.18.0.0/16"}]}}]`,
	} {
		eng.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { writeJSONTo(w, body) })
	}
	eng.HandleFunc("GET /containers/aaa111222333444/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("stream") != "false" {
			t.Errorf("stats asked as a stream: %s", r.URL)
		}
		mu.Lock()
		statsN++
		n := uint64(statsN)
		mu.Unlock()
		writeJSONTo(w, fakeStats(n*1e9, n*8e9, n*1000)) // 1 of 8 s of all CPUs' time: 12.5% of each, 50% of one
	})
	e := fakeEngine(t, eng)

	var bmu sync.Mutex
	batches := map[string][]map[string]any{} // table → its last batch's upserts
	deleted := map[string][]string{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		table := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if r.Header.Get("Authorization") != "Bearer tok" || !strings.HasPrefix(r.URL.Path, "/api/feeds/self/docker/records/") {
			http.Error(w, "no", 403)
			return
		}
		if r.Method == "GET" {
			if table == "volumes" {
				writeJSONTo(w, `{"rows":[{"name":"gone-before"}],"next":null}`)
			} else {
				writeJSONTo(w, `{"rows":[],"next":null}`)
			}
			return
		}
		var b struct {
			Upsert []map[string]any
			Delete []string
		}
		json.NewDecoder(r.Body).Decode(&b)
		bmu.Lock()
		batches[table] = append(batches[table], b.Upsert...)
		deleted[table] = append(deleted[table], b.Delete...)
		bmu.Unlock()
		writeJSONTo(w, `{}`)
	}))
	defer api.Close()

	var out bytes.Buffer
	w := newDockerWatch(e, &out, "", time.Second)
	w.own = &ownAPI{base: api.URL, token: "tok", module: "docker"}
	ctx := context.Background()
	for i := range 2 {
		if err := w.read(ctx); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	row := func(table, key, val string) map[string]any {
		bmu.Lock()
		defer bmu.Unlock()
		for i := len(batches[table]) - 1; i >= 0; i-- {
			if r := batches[table][i]; r[key] == val {
				return r
			}
		}
		t.Fatalf("no %s row with %s=%s in %v", table, key, val, batches[table])
		return nil
	}
	web := row("containers", "name", "web")
	for k, want := range map[string]any{"state": "running", "health": "healthy", "ports": "443/tcp, 8080→80/tcp", "project": "shop", "service": "web",
		"restarts": 2.0, "restart_policy": "unless-stopped", "started": 1796119200.0, "cpu": 50.0, "mem": 100000000.0, "mem_pct": 10.0,
		"cmd": "/docker-entrypoint.sh nginx -g daemon off;", "networks": "shop_default 172.18.0.2", "pids": 5.0} {
		if fmt.Sprint(web[k]) != fmt.Sprint(want) {
			t.Errorf("web's %s: %v, want %v", k, web[k], want)
		}
	}
	db := row("containers", "name", "db")
	if db["oom"] != true || db["exit_code"] != 137.0 || db["cpu"] != nil || db["finished"] != 1796122800.0 || db["cmd"] != "postgres" {
		t.Errorf("db: %v", db)
	}
	if p := row("projects", "name", "shop"); p["state"] != "partly running" || p["services"] != "db, web" || p["working_dir"] != "/srv/shop" || p["running"] != 1.0 {
		t.Errorf("project: %v", p)
	}
	if im := row("images", "short", "img3"); im["dangling"] != true || im["in_use"] != false {
		t.Errorf("dangling image: %v", im)
	}
	if im := row("images", "short", "img1"); im["in_use"] != true || im["containers"] != 1.0 || im["tags"] != "nginx:latest" {
		t.Errorf("image in use: %v", im)
	}
	if v := row("volumes", "name", "pgdata"); v["in_use"] != true || v["project"] != "shop" {
		t.Errorf("volume: %v", v)
	}
	if n := row("networks", "name", "shop_default"); n["containers"] != 1.0 || n["subnet"] != "172.18.0.0/16" {
		t.Errorf("network: %v", n)
	}
	if en := row("engine", "id", "engine"); en["product"] != "Docker" || en["version"] != "27.1.0" || en["running"] != 1.0 || en["images"] != 2.0 {
		t.Errorf("engine: %v", en)
	}
	bmu.Lock()
	if !slices.Contains(deleted["volumes"], "gone-before") {
		t.Errorf("a row from before it started wasn't deleted: %v", deleted)
	}
	bmu.Unlock()

	// a message of stats for the history tables, each time
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var msg struct {
		Table  string
		Stats  []map[string]any
		Totals []map[string]any
	}
	json.Unmarshal([]byte(lines[len(lines)-1]), &msg)
	if len(lines) != 2 || msg.Table != "stats" || len(msg.Stats) != 1 || msg.Stats[0]["container"] != "web" || msg.Stats[0]["cpu"] != 50.0 || msg.Totals[0]["running"] != 1.0 {
		t.Errorf("stats messages: %s", out.String())
	}

	// only what changed is written again
	bmu.Lock()
	clear(batches)
	bmu.Unlock()
	w.read(ctx)
	bmu.Lock()
	if len(batches["images"]) != 0 || len(batches["engine"]) != 0 || len(batches["containers"]) != 1 { // web's rates changed
		t.Errorf("wrote unchanged rows again, or not the changed ones: %v", batches)
	}
	bmu.Unlock()
}

func TestDockerEvents(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		ev   string
		want string // the line, its level and labels; "" for none
	}{
		{`{"Type":"container","Action":"die","Actor":{"ID":"aaa","Attributes":{"name":"web","image":"nginx","exitCode":"137","com.docker.compose.project":"shop"}},"timeNano":1764583200000000001}`,
			`{"ts":"2025-12-01T10:00:00.000000001Z","line":"web: died (exit code 137)","labels":{"compose_project":"shop","container":"web","image":"nginx","stream":"events"},"level":"warn","fields":{"event":"container die","exit_code":"137"}}`},
		{`{"Type":"container","Action":"health_status: unhealthy","Actor":{"ID":"aaa","Attributes":{"name":"web"}},"time":1764583200}`,
			`{"ts":"2025-12-01T10:00:00Z","line":"web: unhealthy","labels":{"container":"web","stream":"events"},"level":"error","fields":{"event":"container health_status"}}`},
		{`{"Type":"container","Action":"health_status","Actor":{"ID":"aaa","Attributes":{"name":"web","health_status":"healthy"}},"time":1764583200}`, // Podman's
			`"line":"web: healthy"`},
		{`{"Type":"container","Action":"oom","Actor":{"ID":"aaa","Attributes":{"name":"db"}},"time":1764583200}`, `"line":"db: ran out of memory","labels":{"container":"db","stream":"events"},"level":"error"`},
		{`{"Type":"image","Action":"pull","Actor":{"ID":"nginx:latest","Attributes":{"name":"nginx"}},"time":1764583200}`, `"line":"image nginx: pulled","labels":{"stream":"events"},"level":"info"`},
		{`{"Type":"container","Action":"exec_start: sh -c true","Actor":{"ID":"aaa","Attributes":{"name":"web"}},"time":1764583200}`, ""},
		{`{"Type":"network","Action":"connect","Actor":{"ID":"n1","Attributes":{"name":"x"}},"time":1764583200}`, ""},
	} {
		var ev dkEvent
		json.Unmarshal([]byte(c.ev), &ev)
		line := dockerEventLine(&ev, max(ev.TimeNano, ev.Time*1e9))
		got := ""
		if line != nil {
			b, _ := json.Marshal(line)
			got = string(b)
		}
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s:\n got %s\nwant %s", c.ev, got, c.want)
		}
	}

	// It follows the stream from where it stopped, and says when there's something new to read.
	var since []string
	at := time.Now().UnixNano()
	eng := http.NewServeMux()
	eng.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		since = append(since, r.URL.Query().Get("since"))
		fmt.Fprintf(w, `{"Type":"container","Action":"start","Actor":{"ID":"aaa","Attributes":{"name":"web"}},"timeNano":%d}`+"\n", at)
	})
	state := t.TempDir()
	os.WriteFile(filepath.Join(state, "events.json"), []byte(fmt.Sprint(time.Now().Add(-time.Hour).UnixNano())), 0o600)
	var out bytes.Buffer
	w := newDockerWatch(fakeEngine(t, eng), &out, state, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-w.poke
		cancel()
	}()
	w.events(ctx)
	w.saveEvents()
	if len(since) == 0 || !strings.Contains(out.String(), `"line":"web: started"`) {
		t.Fatalf("events: %v %s", since, out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(state, "events.json")); string(b) != fmt.Sprint(at) {
		t.Errorf("kept %s as the last event", b)
	}
}

// actionEngine is a fake engine for the actions: a container "web" (aaa…) made from nginx:latest, whose newest image
// is img2, and anything else answered 204.
func actionEngine(t *testing.T, l *engineLog, fail string) *dockerEngine {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		l.add(r)
		p := r.Method + " " + r.URL.Path
		switch {
		case p == fail:
			w.WriteHeader(500)
			io.WriteString(w, `{"message":"it broke"}`)
		case p == "GET /containers/web/json" || p == "GET /containers/aaa111222333444/json":
			writeJSONTo(w, fakeInspectWeb)
		case p == "GET /containers/nope/json":
			w.WriteHeader(404)
			io.WriteString(w, `{"message":"No such container: nope"}`)
		case p == "POST /containers/aaa111222333444/start" && r.URL.Query().Get("again") == "":
			w.WriteHeader(304)
		case p == "POST /images/create":
			io.WriteString(w, `{"status":"Pulling from library/nginx"}`+"\n"+`{"status":"Downloaded newer image"}`+"\n")
		case p == "GET /images/nginx:latest/json":
			writeJSONTo(w, `{"Id":"sha256:img2new"}`)
		case p == "POST /containers/create":
			writeJSONTo(w, `{"Id":"ccc999"}`)
		case p == "POST /images/prune":
			writeJSONTo(w, `{"ImagesDeleted":[{"Untagged":"a"},{"Deleted":"b"}],"SpaceReclaimed":2500000}`)
		case p == "POST /containers/aaa111222333444/exec":
			writeJSONTo(w, `{"Id":"ex1"}`)
		case p == "POST /exec/ex1/start":
			w.Write([]byte{1, 0, 0, 0, 0, 0, 0, 6})
			io.WriteString(w, "hello\n")
			w.Write([]byte{2, 0, 0, 0, 0, 0, 0, 5})
			io.WriteString(w, "oops\n")
		case p == "GET /exec/ex1/json":
			writeJSONTo(w, `{"ExitCode":3}`)
		case p == "GET /containers/json" && strings.Contains(r.URL.RawQuery, "nope"):
			writeJSONTo(w, `[]`)
		case p == "GET /containers/json":
			writeJSONTo(w, fakeList)
		case p == "GET /version":
			writeJSONTo(w, `{"Platform":{"Name":"Docker Engine"}}`)
		default:
			w.WriteHeader(204)
		}
	})
	return fakeEngine(t, mux)
}

func argsOf(kv ...string) func(string) string {
	return func(k string) string {
		for i := 0; i+1 < len(kv); i += 2 {
			if "ARG_"+strings.ToUpper(kv[i]) == k {
				return kv[i+1]
			}
		}
		return ""
	}
}

func TestDockerActions(t *testing.T) {
	ctx := context.Background()
	run := func(name, fail string, args ...string) (string, error, []string, *engineLog) {
		l := &engineLog{}
		out, err := dockerActions[name](ctx, actionEngine(t, l, fail), argsOf(args...))
		return out, err, l.list(), l
	}
	for _, c := range []struct {
		action, fail string
		args         []string
		want, err    string
		calls        []string
	}{
		{"start", "", []string{"id", "web"}, "web was running already", "", []string{"POST /containers/aaa111222333444/start"}},
		{"stop", "", []string{"id", "web"}, "Stopped web", "", []string{"POST /containers/aaa111222333444/stop"}},
		{"kill", "", []string{"id", "nope"}, "", "No such container: nope", nil},
		{"restart", "", nil, "", "which container?", nil},
		{"remove", "", []string{"id", "web"}, "Removed web (its volumes are still there)", "", []string{"DELETE /containers/aaa111222333444?force=1"}},
		{"prune-images", "", nil, "Removed 2 unused images, 2.5 MB freed", "", []string{`POST /images/prune?filters=%7B%22dangling%22%3A%5B%22false%22%5D%7D`}},
		{"prune-volumes", "", nil, "Removed 0 unused volumes", "", []string{"POST /volumes/prune"}},
		{"exec", "", []string{"id", "web", "cmd", "echo hello"}, "", "hello\noops\n(exit code 3)", []string{"POST /containers/aaa111222333444/exec", "POST /exec/ex1/start"}},
		{"update", "", []string{"id", "web"}, "Updated web to the newest nginx:latest (img2new, was img1)", "", []string{
			"POST /images/create?fromImage=nginx&tag=latest", "POST /containers/aaa111222333444/stop",
			"POST /containers/aaa111222333444/rename?name=web-old-aaa11122", "POST /containers/create?name=web", "POST /containers/ccc999/start",
			"DELETE /containers/aaa111222333444"}},
		{"update", "POST /containers/create", []string{"id", "web"}, "", "it broke; it's back as it was", []string{
			"POST /containers/aaa111222333444/stop", "POST /containers/aaa111222333444/rename?name=web-old-aaa11122", "POST /containers/create?name=web",
			"POST /containers/aaa111222333444/rename?name=web", "POST /containers/aaa111222333444/start"}},
		{"compose-up", "", []string{"project", "nope"}, "", "no containers of compose project nope", nil},
	} {
		out, err, calls, l := run(c.action, c.fail, c.args...)
		if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) || c.err == "" && (err != nil || out != c.want) {
			t.Errorf("%s %v: %q, %v", c.action, c.args, out, err)
		}
		at := 0
		for _, want := range c.calls { // in this order, others between them
			i := slices.Index(calls[at:], want)
			if i < 0 {
				t.Errorf("%s %v: no %s after the %d first of %v", c.action, c.args, want, at, calls)
				break
			}
			at += i + 1
		}
		if c.action == "update" && c.fail == "" { // the same settings, the old one's anonymous volume, without its id
			var body map[string]any
			json.Unmarshal([]byte(l.bodies["POST /containers/create"]), &body)
			host, _ := body["HostConfig"].(map[string]any)
			eps := fmt.Sprint(body["NetworkingConfig"])
			if body["Image"] != "nginx:latest" || body["Hostname"] != nil || fmt.Sprint(host["Binds"]) != "[/srv/www:/usr/share/nginx/html:ro 0123anon:/cache]" ||
				!strings.Contains(eps, "shop_default:map[Aliases:[web]]") {
				t.Errorf("made again with %s", l.bodies["POST /containers/create"])
			}
		}
	}

	// Already the newest: nothing's made again.
	l := &engineLog{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		l.add(r)
		switch r.URL.Path {
		case "/containers/web/json", "/containers/aaa111222333444/json":
			writeJSONTo(w, fakeInspectWeb)
		case "/images/nginx:latest/json":
			writeJSONTo(w, `{"Id":"sha256:img1"}`)
		}
	})
	if out, err := dockerUpdate(ctx, fakeEngine(t, mux), argsOf("id", "web")); err != nil || out != "web is up to date (nginx:latest)" ||
		slices.ContainsFunc(l.list(), func(c string) bool { return strings.Contains(c, "stop") }) {
		t.Errorf("up to date: %q %v %v", out, err, l.list())
	}
}

func TestDockerCompose(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	t.Setenv("PATH", bin)
	l := &engineLog{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		l.add(r)
		switch r.URL.Path {
		case "/containers/json":
			writeJSONTo(w, strings.ReplaceAll(fakeList, "/srv/shop", dir))
		case "/version":
			writeJSONTo(w, `{"Platform":{"Name":"Docker Engine"}}`)
		}
	})
	e := fakeEngine(t, mux)
	if _, err := dockerActions["compose-pull"](ctx, e, argsOf("project", "shop")); err == nil || !strings.Contains(err.Error(), "no docker compose or podman compose on this machine") {
		t.Errorf("without compose: %v", err)
	}
	// A docker whose compose plugin writes down how it was run.
	os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho \"$PWD $DOCKER_HOST $*\" >> "+filepath.Join(dir, "ran")+"\necho Pulled\n"), 0o755)
	if _, err := dockerActions["compose-pull"](ctx, e, argsOf("project", "shop")); err == nil || !strings.Contains(err.Error(), "compose.yaml isn't there") {
		t.Errorf("without its file: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644)
	out, err := dockerActions["compose-up"](ctx, e, argsOf("project", "shop"))
	if err != nil || !strings.HasPrefix(out, "docker compose up on shop: done\nPulled") {
		t.Errorf("compose up: %q %v", out, err)
	}
	ran, _ := os.ReadFile(filepath.Join(dir, "ran"))
	if want := fmt.Sprintf("%s unix://%s compose -p shop -f %s/compose.yaml up -d", dir, e.sock, dir); !strings.Contains(string(ran), want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if !strings.Contains(l.list()[0], `filters=%7B%22label%22%3A%5B%22com.docker.compose.project%3Dshop%22%5D%7D`) {
		t.Errorf("found its containers with %v", l.list())
	}
}

func TestDockerShell(t *testing.T) {
	l := &engineLog{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		l.add(r)
		switch r.URL.Path {
		case "/containers/web/exec":
			writeJSONTo(w, `{"Id":"ex1"}`)
		case "/exec/ex1/json":
			writeJSONTo(w, `{"ExitCode":3}`)
		case "/exec/ex1/start":
			if r.Header.Get("Upgrade") != "tcp" {
				t.Errorf("not upgraded: %v", r.Header)
			}
			conn, brw, _ := http.NewResponseController(w).Hijack()
			defer conn.Close()
			io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n$ ")
			for { // a shell that shouts back each line, until exit
				line, err := brw.ReadString('\r')
				if err != nil || line == "exit\r" {
					return
				}
				io.WriteString(conn, strings.ToUpper(line)+"\n$ ")
			}
		}
	})
	e := fakeEngine(t, mux)
	master, slave, err := openPTY()
	if err != nil {
		t.Skip(err)
	}
	defer master.Close()
	setTermSize(master, 100, 30)
	type res struct {
		code int
		err  error
	}
	done := make(chan res, 1)
	go func() {
		code, err := dockerShell(context.Background(), e, "web", []string{"sh"}, slave, slave)
		done <- res{code, err}
	}()
	rd := bufio.NewReader(master)
	expect := func(want string) {
		t.Helper()
		got := ""
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(got, want) && time.Now().Before(deadline) {
			master.SetReadDeadline(deadline)
			b, err := rd.ReadByte()
			if err != nil {
				break
			}
			got += string(b)
		}
		if !strings.Contains(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	expect("$ ")
	io.WriteString(master, "hi there\r")
	expect("HI THERE\r\n$ ") // raw: no echo of its own, no \r → \n
	time.Sleep(100 * time.Millisecond)
	setTermSize(master, 120, 40) // SIGWINCH: the exec follows (the test's isn't the terminal's process, so it sends it)
	syscall.Kill(os.Getpid(), syscall.SIGWINCH)
	for start := time.Now(); !slices.Contains(l.list(), "POST /exec/ex1/resize?h=40&w=120"); time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatalf("no resize: %v", l.list())
		}
	}
	io.WriteString(master, "exit\r")
	r := <-done
	if r.err != nil || r.code != 3 {
		t.Errorf("ended with %d %v", r.code, r.err)
	}
	var body map[string]any
	json.Unmarshal([]byte(l.bodies["POST /containers/web/exec"]), &body)
	if fmt.Sprint(body["ConsoleSize"]) != "[30 100]" || body["Tty"] != true || !slices.Contains(l.list(), "POST /exec/ex1/resize?h=30&w=100") {
		t.Errorf("exec made with %v; calls %v", body, l.list())
	}
	// Without a terminal it says where to open it.
	f, _ := os.Open(os.DevNull)
	defer f.Close()
	if _, err := dockerShell(context.Background(), e, "web", nil, f, f); err == nil || !strings.Contains(err.Error(), "open it from a dashboard") {
		t.Errorf("without a terminal: %v", err)
	}
}

func TestDockerDemux(t *testing.T) {
	var out bytes.Buffer
	if err := dockerDemux(&out, strings.NewReader("raw output, no frames\n")); err != nil || out.String() != "raw output, no frames\n" {
		t.Errorf("raw: %q %v", out.String(), err)
	}
	out.Reset()
	if err := dockerDemux(&out, strings.NewReader("hi")); out.String() != "hi" || err != io.EOF {
		t.Errorf("short: %q %v", out.String(), err)
	}
}

func TestDockerDetach(t *testing.T) {
	if os.Getenv("UNIDASH_DOCKER_WORKER") != "" { // the worker dockerDetach starts: this test binary again
		fmt.Println("working")
		time.Sleep(300 * time.Millisecond)
		fmt.Println("done")
		os.Exit(0)
	}
	old := os.Args
	defer func() { os.Args = old }()
	os.Args = []string{old[0], "-test.run=^TestDockerDetach$"}
	stdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	code := dockerDetach(100 * time.Millisecond)
	w.Close()
	os.Stdout = stdout
	b, _ := io.ReadAll(r)
	if code != 0 || !strings.Contains(string(b), "working") || !strings.Contains(string(b), "Still going after") {
		t.Errorf("%d %q", code, b)
	}
}
