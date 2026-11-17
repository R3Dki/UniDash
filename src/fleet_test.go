package unidash

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRolloutStages: the rest go once the first stage is through; an agent refusing or failing in any stage pauses
// the roll-out, and resuming goes on.
func TestRolloutStages(t *testing.T) {
	s := testServer(t, func(st *State) {
		st.Rollouts = map[string]*Rollout{
			"one": {ID: "one", Agents: []string{"a", "b", "c"}, First: 1, Stage: 1, State: "running", Status: map[string]*RolloutAgent{}},
			"two": {ID: "two", Agents: []string{"a", "b"}, First: 1, Stage: 1, State: "running", Status: map[string]*RolloutAgent{}},
		}
	})
	set := func(id, agent, state string) *Rollout {
		t.Helper()
		if err := s.editRollout(id, func(r *Rollout) error { r.Status[agent] = &RolloutAgent{State: state, Error: "why"}; return nil }); err != nil {
			t.Fatal(err)
		}
		var r *Rollout
		s.st.view(func(st *State) { r = st.Rollouts[id] })
		return r
	}
	op := func(id, what string) *Rollout {
		t.Helper()
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("id", id)
		r.SetPathValue("op", what)
		w := httptest.NewRecorder()
		if s.rolloutOp(w, r); w.Code != 204 {
			t.Fatalf("%s: %d %s", what, w.Code, w.Body)
		}
		var ro *Rollout
		s.st.view(func(st *State) { ro = st.Rollouts[id] })
		return ro
	}
	if r := set("one", "a", "installed"); r.Stage != 2 || len(r.inStage()) != 3 || r.State != "running" {
		t.Fatalf("first stage healthy: %+v", r)
	}
	if r := set("one", "b", "failed"); r.State != "paused" || !strings.Contains(r.Note, "b failed (why)") {
		t.Fatalf("a failure in the second stage pauses too: %+v", r)
	}
	if r := op("one", "resume"); r.State != "running" {
		t.Fatalf("resumed: %+v", r)
	}
	if r := set("one", "c", "installed"); r.State != "done" {
		t.Fatalf("all done: %+v", r)
	}
	if r := set("two", "a", "refused"); r.State != "paused" || r.Stage != 1 {
		t.Fatalf("a refusal in the first stage pauses: %+v", r)
	}
	if r := op("two", "resume"); r.State != "running" || r.Stage != 2 {
		t.Fatalf("resuming past it goes on with the rest: %+v", r)
	}
	if r := set("two", "b", "refused"); r.State != "paused" {
		t.Fatalf("second refusal pauses: %+v", r)
	}
	if r := op("two", "resume"); r.State != "failed" {
		t.Fatalf("over with no agent installing it is failed, not done: %+v", r)
	}
}

// fakeAgent connects an agent to s that answers every command with ok, at version ver, with its binary's sum.
func fakeAgent(s *Server, name, ver, sum string) {
	c := &agentConn{name: name, mods: map[string]*Manifest{"agent": {Version: ver}}, cmds: make(chan []byte, 64), kicked: make(chan struct{}), binSum: sum}
	go func() {
		for {
			select {
			case b := <-c.cmds:
				var cmd agentCommand
				if json.Unmarshal(b, &cmd) == nil && cmd.ID != "" {
					s.ingest(c, []byte("#"+cmd.ID+"\t"+`{"ok":true,"output":"on it"}`))
				}
			case <-c.kicked:
				return
			}
		}
	}()
	s.mu.Lock()
	old := s.agents[name]
	s.agents[name] = c
	if ver == "" {
		delete(s.agents, name)
	}
	s.mu.Unlock()
	if old != nil {
		old.kick()
	}
}

