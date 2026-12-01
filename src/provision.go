package unidash

// Provisioning: dashboards, server sources (which includes notification channels and scheduler rules, being
// sources of the notify and scheduler modules) and recording rules from files in a folder, for Ansible, NixOS,
// Docker and Kubernetes; users, groups, organizations, agents, on-call schedules and escalation chains, SLOs and the server settings in provision_server.go. The folder is read at start and checked every provisionEvery; a file that changed
// is read again. What its files define is added, changed or removed; what was made in the UI is left alone.
// Provisioned items are read-only in the UI unless their file says "editable". See docs/provisioning.md.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultProvision = "/etc/unidash/provisioning"
	provisionEvery   = 15 * time.Second
)

// provKinds are the provisioning folder's subfolders, in the order they're read: a file may name what a file of
// an earlier kind adds in the same pass, like a dashboard its organization.
var provKinds = []string{"orgs", "groups", "users", "agents", "dashboards", "sources", "recording", "schedules", "chains", "slos", "reports", "slos", "settings"}

// Prov marks an item that comes from a provisioning file.
type Prov struct {
	Provisioned string `json:"provisioned,omitempty"` // the file, like "dashboards/home.json"
	Editable    bool   `json:"editable,omitempty"`    // the UI may change it anyway, until its file is read again
}

// locked says why the UI may not change or delete the item, or nil if it may.
func (p Prov) locked() error {
	if p.Provisioned == "" || p.Editable {
		return nil
	}
	return provisionedError(p.Provisioned)
}

// provisionedError is the API's answer (409) to changing a provisioned item.
type provisionedError string

func (e provisionedError) Error() string {
	return "provisioned from " + string(e) + ": change the file instead"
}

// provDashboard is an item of a dashboards file: the export format (dashio.go) with what provisioning adds.
type provDashboard struct {
	dashboardFile
	Slug         string `json:"slug"` // "" = from the name
	Public       bool   `json:"public"`
	OpenControls bool   `json:"openControls"`
	Editable     bool   `json:"editable"`
	Org          int    `json:"org"` // its organization (orgs.go); 0 = 1
}

// provSource is an item of a sources file.
type provSource struct {
	Name     string            `json:"name"`
	Module   string            `json:"module"`
	Settings map[string]string `json:"settings"` // may use ${ENV_NAME} and $__file{/path}
	RunAs    string            `json:"runAs"`
	Editable bool              `json:"editable"`
	Org      int               `json:"org"`      // its organization (orgs.go); 0 = 1
	Internal bool              `json:"internal"` // an organization's source may reach internal addresses (Instance.Internal)
}

// provFile is what one file gave, last time it was read without errors.
type provFile struct {
	stamp      string   // mtimes and sizes of the file and the secret files it read
	deps       []string // the secret files ($__file{...}) it read
	failed     bool     // not read without errors since the server started: what the state has from it stays
	bad        bool     // its last read failed: tried again when an earlier file changes, which may add what it names
	dashboards []provDash
	sources    map[string]*Instance
	rules      []RecordingRule
	orgs       map[string]*Org // by id, as in the state; provision_server.go
	groups     map[string]*Group
	users      map[string]*User
	agents     map[string]*AgentInfo
	settings   map[string]provSetting
	slos       map[string]*SLO
	schedules  map[string]*OnCallSchedule // oncall.go
	chains     map[string]*Chain
	reports    map[string]*Report // reports.go
}

type provDash struct {
	d  *Dashboard
	bg []byte // its background, if the file has one
}

type provisioner struct {
	dir     string
	del     bool                 // items gone from the files are deleted, not only unmarked (-provision-delete-removed)
	files   map[string]*provFile // by path in dir, like "sources/alerts.json"
	pending []*Dashboard         // replaced before the log database opened, to keep as versions once it is
	dirErr  string               // the folder's last error, logged once
	prev    map[string]*provFile // this pass's files as they were before it read them, to go back to
	hashes  map[string]string    // passwords' hashes by sha256 of user and password, so a reload needn't hash again
	mu      sync.Mutex           // one pass at a time: the ticker's, or reapply's after a restore
	force   bool                 // the next pass reads and applies every file, as if each had changed
}

// provisionDir is the folder to read: the flag's, else the default one if it exists, else none.
func provisionDir(flag string) string {
	if flag != "" {
		return flag
	}
	if fi, err := os.Stat(defaultProvision); err == nil && fi.IsDir() {
		return defaultProvision
	}
	return ""
}

