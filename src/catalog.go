package unidash

// Module catalogs and signatures. A catalog is a git repository of modules with a catalog.json naming its publisher and
// public key; each module version carries module.sig, the publisher's ed25519 signature over its name, version and
// files. Machines trust publisher keys in their root-owned local policy (policy.go), never the place a module came
// from, so the transport can change (an HTTPS catalog, say) without touching signatures. The server clones and pulls
// catalogs with git into data/catalogs, lists their modules under Server settings → Modules, and installs one into
// data/installed, where the fleet (fleet.go) serves it to agents. See docs/catalog.md.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- signatures

const sigFile = "module.sig"

// moduleSig is module.sig: who signed, with which public key, and the signature over sigText.
type moduleSig struct {
	Publisher string `json:"publisher"`
	Key       string `json:"key"` // base64 ed25519 public key
	Sig       string `json:"sig"` // base64 ed25519 signature
}

// sigText is what a publisher signs: the module's id (its folder name), its version, and the sha256 and path of every
// file but module.sig, sorted by path. Only plain files count: a symlink or device can't be signed.
func sigText(m *Module) ([]byte, error) {
	var lines [][2]string
	err := filepath.WalkDir(m.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(m.Dir, path)
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir() || rel == sigFile:
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s isn't a plain file, so the module can't be signed", rel)
		case strings.ContainsAny(rel, "\n\r"):
			return fmt.Errorf("%q: a file name with a line break can't be signed", rel)
		}
		sum, err := fileSHA256(path)
		lines = append(lines, [2]string{rel, sum})
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(lines, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	var b bytes.Buffer
	fmt.Fprintf(&b, "unidash module signature v1\nname %s\nversion %s\n", m.ID, m.Version)
	for _, l := range lines {
		fmt.Fprintf(&b, "%s  %s\n", l[1], l[0])
	}
	return b.Bytes(), nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkSig checks m's module.sig: nil and no error when it has none, an error when it's there but doesn't hold
// (unreadable, or the files changed since it was made).
func checkSig(m *Module) (*moduleSig, error) {
	b, err := os.ReadFile(filepath.Join(m.Dir, sigFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	sig := &moduleSig{}
	if err == nil {
		err = json.Unmarshal(b, sig)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sigFile, err)
	}
	key, err := parseKey(sig.Key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sigFile, err)
	}
	raw, err := base64.StdEncoding.DecodeString(sig.Sig)
	if err != nil {
		return nil, fmt.Errorf("%s: bad signature: %w", sigFile, err)
	}
	text, err := sigText(m)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(key, text, raw) {
		return nil, errors.New("its files don't match its signature: they changed since it was signed")
	}
	sig.Publisher = clip(sig.Publisher, 100)
	return sig, nil
}

// parseKey reads a public key as catalog.json, module.sig and policies write it: base64 of its 32 bytes.
func parseKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("a publisher key is base64 of 32 bytes, as unidash catalog keygen prints it")
	}
	return b, nil
}

// signModule writes module.sig for m.
func signModule(m *Module, publisher string, priv ed25519.PrivateKey) error {
	text, err := sigText(m)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(moduleSig{publisher, base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)),
		base64.StdEncoding.EncodeToString(ed25519.Sign(priv, text))}, "", "  ")
	return os.WriteFile(filepath.Join(m.Dir, sigFile), append(b, '\n'), 0o644)
}

// readPrivateKey reads a key file unidash catalog keygen wrote: base64 of the 32-byte seed.
func readPrivateKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s isn't a key from unidash catalog keygen", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// catalogFile is a catalog's catalog.json.
type catalogFile struct {
	Publisher string `json:"publisher"`
	Key       string `json:"key"`               // base64 ed25519 public key
	Modules   string `json:"modules,omitempty"` // the folder with the module folders, relative; "" = the catalog's own
}

// readCatalog reads the catalog in dir: its catalog.json and its modules by id.
func readCatalog(dir string) (*catalogFile, map[string]*Module, error) {
	b, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	cf := &catalogFile{}
	if err == nil {
		err = json.Unmarshal(b, cf)
	}
	if err == nil && cf.Modules != "" && !filepath.IsLocal(cf.Modules) {
		err = errors.New("modules must be a folder inside the catalog")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("catalog.json: %w", err)
	}
	cf.Publisher = clip(cf.Publisher, 100)
	mods := map[string]*Module{}
	root := filepath.Join(dir, cf.Modules)
	entries, err := os.ReadDir(root)
	if err != nil {
		return cf, nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || !nameRe.MatchString(e.Name()) || e.Name() == "agent" {
			continue
		}
		if m, err := loadModule(filepath.Join(root, e.Name())); err == nil {
			mods[m.ID] = m
		}
	}
	return cf, mods, nil
}

