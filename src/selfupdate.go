package unidash

// Agents updating themselves. The server keeps the release bundle's binaries (install.sh puts them in
// /usr/local/lib/unidash/bin, with the bundle's VERSION) and offers that version to the agents a roll-out (fleet.go)
// has reached. An agent takes it only when its root-owned local policy says "updates": "signed" (the binary carries a
// signature by a release key root trusts, checked before it's fetched) or "server" (the server's word). It fetches its CPU's
// binary over its pinned connection, checks its size and sha256 against what the server said over that connection and
// that it runs and names the offered version, swaps it in, keeping the old one, and restarts. If the new version
// doesn't connect within a minute, the old one goes back.
//
// An agent installed by install.sh runs as its own user, which can't replace /usr/local/bin/unidash. It only touches a
// file in its state folder; unidash-agent-update.path then runs "unidash update" as root, which trusts nothing the
// agent wrote: it reads the server, token and pin from root's /etc/unidash/agent.env, asks the server itself, checks
// the policy, swaps the binary, restarts the agent's service and watches it reconnect.

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// releaseArches are the CPUs build.sh builds for, as Go names them: unidash-<arch> in the release folder.
var releaseArches = []string{"amd64", "arm64", "arm"}

// releaseOffer is the server's answer to an agent: the version offered to it ("" for none), for its CPU, and the
// version its current connection came with. Revert offers the version the agent had before, whose binary it kept:
// SHA256 is then the kept binary's.
type releaseOffer struct {
	Version   string     `json:"version,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
	Size      int64      `json:"size,omitempty"`
	Sig       *moduleSig `json:"sig,omitempty"` // the release signer's, over its CPU, version and sha256
	Revert    bool       `json:"revert,omitempty"`
	Connected string     `json:"connected"`
}

// ---- release signatures

// releaseSigText is what a release signer signs for one binary: its CPU, version and sha256. build.sh writes the
// signature next to the binary as unidash-<arch>.sig, in module.sig's format, with a key from unidash catalog keygen.
func releaseSigText(arch, ver, sum string) []byte {
	return fmt.Appendf(nil, "unidash release signature v1\narch %s\nversion %s\nsha256 %s\n", arch, ver, sum)
}

// checkReleaseSig checks that sig, by the key it names, signs that binary.
func checkReleaseSig(sig *moduleSig, arch, ver, sum string) error {
	key, err := parseKey(sig.Key)
	if err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(sig.Sig)
	if err != nil || !ed25519.Verify(key, releaseSigText(arch, ver, sum), raw) {
		return errors.New("its signature doesn't match this binary and version")
	}
	return nil
}

// releaseSig returns the signature next to the release binary at path if it signs that binary at version ver, else
// nil. The server only passes it on: each agent decides whose keys it trusts.
func releaseSig(path, arch, ver, sum string) *moduleSig {
	b, err := os.ReadFile(path + ".sig")
	sig := &moduleSig{}
	if err != nil || json.Unmarshal(b, sig) != nil || checkReleaseSig(sig, arch, ver, sum) != nil {
		return nil
	}
	sig.Publisher = clip(sig.Publisher, 100)
	return sig
}

// signRelease writes path.sig for the release binary at path, named unidash-<arch>, at version ver.
func signRelease(path, ver, publisher string, priv ed25519.PrivateKey) error {
	arch, _ := strings.CutPrefix(filepath.Base(path), "unidash-")
	if !slices.Contains(releaseArches, arch) {
		return fmt.Errorf("%s: a release binary is named unidash-<arch>, for one of %s", path, strings.Join(releaseArches, ", "))
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(moduleSig{publisher, base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)),
		base64.StdEncoding.EncodeToString(ed25519.Sign(priv, releaseSigText(arch, ver, sum)))}, "", "  ")
	return os.WriteFile(path+".sig", append(b, '\n'), 0o644)
}

const noUpdates = `this machine's local policy doesn't take agent versions from the server ("sudo unidash policy updates signed" turns that on)`

// takesUpdates says whether the policy takes agent versions from the server at all: "signed" or "server".
func (p *Policy) takesUpdates() bool {
	return p != nil && (p.Updates == "signed" || p.Updates == "server")
}

// checkRelease says why the policy refuses the offered new version (a roll-back to the kept binary is checked by its
// sha256 instead). With "signed" it needs a valid signature over its CPU, version and sha256 by a key root trusts
// for agent versions, and mustn't be older than this one unless root allows downgrades. Checked before the binary is
// fetched, let alone run.
func (p *Policy) checkRelease(off releaseOffer) error {
	if p.Updates != "signed" {
		return nil
	}
	switch {
	case off.Sig == nil:
		return fmt.Errorf("version %s isn't signed, and this machine's local policy takes only signed agent versions", off.Version)
	case !p.trustsReleases(off.Sig.Key):
		return fmt.Errorf("version %s is signed by %q with a key this machine's local policy doesn't trust for agent versions (unidash policy trust -releases)", off.Version, clip(off.Sig.Publisher, 100))
	}
	if err := checkReleaseSig(off.Sig, runtime.GOARCH, off.Version, off.SHA256); err != nil {
		return fmt.Errorf("version %s: %v", off.Version, err)
	}
	if version != "dev" && newerVersion(version, off.Version) && !p.Downgrades {
		return fmt.Errorf("version %s is older than this agent's %s, and this machine's local policy doesn't allow downgrades", off.Version, version)
	}
	return nil
}

// releaseFile returns the release bundle's version and its binary for arch, with the binary's sha256, worked out again
// only when the file changes.
func (s *Server) releaseFile(arch string) (ver, path, sum string, size int64, err error) {
	if !slices.Contains(releaseArches, arch) {
		return "", "", "", 0, fmt.Errorf("no binaries for %q", arch)
	}
	b, err := os.ReadFile(filepath.Join(s.release, "VERSION"))
	if err != nil {
		return "", "", "", 0, fmt.Errorf("no release bundle in %s: %w", s.release, err)
	}
	ver, path = strings.TrimSpace(string(b)), filepath.Join(s.release, "unidash-"+arch)
	info, err := os.Stat(path)
	if err != nil {
		return "", "", "", 0, err
	}
	s.fleet.mu.Lock()
	c, ok := s.fleet.sums[path]
	s.fleet.mu.Unlock()
	if !ok || c.size != info.Size() || !c.mod.Equal(info.ModTime()) {
		if c.sum, err = fileSHA256(path); err != nil {
			return "", "", "", 0, err
		}
		c.size, c.mod = info.Size(), info.ModTime()
		s.fleet.mu.Lock()
		if s.fleet.sums == nil {
			s.fleet.sums = map[string]releaseSum{}
		}
		s.fleet.sums[path] = c
		s.fleet.mu.Unlock()
	}
	return ver, path, c.sum, c.size, nil
}

// agentOffer is what the server offers the agent behind r: a version for its CPU, as the roll-out recorded it, or
// going back to the version it had, while the roll-out is rolled back.
func (s *Server) agentOffer(r *http.Request) (name string, off releaseOffer) {
	_, name = s.bearer(r)
	if name == "" {
		return "", off
	}
	s.mu.Lock()
	if c := s.agents[name]; c != nil && c.mods["agent"] != nil {
		off.Connected = c.mods["agent"].Version
	}
	s.mu.Unlock()
	if ro := s.reverting(name); ro != nil {
		st := ro.status(name)
		off.Version, off.SHA256, off.Revert = st.From, st.FromSum, true
	} else if ro := s.offered(name, "agent", ""); ro != nil {
		if b, ok := ro.Binaries[r.URL.Query().Get("arch")]; ok {
			off.Version, off.SHA256, off.Size, off.Sig = ro.Version, b.SHA256, b.Size, b.Sig
		}
	}
	return name, off
}

// reverting returns the agent roll-out being rolled back that the agent got and hasn't gone back from yet.
func (s *Server) reverting(agent string) (out *Rollout) {
	s.st.view(func(st *State) {
		for _, r := range st.Rollouts {
			if a := r.status(agent); r.Kind == "agent" && r.State == "rolling back" && a.FromSum != "" && slices.Contains([]string{"sent", "installed", "reverting"}, a.State) {
				out = r
			}
		}
	})
	return out
}

// agentRelease: GET /api/agent/fleet/release?arch=..., the offer.
func (s *Server) agentRelease(w http.ResponseWriter, r *http.Request) {
	name, off := s.agentOffer(r)
	if name == "" {
		http.Error(w, "unknown agent token", http.StatusUnauthorized)
		return
	}
	writeJSON(w, off)
}

// agentReleaseBinary: GET /api/agent/fleet/release/binary?arch=..., the offered binary: this instance's, or in a
// cluster another's, as long as it's the one the roll-out recorded.
func (s *Server) agentReleaseBinary(w http.ResponseWriter, r *http.Request) {
	name, off := s.agentOffer(r)
	arch := r.URL.Query().Get("arch")
	if off.Version == "" || off.Revert {
		http.Error(w, "no version offered to this agent", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if _, path, sum, _, err := s.releaseFile(arch); err == nil && sum == off.SHA256 {
		log.Printf("agent %s: sending %s", name, filepath.Base(path))
		http.ServeFile(w, r, path)
		return
	}
	resp, err := s.fromPeers(r.Context(), "/api/cluster/fleet/binary?arch="+arch+"&sha256="+off.SHA256)
	if err != nil {
		http.Error(w, "this server's binary isn't the one rolled out: "+err.Error(), http.StatusConflict)
		return
	}
	defer resp.Body.Close()
	log.Printf("agent %s: sending unidash-%s from another instance", name, arch)
	io.Copy(w, resp.Body)
}

// agentUpdateReport: POST /api/agent/fleet/report, {"error": "..."}: the root updater says why it gave up.
func (s *Server) agentUpdateReport(w http.ResponseWriter, r *http.Request) {
	_, name := s.bearer(r)
	var in struct{ Error string }
	if name == "" || !readJSON(w, r, &in) {
		if name == "" {
			http.Error(w, "unknown agent token", http.StatusUnauthorized)
		}
		return
	}
	ro, state := s.reverting(name), "rollback failed"
	if ro == nil {
		ro, state = s.offered(name, "agent", ""), "failed"
	}
	if ro != nil && in.Error != "" {
		log.Printf("agent %s: %s: %s", name, state, in.Error)
		s.editRollout(ro.ID, func(ro *Rollout) error {
			ro.Status[name] = ro.status(name).with(state, in.Error)
			return nil
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- both updaters

// getOffer asks the server at base what it offers this agent.
func getOffer(ctx context.Context, client *http.Client, base, token string) (releaseOffer, error) {
	var off releaseOffer
	resp, err := fetch(ctx, client, base+"/api/agent/fleet/release?arch="+runtime.GOARCH, token)
	if err != nil {
		return off, err
	}
	defer resp.Body.Close()
	return off, json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&off)
}

func fetch(ctx context.Context, client *http.Client, url, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err == nil && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		return nil, fmt.Errorf("server said %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return resp, err
}

// fetchRelease downloads the offered binary to path and checks it: its size and sha256 are the offer's, and it runs on
// this machine and says it's the offered version.
func fetchRelease(ctx context.Context, client *http.Client, base, token string, off releaseOffer, path string) error {
	resp, err := fetch(ctx, client, base+"/api/agent/fleet/release/binary?arch="+runtime.GOARCH, token)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	os.Remove(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, off.Size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
	case n != off.Size:
		err = fmt.Errorf("got %d bytes, not the %d the server said", n, off.Size)
	case hex.EncodeToString(h.Sum(nil)) != off.SHA256:
		err = errors.New("the binary's sha256 isn't the one the server said")
	default:
		err = runsAs(ctx, path, off.Version)
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// runsAs checks that the binary at path runs on this machine and says it's version ver.
func runsAs(ctx context.Context, path, ver string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != ver {
		return fmt.Errorf("the binary %s doesn't run here, or isn't version %s (%v, %q)", filepath.Base(path), ver, err, clip(got, 100))
	}
	return nil
}

// swapBinary puts exe.new in exe's place in one step, keeping the old one as exe.old.
func swapBinary(exe string) error {
	os.Remove(exe + ".old")
	if err := os.Link(exe, exe+".old"); err != nil {
		return err
	}
	return os.Rename(exe+".new", exe)
}

// checkKept checks the binary kept as exe.old before going back to it: it's the one the server says (sha256) and runs
// as version ver.
func checkKept(ctx context.Context, exe, ver, sum string) error {
	if got, err := fileSHA256(exe + ".old"); err != nil || got != sum {
		return fmt.Errorf("the kept binary %s.old isn't the one this agent had (%v)", filepath.Base(exe), err)
	}
	return runsAs(ctx, exe+".old", ver)
}

// swapKept swaps exe and the binary kept as exe.old, so either can come back; exe is there all along.
func swapKept(exe string) error {
	tmp := exe + ".swap"
	os.Remove(tmp)
	if err := os.Link(exe, tmp); err != nil {
		return err
	}
	if err := os.Rename(exe+".old", exe); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, exe+".old")
}

// ownSum is the sha256 of this program's binary, which the agent tells the server on connecting, so a roll-back can
// check the binary it keeps.
var ownSum = sync.OnceValue(func() string {
	exe, err := ownBinary()
	if err != nil {
		return ""
	}
	sum, _ := fileSHA256(exe)
	return sum
})

// ownBinary is this program's file, with links followed.
func ownBinary() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// ---- the agent

const (
	updateCheckEnv  = "UNIDASH_UPDATE_CHECK"                          // set across the re-exec into a new version: the old binary's path
	updateFailedEnv = "UNIDASH_UPDATE_FAILED"                         // set across the exec back to the kept binary: why, for the server
	updaterUnit     = "/etc/systemd/system/unidash-agent-update.path" // install.sh's root updater
	pendingStarts   = 3                                               // starts without connecting before a new binary is given up
)

// pendingFile marks a binary the agent changed in place that hasn't connected yet: each start counts itself in it, a
// connection removes it. A new version that crashes before it connects (started again by systemd) goes back to the
// kept binary on its third start, before it does anything else.
func pendingFile(exe string) string { return exe + ".pending" }

// startPending counts this start in exe's pending file, if there is one, and says whether an update is pending. On
// the pendingStarts-th start it swaps the kept binary back and runs it with run instead, saying why to the server.
func startPending(exe string, run func(exe string) error) bool {
	b, err := os.ReadFile(pendingFile(exe))
	if err != nil {
		return false
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if n++; n < pendingStarts {
		os.WriteFile(pendingFile(exe), []byte(strconv.Itoa(n)+"\n"), 0o644)
		return true
	}
	os.Remove(pendingFile(exe))
	log.Printf("version %s started %d times without connecting: going back to the binary it replaced", version, n)
	if err := swapKept(exe); err != nil {
		log.Printf("going back: %v", err)
		return false
	}
	os.Unsetenv(updateCheckEnv)
	os.Setenv(updateFailedEnv, fmt.Sprintf("version %s started %d times without connecting, so the agent went back to the binary it had", version, n))
	if err := run(exe); err != nil {
		log.Printf("running the binary it had: %v", err)
	}
	return false
}

// execAgent runs exe in this process's place, as the agent with the same arguments.
func execAgent(exe string) error {
	return syscall.Exec(exe, append([]string{exe}, os.Args[1:]...), os.Environ())
}

// reportUpdateFailed tells the server, once connected, why the version it offered was given up.
func (a *agent) reportUpdateFailed(why string) {
	for a.ctx.Err() == nil && !a.online.Load() {
		time.Sleep(time.Second)
	}
	t := a.target()
	report(a.ctx, t.client, t.url, a.token, why)
}

// updateAgent is the agent's answer to {"update": v}, and with kept (the sha256 of the binary it kept) to
// {"revert": v}: refused unless its local policy takes versions from the server; otherwise it changes its binary
// itself if it may write it, or wakes the root updater.
func (a *agent) updateAgent(v, kept string) (string, error) {
	p, err := loadPolicy(a.policy)
	if err != nil || !p.takesUpdates() {
		return "", refused(noUpdates)
	}
	if v == version {
		return "already at " + v, nil
	}
	t := a.target()
	if !strings.HasPrefix(t.url, "https://") {
		return "", refused("the agent reaches the server over plain HTTP, and updates come only over its HTTPS")
	}
	exe, err := ownBinary()
	if err != nil {
		return "", err
	}
	if syscall.Access(filepath.Dir(exe), 2) == nil { // W_OK: it runs as root, or from a folder of its own
		a.fleetMu.Lock()
		defer a.fleetMu.Unlock()
		ctx, cancel := context.WithTimeout(a.ctx, 10*time.Minute)
		defer cancel()
		if kept != "" {
			err = checkKept(ctx, exe, v, kept)
			if err == nil {
				err = swapKept(exe)
			}
		} else {
			off, ferr := getOffer(ctx, t.client, t.url, a.token)
			if err = ferr; err == nil && off.Version != v {
				err = fmt.Errorf("the server offers version %q, not %s", off.Version, v)
			}
			if err == nil {
				if rerr := p.checkRelease(off); rerr != nil {
					return "", refused(rerr.Error())
				}
				err = fetchRelease(ctx, t.client, t.url, a.token, off, exe+".new")
			}
			if err == nil {
				err = swapBinary(exe)
			}
		}
		if err != nil {
			return "", err
		}
		log.Printf("changing to version %s", v)
		os.Setenv(updateCheckEnv, exe+".old")                // the version it changes to goes back if it can't connect
		os.WriteFile(pendingFile(exe), []byte("0\n"), 0o644) // …or keeps crashing
		a.restartSoon()
		return "changing to version " + v, nil
	}
	if _, err := os.Stat(updaterUnit); err == nil && stateDir() != "" {
		// only wakes it: the root updater asks the server itself, so nothing this user writes reaches root
		if err := os.WriteFile(filepath.Join(stateDir(), "update-request"), []byte(v+"\n"), 0o644); err != nil {
			return "", err
		}
		return "the root updater takes it from here (its log on the agent: journalctl -u unidash-agent-update)", nil
	}
	return "", refused("the agent can't replace its own binary, and this machine has no root updater for it (install.sh sets one up)")
}

// watchUpdate runs in a version just updated to in place: if it hasn't connected within a minute, the old binary goes
// back and the agent restarts on it.
func (a *agent) watchUpdate(old string) {
	exe := strings.TrimSuffix(old, ".old")
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if a.online.Load() {
			os.Remove(pendingFile(exe))
			log.Printf("updated to version %s", version)
			return
		}
		if a.ctx.Err() != nil {
			return
		}
	}
	log.Printf("version %s didn't connect within a minute: going back to the other binary", version)
	os.Remove(pendingFile(exe))
	if err := swapKept(exe); err != nil {
		log.Printf("going back: %v", err)
		return
	}
	os.Setenv(updateFailedEnv, fmt.Sprintf("version %s didn't connect within a minute, so the agent went back to the binary it had", version))
	if a.restart != nil {
		a.restart()
	}
}

// ---- the root updater

// updateCmd is "unidash update", run as root by unidash-agent-update.service with root's agent.env.
func updateCmd(args []string) {
	fl := flag.NewFlagSet("update", flag.ExitOnError)
	policy := fl.String("policy", defaultPolicy, "local policy file")
	unit := fl.String("unit", "unidash-agent.service", "the agent's systemd service")
	fl.Parse(args)
	from, token := serverList(os.Getenv("UNIDASH_SERVER")), os.Getenv("UNIDASH_TOKEN")
	pins := strings.Split(os.Getenv("UNIDASH_PIN"), ",")
	if len(from) == 0 || token == "" {
		log.Fatal("UNIDASH_SERVER and UNIDASH_TOKEN aren't set (the service reads them from /etc/unidash/agent.env)")
	}
	exe, err := ownBinary()
	if err != nil {
		log.Fatal(err)
	}
	restart := func() error { return exec.Command("systemctl", "restart", *unit).Run() }
	var errs []string
	for i, base := range from {
		pin := strings.TrimSpace(pins[min(i, len(pins)-1)])
		if !strings.HasPrefix(base, "https://") {
			errs = append(errs, base+": updates come only over HTTPS; put the server's https:// address and pin in /etc/unidash/agent.env")
			continue
		}
		client := &http.Client{Timeout: 10 * time.Minute}
		if pin != "" {
			client.Transport = &http.Transport{TLSClientConfig: pinnedTLS(pin)}
		}
		if exec.Command("systemctl", "is-active", "--quiet", "unidash.service").Run() == nil {
			msg := "this machine runs the UniDash server too, which shares the binary: update both with the release bundle's install.sh"
			report(context.Background(), client, base, token, msg)
			log.Fatal(msg)
		}
		err := rootUpdate(context.Background(), *policy, exe, base, client, token, restart, time.Minute)
		if err == nil {
			return
		}
		errs = append(errs, base+": "+err.Error())
		var unreachable *offerError
		if !errors.As(err, &unreachable) {
			break // that server answered: the others would say the same
		}
	}
	log.Fatal(strings.Join(errs, "; "))
}

// offerError is a server that couldn't be asked, so the next address is tried.
type offerError struct{ error }

// rootUpdate changes the binary exe to the version the server at base offers, if the local policy takes it: a new
// one it fetches, or, rolling back, the one it kept. It restarts the agent and waits for it to connect at that
// version; failing that, the other binary goes back and the server hears why.
func rootUpdate(ctx context.Context, policy, exe, base string, client *http.Client, token string, restart func() error, wait time.Duration) error {
	p, err := loadPolicy(policy)
	if err != nil || !p.takesUpdates() {
		return errors.New(noUpdates)
	}
	off, err := getOffer(ctx, client, base, token)
	if err != nil {
		return &offerError{err}
	}
	if off.Version == "" || off.Version == version {
		log.Printf("nothing to do: version %s, and the server offers %q", version, off.Version)
		return nil
	}
	fail := func(err error) error {
		report(ctx, client, base, token, err.Error())
		return err
	}
	if off.Revert {
		if err := checkKept(ctx, exe, off.Version, off.SHA256); err != nil {
			return fail(err)
		}
		if err := swapKept(exe); err != nil {
			return fail(err)
		}
	} else {
		if err := p.checkRelease(off); err != nil {
			return fail(err)
		}
		if err := fetchRelease(ctx, client, base, token, off, exe+".new"); err != nil {
			return fail(err)
		}
		if err := swapBinary(exe); err != nil {
			return fail(err)
		}
	}
	log.Printf("changed %s from %s to %s; restarting the agent", exe, version, off.Version)
	if err := restart(); err == nil {
		for end := time.Now().Add(wait); time.Now().Before(end); {
			time.Sleep(min(2*time.Second, wait/10))
			if o, err := getOffer(ctx, client, base, token); err == nil && o.Connected == off.Version {
				log.Printf("the agent connected at version %s", off.Version)
				return nil
			}
		}
	}
	if err := swapKept(exe); err != nil {
		return fail(fmt.Errorf("version %s didn't connect, and going back failed: %v", off.Version, err))
	}
	restart()
	return fail(fmt.Errorf("version %s didn't connect within %s, so the agent went back to %s", off.Version, wait, version))
}

// report tells the server why the update failed.
func report(ctx context.Context, client *http.Client, base, token, msg string) {
	b, _ := json.Marshal(map[string]string{"error": msg})
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/api/agent/fleet/report", strings.NewReader(string(b)))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
	}
}
