package unidash

// The agent protocol uses two long HTTP requests per agent, so it works through any reverse proxy:
//
//   POST /api/agent/connect  The agent sends its module manifests; the response stays open and
//                            carries commands to the agent, one JSON object per line ({} = ping,
//                            {"config":{...}} = module settings and {"agent":{...}} = what the
//                            built-in agent module sends, both sent first and after every change).
//   POST /api/agent/upload   The request body stays open and carries everything the modules
//                            print, one line per message: "<module>\t<json>", "!<module>\t<error
//                            as JSON string>" or "#<action id>\t<result>". Empty lines are heartbeats.
//                            A message printed while the server couldn't be reached comes as
//                            "<module>@<ms ago>\t<json>", to a server whose setup says {"stamps": true}.
//
// Log modules' messages are kept on the agent's disk until the server confirms it saved them:
// {"ack": n} says the first n log messages of this session are safe (see spool.go).

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type agentCommand struct {
	ID      string                  `json:"id,omitempty"`
	Module  string                  `json:"module,omitempty"`
	Action  string                  `json:"action,omitempty"`
	Args    map[string]string       `json:"args,omitempty"`
	Refresh bool                    `json:"refresh,omitempty"`
	Config  map[string]*AgentModule `json:"config,omitempty"`
	Agent   *AgentSetup             `json:"agent,omitempty"`
	Info    bool                    `json:"info,omitempty"`   // answer with the built-in module's data now
	Fields  []string                `json:"fields,omitempty"` // for Info; nil = the standing selection
	Pin     string                  `json:"pin,omitempty"`    // the server's HTTPS key, sent to agents on plain HTTP
	Ack     int64                   `json:"ack,omitempty"`    // this many of the session's log messages are saved
	Stamps  bool                    `json:"stamps,omitempty"` // with Agent: the server takes "<module>@<ms ago>" (agent.put)

	// The fleet (fleet.go, selfupdate.go): install a module at a version, roll a module back, update the agent itself.
	Install   string `json:"install,omitempty"`
	Version   string `json:"version,omitempty"`
	Rollback  string `json:"rollback,omitempty"`
	Uninstall string `json:"uninstall,omitempty"`
	Update    string `json:"update,omitempty"`
	Revert    string `json:"revert,omitempty"` // back to this version, the binary it kept
	SHA256    string `json:"sha256,omitempty"` // for Revert: the kept binary's

	Term *agentTerm `json:"term,omitempty"` // a terminal's opening, input or closing (terminal.go)
}

// ---- server side

type agentConn struct {
	name   string
	addr   string // the agent's IP address, as this server sees it
	mods   map[string]*Manifest
	feeds  map[string]*feed
	cmds   chan []byte
	kicked chan struct{}
	once   sync.Once
	rx     atomic.Int64
	bye    atomic.Pointer[string] // why the agent said it is leaving, if it did
	rules  *atomic.Pointer[Rules]
	acks   ackQueue
	binSum string // the sha256 of the agent's binary, as it said (fleet.go: what a roll-back goes back to)
	// spoolsAll: the agent said its spool also keeps the messages of modules with traces or profiles; older
	// agents keep only log modules' there, and acks must count what they count.
	spoolsAll bool
}

// acked says whether the agent keeps a module's messages in its spool until they're confirmed, so they count for acks.
func (c *agentConn) acked(m *Manifest) bool { return m.Logs != nil || c.spoolsAll && m.spools() }

// ackQueue keeps, for an agent's session, each log message's place and the log store seq it
// waits for, so the server can tell the agent how many are saved.
type ackQueue struct {
	mu   sync.Mutex
	n    int64      // log messages received this session
	q    [][2]int64 // [message number, seq] not confirmed yet, oldest first
	done int64      // messages confirmed as saved
	told int64      // the last count sent to the agent
}

func (q *ackQueue) add(seq int64) {
	q.mu.Lock()
	q.n++
	q.q = append(q.q, [2]int64{q.n, seq})
	q.mu.Unlock()
}

// ready returns how many messages are saved, now that the store has committed up to seq, and
// whether that's news for the agent.
func (q *ackQueue) ready(committed int64) (int64, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := 0
	for i < len(q.q) && q.q[i][1] <= committed {
		q.done = q.q[i][0]
		i++
	}
	q.q = q.q[i:]
	news := q.done > q.told
	q.told = q.done
	return q.done, news
}

// lost says whether a message not confirmed yet was lost (cluster mode: its write missed its quorum).
func (q *ackQueue) lost(failed func(seq int64) bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.ContainsFunc(q.q, func(m [2]int64) bool { return failed(m[1]) })
}

func (c *agentConn) kick() { c.once.Do(func() { close(c.kicked) }) }

func (c *agentConn) send(cmd any) error {
	b, _ := json.Marshal(cmd)
	select {
	case c.cmds <- append(b, '\n'):
		return nil
	default:
		return errors.New("agent is busy")
	}
}

func (c *agentConn) sendSetup(a *AgentInfo) {
	set := a.setup(c.name)
	set.Acks = true
	if c.rules != nil {
		set.Spool = c.rules.Load().AgentSpool
	}
	if err := c.send(agentCommand{Agent: set, Stamps: true}); err != nil {
		log.Printf("agent %s: setup not sent: %v", c.name, err)
	}
}

