package unidash

import (
	"bytes"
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
	"time"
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
	Tokens     map[string]*APIToken  `json:"tokens"` // sha256 of the token → token
	Audit      AuditSettings         `json:"audit"`
	Recording  []RecordingRule       `json:"recording"`
	Playlists  map[string]*Playlist  `json:"playlists,omitempty"` // by slug; see playlists.go
	Groups     map[string]*Group     `json:"groups"`              // users get their groups' permissions on top of their own; see groups.go
	ObjStore   ObjectStoreSettings   `json:"objectStore"`         // older log chunks in a bucket; see objstore.go
	Cluster    ClusterSettings       `json:"cluster"`             // shared by a cluster's instances; see cluster.go
	Traces     TraceSettings         `json:"traces"`              // tail sampling; see tailsample.go
	Places     PlacesSettings        `json:"places"`              // where IP addresses are; see places.go

	// Widgets shared by dashboards, by id; see library.go.
	Library map[string]*LibraryWidget `json:"library,omitempty"`

	// Organizations (orgs.go): by id, as a decimal string; organization 1 ("Main") is everything from before.
	Orgs   map[string]*Org `json:"orgs,omitempty"`
	OrgsOn bool            `json:"orgsOn,omitempty"` // off: everything is organization 1, as before there were any
	OrgSeq int             `json:"orgSeq,omitempty"` // the last id given, so a deleted organization's is never given again
	// Gone remembers deleted agents and server sources, by name and "server/<source>" (orgs.go's bury).
	Gone map[string]*Tombstone `json:"gone,omitempty"`
	// The modules organizations' server sources may use (Settings → Organizations): they run as the server's own user.
	OrgModules []string `json:"orgModules,omitempty"`
	// Invitations to organizations by "<org>/<user>", until the user accepts or declines (orgs.go).
	Invites map[string]*Invite `json:"invites,omitempty"`

	ProvSettings map[string]Prov `json:"provSettings,omitempty"` // the settings above a provisioning file sets, by name; see provision_server.go

	SLOs      map[string]*SLO      `json:"slos,omitempty"`      // by id; see slo.go
	SLOFills  map[string]*SLOFill  `json:"sloFills,omitempty"`  // by SLO id: how far their past is filled in
	Incidents map[string]*Incident `json:"incidents,omitempty"` // from before incidents had a table, by id: incidents.go moves them there

	// Reports (reports.go) by id, and how each one's last run went.
	Reports    map[string]*Report    `json:"reports,omitempty"`
	ReportRuns map[string]*ReportRun `json:"reportRuns,omitempty"`

	// On-call (oncall.go): schedules and escalation chains by name, contact routes by user and organization, pages by
	// id, and the key that signs notifications' links.
	Schedules map[string]*OnCallSchedule   `json:"schedules,omitempty"`
	Chains    map[string]*Chain            `json:"chains,omitempty"`
	Contacts  map[string]map[int][]Contact `json:"contacts,omitempty"`
	Pages     map[string]*Page             `json:"pages,omitempty"`
	PageKey   string                       `json:"pageKey,omitempty"` // never sent to browsers
	OnCall    OnCallSettings               `json:"oncall"`

	// The assistant (assistant.go): Server settings → Assistant, and the tokens used today by "org 2" and "user ann".
	Assistant    AssistantSettings    `json:"assistant"`
	AssistantUse map[string]*TokenUse `json:"assistantUse,omitempty"`

	Catalogs  []Catalog                   `json:"catalogs,omitempty"`  // Server settings → Modules → Catalogs (catalog.go)
	Installed map[string]*InstalledModule `json:"installed,omitempty"` // modules installed from catalogs, which every instance installs (catalog.go)
	Rollouts  map[string]*Rollout         `json:"rollouts,omitempty"`  // module and agent versions going out to agents, by id (fleet.go)
}