// TestFleetModuleRollout rolls a signed module out to a real agent in two stages: the agent fetches it over its
// connection, checks it against its own policy, installs it and, restarted, comes back with it; a module by a
// publisher its policy doesn't trust is refused; a roll-back takes it away again.
func TestFleetModuleRollout(t *testing.T) {
	dir := t.TempDir()
	pub, priv := publisherKey(t)
	_, otherPriv := publisherKey(t)
	st, err := openStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	st.update(func(s *State) error {
		s.Agents["pc1"] = &AgentInfo{Token: hashToken("token-one"), Tags: []string{"lab"}}
		s.Agents["pc2"] = &AgentInfo{Token: hashToken("token-two"), Tags: []string{"lab"}}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newServer(ctx, st, map[string]*Module{}, "")
	s.modDir = filepath.Join(dir, "server-modules")
	for _, x := range []struct {
		id, who string
		key     ed25519.PrivateKey
	}{{"hello", "Tony", priv}, {"rogue", "Mallory", otherPriv}} {
		m, err := loadModule(writeTestModule(t, s.installedDir(), x.id, "1.0"))
		if err != nil {
			t.Fatal(err)
		}
		signModule(m, x.who, x.key)
	}
	ts := httptest.NewTLSServer(s.handler()) // modules come only over HTTPS
	defer ts.Close()
	defer s.wg.Wait()
	defer cancel()

	t.Setenv("STATE_DIRECTORY", filepath.Join(dir, "agent-state"))
	pol := filepath.Join(dir, "policy.json")
	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{},"trust":[{"publisher":"Tony","key":"`+pub+`"}]}`), 0o644)
	agentMods := filepath.Join(dir, "agent-modules")
	os.MkdirAll(agentMods, 0o755)
	startAgent := func() context.CancelFunc {
		actx, stop := context.WithCancel(ctx)
		mods, _ := loadAll(agentMods, agentInstalledDir(), "agent", pol)
		a := newAgent(actx, ts.URL, "token-one", mods)
		a.targets[0].client = ts.Client()
		a.policy = pol
		go a.run()
		return stop
	}
	stop := startAgent()
	defer func() { stop() }()

	call := func(method, path, body string, out any) int {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		switch {
		case path == "/api/fleet/rollouts":
			s.createRollout(w, r)
		case strings.HasPrefix(path, "/api/fleet/rollouts/"):
			p := strings.Split(path, "/")
			r.SetPathValue("id", p[4])
			r.SetPathValue("op", p[5])
			s.rolloutOp(w, r)
		case path == "/api/fleet":
			s.getFleet(w, r)
		}
		if out != nil {
			json.Unmarshal(w.Body.Bytes(), out)
		}
		if w.Code >= 400 {
			t.Logf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Code
	}
	rollout := func(id string) (r *Rollout) {
		s.st.view(func(st *State) { r = st.Rollouts[id] })
		return r
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			s.fleetStep()
			if ok() {
				return
			}
		}
		t.Fatalf("waited in vain for %s", what)
	}
	online := func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.agents["pc1"] != nil }
	waitFor("the agent to connect", online)

	var ro Rollout
	if code := call("POST", "/api/fleet/rollouts", `{"kind":"module","module":"hello","tag":"lab","first":1}`, &ro); code != 200 || ro.Version != "1.0" || len(ro.Agents) != 2 || ro.First != 1 {
		t.Fatalf("roll-out: %d %+v", code, ro)
	}
	if code := call("POST", "/api/fleet/rollouts", `{"kind":"module","module":"hello","all":true}`, nil); code != 400 {
		t.Fatalf("a second roll-out of the same module: %d", code)
	}
	waitFor("the install", func() bool { return rollout(ro.ID).status("pc1").State == "sent" })
	if _, err := os.Stat(filepath.Join(agentInstalledDir(), "hello", "run")); err != nil {
		t.Fatal("not on the agent:", err)
	}
	if _, err := os.Stat(filepath.Join(agentInstalledDir(), ".prev", "hello")); err == nil {
		t.Fatal("installed twice: steps running at once both asked")
	}
	stop() // the agent restarts to load it
	waitFor("the agent to go", func() bool { return !online() })
	stop = startAgent()
	waitFor("the agent to come back with it", func() bool { return rollout(ro.ID).status("pc1").State == "installed" })
	if r := rollout(ro.ID); r.Stage != 2 || r.State != "running" {
		t.Fatalf("after the first stage: %+v", r)
	}
	var fleet struct {
		Agents []struct {
			Name string
			Tags []string
		}
		Modules []struct{ ID, Signature, Signer string }
	}
	call("GET", "/api/fleet", "", &fleet)
	if len(fleet.Agents) != 2 || len(fleet.Modules) != 2 || fleet.Modules[0].Signer != "Tony" {
		t.Fatalf("fleet: %+v", fleet)
	}

	// another publisher's module: refused by the agent's own policy, and nothing installed
	var ro2 Rollout
	call("POST", "/api/fleet/rollouts", `{"kind":"module","module":"rogue","agents":["pc1"]}`, &ro2)
	waitFor("the refusal", func() bool { return rollout(ro2.ID).status("pc1").State == "refused" })
	if st := rollout(ro2.ID).status("pc1"); !strings.Contains(st.Error, `signed by "Mallory"`) || rollout(ro2.ID).State != "paused" {
		t.Fatalf("refused: %+v %s", st, rollout(ro2.ID).State)
	}
	if _, err := os.Stat(filepath.Join(agentInstalledDir(), "rogue")); err == nil {
		t.Fatal("the refused module was installed")
	}

	// roll back: pc1 loses its installed copy; pc2 never got it
	if code := call("POST", "/api/fleet/rollouts/"+ro.ID+"/rollback", "", nil); code != 204 {
		t.Fatalf("roll back: %d", code)
	}
	waitFor("the roll-back", func() bool { return rollout(ro.ID).State == "rolled back" })
	if _, err := os.Stat(filepath.Join(agentInstalledDir(), "hello")); err == nil {
		t.Fatal("still installed after the roll-back")
	}
}

// TestAgentModuleInstallChecks: an agent takes modules only over HTTPS, and not an older version than the one it runs
// unless its policy allows downgrades.
func TestAgentModuleInstallChecks(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STATE_DIRECTORY", filepath.Join(dir, "state"))
	src := writeTestModule(t, filepath.Join(dir, "server"), "hello", "0.9")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeModuleTar(w, src) }))
	defer ts.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pol := filepath.Join(dir, "policy.json")
	os.WriteFile(pol, []byte(`{"enforce":false}`), 0o644)
	running, err := loadModule(writeTestModule(t, filepath.Join(dir, "root"), "hello", "1.0"))
	if err != nil {
		t.Fatal(err)
	}
	a := newAgent(ctx, ts.URL, "token", map[string]*Module{"hello": running})
	a.targets[0].client = ts.Client()
	a.policy = pol
	if _, err := a.installModule("hello", "0.9"); err == nil || !strings.Contains(err.Error(), "older than the 1.0") {
		t.Fatalf("a downgrade should be refused: %v", err)
	}
	os.WriteFile(pol, []byte(`{"enforce":false,"downgrades":true}`), 0o644)
	if _, err := a.installModule("hello", "0.9"); err != nil {
		t.Fatalf("a downgrade the policy allows: %v", err)
	}
	plain := newAgent(ctx, "http://"+ts.Listener.Addr().String(), "token", nil)
	if _, err := plain.installModule("hello", "0.9"); err == nil || !strings.Contains(err.Error(), "plain HTTP") {
		t.Fatalf("an install over plain HTTP should be refused: %v", err)
	}
}

// TestAgentUpdate offers a release to an agent: the root updater checks the policy, fetches and checks the binary,
// swaps it, and keeps it once the agent connects at the new version. Rolled back, the agent goes back to the binary it
// kept, checked against the sha256 it had. A version that never connects goes back by itself, and the roll-out hears
// why.
func TestAgentUpdate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rel := filepath.Join(dir, "release")
	os.MkdirAll(rel, 0o755)
	os.WriteFile(filepath.Join(rel, "VERSION"), []byte("2026.12.01\n"), 0o644)
	script := func(ver string) string { return "#!/bin/sh\n[ \"$1\" = version ] && echo " + ver + "\n" }
	oldBin, newBin := script("2026.11.01"), script("2026.12.01")
	os.WriteFile(filepath.Join(rel, "unidash-"+runtime.GOARCH), []byte(newBin), 0o755)
	s := testServer(t, func(st *State) { st.Agents["pc"] = &AgentInfo{Token: hashToken("token-pc")} })
	s.release = rel
	ts := httptest.NewServer(s.handler())
	defer ts.Close()

	pol := filepath.Join(dir, "policy.json")
	exe := filepath.Join(dir, "bin", "unidash")
	os.MkdirAll(filepath.Dir(exe), 0o755)
	os.WriteFile(exe, []byte(oldBin), 0o755)
	oldSum, _ := fileSHA256(exe)
	newSum, _ := fileSHA256(filepath.Join(rel, "unidash-"+runtime.GOARCH))
	fakeAgent(s, "pc", "2026.11.01", oldSum)

	start := func() *Rollout {
		t.Helper()
		w := httptest.NewRecorder()
		s.createRollout(w, httptest.NewRequest("POST", "/api/fleet/rollouts", strings.NewReader(`{"kind":"agent","all":true}`)))
		var ro Rollout
		if json.Unmarshal(w.Body.Bytes(), &ro); w.Code != 200 || ro.Version != "2026.12.01" || ro.Binaries[runtime.GOARCH].SHA256 != newSum {
			t.Fatalf("roll-out: %d %s", w.Code, w.Body)
		}
		return &ro
	}
	status := func(id string) (st RolloutAgent, state string) {
		s.st.view(func(state2 *State) { st, state = state2.Rollouts[id].status("pc"), state2.Rollouts[id].State })
		return st, state
	}
	step := func(id, want string) RolloutAgent {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			s.fleetStep()
			if st, _ := status(id); st.State == want {
				return st
			}
		}
		st, state := status(id)
		t.Fatalf("waited for %s: %+v, roll-out %s", want, st, state)
		return st
	}
	update := func(restart func() error) error {
		return rootUpdate(context.Background(), pol, exe, ts.URL, http.DefaultClient, "token-pc", restart, time.Second)
	}
	connect := func(ver, sum string) func() error { return func() error { fakeAgent(s, "pc", ver, sum); return nil } }
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	ro := start()
	if st := step(ro.ID, "sent"); st.From != "2026.11.01" || st.FromSum != oldSum {
		t.Fatalf("what it had isn't recorded: %+v", st)
	}
	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{}}`), 0o644)
	if err := update(connect("2026.12.01", newSum)); err == nil || !strings.Contains(err.Error(), "doesn't take agent versions") {
		t.Fatalf("policy without updates: %v", err)
	}
	a := newAgent(context.Background(), "https://example.invalid", "token-pc", nil)
	a.policy = pol
	if _, err := a.updateAgent("2026.12.01", ""); err == nil || !strings.HasPrefix(err.Error(), "refused: ") {
		t.Fatalf("the agent itself: %v", err)
	}

	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{},"updates":"server"}`), 0o644)
	if err := update(connect("2026.12.01", newSum)); err != nil {
		t.Fatal(err)
	}
	if read(exe) != newBin || read(exe+".old") != oldBin {
		t.Fatalf("binary not swapped, or the old one not kept: %q %q", read(exe), read(exe+".old"))
	}
	if st := step(ro.ID, "installed"); st.From != "2026.11.01" {
		t.Fatalf("installed lost what it came from: %+v", st)
	}

	// roll back: the agent goes back to the binary it kept, as the server says it had
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", ro.ID)
	r.SetPathValue("op", "rollback")
	if s.rolloutOp(w, r); w.Code != 204 {
		t.Fatalf("roll back: %d %s", w.Code, w.Body)
	}
	step(ro.ID, "reverting")
	if err := checkKept(context.Background(), exe, "2026.11.01", newSum); err == nil {
		t.Fatal("took a kept binary with another sha256")
	}
	if err := update(connect("2026.11.01", oldSum)); err != nil {
		t.Fatal(err)
	}
	if read(exe) != oldBin || read(exe+".old") != newBin {
		t.Fatalf("not back to the kept binary: %q %q", read(exe), read(exe+".old"))
	}
	step(ro.ID, "rolled back")
	if _, state := status(ro.ID); state != "rolled back" {
		t.Fatalf("roll-out: %s", state)
	}

	// again, and this time the new version never connects: the old binary goes back and the roll-out pauses
	ro = start()
	step(ro.ID, "sent")
	if err := update(connect("", "")); err == nil || !strings.Contains(err.Error(), "didn't connect") {
		t.Fatalf("no connection: %v", err)
	}
	if read(exe) != oldBin {
		t.Fatalf("not rolled back: %q", read(exe))
	}
	if st, state := status(ro.ID); st.State != "failed" || !strings.Contains(st.Error, "didn't connect") || state != "paused" {
		t.Fatalf("roll-out status: %+v %s", st, state)
	}

	// a binary that doesn't match what the server said is never swapped in
	off, _ := getOffer(context.Background(), http.DefaultClient, ts.URL, "token-pc")
	off.SHA256 = strings.Repeat("0", 64)
	if err := fetchRelease(context.Background(), http.DefaultClient, ts.URL, "token-pc", off, exe+".new"); err == nil {
		t.Fatal("took a bad hash")
	}
	if _, err := os.Stat(exe + ".new"); err == nil {
		t.Fatal("a bad download was left behind")
	}
}

// TestClusterCatalogAndFleet runs two instances sharing their state in PostgreSQL: a module installed from a catalog on
// one is installed on the other too, from the first one's copy once the repository is gone; and an agent connected to
// the second gets a module and an agent binary that only the first one has.
func TestClusterCatalogAndFleet(t *testing.T) {
	base := os.Getenv("UNIDASH_TEST_PG")
	if base == "" {
		t.Skip("set UNIDASH_TEST_PG to a PostgreSQL URL to run this")
	}
	if !gitInstalled() {
		t.Skip("git isn't installed")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_fleet_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		admin.Close()
	})
	pgURL := base + map[bool]string{true: "&", false: "?"}[strings.Contains(base, "?")] + "search_path=" + schema
	fastGossip(t)

	pub, priv := publisherKey(t)
	work, bare := t.TempDir(), filepath.Join(t.TempDir(), "cat.git")
	writeTestModule(t, filepath.Join(work, "modules"), "hello", "1.0")
	m, _ := loadModule(filepath.Join(work, "modules", "hello"))
	signModule(m, "Tony", priv)
	os.WriteFile(filepath.Join(work, "catalog.json"), []byte(`{"publisher":"Tony","key":"`+pub+`","modules":"modules"}`), 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-qm", "one"}, {"clone", "-q", "--bare", work, bare}} {
		cmd := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}

	type inst struct {
		s   *Server
		url string
	}
	start := func(name string, fill func(*State), peers ...string) *inst {
		st, err := openStoreDB(t.TempDir(), pgURL)
		if err != nil {
			t.Fatal(err)
		}
		if fill != nil {
			st.update(func(s *State) error { fill(s); return nil })
		}
		ctx, cancel := context.WithCancel(context.Background())
		s := newServer(ctx, st, nil, "")
		s.modDir = t.TempDir()
		ts := httptest.NewUnstartedServer(nil)
		u := "http://" + ts.Listener.Addr().String()
		if err := s.startCluster(strings.Join(peers, ","), "", u, name, ts.Listener.Addr()); err != nil {
			t.Fatal(err)
		}
		ts.Config.Handler = s.handler()
		ts.Start()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.catalogLoop()
		}()
		t.Cleanup(func() {
			cancel()
			s.wg.Wait()
			ts.Close()
			s.pg.Close()
		})
		return &inst{s, u}
	}
	a := start("a", func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Cluster.Key = "test-key"
		st.Agents["pc"] = &AgentInfo{Token: hashToken("pc-token")}
	})
	b := start("b", nil, strings.TrimPrefix(a.url, "http://"))
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("waited in vain for %s", what)
	}
	waitFor("the instances to meet", func() bool { return len(a.s.cluster.alive("")) == 2 && len(b.s.cluster.alive("")) == 2 })

	// a catalog install on a reaches b, from a's copy: the repository is gone by the time b looks
	a.s.st.update(func(st *State) error { st.Catalogs = []Catalog{{Name: "tony", URL: "file://" + bare}}; return nil })
	a.s.pullCatalogs("tony")
	if err := os.Rename(bare, bare+".gone"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("name", "tony")
	r.SetPathValue("id", "hello")
	w := httptest.NewRecorder()
	if a.s.installFromCatalog(w, r); w.Code != 200 {
		t.Fatalf("install on a: %d %s", w.Code, w.Body)
	}
	want := moduleSum(a.s.serverModules()["hello"])
	waitFor("b to install the same copy", func() bool {
		m, err := loadModule(filepath.Join(b.s.installedDir(), "hello"))
		return err == nil && moduleSum(m) == want
	})

	// a module and an agent binary only a has, for an agent connected to b
	solo, _ := loadModule(writeTestModule(t, a.s.modDir, "solo", "3.0"))
	signModule(solo, "Tony", priv)
	a.s.release = filepath.Join(t.TempDir(), "release")
	os.MkdirAll(a.s.release, 0o755)
	os.WriteFile(filepath.Join(a.s.release, "VERSION"), []byte("2026.12.01\n"), 0o644)
	bin := "#!/bin/sh\n[ \"$1\" = version ] && echo 2026.12.01\n"
	os.WriteFile(filepath.Join(a.s.release, "unidash-"+runtime.GOARCH), []byte(bin), 0o755)

	t.Setenv("STATE_DIRECTORY", filepath.Join(t.TempDir(), "agent-state"))
	pol := filepath.Join(t.TempDir(), "policy.json")
	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{},"trust":[{"publisher":"Tony","key":"`+pub+`"}]}`), 0o644)
	actx, stop := context.WithCancel(context.Background())
	front := httptest.NewTLSServer(b.s.handler()) // the agent reaches b over HTTPS: modules come only over it
	defer front.Close()
	ag := newAgent(actx, front.URL, "pc-token", nil)
	ag.targets[0].client = front.Client()
	ag.policy = pol
	done := make(chan struct{})
	go func() { ag.run(); close(done) }()
	defer func() { stop(); <-done }()
	waitFor("the agent to connect to b", func() bool { b.s.mu.Lock(); defer b.s.mu.Unlock(); return b.s.agents["pc"] != nil })

	create := func(body string) *Rollout {
		t.Helper()
		w := httptest.NewRecorder()
		a.s.createRollout(w, httptest.NewRequest("POST", "/api/fleet/rollouts", strings.NewReader(body)))
		var ro Rollout
		if json.Unmarshal(w.Body.Bytes(), &ro); w.Code != 200 {
			t.Fatalf("roll-out on a: %d %s", w.Code, w.Body)
		}
		return &ro
	}
	ro := create(`{"kind":"module","module":"solo","all":true}`)
	waitFor("b to send the agent a's module", func() bool {
		b.s.fleetStep()
		_, err := os.Stat(filepath.Join(agentInstalledDir(), "solo", sigFile))
		return err == nil
	})
	var st RolloutAgent
	b.s.st.view(func(state *State) { st = state.Rollouts[ro.ID].status("pc") })
	if st.State != "sent" {
		t.Fatalf("roll-out status on b: %+v", st)
	}

	create(`{"kind":"agent","all":true}`)
	var off releaseOffer
	waitFor("b to offer a's binary", func() bool {
		off, err = getOffer(context.Background(), http.DefaultClient, b.url, "pc-token")
		return err == nil && off.Version == "2026.12.01"
	})
	got := filepath.Join(t.TempDir(), "unidash")
	if err := fetchRelease(context.Background(), http.DefaultClient, b.url, "pc-token", off, got); err != nil {
		t.Fatalf("binary from b: %v", err)
	}
	if b, _ := os.ReadFile(got); string(b) != bin {
		t.Fatalf("binary: %q", b)
	}
}

