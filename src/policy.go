package unidash

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
)

// The local policy lists the modules that root approved on this machine, with a hash of their
// files. Installing a module with "unidash module install" approves it; a module that isn't
// approved, or whose files changed since, doesn't run. Root owns the file, so neither the server
// nor a module can approve anything. Root may also trust publishers' keys (catalog.go): a module
// whose signature by one of them holds runs without its own approval. And it says whether the
// agent takes new versions of itself from the server (fleet.go).
const defaultPolicy = "/etc/unidash/policy.json"

type Policy struct {
	Enforce bool                `json:"enforce"`
	Modules map[string]Approval `json:"modules"`
	Trust   []TrustedKey        `json:"trust,omitempty"`
	// Updates: "signed", the agent updates itself to versions the server offers that a release key it trusts signed;
	// "server", to any the server offers; "" or "off", never.
	Updates string `json:"updates,omitempty"`
	// Downgrades lets a roll-out replace a module with an older version than the one running; off, only the agent's
	// own roll-back goes back.
	Downgrades bool `json:"downgrades,omitempty"`
}

// TrustedKey is a publisher whose signed modules run on this machine.
type TrustedKey struct {
	Publisher string `json:"publisher"`
	Key       string `json:"key"`                // base64 ed25519 public key
	Releases  bool   `json:"releases,omitempty"` // it signs agent versions ("updates": "signed"), not modules
}

// trusts says whether modules signed with key run here.
func (p *Policy) trusts(key string) bool {
	return slices.ContainsFunc(p.Trust, func(t TrustedKey) bool { return t.Key == key && !t.Releases })
}

// trustsReleases says whether agent versions signed with key may replace the agent here.
func (p *Policy) trustsReleases(key string) bool {
	return slices.ContainsFunc(p.Trust, func(t TrustedKey) bool { return t.Key == key && t.Releases })
}

// blocks says why the policy doesn't let m run, or "" if it does: a valid signature by a trusted key, or root's
// approval of its files as they are now.
func (p *Policy) blocks(m *Module) string {
	sig, serr := checkSig(m)
	if serr == nil && sig != nil && p.trusts(sig.Key) {
		return ""
	}
	ap, ok := p.Modules[m.ID]
	var herr error
	if ok {
		sum, err := moduleHash(m.Dir)
		if err == nil && sum == ap.SHA256 {
			return ""
		}
		herr = err
	}
	switch {
	case herr != nil:
		return "its files can't be checked against this machine's local policy (" + herr.Error() + "): reinstall it with unidash module install"
	case ok:
		return "its files changed since this machine's local policy approved them: reinstall it with unidash module install"
	case serr != nil && len(p.Trust) > 0:
		return "its signature doesn't hold (" + serr.Error() + "), and this machine's local policy didn't approve it"
	case sig != nil:
		return fmt.Sprintf("signed by %q with a key this machine's local policy doesn't trust: trust it with unidash policy trust, or install the module with unidash module install", sig.Publisher)
	}
	return "not approved by this machine's local policy: install it with unidash module install"
}

type Approval struct {
	Version      string   `json:"version,omitempty"`
	Capabilities []string `json:"capabilities"`
	SHA256       string   `json:"sha256"`
}

// loadPolicy reads the policy. A missing file means none is in use (a setup without the
// installer); an unreadable one blocks every module.
func loadPolicy(path string) (*Policy, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	p := &Policy{}
	if err == nil {
		err = json.Unmarshal(b, p)
	}
	if err != nil {
		return nil, fmt.Errorf("local policy %s: %w", path, err)
	}
	return p, nil
}

// applyPolicy blocks the modules the policy at path doesn't approve as they are now.
func applyPolicy(mods map[string]*Module, path string) {
	p, err := loadPolicy(path)
	switch {
	case err != nil:
		log.Print(err)
	case p == nil:
		log.Printf("no local policy at %s, so modules aren't checked", path)
		return
	case !p.Enforce:
		log.Printf("the local policy %s is turned off, so modules aren't checked", path)
		return
	}
	for _, m := range mods {
		why := "the local policy file can't be read"
		if err == nil {
			why = p.blocks(m)
		}
		if why != "" { // also for a module blocked already, say for a missing program, whose widget would still load
			m.Blocked, m.Widget, m.ElementsJS = why, false, false // nobody approved it, so browsers don't get its code either
		}
	}
}