// An APIToken lets a program use the API as a user: Grafana reading logs, a script, a log
// shipper. It's sent as "Authorization: Bearer <token>", or as the password of basic auth.
type APIToken struct {
	ID      string `json:"id"` // shown and used to delete it; not the secret
	Name    string `json:"name"`
	User    string `json:"user"`
	Scope   string `json:"scope"`   // "read" (GET only) or "full"
	Expires int64  `json:"expires"` // unix seconds; 0 = never
	Created int64  `json:"created"`
	Org     int    `json:"org,omitempty"` // the organization it acts in; 0 = 1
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
	Favorites  []string          `json:"favorites,omitempty"` // starred dashboards, by slug: first on the dashboard list
	Home       string            `json:"home,omitempty"`      // the dashboard / opens for them; "" = the list
	Groups     []string          `json:"groups,omitempty"`    // their groups' permissions add to theirs; single sign-on can set them

	// Organizations (orgs.go): the fields above are the user's membership of organization 1.
	OrgAdmin bool                `json:"orgAdmin,omitempty"` // administers organization 1 without being an admin of the server
	NoMain   bool                `json:"noMain,omitempty"`   // not a member of organization 1
	Orgs     map[int]*Membership `json:"orgs,omitempty"`     // their other organizations
	LastOrg  int                 `json:"lastOrg,omitempty"`  // the one they last switched to
	Limits   *Limits             `json:"limits,omitempty"`   // quota.go; nil = none
	SSO      string              `json:"sso,omitempty"`      // the provider's issuer and subject single sign-on tied it to (oidc.go)

	// Two-factor login (totp.go): the codes' secret once set up; a secret being set up, until a first code confirms it;
	// when a required setup can no longer be put off; and whether this user must have it.
	TOTP       *TOTP  `json:"totp,omitempty"`
	TOTPNew    string `json:"totpNew,omitempty"`
	TOTPDue    int64  `json:"totpDue,omitempty"`
	Require2FA bool   `json:"require2fa,omitempty"`
	Prov              // from a provisioning file? See provision_server.go

	org    int  // who() acts in this organization (0: 1, as stored)
	server bool // who()'s copy for an organization: the stored Admin, a server admin
}

// A Group gives its members (users whose Groups name it) its permissions on top of their own. Being an
// admin isn't one of them: that stays per user.
type Group struct {
	Org        int               `json:"org,omitempty"` // 0 = 1
	Edit       bool              `json:"edit"`
	Modules    []string          `json:"modules"`
	Actions    []string          `json:"actions"`
	Dashboards map[string]string `json:"dashboards"`
	Prov                         // from a provisioning file? See provision_server.go
}

type Login struct {
	User    string `json:"user"`
	Expires int64  `json:"expires"` // unix seconds; 0 means never: automatic login on that device
	Device  string `json:"device"`  // browser and address it logged in from
	Created int64  `json:"created"`
	Via     string `json:"via,omitempty"` // how: "" for a password, or "single sign-on (provider)"
}

type LoginSettings struct {
	Disabled  bool `json:"disabled"`  // no login at all; only takes effect while the admin is the only user
	AutoLogin bool `json:"autoLogin"` // the login form offers "log in automatically on this device"

	PublicURL          string            `json:"publicUrl"`          // the address people open, like https://dash.example.com; "" = from each request
	AdminPasswordsOnly bool              `json:"adminPasswordsOnly"` // only admins log in with a password; everyone else through single sign-on
	OIDC               OIDCSettings      `json:"oidc"`
	Proxy              ProxySettings     `json:"proxy"`
	GroupMap           map[string]string `json:"groupMap"`     // the provider's or proxy's group → a UniDash group; empty = the same names
	CreateUsers        bool              `json:"createUsers"`  // single sign-on and proxy users without an account get one, with only their groups' permissions
	Require2FA         string            `json:"require2fa"`   // who must use two-factor login with a password (totp.go): "", "admins" or "all"
	Grace2FA           int               `json:"grace2faDays"` // the days they may put setting it up off, from their first login after it's required
}

// OIDCSettings are single sign-on with an OpenID Connect provider (Authentik, Keycloak, Google, Entra…); see oidc.go.
type OIDCSettings struct {
	Enabled      bool   `json:"enabled"`
	Issuer       string `json:"issuer"` // its /.well-known/openid-configuration is read from here
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret,omitempty"` // never sent to browsers; kept in state.json (mode 600) like other secrets
	Scopes       string `json:"scopes"`                 // "" = "openid profile email"
	UserClaim    string `json:"userClaim"`              // the ID token claim with the user name; "" = preferred_username, else email
	GroupsClaim  string `json:"groupsClaim"`            // "" = "groups"
	Label        string `json:"label"`                  // the login button; "" = "Log in with single sign-on"
}