// catalogCmd: "keygen" makes a publisher key, "sign" writes module.sig for modules.
func catalogCmd(args []string) {
	if len(args) == 0 {
		usage()
	}
	fl := flag.NewFlagSet("catalog "+args[0], flag.ExitOnError)
	switch args[0] {
	case "keygen":
		out := fl.String("out", "publisher.key", "where to write the private key")
		fl.Parse(args[1:])
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // never over an existing key
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed()))
		if err := f.Close(); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Wrote the private key to %s: keep it secret, and out of the catalog's repository.\n", *out)
		fmt.Printf("Public key, for catalog.json and machines' policies:\n%s\n", base64.StdEncoding.EncodeToString(pub))
	case "sign":
		keyFile := fl.String("key", "publisher.key", "the private key from unidash catalog keygen")
		publisher := fl.String("publisher", "", "the publisher's name (default: the catalog's catalog.json)")
		fl.Parse(args[1:])
		if fl.NArg() == 0 {
			usage()
		}
		priv, err := readPrivateKey(*keyFile)
		if err != nil {
			log.Fatal(err)
		}
		if err := signDirs(fl.Args(), *publisher, priv, os.Stdout); err != nil {
			log.Fatal(err)
		}
	case "sign-release": // build.sh: agent binaries, for machines whose policy says "updates": "signed" (selfupdate.go)
		keyFile := fl.String("key", "release.key", "the private key from unidash catalog keygen")
		publisher := fl.String("publisher", "UniDash", "the release signer's name")
		ver := fl.String("version", "", "the release's version, as the binaries print it")
		fl.Parse(args[1:])
		if fl.NArg() == 0 || *ver == "" {
			usage()
		}
		priv, err := readPrivateKey(*keyFile)
		if err != nil {
			log.Fatal(err)
		}
		for _, bin := range fl.Args() {
			if err := signRelease(bin, *ver, *publisher, priv); err != nil {
				log.Fatal(err)
			}
			fmt.Printf("Signed %s %s.\n", filepath.Base(bin), *ver)
		}
	default:
		usage()
	}
}

// signDirs signs each module folder in dirs, or every module of a catalog folder (one with catalog.json).
func signDirs(dirs []string, publisher string, priv ed25519.PrivateKey, w io.Writer) error {
	pub := base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	for _, dir := range dirs {
		dir = strings.TrimRight(dir, "/")
		var mods []*Module
		name := publisher
		if _, err := os.Stat(filepath.Join(dir, "catalog.json")); err == nil {
			cf, all, err := readCatalog(dir)
			if err != nil {
				return err
			}
			if cf.Key != pub {
				return fmt.Errorf("%s/catalog.json names another key than this one; put this public key in it: %s", dir, pub)
			}
			if name == "" {
				name = cf.Publisher
			}
			for _, id := range slices.Sorted(maps.Keys(all)) {
				mods = append(mods, all[id])
			}
		} else {
			m, err := loadModule(dir)
			if err != nil {
				return fmt.Errorf("%s: %v", dir, err)
			}
			mods = append(mods, m)
		}
		for _, m := range mods {
			if err := signModule(m, name, priv); err != nil {
				return fmt.Errorf("%s: %v", m.Dir, err)
			}
			fmt.Fprintf(w, "Signed %s %s.\n", m.ID, m.Version)
		}
	}
	return nil
}

// ---- catalogs on the server

// Catalog is one of Server settings → Modules → Catalogs, cloned into data/catalogs/<name>.
type Catalog struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"` // "" = the repository's default
	Key    string `json:"key,omitempty"`    // the publisher key its modules must be signed with; "" = catalog.json's
}

var (
	branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
	gitURLRe = regexp.MustCompile(`^((https?|ssh|git|file)://[^\s]+|[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\s]+)$`) // and scp-like user@host:path
)

func checkCatalogs(cs []Catalog) error {
	if len(cs) > 50 {
		return errors.New("at most 50 catalogs")
	}
	seen := map[string]bool{}
	for _, c := range cs {
		switch {
		case !nameRe.MatchString(c.Name) || seen[c.Name]:
			return fmt.Errorf("catalog %q: a name of lowercase letters, digits and dashes, used once", c.Name)
		case len(c.URL) > 500 || !gitURLRe.MatchString(c.URL):
			return fmt.Errorf("catalog %s: the URL is a git repository's: https://, ssh://, git://, file:// or user@host:path", c.Name)
		case c.Branch != "" && (!branchRe.MatchString(c.Branch) || strings.Contains(c.Branch, "..")):
			return fmt.Errorf("catalog %s: bad branch %q", c.Name, c.Branch)
		}
		if c.Key != "" {
			if _, err := parseKey(c.Key); err != nil {
				return fmt.Errorf("catalog %s: %w", c.Name, err)
			}
		}
		seen[c.Name] = true
	}
	return nil
}

