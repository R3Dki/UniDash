package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Real log shippers (Grafana Alloy, the OpenTelemetry Collector) sending to UniDash's own push endpoints and to
// the loki and otlp receiver modules, in containers named unidash-test-*. They need Docker, the images
// grafana/alloy:latest and otel/opentelemetry-collector-contrib:latest, and UniDash-Modules beside this repo
// (or UNIDASH_TEST_MODULES). Run: UNIDASH_TEST_SHIPPERS=1 go test -p 1 -run TestShippers .

// shipRig is a server with the loki and otlp modules, reachable from containers, plus both receivers running
// as their server sources would.
type shipRig struct {
	t         *testing.T
	s         *Server
	port      int    // UniDash's
	lokiPort  int    // the loki receiver's
	otlpPort  int    // the otlp receiver's
	token     string // admin, full access
	limited   string // a user held to 2 lines a second
	mu        sync.Mutex
	codes     map[string][]int // answers to pushes by their X-Test header
	failFirst map[string]bool  // see newShipRig
}

// shipLine is a line as /loki/api/v1/query_range gives it.
type shipLine struct {
	ts     int64
	line   string
	labels map[string]string
}

// render shows a line as "seconds after t0, the line, its labels but feed and module".
func (l shipLine) render(t0 time.Time) string {
	var ls []string
	for k, v := range l.labels {
		if k != "feed" && k != "module" {
			ls = append(ls, k+"="+v)
		}
	}
	slices.Sort(ls)
	return fmt.Sprintf("%s %q {%s}", time.Duration(l.ts-t0.UnixNano()), l.line, strings.Join(ls, " "))
}

// newShipRig starts the rig; the first push with each of failFirst as its X-Test header is taken in, but
// answered 500.
func newShipRig(t *testing.T, failFirst ...string) *shipRig {
	if os.Getenv("UNIDASH_TEST_SHIPPERS") != "1" {
		t.Skip("set UNIDASH_TEST_SHIPPERS=1 to test with Grafana Alloy and the OpenTelemetry Collector in Docker")
	}
	r := startShipRig(t, []string{"loki", "otlp"}, failFirst...)
	r.lokiPort = r.receiver("loki", "lokikey")
	r.otlpPort = r.receiver("otlp", "otlpkey")
	return r
}

// startShipRig is newShipRig's server with the modules ids from UniDash-Modules, without receivers.
func startShipRig(t *testing.T, ids []string, failFirst ...string) *shipRig {
	modDir, _ := filepath.Abs(cmp.Or(os.Getenv("UNIDASH_TEST_MODULES"), "../UniDash-Modules/modules"))
	st, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.lock.Close() })
	usePGForTest(t, st)
	mods := map[string]*Module{}
	for _, id := range ids {
		m, err := loadModule(filepath.Join(modDir, id))
		if err != nil {
			t.Skipf("needs UniDash-Modules (UNIDASH_TEST_MODULES): %v", err)
		}
		mods[id] = m
	}
	s := newServer(t.Context(), st, mods, "")
	s.openLogDB()
	s.openLogStore()
	t.Cleanup(func() { s.closeLogStore(); s.closeLogDB() })
	s.st.update(func(st *State) error {
		st.Users["admin"] = &User{Admin: true}
		st.Users["limited"] = &User{Modules: []string{"push"}, Limits: &Limits{LinesPerSec: 2}}
		st.Logins[hashToken("sess")] = &Login{User: "admin"}
		return nil
	})
	r := &shipRig{t: t, s: s, codes: map[string][]int{}, failFirst: map[string]bool{}}
	for _, f := range failFirst {
		r.failFirst[f] = true
	}
	h := s.handler()
	r.port = r.serve(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		test := req.Header.Get("X-Test")
		r.mu.Lock()
		fail := r.failFirst[test]
		delete(r.failFirst, test)
		r.mu.Unlock()
		if fail { // taken in, but the answer is lost: the shipper sends it again
			h.ServeHTTP(httptest.NewRecorder(), req)
			http.Error(w, "injected failure", http.StatusInternalServerError)
			r.note(test, http.StatusInternalServerError)
			return
		}
		cw := &codeWriter{ResponseWriter: w, code: http.StatusOK}
		h.ServeHTTP(cw, req)
		if test != "" {
			r.note(test, cw.code)
		}
	}))
	r.token, r.limited = r.makeToken("admin"), r.makeToken("limited")
	return r
}