// ProxySettings let a reverse proxy that logs people in (Authelia, oauth2-proxy…) say who a request is from; see proxyauth.go.
type ProxySettings struct {
	Header       string   `json:"header"`       // with the user name, like Remote-User; "" = off
	GroupsHeader string   `json:"groupsHeader"` // comma-separated groups, like Remote-Groups; "" = groups aren't taken from the proxy
	Trusted      []string `json:"trusted"`      // the proxies' addresses or CIDRs; only their requests are believed, also for X-Forwarded-Host
}

// BackupSettings schedule backups of the log database (data/logdb.sqlite) and the settings.
type BackupSettings struct {
	Enabled  bool   `json:"enabled"`
	Every    string `json:"every"`    // "daily", "weekly", "monthly" or "custom"
	Interval int64  `json:"interval"` // seconds between backups when Every is "custom"
	MaxAge   int64  `json:"maxAge"`   // seconds a backup is kept; 0 means forever
	Limit    int    `json:"limit"`    // most backups kept, the oldest go first; 0 means no limit

	Offsite    OffsiteSettings  `json:"offsite"`    // a copy of each backup in a bucket (backup_offsite.go)
	Encryption BackupEncryption `json:"encryption"` // a passphrase for downloads and off-site copies (backup_archive.go)
}

type AgentInfo struct {
	Token   string                  `json:"token"`            // sha256 of the agent's token
	Modules []string                `json:"modules"`          // as last reported, so widgets can be set up while it's offline
	Config  map[string]*AgentModule `json:"config,omitempty"` // module id → settings from the server
	Setup   *AgentSetup             `json:"setup,omitempty"`  // what its built-in agent module sends; nil = the defaults
	Org     int                     `json:"org,omitempty"`    // 0 = 1
	Tags    []string                `json:"tags,omitempty"`   // to pick agents for a roll-out by (fleet.go)
	Prov                            // from a provisioning file? See provision_server.go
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
	Fields []string `json:"fields"`          // keys from agentFields; nil = the defaults
	Every  int      `json:"every"`           // seconds between messages; 0 = only when a module's status changes
	Spool  int64    `json:"spool,omitempty"` // bytes of log lines to keep while the server is away (the agentSpool rule)
	Acks   bool     `json:"acks,omitempty"`  // the server confirms log lines it saved ({"ack": n}); older ones don't
}

// Instance is a module running on the server with its settings. Its feed is "server/<name>".
type Instance struct {
	Module   string            `json:"module"`
	Settings map[string]string `json:"settings"`
	RunAs    string            `json:"runAs,omitempty"`    // its key has this user's permissions; "" = full access
	Org      int               `json:"org,omitempty"`      // 0 = 1
	Internal bool              `json:"internal,omitempty"` // a server admin let this organization's source reach internal addresses (docs/security.md)
	PushKey  string            `json:"pushKey,omitempty"`  // sha256 of the key devices push to it with (devpush.go); "" = none
	Prov                       // from a provisioning file? See provision.go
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
	Time         *TimeRange        `json:"time,omitempty"`      // the time range it opens with; nil = the last 6 hours
	Variables    []*Variable       `json:"variables,omitempty"` // pickers in its bar; widgets' feeds and titles use them as $name
	Folder       string            `json:"folder,omitempty"`    // groups it on the dashboard list; "" = no folder
	Tags         []string          `json:"tags,omitempty"`      // up to 10, to search and filter the list by
	Saved        int64             `json:"saved,omitempty"`     // unix seconds of its last save; its versions (versions.go) keep it
	SavedBy      string            `json:"savedBy,omitempty"`   // who saved it last
	Org          int               `json:"org,omitempty"`       // 0 = 1
	Prov                           // from a provisioning file? See provision.go
}

