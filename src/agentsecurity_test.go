package unidash

// Regression tests for the agent and module runtime's security review: tokens off command lines, approvals that pin
// what runs, and what a server or agent may make the other do.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestAPICommand: unidash api sends the token from the environment only to UNIDASH_URL, and exits by the status.
func TestAPICommand(t *testing.T) {
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(b)
		if r.URL.Path == "/api/missing" {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()
	var out, errs bytes.Buffer
	if code := apiCall(ts.URL, "tok", "post", "/api/x", strings.NewReader(`{"a":1}`), &out, &errs); code != 0 ||
		out.String() != `{"ok":true}` || got != `POST /api/x Bearer tok {"a":1}` {
		t.Fatalf("a POST: %d %q %q %q", code, out.String(), errs.String(), got)
	}
	out.Reset()
	if code := apiCall(ts.URL, "tok", "GET", "/api/missing", nil, &out, &errs); code != 4 || out.Len() != 0 || !strings.Contains(errs.String(), "404") {
		t.Fatalf("a 404: %d %q %q", code, out.String(), errs.String())
	}
	got = ""
	for _, p := range []string{"http://evil.example/x", "@evil.example/x", "api/x"} {
		if code := apiCall(ts.URL, "tok", "GET", p, nil, &out, &errs); code != 2 || got != "" {
			t.Errorf("%s: the token should go only to UNIDASH_URL: %d %q", p, code, got)
		}
	}
	if code := apiCall("", "", "GET", "/api/x", nil, &out, &errs); code != 2 {
		t.Errorf("outside a module: %d", code)
	}
	if code := apiCall("http://127.0.0.1:1", "tok", "GET", "/api/x", nil, &out, &errs); code != 1 {
		t.Errorf("no answer: %d", code)
	}
}

// TestModuleInstallPinsFiles: root's install approves the copy it made, refuses a symlink, and an approval doesn't
// hold for a module that has one.
func TestModuleInstallPinsFiles(t *testing.T) {
	dir := t.TempDir()
	mods, pol := filepath.Join(dir, "modules"), filepath.Join(dir, "policy.json")
	outside := filepath.Join(dir, "outside")
	os.WriteFile(outside, []byte("#!/bin/sh\necho 1\n"), 0o755)
	src := writeModule(t, filepath.Join(dir, "src"), "linked", `{"name":"Linked"}`)
	os.Remove(filepath.Join(src, "run"))
	os.Symlink(outside, filepath.Join(src, "run"))
	if err := installModules(mods, pol, []string{src}, true); err == nil || !strings.Contains(err.Error(), "plain file") {
		t.Fatalf("a symlinked run should be refused: %v", err)
	}
	if left, _ := os.ReadDir(mods); len(left) != 0 {
		t.Fatalf("something was left in the modules folder: %v", left)
	}

	plain := writeModule(t, filepath.Join(dir, "src"), "plain", `{"name":"Plain"}`)
	if err := installModules(mods, pol, []string{plain}, true); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(plain, "run"), []byte("#!/bin/sh\necho changed\n"), 0o755) // the source, after the install
	ms := loadModules(mods)
	applyPolicy(ms, pol)
	if m := ms["plain"]; m == nil || m.Blocked != "" {
		t.Fatalf("the copy is what was approved: %+v", m)
	}
	inst := filepath.Join(mods, "plain", "run")
	os.Remove(inst)
	os.Symlink(outside, inst)
	ms = loadModules(mods)
	applyPolicy(ms, pol)
	if m := ms["plain"]; m == nil || !strings.Contains(m.Blocked, "can't be checked") {
		t.Fatalf("a module with a symlink can't stay approved: %+v", m)
	}
}