// TestAgentCommandOnce: a command goes over an agent's connection once. The stream used to write its last message
// again on every ack tick with nothing to acknowledge, so an agent installed a module (or swapped its binary, losing
// the one it kept) twice, and ran actions twice.
func TestAgentCommandOnce(t *testing.T) {
	t.Parallel()
	s := testServer(t, func(st *State) { st.Agents["pc"] = &AgentInfo{Token: hashToken("token-pc")} })
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	req, _ := http.NewRequest("POST", ts.URL+"/api/agent/connect", strings.NewReader(`{"modules":{}}`))
	req.Header.Set("Authorization", "Bearer token-pc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	var c *agentConn
	for end := time.Now().Add(5 * time.Second); c == nil && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		c = s.agents["pc"]
		s.mu.Unlock()
	}
	if c == nil {
		t.Fatal("the agent didn't connect")
	}
	c.send(agentCommand{ID: "only-once", Install: "hello", Version: "1.0"})
	n := 0
	for timeout := time.After(2500 * time.Millisecond); ; {
		select {
		case l := <-lines:
			if strings.Contains(l, "only-once") {
				n++
			}
			continue
		case <-timeout:
		}
		break
	}
	if n != 1 {
		t.Fatalf("the command came %d times", n)
	}
}

// TestAgentIgnoresRepeats: an agent runs a command once even when it arrives twice, and remembers a bounded number of
// ids.
func TestAgentIgnoresRepeats(t *testing.T) {
	a := newAgent(context.Background(), "http://127.0.0.1:1", "token", map[string]*Module{})
	for range 2 {
		a.handle(agentCommand{ID: "same", Module: "missing"}) // answered "not found", once
	}
	if n := len(a.out); n != 1 {
		t.Fatalf("answered %d times", n)
	}
	for i := range seenCommands + 10 {
		a.repeated(strconv.Itoa(i))
	}
	if len(a.seen) != seenCommands || a.repeated("same") {
		t.Errorf("remembers %d ids; the oldest should be forgotten", len(a.seen))
	}
}

