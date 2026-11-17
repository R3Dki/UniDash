//go:build linux

package test

// The cluster as people run it: three `unidash serve` processes with built-in HTTPS on one PostgreSQL, two real
// `unidash agent` processes failing over between them, checked over the HTTPS API as a logged-in admin. It runs
// only with UNIDASH_TEST_E2E=1 and UNIDASH_TEST_PG, and needs UniDash-Modules (UNIDASH_TEST_MODULES, default the
// repository beside this one) and Linux (it looks in /proc for which instance runs a server source).

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// e2eProc is a unidash process with its output kept, shown when the test fails.
type e2eProc struct {
	name string
	bin  string
	args []string
	env  []string
	out  *e2eLog
	cmd  *exec.Cmd
	done chan struct{}
}

type e2eLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *e2eLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *e2eLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func startProc(t *testing.T, name, bin string, args, env []string) *e2eProc {
	t.Helper()
	p := &e2eProc{name: name, bin: bin, args: args, env: env, out: &e2eLog{}}
	p.start(t)
	t.Cleanup(func() {
		p.stop()
		if t.Failed() {
			t.Logf("---- output of %s:\n%s", name, p.out.String())
		}
	})
	return p
}

func (p *e2eProc) start(t *testing.T) {
	t.Helper()
	fmt.Fprintf(p.out, "---- start %s\n", time.Now().Format(time.TimeOnly))
	p.cmd = exec.Command(p.bin, p.args...)
	p.cmd.Env = append(os.Environ(), p.env...)
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // gone with the test, even when it times out
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	p.done = done
	go func() {
		p.cmd.Wait()
		close(done)
	}()
}

func (p *e2eProc) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// stop stops the process cleanly, or kills it if it takes over 15 seconds.
func (p *e2eProc) stop() {
	if !p.running() {
		return
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(15 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
	}
}

func (p *e2eProc) kill() {
	p.cmd.Process.Kill()
	<-p.done
}

type e2eServer struct {
	*e2eProc
	url, pin string
	data     string       // its data folder, if known
	c        *http.Client // logged in as admin
}

// do calls the API as admin, in organization org (0: the user's own), and decodes the answer into out.
func (s *e2eServer) do(method, path string, org int, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.url+path, body)
	if org > 0 {
		req.Header.Set("X-Unidash-Org", strconv.Itoa(org))
	}
	resp, err := s.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s on %s: %s %s", method, path, s.name, resp.Status, strings.TrimSpace(string(b)))
	}
	if out == nil {
		return nil
	}
	if s, ok := out.(*string); ok {
		*s = string(b)
		return nil
	}
	return json.Unmarshal(b, out)
}

type e2eStatus struct {
	Members []struct{ Name, Addr, State string } `json:"members"`
	Leases  []leaseRow                           `json:"leases"`
}

func (s *e2eServer) status() (e2eStatus, error) {
	var st e2eStatus
	return st, s.do("GET", "/api/cluster/status", 0, nil, &st)
}

// holder is who holds a lease now, by the database, or "".
func (st e2eStatus) holder(lease string) string {
	for _, l := range st.Leases {
		if l.Name == lease && l.Until > time.Now().Unix() {
			return l.Holder
		}
	}
	return ""
}

type e2eAgent struct {
	Name, Instance string
	Online         bool
}

func (s *e2eServer) agents() (map[string]e2eAgent, error) {
	var list []e2eAgent
	if err := s.do("GET", "/api/agents", 0, nil, &list); err != nil {
		return nil, err
	}
	out := map[string]e2eAgent{}
	for _, a := range list {
		out[a.Name] = a
	}
	return out, nil
}

// lines runs a log query over the last hour and returns its lines' text, oldest first.
func (s *e2eServer) lines(q string, org int) ([]string, error) {
	var res queryResult
	if err := s.do("GET", "/api/query?limit=5000&direction=forward&q="+url.QueryEscape(q), org, nil, &res); err != nil {
		return nil, err
	}
	var out []string
	for _, l := range res.Lines {
		out = append(out, l.Line)
	}
	return out, nil
}

