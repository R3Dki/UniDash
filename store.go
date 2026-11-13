package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// State is everything the server saves, in state.json in the data directory.
// Dashboards, instances and agents are replaced on change, never edited in place,
// so a handler can keep reading one after releasing the lock.
type State struct {
	Password   string                `json:"password,omitempty"` // from before users existed; becomes Users["admin"] on load
	Users      map[string]*User      `json:"users"`
	Logins     map[string]*Login     `json:"logins"` // sha256 of login token → login
	Agents     map[string]*AgentInfo `json:"agents"`
	Instances  map[string]*Instance  `json:"instances"`
	Dashboards map[string]*Dashboard `json:"dashboards"`
	Rules      Rules                 `json:"rules"`
	Login      LoginSettings         `json:"login"`
	Backup     BackupSettings        `json:"backup"`
	History    HistorySettings       `json:"history"`
}

type User struct {
	Password string   `json:"password"` // pbkdf2 hash, see hashPassword
	Admin    bool     `json:"admin"`    // everything, including settings and users
	Edit     bool     `json:"edit"`     // may create dashboards, which are then theirs
	Modules  []string `json:"modules"`  // modules whose widgets and data the user may see; "*" means all
	Actions  []string `json:"actions"`  // actions the user may run: "module/action", "module/*" or "*"
	// Dashboards the user may see ("view") or also change ("edit"), by slug; "*" is every shared
	// dashboard (one without an owner). Their own dashboards they may always change.
	Dashboards map[string]string `json:"dashboards"`
}

type Login struct {
	User    string `json:"user"`
	Expires int64  `json:"expires"` // unix seconds; 0 means never: automatic login on that device
	Device  string `json:"device"`  // browser and address it logged in from
	Created int64  `json:"created"`
}

type LoginSettings struct {
	Disabled  bool `json:"disabled"`  // no login at all; only takes effect while the admin is the only user
	AutoLogin bool `json:"autoLogin"` // the login form offers "log in automatically on this device"
}

// BackupSettings schedule backups of the log database (data/logdb.sqlite) and the settings.
type BackupSettings struct {
	Enabled  bool   `json:"enabled"`
	Every    string `json:"every"`    // "daily", "weekly", "monthly" or "custom"
	Interval int64  `json:"interval"` // seconds between backups when Every is "custom"
	MaxAge   int64  `json:"maxAge"`   // seconds a backup is kept; 0 means forever
	Limit    int    `json:"limit"`    // most backups kept, the oldest go first; 0 means no limit
}

type AgentInfo struct {
	Token   string                  `json:"token"`            // sha256 of the agent's token
	Modules []string                `json:"modules"`          // as last reported, so widgets can be set up while it's offline
	Config  map[string]*AgentModule `json:"config,omitempty"` // module id → settings from the server
	Setup   *AgentSetup             `json:"setup,omitempty"`  // what its built-in agent module sends; nil = the defaults
}

// AgentModule is how the server configures one of an agent's modules.
type AgentModule struct {
	Disabled bool              `json:"disabled"`
	Settings map[string]string `json:"settings"`
	Fields   []string          `json:"fields,omitempty"` // top-level keys its messages keep; none = all of them
}

// AgentSetup is what an agent's built-in module sends, and how often. The server sends it to the
// agent with the agent's name filled in.
type AgentSetup struct {
	Name   string   `json:"name,omitempty"`
	Fields []string `json:"fields"` // keys from agentFields; nil = the defaults
	Every  int      `json:"every"`  // seconds between messages; 0 = only when a module's status changes
}

// Instance is a module running on the server with its settings. Its feed is "server/<name>".
type Instance struct {
	Module   string            `json:"module"`
	Settings map[string]string `json:"settings"`
	RunAs    string            `json:"runAs,omitempty"` // its key has this user's permissions; "" = full access
}

type Dashboard struct {
	Slug         string            `json:"slug"`
	Name         string            `json:"name"`
	Owner        string            `json:"owner,omitempty"` // the user who made it; "" = shared, made by an admin
	Public       bool              `json:"public"`          // viewable without login
	OpenControls bool              `json:"openControls"`    // on a public dashboard, buttons work without login
	Theme        map[string]string `json:"theme"`
	CSS          string            `json:"css"`
	Background   string            `json:"background,omitempty"` // content type of the uploaded image
	Widgets      []*Widget         `json:"widgets"`
}