// TestPendingUpdate: a binary the agent changed in place counts its starts; the third without a connection puts the
// kept binary back and runs it, with why for the server.
func TestPendingUpdate(t *testing.T) {
	t.Setenv(updateFailedEnv, "")
	exe := filepath.Join(t.TempDir(), "unidash")
	os.WriteFile(exe, []byte("new"), 0o755)
	os.WriteFile(exe+".old", []byte("old"), 0o755)
	ran := ""
	run := func(p string) error { ran = p; return nil }
	if startPending(exe, run) {
		t.Fatal("pending without a pending file")
	}
	os.WriteFile(pendingFile(exe), []byte("0\n"), 0o644)
	for i := 1; i < pendingStarts; i++ {
		if !startPending(exe, run) || ran != "" {
			t.Fatalf("start %d: not pending, or went back", i)
		}
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	if startPending(exe, run) || ran != exe || read(exe) != "old" || read(exe+".old") != "new" {
		t.Fatalf("start %d didn't go back: ran %q, %q and %q", pendingStarts, ran, read(exe), read(exe+".old"))
	}
	if _, err := os.Stat(pendingFile(exe)); err == nil || !strings.Contains(os.Getenv(updateFailedEnv), "started 3 times") {
		t.Errorf("pending file left, or no reason: %q", os.Getenv(updateFailedEnv))
	}
}