// TimeRange is a dashboard's time range: "now", "now-6h" (s, m, h, d or w) or an RFC 3339 time each.
type TimeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// A Variable is a picker in a dashboard's bar. Its value replaces $name (or ${name}) in widgets' feeds and
// titles, and widgets get it as this.vars.
type Variable struct {
	Name      string   `json:"name"`
	Label     string   `json:"label,omitempty"`
	Kind      string   `json:"kind"`                 // "agent" (the agents' names), "values" (a label's values), "custom" (Values) or "text"
	Query     string   `json:"query,omitempty"`      // values: only label values of the lines this log query matches
	LabelName string   `json:"label_name,omitempty"` // values: the label
	Values    []string `json:"values,omitempty"`     // custom: the choices
	Default   string   `json:"default,omitempty"`    // "" = the first choice
	Multi     bool     `json:"multi,omitempty"`      // several values may be picked; a feed uses the first
}

type Widget struct {
	ID      string          `json:"id"`
	Feed    string          `json:"feed"` // "server/<instance>", "<agent>/<module>", "*/<module>" for every machine, or "query" (a query panel); may use $variables
	Title   string          `json:"title"`
	X       int             `json:"x"`
	Y       int             `json:"y"`
	W       int             `json:"w"`
	H       int             `json:"h"`
	Kind    string          `json:"kind,omitempty"`    // which of the module's widgets; "" is its first
	Options json.RawMessage `json:"options,omitempty"` // the widget's own settings: a JSON object, up to 16 KB
	Module  string          `json:"module,omitempty"`  // filled in for the browser, not saved
	Lib     string          `json:"lib,omitempty"`     // its library item (library.go): its feed, title, kind and options are the item's
}

// Rules are the failsafe limits on agents. A MaxRate of zero means unlimited.
type Rules struct {
	MaxRate    int64 `json:"maxRate"`    // bytes per second, per agent
	MaxMessage int   `json:"maxMessage"` // bytes per message
	MaxKeep    int64 `json:"maxKeep"`    // bytes of recent messages kept per feed
	AgentRead  bool  `json:"agentRead"`  // agents' modules may read and refresh other feeds
	MaxLogDB   int64 `json:"maxLogDB"`   // bytes the log database may use on disk; the oldest data goes first

	// The log store (logstore.go). A profile fills these in together; each can still be changed.
	Profile       string `json:"profile"`       // "small", "server" or "cluster": the preset they came from
	MaxLogStore   int64  `json:"maxLogStore"`   // bytes the log store may use on disk; the oldest lines go first; 0 = no limit
	MaxLogMemory  int64  `json:"maxLogMemory"`  // bytes of lines held in memory before they're written as chunks
	LogChunk      int64  `json:"logChunk"`      // bytes of lines per chunk
	LogChunkAge   int64  `json:"logChunkAge"`   // seconds a stream's lines wait in memory at most to become a chunk (a third of it once it's quiet); with "fast" at most 15 minutes
	LogFastFor    int64  `json:"logFastFor"`    // seconds a chunk stays in the fast format (LZ4) after its newest line, then it's rewritten smaller (deflate); 0: deflate at once
	LogDurability string `json:"logDurability"` // "safe": lines on disk (the log) before a push is answered; "fast": only when written as chunks
	MaxLogRate    int64  `json:"maxLogRate"`    // lines a second per feed; faster ones are slowed down; 0 = no limit
	MaxLogLine    int    `json:"maxLogLine"`    // bytes of a line kept; longer ones are cut
	MaxStreams    int    `json:"maxStreams"`    // label combinations per feed
	AgentSpool    int64  `json:"agentSpool"`    // bytes of log lines an agent keeps on disk while the server is away
	QuerySplit    int64  `json:"querySplit"`    // seconds: a longer query runs as one part per this much time (logcache.go); 0 = never split
	QueryParallel int    `json:"queryParallel"` // parts of one query run at once
	QueryCache    int64  `json:"queryCache"`    // bytes of memory for metric results of past intervals; 0 = no cache
	QueryCacheURL string `json:"queryCacheUrl"` // "redis://[user:password@]host:6379[/db]" or "memcached://[user:password@]host:11211" keeps them there instead; rediss:// and memcacheds:// use TLS
	QueryRecent   int64  `json:"queryRecent"`   // bytes of memory for the newest part of charts, counted on from where it was (logrecent.go), while the results cache is on; 0 = none

	// Traces and profiles (spanstore.go), in the same store.
	MaxSpanRate  int64 `json:"maxSpanRate"`  // spans a second per feed; faster ones are slowed down; 0 = no limit
	MaxProfile   int   `json:"maxProfile"`   // bytes of one profile, uncompressed; bigger ones are refused; 0 = no limit
	MaxSpansRead int64 `json:"maxSpansRead"` // spans one trace search may read; 0 = no limit

	// Pushes to the server's own port (push.go; receivers take the same as flags): what one may cost (rcvLimits).
	PushItems    int   `json:"pushItems"`    // lines, spans or profiles in one push
	PushOutput   int64 `json:"pushOutput"`   // bytes one push may expand to, what its lines or spans share counted for each
	PushReading  int   `json:"pushReading"`  // pushes whose bodies are read at once
	PushDecoding int   `json:"pushDecoding"` // of them decoded at once
	PushBodyTime int64 `json:"pushBodyTime"` // seconds to send a push's body in

	SourcePushRate int64 `json:"sourcePushRate"` // pushes from devices a second each server source takes (devpush.go); 0 = no limit

	MaxRecords int `json:"maxRecords"` // rows each feed keeps in each of its module's records tables (records.go)
}