// count runs a metric query and returns its newest value, at a minute from now.
func (s *e2eServer) count(q string) (float64, error) {
	now := time.Now()
	var res queryResult
	path := fmt.Sprintf("/api/query?q=%s&from=%d&to=%d", url.QueryEscape(q), now.Add(-10*time.Minute).Unix(), now.Add(time.Minute).Unix())
	if err := s.do("GET", path, 0, nil, &res); err != nil {
		return 0, err
	}
	if len(res.Series) != 1 || len(res.Series[0].Points) == 0 {
		return 0, fmt.Errorf("%s: %s gave %+v", s.name, q, res.Series)
	}
	p := res.Series[0].Points
	return p[len(p)-1].V, nil
}

// waitFor tries check every quarter second until it passes, and fails the test with its last error after limit.
func waitFor(t *testing.T, limit time.Duration, what string, check func() error) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		err := check()
		if err == nil {
			return time.Since(start)
		}
		if time.Since(start) > limit {
			t.Fatalf("%s: not within %s: %v", what, limit, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func freePorts(t *testing.T, n int) []int {
	t.Helper()
	var out []int
	var lns []net.Listener
	for range n {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, ln)
		out = append(out, ln.Addr().(*net.TCPAddr).Port)
	}
	for _, ln := range lns {
		ln.Close()
	}
	return out
}

// children lists the processes whose parent is pid, by their command lines.
func children(pid int) []string {
	var out []string
	dirs, _ := os.ReadDir("/proc")
	for _, d := range dirs {
		stat, err := os.ReadFile(filepath.Join("/proc", d.Name(), "stat"))
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold spaces, so start after its closing parenthesis.
		f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(f) > 1 && f[1] == strconv.Itoa(pid) {
			cmd, _ := os.ReadFile(filepath.Join("/proc", d.Name(), "cmdline"))
			out = append(out, string(bytes.ReplaceAll(cmd, []byte{0}, []byte{' '})))
		}
	}
	return out
}

// runningSource returns the servers whose process runs the system module's script.
func runningSource(servers []*e2eServer) []string {
	var out []string
	for _, s := range servers {
		if !s.running() {
			continue
		}
		if slices.ContainsFunc(children(s.cmd.Process.Pid), func(c string) bool { return strings.Contains(c, "/system/run") }) {
			out = append(out, s.name)
		}
	}
	return out
}

// streamCopies says which servers keep the stream of feed in their own log store.
func streamCopies(t *testing.T, servers []*e2eServer, dataDirs []string, feed string) []string {
	t.Helper()
	var out []string
	for i, s := range servers {
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDirs[i], "logs.sqlite")+"?mode=ro&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		var n int
		err = db.QueryRow(`SELECT count(*) FROM streams WHERE feed = ?`, feed).Scan(&n)
		db.Close()
		if err == nil && n > 0 {
			out = append(out, s.name)
		}
	}
	return out
}

// checkLines says what's missing from got or repeated in it, compared with want.
func checkLines(got, want []string) error {
	seen := map[string]int{}
	for _, l := range got {
		seen[l]++
	}
	var missing, repeated []string
	for _, l := range want {
		if seen[l] == 0 {
			missing = append(missing, l)
		}
	}
	for l, n := range seen {
		if n > 1 {
			repeated = append(repeated, fmt.Sprintf("%s ×%d", l, n))
		}
	}
	if len(missing)+len(repeated) > 0 || len(got) != len(want) {
		slices.Sort(repeated)
		return fmt.Errorf("%d lines for %d: missing %d %v, repeated %d %v", len(got), len(want),
			len(missing), missing[:min(5, len(missing))], len(repeated), repeated[:min(5, len(repeated))])
	}
	return nil
}