// catalogRuntime is how each catalog's last pull went, and why this instance lacks a module that's installed; kept in
// memory.
type catalogRuntime struct {
	mu     sync.Mutex
	status map[string]*catalogStatus
	sync   map[string]string // module → why this instance hasn't the copy the state says is installed
	busy   sync.Mutex        // one pull at a time
	load   sync.Mutex        // one reload of the modules at a time
	once   sync.Once
	wake   chan struct{} // the state's installed modules changed
}

func (c *catalogRuntime) wakeCh() chan struct{} {
	c.once.Do(func() { c.wake = make(chan struct{}, 1) })
	return c.wake
}

// wakeCatalogs makes the catalog loop look at the installed modules now.
func (s *Server) wakeCatalogs() {
	select {
	case s.cat.wakeCh() <- struct{}{}:
	default:
	}
}

// InstalledModule is a module installed from a catalog on the server. Every instance of a cluster puts exactly this
// copy in its own installed folder (syncInstalled).
type InstalledModule struct {
	Catalog string `json:"catalog"`
	Version string `json:"version"`
	Sum     string `json:"sum"` // moduleSum: its id, version and every file
	By      string `json:"by,omitempty"`
	T       int64  `json:"t"`
	Removed bool   `json:"removed,omitempty"` // uninstalled: every instance takes its copy away
}

// moduleSum identifies a module's exact files, signed or not: the sha256 of its signed text. "" if it can't be signed.
func moduleSum(m *Module) string {
	t, err := sigText(m)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(t)
	return hex.EncodeToString(h[:])
}