type Widget struct {
	ID     string `json:"id"`
	Feed   string `json:"feed"` // "server/<instance>", "<agent>/<module>", or "*/<module>" for every machine
	Title  string `json:"title"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	W      int    `json:"w"`
	H      int    `json:"h"`
	Kind   string `json:"kind,omitempty"`   // which of the module's widgets; "" is its first
	Module string `json:"module,omitempty"` // filled in for the browser, not saved
}

// Rules are the failsafe limits on agents. A MaxRate of zero means unlimited.
type Rules struct {
	MaxRate    int64 `json:"maxRate"`    // bytes per second, per agent
	MaxMessage int   `json:"maxMessage"` // bytes per message
	MaxKeep    int64 `json:"maxKeep"`    // bytes of recent messages kept per feed
	AgentRead  bool  `json:"agentRead"`  // agents' modules may read and refresh other feeds
	MaxLogDB   int64 `json:"maxLogDB"`   // bytes the log database may use on disk; the oldest data goes first
}

var defaultRules = Rules{MaxRate: 100 << 20, MaxMessage: 4 << 20, MaxKeep: 16 << 20, AgentRead: true, MaxLogDB: 2 << 30}

// errUnchanged returned from an update function skips saving.
var errUnchanged = errors.New("unchanged")

type store struct {
	dir  string
	mu   sync.Mutex
	s    *State
	lock *os.File
}

// openStore loads the data directory and locks it, so a second server or a password change
// can't overwrite the running server's state.
func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("%s is in use by another UniDash process; stop the server first", dir)
	}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	s, err := parseState(b)
	if err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}
	return &store{dir: dir, lock: lock, s: s}, nil
}

// parseState reads a state.json (nil for none) with defaults for whatever it lacks.
func parseState(b []byte) (*State, error) {
	// Defaults first: fields missing from an older state.json keep them.
	s := &State{Rules: defaultRules, Login: LoginSettings{AutoLogin: true},
		Backup: BackupSettings{Every: "daily", MaxAge: 30 * 24 * 3600, Limit: 7}, History: defaultHistory}
	s.History.Stages = slices.Clone(defaultHistory.Stages)
	s.History.Rules = map[string]HistoryRule{}
	if b != nil {
		if err := json.Unmarshal(b, s); err != nil {
			return nil, err
		}
	}
	if s.Users == nil {
		s.Users = map[string]*User{}
	}
	if s.Password != "" && len(s.Users) == 0 {
		s.Users["admin"] = &User{Password: s.Password, Admin: true, Edit: true, Modules: []string{"*"}, Actions: []string{"*"}}
		s.Password = ""
	}
	for _, u := range s.Users {
		if u.Dashboards == nil { // from before per-dashboard access: every user saw every dashboard
			u.Dashboards = map[string]string{"*": "view"}
			if u.Edit {
				u.Dashboards["*"] = "edit"
			}
		}
	}
	if s.Logins == nil {
		s.Logins = map[string]*Login{}
	}
	if s.History.Rules == nil {
		s.History.Rules = map[string]HistoryRule{}
	}
	if s.Agents == nil {
		s.Agents = map[string]*AgentInfo{}
	}
	if s.Instances == nil {
		s.Instances = map[string]*Instance{}
	}
	if s.Dashboards == nil {
		s.Dashboards = map[string]*Dashboard{}
	}
	return s, nil
}

// update runs fn under the lock and saves. fn must check its input before changing anything.
func (st *store) update(fn func(*State) error) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := fn(st.s); err != nil {
		if err == errUnchanged {
			return nil
		}
		return err
	}
	b, err := json.MarshalIndent(st.s, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(st.dir, "state.json"), b)
}

func (st *store) view(fn func(*State)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	fn(st.s)
}

// writeAtomic replaces path with data so that a crash leaves either the old or the new file.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

const pbkdfRounds = 600_000

func hashPassword(pw string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, _ := pbkdf2.Key(sha256.New, pw, salt, pbkdfRounds, 32)
	enc := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdfRounds, enc(salt), enc(key))
}

func checkPassword(stored, pw string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	rounds, err1 := strconv.Atoi(p[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(p[2])
	want, err3 := base64.RawStdEncoding.DecodeString(p[3])
	if err1 != nil || err2 != nil || err3 != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}