// sendConfig sends the agent its module settings. Not with omitempty: an empty config is news too.
func (c *agentConn) sendConfig(cfg map[string]*AgentModule) {
	if cfg == nil {
		cfg = map[string]*AgentModule{}
	}
	if err := c.send(map[string]any{"config": cfg}); err != nil {
		log.Printf("agent %s: settings not sent: %v", c.name, err)
	}
}

// defineFromAgent defines module id's history tables from an agent's manifest m: not when the server has a copy of its
// own, which decides, nor for a module the agent says it can't run, and then only adding to them (logDB.defineAs).
func (s *Server) defineFromAgent(db *logDB, id string, m *Manifest) error {
	if s.mod(id) != nil || m.Blocked != "" {
		return nil
	}
	return db.defineAs(id, m, true)
}

func (s *Server) agentConnect(w http.ResponseWriter, r *http.Request) {
	_, name := s.bearer(r)
	if name == "" {
		http.Error(w, "unknown agent token", http.StatusUnauthorized)
		return
	}
	if s.drain.on.Load() {
		http.Error(w, "this UniDash instance is stopping: connect to another", http.StatusServiceUnavailable)
		return
	}
	var hello struct {
		Modules   map[string]*Manifest `json:"modules"`
		SpoolsAll bool                 `json:"spoolsAll"` // agents from before traces and profiles leave it out
		SHA256    string               `json:"sha256"`    // its binary's
	}
	if !readJSON(w, r, &hello) {
		return
	}
	c := &agentConn{name: name, addr: remoteHost(r), mods: map[string]*Manifest{}, feeds: map[string]*feed{},
		cmds: make(chan []byte, 64), kicked: make(chan struct{}), rules: &s.rules, spoolsAll: hello.SpoolsAll, binSum: clip(hello.SHA256, 64)}
	org := 1
	s.st.view(func(st *State) {
		if a := st.Agents[name]; a != nil {
			org = orgID(a.Org) // its feeds are its organization's (orgs.go), also those made before it was
		}
	})
	for id, m := range hello.Modules {
		if len(c.mods) >= 200 || !nameRe.MatchString(id) || m == nil || m.check(id) != nil {
			continue
		}
		c.mods[id] = m
		f := s.hub.ensureIn(org, name+"/"+id, id, true)
		f.setKeep(m.Keep)
		c.feeds[id] = f
		if db := s.hub.db.Load(); db != nil {
			if err := s.defineFromAgent(db, id, m); err != nil {
				log.Printf("log database: agent %s, module %s: %v", name, id, err)
			}
		}
		if ls := s.hub.logs.Load(); ls != nil && s.mod(id) == nil { // the server's own copy of a module decides
			ls.define(id, m)
			if db := s.hub.db.Load(); db != nil && m.Logs != nil {
				go func() { // not while the agent waits for its answer
					if err := migrateLogTables(db, ls, id); err != nil {
						log.Printf("log store: moving %s's old table: %v", id, err)
					}
				}()
			}
		}
	}
	names := slices.Sorted(maps.Keys(c.mods))
	var removed []string // modules it no longer has at all, not those it has but this server refuses
	s.st.update(func(st *State) error {
		a := st.Agents[name]
		if a == nil || slices.Equal(a.Modules, names) {
			return errUnchanged
		}
		for _, m := range a.Modules {
			if _, ok := hello.Modules[m]; !ok {
				removed = append(removed, m)
			}
		}
		na := *a
		na.Modules = names
		st.Agents[name] = &na
		return nil
	})
	for _, m := range removed {
		s.dropRecords(name + "/" + m) // records.go
	}

	s.mu.Lock()
	if old := s.agents[name]; old != nil {
		old.kick()
	}
	s.agents[name] = c
	s.mu.Unlock()
	var cfg map[string]*AgentModule
	s.st.view(func(st *State) {
		a := st.Agents[name]
		if a != nil {
			cfg = a.Config
		}
		c.sendConfig(cfg) // under the store's lock, like later changes, so they arrive in order
		c.sendSetup(a)
	})
	if s.pin != "" && r.TLS == nil {
		c.send(agentCommand{Pin: s.pin}) // installed before HTTPS: invite it over
	}
	for id, f := range c.feeds {
		s.showTurnedOff(f, disabled(cfg, id))
	}
	s.agentUp(c)
	log.Printf("agent %s connected with modules %v", name, names)
	defer func() {
		c.kick() // also ends the upload
		s.mu.Lock()
		current := s.agents[name] == c
		if current {
			delete(s.agents, name)
		}
		s.mu.Unlock()
		if current {
			for _, f := range c.feeds {
				s.hub.setStatus(f, true, "")
			}
			s.agentDown(c)
			log.Printf("agent %s disconnected", name)
		}
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	rc := http.NewResponseController(w)
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	acks := time.NewTicker(time.Second)
	defer acks.Stop()
	msg := []byte("{}\n")
	for {
		if msg != nil {
			rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := w.Write(msg); err != nil || rc.Flush() != nil {
				return
			}
		}
		msg = nil // written once: an ack tick with no news writes nothing, never the last command again
		select {
		case <-r.Context().Done():
			return
		case <-c.kicked:
			return
		case <-s.ending(): // draining, or stopping: the agent moves to its next address
			return
		case msg = <-c.cmds:
		case <-ping.C:
			msg = []byte("{}\n")
		case <-acks.C:
			committed := int64(math.MaxInt64) // without a log store there's nothing to wait for
			if ls := s.hub.logs.Load(); ls != nil {
				var failed func(int64) bool
				if committed, failed = ls.saved(); failed != nil && c.acks.lost(failed) {
					log.Printf("agent %s: log lines didn't reach enough ingesters; ending its session so it sends them again", name)
					return
				}
			}
			n, news := c.acks.ready(committed)
			if !news {
				continue
			}
			msg, _ = json.Marshal(agentCommand{Ack: n})
			msg = append(msg, '\n')
		}
	}
}

func (s *Server) agentUpload(w http.ResponseWriter, r *http.Request) {
	_, name := s.bearer(r)
	s.mu.Lock()
	c := s.agents[name]
	s.mu.Unlock()
	if name == "" || c == nil {
		http.Error(w, "connect first", http.StatusConflict)
		return
	}
	body := &meter{r: r.Body, s: s, c: c, rc: http.NewResponseController(w), start: time.Now()}
	limit := s.rule().MaxMessage + 128 // room for the module name
	eachLine(bufio.NewReaderSize(body, 64<<10), limit, func(line []byte, tooLong bool) bool {
		select {
		case <-c.kicked:
			return false
		default:
		}
		if tooLong {
			mod, _, _ := bytes.Cut(line, []byte{'\t'})
			mod, _, _ = bytes.Cut(mod, []byte{'@'}) // a late one's tag says when
			if f := c.feeds[string(mod)]; f != nil {
				s.hub.setStatus(f, false, fmt.Sprintf("dropped a message over the %d byte limit", limit-128))
			}
			return true
		}
		s.ingest(c, line)
		return true
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ingest(c *agentConn, line []byte) {
	tag, payload, ok := bytes.Cut(line, []byte{'\t'})
	if !ok || len(tag) == 0 {
		return
	}
	switch tag[0] {
	case '#':
		if ch, ok := s.pending.LoadAndDelete(string(tag[1:])); ok {
			ch.(chan []byte) <- bytes.Clone(payload)
		}
	case '%':
		s.termFrame(c, string(tag[1:]), payload) // terminal.go
	case '!':
		id, off := string(tag[1:]), false
		s.st.view(func(st *State) { off = st.Agents[c.name] != nil && disabled(st.Agents[c.name].Config, id) })
		if f := c.feeds[id]; f != nil && !off { // a turned-off module's feed keeps saying so
			var msg string
			json.Unmarshal(payload, &msg)
			s.hub.setStatus(f, false, clip(msg, 2000))
		}
	default:
		id, ago, late := bytes.Cut(tag, []byte{'@'})
		f := c.feeds[string(id)]
		when, ok := lateTime(ago, late)
		if f == nil || !ok {
			return
		}
		seq := s.hub.publishAt(f, toJSON(payload), when)
		if m := c.mods[string(id)]; c.acked(m) { // the agent keeps it until told it's saved
			c.acks.add(seq)
		}
	}
}

// lateMax is how long ago an agent may say a message was printed; one older is dropped. The history and the log store
// take any past time (retention deletes what's past it later), but an agent's queue holds days at most: an older one
// comes from a broken or hostile agent, rewriting history that's settled.
const lateMax = 7 * 24 * time.Hour

// lateTime is when, in Unix ns, a message an agent sent "<ms> ago" was printed (0: now, also for one that says it's
// later than now), and false for one older than lateMax.
func lateTime(ago []byte, late bool) (int64, bool) {
	ms, err := strconv.ParseInt(string(ago), 10, 64)
	switch {
	case !late || err != nil || ms <= 0:
		return 0, true
	case ms > lateMax.Milliseconds():
		return 0, false
	}
	return time.Now().UnixNano() - ms*int64(time.Millisecond), true
}

// agentAction asks the agent to run an action and waits for its result.
func (s *Server) agentAction(ctx context.Context, c *agentConn, module, action string, args map[string]string) (string, error) {
	b, err := s.ask(ctx, c, agentCommand{Module: module, Action: action, Args: args}, 70*time.Second)
	if err != nil {
		return "", err
	}
	var res struct {
		OK     bool
		Output string
	}
	json.Unmarshal(b, &res)
	if !res.OK {
		return "", errors.New(res.Output)
	}
	return res.Output, nil
}

var errNoAnswer = errors.New("the agent didn't answer in time")

// ask sends the agent a command with a new id and waits for the result frame with that id.
func (s *Server) ask(ctx context.Context, c *agentConn, cmd agentCommand, wait time.Duration) ([]byte, error) {
	cmd.ID = rand.Text()
	ch := make(chan []byte, 1)
	s.pending.Store(cmd.ID, ch)
	defer s.pending.Delete(cmd.ID)
	if err := c.send(cmd); err != nil {
		return nil, err
	}
	select {
	case b := <-ch:
		return b, nil
	case <-c.kicked:
		return nil, errOffline
	case <-time.After(wait):
		return nil, errNoAnswer
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// meter counts what an agent uploads and slows the upload down to the MaxRate rule.
// Slowing down (rather than dropping) pushes back through TCP to the agent, and from there to
// the module's script, so nothing is lost.
type meter struct {
	r     io.Reader
	s     *Server
	c     *agentConn
	rc    *http.ResponseController
	start time.Time
	n     int64
}

func (m *meter) Read(p []byte) (int, error) {
	m.rc.SetReadDeadline(time.Now().Add(45 * time.Second)) // agents send a heartbeat every 15s
	n, err := m.r.Read(p)
	m.c.rx.Add(int64(n))
	if rate := m.s.rule().MaxRate; rate > 0 {
		m.n += int64(n)
		ahead := time.Duration(float64(m.n)/float64(rate)*float64(time.Second)) - time.Since(m.start)
		if ahead > 0 {
			time.Sleep(ahead)
		} else if ahead < -time.Second {
			m.start, m.n = time.Now(), 0 // don't let a quiet minute buy a huge burst
		}
	}
	return n, err
}

// ---- the agent

type agent struct {
	targets []agentTarget // the server's addresses, in order of preference
	tmu     sync.RWMutex  // guards targets while addTargets appends to it (roles.go)
	cur     atomic.Int32  // the one in use
	back    atomic.Int32  // an earlier one that answers again, to move back to; -1 for none
	token   string
	ctx     context.Context
	mods    map[string]*Module
	env     []string
	out     chan []byte             // frames for the upload
	cfgPath string                  // where the last config from the server is saved; "" for nowhere
	cfg     map[string]*AgentModule // the last config; only the goroutine in run touches it
	runs    map[string]*agentRun    // running modules; only the goroutine in run changes it, under runsMu
	runsMu  sync.Mutex
	wg      sync.WaitGroup

	configured bool // the modules went by a config, the server's or the saved one; only the goroutine in run touches it

	started  time.Time
	setup    atomic.Pointer[AgentSetup] // what the built-in agent module sends, and how often
	wake     chan struct{}              // makes the built-in module send now
	online   atomic.Bool
	sent     atomic.Int64 // bytes uploaded since the agent started
	received atomic.Int64 // bytes of commands received from the server since the agent started
	status   atomic.Value // the agent module's "status": "running" until it leaves
	moving   atomic.Bool  // checking the server's HTTPS
	restart  func()       // stops the agent and starts it again; nil in tests
	policy   string       // the local policy file, checked again before the fleet installs anything
	fleetMu  sync.Mutex   // one install or update at a time

	mu   sync.Mutex
	errs map[string]string // modules failing right now, re-sent on every new session

	spool     *spool       // log modules' lines until the server has them; nil without a state folder
	acked     chan int64   // the server's latest {"ack": n}, for write
	setupSeen atomic.Bool  // this session's setup has come: whether the server confirms lines is known
	stamps    atomic.Bool  // this session's server saves a message at the time it says it was printed (put)
	queued    atomic.Int64 // bytes of frames in out, up to agentQueueBytes

	seen     map[string]bool // the last commands' ids, so a repeated one is ignored; only handle uses them
	seenList []string

	terms sync.Map // open terminals: id → *agentTermProc (terminal.go)

	ipMu sync.Mutex // the public address, cached
	ip   string
	ipAt time.Time
}

// An agentTarget is one of the agent's server addresses.
type agentTarget struct {
	from   string       // as configured
	url    string       // where it is: https:// once the server moved it there (lifecycle.go)
	client *http.Client // checks this address's pin, if it has one

	noAgents bool // a cluster instance that sent the agent to its ingesters instead
}

func (a *agent) target() *agentTarget { return a.targetAt(a.cur.Load()) }

func (a *agent) targetAt(i int32) *agentTarget {
	a.tmu.RLock()
	defer a.tmu.RUnlock()
	return &a.targets[i]
}

// agentRun is a module running with these settings.
type agentRun struct {
	*runner
	settings map[string]string
	stop     context.CancelFunc
	keep     atomic.Pointer[[]string] // the top-level keys its messages keep; none = all of the message
}

var agentClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	ForceAttemptHTTP2:     true,
}}

func agentCmd(args []string) {
	exe, _ := ownBinary()
	pending := exe != "" && startPending(exe, execAgent) // first: a new binary that keeps crashing goes back here
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	server := fs.String("server", os.Getenv("UNIDASH_SERVER"), "server URL, or several separated by commas to fail over between")
	token := fs.String("token", os.Getenv("UNIDASH_TOKEN"), "agent token")
	dir := fs.String("modules", "modules", "modules directory")
	policy := fs.String("policy", defaultPolicy, "local policy file")
	pin := fs.String("pin", os.Getenv("UNIDASH_PIN"), "the server's key pin (sha256/...), for its self-signed certificate; one per server address, or one for all")
	fs.Parse(args)
	from := serverList(*server)
	if len(from) == 0 || *token == "" {
		log.Fatal("set the server URL and token (-server and -token, or UNIDASH_SERVER and UNIDASH_TOKEN)")
	}
	pins := strings.Split(*pin, ",")
	if len(pins) > 1 && len(pins) != len(from) {
		log.Fatal("give one pin, or one per server address in the same order")
	}
	urls, clients := make([]string, len(from)), make([]*http.Client, len(from))
	for i, f := range from {
		url, p := f, strings.TrimSpace(pins[min(i, len(pins)-1)])
		if p == "" {
			url, p = loadSavedServer(f) // moved to HTTPS earlier
		}
		urls[i], clients[i] = url, agentClient
		if p != "" {
			if !strings.HasPrefix(url, "https://") {
				log.Fatalf("a pin needs an https:// server URL, not %s", url)
			}
			t := agentClient.Transport.(*http.Transport).Clone()
			t.TLSClientConfig = pinnedTLS(p)
			clients[i] = &http.Client{Transport: t}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	mods, _ := loadAll(*dir, agentInstalledDir(), "agent", *policy)
	a := newAgent(ctx, strings.Join(urls, ","), *token, mods)
	a.policy = *policy
	for i := range a.targets {
		a.targets[i].from, a.targets[i].client = from[i], clients[i]
	}
	var restarting atomic.Bool
	a.restart = func() {
		restarting.Store(true)
		a.leave("restart")
		cancel()
	}
	if os.Getenv(updateCheckEnv) != "" || pending { // just updated in place (selfupdate.go)
		os.Unsetenv(updateCheckEnv)
		go a.watchUpdate(exe + ".old")
	}
	if why := os.Getenv(updateFailedEnv); why != "" { // just went back to the binary it had
		os.Unsetenv(updateFailedEnv)
		go a.reportUpdateFailed(why)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		a.leave(stopReason())
		cancel()
	}()
	a.run()
	if restarting.Load() {
		reexec()
	}
}

// serverList splits a list of server addresses separated by commas.
func serverList(s string) []string {
	var out []string
	for _, u := range strings.Split(s, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// newAgent makes an agent for one server address, or several separated by commas.
func newAgent(ctx context.Context, server, token string, mods map[string]*Module) *agent {
	a := &agent{token: token, ctx: ctx, mods: mods,
		out: make(chan []byte, 4096), runs: map[string]*agentRun{}, errs: map[string]string{}, acked: make(chan int64, 1),
		started: time.Now(), wake: make(chan struct{}, 1)}
	for _, u := range serverList(server) {
		a.targets = append(a.targets, agentTarget{from: u, url: u, client: agentClient})
	}
	a.back.Store(-1)
	modURL := server
	if strings.HasPrefix(server, "https://") || len(a.targets) > 1 { // through the agent, which knows which address works
		u, err := a.moduleProxy()
		if err != nil {
			log.Printf("modules can't reach the server: %v", err)
		}
		modURL = u
	}
	a.env = append(baseEnv(modURL, token, "agent"), "UNIDASH_SERVERS="+server) // the server's own addresses, which $UNIDASH_URL may proxy (the firewall's protection)
	a.setup.Store(&AgentSetup{Every: 30})
	a.status.Store("running")
	for id, m := range mods {
		if m.Blocked != "" {
			a.errs[id] = m.Blocked // sent on connecting, so its widgets say why
			log.Printf("module %s can't run: %s", id, m.Blocked)
		}
	}
	if dir := stateDir(); dir != "" {
		a.cfgPath = filepath.Join(dir, "config.json")
		sp, err := newSpool(filepath.Join(dir, "spool"), defaultRules.AgentSpool)
		if err != nil {
			log.Printf("log lines won't be kept while the server is away: %v", err)
		}
		a.spool = sp
	}
	return a
}

// run keeps a session with the server going, starting the modules as its config says, or as the last saved one says
// when the first try to reach it fails (loop), and waits for the modules to stop once the agent's context ends. Not
// before that first try: a module that reads its records at start would find none on a server it hasn't told yet.
func (a *agent) run() {
	a.loadConfig() // the built-in module's setup, for its first report
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.report()
	}()
	a.loop()
	a.wg.Wait()
}

// configure applies the server's config to the local modules (other ids are ignored): a turned-off
// module stops, the others start, or restart when their settings changed.
func (a *agent) configure(cfg map[string]*AgentModule) {
	a.cfg, a.configured = cfg, true
	for id, m := range a.mods {
		mc, run := cfg[id], a.runs[id]
		if mc == nil {
			mc = &AgentModule{}
		}
		if mc.Disabled || m.Blocked != "" {
			if run != nil {
				run.stop()
				a.runsMu.Lock()
				delete(a.runs, id)
				a.runsMu.Unlock()
				a.moduleChanged()
			}
			continue
		}
		set, err := checkSettings(&m.Manifest, mc.Settings, movedOf(&m.Manifest, mc.Settings), "agent")
		if err != nil {
			log.Printf("module %s: ignoring its settings from the server: %v", id, err)
		}
		if run == nil || err == nil && !maps.Equal(run.settings, set) {
			a.start(id, m, set, mc.Fields)
		} else {
			run.keep.Store(&mc.Fields)
		}
	}
}

// start (re)starts a module with these settings, keeping only these keys of its messages (none = all).
func (a *agent) start(id string, m *Module, settings map[string]string, keep []string) {
	if old := a.runs[id]; old != nil {
		old.stop()
	}
	ctx, stop := context.WithCancel(a.ctx)
	run := &agentRun{settings: settings, stop: stop}
	run.keep.Store(&keep)
	env := m.env(a.env, settings)
	if dir := stateDir(); dir != "" { // a folder of its own, for what it keeps between runs
		if d := filepath.Join(dir, "modules", id); os.MkdirAll(d, 0o700) == nil {
			env = append(env, "UNIDASH_STATE="+d)
		}
	}
	r := newRunner(m, env, func() int { return 16 << 20 },
		func(line []byte) {
			if k := run.keep.Load(); len(*k) > 0 {
				line = keepFields(line, *k)
			}
			if !m.spools() {
				a.send(ctx, frame(a.tag(id), line))
				return
			}
			b := frame(id, line)
			if m.Logs != nil {
				b = frame(id, stampLog(line, m.Logs, time.Now()))
			}
			if a.spool == nil {
				a.send(ctx, b)
				return
			}
			a.spool.push(b)
		},
		func(msg string) {
			a.mu.Lock() // held while sending, so a re-sent error can't overtake a newer one
			defer a.mu.Unlock()
			if ctx.Err() == nil { // a stopped runner no longer speaks for the module
				a.errs[id] = msg
				a.sendError(ctx, id, msg)
			}
		})
	r.changed = a.moduleChanged
	run.runner = r
	a.runsMu.Lock()
	a.runs[id] = run
	a.runsMu.Unlock()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.mu.Lock()
		if a.errs[id] != "" { // from the old settings
			a.errs[id] = ""
			a.sendError(ctx, id, "")
		}
		a.mu.Unlock()
		r.run(ctx)
	}()
}

// loadConfig reads the config saved last, so a turned-off module stays off while the server is
// unreachable. It also applies the saved setup of the built-in module.
func (a *agent) loadConfig() (cfg map[string]*AgentModule) {
	if a.cfgPath == "" {
		return nil
	}
	b, err := os.ReadFile(a.cfgPath)
	if err == nil {
		err = json.Unmarshal(b, &cfg)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("saved settings: %v", err)
		return nil
	}
	var saved struct {
		Agent *AgentSetup `json:"_agent"`
	}
	if json.Unmarshal(b, &saved) == nil && saved.Agent != nil {
		a.setup.Store(saved.Agent)
	}
	delete(cfg, "_agent")
	return cfg
}

// saveConfig saves the module config and, under "_agent" (never a module id), the built-in module's setup.
func (a *agent) saveConfig() {
	if a.cfgPath == "" {
		return
	}
	all := map[string]any{"_agent": a.setup.Load()}
	for id, mc := range a.cfg {
		all[id] = mc
	}
	b, _ := json.Marshal(all)
	if err := writeAtomic(a.cfgPath, b); err != nil {
		log.Printf("saving settings: %v", err)
	}
}

func (a *agent) sendError(ctx context.Context, id, msg string) {
	b, _ := json.Marshal(msg)
	a.send(ctx, frame("!"+id, b))
}

func frame(tag string, payload []byte) []byte {
	b := make([]byte, 0, len(tag)+len(payload)+2)
	b = append(append(append(b, tag...), '\t'), payload...)
	return append(b, '\n')
}

// agentQueueBytes is the most the frames waiting for the upload may take, besides being at most 4096 (out): enough for
// a long outage, and still little for a Pi.
const agentQueueBytes = 16 << 20

// send queues a frame. While the server is unreachable the queue fills up, to 4096 frames or agentQueueBytes, and
// then modules wait, until ctx ends.
func (a *agent) send(ctx context.Context, b []byte) {
	for q := a.queued.Load(); q > 0 && q+int64(len(b)) > agentQueueBytes; q = a.queued.Load() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond): // a full queue is rare, so it looks again rather than being woken
		}
	}
	a.queued.Add(int64(len(b)))
	select {
	case a.out <- b:
	case <-ctx.Done():
		a.queued.Add(-int64(len(b)))
	}
}

// tag is the tag of a frame of module id's message, printed now: while the server can't be reached, with when, as
// the agent's monotonic milliseconds, for put to say how long ago.
func (a *agent) tag(id string) string {
	if a.online.Load() {
		return id
	}
	return id + "@" + strconv.FormatInt(time.Since(a.started).Milliseconds(), 10)
}

// put writes a frame from out to the upload. One a module printed while the server couldn't be reached says how many
// milliseconds ago ("<module>@<ms>"), to a server that saves it at that time; another server gets it without.
func (a *agent) put(w *bufio.Writer, f []byte) {
	a.queued.Add(-int64(len(f)))
	tag, rest, _ := bytes.Cut(f, []byte{'\t'})
	id, at, late := bytes.Cut(tag, []byte{'@'}) // module ids and action ids have no @
	if !late {
		w.Write(f)
		return
	}
	w.Write(id)
	if ms, err := strconv.ParseInt(string(at), 10, 64); err == nil && a.stamps.Load() {
		fmt.Fprintf(w, "@%d", max(time.Since(a.started).Milliseconds()-ms, 0)) // the monotonic clock: a wrong wall clock doesn't matter
	}
	w.WriteByte('\t')
	w.Write(rest)
}

// loop keeps a session with the server going. When one ends, it moves on to the next address
// after a second, and backs off only once every address failed; an earlier address that answers
// again is taken right away (see watchEarlier).
func (a *agent) loop() {
	delay := time.Second
	for a.ctx.Err() == nil {
		start := time.Now()
		was := a.target().url
		err := a.session()
		if a.ctx.Err() != nil {
			return
		}
		if !a.configured { // it can't reach the server: so a turned-off module stays off meanwhile
			a.configure(a.loadConfig())
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		wait, backoff := delay, true
		if back := a.back.Swap(-1); back >= 0 {
			a.cur.Store(back)
			wait, backoff = 0, false
		} else if n := int32(len(a.targets)); n > 1 {
			next := (a.cur.Load() + 1) % n
			a.cur.Store(next)
			if next != 0 {
				wait, backoff = time.Second, false
			}
		}
		log.Printf("disconnected from %s: %v (trying %s in %s)", was, err, a.target().url, wait)
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(wait):
		}
		if backoff {
			delay = min(delay*2, 30*time.Second)
		}
	}
}

// failBackEvery is how often an agent on a later address checks whether an earlier one is back.
var failBackEvery = 5 * time.Minute

// watchEarlier checks every few minutes whether an address before cur answers again, and if one
// does, ends the session so the agent moves back to it. The spool covers the switch.
func (a *agent) watchEarlier(ctx context.Context, cur int32, cancel context.CancelCauseFunc) {
	tick := time.NewTicker(failBackEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for i := range cur {
			if t := a.targetAt(i); a.takesAgents(i) && a.answers(ctx, t) {
				a.back.Store(i)
				cancel(fmt.Errorf("%s answers again", t.url))
				return
			}
		}
	}
}

// answers says whether the server at t is up: it answers at all (through its pin check, if any),
// short of a proxy saying it's down.
func (a *agent) answers(ctx context.Context, t *agentTarget) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", t.url+"/api/me", nil)
	resp, err := t.client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode < 500
}

func (a *agent) request(ctx context.Context, t *agentTarget, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", t.url+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	return t.client.Do(req)
}

func (a *agent) session() error {
	ctx, cancel := context.WithCancelCause(a.ctx)
	defer cancel(nil)
	manifests := map[string]*Manifest{"agent": {Name: "Agent", Version: version, Keep: 1, Size: [2]int{4, 3}}}
	for id, m := range a.mods {
		manifests[id] = &m.Manifest
	}
	hello, _ := json.Marshal(map[string]any{"modules": manifests, "spoolsAll": true, "sha256": ownSum()}) // modules with traces or profiles spool too
	t := a.target()
	resp, err := a.request(ctx, t, "/api/agent/connect", bytes.NewReader(hello))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10)) // room for a cluster's list of ingesters
		if resp.StatusCode == http.StatusServiceUnavailable && a.addTargets(b) {
			return errors.New("this cluster instance doesn't take agents; trying its ingesters")
		}
		return fmt.Errorf("server said %s: %s", resp.Status, clip(strings.TrimSpace(string(b)), 512))
	}
	log.Printf("connected to %s", t.url)
	if i := a.cur.Load(); i > 0 {
		go a.watchEarlier(ctx, i, cancel)
	}
	a.online.Store(true)
	defer a.online.Store(false)
	a.setupSeen.Store(false)

	pr, pw := io.Pipe()
	go func() {
		resp, err := a.request(ctx, t, "/api/agent/upload", pr)
		if err == nil {
			resp.Body.Close()
			err = fmt.Errorf("upload ended: %s", resp.Status)
		}
		cancel(err)
	}()
	go func() { cancel(a.write(ctx, pw)) }()
	go func() { // the server forgets errors when an agent reconnects
		a.mu.Lock()
		defer a.mu.Unlock()
		for id, msg := range a.errs {
			if msg != "" {
				a.sendError(ctx, id, msg)
			}
		}
	}()

	watchdog := time.AfterFunc(45*time.Second, func() { cancel(errors.New("no word from the server for 45s")) })
	defer watchdog.Stop()
	dec := json.NewDecoder(readCounter{resp.Body, &a.received})
	for {
		var c agentCommand
		if err := dec.Decode(&c); err != nil {
			cancel(err)
			return context.Cause(ctx)
		}
		watchdog.Reset(45 * time.Second)
		a.handle(c)
	}
}