type codeWriter struct {
	http.ResponseWriter
	code int
}

func (c *codeWriter) WriteHeader(code int) { c.code = code; c.ResponseWriter.WriteHeader(code) }

func (r *shipRig) note(test string, code int) {
	r.mu.Lock()
	r.codes[test] = append(r.codes[test], code)
	r.mu.Unlock()
}

func (r *shipRig) answers(test string) []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.codes[test])
}

// serve answers on a port containers reach as host.docker.internal: Docker Desktop passes that to the host's
// loopback, but Docker Engine on Linux to the bridge's address (host-gateway), so listen on all addresses.
func (r *shipRig) serve(h http.Handler) int {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		r.t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	srv.Protocols = new(http.Protocols) // as main.go has it: HTTP/2 without TLS too, for Tempo's streaming (gRPC)
	srv.Protocols.SetHTTP1(true)
	srv.Protocols.SetUnencryptedHTTP2(true)
	go srv.Serve(ln)
	r.t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

func (r *shipRig) makeToken(user string) string {
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/api/tokens", r.port),
		strings.NewReader(fmt.Sprintf(`{"name":"shipper","user":%q,"scope":"full"}`, user)))
	req.AddCookie(&http.Cookie{Name: "session", Value: "sess"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Token string }
	json.NewDecoder(resp.Body).Decode(&out)
	if !strings.HasPrefix(out.Token, "udt_") {
		r.t.Fatalf("no token for %s: %d", user, resp.StatusCode)
	}
	return out.Token
}

// receiver runs `unidash receive kind` with the module's default labels, publishing what it prints to the feed
// server/<kind>mod as a server source's runner does, and returns its port; more are its other ports (gRPC).
func (r *shipRig) receiver(kind, key string, more ...net.Listener) int {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		r.t.Fatal(err)
	}
	c := rcvConfig{kind: kind, key: key, labels: map[string]bool{}, more: more}
	for _, l := range strings.Split(rcvDefaults[kind][1], ",") {
		c.labels[l] = true
	}
	f := r.s.hub.ensure("server/"+kind+"mod", kind, false)
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { receiveServe(ctx, c, ln, nil, pw); pw.Close() }()
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(nil, 16<<20)
		for sc.Scan() {
			r.s.hub.publish(f, bytes.Clone(sc.Bytes()))
		}
	}()
	r.t.Cleanup(func() { cancel(); <-done })
	return ln.Addr().(*net.TCPAddr).Port
}

// query runs a LogQL query over the last hour through the Loki API, oldest line first.
func (r *shipRig) query(q string) []shipLine {
	r.t.Helper()
	r.s.hub.logs.Load().sync()
	now := time.Now()
	u := fmt.Sprintf("http://127.0.0.1:%d/loki/api/v1/query_range?query=%s&start=%d&end=%d&limit=1000&direction=forward",
		r.port, url.QueryEscape(q), now.Add(-time.Hour).UnixNano(), now.Add(time.Minute).UnixNano())
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("Authorization", "Bearer "+r.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			Result []struct {
				Stream map[string]string
				Values [][2]string
			}
		}
	}
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || json.Unmarshal(b, &out) != nil {
		r.t.Fatalf("%s: %d %s", q, resp.StatusCode, b)
	}
	var ls []shipLine
	for _, st := range out.Data.Result {
		for _, v := range st.Values {
			ts, _ := strconv.ParseInt(v[0], 10, 64)
			ls = append(ls, shipLine{ts, v[1], st.Stream})
		}
	}
	slices.SortStableFunc(ls, func(a, b shipLine) int { return cmp.Compare(a.ts, b.ts) })
	return ls
}