// startProvisioning reads the folder once now, before start, so a fresh install gets its dashboards and not
// the default one and start runs its sources; then again every provisionEvery.
func (s *Server) startProvisioning(dir string, del bool) {
	if dir == "" {
		return
	}
	log.Printf("provisioning from %s", dir)
	p := &provisioner{dir: dir, del: del, files: map[string]*provFile{}}
	p.pass(s, false)
	s.reprovision = func() { p.reapply(s) }
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		tick := time.NewTicker(provisionEvery)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
			}
			p.mu.Lock()
			p.pass(s, true)
			p.mu.Unlock()
		}
	}()
}

// reapply reads and applies every file again, as if each had changed (a bad one: its last good version), so after
// a backup's settings are restored provisioned items are as the files say again.
func (p *provisioner) reapply(s *Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.force = true
	p.pass(s, true)
}

// pass reads the files that changed since the last pass and applies them. run starts and restarts sources;
// before start it's false, as start runs them all.
func (p *provisioner) pass(s *Server, run bool) {
	if s.hub.db.Load() != nil {
		for _, d := range p.pending {
			s.keepVersion(d)
		}
		p.pending = nil
	}
	if _, err := os.ReadDir(p.dir); err != nil {
		// Without the folder nothing can be told apart from removed, so nothing is changed.
		if err.Error() != p.dirErr {
			log.Printf("provisioning: %v; nothing changes until it can be read", err)
			p.dirErr = err.Error()
		}
		return
	}
	p.dirErr = ""
	p.prev = map[string]*provFile{}
	changed, present := map[string]bool{}, map[string]bool{}
	for _, kind := range provKinds {
		entries, err := os.ReadDir(filepath.Join(p.dir, kind))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("provisioning: %v", err)
			return
		}
		for _, e := range entries {
			name, rel, full := e.Name(), kind+"/"+e.Name(), filepath.Join(p.dir, kind, e.Name())
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
				continue // also Kubernetes' ..data folders
			}
			// Stat follows ConfigMaps' symlinks. A file it can't read (no permission) is a bad file, not a removed one.
			if fi, err := os.Stat(full); errors.Is(err, fs.ErrNotExist) || err == nil && !fi.Mode().IsRegular() {
				continue
			}
			present[rel] = true
			old := p.files[rel]
			if old != nil && !p.force && old.stamp == stamp(append([]string{full}, old.deps...)...) && !(old.bad && len(changed) > 0) {
				continue
			}
			p.prev[rel] = old
			f, err := s.readProvFile(p, kind, rel, full)
			if err != nil {
				log.Printf("provisioning %s: %v; its last good version stays", rel, err)
				// What it gave stays; the new stamp keeps the error from being logged every pass.
				keep := provFile{failed: true}
				if old != nil {
					keep = *old
				}
				keep.stamp, keep.deps, keep.bad = f.stamp, f.deps, true
				p.files[rel] = &keep
				continue
			}
			p.files[rel] = f
			changed[rel] = true
		}
	}
	for rel := range p.files {
		if !present[rel] {
			delete(p.files, rel)
			changed[rel] = true
		}
		if p.force {
			changed[rel] = true
		}
	}
	p.force = false
	if len(changed) > 0 {
		s.applyProvisioning(p, changed, run)
	}
}

// held says whether a file is there but hasn't been read without errors yet, so its items in the state stay.
func (p *provisioner) held(rel string) bool {
	f := p.files[rel]
	return f != nil && f.failed
}

// stamp sums up files' mtimes and sizes, to notice a change without reading them.
func stamp(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%d %d;", fi.ModTime().UnixNano(), fi.Size())
		} else {
			b.WriteString("-;")
		}
	}
	return b.String()
}

// readProvFile reads and checks one file: one item (a JSON object) or a list of them.
func (s *Server) readProvFile(p *provisioner, kind, rel, full string) (f *provFile, err error) {
	f = &provFile{stamp: stamp(full), sources: map[string]*Instance{}, orgs: map[string]*Org{}, groups: map[string]*Group{},
		users: map[string]*User{}, agents: map[string]*AgentInfo{}, settings: map[string]provSetting{}, slos: map[string]*SLO{}, schedules: map[string]*OnCallSchedule{},
		chains: map[string]*Chain{}, reports: map[string]*Report{}}
	defer func() { f.stamp += stamp(f.deps...) }()
	b, err := os.ReadFile(full)
	if err != nil {
		return f, err
	}
	b = bytes.TrimSpace(b)
	raws := []json.RawMessage{b}
	if len(b) > 0 && b[0] == '[' {
		if err := json.Unmarshal(b, &raws); err != nil {
			return f, err
		}
	}
	for i, raw := range raws {
		if err := s.provItem(p, kind, rel, raw, f); err != nil {
			return f, fmt.Errorf("item %d: %w", i+1, err)
		}
	}
	if kind == "recording" {
		return f, checkRecording(f.rules)
	}
	return f, nil
}