// write sends queued frames, batching whatever is waiting into one flush, once the session's setup came, and log
// modules' lines from the spool, starting again from the last confirmed one each session. Without confirmations from
// the server (an older one), lines count as safe once sent.
func (a *agent) write(ctx context.Context, pw *io.PipeWriter) error {
	defer pw.Close()
	bw := bufio.NewWriterSize(counter{pw, &a.sent}, 256<<10)
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	var spooled <-chan struct{}
	var inflight []spoolPos // ends of the session's log lines sent and not confirmed, oldest first
	var confirmed int64     // how many of the session's log lines the server confirmed
	if a.spool != nil {
		spooled = a.spool.notify
		a.spool.rewind()
	}
	waitSetup := time.NewTimer(50 * time.Millisecond)
	defer waitSetup.Stop()
	var out chan []byte // a.out once the setup came, which says whether the server takes late messages' times
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-heartbeat.C:
			bw.WriteByte('\n')
		case f := <-out:
			a.put(bw, f)
			for n := len(out); n > 0; n-- {
				a.put(bw, <-out)
			}
		case <-spooled:
		case <-waitSetup.C:
		case n := <-a.acked:
			if k := n - confirmed; k > 0 && k <= int64(len(inflight)) {
				a.spool.confirm(inflight[k-1])
				inflight, confirmed = inflight[k:], n
			}
		}
		if !a.setupSeen.Load() {
			waitSetup.Reset(50 * time.Millisecond)
		} else {
			out = a.out
		}
		if a.spool != nil && a.setupSeen.Load() && len(inflight) < 200_000 {
			frames, ends, err := a.spool.take(1 << 20)
			if err != nil {
				log.Printf("spool: %v", err)
			}
			for _, f := range frames {
				bw.Write(f)
			}
			if len(ends) > 0 {
				if a.setup.Load().Acks {
					inflight = append(inflight, ends...)
				} else {
					a.spool.confirm(ends[len(ends)-1])
				}
				select { // there may be more: come round again
				case a.spool.notify <- struct{}{}:
				default:
				}
			}
		}
		if err := bw.Flush(); err != nil {
			return err
		}
	}
}