// policySummary is what an agent says about its local policy on its agent feed, for the fleet page.
func policySummary(path string) map[string]any {
	p, err := loadPolicy(path)
	switch {
	case err != nil:
		return map[string]any{"file": true, "error": "can't be read"}
	case p == nil:
		return map[string]any{"file": false}
	}
	trust := []string{}
	for _, t := range p.Trust {
		trust = append(trust, t.Publisher+map[bool]string{true: " (agent versions)"}[t.Releases])
	}
	return map[string]any{"file": true, "enforce": p.Enforce, "trust": trust, "updates": cmp.Or(p.Updates, "off")}
}

// moduleHash hashes the names, kinds, execute bits and contents of every file in a module's folder. It fails on a
// symlink: the hash would pin only the link, not the file it points to, which someone else may change.
func moduleHash(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %v %d\n", rel, info.Mode().Type(), info.Mode().Perm()&0o111)
		switch {
		case !info.IsDir() && !info.Mode().IsRegular():
			return fmt.Errorf("%s isn't a plain file (a symlink?)", rel)
		case info.Mode().IsRegular():
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			fh := sha256.New()
			if _, err := io.Copy(fh, f); err != nil {
				return err
			}
			fmt.Fprintf(h, "%x\n", fh.Sum(nil))
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

// approve records m as it is now in the policy.
func (p *Policy) approve(m *Module) error {
	sum, err := moduleHash(m.Dir)
	if err != nil {
		return err
	}
	p.Modules[m.ID] = Approval{Version: m.Version, Capabilities: m.Capabilities, SHA256: sum}
	return nil
}

// readPolicyForUpdate loads the policy for changing it; a missing one starts out enforced.
func readPolicyForUpdate(path string) *Policy {
	p, err := loadPolicy(path)
	if err != nil {
		log.Fatal(err)
	}
	if p == nil {
		p = &Policy{Enforce: true}
	}
	if p.Modules == nil {
		p.Modules = map[string]Approval{}
	}
	return p
}

func savePolicy(path string, p *Policy) {
	b, _ := json.MarshalIndent(p, "", "  ")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := writeAtomic(path, append(b, '\n')); err != nil {
		log.Fatal(err)
	}
	os.Chmod(path, 0o644) // the services read it; only root writes it
}

// describe prints what a module needs, so whoever installs it knows what they approve.
func describe(w io.Writer, m *Module, old *Module) {
	fmt.Fprintf(w, "%s (%s) %s\n", m.Name, m.ID, m.Version)
	if old != nil {
		fmt.Fprintf(w, "  replaces version %s\n", old.Version)
	}
	if m.Description != "" {
		fmt.Fprintf(w, "  %s\n", m.Description)
	}
	if len(m.Runs) == 1 {
		fmt.Fprintf(w, "  runs on: the %s only\n", m.Runs[0])
	}
	for _, c := range m.Capabilities {
		info, _ := capabilityInfo(c)
		isNew := ""
		if old != nil && !slices.Contains(old.Capabilities, c) {
			isNew = "  NEW"
		}
		fmt.Fprintf(w, "  can: %-15s %-8s %s%s\n", c, info.Risk, info.Meaning, isNew)
	}
	if m.Widget { // capabilities don't limit a widget: it calls the API as whoever looks at it
		isNew := ""
		if old != nil && !old.Widget {
			isNew = "  NEW"
		}
		fmt.Fprintf(w, "  can: %-15s %-8s %s%s\n", "widget.js", "high", "runs its code in every viewer's browser, with their permissions", isNew)
	}
	if m.ElementsJS { // as widget.js: its elements' code runs in the browser of whoever looks at them
		isNew := ""
		if old != nil && !old.ElementsJS {
			isNew = "  NEW"
		}
		fmt.Fprintf(w, "  can: %-15s %-8s %s%s\n", "elements.js", "high", "runs its code in every viewer's browser, with their permissions", isNew)
	}
	if len(m.Requires) > 0 {
		missing := m.missing()
		var parts []string
		for _, r := range m.Requires {
			if slices.Contains(missing, r) {
				r += " (not installed)"
			}
			parts = append(parts, r)
		}
		fmt.Fprintf(w, "  needs: %s\n", strings.Join(parts, ", "))
	}
	if len(m.Depends) > 0 {
		fmt.Fprintf(w, "  needs modules: %s\n", strings.Join(m.Depends, ", "))
	}
}

// checkDepends fails if any of mods depends on a module that is neither installed nor among mods.
func checkDepends(mods []*Module, installed map[string]*Module) error {
	var errs []string
	for _, m := range mods {
		miss := m.absent(func(id string) bool {
			return installed[id] != nil || slices.ContainsFunc(mods, func(o *Module) bool { return o.ID == id })
		})
		if len(miss) > 0 {
			errs = append(errs, m.ID+" needs "+strings.Join(miss, ", "))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("missing modules: %s. Install them in the same command, or first", strings.Join(errs, "; "))
	}
	return nil
}

func ask(question string) bool {
	fmt.Printf("%s [y/N] ", question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "y")
}

// restartServices restarts whichever of the server and agent run here, so they load the change.
func restartServices() {
	if _, err := exec.LookPath("systemctl"); err != nil || os.Geteuid() != 0 {
		fmt.Println("Restart the UniDash server or agent on this machine to apply it.")
		return
	}
	for _, unit := range []string{"unidash.service", "unidash-agent.service"} {
		if exec.Command("systemctl", "is-active", "--quiet", unit).Run() != nil {
			continue // not installed or not running here
		}
		if out, err := exec.Command("systemctl", "restart", unit).CombinedOutput(); err != nil {
			fmt.Printf("Restarting %s failed: %v %s\n", unit, err, out)
		} else {
			fmt.Printf("Restarted %s.\n", unit)
		}
	}
}

// moduleCmd installs or updates modules: it shows what each needs, asks, copies it into the
// modules folder and approves it in the local policy.
func moduleCmd(args []string) {
	if len(args) > 0 && args[0] == "new" { // modnew.go
		moduleNewCmd(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "dev" { // moddev.go
		moduleDevCmd(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "check" { // modcheck.go
		moduleCheckCmd(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "test" { // modtest.go
		moduleTestCmd(args[1:])
		return
	}
	if len(args) == 0 || args[0] != "install" {
		usage()
	}
	fl := flag.NewFlagSet("module install", flag.ExitOnError)
	dir := fl.String("modules", "/usr/local/lib/unidash/modules", "modules directory")
	path := fl.String("policy", defaultPolicy, "local policy file")
	yes := fl.Bool("y", false, "don't ask")
	restart := fl.Bool("restart", true, "restart the services on this machine afterwards")
	fl.Parse(args[1:])
	if fl.NArg() == 0 {
		usage()
	}
	if err := installModules(*dir, *path, fl.Args(), *yes); err != nil {
		log.Fatal(err)
	}
	syncPrivileges(*dir, *path)
	if *restart {
		restartServices()
	}
}

// The service users get two privileges only while a module that runs on this machine needs them: the agent's sudo
// rule to shut down and restart it (a module with the power capability that runs on agents), and the systemd-journal
// group (a module that requires journalctl, for whichever of the server and agent it runs on). Modules a roll-out or
// a catalog installs later get them when root runs "unidash policy privileges".
const sudoRule = "/etc/sudoers.d/unidash-agent"

var serviceUsers = map[string]string{"server": "unidash", "agent": "unidash-agent"}

// neededPrivileges looks at root's modules folder dir and the installed folders of install.sh's layout, skipping
// modules the local policy blocks.
func neededPrivileges(dir, policy string, installed ...string) (power bool, journal map[string]bool) {
	journal = map[string]bool{}
	p, err := loadPolicy(policy)
	if err != nil {
		return false, journal
	}
	for _, d := range append([]string{dir}, installed...) {
		if _, err := os.Stat(d); err != nil {
			continue
		}
		for _, m := range loadModules(d) {
			if p != nil && p.Enforce && p.blocks(m) != "" {
				continue
			}
			for role := range serviceUsers {
				if len(m.Runs) == 0 || slices.Contains(m.Runs, role) {
					power = power || role == "agent" && slices.Contains(m.Capabilities, "power")
					journal[role] = journal[role] || slices.Contains(m.Requires, "journalctl")
				}
			}
		}
	}
	return power, journal
}

// syncPrivileges gives the service users the privileges installed modules need and takes away the rest. It does
// nothing unless run as root, and only touches the users install.sh made.
func syncPrivileges(dir, policy string) {
	if os.Geteuid() != 0 {
		return
	}
	power, journal := neededPrivileges(dir, policy, "/var/lib/unidash/installed", "/var/lib/unidash-agent/installed")
	if g, err := user.LookupGroup("systemd-journal"); err == nil {
		for role, name := range serviceUsers {
			u, err := user.Lookup(name)
			if err != nil {
				continue
			}
			ids, _ := u.GroupIds()
			switch in := slices.Contains(ids, g.Gid); {
			case journal[role] && !in:
				exec.Command("usermod", "-aG", g.Name, name).Run()
				fmt.Printf("%s may read the system journal now, for its modules.\n", name)
			case !journal[role] && in:
				exec.Command("gpasswd", "-d", name, g.Name).Run()
				fmt.Printf("%s no longer reads the system journal: no module of its needs it.\n", name)
			}
		}
	}
	_, serr := os.Stat(sudoRule)
	existed := serr == nil
	if _, err := user.Lookup(serviceUsers["agent"]); !power || err != nil {
		if existed && os.Remove(sudoRule) == nil {
			fmt.Println("Removed the agent's shutdown rule: no module of its has the power capability.")
		}
		return
	}
	sc, err := exec.LookPath("systemctl")
	if _, derr := os.Stat(filepath.Dir(sudoRule)); err != nil || derr != nil {
		fmt.Println("note: sudo or systemctl isn't installed, so the power module can't shut this machine down")
		return
	}
	rule := fmt.Sprintf("%s ALL=(root) NOPASSWD: %s poweroff, %s reboot\n", serviceUsers["agent"], sc, sc)
	if err := os.WriteFile(sudoRule, []byte(rule), 0o440); err != nil {
		fmt.Printf("warning: couldn't add the shutdown rule: %v\n", err)
		return
	}
	if _, err := exec.LookPath("visudo"); err == nil && exec.Command("visudo", "-cf", sudoRule).Run() != nil {
		os.Remove(sudoRule)
		fmt.Println("warning: couldn't add the shutdown rule, so the power module can't shut this machine down")
	} else if !existed {
		fmt.Println("Added the agent's shutdown rule (sudo systemctl poweroff and reboot), for its power module.")
	}
}

// installModules installs the modules in the folders srcs into dir. A module that depends on
// another one needs it installed already or among srcs; otherwise nothing is installed.
func installModules(dir, policy string, srcs []string, yes bool) error {
	installed := loadModules(dir)
	// Each module is copied first, into a folder only root may enter, then loaded, shown, approved and moved into
	// place from that copy: whoever can write the source can't swap its files after the question, and a symlink to
	// a file someone else may change can't be approved.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, ".install-") // not a module id, so loadModules skips it
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	var mods []*Module
	for _, src := range srcs {
		src = strings.TrimRight(src, "/")
		id := filepath.Base(src)
		if id == "agent" || !nameRe.MatchString(id) {
			return fmt.Errorf("%s: the folder name is the module's id: lowercase letters, digits and dashes, and not agent", src)
		}
		if err := copyPlain(src, filepath.Join(tmp, id)); err != nil {
			return fmt.Errorf("%s: %v", src, err)
		}
		m, err := loadModule(filepath.Join(tmp, id))
		if err != nil {
			return fmt.Errorf("%s: %v", src, err)
		}
		mods = append(mods, m)
	}
	if err := checkDepends(mods, installed); err != nil {
		return err
	}
	var chosen []*Module
	for _, m := range mods {
		describe(os.Stdout, m, installed[m.ID])
		if yes || ask("Install it?") {
			chosen = append(chosen, m)
		} else {
			fmt.Println("Skipped.")
		}
	}
	if err := checkDepends(chosen, installed); err != nil {
		return fmt.Errorf("nothing installed: %w", err) // a module skipped is needed by one chosen
	}
	p := readPolicyForUpdate(policy)
	for _, m := range chosen {
		dst := filepath.Join(dir, m.ID)
		os.RemoveAll(dst)
		if err := os.Rename(m.Dir, dst); err != nil {
			return err
		}
		m.Dir = dst
		if err := p.approve(m); err != nil {
			return err
		}
		savePolicy(policy, p) // after each, so a later failure doesn't leave an installed module blocked
		fmt.Printf("Installed %s.\n\n", m.ID)
	}
	return nil
}

// copyPlain copies the module folder src to dst through the fleet's tar (fleet.go), which takes only folders and
// plain files: a symlink inside is refused, a hard link copied as it is now.
func copyPlain(src, dst string) error {
	if s, err := filepath.EvalSymlinks(src); err == nil {
		src = s // the folder itself may be a link
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(writeModuleTar(pw, src)) }()
	err := untarModule(pr, dst)
	pr.Close() // stops the writer if untarModule ended early
	return err
}

// policyCmd: "update" approves every installed module as it is now, "on" and "off" turn checking on and off,
// "trust" and "untrust" a publisher's key, and "updates server|off" whether the agent takes versions from the server.
func policyCmd(args []string) {
	if len(args) == 0 {
		usage()
	}
	fl := flag.NewFlagSet("policy", flag.ExitOnError)
	dir := fl.String("modules", "/usr/local/lib/unidash/modules", "modules directory")
	path := fl.String("policy", defaultPolicy, "local policy file")
	yes := fl.Bool("y", false, "don't ask")
	restart := fl.Bool("restart", true, "restart the services on this machine afterwards")
	publisher := fl.String("publisher", "", "for trust: the publisher's name")
	releases := fl.Bool("releases", false, "for trust: the key signs agent versions, for \"updates\": \"signed\", not modules")
	fl.Parse(args[1:])
	p := readPolicyForUpdate(*path)
	switch args[0] {
	case "update":
		mods := loadModules(*dir)
		for _, id := range slices.Sorted(maps.Keys(mods)) {
			describe(os.Stdout, mods[id], nil)
		}
		if !*yes && !ask("Approve these modules on this machine?") {
			return
		}
		p.Modules = map[string]Approval{} // modules no longer installed drop out
		for _, m := range mods {
			if err := p.approve(m); err != nil {
				log.Fatal(err)
			}
		}
	case "on", "off":
		p.Enforce = args[0] == "on"
	case "trust", "untrust":
		if fl.NArg() != 1 {
			usage()
		}
		key := strings.TrimSpace(fl.Arg(0))
		if _, err := parseKey(key); err != nil {
			log.Fatal(err)
		}
		// untrust drops the key in both roles; trust replaces only the role it gives
		p.Trust = slices.DeleteFunc(p.Trust, func(t TrustedKey) bool { return t.Key == key && (args[0] == "untrust" || t.Releases == *releases) })
		if args[0] == "trust" {
			if *publisher == "" {
				log.Fatal("name the publisher with -publisher, as their catalog.json does")
			}
			if *releases {
				fmt.Printf("Agent versions signed by %s with this key may replace the agent on this machine, with \"updates\": \"signed\".\n", *publisher)
			} else {
				fmt.Printf("Modules signed by %s with this key will run on this machine without approving each one.\n", *publisher)
			}
			if !*yes && !ask("Trust this publisher?") {
				return
			}
			p.Trust = append(p.Trust, TrustedKey{Publisher: *publisher, Key: key, Releases: *releases})
		}
	case "updates":
		if fl.NArg() != 1 || !slices.Contains([]string{"signed", "server", "off"}, fl.Arg(0)) {
			usage()
		}
		p.Updates = fl.Arg(0)
		if p.Updates == "signed" && !slices.ContainsFunc(p.Trust, func(t TrustedKey) bool { return t.Releases }) {
			fmt.Println("No release key is trusted yet, so no version will be taken: add one with unidash policy trust -releases -publisher NAME KEY.")
		}
	case "downgrades":
		if fl.NArg() != 1 || fl.Arg(0) != "allow" && fl.Arg(0) != "refuse" {
			usage()
		}
		p.Downgrades = fl.Arg(0) == "allow"
	case "privileges":
		syncPrivileges(*dir, *path)
		return
	default:
		usage()
	}
	savePolicy(*path, p)
	fmt.Printf("Saved %s.\n", *path)
	syncPrivileges(*dir, *path) // what runs may have changed
	if *restart {
		restartServices()
	}
}