// push are the Rules' limits on pushes.
func (r *Rules) push() rcvLimits {
	l := rcvDefaultLimits
	l.Items, l.Out, l.Reading, l.Decoding, l.BodyTime = r.PushItems, int(r.PushOutput), r.PushReading, r.PushDecoding, time.Duration(r.PushBodyTime)*time.Second
	return l
}

// usePush puts the limits on pushes into effect for the process (rcvLim): rules made in code, without them, leave
// the server profile's.
func (r *Rules) usePush() {
	l := r.push()
	if l.check() != nil {
		l = rcvDefaultLimits
	}
	rcvLimitsNow.Store(&l)
}

// logProfiles are the presets for the log store's limits: a Raspberry Pi, a server, a cluster node. Chunk ages grow
// with memory: longer means fewer, bigger chunks for quiet streams (better compressed, fewer rows for queries to look
// up), and more lines in memory and in the log to read back after a crash. A Pi's 32 MB cuts most heads before 30
// minutes anyway; a cluster node's 2 hours is Loki's max_chunk_age. Chunks stay fast (LZ4, a third bigger) as long as
// the searches most run read them: on a Pi and a server that keeps the newest day within Loki's disk
// (docs/benchmarks.md); a cluster node has the disk for more.
var logProfiles = map[string]Rules{
	"small": {MaxLogStore: 2 << 30, MaxLogMemory: 32 << 20, LogChunk: 256 << 10, LogChunkAge: 1800, LogFastFor: 3600, LogDurability: "safe", MaxLogRate: 2_000, MaxLogLine: 16 << 10, MaxStreams: 1_000, AgentSpool: 64 << 20,
		QuerySplit: 6 * 3600, QueryParallel: 2, QueryCache: 16 << 20, QueryRecent: 4 << 20, MaxSpanRate: 2_000, MaxProfile: 1 << 20, MaxSpansRead: 100_000,
		PushItems: 20_000, PushOutput: 16 << 20, PushReading: 4, PushDecoding: 2, PushBodyTime: 30, SourcePushRate: 10, MaxRecords: 5_000},
	"server": {MaxLogStore: 10 << 30, MaxLogMemory: 256 << 20, LogChunk: 1 << 20, LogChunkAge: 3600, LogFastFor: 7200, LogDurability: "safe", MaxLogRate: 20_000, MaxLogLine: 64 << 10, MaxStreams: 5_000, AgentSpool: 256 << 20,
		QuerySplit: 3600, QueryParallel: 8, QueryCache: 256 << 20, QueryRecent: 64 << 20, MaxSpanRate: 50_000, MaxProfile: 4 << 20, MaxSpansRead: 5_000_000,
		PushItems: 100_000, PushOutput: 64 << 20, PushReading: 16, PushDecoding: 4, PushBodyTime: 30, SourcePushRate: 50, MaxRecords: 50_000}, // rcvDefaultLimits
	"cluster": {MaxLogStore: 100 << 30, MaxLogMemory: 2 << 30, LogChunk: 2 << 20, LogChunkAge: 7200, LogFastFor: 6 * 3600, LogDurability: "safe", MaxLogRate: 100_000, MaxLogLine: 256 << 10, MaxStreams: 20_000, AgentSpool: 1 << 30,
		QuerySplit: 3600, QueryParallel: 32, QueryCache: 1 << 30, QueryRecent: 256 << 20, MaxSpanRate: 200_000, MaxProfile: 4 << 20, MaxSpansRead: 20_000_000,
		PushItems: 500_000, PushOutput: 256 << 20, PushReading: 64, PushDecoding: 16, PushBodyTime: 60, SourcePushRate: 200, MaxRecords: 500_000},
}

