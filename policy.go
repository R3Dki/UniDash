package main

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
	Updates string              `json:"updates,omitempty"` // "server": the agent updates itself to versions the server offers; "" or "off": never
}

// TrustedKey is a publisher whose signed modules run on this machine.
type TrustedKey struct {
	Publisher string `json:"publisher"`
	Key       string `json:"key"` // base64 ed25519 public key
}

func (p *Policy) trusts(key string) bool {
	return slices.ContainsFunc(p.Trust, func(t TrustedKey) bool { return t.Key == key })
}

// blocks says why the policy doesn't let m run, or "" if it does: a valid signature by a trusted key, or root's
// approval of its files as they are now.
func (p *Policy) blocks(m *Module) string {
	sig, serr := checkSig(m)
	if serr == nil && sig != nil && p.trusts(sig.Key) {
		return ""
	}
	ap, ok := p.Modules[m.ID]
	if ok {
		if sum, err := moduleHash(m.Dir); err == nil && sum == ap.SHA256 {
			return ""
		}
	}
	switch {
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
		if m.Blocked != "" {
			continue
		}
		if err != nil {
			m.Blocked = "the local policy file can't be read"
			continue
		}
		m.Blocked = p.blocks(m)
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
		trust = append(trust, t.Publisher)
	}
	return map[string]any{"file": true, "enforce": p.Enforce, "trust": trust, "updates": cmp.Or(p.Updates, "off")}
}

// moduleHash hashes the names, kinds, execute bits and contents of every file in a module's folder.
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
		case info.Mode().Type() == fs.ModeSymlink:
			target, err := os.Readlink(path)
			fmt.Fprintf(h, "%q\n", target)
			return err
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
	if *restart {
		restartServices()
	}
}

// installModules installs the modules in the folders srcs into dir. A module that depends on
// another one needs it installed already or among srcs; otherwise nothing is installed.
func installModules(dir, policy string, srcs []string, yes bool) error {
	installed := loadModules(dir)
	var mods []*Module
	for _, src := range srcs {
		src = strings.TrimRight(src, "/")
		m, err := loadModule(src)
		if err != nil {
			return fmt.Errorf("%s: %v", src, err)
		}
		if m.ID == "agent" || !nameRe.MatchString(m.ID) {
			return fmt.Errorf("%s: the folder name is the module's id: lowercase letters, digits and dashes, and not agent", src)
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
		src, dst := m.Dir, filepath.Join(dir, m.ID)
		tmp := dst + ".new"
		os.RemoveAll(tmp)
		if err := os.CopyFS(tmp, os.DirFS(src)); err != nil {
			os.RemoveAll(tmp)
			return fmt.Errorf("copying %s: %v", src, err)
		}
		os.RemoveAll(dst)
		if err := os.Rename(tmp, dst); err != nil {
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
		p.Trust = slices.DeleteFunc(p.Trust, func(t TrustedKey) bool { return t.Key == key })
		if args[0] == "trust" {
			if *publisher == "" {
				log.Fatal("name the publisher with -publisher, as their catalog.json does")
			}
			fmt.Printf("Modules signed by %s with this key will run on this machine without approving each one.\n", *publisher)
			if !*yes && !ask("Trust this publisher?") {
				return
			}
			p.Trust = append(p.Trust, TrustedKey{Publisher: *publisher, Key: key})
		}
	case "updates":
		if fl.NArg() != 1 || fl.Arg(0) != "server" && fl.Arg(0) != "off" {
			usage()
		}
		p.Updates = fl.Arg(0)
	default:
		usage()
	}
	savePolicy(*path, p)
	fmt.Printf("Saved %s.\n", *path)
	if *restart {
		restartServices()
	}
}