func (s *Server) provItem(p *provisioner, kind, rel string, raw []byte, f *provFile) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelt key would otherwise be dropped without a word
	switch kind {
	case "dashboards":
		var x provDashboard
		if err := dec.Decode(&x); err != nil {
			return err
		}
		libs, err := s.libraryLinks(x.Widgets, orgID(x.Org)) // before dashboard(), which checks their feeds and drops links
		if err != nil {
			return fmt.Errorf("dashboard %q: %w", x.Name, err)
		}
		d, bg, err := x.dashboard()
		if err != nil {
			return err
		}
		for i, id := range libs {
			d.Widgets[i].Lib = id
		}
		if d.Slug = x.Slug; d.Slug == "" {
			d.Slug = slugify(d.Name)
		}
		if slugify(d.Slug) != d.Slug {
			return fmt.Errorf("slug %q: use lowercase letters, digits and dashes", d.Slug)
		}
		if !p.orgKnown(s, x.Org) {
			return fmt.Errorf("dashboard %s: there's no organization %d", d.Slug, x.Org)
		}
		d.Public, d.OpenControls, d.SavedBy, d.Prov, d.Org = x.Public, x.OpenControls, "provisioning", Prov{rel, x.Editable}, orgTag(x.Org)
		f.dashboards = append(f.dashboards, provDash{d, bg})
	case "sources":
		var x provSource
		if err := dec.Decode(&x); err != nil {
			return err
		}
		m := s.mod(x.Module)
		switch {
		case !nameRe.MatchString(x.Name) || builtinModules[x.Name] != nil:
			return fmt.Errorf("source %q: use lowercase letters, digits and dashes for the name (not unidash, push or recorded)", x.Name)
		case m == nil:
			return fmt.Errorf("source %s: module %q isn't installed", x.Name, x.Module)
		case f.sources[x.Name] != nil:
			return fmt.Errorf("source %s is in the file twice", x.Name)
		case x.RunAs != "" && !p.userKnown(s, x.RunAs):
			return fmt.Errorf("source %s: runs as %q, who isn't a user", x.Name, x.RunAs)
		case !p.orgKnown(s, x.Org):
			return fmt.Errorf("source %s: there's no organization %d", x.Name, x.Org)
		}
		for k, v := range x.Settings {
			var err error
			if x.Settings[k], err = expandSecrets(v, p.dir, &f.deps); err != nil {
				return fmt.Errorf("source %s, setting %s: %w", x.Name, k, err)
			}
		}
		set, err := checkSettings(&m.Manifest, x.Settings, movedOf(&m.Manifest, x.Settings), "server") // the module moves a list given the old way
		if err != nil {
			return fmt.Errorf("source %s: %w", x.Name, err)
		}
		f.sources[x.Name] = &Instance{Module: x.Module, Settings: set, RunAs: x.RunAs, Prov: Prov{rel, x.Editable}, Org: orgTag(x.Org), Internal: x.Internal}
	case "recording":
		var r RecordingRule
		if err := dec.Decode(&r); err != nil {
			return err
		}
		if !p.orgKnown(s, r.Org) {
			return fmt.Errorf("recording rule %s: there's no organization %d", r.Name, r.Org)
		}
		r.Provisioned, r.Org = rel, orgTag(r.Org)
		f.rules = append(f.rules, r)
	default:
		return s.provServerItem(p, kind, rel, raw, f) // provision_server.go
	}
	return nil
}

var secretRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$__file\{([^}]+)\}`)

// expandSecrets replaces ${ENV_NAME} with the environment variable and $__file{/path} with the file's content
// (trimmed; a relative path is in the provisioning folder), so secrets needn't be in the files.
func expandSecrets(v, dir string, deps *[]string) (string, error) {
	var err error
	out := secretRef.ReplaceAllStringFunc(v, func(m string) string {
		sub := secretRef.FindStringSubmatch(m)
		if sub[1] != "" {
			val, ok := os.LookupEnv(sub[1])
			if !ok && err == nil {
				err = fmt.Errorf("the environment variable %s isn't set", sub[1])
			}
			return val
		}
		path := sub[2]
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		*deps = append(*deps, path)
		b, e := os.ReadFile(path)
		if e != nil && err == nil {
			err = e
		}
		return strings.TrimSpace(string(b))
	})
	return out, err
}

// claim adds x to want under key unless an earlier file has it: the first file by path wins.
func claim[T any](want map[string]T, owner map[string]string, key string, x T, rel, what string, loud bool) {
	if o, dup := owner[key]; dup {
		if loud {
			log.Printf("provisioning %s: %s %s is already in %s; this one is skipped", rel, what, key, o)
		}
		return
	}
	owner[key], want[key] = rel, x
}

type provNote struct{ what, target string }

// applyProvisioning brings the state in line with the files. An item whose file didn't change is left as it
// is, so changes to an editable one last until its file changes. Items made in the UI are left alone, unless
// a file has one of the same name: then the file's takes it over (a dashboard's UI version is kept as a version).
func (s *Server) applyProvisioning(p *provisioner, changed map[string]bool, run bool) {
	wantD, wantS, wantR := map[string]provDash{}, map[string]*Instance{}, map[string]RecordingRule{}
	ownD, ownS, ownR := map[string]string{}, map[string]string{}, map[string]string{}
	var ruleOrder []string
	for _, rel := range slices.Sorted(maps.Keys(p.files)) {
		f := p.files[rel]
		for _, x := range f.dashboards {
			claim(wantD, ownD, x.d.Slug, x, rel, "dashboard", changed[rel])
		}
		for _, name := range slices.Sorted(maps.Keys(f.sources)) {
			claim(wantS, ownS, name, f.sources[name], rel, "source", changed[rel])
		}
		for _, r := range f.rules {
			if _, dup := ownR[r.Name]; !dup {
				ruleOrder = append(ruleOrder, r.Name)
			}
			claim(wantR, ownR, r.Name, r, rel, "recording rule", changed[rel])
		}
	}

	srv := p.wantServer(changed) // provision_server.go
	var notes []provNote
	var kept []*Dashboard
	var dropped, reloaded, gone []string
	start := map[string]*Instance{}
	now := time.Now().Unix()
	err := s.st.update(func(st *State) error {
		note := func(target, format string, a ...any) {
			notes = append(notes, provNote{fmt.Sprintf(format, a...), target})
		}
		s.putServer(st, p, srv, changed, note) // first: what follows may be in an organization it adds

		for slug, d := range st.Dashboards {
			if _, want := wantD[slug]; want || d.Provisioned == "" || p.held(d.Provisioned) {
				continue
			}
			if p.del {
				delete(st.Dashboards, slug)
				forgetDashboard(st, slug)
				dropped = append(dropped, slug)
				note("dashboard:"+slug, "Removed dashboard %s, gone from %s", slug, d.Provisioned)
			} else {
				nd := *d
				nd.Prov = Prov{}
				st.Dashboards[slug] = &nd
				note("dashboard:"+slug, "Dashboard %s is gone from %s; it stays, made editable", slug, d.Provisioned)
			}
		}
		for slug, x := range wantD {
			old := st.Dashboards[slug]
			if old != nil && old.Provisioned == x.d.Provisioned && !changed[x.d.Provisioned] {
				continue
			}
			nd := *x.d
			nd.Saved = now
			path := s.backgroundPath(slug)
			var oldBG []byte
			if old != nil && old.Background != "" {
				oldBG, _ = os.ReadFile(path)
			}
			if old != nil && sameDashboard(old, &nd) && bytes.Equal(oldBG, x.bg) {
				continue
			}
			if x.bg != nil {
				if err := s.st.putFile("backgrounds/"+slug, x.bg); err != nil {
					log.Printf("provisioning %s: dashboard %s: %v", x.d.Provisioned, slug, err)
					continue
				}
			} else if oldBG != nil {
				s.st.putFile("backgrounds/"+slug, nil)
			}
			st.Dashboards[slug] = &nd
			reloaded = append(reloaded, slug)
			switch {
			case old == nil:
				note("dashboard:"+slug, "Added dashboard %s from %s", slug, nd.Provisioned)
			case old.Provisioned == "":
				kept = append(kept, old)
				note("dashboard:"+slug, "Dashboard %s, made in the UI, is now provisioned from %s", slug, nd.Provisioned)
			default:
				kept = append(kept, old)
				note("dashboard:"+slug, "Changed dashboard %s from %s", slug, nd.Provisioned)
			}
		}

		for name, in := range st.Instances {
			if wantS[name] != nil || in.Provisioned == "" || p.held(in.Provisioned) {
				continue
			}
			if p.del {
				bury(st, "server/"+name, in.Org) // orgs.go
				delete(st.Instances, name)
				gone = append(gone, name)
				note("source:"+name, "Removed source %s, gone from %s", name, in.Provisioned)
			} else {
				ni := *in
				ni.Prov = Prov{}
				st.Instances[name] = &ni
				note("source:"+name, "Source %s is gone from %s; it stays, made editable", name, in.Provisioned)
			}
		}
		for name, x := range wantS {
			old := st.Instances[name]
			if old != nil && old.Provisioned == x.Provisioned && !changed[x.Provisioned] {
				continue
			}
			same := old != nil && old.Module == x.Module && old.RunAs == x.RunAs && maps.Equal(old.Settings, x.Settings)
			if same && old.Prov == x.Prov {
				continue
			}
			if old == nil {
				reborn(st, "server/"+name, x.Org) // orgs.go
			} else if old.PushKey != "" && orgID(old.Org) == orgID(x.Org) { // push keys are made in the UI, never in files
				c := *x
				c.PushKey = old.PushKey
				x = &c
			}
			st.Instances[name] = x
			if !same {
				start[name] = x
			}
			switch {
			case old == nil:
				note("source:"+name, "Added source %s from %s", name, x.Provisioned)
			case old.Provisioned == "":
				note("source:"+name, "Source %s, made in the UI, is now provisioned from %s", name, x.Provisioned)
			default:
				note("source:"+name, "Changed source %s from %s", name, x.Provisioned)
			}
		}

		var rules []RecordingRule
		var ruleNotes []provNote
		seen := map[string]bool{}
		for _, r := range st.Recording {
			w, want := wantR[r.Name]
			seen[r.Name] = want
			switch {
			case !want && (r.Provisioned == "" || p.held(r.Provisioned)):
				rules = append(rules, r)
			case !want && p.del:
				ruleNotes = append(ruleNotes, provNote{fmt.Sprintf("Removed recording rule %s, gone from %s", r.Name, r.Provisioned), ""})
			case !want:
				ruleNotes = append(ruleNotes, provNote{fmt.Sprintf("Recording rule %s is gone from %s; it stays, made editable", r.Name, r.Provisioned), ""})
				r.Prov = Prov{}
				rules = append(rules, r)
			case r.Provisioned == w.Provisioned && !changed[w.Provisioned] || r == w:
				rules = append(rules, r)
			default:
				ruleNotes = append(ruleNotes, provNote{fmt.Sprintf("Changed recording rule %s from %s", r.Name, w.Provisioned), ""})
				rules = append(rules, w)
			}
		}
		for _, name := range ruleOrder {
			if !seen[name] {
				ruleNotes = append(ruleNotes, provNote{fmt.Sprintf("Added recording rule %s from %s", name, wantR[name].Provisioned), ""})
				rules = append(rules, wantR[name])
			}
		}
		if len(ruleNotes) > 0 {
			if err := checkRecording(rules); err != nil {
				log.Printf("provisioning: the recording rules stay as they were: %v", err)
			} else {
				st.Recording = rules
				notes = append(notes, ruleNotes...)
			}
		}
		s.dropServer(st, p, srv, note) // last: an organization goes once nothing is left in it
		if len(notes) == 0 {
			return errUnchanged
		}
		return nil
	})
	if err != nil { // the changes are made, but state.json may not have them
		log.Printf("provisioning: saving the state: %v", err)
	}

	for _, n := range notes {
		log.Printf("provisioning: %s", n.what)
		s.logAudit(auditEntry{Via: "provisioning", What: n.what, Target: n.target, OK: true})
	}
	for _, d := range kept {
		if s.hub.db.Load() == nil {
			p.pending = append(p.pending, d)
		} else {
			s.keepVersion(d)
		}
	}
	for _, slug := range dropped {
		s.st.putFile("backgrounds/"+slug, nil)
		s.dropVersions(slug)
		s.dropSnapshots(slug) // snapshots.go: else the next dashboard with this slug lists them
		s.hub.reload(slug)
	}
	for _, slug := range reloaded {
		s.hub.reload(slug)
	}
	for _, name := range gone {
		s.sourceGone(name)
	}
	if run {
		for name, inst := range start {
			s.startRunner(name, inst)
		}
	}
	s.afterServer(srv)
}