// expect waits until q gives as many lines as want, then compares them, shown as render does.
func (r *shipRig) expect(t0 time.Time, q string, want []string) {
	r.t.Helper()
	var got []string
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		got = got[:0]
		for _, l := range r.query(q) {
			got = append(got, l.render(t0))
		}
		if len(got) >= len(want) || time.Now().After(end) {
			break
		}
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("%s:\n got %s\nwant %s", q, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
}

// container starts image as unidash-test-<name> with files copied to /data (bind mounts from temporary
// folders fail on Docker Desktop, which shares only some paths), and removes it when the test ends.
func (r *shipRig) container(name, image string, files map[string]string, args ...string) {
	r.t.Helper()
	testContainer(r.t, name, image, files, nil, args...)
}

// testContainer is container for any test, with docker's own options (like -p) in opts.
func testContainer(t *testing.T, name, image string, files map[string]string, opts []string, args ...string) {
	t.Helper()
	if exec.Command("docker", "image", "inspect", image).Run() != nil {
		t.Skipf("no local image %s", image)
	}
	dir := filepath.Join(t.TempDir(), "data")
	os.Mkdir(dir, 0o755)
	for f, body := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name = "unidash-test-" + name
	exec.Command("docker", "rm", "-f", name).Run()
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "60", name).CombinedOutput()
			t.Logf("%s:\n%s", name, out)
		}
		exec.Command("docker", "rm", "-f", name).Run()
	})
	for _, c := range [][]string{
		slices.Concat([]string{"create", "--rm", "--name", name, "--add-host=host.docker.internal:host-gateway"}, opts, []string{image}, args),
		{"cp", dir + "/.", name + ":/data"}, // its contents, also where the image has a /data already
		{"start", name},
	} {
		if out, err := exec.Command("docker", c...).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v\n%s", c[0], err, out)
		}
	}
}