func TestClusterE2E(t *testing.T) {
	if os.Getenv("UNIDASH_TEST_E2E") != "1" || os.Getenv("UNIDASH_TEST_PG") == "" {
		t.Skip("set UNIDASH_TEST_E2E=1 and UNIDASH_TEST_PG to run the cluster end-to-end test")
	}
	modDir := modulesDir()
	if _, err := os.Stat(filepath.Join(modDir, "system", "module.json")); err != nil {
		t.Skipf("needs UniDash-Modules (UNIDASH_TEST_MODULES): %v", err)
	}
	began := time.Now()
	tmp := t.TempDir()
	db := pgURL(t) // dropped after the processes stop: cleanups run last first
	bin := unidashBin(t)
	noPolicy := filepath.Join(tmp, "no-policy.json")
	password := rand.Text() // never printed

	pw := exec.Command(bin, "passwd", "-db", db, "-data", filepath.Join(tmp, "passwd"), "-user", "admin")
	pw.Stdin = strings.NewReader(password + "\n")
	if out, err := pw.CombinedOutput(); err != nil {
		t.Fatalf("passwd: %v\n%s", err, out)
	}

	// 1. Three servers.
	ports := freePorts(t, 3)
	var peers []string
	for _, p := range ports {
		peers = append(peers, "127.0.0.1:"+strconv.Itoa(p))
	}
	servers := make([]*e2eServer, 3)
	dataDirs := make([]string, 3)
	for i, port := range ports {
		name := fmt.Sprintf("s%d", i+1)
		dataDirs[i] = filepath.Join(tmp, name)
		addr := "127.0.0.1:" + strconv.Itoa(port)
		p := startProc(t, name, bin, []string{"serve", "-addr", addr, "-data", dataDirs[i], "-modules", modDir, "-policy", noPolicy,
			"-db", db, "-peers", strings.Join(peers, ","), "-name", name, "-advertise", "https://" + addr}, nil)
		servers[i] = &e2eServer{e2eProc: p, url: "https://" + addr}
	}
	pinRe := regexp.MustCompile(`key pin for agents (sha256/\S+)`)
	for _, s := range servers {
		waitFor(t, 30*time.Second, s.name+" logs its pin", func() error {
			if !s.running() {
				t.Fatalf("%s stopped:\n%s", s.name, s.out.String())
			}
			m := pinRe.FindStringSubmatch(s.out.String())
			if m == nil {
				return fmt.Errorf("no pin yet")
			}
			s.pin = m[1]
			return nil
		})
	}
	login := func(s *e2eServer) {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		s.c = &http.Client{Jar: jar, Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: pinnedTLS(s.pin)}}
		if err := s.do("POST", "/api/login", 0, map[string]any{"user": "admin", "password": password}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range servers {
		login(s)
	}
	allAlive := func(want int) func() error {
		return func() error {
			for _, s := range servers {
				if !s.running() {
					continue
				}
				st, err := s.status()
				if err != nil {
					return err
				}
				alive := 0
				for _, m := range st.Members {
					if m.State == "alive" {
						alive++
					}
				}
				if alive != want {
					return fmt.Errorf("%s sees %+v", s.name, st.Members)
				}
			}
			return nil
		}
	}
	t.Logf("cluster formed in %s", waitFor(t, 30*time.Second, "every server sees three alive", allAlive(3)))
	if err := servers[0].do("PUT", "/api/cluster/settings", 0, ClusterSettings{Replicas: 2, Storage: "local"}, nil); err != nil {
		t.Fatal(err)
	}

	// 2. Two agents, each with every server and its pin. a1 follows a log file; both run a module with a live
	// counter and an action.
	agentMods := filepath.Join(tmp, "agent-modules")
	for _, f := range []string{"module.json", "run"} {
		b, err := os.ReadFile(filepath.Join(modDir, "files", f))
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(agentMods, "files"), 0o755)
		os.WriteFile(filepath.Join(agentMods, "files", f), b, 0o755)
	}
	os.MkdirAll(filepath.Join(agentMods, "e2e"), 0o755)
	os.WriteFile(filepath.Join(agentMods, "e2e", "module.json"), []byte(`{"name": "E2E", "version": "1.0.0", "keep": 5,
		"actions": [{"name": "echo", "label": "Echo"}]}`), 0o644)
	os.WriteFile(filepath.Join(agentMods, "e2e", "run"), []byte(`#!/bin/sh
if [ "$1" = echo ]; then echo "echo $ARG_MSG from the $UNIDASH_ROLE"; exit 0; fi
n=0
while :; do echo "{\"n\":$n}"; n=$((n + 1)); sleep 0.3; done
`), 0o755)
	logFile := filepath.Join(tmp, "app.log")
	var written []string
	var logMu sync.Mutex
	writeLine := func() {
		logMu.Lock()
		defer logMu.Unlock()
		l := fmt.Sprintf("e2e line %05d", len(written))
		f, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Error(err)
			return
		}
		fmt.Fprintln(f, l)
		f.Close()
		written = append(written, l)
	}
	wantLines := func() []string {
		logMu.Lock()
		defer logMu.Unlock()
		return slices.Clone(written)
	}
	writeLine() // the file is there when the module starts

	// The agents' first address is the holder of the rules and compact leases, so killing it moves both.
	var first *e2eServer
	waitFor(t, 15*time.Second, "the rules lease taken", func() error {
		st, err := servers[0].status()
		if err != nil {
			return err
		}
		i := slices.IndexFunc(servers, func(s *e2eServer) bool { return s.name == st.holder("rules") })
		if i < 0 {
			return fmt.Errorf("leases %+v", st.Leases)
		}
		first = servers[i]
		return nil
	})
	others := slices.DeleteFunc(slices.Clone(servers), func(s *e2eServer) bool { return s == first })
	far := others[1] // asks for what the agents on first have
	var urls, pins []string
	for _, s := range append([]*e2eServer{first}, others...) {
		urls, pins = append(urls, s.url), append(pins, s.pin)
	}
	agentNames := []string{"a1", "a2"}
	for _, name := range agentNames {
		var made struct{ Token string }
		if err := servers[0].do("POST", "/api/agents", 0, map[string]string{"name": name}, &made); err != nil {
			t.Fatal(err)
		}
		state := filepath.Join(tmp, name+"-state")
		os.MkdirAll(state, 0o700)
		startProc(t, name, bin, []string{"agent", "-modules", agentMods, "-policy", noPolicy},
			[]string{"UNIDASH_SERVER=" + strings.Join(urls, ","), "UNIDASH_TOKEN=" + made.Token, "UNIDASH_PIN=" + strings.Join(pins, ","),
				"STATE_DIRECTORY=" + state})
	}

	// 3. The agents show online from every server.
	waitFor(t, 30*time.Second, "the agents online on every server", func() error {
		for _, s := range servers {
			as, err := s.agents()
			if err != nil {
				return err
			}
			for _, n := range agentNames {
				if !as[n].Online || as[n].Instance != first.name {
					return fmt.Errorf("%s sees %s as %+v", s.name, n, as[n])
				}
			}
		}
		return nil
	})
	cfg := map[string]any{"modules": map[string]any{
		"files": map[string]any{"settings": map[string]string{"paths": logFile, "from": "start"}},
		"e2e":   map[string]any{},
	}}
	if err := far.do("PUT", "/api/agents/a1/config", 0, cfg, nil); err != nil { // passed on to where a1 is
		t.Fatal(err)
	}

	// A feed from an agent arrives live on another server, through a dashboard's event stream.
	var board Dashboard
	if err := servers[0].do("POST", "/api/dashboards", 0, map[string]string{"name": "Live"}, &board); err != nil {
		t.Fatal(err)
	}
	board.Widgets = []*Widget{{ID: "w1", Feed: "a1/e2e", W: 4, H: 2}}
	if err := servers[0].do("PUT", "/api/dashboards/"+board.Slug, 0, board, nil); err != nil {
		t.Fatal(err)
	}
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", far.url+"/api/dashboards/"+board.Slug+"/events", nil)
		sse := &http.Client{Jar: far.c.Jar, Transport: far.c.Transport}
		resp, err := sse.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); resp.StatusCode != 200 || ct != "text/event-stream" {
			t.Fatalf("events on %s: %s %s", far.name, resp.Status, ct)
		}
		seen := map[int]bool{}
		sc := bufio.NewScanner(resp.Body)
		for len(seen) < 3 && sc.Scan() {
			var fr struct {
				F string
				D *struct{ N *int }
			}
			if b, ok := strings.CutPrefix(sc.Text(), "data: "); ok && json.Unmarshal([]byte(b), &fr) == nil && fr.F == "a1/e2e" && fr.D != nil && fr.D.N != nil {
				seen[*fr.D.N] = true
			}
		}
		if len(seen) < 3 {
			t.Fatalf("a1/e2e on %s: only %v before %v", far.name, seen, cmp.Or(sc.Err(), ctx.Err()))
		}
	}()

	// Log lines written by a1 are found from every server, once each, kept by 2 of the 3.
	for range 49 {
		writeLine()
	}
	allLines := func(srv []*e2eServer) func() error {
		return func() error {
			want := wantLines()
			for _, s := range srv {
				got, err := s.lines(`{feed="a1/files"}`, 0)
				if err != nil {
					return err
				}
				if err := checkLines(got, want); err != nil {
					return fmt.Errorf("%s: %w", s.name, err)
				}
				n, err := s.count(`sum(count_over_time({feed="a1/files"}[1h]))`)
				if err != nil {
					return err
				}
				if int(n) != len(want) {
					return fmt.Errorf("%s counts %v lines for %d", s.name, n, len(want))
				}
			}
			return nil
		}
	}
	waitFor(t, 30*time.Second, "a1's lines on every server", allLines(servers))
	waitFor(t, 10*time.Second, "the stream on 2 of 3", func() error {
		if c := streamCopies(t, servers, dataDirs, "a1/files"); len(c) != 2 {
			return fmt.Errorf("kept by %v", c)
		}
		return nil
	})

	// A server source runs on exactly one server. The first start made one, system; it gives way to one that
	// first is the first choice for, so killing first moves it too. The first choice takes a new source's lease at
	// once, the others only once it has been free a while: of a few made at once, keep one whose lease first took.
	if err := servers[0].do("DELETE", "/api/instances/system", 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	src := ""
	for batch := 0; src == ""; batch++ {
		var made []string
		for i := range 4 {
			n := fmt.Sprintf("sys-%d", batch*4+i)
			if err := servers[1].do("PUT", "/api/instances/"+n, 0, Instance{Module: "system", Settings: map[string]string{"every": "1"}}, nil); err != nil {
				t.Fatal(err)
			}
			made = append(made, n)
		}
		waitFor(t, 30*time.Second, "the new sources' leases taken", func() error {
			st, err := servers[0].status()
			if err != nil {
				return err
			}
			for _, n := range made {
				if st.holder("module:"+n) == "" {
					return fmt.Errorf("leases %+v", st.Leases)
				}
			}
			for _, n := range made {
				if src == "" && st.holder("module:"+n) == first.name {
					src = n
				}
			}
			return nil
		})
		for _, n := range made {
			if n != src {
				if err := servers[1].do("DELETE", "/api/instances/"+n, 0, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var sysHolder string
	waitFor(t, 30*time.Second, "the server source running once", func() error {
		st, err := servers[0].status()
		if err != nil {
			return err
		}
		sysHolder = st.holder("module:" + src)
		if run := runningSource(servers); sysHolder == "" || !slices.Equal(run, []string{sysHolder}) {
			return fmt.Errorf("lease held by %q, running on %v", sysHolder, run)
		}
		return nil
	})
	time.Sleep(3 * time.Second) // a second instance starting it would show by now
	if run := runningSource(servers); !slices.Equal(run, []string{sysHolder}) {
		t.Fatalf("the server source runs on %v", run)
	}
	feedOn := func(s *e2eServer, id string) error {
		var f struct {
			Connected bool
			Data      []json.RawMessage
		}
		if err := s.do("GET", "/api/feeds/"+id, 0, nil, &f); err != nil {
			return err
		}
		if !f.Connected || len(f.Data) == 0 {
			return fmt.Errorf("%s: %s connected %v with %d messages", s.name, id, f.Connected, len(f.Data))
		}
		return nil
	}
	for _, s := range servers {
		waitFor(t, 10*time.Second, src+" from "+s.name, func() error { return feedOn(s, "server/"+src) })
	}

	// An action run on far reaches a1 on first.
	var echo string
	if err := far.do("POST", "/api/feeds/a1/e2e/actions/echo", 0, map[string]any{"args": map[string]string{"msg": "hello"}}, &echo); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(echo) != "echo hello from the agent" {
		t.Fatalf("the action on %s answered %q", far.name, echo)
	}

	// 4. Kill the server holding the most, with lines being written all along.
	st, err := servers[0].status()
	if err != nil {
		t.Fatal(err)
	}
	holds := map[string]int{}
	held := map[string]string{} // lease → holder before the kill
	as, _ := servers[0].agents()
	for _, a := range as {
		holds[a.Instance]++
	}
	for _, l := range []string{"rules", "compact", "module:" + src} {
		held[l] = st.holder(l)
		holds[held[l]]++
	}
	victim := servers[0]
	for _, s := range servers {
		if holds[s.name] > holds[victim.name] {
			victim = s
		}
	}
	var survivors []*e2eServer
	for _, s := range servers {
		if s != victim {
			survivors = append(survivors, s)
		}
	}
	t.Logf("before the kill: agents and leases per server %v, leases %v; killing %s", holds, held, victim.name)
	var writing atomic.Bool
	writing.Store(true)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for writing.Load() {
			writeLine()
			time.Sleep(20 * time.Millisecond)
		}
	}()
	time.Sleep(2 * time.Second)
	before := wantLines()[:50] // saved on two ingesters a while ago
	victim.kill()
	killed := time.Now()
	for _, s := range survivors { // queries answer in full while the victim is down and not yet dead
		got, err := s.lines(`{feed="a1/files"}`, 0)
		if err != nil {
			t.Fatalf("a query just after the kill: %v", err)
		}
		if err := checkLines(slices.DeleteFunc(got, func(l string) bool { return !slices.Contains(before, l) }), before); err != nil {
			t.Fatalf("%s just after the kill: %v", s.name, err)
		}
	}

	moved := map[string]time.Duration{}
	waitFor(t, 60*time.Second, "agents and leases away from "+victim.name, func() error {
		st, err := survivors[0].status()
		if err != nil {
			return err
		}
		for l, was := range held {
			if h := st.holder(l); was == victim.name && h != "" && h != victim.name && moved[l] == 0 {
				moved[l] = time.Since(killed)
			}
		}
		as, err := survivors[0].agents()
		if err != nil {
			return err
		}
		for _, n := range agentNames {
			if a := as[n]; a.Online && a.Instance != victim.name && moved[n] == 0 {
				moved[n] = time.Since(killed)
			}
		}
		var waiting []string
		for l, was := range held {
			if was == victim.name && moved[l] == 0 {
				waiting = append(waiting, l)
			}
		}
		for _, n := range agentNames {
			if moved[n] == 0 {
				waiting = append(waiting, n)
			}
		}
		if len(waiting) > 0 {
			return fmt.Errorf("still waiting for %v", waiting)
		}
		return nil
	})
	t.Logf("after the kill, moved in %v", moved)
	waitFor(t, 30*time.Second, "the survivors see "+victim.name+" dead", func() error {
		for _, s := range survivors {
			st, err := s.status()
			if err != nil {
				return err
			}
			if i := slices.IndexFunc(st.Members, func(m struct{ Name, Addr, State string }) bool { return m.Name == victim.name }); i < 0 || st.Members[i].State != "dead" {
				return fmt.Errorf("%s sees %+v", s.name, st.Members)
			}
		}
		return nil
	})
	time.Sleep(2 * time.Second)
	writing.Store(false)
	<-writerDone
	t.Logf("%d lines written", len(wantLines()))

	// The lines spooled meanwhile arrive, none lost, none twice, on both survivors.
	settled := func(srv []*e2eServer, what string) {
		t.Helper()
		waitFor(t, 60*time.Second, what, allLines(srv))
		time.Sleep(5 * time.Second) // lines sent again late would show by now
		if err := allLines(srv)(); err != nil {
			t.Fatalf("%s, 5 seconds later: %v", what, err)
		}
	}
	settled(survivors, "every line once on the survivors")
	// Leases within the advertised times: taken the moment they run out, within leaseFor of the holder's last
	// renewal before the kill, and a little for asking and for this test's polling.
	for l, was := range held {
		if limit := leaseFor + 2*time.Second; was == victim.name && moved[l] > limit {
			t.Errorf("the %s lease moved after %s, over %s", l, moved[l], limit)
		}
	}
	waitFor(t, 30*time.Second, "the server source running once on a survivor", func() error {
		st, err := survivors[0].status()
		if err != nil {
			return err
		}
		h := st.holder("module:" + src)
		if run := runningSource(servers); h == "" || h == victim.name || !slices.Equal(run, []string{h}) {
			return fmt.Errorf("lease held by %q, running on %v", h, run)
		}
		return feedOn(survivors[1], "server/"+src)
	})

	// The killed server comes back and rejoins.
	victim.start(t)
	restarted := time.Now()
	waitFor(t, 30*time.Second, victim.name+" back", func() error {
		if !victim.running() {
			t.Fatalf("%s stopped", victim.name)
		}
		return victim.do("GET", "/api/me", 0, nil, nil)
	})
	t.Logf("%s rejoined in %s", victim.name, waitFor(t, 30*time.Second, "every server sees three alive again", allAlive(3)))
	writeLine()
	settled(servers, "every line once on every server")
	waitFor(t, 10*time.Second, "after the rejoin, the agents online and the source running once", func() error {
		for _, s := range servers {
			as, err := s.agents()
			if err != nil {
				return err
			}
			for _, n := range agentNames {
				if !as[n].Online || as[n].Instance == victim.name {
					return fmt.Errorf("%s sees %s as %+v", s.name, n, as[n])
				}
			}
		}
		if run := runningSource(servers); len(run) != 1 {
			return fmt.Errorf("the source runs on %v", run)
		}
		return nil
	})
	// The source comes back to the restarted server, its first choice, once it has been up for settleFor, and runs
	// once all along.
	waitFor(t, settleFor+30*time.Second, src+" back on "+victim.name, func() error {
		run := runningSource(servers)
		if len(run) > 1 {
			t.Fatalf("the source runs on %v", run)
		}
		st, err := victim.status()
		if err != nil {
			return err
		}
		if h := st.holder("module:" + src); h != victim.name || !slices.Equal(run, []string{victim.name}) {
			return fmt.Errorf("lease held by %q, running on %v", h, run)
		}
		return feedOn(far, "server/"+src)
	})
	t.Logf("%s came back to %s %s after it restarted", src, victim.name, time.Since(restarted).Round(100*time.Millisecond))
	if d := time.Since(restarted); d < settleFor {
		t.Errorf("%s came back %s after %s restarted, before it settled", src, d, victim.name)
	}

	// 5. Organizations: a dashboard and log lines of a second organization, seen only in it, from every server.
	if err := servers[0].do("PUT", "/api/orgs/settings", 0, map[string]bool{"on": true}, nil); err != nil {
		t.Fatal(err)
	}
	var org struct{ ID int }
	if err := servers[1].do("POST", "/api/orgs", 0, map[string]string{"name": "Customers"}, &org); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the organization on every server", func() error { // a change reaches the others within a moment
		for _, s := range servers {
			if err := s.do("GET", "/api/org", org.ID, nil, nil); err != nil {
				return err
			}
		}
		return nil
	})
	var board2 Dashboard
	if err := servers[2].do("POST", "/api/dashboards", org.ID, map[string]string{"name": "Customer board"}, &board2); err != nil {
		t.Fatal(err)
	}
	push := map[string]any{"streams": []any{map[string]any{"stream": map[string]string{"job": "billing"},
		"values": [][]string{{strconv.FormatInt(time.Now().UnixNano(), 10), "customer secret line"}}}}}
	if err := servers[0].do("POST", "/loki/api/v1/push", org.ID, push, nil); err != nil {
		t.Fatal(err)
	}
	slugs := func(s *e2eServer, org int) ([]string, error) {
		var list []Dashboard
		if err := s.do("GET", "/api/dashboards", org, nil, &list); err != nil {
			return nil, err
		}
		var out []string
		for _, d := range list {
			out = append(out, d.Slug)
		}
		return out, nil
	}
	waitFor(t, 20*time.Second, "organizations isolated on every server", func() error {
		for _, s := range servers {
			in2, err := slugs(s, org.ID)
			if err != nil {
				return err
			}
			in1, err := slugs(s, 0)
			if err != nil {
				return err
			}
			if !slices.Equal(in2, []string{board2.Slug}) || slices.Contains(in1, board2.Slug) || !slices.Contains(in1, board.Slug) {
				return fmt.Errorf("%s lists %v in organization 1 and %v in %d", s.name, in1, in2, org.ID)
			}
			if err := s.do("GET", "/api/dashboards/"+board2.Slug, 0, nil, nil); err == nil || !strings.Contains(err.Error(), "404") {
				return fmt.Errorf("%s shows organization %d's dashboard in 1: %v", s.name, org.ID, err)
			}
			pushed2, err := s.lines(`{feed="server/push"}`, org.ID)
			if err != nil {
				return err
			}
			pushed1, err := s.lines(`{feed="server/push"}`, 0)
			if err != nil {
				return err
			}
			files2, err := s.lines(`{feed="a1/files"}`, org.ID)
			if err != nil {
				return err
			}
			if !slices.Equal(pushed2, []string{"customer secret line"}) || len(pushed1) > 0 || len(files2) > 0 {
				return fmt.Errorf("%s: organization %d's pushed lines %q, organization 1's %q, a1's lines in %d: %d",
					s.name, org.ID, pushed2, pushed1, org.ID, len(files2))
			}
		}
		return nil
	})
	t.Logf("took %s", time.Since(began).Round(time.Second))
}