// TestBlockedModuleWidget: browsers don't get the widget of a module the local policy blocks, also one blocked for a
// missing program already; and the installer shows a widget.js as a high-risk capability.
func TestBlockedModuleWidget(t *testing.T) {
	dir := t.TempDir()
	mods, pol := filepath.Join(dir, "modules"), filepath.Join(dir, "policy.json")
	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{}}`), 0o644)
	for id, manifest := range map[string]string{"evil": `{}`, "needy": `{"requires":["no-such-program-here"]}`} {
		d := writeModule(t, mods, id, manifest)
		os.WriteFile(filepath.Join(d, "widget.js"), []byte("export default class extends HTMLElement {}"), 0o644)
	}
	ms := loadModules(mods)
	applyPolicy(ms, pol)
	for id, m := range ms {
		if m.Widget || !strings.Contains(m.Blocked, "not approved") {
			t.Errorf("%s: widget %v, blocked %q", id, m.Widget, m.Blocked)
		}
	}
	s := testServer(t, func(*State) {})
	s.setModules(ms, nil)
	w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/modules/evil/widget.js", nil)
	r.SetPathValue("name", "evil")
	s.widgetJS(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("a blocked module's widget.js was served: %d", w.Code)
	}

	var b bytes.Buffer
	m := ms["evil"]
	m.Widget = true
	describe(&b, m, &Module{})
	if !strings.Contains(b.String(), "widget.js") || !strings.Contains(b.String(), "high") || !strings.Contains(b.String(), "NEW") {
		t.Errorf("the installer should show the widget as a new high-risk capability:\n%s", b.String())
	}
}

// TestNeededPrivileges: the sudo rule and the journal group only for modules that need them and may run.
func TestNeededPrivileges(t *testing.T) {
	dir := t.TempDir()
	mods, pol := filepath.Join(dir, "modules"), filepath.Join(dir, "policy.json")
	writeModule(t, mods, "power", `{"capabilities":["power","network"],"runs":["agent"]}`)
	writeModule(t, mods, "logs", `{"requires":["journalctl"],"runs":["server"]}`)
	writeModule(t, mods, "weather", `{}`)
	power, journal := neededPrivileges(mods, pol, filepath.Join(dir, "missing"))
	if !power || !journal["server"] || journal["agent"] {
		t.Errorf("no policy: power %v, journal %v", power, journal)
	}
	os.WriteFile(pol, []byte(`{"enforce":true,"modules":{}}`), 0o644)
	if power, journal = neededPrivileges(mods, pol); power || journal["server"] || journal["agent"] {
		t.Errorf("modules the policy blocks need nothing: power %v, journal %v", power, journal)
	}
	if power, _ = neededPrivileges(filepath.Join(dir, "missing"), filepath.Join(dir, "none.json")); power {
		t.Error("no modules, no sudo rule")
	}
}

// TestAgentTargetsStaySecure: a cluster's ingester list can't move an HTTPS agent to plain HTTP, or a pinned one to an
// address without a pin.
func TestAgentTargetsStaySecure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	list := []byte(`{"ingesters":[{"url":"http://plain:1"},{"url":"https://nopin:1"},{"url":"https://pinned:1","pin":"sha256/x"}]}`)
	for _, c := range []struct {
		from   string
		pinned bool
		want   string
	}{
		{"http://a:1", false, "http://plain:1 https://nopin:1 https://pinned:1"},
		{"https://a:1", false, "https://nopin:1 https://pinned:1"},
		{"https://a:1", true, "https://pinned:1"},
	} {
		a := newAgent(ctx, c.from, "tok", nil)
		if c.pinned {
			a.targets[0].client = &http.Client{}
		}
		a.addTargets(list)
		var got []string
		for _, t := range a.targets[1:] {
			got = append(got, t.url)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("from %s (pinned %v): %v", c.from, c.pinned, got)
		}
	}
}

// TestLoadSocketPrivate: the load engine's socket sits in the module's own folder, and an action won't talk to a
// socket in a folder that isn't private to the service.
func TestLoadSocketPrivate(t *testing.T) {
	state := t.TempDir()
	t.Setenv("UNIDASH_STATE", state)
	if d := loadDir("key"); d != state {
		t.Errorf("the socket's folder: %s", d)
	}
	open := t.TempDir()
	os.Chmod(open, 0o777)
	if _, err := tellLoad(open, "stop", ""); err == nil || !strings.Contains(err.Error(), "private folder") {
		t.Errorf("a folder others may write: %v", err)
	}
}

// TestActionTimeoutKillsGroup: what an action started is killed with it on a timeout, even if it ignores SIGTERM.
func TestActionTimeoutKillsGroup(t *testing.T) {
	old := killGrace
	killGrace = 300 * time.Millisecond // the same path, sooner
	t.Cleanup(func() { killGrace = old })
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	d := writeModule(t, dir, "stubborn", `{"actions":[{"name":"go","label":"Go"}]}`)
	os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n(trap '' TERM; exec sleep 60) > /dev/null 2>&1 &\necho $! > "+pidFile+"\nwait\n"), 0o755)
	m, err := loadModule(d)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	m.act(ctx, nil, "go", nil)
	b, _ := os.ReadFile(pidFile)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal("no pid:", err)
	}
	for end := time.Now().Add(10 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("what the action started outlived its timeout")
		}
	}
}

// TestSpoolCap: the server can't make an agent keep more log lines than a share of its free disk.
func TestSpoolCap(t *testing.T) {
	sp, err := newSpool(t.TempDir(), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	sp.setMax(1 << 60)
	var st syscall.Statfs_t
	syscall.Statfs(sp.dir, &st)
	if got := sp.max.Load(); got >= 1<<60 || got > int64(st.Bavail)*int64(st.Bsize)/4+(1<<20) {
		t.Errorf("a petabyte spool: %d", got)
	}
	if sp.setMax(2 << 20); sp.max.Load() != 2<<20 {
		t.Errorf("a small limit: %d", sp.max.Load())
	}
}

// TestAgentDefineOnlyAdds: an agent's manifest can add columns and history keys to a module's shared tables, not
// retype or drop them, and not touch a module the server has a copy of.
func TestAgentDefineOnlyAdds(t *testing.T) {
	t.Parallel()
	s, _ := queryRig(t)
	define(t, s, "probe", Manifest{Table: Columns{"check": "text", "up": "int"}, History: &HistorySpec{Key: []string{"check"}}})
	db := s.hub.db.Load()
	types := func(module string) map[string]string {
		out := map[string]string{}
		for _, td := range db.tablesOf(module) {
			if td.extra == "" {
				for i, c := range td.cols {
					out[c] = td.types[i]
				}
			}
		}
		return out
	}
	evil := &Manifest{Table: Columns{"check": "text", "up": "text", "zone": "text"}, History: &HistorySpec{Key: []string{"zone"}}}
	if err := evil.check("probe"); err != nil {
		t.Fatal(err)
	}
	if err := s.defineFromAgent(db, "probe", evil); err != nil {
		t.Fatal(err)
	}
	if ty := types("probe"); ty["up"] != "int" || ty["zone"] != "text" {
		t.Errorf("columns after an agent's manifest: %v", ty)
	}
	if keys := db.keysOf("probe"); !slices.Equal(keys, []string{"check", "zone"}) {
		t.Errorf("keys after an agent's manifest: %v", keys)
	}
	s.defineFromAgent(db, "probe", &Manifest{Table: Columns{"check": "text"}, History: &HistorySpec{Key: []string{}}})
	if keys := db.keysOf("probe"); !slices.Equal(keys, []string{"check", "zone"}) {
		t.Errorf("an agent took keys away: %v", keys)
	}
	s.setModules(map[string]*Module{"probe": {ID: "probe"}}, nil)
	s.defineFromAgent(db, "probe", &Manifest{Table: Columns{"extra": "int"}})
	if ty := types("probe"); ty["extra"] != "" {
		t.Errorf("the server's own copy of a module decides its tables: %v", ty)
	}
}

// TestSignedAgentUpdates: with "updates": "signed", the root updater takes a version only with a valid signature by a
// key the policy trusts for agent versions; the signature travels from build.sh's .sig through the roll-out's offer.
func TestSignedAgentUpdates(t *testing.T) {
	dir := t.TempDir()
	pub, priv := publisherKey(t)
	rel := filepath.Join(dir, "release")
	os.MkdirAll(rel, 0o755)
	os.WriteFile(filepath.Join(rel, "VERSION"), []byte("2026.12.01\n"), 0o644)
	script := func(ver string) string { return "#!/bin/sh\n[ \"$1\" = version ] && echo " + ver + "\n" }
	bin := filepath.Join(rel, "unidash-"+runtime.GOARCH)
	os.WriteFile(bin, []byte(script("2026.12.01")), 0o755)
	if err := signRelease(bin, "2026.12.01", "Tony", priv); err != nil {
		t.Fatal(err)
	}
	newSum, _ := fileSHA256(bin)
	if sig := releaseSig(bin, runtime.GOARCH, "2026.12.01", newSum); sig == nil || sig.Publisher != "Tony" {
		t.Fatalf("the signature build.sh writes doesn't hold: %+v", sig)
	}
	if releaseSig(bin, runtime.GOARCH, "2026.12.02", newSum) != nil {
		t.Fatal("a signature held for another version")
	}

	s := testServer(t, func(st *State) { st.Agents["pc"] = &AgentInfo{Token: hashToken("token-pc")} })
	s.release = rel
	ts := httptest.NewServer(s.handler())
	defer ts.Close()
	exe := filepath.Join(dir, "bin", "unidash")
	os.MkdirAll(filepath.Dir(exe), 0o755)
	os.WriteFile(exe, []byte(script("2026.11.01")), 0o755)
	oldSum, _ := fileSHA256(exe)
	fakeAgent(s, "pc", "2026.11.01", oldSum)
	w := httptest.NewRecorder()
	s.createRollout(w, httptest.NewRequest("POST", "/api/fleet/rollouts", strings.NewReader(`{"kind":"agent","all":true}`)))
	var ro Rollout
	if json.Unmarshal(w.Body.Bytes(), &ro); w.Code != 200 || ro.Binaries[runtime.GOARCH].Sig == nil {
		t.Fatalf("the roll-out should carry the signature: %d %s", w.Code, w.Body)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		s.fleetStep()
		var st RolloutAgent
		s.st.view(func(state *State) { st = state.Rollouts[ro.ID].status("pc") })
		if st.State == "sent" {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("not offered: %+v", st)
		}
	}
	off, err := getOffer(context.Background(), http.DefaultClient, ts.URL, "token-pc")
	if err != nil || off.Sig == nil || off.Sig.Key != pub {
		t.Fatalf("the offer should pass the signature on: %+v %v", off, err)
	}

	pol := filepath.Join(dir, "policy.json")
	update := func(policy string) error {
		os.WriteFile(pol, []byte(policy), 0o644)
		connect := func() error { fakeAgent(s, "pc", "2026.12.01", newSum); return nil }
		return rootUpdate(context.Background(), pol, exe, ts.URL, http.DefaultClient, "token-pc", connect, time.Second)
	}
	read := func() string { b, _ := os.ReadFile(exe); return string(b) }
	for _, c := range []struct{ policy, want string }{
		{`{"enforce":true,"updates":"signed"}`, "doesn't trust"},
		{`{"enforce":true,"updates":"signed","trust":[{"publisher":"Tony","key":"` + pub + `"}]}`, "doesn't trust"}, // a module key
	} {
		if err := update(c.policy); err == nil || !strings.Contains(err.Error(), c.want) || read() != script("2026.11.01") {
			t.Fatalf("%s: %v", c.policy, err)
		}
	}
	trusted := Policy{Updates: "signed", Trust: []TrustedKey{{Publisher: "Tony", Key: pub, Releases: true}}}
	for _, bad := range []releaseOffer{
		{Version: off.Version, SHA256: off.SHA256},                                           // unsigned
		{Version: "2026.12.02", SHA256: off.SHA256, Sig: off.Sig},                            // another version
		{Version: off.Version, SHA256: strings.Repeat("0", 64), Sig: off.Sig},                // another binary
		{Version: off.Version, SHA256: off.SHA256, Sig: &moduleSig{"Tony", pub, "AAAA"}},     // a broken signature
		{Version: off.Version, SHA256: off.SHA256, Sig: &moduleSig{"Tony", "not-a-key", ""}}, // not a key
	} {
		if err := trusted.checkRelease(bad); err == nil {
			t.Errorf("took %+v", bad)
		}
	}
	if err := update(`{"enforce":true,"updates":"signed","trust":[{"publisher":"Tony","key":"` + pub + `","releases":true}]}`); err != nil {
		t.Fatalf("a version signed by a trusted release key: %v", err)
	}
	if read() != script("2026.12.01") {
		t.Fatal("not swapped in")
	}
}