func TestShippersAlloy(t *testing.T) {
	r := newShipRig(t, "bearer")
	t0 := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	at := func(d time.Duration) string { return t0.Add(d).UTC().Format(time.RFC3339Nano) }
	app := strings.Join([]string{
		fmt.Sprintf(`{"ts":%q,"level":"info","msg":"one","trace_id":"t1","user":"ann"}`, at(time.Second+123456789)),
		fmt.Sprintf(`{"ts":%q,"level":"warn","msg":"three","trace_id":"t3"}`, at(3*time.Second)),
		fmt.Sprintf(`{"ts":%q,"level":"error","msg":"two, out of order","trace_id":"t2"}`, at(2*time.Second)),
		fmt.Sprintf(`{"ts":%q,"level":"warn","msg":"three","trace_id":"t3"}`, at(3*time.Second)), // the same again
		fmt.Sprintf(`{"ts":%q,"level":"warn","msg":"three","trace_id":"t3"}`, at(4*time.Second)), // and later
	}, "\n") + "\n"
	java := at(5*time.Second) + " ERROR boom\njava.lang.RuntimeException: boom\n\tat a.b.C.d(C.java:1)\n" +
		at(6*time.Second) + " INFO after\n"
	push := fmt.Sprintf("http://host.docker.internal:%d/loki/api/v1/push", r.port)
	config := fmt.Sprintf(`
loki.source.file "app" {
  targets    = [{__path__ = "/data/app.log", job = "app", host = "box1", env = "test"}]
  forward_to = [loki.process.app.receiver]
}
loki.process "app" {
  stage.json {
    expressions = {ts = "", level = "", msg = "", trace_id = "", user = ""}
  }
  stage.timestamp {
    source = "ts"
    format = "RFC3339Nano"
  }
  stage.labels {
    values = {level = ""}
  }
  stage.structured_metadata {
    values = {trace_id = "", user = ""}
  }
  stage.output {
    source = "msg"
  }
  forward_to = [loki.write.basic.receiver, loki.write.bearer.receiver, loki.write.limited.receiver, loki.write.module.receiver, otelcol.receiver.loki.otlp.receiver]
}
loki.source.file "java" {
  targets    = [{__path__ = "/data/java.log", job = "java", host = "box1"}]
  forward_to = [loki.process.java.receiver]
}
loki.process "java" {
  stage.multiline {
    firstline     = "^\\d{4}-\\d{2}-\\d{2}T"
    max_wait_time = "300ms"
  }
  stage.regex {
    expression = "^(?P<ts>\\S+) (?P<level>[A-Z]+) "
  }
  stage.timestamp {
    source = "ts"
    format = "RFC3339Nano"
  }
  stage.labels {
    values = {level = ""}
  }
  forward_to = [loki.write.basic.receiver, loki.write.bearer.receiver, loki.write.limited.receiver, loki.write.module.receiver, otelcol.receiver.loki.otlp.receiver]
}
loki.write "basic" {
  endpoint {
    url        = %[1]q
    headers    = {"X-Test" = "basic"}
    batch_wait = "100ms"
    basic_auth {
      username = "alloy"
      password = %[2]q
    }
  }
  external_labels = {dest = "basic"}
}
loki.write "bearer" {
  endpoint {
    url                = %[1]q
    headers            = {"X-Test" = "bearer"}
    bearer_token       = %[2]q
    batch_wait         = "100ms"
    min_backoff_period = "100ms"
    max_backoff_period = "500ms"
  }
  external_labels = {dest = "bearer"}
}
loki.write "limited" {
  endpoint {
    url                 = %[1]q
    headers             = {"X-Test" = "limited"}
    bearer_token        = %[3]q
    batch_wait          = "50ms"
    batch_size          = "300B"
    min_backoff_period  = "200ms"
    max_backoff_period  = "1s"
    max_backoff_retries = 30
  }
  external_labels = {dest = "limited"}
}
loki.write "module" {
  endpoint {
    url        = "http://host.docker.internal:%[4]d/loki/api/v1/push"
    batch_wait = "100ms"
    basic_auth {
      username = "alloy"
      password = "lokikey"
    }
  }
  external_labels = {dest = "module"}
}
otelcol.receiver.loki "otlp" {
  output {
    logs = [otelcol.processor.attributes.otlp.input]
  }
}
otelcol.processor.attributes "otlp" {
  action {
    key    = "dest"
    value  = "otlp"
    action = "insert"
  }
  output {
    logs = [otelcol.exporter.otlphttp.push.input]
  }
}
otelcol.exporter.otlphttp "push" {
  client {
    endpoint = "http://host.docker.internal:%[5]d"
    headers  = {"Authorization" = "Bearer %[2]s", "X-Test" = "otlp"}
  }
}
`, push, r.token, r.limited, r.lokiPort, r.port)
	r.container("alloy", "grafana/alloy:latest", map[string]string{"config.alloy": config, "app.log": app, "java.log": java},
		"run", "/data/config.alloy", "--storage.path=/tmp/alloy")

	appWant := func(extra string) []string {
		return []string{
			`1.123456789s "one" {dest=` + extra + ` env=test filename=/data/app.log host=box1 job=app level=info trace_id=t1 user=ann}`,
			`2s "two, out of order" {dest=` + extra + ` env=test filename=/data/app.log host=box1 job=app level=error trace_id=t2}`,
			`3s "three" {dest=` + extra + ` env=test filename=/data/app.log host=box1 job=app level=warn trace_id=t3}`,
			`4s "three" {dest=` + extra + ` env=test filename=/data/app.log host=box1 job=app level=warn trace_id=t3}`,
		}
	}
	javaWant := func(extra string) []string {
		return []string{
			`5s "` + at(5*time.Second) + ` ERROR boom\njava.lang.RuntimeException: boom\n\tat a.b.C.d(C.java:1)" {dest=` + extra + ` filename=/data/java.log host=box1 job=java level=error}`,
			`6s "` + at(6*time.Second) + ` INFO after" {dest=` + extra + ` filename=/data/java.log host=box1 job=java level=info}`,
		}
	}
	for _, dest := range []string{"basic", "bearer", "limited"} {
		r.expect(t0, `{feed="server/push", job="app"} | dest="`+dest+`"`, appWant(dest))
		r.expect(t0, `{feed="server/push", job="java"} | dest="`+dest+`"`, javaWant(dest))
	}
	r.expect(t0, `{feed="server/lokimod", job="app"}`, appWant("module"))
	r.expect(t0, `{feed="server/lokimod", job="java"}`, javaWant("module"))
	// otelcol.receiver.loki adds log.file.name and log.file.path for filename, and its loki.attribute.labels hint.
	otlpExtra := ` | log_file_path=~"/data/.*[.]log" | loki_attribute_labels=~".*filename,host,job,level" | drop log_file_name, log_file_path, loki_attribute_labels`
	r.expect(t0, `{feed="server/push", job="app"} | dest="otlp"`+otlpExtra, appWant("otlp"))
	r.expect(t0, `{feed="server/push", job="java"} | dest="otlp"`+otlpExtra, javaWant("otlp"))

	// Retries: the injected 500 and the 429s (over 2 lines a second) were sent again, and nothing doubled.
	if a := r.answers("bearer"); len(a) < 2 || a[0] != 500 || a[len(a)-1] != 204 {
		t.Errorf("bearer answers %v, want a 500 then 204s", a)
	}
	if a := r.answers("limited"); !slices.Contains(a, 429) || a[len(a)-1] != 204 {
		t.Errorf("limited answers %v, want 429s then 204s", a)
	}
	time.Sleep(time.Second) // anything sent again late would be in by now
	for _, dest := range []string{"bearer", "limited"} {
		if n := len(r.query(`{feed="server/push"} | dest="` + dest + `"`)); n != 6 {
			t.Errorf("%s: %d lines after retries, want 6", dest, n)
		}
	}
}