// seenCommands is how many command ids an agent remembers to ignore repeats of.
const seenCommands = 1000

// repeated says whether a command with this id came already (and remembers it if not): a command runs once, even when
// it arrives twice. Sessions come one at a time, so only one goroutine calls it.
func (a *agent) repeated(id string) bool {
	if id == "" || a.seen[id] {
		return id != ""
	}
	if a.seen == nil {
		a.seen = map[string]bool{}
	}
	a.seen[id] = true
	a.seenList = append(a.seenList, id)
	if len(a.seenList) > seenCommands {
		delete(a.seen, a.seenList[0])
		a.seenList = a.seenList[1:]
	}
	return false
}

func (a *agent) handle(c agentCommand) {
	if a.repeated(c.ID) {
		log.Printf("ignored command %s: it came already", c.ID)
		return
	}
	r := a.runs[c.Module]
	switch {
	case c.Config != nil:
		a.configure(c.Config)
		a.saveConfig()
	case c.Ack > 0:
		select { // only the latest count matters
		case <-a.acked:
		default:
		}
		a.acked <- c.Ack
	case c.Agent != nil:
		if c.Agent.Spool > 0 && a.spool != nil {
			a.spool.setMax(c.Agent.Spool)
		}
		a.setup.Store(c.Agent)
		a.stamps.Store(c.Stamps) // before setupSeen, which lets write go on
		a.setupSeen.Store(true)
		a.saveConfig()
		a.wakeReport() // the server sends this right after connecting, which is when the first report goes
	case c.Info:
		go a.answer(c.ID, c.Fields)
	case c.Pin != "":
		go a.moveToHTTPS(c.Pin)
	case c.Install != "":
		go func() { out, err := a.installModule(c.Install, c.Version); a.result(c.ID, out, err) }()
	case c.Rollback != "":
		go func() { out, err := a.rollbackModule(c.Rollback); a.result(c.ID, out, err) }()
	case c.Uninstall != "":
		go func() { out, err := a.uninstallModule(c.Uninstall); a.result(c.ID, out, err) }()
	case c.Update != "":
		go func() { out, err := a.updateAgent(c.Update, ""); a.result(c.ID, out, err) }()
	case c.Revert != "" && c.SHA256 != "":
		go func() { out, err := a.updateAgent(c.Revert, c.SHA256); a.result(c.ID, out, err) }()
	case c.Term != nil:
		a.terminal(c.Term)
	case c.Module == "": // ping
	case c.Module == "agent" && c.Refresh:
		a.wakeReport()
	case a.mods[c.Module] == nil:
		a.result(c.ID, "", errNotFound)
	case a.mods[c.Module].Blocked != "":
		a.result(c.ID, "", errors.New(a.mods[c.Module].Blocked))
	case r == nil:
		a.result(c.ID, "", errTurnedOff)
	case c.Refresh:
		r.wake()
	case c.Action != "":
		go func() {
			out, err := r.mod.act(a.ctx, r.env, c.Action, c.Args) // act checks the args again
			a.result(c.ID, out, err)
		}()
	}
}

func (a *agent) result(id, out string, err error) {
	if id == "" {
		return
	}
	if err != nil {
		out = err.Error()
	}
	b, _ := json.Marshal(map[string]any{"ok": err == nil, "output": out})
	a.send(a.ctx, frame("#"+id, b))
}
