package unidash

// Provisioning (provision.go) of the server's own things: organizations, groups, users, agents, on-call schedules
// and escalation chains (oncall.go), reports (reports.go), and the server settings. They follow the same rules as dashboards and sources: one item or a list per file, unknown keys make the
// file bad, provisioned items are read-only in the UI, and items gone from the files are removed. Users, agents and
// settings may read secrets (${ENV_NAME}, $__file{/path}) in any value. provGuard keeps the UI from changing them.
// See docs/provisioning.md.

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// provMember is a user's membership of an organization other than 1, in a users file.
type provMember struct {
	Admin      bool              `json:"admin"` // of the organization
	Edit       bool              `json:"edit"`
	Modules    []string          `json:"modules"`
	Actions    []string          `json:"actions"`
	Dashboards map[string]string `json:"dashboards"`
	Groups     []string          `json:"groups"`
}

// provUser is an item of a users file. Its own permissions are its membership of organization 1, as in state.json.
type provUser struct {
	Name         string              `json:"name"`
	Password     string              `json:"password"`     // from a secret, hashed when read
	PasswordHash string              `json:"passwordHash"` // or the hash, as state.json keeps it; neither: single sign-on or the proxy only
	Admin        bool                `json:"admin"`        // of the server
	OrgAdmin     bool                `json:"orgAdmin"`     // of organization 1
	Edit         bool                `json:"edit"`
	Modules      []string            `json:"modules"`
	Actions      []string            `json:"actions"`
	Dashboards   map[string]string   `json:"dashboards"`
	Groups       []string            `json:"groups"`
	NoMain       bool                `json:"noMain"` // not a member of organization 1
	Orgs         map[int]*provMember `json:"orgs"`   // the other organizations, by id
	Limits       *Limits             `json:"limits"`
	Require2FA   bool                `json:"require2fa"` // must set up two-factor login (totp.go); its secret is never in a file
	Editable     bool                `json:"editable"`
}

// provAgent is an item of an agents file: what Settings → Agents sets.
type provAgent struct {
	Name      string                  `json:"name"`
	Org       int                     `json:"org"`
	Token     string                  `json:"token"`     // from a secret
	TokenHash string                  `json:"tokenHash"` // or its sha256 in hex, as state.json keeps it
	Modules   map[string]*AgentModule `json:"modules"`   // as Configure sets them
	Fields    []string                `json:"fields"`    // what its built-in agent module sends; nil = the defaults
	Every     int                     `json:"every"`
	Tags      []string                `json:"tags"` // to pick agents for a roll-out by (fleet.go)
	Editable  bool                    `json:"editable"`
}

// provSetting is one server setting of a settings file: the value of State's field.
type provSetting struct {
	v    any
	prov Prov
}

// provSettingKeys are the settings a settings file may set, by their names in state.json.
var provSettingKeys = []string{"rules", "history", "backup", "login", "audit", "objectStore", "cluster", "orgsOn", "orgModules", "traces", "assistant", "oncall", "catalogs"}