type catalogStatus struct {
	Pulled int64  `json:"pulled"` // unix seconds of the last pull that worked
	Commit string `json:"commit"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) catalogDir(name string) string { return filepath.Join(s.st.dir, "catalogs", name) }
func (s *Server) installedDir() string          { return filepath.Join(s.st.dir, "installed") }

func gitInstalled() bool { _, err := exec.LookPath("git"); return err == nil }

// gitFetch makes dir the catalog's branch as it is now: a shallow fetch of only that commit, and no files besides its.
func gitFetch(ctx context.Context, c Catalog, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LANG=C")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", args[0], err, clip(strings.TrimSpace(string(out)), 500))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		os.RemoveAll(dir)
		if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
			return "", err
		}
		if _, err := git("init", "--quiet", dir); err != nil {
			return "", err
		}
	}
	ref := c.Branch
	if ref == "" {
		ref = "HEAD"
	}
	if _, err := git("-C", dir, "fetch", "--depth", "1", "--quiet", "--", c.URL, ref); err != nil {
		return "", err
	}
	if _, err := git("-C", dir, "reset", "--hard", "--quiet", "FETCH_HEAD"); err != nil {
		return "", err
	}
	if _, err := git("-C", dir, "clean", "-dfxq"); err != nil {
		return "", err
	}
	return git("-C", dir, "rev-parse", "HEAD")
}

// pullCatalogs fetches every catalog, or only the one named.
func (s *Server) pullCatalogs(only string) {
	if !gitInstalled() {
		return
	}
	var cs []Catalog
	s.st.view(func(st *State) { cs = slices.Clone(st.Catalogs) })
	s.cat.busy.Lock()
	defer s.cat.busy.Unlock()
	for _, c := range cs {
		if only != "" && c.Name != only {
			continue
		}
		commit, err := gitFetch(s.ctx, c, s.catalogDir(c.Name))
		s.cat.mu.Lock()
		if s.cat.status == nil {
			s.cat.status = map[string]*catalogStatus{}
		}
		st := s.cat.status[c.Name]
		if st == nil {
			st = &catalogStatus{}
			s.cat.status[c.Name] = st
		}
		if err != nil {
			st.Error = err.Error()
			log.Printf("catalog %s: %v", c.Name, err)
		} else {
			st.Pulled, st.Commit, st.Error = time.Now().Unix(), commit, ""
		}
		s.cat.mu.Unlock()
	}
}

// catalogLoop pulls the catalogs at start and every hour, and gives this instance the modules installed (on any
// instance of a cluster) whenever that changes, trying again every minute while one is missing.
func (s *Server) catalogLoop() {
	pull := time.Now()
	for {
		if !time.Now().Before(pull) {
			s.pullCatalogs("")
			pull = time.Now().Add(time.Hour)
		}
		wait := time.Until(pull)
		if !s.syncInstalled() {
			wait = min(wait, time.Minute)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(wait):
		case <-s.cat.wakeCh():
		}
	}
}

// syncInstalled gives this instance the copy of each module the state says is installed: from its own clone of the
// catalog, pulled if need be, else from another instance; either way only files with the state's sum. Its local
// policy still decides whether the module runs here. It says whether every one is here.
func (s *Server) syncInstalled() bool {
	var want map[string]*InstalledModule
	s.st.view(func(st *State) { want = maps.Clone(st.Installed) })
	var changed []string
	errs := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		w := want[id]
		if w.Removed {
			if _, err := os.Stat(filepath.Join(s.installedDir(), id)); err == nil {
				os.RemoveAll(filepath.Join(s.installedDir(), id))
				log.Printf("module %s: uninstalled here, as on the other instances", id)
				changed = append(changed, id)
			}
			continue
		}
		if m, err := loadModule(filepath.Join(s.installedDir(), id)); w.Sum == "" || err == nil && moduleSum(m) == w.Sum {
			continue
		}
		if err := s.fetchInstalled(id, w); err != nil {
			errs[id] = err.Error()
			log.Printf("module %s: can't install version %s here: %v", id, w.Version, err)
			continue
		}
		log.Printf("module %s: installed version %s here, as on the other instances", id, w.Version)
		changed = append(changed, id)
	}
	s.cat.mu.Lock()
	s.cat.sync = errs
	s.cat.mu.Unlock()
	if len(changed) > 0 {
		if why := s.reloadModules(changed...); why != "" {
			log.Printf("modules %v: restart the server to load them: %s", changed, why)
		}
	}
	return len(errs) == 0
}

// fetchInstalled puts the copy of module id that w names in the installed folder.
func (s *Server) fetchInstalled(id string, w *InstalledModule) error {
	find := func() *Module {
		if _, mods, err := readCatalog(s.catalogDir(w.Catalog)); err == nil && mods[id] != nil && moduleSum(mods[id]) == w.Sum {
			return mods[id]
		}
		return nil
	}
	m := find()
	if m == nil && gitInstalled() {
		s.pullCatalogs(w.Catalog)
		m = find()
	}
	if m != nil {
		return copyModule(m.Dir, filepath.Join(s.installedDir(), id))
	}
	resp, err := s.fromPeers(s.ctx, "/api/cluster/fleet/module/"+id+"?sum="+w.Sum)
	if err != nil {
		return fmt.Errorf("version %s is neither in catalog %s nor on another instance: %w", w.Version, w.Catalog, err)
	}
	defer resp.Body.Close()
	tmp := filepath.Join(s.installedDir(), ".peer")
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	if err := untarModule(resp.Body, filepath.Join(tmp, id)); err != nil {
		return err
	}
	got, err := loadModule(filepath.Join(tmp, id))
	switch {
	case err != nil:
		return err
	case moduleSum(got) != w.Sum:
		return errors.New("another instance's copy isn't the one installed")
	}
	return copyModule(got.Dir, filepath.Join(s.installedDir(), id))
}

// serverModules returns the modules on this server, whether or not they run here: root's folder, with the catalog's
// installed copies on top.
func (s *Server) serverModules() map[string]*Module {
	mods := map[string]*Module{}
	for _, dir := range []string{s.modDir, s.installedDir()} {
		if _, err := os.Stat(dir); dir != "" && err == nil {
			maps.Copy(mods, loadModules(dir))
		}
	}
	return mods
}

type catalogModule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Description  string   `json:"description,omitempty"`
	Capabilities []string `json:"capabilities"`
	Widget       bool     `json:"widget,omitempty"`     // has a widget.js, which runs in viewers' browsers whatever its capabilities
	ElementsJS   bool     `json:"elementsJS,omitempty"` // has an elements.js, which does too
	Runs         []string `json:"runs,omitempty"`
	Signature    string   `json:"signature"` // "valid", "unsigned", "wrong key" or "invalid"
	SigError     string   `json:"sigError,omitempty"`
	Signer       string   `json:"signer,omitempty"`    // module.sig's publisher
	Trusted      bool     `json:"trusted"`             // this server's policy trusts the signer's key
	Installed    string   `json:"installed"`           // the version on this server; "" = none
	Removable    bool     `json:"removable,omitempty"` // a catalog's copy is installed, which DELETE /api/modules/{id} takes away
	Update       bool     `json:"update"`              // the catalog's is newer
	Blocked      string   `json:"blocked,omitempty"`   // why this server's policy wouldn't run it, for modules that run here
	Sync         string   `json:"sync,omitempty"`      // why this instance hasn't the copy installed on the others
}

// listCatalogs: GET /api/catalogs, the catalogs with their modules.
func (s *Server) listCatalogs(w http.ResponseWriter, r *http.Request) {
	var cs []Catalog
	s.st.view(func(st *State) { cs = slices.Clone(st.Catalogs) })
	pol, perr := loadPolicy(s.policy)
	have := s.serverModules()
	type view struct {
		Catalog
		catalogStatus
		Publisher  string          `json:"publisher"`
		CatalogKey string          `json:"catalogKey"` // what catalog.json names
		Modules    []catalogModule `json:"modules"`
	}
	out := []view{}
	for _, c := range cs {
		v := view{Catalog: c, Modules: []catalogModule{}}
		s.cat.mu.Lock()
		if st := s.cat.status[c.Name]; st != nil {
			v.catalogStatus = *st
		}
		s.cat.mu.Unlock()
		v.URL = hideURLPassword(c.URL)
		if u, err := url.Parse(c.URL); err == nil && v.URL != c.URL { // git may quote the URL in its errors
			v.Error = strings.ReplaceAll(v.Error, c.URL, v.URL)
			if pw, _ := u.User.Password(); pw != "" {
				v.Error = strings.ReplaceAll(v.Error, pw, "xxxxx")
			}
		}
		cf, mods, err := readCatalog(s.catalogDir(c.Name))
		if err != nil {
			if v.Error == "" && v.Pulled != 0 {
				v.Error = err.Error()
			}
			out = append(out, v)
			continue
		}
		v.Publisher, v.CatalogKey = cf.Publisher, cf.Key
		want := cmp.Or(c.Key, cf.Key)
		for _, id := range slices.Sorted(maps.Keys(mods)) {
			m := mods[id]
			cm := catalogModule{ID: id, Name: m.Name, Version: m.Version, Description: m.Description, Capabilities: m.Capabilities, Widget: m.Widget, ElementsJS: m.ElementsJS, Runs: m.Runs}
			var sig *moduleSig
			var err error
			cm.Signature, sig, err = signature(m, want)
			if err != nil {
				cm.SigError = err.Error()
			}
			if sig != nil {
				cm.Signer = sig.Publisher
			}
			if sig != nil && pol != nil {
				cm.Trusted = pol.trusts(sig.Key)
			}
			if old := have[id]; old != nil {
				cm.Installed = old.Version
				cm.Update = newerVersion(m.Version, old.Version)
			}
			if _, err := os.Stat(filepath.Join(s.installedDir(), id)); err == nil {
				cm.Removable = true
			}
			s.cat.mu.Lock()
			cm.Sync = s.cat.sync[id]
			s.cat.mu.Unlock()
			if len(m.Runs) == 0 || slices.Contains(m.Runs, "server") {
				switch {
				case perr != nil:
					cm.Blocked = "the local policy file can't be read"
				case pol != nil && pol.Enforce:
					cm.Blocked = pol.blocks(m)
				}
			}
			v.Modules = append(v.Modules, cm)
		}
		out = append(out, v)
	}
	writeJSON(w, map[string]any{"git": gitInstalled(), "catalogs": out})
}

// signature says how module m's signature checks out against the publisher key want: "valid", "unsigned", "wrong key"
// (signed with another key) or "invalid" (its files changed since it was signed, with why).
func signature(m *Module, want string) (state string, sig *moduleSig, err error) {
	sig, err = checkSig(m)
	switch {
	case err != nil:
		return "invalid", nil, err
	case sig == nil:
		return "unsigned", nil, nil
	case sig.Key != want:
		return "wrong key", sig, nil
	}
	return "valid", sig, nil
}

// newerVersion says whether version a comes after b: dotted numbers compared as numbers, anything else as text.
func newerVersion(a, b string) bool {
	pa, pb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := range max(len(pa), len(pb)) {
		x, y := "0", "0"
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		switch {
		case ex == nil && ey == nil && nx != ny:
			return nx > ny
		case (ex != nil || ey != nil) && x != y:
			return x > y
		}
	}
	return false
}

// putCatalogs: PUT /api/catalogs replaces the list; catalogs taken out lose their clone.
func (s *Server) putCatalogs(w http.ResponseWriter, r *http.Request) {
	var in []Catalog
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkCatalogs(in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var old []Catalog
	err := s.st.update(func(st *State) error {
		for i := range in { // the list shows URLs without their passwords: the same one back keeps it
			if j := slices.IndexFunc(st.Catalogs, func(c Catalog) bool { return c.Name == in[i].Name }); j >= 0 {
				in[i].URL = keepURLPassword(in[i].URL, st.Catalogs[j].URL)
			}
		}
		old, st.Catalogs = st.Catalogs, in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	for _, c := range old {
		if i := slices.IndexFunc(in, func(n Catalog) bool { return n.Name == c.Name }); i < 0 || in[i].URL != c.URL {
			os.RemoveAll(s.catalogDir(c.Name)) // gone, or another repository under the same name
		}
	}
	go s.pullCatalogs("")
	w.WriteHeader(http.StatusNoContent)
}

// pullCatalog: POST /api/catalogs/{name}/pull fetches it now and answers once done.
func (s *Server) pullCatalog(w http.ResponseWriter, r *http.Request) {
	if !gitInstalled() {
		http.Error(w, "git isn't installed on the server", http.StatusConflict)
		return
	}
	s.pullCatalogs(r.PathValue("name"))
	s.cat.mu.Lock()
	st := s.cat.status[r.PathValue("name")]
	s.cat.mu.Unlock()
	if st == nil {
		http.NotFound(w, r)
		return
	}
	if st.Error != "" {
		http.Error(w, st.Error, http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// installFromCatalog: POST /api/catalogs/{name}/modules/{id}/install copies the catalog's module into data/installed,
// where the fleet serves it to agents, and records it in the state, so a cluster's other instances install the same
// copy. Whether it runs on this server stays this server's local policy's call. It's loaded and its sources restart
// without restarting the server, unless that can't be done safely; then the server restarts, and says why.
func (s *Server) installFromCatalog(w http.ResponseWriter, r *http.Request) {
	name, id := r.PathValue("name"), r.PathValue("id")
	cf, mods, err := readCatalog(s.catalogDir(name))
	if err != nil {
		http.Error(w, "catalog "+name+": "+err.Error(), http.StatusNotFound)
		return
	}
	m := mods[id]
	if m == nil {
		http.NotFound(w, r)
		return
	}
	var pinned string
	s.st.view(func(st *State) {
		if i := slices.IndexFunc(st.Catalogs, func(c Catalog) bool { return c.Name == name }); i >= 0 {
			pinned = st.Catalogs[i].Key
		}
	})
	if state, sig, err := signature(m, cmp.Or(pinned, cf.Key)); (state == "invalid" || state == "wrong key") && r.URL.Query().Get("anyway") != "1" {
		why := "its files changed since it was signed (" + fmt.Sprint(err) + ")"
		if sig != nil {
			why = "it's signed by " + sig.Publisher + " with another key than the catalog's"
		}
		http.Error(w, fmt.Sprintf("%s isn't installed: %s. Install it anyway only if you know why (anyway=1); that's recorded in the audit log", id, why), http.StatusConflict)
		return
	}
	sum := moduleSum(m)
	if sum == "" {
		http.Error(w, id+" has a file that isn't a plain file, so it can't be installed from a catalog", http.StatusBadRequest)
		return
	}
	if err := copyModule(m.Dir, filepath.Join(s.installedDir(), id)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	by, _ := s.who(r)
	err = s.st.update(func(st *State) error {
		if st.Installed == nil {
			st.Installed = map[string]*InstalledModule{}
		}
		st.Installed[id] = &InstalledModule{Catalog: name, Version: m.Version, Sum: sum, By: by, T: time.Now().Unix()}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.answerReload(w, map[string]any{"version": m.Version}, id)
}

// answerReload puts module id's copy on disk now to use, and answers with out, plus whether the server restarts to do
// that ("restarting") and why ("why"); then it restarts, if it must.
func (s *Server) answerReload(w http.ResponseWriter, out map[string]any, id string) {
	why := s.reloadModules(id)
	restart := why != "" && s.restart != nil
	out["restarting"], out["why"] = restart, why
	writeJSON(w, out)
	if restart {
		go func() {
			time.Sleep(500 * time.Millisecond) // the answer goes out first
			s.restart()
		}()
	}
}

// uninstallModule: DELETE /api/modules/{id} takes a catalog's installed copy off the server, and through the state off
// every instance of a cluster. What root put on the machine (its modules folder, approved in the local policy) stays:
// only root removes that, and if root's copy is all there is, the answer is 409 saying so. If root's copy is there
// too, it runs again and nothing else changes. Otherwise, while the server's sources use the module, agents run it
// (their feeds show its widget, which the server serves) or other modules depend on it, the answer is 409 naming them;
// with ?remove=1 those sources are removed too, and a roll-out uninstalls it from those agents. Dependent modules are
// never removed with it.
func (s *Server) uninstallModule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !nameRe.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	dir := filepath.Join(s.installedDir(), id)
	_, err := os.Stat(dir)
	installed := err == nil
	s.st.view(func(st *State) { installed = installed || st.Installed[id] != nil && !st.Installed[id].Removed })
	rootCopy := false
	if s.modDir != "" {
		_, err := loadModule(filepath.Join(s.modDir, id))
		rootCopy = err == nil
	}
	switch {
	case !installed && rootCopy:
		http.Error(w, "root installed module "+id+" on this machine, in "+s.modDir+" and its local policy (sudo unidash module install): only root can remove it, not the API", http.StatusConflict)
		return
	case !installed:
		http.Error(w, "module "+id+" isn't installed from a catalog here", http.StatusNotFound)
		return
	}
	var sources, agents, needs []string
	if !rootCopy {
		s.st.view(func(st *State) {
			for name, in := range st.Instances {
				if in.Module == id {
					sources = append(sources, name)
				}
			}
		})
		here := s.agentsHere(true)
		for name, a := range s.connectedAgents(r.Context()) {
			if l, ok := here[name]; ok {
				a = l
			}
			if a.Modules[id] != nil {
				agents = append(agents, name)
			}
		}
		for _, m := range s.serverModules() {
			if slices.Contains(m.Depends, id) {
				needs = append(needs, m.ID)
			}
		}
		slices.Sort(sources)
		slices.Sort(agents)
		slices.Sort(needs)
	}
	remove := r.URL.Query().Get("remove") == "1"
	var used []string
	if len(sources) > 0 {
		used = append(used, "the server's sources "+strings.Join(sources, ", ")+" use it")
	}
	if len(agents) > 0 {
		used = append(used, "agents "+strings.Join(agents, ", ")+" run it")
	}
	switch {
	case len(needs) > 0:
		http.Error(w, id+" isn't uninstalled: modules "+strings.Join(needs, ", ")+" depend on it; uninstall them first", http.StatusConflict)
		return
	case len(used) > 0 && !remove:
		http.Error(w, id+" isn't uninstalled: "+strings.Join(used, ", and ")+". Uninstall it with remove=1 to remove those sources too and uninstall it from those agents", http.StatusConflict)
		return
	}
	by, _ := s.who(r)
	var ro *Rollout
	if len(agents) > 0 {
		ro = &Rollout{ID: strings.ToLower(rand.Text()[:10]), Kind: "uninstall", Module: id, Target: strings.Join(agents, ", "), Agents: agents,
			First: len(agents), Stage: 2, State: "running", Started: time.Now().Unix(), By: by, Status: map[string]*RolloutAgent{}}
	}
	err = s.st.update(func(st *State) error {
		for _, name := range sources {
			if in := st.Instances[name]; in != nil {
				if err := in.locked(); err != nil {
					return err
				}
				bury(st, "server/"+name, in.Org) // orgs.go
				delete(st.Instances, name)
			}
		}
		if ro != nil {
			for _, o := range st.Rollouts {
				if o.active() && o.Module == id {
					return conflictError(fmt.Sprintf("roll-out %s of %s is still %s: finish, stop or roll it back first", o.ID, id, o.State))
				}
			}
			if st.Rollouts == nil {
				st.Rollouts = map[string]*Rollout{}
			}
			st.Rollouts[ro.ID] = ro
		}
		if st.Installed == nil {
			st.Installed = map[string]*InstalledModule{}
		}
		st.Installed[id] = &InstalledModule{Removed: true, By: by, T: time.Now().Unix()}
		return nil
	})
	if err != nil {
		if errors.As(err, new(conflictError)) {
			http.Error(w, err.Error(), http.StatusConflict)
		} else {
			httpError(w, err) // a provisioned source: 409 too
		}
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	for _, name := range sources {
		s.sourceGone(name)
	}
	out := map[string]any{"sources": append([]string{}, sources...), "rollout": "", "rootCopy": rootCopy}
	if ro != nil {
		out["rollout"] = ro.ID
		go s.fleetStep()
	}
	s.answerReload(w, out, id)
}

type conflictError string

func (e conflictError) Error() string { return string(e) }

// copyModule replaces dst with a copy of the module folder src, all at once.
func copyModule(src, dst string) error {
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".new")
	os.RemoveAll(tmp)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	if err := os.CopyFS(tmp, os.DirFS(src)); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("copying %s: %w", filepath.Base(src), err)
	}
	os.RemoveAll(dst)
	return os.Rename(tmp, dst)
}

// loadAll loads the modules from root's folder and, on top, the installed folder (from a catalog or the fleet;
// written by the service, not root). An installed copy replaces root's only if the local policy lets it run, so an
// update the policy refuses leaves the approved copy running. run is those for role; all is every one, also those
// that only run elsewhere (the server still serves their widgets).
func loadAll(dir, installed, role, policy string) (run, all map[string]*Module) {
	mods := map[string]*Module{}
	if dir != "" {
		mods = loadModules(dir)
	}
	if _, err := os.Stat(installed); installed != "" && err == nil {
		p, perr := loadPolicy(policy)
		for id, m := range loadModules(installed) {
			why := ""
			if perr != nil {
				why = "the local policy file can't be read"
			} else if p != nil && p.Enforce {
				why = p.blocks(m)
			}
			switch {
			case why == "":
				mods[id] = m
			case mods[id] != nil:
				log.Printf("module %s: keeping version %s, the installed %s can't run: %s", id, mods[id].Version, m.Version, why)
			default:
				m.Widget, m.ElementsJS = false, false // nobody approved it, so browsers don't get its code either
				mods[id] = m
			}
		}
	}
	applyPolicy(mods, policy)
	all = maps.Clone(mods)
	return onlyFor(mods, role), all
}

// modSet is the modules on this server: those that run here, and every one, also those only for agents.
type modSet struct{ run, all map[string]*Module }

// modules returns the modules that run on this server. Never change the map: reloadModules replaces it.
func (s *Server) modules() map[string]*Module { return s.mods.Load().run }
func (s *Server) mod(id string) *Module       { return s.modules()[id] }

// setModules puts a new set of modules to use; all nil means only run.
func (s *Server) setModules(run, all map[string]*Module) {
	if run == nil {
		run = map[string]*Module{}
	}
	if all == nil {
		all = run
	}
	s.mods.Store(&modSet{run, all})
}

// reloadModules loads the server's modules again and puts ids' new copies to use without a restart: their history
// tables and log streams are defined, as an agent's modules are when it connects, and their sources restart. Others
// keep running as they are. It says why the server must restart instead, if it must.
func (s *Server) reloadModules(ids ...string) string {
	s.cat.load.Lock()
	defer s.cat.load.Unlock()
	run, all := loadAll(s.modDir, s.installedDir(), "server", s.policy)
	return s.useModules(run, all, ids...)
}

// useModules is reloadModules for a set already loaded (module dev's, moddev.go). The caller holds s.cat.load.
func (s *Server) useModules(run, all map[string]*Module, ids ...string) string {
	for _, id := range ids {
		if m, db := run[id], s.hub.db.Load(); m != nil && db != nil {
			if err := db.define(id, &m.Manifest); err != nil {
				return "its history table can't change while the server runs (" + err.Error() + ")"
			}
		}
	}
	s.setModules(run, all)
	for _, id := range ids {
		m := run[id]
		if m == nil {
			continue // not for the server, or not on it
		}
		if ls := s.hub.logs.Load(); ls != nil {
			ls.define(id, &m.Manifest)
		}
		insts := map[string]*Instance{}
		s.st.view(func(st *State) {
			for name, in := range st.Instances {
				if in.Module == id {
					insts[name] = in
				}
			}
		})
		for name, in := range insts {
			s.restartSource(name, in)
		}
	}
	return ""
}

// restartSource stops a source, waits for its script to end, and starts it with its module as loaded now.
func (s *Server) restartSource(name string, inst *Instance) {
	s.mu.Lock()
	old := s.runners[name]
	s.mu.Unlock()
	s.stopRunner(name)
	if old != nil {
		select {
		case <-old.done:
		case <-time.After(10 * time.Second):
		}
	}
	s.startRunner(name, inst)
}

func (s *Server) catalogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/catalogs", s.serverAdmin(s.listCatalogs))
	mux.HandleFunc("PUT /api/catalogs", s.serverAdmin(s.putCatalogs))
	mux.HandleFunc("POST /api/catalogs/{name}/pull", s.serverAdmin(s.pullCatalog))
	mux.HandleFunc("POST /api/catalogs/{name}/modules/{id}/install", s.serverAdmin(s.installFromCatalog))
	mux.HandleFunc("DELETE /api/modules/{id}", s.serverAdmin(s.uninstallModule))
}