var defaultRules = func() Rules {
	r := logProfiles["server"]
	r.Profile, r.MaxRate, r.MaxMessage, r.MaxKeep, r.AgentRead, r.MaxLogDB = "server", 100<<20, 4<<20, 16<<20, true, 2<<30
	return r
}()

// check says what's wrong with the limits, if anything.
func (r *Rules) check() error {
	switch {
	case r.MaxRate < 0 || r.MaxKeep < 0 || r.MaxLogDB < 0 || r.MaxMessage < 1024 || r.MaxMessage > 64<<20:
		return errors.New("limits can't be negative, and the largest message must be between 1 KB and 64 MB")
	case r.MaxLogStore < 0 || r.MaxLogRate < 0 || r.SourcePushRate < 0:
		return errors.New("limits can't be negative")
	case r.AgentSpool < 1<<20:
		return errors.New("agents need at least 1 MB to keep log lines in")
	case r.MaxLogMemory < 1<<20:
		return errors.New("logs need at least 1 MB of memory")
	case r.LogChunk < 16<<10 || r.LogChunk > 64<<20:
		return errors.New("chunks must be between 16 KB and 64 MB")
	case r.LogChunkAge < 60 || r.LogChunkAge > 24*3600:
		return errors.New("lines wait 1 minute to 24 hours to be written as a chunk")
	case r.LogFastFor < 0 || r.LogFastFor > 7*24*3600:
		return errors.New("chunks stay fast 0 to 7 days")
	case r.MaxLogLine < 1<<10 || r.MaxLogLine > 4<<20:
		return errors.New("the longest line must be between 1 KB and 4 MB")
	case r.MaxStreams < 1 || r.MaxStreams > 1_000_000:
		return errors.New("label combinations per feed must be between 1 and 1,000,000")
	case r.LogDurability != "safe" && r.LogDurability != "fast":
		return errors.New(`durability is "safe" or "fast"`)
	case r.MaxRecords < 1 || r.MaxRecords > 10_000_000:
		return errors.New("records each feed keeps in a table must be between 1 and 10,000,000")
	case r.Profile != "" && logProfiles[r.Profile].LogChunk == 0:
		return errors.New(`the profile is "small", "server" or "cluster"`)
	case r.QuerySplit != 0 && (r.QuerySplit < 60 || r.QuerySplit > 31*24*3600):
		return errors.New("queries split into parts of 1 minute to 31 days, or 0 for never")
	case r.QueryParallel < 1 || r.QueryParallel > 256 || r.QueryCache < 0 || r.QueryRecent < 0:
		return errors.New("1 to 256 parts of a query run at once, and the cache can't be negative")
	case r.MaxSpanRate < 0 || r.MaxSpansRead < 0 || r.MaxProfile < 0 || r.MaxProfile > 64<<20:
		return errors.New("span and profile limits can't be negative, and the longest profile is at most 64 MB")
	case r.QueryCacheURL != "":
		if _, _, err := cacheAddr(r.QueryCacheURL); err != nil {
			return err
		}
	}
	l := r.push()
	return l.check()
}

// TraceSettings are tail sampling's (Settings → Traces, tailsample.go), off by default: each trace's spans wait in
// memory, then the trace is kept whole or dropped whole.
type TraceSettings struct {
	TailSampling bool               `json:"tailSampling"`
	KeepErrors   bool               `json:"keepErrors"`         // keep every trace with a span whose status is error
	SlowerThan   float64            `json:"slowerThan"`         // seconds: keep every trace that lasts longer; 0: none for that
	Share        float64            `json:"share"`              // percent of the other traces kept, picked by trace id
	Services     map[string]float64 `json:"services,omitempty"` // service → its percent instead, by the trace's root span's service
	Wait         int64              `json:"wait"`               // seconds after a trace's last span before it's decided
	Memory       int64              `json:"memory"`             // bytes of spans waiting; past it the oldest traces are decided early
}