func TestShippersOtelCollector(t *testing.T) {
	r := newShipRig(t)
	t0 := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	at := func(d time.Duration) string { return t0.Add(d).UTC().Format(time.RFC3339Nano) }
	str := strings.Join([]string{
		fmt.Sprintf(`{"ts":%q,"sev":"info","msg":"otel one","trace_id":"5b8efff798038103d269b633813fc60c","span_id":"eee19b7ec3c1b174","user":"ann"}`, at(time.Second+1)),
		fmt.Sprintf(`{"ts":%q,"sev":"error","msg":"otel two"}`, at(2500*time.Millisecond)),
		fmt.Sprintf(`{"ts":%q,"sev":"fatal","msg":"otel three"}`, at(3*time.Second)),
	}, "\n") + "\n"
	body := fmt.Sprintf(`{"ts":%q,"sev":"warn","msg":"otel map","n":42,"nested":{"k":"v"}}`, at(4*time.Second)) + "\n"
	push := fmt.Sprintf("http://host.docker.internal:%d", r.port)
	mod := fmt.Sprintf("http://host.docker.internal:%d", r.otlpPort)
	config := fmt.Sprintf(`
receivers:
  filelog/str:
    include: [/data/str.log]
    start_at: beginning
    resource: {service.name: shop, host.name: box2, deployment.environment: test}
    operators:
      - type: json_parser
        timestamp: {parse_from: attributes.ts, layout_type: gotime, layout: "2006-01-02T15:04:05.999999999Z07:00"}
        severity: {parse_from: attributes.sev}
      - type: trace_parser
        if: 'attributes.trace_id != nil'
        trace_id: {parse_from: attributes.trace_id}
        span_id: {parse_from: attributes.span_id}
      - {type: move, from: attributes.msg, to: body}
      - {type: remove, field: attributes.ts}
      - {type: remove, field: attributes.sev}
  filelog/map:
    include: [/data/map.log]
    start_at: beginning
    resource: {service.name: shop, host.name: box2}
    operators:
      - type: json_parser
        parse_to: body
        timestamp: {parse_from: body.ts, layout_type: gotime, layout: "2006-01-02T15:04:05.999999999Z07:00"}
        severity: {parse_from: body.sev}
processors:
  transform:
    log_statements:
      - context: scope
        statements: ['set(name, "shipper.test")', 'set(version, "1.2.3")', 'set(attributes["lib"], "zap")']
  attributes/pp: {actions: [{key: dest, value: pp, action: insert}]}
  attributes/pj: {actions: [{key: dest, value: pj, action: insert}]}
  attributes/mp: {actions: [{key: dest, value: mp, action: insert}]}
  attributes/mj: {actions: [{key: dest, value: mj, action: insert}]}
  attributes/bad: {actions: [{key: dest, value: bad, action: insert}]}
extensions:
  basicauth/push: {client_auth: {username: otel, password: %[3]q}}
  basicauth/mod: {client_auth: {username: otel, password: otlpkey}}
exporters:
  otlphttp/pp:
    endpoint: %[1]s
    encoding: proto
    compression: gzip
    headers: {Authorization: "Bearer %[3]s", X-Test: pp}
  otlphttp/pj:
    endpoint: %[1]s
    encoding: json
    compression: none
    headers: {X-Test: pj}
    auth: {authenticator: basicauth/push}
  otlphttp/bad:
    endpoint: %[1]s
    headers: {Authorization: "Bearer udt_wrong", X-Test: bad}
    retry_on_failure: {enabled: false}
  otlphttp/mp:
    endpoint: %[2]s
    encoding: proto
    compression: snappy
    headers: {Authorization: "Bearer otlpkey"}
  otlphttp/mj:
    endpoint: %[2]s
    encoding: json
    compression: gzip
    auth: {authenticator: basicauth/mod}
service:
  extensions: [basicauth/push, basicauth/mod]
  pipelines:
    logs/pp: {receivers: [filelog/str, filelog/map], processors: [transform, attributes/pp], exporters: [otlphttp/pp]}
    logs/pj: {receivers: [filelog/str, filelog/map], processors: [transform, attributes/pj], exporters: [otlphttp/pj]}
    logs/bad: {receivers: [filelog/str, filelog/map], processors: [transform, attributes/bad], exporters: [otlphttp/bad]}
    logs/mp: {receivers: [filelog/str, filelog/map], processors: [transform, attributes/mp], exporters: [otlphttp/mp]}
    logs/mj: {receivers: [filelog/str, filelog/map], processors: [transform, attributes/mj], exporters: [otlphttp/mj]}
`, push, mod, r.token)
	r.container("otelcol", "otel/opentelemetry-collector-contrib:latest", map[string]string{"config.yaml": config, "str.log": str, "map.log": body},
		"--config=/data/config.yaml")

	want := func(dest string) []string {
		return []string{
			`1.000000001s "otel one" {deployment_environment=test dest=` + dest + ` host=box2 level=info lib=zap log_file_name=str.log scope_name=shipper.test scope_version=1.2.3 service_name=shop span_id=eee19b7ec3c1b174 trace_id=5b8efff798038103d269b633813fc60c user=ann}`,
			`2.5s "otel two" {deployment_environment=test dest=` + dest + ` host=box2 level=error lib=zap log_file_name=str.log scope_name=shipper.test scope_version=1.2.3 service_name=shop}`,
			`3s "otel three" {deployment_environment=test dest=` + dest + ` host=box2 level=critical lib=zap log_file_name=str.log scope_name=shipper.test scope_version=1.2.3 service_name=shop}`,
			fmt.Sprintf(`4s %q {dest=%s host=box2 level=warn lib=zap log_file_name=map.log scope_name=shipper.test scope_version=1.2.3 service_name=shop}`,
				`{"msg":"otel map","n":42,"nested":{"k":"v"},"sev":"warn","ts":"`+at(4*time.Second)+`"}`, dest),
		}
	}
	for _, q := range []string{`{feed="server/push"} | dest="pp"`, `{feed="server/push"} | dest="pj"`, `{feed="server/otlpmod"} | dest="mp"`, `{feed="server/otlpmod"} | dest="mj"`} {
		r.expect(t0, q, want(q[len(q)-3:len(q)-1]))
	}
	if a := r.answers("bad"); len(a) == 0 || slices.ContainsFunc(a, func(c int) bool { return c != 401 }) {
		t.Errorf("a wrong token got %v, want 401s", a)
	}
	if n := len(r.query(`{feed="server/push"} | dest="bad"`)); n != 0 {
		t.Errorf("a wrong token pushed %d lines", n)
	}
}