// provServerItem reads one item of an orgs, groups, users, agents or settings file into f.
func (s *Server) provServerItem(p *provisioner, kind, rel string, raw []byte, f *provFile) error {
	if kind == "users" || kind == "agents" || kind == "settings" {
		var err error
		if raw, err = expandJSON(raw, p.dir, &f.deps); err != nil {
			return err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	switch kind {
	case "orgs":
		var x struct {
			ID int `json:"id"`
			Org
		}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		o, key := x.Org, strconv.Itoa(x.ID)
		o.Name = strings.TrimSpace(o.Name)
		if x.ID < 1 {
			return errors.New("an organization needs its id: 1 or more")
		}
		err := checkOrgName(o.Name)
		if err == nil {
			err = o.Limits.check()
		}
		if err == nil {
			err = check2FAReq(o.Require2FA) // totp.go
		}
		if err == nil && f.orgs[key] != nil {
			err = errors.New("it's in the file twice")
		}
		if err == nil && o.History != nil { // its own history settings: what they leave out is as by default
			var h struct{ History json.RawMessage }
			json.Unmarshal(raw, &h)
			def, _ := parseState(nil)
			o.History = &def.History
			if err = strictDecode(h.History, o.History); err == nil {
				err = o.History.check()
			}
			o.History.noSignals = signalTimesLeftOut(h.History) // history.go: they take the server's, as it's put in
		}
		if err != nil {
			return fmt.Errorf("organization %d: %w", x.ID, err)
		}
		o.Prov = Prov{rel, o.Editable}
		f.orgs[key] = &o
	case "groups":
		var x struct {
			Name string `json:"name"`
			Group
		}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		switch err := checkUser(x.Name, "", x.Modules, x.Actions, x.Dashboards); {
		case err != nil:
			return fmt.Errorf("group %q: %w", x.Name, err)
		case !p.orgKnown(s, x.Org):
			return fmt.Errorf("group %s: there's no organization %d", x.Name, x.Org)
		case f.groups[x.Name] != nil:
			return fmt.Errorf("group %s is in the file twice", x.Name)
		}
		g := &Group{Org: orgTag(x.Org), Edit: x.Edit, Modules: append([]string{}, x.Modules...), Actions: append([]string{}, x.Actions...),
			Dashboards: map[string]string{}, Prov: Prov{rel, x.Editable}}
		maps.Copy(g.Dashboards, x.Dashboards)
		f.groups[x.Name] = g
	case "users":
		var x provUser
		if err := dec.Decode(&x); err != nil {
			return err
		}
		u, err := s.userFromFile(p, &x, rel)
		if err == nil && f.users[x.Name] != nil {
			err = errors.New("it's in the file twice")
		}
		if err != nil {
			return fmt.Errorf("user %q: %w", x.Name, err)
		}
		f.users[x.Name] = u
	case "agents":
		x := provAgent{Every: 30}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		a, err := s.agentFromFile(p, &x, rel)
		if err == nil && f.agents[x.Name] != nil {
			err = errors.New("it's in the file twice")
		}
		if err != nil {
			return fmt.Errorf("agent %q: %w", x.Name, err)
		}
		f.agents[x.Name] = a
	case "schedules":
		var x struct {
			Name string `json:"name"`
			OnCallSchedule
		}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		sc := x.OnCallSchedule
		_, err := sc.compile()
		switch {
		case !nameRe.MatchString(x.Name):
			return fmt.Errorf("schedule %q: use lowercase letters, digits and dashes for the name", x.Name)
		case err != nil:
			return fmt.Errorf("schedule %s: %w", x.Name, err)
		case !p.orgKnown(s, sc.Org):
			return fmt.Errorf("schedule %s: there's no organization %d", x.Name, sc.Org)
		case f.schedules[x.Name] != nil:
			return fmt.Errorf("schedule %s is in the file twice", x.Name)
		}
		for _, l := range sc.Layers {
			for _, u := range l.People {
				if !p.userKnown(s, u) {
					return fmt.Errorf("schedule %s: %s isn't a user", x.Name, u)
				}
			}
		}
		for i := range sc.Overrides { // ids of their own, the same each time the file is read
			sc.Overrides[i].ID, sc.Overrides[i].By = "file-"+strconv.Itoa(i+1), ""
			if !p.userKnown(s, sc.Overrides[i].User) {
				return fmt.Errorf("schedule %s: %s isn't a user", x.Name, sc.Overrides[i].User)
			}
		}
		sc.Org, sc.Prov = orgTag(sc.Org), Prov{rel, sc.Editable}
		f.schedules[x.Name] = &sc
	case "chains":
		var x struct {
			Name string `json:"name"`
			Chain
		}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		c, org := x.Chain, orgID(x.Org)
		err := c.check(func(what, name string) bool {
			switch what {
			case "schedule":
				return p.scheduleKnown(s, name, org)
			case "group":
				return p.groupKnown(s, name, org)
			}
			return p.userKnown(s, name)
		})
		switch {
		case !nameRe.MatchString(x.Name):
			return fmt.Errorf("chain %q: use lowercase letters, digits and dashes for the name", x.Name)
		case err != nil:
			return fmt.Errorf("chain %s: %w", x.Name, err)
		case !p.orgKnown(s, org):
			return fmt.Errorf("chain %s: there's no organization %d", x.Name, org)
		case f.chains[x.Name] != nil:
			return fmt.Errorf("chain %s is in the file twice", x.Name)
		}
		c.Org, c.Prov = orgTag(org), Prov{rel, c.Editable}
		f.chains[x.Name] = &c
	case "slos": // slo.go
		var x struct {
			ID string `json:"id"`
			SLO
		}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		o := x.SLO
		if !sloIDRe.MatchString(x.ID) {
			return fmt.Errorf("SLO %q: the id is lowercase letters, digits and dashes, up to 28", x.ID)
		}
		switch err := o.check(); {
		case err != nil:
			return fmt.Errorf("SLO %s: %w", x.ID, err)
		case !p.orgKnown(s, o.Org):
			return fmt.Errorf("SLO %s: there's no organization %d", x.ID, o.Org)
		case f.slos[x.ID] != nil:
			return fmt.Errorf("SLO %s is in the file twice", x.ID)
		}
		o.Org, o.Prov = orgTag(o.Org), Prov{rel, o.Editable}
		f.slos[x.ID] = &o
	case "reports": // reports.go
		var x struct {
			ID string `json:"id"`
			Report
		}
		if err := dec.Decode(&x); err != nil {
			return err
		}
		rp := x.Report
		switch err := rp.check(); {
		case !reportIDRe.MatchString(x.ID):
			return fmt.Errorf("report %q: the id is lowercase letters, digits and dashes", x.ID)
		case err != nil:
			return fmt.Errorf("report %s: %w", x.ID, err)
		case !p.orgKnown(s, rp.Org):
			return fmt.Errorf("report %s: there's no organization %d", x.ID, rp.Org)
		case !p.userKnown(s, rp.Owner):
			return fmt.Errorf("report %s: its owner %q isn't a user", x.ID, rp.Owner)
		case f.reports[x.ID] != nil:
			return fmt.Errorf("report %s is in the file twice", x.ID)
		}
		rp.ID, rp.Org, rp.Created, rp.Prov = x.ID, orgTag(rp.Org), 0, Prov{rel, rp.Editable}
		f.reports[x.ID] = &rp
	case "settings":
		var x map[string]json.RawMessage
		if err := json.Unmarshal(raw, &x); err != nil {
			return err
		}
		var editable bool
		if e, ok := x["editable"]; ok {
			if err := json.Unmarshal(e, &editable); err != nil {
				return fmt.Errorf("editable: %w", err)
			}
			delete(x, "editable")
		}
		def, _ := parseState(nil) // what a setting leaves out is as by default
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if !slices.Contains(provSettingKeys, k) {
				return fmt.Errorf("unknown setting %q: these are %s", k, strings.Join(provSettingKeys, ", "))
			}
			if _, dup := f.settings[k]; dup {
				return fmt.Errorf("setting %s is in the file twice", k)
			}
			if k == "rules" { // a profile fills in its limits, as picking it in the UI does
				var pr struct{ Profile string }
				json.Unmarshal(x[k], &pr)
				if lp := logProfiles[pr.Profile]; lp.LogChunk != 0 {
					d := def.Rules
					def.Rules = lp
					def.Rules.MaxRate, def.Rules.MaxMessage, def.Rules.MaxKeep, def.Rules.AgentRead, def.Rules.MaxLogDB = d.MaxRate, d.MaxMessage, d.MaxKeep, d.AgentRead, d.MaxLogDB
				}
				def.Traces.useProfile(pr.Profile) // traces, after rules, take its memory for waiting spans
			}
			v := stateField(def, k)
			if err := strictDecode(x[k], v.Addr().Interface()); err != nil {
				return fmt.Errorf("setting %s: %w", k, err)
			}
			if err := checkSetting(def, k); err != nil {
				return fmt.Errorf("setting %s: %w", k, err)
			}
			f.settings[k] = provSetting{v.Interface(), Prov{rel, editable}}
		}
	}
	return nil
}

// userFromFile checks a users file's user and makes it as the state keeps it, without what the UI keeps of the user
// it replaces (stars, home dashboards, the last organization).
func (s *Server) userFromFile(p *provisioner, x *provUser, rel string) (*User, error) {
	if err := checkUser(x.Name, x.Password, nil, nil, nil); err != nil {
		return nil, err
	}
	switch {
	case x.Password != "" && x.PasswordHash != "":
		return nil, errors.New("give a password or a passwordHash, not both")
	case x.PasswordHash != "" && !validHash(x.PasswordHash):
		return nil, errors.New(`the passwordHash isn't one: it looks like "pbkdf2-sha256$600000$<salt>$<key>" (unidash passwd -hash makes one)`)
	case x.Orgs[1] != nil:
		return nil, errors.New("organization 1's permissions are the user's own fields, not under orgs")
	}
	u := setMember(&User{Admin: x.Admin, Require2FA: x.Require2FA, Prov: Prov{rel, x.Editable}}, 1, nil)
	ms := map[int]*provMember{}
	maps.Copy(ms, x.Orgs)
	if !x.NoMain {
		ms[1] = &provMember{x.OrgAdmin, x.Edit, x.Modules, x.Actions, x.Dashboards, x.Groups}
	}
	for _, org := range slices.Sorted(maps.Keys(ms)) {
		m := ms[org]
		if m == nil {
			return nil, fmt.Errorf("organization %d: no permissions given", org)
		}
		if err := checkUser(x.Name, "", m.Modules, m.Actions, m.Dashboards); err != nil {
			return nil, fmt.Errorf("organization %d: %w", org, err)
		}
		if !p.orgKnown(s, org) {
			return nil, fmt.Errorf("there's no organization %d", org)
		}
		for _, g := range m.Groups {
			if !p.groupKnown(s, g, org) {
				return nil, fmt.Errorf("there's no group %s in organization %d", g, org)
			}
		}
		nm := &Membership{Admin: m.Admin, Edit: m.Edit, Modules: append([]string{}, m.Modules...), Actions: append([]string{}, m.Actions...),
			Dashboards: map[string]string{}, Groups: slices.Compact(slices.Sorted(slices.Values(m.Groups)))}
		maps.Copy(nm.Dashboards, m.Dashboards)
		u = setMember(u, org, nm)
	}
	if l := x.Limits; l != nil {
		mine := Limits{LinesPerSec: l.LinesPerSec, BytesPerSec: l.BytesPerSec, Queries: l.Queries, QueriesPerMin: l.QueriesPerMin, QueryRange: l.QueryRange, Dashboards: l.Dashboards}
		switch {
		case l.check() != nil:
			return nil, l.check()
		case mine != *l:
			return nil, errors.New("a user's limits are linesPerSec, bytesPerSec, queries, queriesPerMin, queryRange and dashboards; the others are an organization's")
		case mine != Limits{}:
			u.Limits = &mine
		}
	}
	switch {
	case x.Password != "":
		u.Password = p.passwordHash(s, x.Name, x.Password)
	case x.PasswordHash != "":
		u.Password = x.PasswordHash
	}
	return u, nil
}

// agentFromFile checks an agents file's agent and makes it as the state keeps it, without the modules it reports.
func (s *Server) agentFromFile(p *provisioner, x *provAgent, rel string) (*AgentInfo, error) {
	_, hexErr := hex.DecodeString(x.TokenHash)
	switch {
	case !nameRe.MatchString(x.Name) || x.Name == "server":
		return nil, errors.New(`use lowercase letters, digits and dashes for the name (and not "server")`)
	case !p.orgKnown(s, x.Org):
		return nil, fmt.Errorf("there's no organization %d", x.Org)
	case (x.Token == "") == (x.TokenHash == ""):
		return nil, errors.New("give a token or a tokenHash: one of them")
	case x.Token != "" && len(x.Token) < 16:
		return nil, errors.New("the token needs at least 16 characters")
	case x.TokenHash != "" && (len(x.TokenHash) != 64 || hexErr != nil || x.TokenHash != strings.ToLower(x.TokenHash)):
		return nil, errors.New("the tokenHash is the token's sha256: 64 lowercase hex digits")
	case x.Every != 0 && (x.Every < 5 || x.Every > 86400):
		return nil, errors.New("every must be 0 (only on changes) or 5 to 86400 seconds")
	case len(x.Modules) > 200:
		return nil, errors.New("too many modules")
	}
	fields, err := checkFields(x.Fields)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	c := s.agents[x.Name] // its manifests, when it's connected; else this server's module of the same id
	s.mu.Unlock()
	cfg := map[string]*AgentModule{}
	for id, m := range x.Modules {
		if !nameRe.MatchString(id) || m == nil {
			return nil, fmt.Errorf("bad module %q", id)
		}
		set, err := checkSettings(s.agentManifest(c, id), m.Settings, movedOf(s.agentManifest(c, id), m.Settings), "agent")
		if err == nil {
			err = checkKeys(m.Fields)
		}
		if err != nil {
			return nil, fmt.Errorf("module %s: %w", id, err)
		}
		cfg[id] = &AgentModule{Disabled: m.Disabled, Settings: set, Fields: m.Fields}
	}
	tok := x.TokenHash
	if x.Token != "" {
		tok = hashToken(x.Token)
	}
	if err := checkTags(x.Tags); err != nil {
		return nil, err
	}
	return &AgentInfo{Token: tok, Config: cfg, Setup: &AgentSetup{Fields: fields, Every: x.Every}, Org: orgTag(x.Org), Tags: x.Tags, Prov: Prov{rel, x.Editable}}, nil
}

// checkSetting checks the setting k of st, as its handler does.
func checkSetting(st *State, k string) error {
	switch k {
	case "rules":
		return st.Rules.check()
	case "history":
		return st.History.check()
	case "backup":
		return st.Backup.check()
	case "login":
		return st.Login.check()
	case "audit": // as putAuditSettings
		if st.Audit.Keep < 0 {
			return errors.New("keep can't be negative")
		}
		return checkForward(st.Audit.Forward)
	case "objectStore":
		return st.ObjStore.check()
	case "traces":
		return st.Traces.check()
	case "assistant":
		return st.Assistant.check()
	case "catalogs":
		return checkCatalogs(st.Catalogs)
	case "oncall":
		return st.OnCall.check()
	case "cluster": // as putClusterSettings
		if c := st.Cluster; c.Replicas < 1 || c.Replicas > 100 || c.Storage != "local" && c.Storage != "shared" || c.FolderMax < 0 {
			return errors.New(`keep each log stream on 1 to 100 ingesters (replicas), storage is "local" or "shared", and folderMax can't be negative`)
		}
	}
	return nil
}

// stateField is the field of st that state.json calls name.
func stateField(st *State, name string) reflect.Value {
	return reflect.ValueOf(st).Elem().Field(slices.Index(stateFields(), name))
}

// strictDecode decodes raw onto v, refusing keys v doesn't have.
func strictDecode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// expandJSON expands the secrets in every string value of a JSON item (not in its keys).
func expandJSON(raw []byte, dir string, deps *[]string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // numbers stay as they are written
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var err error
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			out, e := expandSecrets(x, dir, deps)
			err = cmp.Or(err, e)
			return out
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			for k := range x {
				x[k] = walk(x[k])
			}
		}
		return v
	}
	v = walk(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// jsonEqual says whether a and b are the same as state.json keeps them.
func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// validHash says whether h looks like a password hash of hashPassword.
func validHash(h string) bool {
	p := strings.Split(h, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	n, err := strconv.Atoi(p[1])
	_, err1 := base64.RawStdEncoding.DecodeString(p[2])
	key, err2 := base64.RawStdEncoding.DecodeString(p[3])
	return err == nil && n > 0 && err1 == nil && err2 == nil && len(key) > 0
}

// passwordHash hashes a users file's password, keeping the saved hash while it still matches, so reading the file
// again neither logs the user out nor spends a slow hash on every user each time.
func (p *provisioner) passwordHash(s *Server, name, pw string) string {
	var cur string
	s.st.view(func(st *State) {
		if u := st.Users[name]; u != nil {
			cur = u.Password
		}
	})
	key := hashToken(name + "\x00" + pw)
	if p.hashes == nil {
		p.hashes = map[string]string{}
	}
	if p.hashes[key] == cur && cur != "" || checkPassword(cur, pw) {
		p.hashes[key] = cur
		return cur
	}
	h := hashPassword(pw)
	p.hashes[key] = h
	return h
}

// orgKnown says whether an organization exists, or a file read before this one adds it.
func (p *provisioner) orgKnown(s *Server, id int) bool {
	for _, f := range p.files {
		if f.orgs[strconv.Itoa(orgID(id))] != nil {
			return true
		}
	}
	return s.orgExists(id)
}

// feedOrg is feedOrgIn with the agents and sources the files have: they're put after organizations, in the same pass.
func (p *provisioner) feedOrg(st *State, feed string) int {
	src, name, _ := strings.Cut(feed, "/")
	for _, f := range p.files {
		if a := f.agents[src]; a != nil {
			return orgID(a.Org)
		}
		if in := f.sources[name]; src == "server" && in != nil {
			return orgID(in.Org)
		}
	}
	return feedOrgIn(st, feed)
}

// groupKnown says whether an organization has a group, or a file read before this one adds it there.
func (p *provisioner) groupKnown(s *Server, name string, org int) (ok bool) {
	for _, f := range p.files {
		if g := f.groups[name]; g != nil && orgID(g.Org) == org {
			return true
		}
	}
	s.st.view(func(st *State) { ok = st.Groups[name] != nil && orgID(st.Groups[name].Org) == org })
	return ok
}

// scheduleKnown says whether an organization has an on-call schedule, or a file read before this one adds it there.
func (p *provisioner) scheduleKnown(s *Server, name string, org int) (ok bool) {
	for _, f := range p.files {
		if sc := f.schedules[name]; sc != nil && orgID(sc.Org) == org {
			return true
		}
	}
	s.st.view(func(st *State) { ok = st.Schedules[name] != nil && orgID(st.Schedules[name].Org) == org })
	return ok
}

// userKnown says whether there's a user, or a file read before this one adds them.
func (p *provisioner) userKnown(s *Server, name string) bool {
	for _, f := range p.files {
		if f.users[name] != nil {
			return true
		}
	}
	return s.isUser(name)
}

// libraryLinks fills in a dashboard file's library widgets ("lib": an item's id, or its title) from their items in
// the organization, and returns their ids by widget, as linkLibrary keeps them.
func (s *Server) libraryLinks(ws []*Widget, org int) (map[int]string, error) {
	ids := map[int]string{}
	var err error
	s.st.view(func(st *State) {
		for i, wd := range ws {
			if wd == nil || wd.Lib == "" {
				continue
			}
			it := st.Library[wd.Lib]
			if it == nil || orgID(it.Org) != org {
				it = nil
				for _, c := range st.Library {
					if orgID(c.Org) == org && c.Title == wd.Lib {
						if it != nil {
							err = fmt.Errorf("widget %s: several library widgets are called %q; name it by its id", wd.ID, wd.Lib)
							return
						}
						it = c
					}
				}
			}
			if it == nil {
				err = fmt.Errorf("widget %s: there's no library widget %q in its organization", wd.ID, wd.Lib)
				return
			}
			ids[i] = it.ID
			wd.Feed, wd.Title, wd.Kind, wd.Options = it.Feed, it.Title, it.Kind, it.Options
		}
	})
	return ids, err
}

// ---- applying

type noteFunc = func(target, format string, a ...any)

// provServer is what the files want of the server's things, and what applying it changed that has to follow
// outside the store's lock.
type provServer struct {
	orgs      map[string]*Org
	groups    map[string]*Group
	users     map[string]*User
	agents    map[string]*AgentInfo
	settings  map[string]provSetting
	slos      map[string]*SLO
	schedules map[string]*OnCallSchedule
	chains    map[string]*Chain
	reports   map[string]*Report
	changes   []stateChange // for stateChanged, as if another instance had made them
	kick      []string      // agents whose token changed
}

// wantServer collects the files' items; the first file by path has an item that several have.
func (p *provisioner) wantServer(changed map[string]bool) *provServer {
	w := &provServer{orgs: map[string]*Org{}, groups: map[string]*Group{}, agents: map[string]*AgentInfo{}, settings: map[string]provSetting{}, slos: map[string]*SLO{},
		schedules: map[string]*OnCallSchedule{}, chains: map[string]*Chain{}, reports: map[string]*Report{}}
	ownO, ownG, ownA, ownS := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	ownSLO := map[string]string{}
	ownSc, ownC, ownR := map[string]string{}, map[string]string{}, map[string]string{}
	for _, rel := range slices.Sorted(maps.Keys(p.files)) {
		f := p.files[rel]
		claimAll(w.orgs, ownO, f.orgs, rel, "organization", changed[rel])
		claimAll(w.groups, ownG, f.groups, rel, "group", changed[rel])
		claimAll(w.agents, ownA, f.agents, rel, "agent", changed[rel])
		claimAll(w.settings, ownS, f.settings, rel, "setting", changed[rel])
		claimAll(w.slos, ownSLO, f.slos, rel, "SLO", changed[rel])
		claimAll(w.schedules, ownSc, f.schedules, rel, "schedule", changed[rel])
		claimAll(w.chains, ownC, f.chains, rel, "chain", changed[rel])
		claimAll(w.reports, ownR, f.reports, rel, "report", changed[rel])
	}
	w.users = p.wantUsers(changed)
	return w
}

func (p *provisioner) wantUsers(changed map[string]bool) map[string]*User {
	want, own := map[string]*User{}, map[string]string{}
	for _, rel := range slices.Sorted(maps.Keys(p.files)) {
		claimAll(want, own, p.files[rel].users, rel, "user", changed[rel])
	}
	return want
}

func claimAll[T any](want map[string]T, owner map[string]string, items map[string]T, rel, what string, loud bool) {
	for _, k := range slices.Sorted(maps.Keys(items)) {
		claim(want, owner, k, items[k], rel, what, loud)
	}
}

// putServer adds and changes the files' organizations, groups, users, agents and settings, in that order, as each
// may name the ones before. A users file that would leave the server without an admin is refused, as a bad file.
func (s *Server) putServer(st *State, p *provisioner, w *provServer, changed map[string]bool, note noteFunc) {
	if st.Orgs == nil && len(w.orgs) > 0 {
		st.Orgs = map[string]*Org{}
	}
	for _, id := range putItems(st.Orgs, w.orgs, changed, "organization", func(o *Org) *Prov { return &o.Prov }, func(id string, old, x *Org) *Org {
		n, _ := strconv.Atoi(id)
		if orgNameTaken(st, x.Name, n) {
			log.Printf("provisioning %s: organization %d: another one is called %s; it's skipped", x.Provisioned, n, x.Name)
			return nil
		}
		st.OrgSeq = max(st.OrgSeq, n) // the UI never gives its id to another
		if x.History == nil {
			return x
		}
		c, h := *x, *x.History
		// history.go: the times for spans and profiles its history settings left out are the server's
		if h.noSignals {
			h = *h.withSignalTimes(&st.History)
		}
		h.Rules = maps.Clone(h.Rules)
		for _, k := range slices.Sorted(maps.Keys(h.Rules)) {
			if strings.Contains(k, "/") && !sameOrg(n, p.feedOrg(st, k)) { // as setOrgHistory refuses them
				log.Printf("provisioning %s: organization %d: %s isn't one of its feeds; its history exception is left out", x.Provisioned, n, k)
				delete(h.Rules, k)
			}
		}
		c.History = &h
		return &c
	}, note) {
		w.changes = append(w.changes, stateChange{"orgs", id})
	}
	putItems(st.Groups, w.groups, changed, "group", func(g *Group) *Prov { return &g.Prov }, func(name string, old, x *Group) *Group {
		if old != nil && orgID(old.Org) != orgID(x.Org) { // its members in the other organization aren't any more
			for un := range st.Users {
				setGroup(st, un, orgID(old.Org), name, false)
			}
		}
		return x
	}, note)
	if adminless(st, w.users) {
		for rel := range changed {
			if f := p.files[rel]; f != nil && strings.HasPrefix(rel, "users/") {
				keep := provFile{failed: true}
				if old := p.prev[rel]; old != nil {
					keep = *old
				}
				keep.stamp, keep.deps, keep.bad = f.stamp, f.deps, true
				p.files[rel] = &keep
				log.Printf("provisioning %s: the server would have no admin left; its last good version stays", rel)
			}
		}
		w.users = p.wantUsers(nil)
	}
	if !adminless(st, w.users) {
		putItems(st.Users, w.users, changed, "user", func(u *User) *Prov { return &u.Prov }, func(name string, old, x *User) *User {
			n := *x
			if old != nil { // what the user sets for themselves stays
				n.Favorites, n.Home, n.LastOrg, n.Orgs = old.Favorites, old.Home, old.LastOrg, maps.Clone(x.Orgs)
				n.SSO = old.SSO                                                   // its single sign-on link (oidc.go)
				n.TOTP, n.TOTPNew, n.TOTPDue = old.TOTP, old.TOTPNew, old.TOTPDue // two-factor login, which is never in files (totp.go)
				for id, m := range n.Orgs {
					if om := old.Orgs[id]; om != nil {
						nm := *m
						nm.Favorites, nm.Home = om.Favorites, om.Home
						n.Orgs[id] = &nm
					}
				}
				if old.Password != n.Password {
					dropLogins(st, name) // logged out everywhere, as for a new password in the UI
				}
			}
			forgetLeftOrgs(st, name, old, &n, time.Now()) // oncall.go: organizations the file takes them out of
			return &n
		}, note)
	}
	for _, name := range putItems(st.Agents, w.agents, changed, "agent", func(a *AgentInfo) *Prov { return &a.Prov }, func(name string, old, x *AgentInfo) *AgentInfo {
		for other, a := range st.Agents {
			if other != name && a.Token == x.Token {
				log.Printf("provisioning %s: agent %s has agent %s's token; it's skipped", x.Provisioned, name, other)
				return nil
			}
		}
		n := *x
		n.Modules = []string{}
		if old == nil {
			reborn(st, name, x.Org) // orgs.go
		}
		if old != nil {
			n.Modules = old.Modules // as it last reported them
			if old.Token != n.Token {
				w.kick = append(w.kick, name)
			}
		}
		return &n
	}, note) {
		w.changes = append(w.changes, stateChange{"agents", name})
	}
	if st.Schedules == nil && len(w.schedules) > 0 {
		st.Schedules = map[string]*OnCallSchedule{}
	}
	putItems(st.Schedules, w.schedules, changed, "schedule", func(x *OnCallSchedule) *Prov { return &x.Prov }, func(_ string, old, x *OnCallSchedule) *OnCallSchedule {
		if old == nil {
			return x
		}
		n := *x // overrides added in the UI stay
		n.Overrides = append(slices.Clone(x.Overrides), slices.DeleteFunc(slices.Clone(old.Overrides), func(o Override) bool { return o.By == "" })...)
		return &n
	}, note)
	if st.Chains == nil && len(w.chains) > 0 {
		st.Chains = map[string]*Chain{}
	}
	putItems(st.Chains, w.chains, changed, "chain", func(x *Chain) *Prov { return &x.Prov }, func(_ string, _, x *Chain) *Chain { return x }, note)
	if st.SLOs == nil && len(w.slos) > 0 {
		st.SLOs = map[string]*SLO{}
	}
	for _, id := range putItems(st.SLOs, w.slos, changed, "SLO", func(o *SLO) *Prov { return &o.Prov }, func(_ string, _, x *SLO) *SLO { return x }, note) {
		w.changes = append(w.changes, stateChange{"slos", id}) // their alert rules go to their schedulers (slo.go)
	}
	if st.Reports == nil && len(w.reports) > 0 {
		st.Reports = map[string]*Report{}
	}
	putItems(st.Reports, w.reports, changed, "report", func(x *Report) *Prov { return &x.Prov }, func(_ string, old, x *Report) *Report {
		n := *x // its schedule starts when it's first read, not again each time
		n.Created = time.Now().Unix()
		if old != nil {
			n.Created = old.Created
		}
		return &n
	}, note)
	s.putSettings(st, w, changed, note)
}

// adminless says whether putting these users would leave no admin of the server where there is one.
func adminless(st *State, users map[string]*User) bool {
	n := 0
	for name, u := range st.Users {
		if users[name] != nil {
			u = users[name]
		}
		if u.Admin {
			n++
		}
	}
	for name, u := range users {
		if st.Users[name] == nil && u.Admin {
			n++
		}
	}
	return n == 0 && admins(st) > 0
}

// putSettings sets the files' settings. Setting one the UI couldn't set either, like turning login off while there
// are other users, is logged and skipped.
func (s *Server) putSettings(st *State, w *provServer, changed map[string]bool, note noteFunc) {
	for _, k := range slices.Sorted(maps.Keys(w.settings)) {
		x := w.settings[k]
		if st.ProvSettings[k] == x.prov && !changed[x.prov.Provisioned] {
			continue
		}
		v, why := x.v, ""
		switch k {
		case "login":
			if v.(LoginSettings).Disabled && !st.Login.Disabled && !onlyAdmin(st) {
				why = "login can only be turned off while the admin is the only user"
			}
		case "orgsOn":
			if !v.(bool) && len(orgIDs(st)) > 1 {
				why = "organizations can only be turned off while organization 1 is the only one"
			}
		case "audit":
			if a := v.(AuditSettings); a.Forward == "" { // as putAuditSettings: no secret kept for nowhere
				a.Auth = ""
				v = a
			}
		case "objectStore": // as putObjectStore: chunks already in the bucket must stay readable
			if o := v.(ObjectStoreSettings); o.Endpoint == "" || o.Bucket == "" {
				var n int64
				if ls := s.hub.logs.Load(); ls != nil {
					ls.sql.QueryRow("SELECT count(*) FROM chunks WHERE key IS NOT NULL").Scan(&n)
				}
				if n > 0 || s.cluster != nil && st.Cluster.Storage == "shared" {
					why = "log chunks are in the bucket: without its endpoint and name they couldn't be read"
				}
			}
		case "cluster":
			c := v.(ClusterSettings)
			c.Key = cmp.Or(c.Key, st.Cluster.Key) // made at the first start; a file may set it instead
			v = c
			if c.Storage == "shared" && (!st.ObjStore.Enabled || st.ObjStore.Bucket == "") {
				why = "shared storage keeps log chunks in object storage: set that up first"
			} else if c.Storage == "local" && st.Cluster.Storage == "shared" {
				if err := s.leaveSharedLogs(); err != nil { // as putClusterSettings
					why = err.Error()
				}
			}
		}
		if why != "" {
			log.Printf("provisioning %s: %s stays as it was: %s", x.prov.Provisioned, k, why)
			continue
		}
		f := stateField(st, k)
		same := jsonEqual(f.Interface(), v)
		if same && st.ProvSettings[k] == x.prov {
			continue
		}
		f.Set(reflect.ValueOf(v))
		if st.ProvSettings == nil {
			st.ProvSettings = map[string]Prov{}
		}
		st.ProvSettings[k] = x.prov
		if !same {
			w.changes = append(w.changes, stateChange{"settings", k})
		}
		note("setting:"+k, "Set %s from %s", k, x.prov.Provisioned)
	}
}

// dropServer removes what's gone from the files, in the reverse order: agents, users, groups, organizations. A
// setting gone from them stays as it is, no longer provisioned.
func (s *Server) dropServer(st *State, p *provisioner, w *provServer, note noteFunc) {
	dropItems(p, st.Reports, w.reports, "report", func(x *Report) *Prov { return &x.Prov }, func(id string, _ *Report) string {
		delete(st.Reports, id)
		delete(st.ReportRuns, id)
		return ""
	}, note)
	for _, id := range dropItems(p, st.SLOs, w.slos, "SLO", func(o *SLO) *Prov { return &o.Prov }, func(id string, _ *SLO) string {
		delete(st.SLOs, id)
		return ""
	}, note) {
		w.changes = append(w.changes, stateChange{"slos", id})
	}
	dropItems(p, st.Chains, w.chains, "chain", func(x *Chain) *Prov { return &x.Prov }, func(name string, _ *Chain) string {
		delete(st.Chains, name)
		return ""
	}, note)
	dropItems(p, st.Schedules, w.schedules, "schedule", func(x *OnCallSchedule) *Prov { return &x.Prov }, func(name string, _ *OnCallSchedule) string {
		for _, n := range slices.Sorted(maps.Keys(st.Chains)) {
			if slices.ContainsFunc(st.Chains[n].Steps, func(x ChainStep) bool { return x.Schedule == name }) {
				return "escalation chain " + n + " uses it"
			}
		}
		delete(st.Schedules, name)
		return ""
	}, note)
	for _, name := range dropItems(p, st.Agents, w.agents, "agent", func(a *AgentInfo) *Prov { return &a.Prov }, func(name string, old *AgentInfo) string {
		bury(st, name, old.Org) // orgs.go
		delete(st.Agents, name)
		return ""
	}, note) {
		w.changes = append(w.changes, stateChange{"agents", name})
	}
	dropItems(p, st.Users, w.users, "user", func(u *User) *Prov { return &u.Prov }, func(name string, old *User) string {
		if old.Admin && admins(st) == 1 {
			return "it's the server's last admin"
		}
		delete(st.Users, name)
		dropLogins(st, name)
		forgetOnCallUser(st, name, 0, time.Now()) // oncall.go
		return ""
	}, note)
	dropItems(p, st.Groups, w.groups, "group", func(g *Group) *Prov { return &g.Prov }, func(name string, old *Group) string {
		delete(st.Groups, name)
		for un := range st.Users {
			setGroup(st, un, orgID(old.Org), name, false)
		}
		return ""
	}, note)
	for _, id := range dropItems(p, st.Orgs, w.orgs, "organization", func(o *Org) *Prov { return &o.Prov }, func(id string, _ *Org) string {
		n, _ := strconv.Atoi(id)
		c := orgCounts(st, n)
		delete(c, "members")
		if n == 1 {
			return "organization 1 can't be deleted"
		} else if len(c) > 0 { // deleting it would delete them: that's for the UI, which says what goes
			var has []string
			for _, k := range slices.Sorted(maps.Keys(c)) {
				has = append(has, fmt.Sprintf("%d %s", c[k], k))
			}
			return "it still has " + strings.Join(has, ", ")
		}
		delete(st.Orgs, id)
		for un, u := range st.Users { // its members stay users, as for deleteOrg
			if u.Orgs[n] != nil || u.LastOrg == n {
				nu := setMember(u, n, nil)
				if nu.LastOrg == n {
					nu.LastOrg = 0
				}
				st.Users[un] = nu
			}
		}
		return ""
	}, note) {
		w.changes = append(w.changes, stateChange{"orgs", id})
	}
	for _, k := range slices.Sorted(maps.Keys(st.ProvSettings)) {
		pv := st.ProvSettings[k]
		if _, want := w.settings[k]; !want && !p.held(pv.Provisioned) {
			delete(st.ProvSettings, k)
			note("setting:"+k, "Setting %s is gone from %s; it stays as it is, made editable", k, pv.Provisioned)
		}
	}
}

// putItems puts the files' items of one kind into the state's map m: new ones, and those whose file changed (one
// made in the UI with the same name is taken over). put returns what to save, with what the UI keeps of old, or nil
// to skip it. It returns the names it changed.
func putItems[T any](m, want map[string]*T, changed map[string]bool, what string, prov func(*T) *Prov, put func(name string, old, x *T) *T, note noteFunc) (done []string) {
	for _, name := range slices.Sorted(maps.Keys(want)) {
		x, old := want[name], m[name]
		file := prov(x).Provisioned
		if old != nil && *prov(old) == *prov(x) && !changed[file] {
			continue // as it was, also an editable one changed in the UI
		}
		n := put(name, old, x)
		if n == nil || old != nil && jsonEqual(old, n) {
			continue
		}
		m[name] = n
		done = append(done, name)
		switch {
		case old == nil:
			note(what+":"+name, "Added %s %s from %s", what, name, file)
		case prov(old).Provisioned == "":
			note(what+":"+name, "%s %s, made in the UI, is now provisioned from %s", upper(what), name, file)
		default:
			note(what+":"+name, "Changed %s %s from %s", what, name, file)
		}
	}
	return done
}

// dropItems handles the provisioned items of m gone from the files, unless their file is held: drop removes one and
// says "", or why it stays. One that stays, and every one without -provision-delete-removed, is only unmarked.
func dropItems[T any](p *provisioner, m, want map[string]*T, what string, prov func(*T) *Prov, drop func(name string, old *T) string, note noteFunc) (done []string) {
	for _, name := range slices.Sorted(maps.Keys(m)) {
		old := m[name]
		file := prov(old).Provisioned
		if want[name] != nil || file == "" || p.held(file) {
			continue
		}
		why := "it stays, made editable"
		if p.del {
			r := drop(name, old)
			if r == "" {
				note(what+":"+name, "Removed %s %s, gone from %s", what, name, file)
				done = append(done, name)
				continue
			}
			why += ": " + r
		}
		n := *old
		*prov(&n) = Prov{}
		m[name] = &n
		note(what+":"+name, "%s %s is gone from %s; %s", upper(what), name, file, why)
	}
	return done
}

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// afterServer puts the changes into effect, as stateChanged does for another instance's.
func (s *Server) afterServer(w *provServer) {
	s.stateChanged(w.changes) // agents get their settings (or are let go), rules apply
	s.mu.Lock()
	for _, name := range w.kick { // connected with the old token
		if c := s.agents[name]; c != nil {
			c.kick()
		}
	}
	s.mu.Unlock()
	orgs := false
	for _, c := range w.changes {
		switch {
		case c == stateChange{"settings", "backup"}:
			s.pruneBackups()
		case c.Kind == "orgs" || c == stateChange{"settings", "orgsOn"}:
			orgs = true
		case c == stateChange{"settings", "orgModules"}: // orgs.go
			s.orgSourcesAgain()
		}
	}
	if orgs {
		s.quota.limitsChanged()
		s.stateChanged([]stateChange{{"settings", "history"}}) // organizations may have history settings of their own
	}
}

// ---- the UI

// provGuard refuses (409) changes in the UI to provisioned users, groups, organizations, agents and settings; the
// handlers of dashboards, sources and recording rules check for themselves. Only someone allowed to make the change
// is told it's provisioned, so nobody learns of another organization's items; the others get the handler's answer.
func (s *Server) provGuard(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", next)
	mux.HandleFunc("GET /api/provisioning", s.serverAdmin(s.getProvisioning))
	// lock guards routes for those of a level (0: anyone logged in, 1: an admin of the request's organization, 2: of
	// the server). find gives the item the request changes, and its organization (0: the server's).
	type finder func(st *State, r *http.Request, name string, u *User) (Prov, int)
	lock := func(level int, find finder, patterns ...string) {
		h := func(w http.ResponseWriter, r *http.Request) {
			name, u := s.who(r)
			if u != nil && (level < 1 || u.Admin) && (level < 2 || u.isServerAdmin()) {
				var err error
				s.st.view(func(st *State) {
					if pv, org := find(st, r, name, u); sameOrg(u.inOrg(), org) {
						err = pv.locked()
					}
				})
				if err != nil {
					httpError(w, err)
					return
				}
			}
			next.ServeHTTP(w, r)
		}
		for _, pat := range patterns {
			mux.HandleFunc(pat, h)
		}
	}
	user := func(st *State, r *http.Request, me string, _ *User) (Prov, int) {
		if u := st.Users[cmp.Or(r.PathValue("name"), me)]; u != nil {
			return u.Prov, 0
		}
		return Prov{}, 0
	}
	lock(2, user, "PUT /api/users/{name}", "DELETE /api/users/{name}", "PUT /api/users/{name}/limits")
	lock(1, user, "PUT /api/org/members/{name}", "DELETE /api/org/members/{name}")
	lock(0, user, "POST /api/password")
	lock(1, func(st *State, r *http.Request, _ string, _ *User) (Prov, int) {
		if g := st.Groups[r.PathValue("name")]; g != nil {
			return g.Prov, orgID(g.Org)
		}
		return Prov{}, 0
	}, "PUT /api/groups/{name}", "DELETE /api/groups/{name}")
	lock(1, func(st *State, r *http.Request, _ string, _ *User) (Prov, int) {
		if a := st.Agents[r.PathValue("name")]; a != nil {
			return a.Prov, orgID(a.Org)
		}
		return Prov{}, 0
	}, "DELETE /api/agents/{name}", "PUT /api/agents/{name}/config", "PUT /api/agents/{name}/fields", "PUT /api/fleet/agents/{name}/tags")
	lock(1, func(st *State, r *http.Request, _ string, _ *User) (Prov, int) {
		if sc := st.Schedules[r.PathValue("name")]; sc != nil {
			return sc.Prov, orgID(sc.Org)
		}
		return Prov{}, 0
	}, "PUT /api/oncall/schedules/{name}", "DELETE /api/oncall/schedules/{name}")
	lock(1, func(st *State, r *http.Request, _ string, _ *User) (Prov, int) {
		if c := st.Chains[r.PathValue("name")]; c != nil {
			return c.Prov, orgID(c.Org)
		}
		return Prov{}, 0
	}, "PUT /api/oncall/chains/{name}", "DELETE /api/oncall/chains/{name}")
	lock(1, func(st *State, r *http.Request, _ string, _ *User) (Prov, int) {
		if rp := st.Reports[r.PathValue("id")]; rp != nil {
			return rp.Prov, orgID(rp.Org)
		}
		return Prov{}, 0
	}, "PUT /api/reports/{id}", "DELETE /api/reports/{id}")
	lock(2, func(st *State, r *http.Request, _ string, _ *User) (Prov, int) {
		if o := st.Orgs[r.PathValue("id")]; o != nil {
			return o.Prov, 0
		}
		return Prov{}, 0
	}, "PUT /api/orgs/{id}", "DELETE /api/orgs/{id}")
	lock(1, func(st *State, _ *http.Request, _ string, u *User) (Prov, int) { // an organization's own history settings
		if o := st.Orgs[strconv.Itoa(u.inOrg())]; o != nil {
			return o.Prov, 0
		}
		return Prov{}, 0
	}, "PUT /api/org/history", "DELETE /api/org/history")
	for pat, k := range map[string]string{"PUT /api/rules": "rules", "PUT /api/history/settings": "history", "PUT /api/backups/settings": "backup", "PUT /api/backups/offsite": "backup", "PUT /api/backups/encryption": "backup",
		"PUT /api/login-settings": "login", "PUT /api/audit/settings": "audit", "PUT /api/logs/objectstore": "objectStore",
		"PUT /api/cluster/settings": "cluster", "PUT /api/orgs/settings": "orgsOn", "PUT /api/orgs/modules": "orgModules", "PUT /api/sampling": "traces", "PUT /api/oncall/settings": "oncall",
		"PUT /api/assistant/settings": "assistant", "PUT /api/catalogs": "catalogs"} {
		lock(2, func(st *State, _ *http.Request, _ string, _ *User) (Prov, int) { return st.ProvSettings[k], 0 }, pat)
	}
	return mux
}

// getProvisioning says which settings and organizations come from provisioning files, for the UI's badges.
func (s *Server) getProvisioning(w http.ResponseWriter, r *http.Request) {
	out := map[string]map[string]Prov{"settings": {}, "orgs": {}}
	s.st.view(func(st *State) {
		maps.Copy(out["settings"], st.ProvSettings)
		for id, o := range st.Orgs {
			if o.Provisioned != "" {
				out["orgs"][id] = o.Prov
			}
		}
	})
	writeJSON(w, out)
}