var defaultTraces = TraceSettings{KeepErrors: true, SlowerThan: 1, Share: 10, Wait: 10, Memory: 512 << 20}

// useProfile sets the memory for waiting spans to a Rules profile's: less on a Raspberry Pi.
func (t *TraceSettings) useProfile(profile string) {
	switch {
	case profile == "small":
		t.Memory = 32 << 20
	case logProfiles[profile].LogChunk != 0:
		t.Memory = 512 << 20
	}
}

// check says what's wrong with the settings, if anything.
func (t *TraceSettings) check() error {
	switch {
	case t.SlowerThan < 0 || t.SlowerThan > 86400:
		return errors.New("slower than is 0 to 86,400 seconds")
	case t.Share < 0 || t.Share > 100:
		return errors.New("the share of the rest is 0 to 100 %")
	case t.Wait < 1 || t.Wait > 600:
		return errors.New("traces wait 1 to 600 seconds after their last span")
	case t.Memory < 1<<20:
		return errors.New("waiting spans need at least 1 MB of memory")
	case len(t.Services) > 1000:
		return errors.New("at most 1,000 services with shares of their own")
	}
	for svc, share := range t.Services {
		if !okLabel(svc) {
			return fmt.Errorf("service %q: a name of 1 to 128 bytes", svc)
		}
		if share < 0 || share > 100 {
			return fmt.Errorf("service %s: its share is 0 to 100 %%", svc)
		}
	}
	return nil
}

// errUnchanged returned from an update function skips saving.
var errUnchanged = errors.New("unchanged")

type store struct {
	dir  string
	mu   sync.Mutex
	s    *State
	lock *os.File
	pg   *pgState // the state is in PostgreSQL (-db, pgstate.go); nil: in state.json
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
	s := &State{Rules: defaultRules, Login: LoginSettings{AutoLogin: true, CreateUsers: true},
		Backup: BackupSettings{Every: "daily", MaxAge: 30 * 24 * 3600, Limit: 7}, History: defaultHistory, ObjStore: defaultObjectStore,
		Audit: AuditSettings{Keep: 365 * 24 * 3600}, Cluster: ClusterSettings{Replicas: 3, Storage: "local"}, Traces: defaultTraces}
	s.History.Stages = slices.Clone(defaultHistory.Stages)
	s.History.Rules = map[string]HistoryRule{}
	if b != nil {
		if err := json.Unmarshal(b, s); err != nil {
			return nil, err
		}
		p := logProfiles[s.Rules.Profile]
		if !bytes.Contains(b, []byte(`"logChunkAge"`)) && p.LogChunkAge != 0 {
			s.Rules.LogChunkAge = p.LogChunkAge // rules saved before the chunk age take their profile's
		}
		if !bytes.Contains(b, []byte(`"logFastFor"`)) && p.LogChunk != 0 {
			s.Rules.LogFastFor = p.LogFastFor // and before how long chunks stay fast
		}
		if !bytes.Contains(b, []byte(`"queryRecent"`)) && p.LogChunk != 0 {
			s.Rules.QueryRecent = p.QueryRecent // and before the newest parts' counts
		}
		if !bytes.Contains(b, []byte(`"maxRecords"`)) && p.LogChunk != 0 {
			s.Rules.MaxRecords = p.MaxRecords // and before module records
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
	if s.Tokens == nil {
		s.Tokens = map[string]*APIToken{}
	}
	if s.Groups == nil {
		s.Groups = map[string]*Group{}
	}
	if s.History.Rules == nil {
		s.History.Rules = map[string]HistoryRule{}
	}
	if len(s.Orgs) > 0 && b != nil { // own history settings saved before spans and profiles take the server's times for them
		var raw struct {
			Orgs map[string]struct {
				History json.RawMessage `json:"history"`
			} `json:"orgs"`
		}
		json.Unmarshal(b, &raw)
		for k, o := range s.Orgs {
			if o != nil && o.History != nil && signalTimesLeftOut(raw.Orgs[k].History) {
				o.History = o.History.withSignalTimes(&s.History)
			}
		}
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
	if st.pg != nil {
		return st.pgUpdate(fn)
	}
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
