package unidash

// The fleet: module versions and the agent's own version rolled out to agents, in stages. The server asks each agent
// of the current stage {"install": id, "version": v} or {"update": v} over its connection; the agent fetches the
// module's files or its new binary from the server over the same pinned connection, checks them against its own
// local policy (a trusted publisher's signature or root's approval for a module; "updates": "server" for itself),
// installs, and restarts. The server sees the result in the agent's next hello: the module, or the agent, at the new
// version. The first stage's agents have to come back healthy before the rest get it. See docs/catalog.md.

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// A Rollout is one module version, or one agent version, going out to chosen agents.
type Rollout struct {
	ID      string                   `json:"id"`
	Kind    string                   `json:"kind"`             // "module", "agent" (the agent itself) or "uninstall" (a module's installed copy, taken away)
	Module  string                   `json:"module,omitempty"` // kind module: which
	Version string                   `json:"version"`
	Target  string                   `json:"target"` // how the agents were picked, for people: "all agents", "tag web" or their names
	Agents  []string                 `json:"agents"` // in order: the first stage is the first First of them
	First   int                      `json:"first"`  // agents in the first stage; the rest go once those are healthy
	Stage   int                      `json:"stage"`  // 1, or 2 once the rest go too
	State   string                   `json:"state"`  // "running", "paused", "done", "failed" (over, no agent installed it), "rolling back" or "rolled back"
	Note    string                   `json:"note,omitempty"`
	Started int64                    `json:"started"`
	By      string                   `json:"by,omitempty"`
	Status  map[string]*RolloutAgent `json:"status"` // by agent; replaced, never changed in place

	// What goes out, as the instance that started it had it, so every instance of a cluster serves the same: the
	// module's moduleSum, or the agent binary's sha256 and size for each CPU.
	Sum      string                `json:"sum,omitempty"`
	Binaries map[string]releaseBin `json:"binaries,omitempty"`
}

type releaseBin struct {
	SHA256 string     `json:"sha256"`
	Size   int64      `json:"size"`
	Sig    *moduleSig `json:"sig,omitempty"` // a valid release signature, passed on to agents; nil for none
}

// RolloutAgent is how a roll-out went on one agent.
type RolloutAgent struct {
	// "" (not asked yet), "sent", "installed", "removed" (uninstalled), "refused", "failed", and while rolling back
	// "reverting" (an agent going back to its kept binary), "rolled back" or "rollback failed"
	State string `json:"state"`
	Error string `json:"error,omitempty"` // why it was refused or failed, or what the agent said
	T     int64  `json:"t,omitempty"`     // since when
	// Agent roll-outs: the version it had before, and its binary's sha256, which it keeps for a roll-back.
	From    string `json:"from,omitempty"`
	FromSum string `json:"fromSum,omitempty"`
}

// with returns a copy in another state, keeping what it came from.
func (a RolloutAgent) with(state, why string) *RolloutAgent {
	a.State, a.Error, a.T = state, clip(why, 500), time.Now().Unix()
	return &a
}

// active: the roll-out still has something to do (or may, once resumed).
func (r *Rollout) active() bool {
	return r.State == "running" || r.State == "paused" || r.State == "rolling back"
}

// inStage returns the agents the roll-out has reached so far.
func (r *Rollout) inStage() []string {
	if r.Stage >= 2 || r.First <= 0 || r.First >= len(r.Agents) {
		return r.Agents
	}
	return r.Agents[:r.First]
}

func (r *Rollout) status(name string) RolloutAgent {
	if st := r.Status[name]; st != nil {
		return *st
	}
	return RolloutAgent{}
}

// advance moves the roll-out on after its agents' states changed (old is how they were): a pause when an agent of
// any stage refuses or fails, the rest once the first stage is through (installed, or past a failure someone resumed
// after), and the end once every agent is done.
func (r *Rollout) advance(old map[string]*RolloutAgent) {
	final := func(names []string, states ...string) bool {
		return !slices.ContainsFunc(names, func(n string) bool { return !slices.Contains(states, r.status(n).State) })
	}
	switch r.State {
	case "running":
		for _, n := range r.Agents {
			if st := r.status(n); (st.State == "refused" || st.State == "failed") && (old[n] == nil || old[n].State != st.State) {
				r.State, r.Note = "paused", fmt.Sprintf("paused: %s %s (%s); resume to go on, or roll back", n, st.State, st.Error)
				return
			}
		}
		if r.Stage < 2 && final(r.inStage(), "installed", "removed", "refused", "failed") {
			r.Stage = 2
		}
		if r.Stage >= 2 && final(r.Agents, "installed", "removed", "refused", "failed") {
			r.State = "done"
			if !slices.ContainsFunc(r.Agents, func(n string) bool { st := r.status(n).State; return st == "installed" || st == "removed" }) {
				r.State, r.Note = "failed", "no agent took it"
			}
		}
	case "rolling back":
		done := []string{"", "refused", "rolled back", "rollback failed"}
		if r.Kind == "agent" {
			done = append(done, "failed") // it went back by itself, or never changed
		}
		if final(r.Agents, done...) {
			r.State = "rolled back"
		}
	}
}

// fleetRuntime is what the server is asking agents right now, so a slow agent isn't asked twice.
type fleetRuntime struct {
	mu   sync.Mutex
	busy map[string]bool // "<roll-out>/<agent>"
	sums map[string]releaseSum
}

type releaseSum struct {
	size int64
	mod  time.Time
	sum  string
}

// How long an agent has to come back at the new version once it said it's on it.
const (
	moduleTimeout = 3 * time.Minute
	agentTimeout  = 5 * time.Minute
)

// fleetLoop moves the roll-outs on every few seconds.
func (s *Server) fleetLoop() {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		s.fleetStep()
	}
}

// fleetStep looks at each active roll-out's agents connected to this server: those at the new version are installed,
// those not asked yet are asked, those that said yes and didn't come back in time failed.
func (s *Server) fleetStep() {
	var rolls []*Rollout
	s.st.view(func(st *State) {
		for _, r := range st.Rollouts {
			if r.State == "running" || r.State == "rolling back" {
				rolls = append(rolls, r)
			}
		}
	})
	s.mu.Lock()
	conns := maps.Clone(s.agents)
	s.mu.Unlock()
	now := time.Now()
	for _, r := range rolls {
		changes := map[string]*RolloutAgent{}
		for _, name := range r.inStage() {
			c, st := conns[name], r.status(name)
			if c == nil {
				continue // offline, or on another instance of a cluster, which looks after it
			}
			have, blocked := r.reported(c)
			late := now.Sub(time.Unix(st.T, 0)) > r.timeout()
			switch {
			case r.Kind == "uninstall":
				if st.State == "" {
					s.fleetAsk(r, name, c, agentCommand{Uninstall: r.Module}, st)
				}
			case r.State == "rolling back" && r.Kind == "module":
				if st.State == "sent" || st.State == "installed" || st.State == "failed" {
					s.fleetAsk(r, name, c, agentCommand{Rollback: r.Module}, st)
				}
			case r.State == "rolling back": // the agent itself: back to the binary it kept
				switch {
				case (st.State == "sent" || st.State == "installed") && st.From == "":
					changes[name] = st.with("rolled back", "it had this version before the roll-out")
				case (st.State == "sent" || st.State == "installed" || st.State == "reverting") && have == st.From:
					changes[name] = st.with("rolled back", "")
				case st.State == "sent" || st.State == "installed":
					s.fleetAsk(r, name, c, agentCommand{Revert: st.From, SHA256: st.FromSum}, st)
				case st.State == "reverting" && late:
					changes[name] = st.with("rollback failed", fmt.Sprintf("didn't come back at version %s within %s (still %s); it had said: %s",
						st.From, r.timeout(), cmp.Or(have, "unknown"), st.Error))
				}
			case have == r.Version && blocked == "":
				if st.State != "installed" {
					changes[name] = st.with("installed", "")
				}
			case have == r.Version:
				if st.State != "refused" {
					changes[name] = st.with("refused", blocked)
				}
			case st.State == "" && r.Kind == "agent":
				s.fleetAsk(r, name, c, agentCommand{Update: r.Version}, RolloutAgent{From: have, FromSum: c.binSum})
			case st.State == "":
				s.fleetAsk(r, name, c, agentCommand{Install: r.Module, Version: r.Version}, st)
			case st.State == "sent" && late:
				changes[name] = st.with("failed", fmt.Sprintf("didn't come back at version %s within %s (still %s); it had said: %s",
					r.Version, r.timeout(), cmp.Or(have, "without it"), st.Error))
			}
		}
		if len(changes) > 0 {
			s.editRollout(r.ID, func(r *Rollout) error {
				maps.Copy(r.Status, changes)
				return nil
			})
		}
	}
}

func (r *Rollout) timeout() time.Duration {
	if r.Kind == "agent" {
		return agentTimeout
	}
	return moduleTimeout
}

// reported is the version the agent connected with, of the module or of itself, and why its local policy blocks it.
func (r *Rollout) reported(c *agentConn) (version, blocked string) {
	id := r.Module
	if r.Kind == "agent" {
		id = "agent"
	}
	if m := c.mods[id]; m != nil {
		return m.Version, m.Blocked
	}
	return "", ""
}

// fleetAsk sends an agent a roll-out's command, unless it's already on its way, and records the answer on top of base.
func (s *Server) fleetAsk(r *Rollout, name string, c *agentConn, cmd agentCommand, base RolloutAgent) {
	key := r.ID + "/" + name
	s.fleet.mu.Lock()
	if s.fleet.busy == nil {
		s.fleet.busy = map[string]bool{}
	}
	var now RolloutAgent
	s.st.view(func(st *State) {
		if cur := st.Rollouts[r.ID]; cur != nil {
			now = cur.status(name)
		}
	})
	if s.fleet.busy[key] || now != r.status(name) { // on its way, or answered since the caller looked
		s.fleet.mu.Unlock()
		return
	}
	s.fleet.busy[key] = true
	s.fleet.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.fleet.mu.Lock()
			delete(s.fleet.busy, key)
			s.fleet.mu.Unlock()
		}()
		b, err := s.ask(s.ctx, c, cmd, 10*time.Minute) // an agent updating itself fetches its binary before it answers
		var res struct {
			OK     bool
			Output string
		}
		json.Unmarshal(b, &res)
		back := cmd.Rollback != "" || cmd.Revert != ""
		st := base.with("sent", res.Output)
		switch {
		case errors.Is(err, errOffline) || errors.Is(err, context.Canceled):
			return // asked again once it's back
		case errors.Is(err, errNoAnswer):
			st = base.with("failed", "the agent didn't answer: agents older than the fleet ignore roll-outs, so update it with install.sh")
		case err != nil:
			st = base.with("failed", err.Error())
		case !res.OK:
			st = base.with("failed", res.Output)
			if why, ok := strings.CutPrefix(res.Output, "refused: "); ok && !back {
				st = base.with("refused", why)
			}
		case cmd.Rollback != "":
			st.State = "rolled back"
		case cmd.Uninstall != "":
			st.State = "removed"
		case cmd.Revert != "":
			st.State = "reverting"
		}
		if back && st.State == "failed" {
			st.State = "rollback failed"
		}
		s.editRollout(r.ID, func(nr *Rollout) error {
			if (nr.State == "rolling back") != back {
				return errUnchanged // rolled back meanwhile, or the other way round: the answer is for what it was
			}
			nr.Status[name] = st
			return nil
		})
	}()
}

// editRollout changes a copy of the roll-out and moves it on.
func (s *Server) editRollout(id string, fn func(*Rollout) error) error {
	return s.st.update(func(st *State) error {
		old := st.Rollouts[id]
		if old == nil {
			return errNotFound
		}
		r := *old
		r.Status = maps.Clone(old.Status)
		if r.Status == nil {
			r.Status = map[string]*RolloutAgent{}
		}
		if err := fn(&r); err != nil {
			return err
		}
		r.advance(old.Status)
		st.Rollouts[id] = &r
		return nil
	})
}

// offered returns the active roll-out of this kind (and module) that has reached the agent, if any.
func (s *Server) offered(agent, kind, module string) (out *Rollout) {
	s.st.view(func(st *State) {
		for _, r := range st.Rollouts {
			if r.Kind == kind && r.Module == module && (r.State == "running" || r.State == "paused") && slices.Contains(r.inStage(), agent) {
				out = r
			}
		}
	})
	return out
}

// ---- the server's API

var tagRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func checkTags(tags []string) error {
	if len(tags) > 20 {
		return errors.New("at most 20 tags")
	}
	for _, t := range tags {
		if !tagRe.MatchString(t) {
			return fmt.Errorf("bad tag %q: lowercase letters, digits and dashes, up to 32", t)
		}
	}
	return nil
}

// getFleet: GET /api/fleet, the agents with what they run, what can be rolled out, and the roll-outs.
func (s *Server) getFleet(w http.ResponseWriter, r *http.Request) {
	type agentView struct {
		Name     string          `json:"name"`
		Online   bool            `json:"online"`
		Tags     []string        `json:"tags"`
		Org      int             `json:"org"`
		Info     json.RawMessage `json:"info"` // its agent module's latest message: version, arch, modules, policy
		Instance string          `json:"instance,omitempty"`
		Prov
	}
	agents := []agentView{}
	rolls := []*Rollout{}
	s.st.view(func(st *State) {
		for name, a := range st.Agents {
			agents = append(agents, agentView{Name: name, Tags: a.Tags, Org: orgID(a.Org), Prov: a.Prov})
		}
		for _, ro := range st.Rollouts {
			rolls = append(rolls, ro)
		}
	})
	conn := s.connectedAgents(r.Context())
	for i := range agents {
		a := &agents[i]
		if f := s.hub.lookup(a.Name + "/agent"); f != nil {
			a.Info = f.latest()
		}
		if c, ok := conn[a.Name]; ok {
			a.Online, a.Instance = true, c.Instance
			if c.Info != nil {
				a.Info = c.Info
			}
		}
	}
	sort.Slice(agents, func(i, j int) bool { return agents[i].Name < agents[j].Name })
	sort.Slice(rolls, func(i, j int) bool { return rolls[i].Started > rolls[j].Started })
	type modView struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Version   string `json:"version"`
		Signature string `json:"signature"` // "valid" (signed, whoever by), "unsigned" or "invalid"
		Signer    string `json:"signer,omitempty"`
	}
	mods := []modView{}
	for _, m := range s.serverModules() {
		if len(m.Runs) > 0 && !slices.Contains(m.Runs, "agent") {
			continue
		}
		mv := modView{ID: m.ID, Name: m.Name, Version: m.Version, Signature: "unsigned"}
		if sig, err := checkSig(m); err != nil {
			mv.Signature = "invalid"
		} else if sig != nil {
			mv.Signature, mv.Signer = "valid", sig.Publisher
		}
		mods = append(mods, mv)
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].ID < mods[j].ID })
	var release struct {
		Version  string   `json:"version"`
		Arches   []string `json:"arches"`
		Signers  []string `json:"signers"`  // who signed its binaries (validly), for agents whose policy says "updates": "signed"
		Unsigned []string `json:"unsigned"` // CPUs whose binary has no valid signature
		Error    string   `json:"error,omitempty"`
	}
	release.Arches, release.Signers, release.Unsigned = []string{}, []string{}, []string{}
	for _, arch := range releaseArches {
		if ver, path, sum, _, err := s.releaseFile(arch); err == nil {
			release.Version, release.Arches = ver, append(release.Arches, arch)
			if sig := releaseSig(path, arch, ver, sum); sig == nil {
				release.Unsigned = append(release.Unsigned, arch)
			} else if who := sig.Publisher + " (key " + sig.Key[:12] + "…)"; !slices.Contains(release.Signers, who) {
				release.Signers = append(release.Signers, who) // the name is the signer's own word; agents trust the key
			}
		} else if release.Error == "" {
			release.Error = err.Error()
		}
	}
	writeJSON(w, map[string]any{"agents": agents, "modules": mods, "release": release, "rollouts": rolls})
}

// putAgentTags: PUT /api/fleet/agents/{name}/tags, {"tags": [...]}.
func (s *Server) putAgentTags(w http.ResponseWriter, r *http.Request) {
	var in struct{ Tags []string }
	if !readJSON(w, r, &in) {
		return
	}
	if err := checkTags(in.Tags); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := s.st.update(func(st *State) error {
		a := st.Agents[r.PathValue("name")]
		if a == nil {
			return errNotFound
		}
		na := *a
		na.Tags = slices.Compact(slices.Sorted(slices.Values(in.Tags)))
		st.Agents[r.PathValue("name")] = &na
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// createRollout: POST /api/fleet/rollouts, {"kind": "module"|"agent", "module": id, and the agents: "agents": [...],
// "tag": t or "all": true; the first stage: "first": n or "percent": p (neither: all at once)}. The version is the
// server's: its copy of the module, or its release bundle's.
func (s *Server) createRollout(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind, Module, Tag string
		Agents            []string
		All               bool
		First, Percent    int
	}
	if !readJSON(w, r, &in) {
		return
	}
	ro := &Rollout{ID: strings.ToLower(rand.Text()[:10]), Kind: in.Kind, Stage: 1, State: "running", Started: time.Now().Unix(), Status: map[string]*RolloutAgent{}}
	ro.By, _ = s.who(r)
	switch in.Kind {
	case "module":
		m := s.serverModules()[in.Module]
		if m == nil {
			http.Error(w, "this server has no module "+in.Module+": install it from a catalog first", http.StatusBadRequest)
			return
		}
		if len(m.Runs) > 0 && !slices.Contains(m.Runs, "agent") {
			http.Error(w, in.Module+" doesn't run on agents", http.StatusBadRequest)
			return
		}
		if ro.Sum = moduleSum(m); ro.Sum == "" {
			http.Error(w, in.Module+" has a file that isn't a plain file, so it can't be rolled out", http.StatusBadRequest)
			return
		}
		ro.Module, ro.Version = m.ID, m.Version
	case "uninstall": // needs no copy on the server: it may be gone already
		if !nameRe.MatchString(in.Module) || in.Module == "agent" {
			http.Error(w, "which module? (not the built-in agent)", http.StatusBadRequest)
			return
		}
		ro.Module = in.Module
	case "agent":
		ver := ""
		ro.Binaries = map[string]releaseBin{}
		for _, arch := range releaseArches {
			if v, path, sum, size, err := s.releaseFile(arch); err == nil {
				ver, ro.Binaries[arch] = v, releaseBin{sum, size, releaseSig(path, arch, v, sum)}
			}
		}
		if ver == "" {
			http.Error(w, "the server has no release bundle's binaries in "+s.release+": install.sh puts them there", http.StatusBadRequest)
			return
		}
		ro.Version = ver
	default:
		http.Error(w, `kind is "module", "agent" or "uninstall"`, http.StatusBadRequest)
		return
	}
	err := s.st.update(func(st *State) error {
		for _, o := range st.Rollouts {
			if o.active() && o.Module == ro.Module && (o.Kind == "agent") == (ro.Kind == "agent") { // installing and uninstalling a module at once neither
				return fmt.Errorf("roll-out %s of the same is still %s: finish, stop or roll it back first", o.ID, o.State)
			}
		}
		switch {
		case in.All:
			ro.Target = "all agents"
			ro.Agents = slices.Collect(maps.Keys(st.Agents))
		case in.Tag != "":
			ro.Target = "tag " + in.Tag
			for name, a := range st.Agents {
				if slices.Contains(a.Tags, in.Tag) {
					ro.Agents = append(ro.Agents, name)
				}
			}
		default:
			for _, name := range in.Agents {
				if st.Agents[name] == nil {
					return fmt.Errorf("there's no agent %q", name)
				}
			}
			ro.Agents = slices.Compact(slices.Sorted(slices.Values(in.Agents)))
			ro.Target = strings.Join(ro.Agents, ", ")
		}
		slices.Sort(ro.Agents)
		if len(ro.Agents) == 0 {
			return errors.New("no agents picked")
		}
		ro.First = in.First
		if in.Percent > 0 {
			ro.First = max(1, (len(ro.Agents)*min(in.Percent, 100)+99)/100)
		}
		if ro.First <= 0 || ro.First >= len(ro.Agents) {
			ro.First, ro.Stage = len(ro.Agents), 2 // one stage
		}
		if st.Rollouts == nil {
			st.Rollouts = map[string]*Rollout{}
		}
		st.Rollouts[ro.ID] = ro
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	go s.fleetStep()
	writeJSON(w, ro)
}

// rolloutOp: POST /api/fleet/rollouts/{id}/{op}: pause, resume (past a failure in the first stage: on with the rest),
// or rollback (modules go back to the agents' previous copy, agents to the binary they kept).
func (s *Server) rolloutOp(w http.ResponseWriter, r *http.Request) {
	op := r.PathValue("op")
	err := s.editRollout(r.PathValue("id"), func(ro *Rollout) error {
		switch {
		case op == "pause" && ro.State == "running":
			ro.State = "paused"
		case op == "resume" && ro.State == "paused":
			ro.State, ro.Note = "running", "" // past a failure: advance moves on once the stage is through
		case op == "rollback" && ro.Kind == "uninstall":
			return errors.New("an uninstall can't be rolled back: roll the module out again")
		case op == "rollback" && (ro.active() || ro.State == "done" || ro.State == "failed"):
			ro.State, ro.Note = "rolling back", ""
		default:
			return fmt.Errorf("can't %s a roll-out that is %s", op, ro.State)
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	go s.fleetStep()
	w.WriteHeader(http.StatusNoContent)
}

// deleteRollout: DELETE /api/fleet/rollouts/{id} forgets a roll-out that's over.
func (s *Server) deleteRollout(w http.ResponseWriter, r *http.Request) {
	err := s.st.update(func(st *State) error {
		ro := st.Rollouts[r.PathValue("id")]
		switch {
		case ro == nil:
			return errNotFound
		case ro.State == "running" || ro.State == "rolling back":
			return errors.New("pause or stop it first")
		}
		delete(st.Rollouts, ro.ID)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// describeFleet words the catalog's and fleet's changes for the audit log.
func describeFleet(r *http.Request) (what, target string, ok bool) {
	v := r.PathValue
	switch r.Pattern {
	case "PUT /api/catalogs":
		return "Changed the module catalogs", "", true
	case "POST /api/catalogs/{name}/pull":
		return "", "", true // fetching changes nothing of ours
	case "POST /api/catalogs/{name}/modules/{id}/install":
		what = "Installed module " + v("id") + " on the server from catalog " + v("name")
		if r.URL.Query().Get("anyway") == "1" {
			what += " anyway, though its signature doesn't hold"
		}
		return what, "module:" + v("id"), true
	case "PUT /api/fleet/agents/{name}/tags":
		return "Changed the tags of agent " + v("name"), "agent:" + v("name"), true
	case "POST /api/fleet/rollouts":
		return "Started a roll-out", "", true
	case "DELETE /api/modules/{id}":
		what = "Uninstalled module " + v("id") + " from the server"
		if r.URL.Query().Get("remove") == "1" {
			what += ", with the sources that used it, and from the agents that ran it"
		}
		return what, "module:" + v("id"), true
	case "POST /api/fleet/rollouts/{id}/{op}":
		return "Roll-out " + v("id") + ": " + v("op"), "rollout:" + v("id"), true
	case "DELETE /api/fleet/rollouts/{id}":
		return "Removed roll-out " + v("id"), "rollout:" + v("id"), true
	}
	return "", "", false
}

// ---- the agents' API

// agentFleetModule: GET /api/agent/fleet/modules/{id}, the server's copy of a module rolled out to the asking agent,
// as a gzipped tar.
func (s *Server) agentFleetModule(w http.ResponseWriter, r *http.Request) {
	_, name := s.bearer(r)
	if name == "" {
		http.Error(w, "unknown agent token", http.StatusUnauthorized)
		return
	}
	id := r.PathValue("id")
	ro := s.offered(name, "module", id)
	if ro == nil {
		http.Error(w, "no roll-out of "+id+" for this agent", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	if m := s.serverModules()[id]; m != nil && moduleSum(m) == ro.Sum {
		if err := writeModuleTar(w, m.Dir); err != nil {
			log.Printf("sending module %s to agent %s: %v", id, name, err)
		}
		return
	}
	resp, err := s.fromPeers(r.Context(), "/api/cluster/fleet/module/"+id+"?sum="+ro.Sum) // in a cluster: another instance's copy
	if err != nil {
		http.Error(w, "the server's copy of "+id+" isn't the one rolled out any more: "+err.Error(), http.StatusConflict)
		return
	}
	defer resp.Body.Close()
	io.Copy(w, resp.Body)
}

// peerModule: GET /api/cluster/fleet/module/{id}?sum=, for another instance: this one's copy of a module, if it is
// that one.
func (s *Server) peerModule(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	m := s.serverModules()[r.PathValue("id")]
	if m == nil || moduleSum(m) != r.URL.Query().Get("sum") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	writeModuleTar(w, m.Dir)
}

// peerBinary: GET /api/cluster/fleet/binary?arch=&sha256=, for another instance: this one's agent binary, if it is
// that one.
func (s *Server) peerBinary(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	_, path, sum, _, err := s.releaseFile(r.URL.Query().Get("arch"))
	if err != nil || sum != r.URL.Query().Get("sha256") {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, path)
}

// fromPeers asks the cluster's other instances for path, a file one of them may have, and returns the first answer.
func (s *Server) fromPeers(ctx context.Context, path string) (*http.Response, error) {
	c := s.cluster
	if c == nil {
		return nil, errors.New("no other instance has it")
	}
	for _, m := range c.alive("") {
		if m.Name == c.name {
			continue
		}
		resp, err := c.call(ctx, m, "GET", path, nil)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		if err == nil {
			resp.Body.Close()
		}
	}
	return nil, errors.New("no other instance has it")
}

// writeModuleTar writes the module folder dir as a gzipped tar of its folders and plain files.
func writeModuleTar(w io.Writer, dir string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fmt.Errorf("%s isn't a plain file", rel)
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), Mode: int64(info.Mode().Perm()), Size: info.Size(), ModTime: info.ModTime(), Typeflag: tar.TypeReg}
		if info.IsDir() {
			h.Name, h.Size, h.Typeflag = h.Name+"/", 0, tar.TypeDir
		}
		if err := tw.WriteHeader(h); err != nil || info.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = gz.Close()
	}
	return err
}

// untarModule unpacks a gzipped module tar into dst: folders and plain files only, inside dst, up to 256 MB.
func untarModule(r io.Reader, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	left := int64(256 << 20)
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if n > 10_000 || !filepath.IsLocal(name) {
			return fmt.Errorf("bad file %q in the module", h.Name)
		}
		p := filepath.Join(dst, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			if left -= h.Size; left < 0 {
				return errors.New("the module is over 256 MB")
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			err = writeFile(p, io.LimitReader(tr, h.Size), mode)
		default:
			return fmt.Errorf("%s isn't a plain file", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

func writeFile(p string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *Server) fleetRoutes(mux *http.ServeMux, page http.HandlerFunc) {
	mux.HandleFunc("GET /fleet", page)
	mux.HandleFunc("GET /api/fleet", s.serverAdmin(s.getFleet))
	mux.HandleFunc("PUT /api/fleet/agents/{name}/tags", s.serverAdmin(s.putAgentTags))
	mux.HandleFunc("POST /api/fleet/rollouts", s.serverAdmin(s.createRollout))
	mux.HandleFunc("POST /api/fleet/rollouts/{id}/{op}", s.serverAdmin(s.rolloutOp))
	mux.HandleFunc("DELETE /api/fleet/rollouts/{id}", s.serverAdmin(s.deleteRollout))
	mux.HandleFunc("GET /api/agent/fleet/modules/{id}", s.agentFleetModule)
	mux.HandleFunc("GET /api/agent/fleet/release", s.agentRelease) // selfupdate.go
	mux.HandleFunc("GET /api/agent/fleet/release/binary", s.agentReleaseBinary)
	mux.HandleFunc("POST /api/agent/fleet/report", s.agentUpdateReport)
	mux.HandleFunc("GET /api/cluster/fleet/module/{id}", s.peerModule)
	mux.HandleFunc("GET /api/cluster/fleet/binary", s.peerBinary)
	s.catalogRoutes(mux)
}

// ---- the agent

// agentInstalledDir is where the fleet puts modules on this agent: its state folder, which its own user may write.
// "" without one (not running as the service).
func agentInstalledDir() string {
	if d := stateDir(); d != "" {
		return filepath.Join(d, "installed")
	}
	return ""
}

func refused(why string) error { return errors.New("refused: " + why) }

// get fetches path from the server the agent is connected to, over its pinned connection.
func (a *agent) get(ctx context.Context, path string) (*http.Response, error) {
	t := a.target()
	req, err := http.NewRequestWithContext(ctx, "GET", t.url+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	resp, err := t.client.Do(req)
	if err == nil && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		return nil, fmt.Errorf("server said %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return resp, err
}

// installModule fetches module id at version ver from the server, checks it against this machine's local policy, and
// puts it in the installed folder, keeping the copy it replaces for a roll-back. The agent restarts to load it.
func (a *agent) installModule(id, ver string) (string, error) {
	a.fleetMu.Lock()
	defer a.fleetMu.Unlock()
	dir := agentInstalledDir()
	switch {
	case dir == "":
		return "", refused("this agent has no state folder (it doesn't run as the systemd service), so it can't install modules: use unidash module install")
	case !nameRe.MatchString(id) || id == "agent":
		return "", errors.New("bad module id")
	case !strings.HasPrefix(a.target().url, "https://"): // like agent updates: over plain HTTP anyone on the way could send one
		return "", refused("the agent reaches the server over plain HTTP, and modules come only over its HTTPS")
	}
	tmp := filepath.Join(dir, ".new")
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Minute)
	defer cancel()
	resp, err := a.get(ctx, "/api/agent/fleet/modules/"+id)
	if err != nil {
		return "", err
	}
	err = untarModule(resp.Body, filepath.Join(tmp, id))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	m, err := loadModule(filepath.Join(tmp, id))
	switch {
	case err != nil:
		return "", err
	case m.Version != ver:
		return "", fmt.Errorf("the server sent version %s, not %s", m.Version, ver)
	case len(m.Runs) > 0 && !slices.Contains(m.Runs, "agent"):
		return "", refused("it doesn't run on agents")
	}
	if miss := m.absent(func(d string) bool { return a.mods[d] != nil }); len(miss) > 0 {
		return "", refused("it needs modules this agent doesn't have: " + strings.Join(miss, ", "))
	}
	p, err := loadPolicy(a.policy)
	if err != nil {
		return "", refused("this machine's local policy file can't be read")
	}
	if p != nil && p.Enforce {
		if why := p.blocks(m); why != "" {
			return "", refused(why)
		}
	}
	// An older version, though signed or approved once, may have a bug since fixed: going back is the roll-back's job.
	if old := a.mods[id]; old != nil && old.Blocked == "" && newerVersion(old.Version, m.Version) && (p == nil || !p.Downgrades) {
		return "", refused(fmt.Sprintf("version %s is older than the %s running here, and this machine's local policy doesn't allow downgrades (sudo unidash policy downgrades allow)", m.Version, old.Version))
	}
	cur, prev := filepath.Join(dir, id), filepath.Join(dir, ".prev", id)
	if err := os.MkdirAll(filepath.Dir(prev), 0o755); err != nil {
		return "", err
	}
	os.RemoveAll(prev) // no copy kept: a roll-back removes the new one
	if _, err := os.Stat(cur); err == nil {
		if err := os.Rename(cur, prev); err != nil {
			return "", err
		}
	}
	if err := os.Rename(filepath.Join(tmp, id), cur); err != nil {
		return "", err
	}
	log.Printf("installed module %s %s from the server", id, ver)
	a.restartSoon()
	return "installed " + id + " " + ver, nil
}

// uninstallModule takes away the copy of module id that the fleet installed, and the one kept for a roll-back, and the
// agent restarts without it. Root's copy (unidash module install) is root's: if that's all there is, it refuses.
func (a *agent) uninstallModule(id string) (string, error) {
	a.fleetMu.Lock()
	defer a.fleetMu.Unlock()
	if !nameRe.MatchString(id) || id == "agent" {
		return "", errors.New("bad module id")
	}
	dir := agentInstalledDir()
	if _, err := os.Stat(filepath.Join(dir, id)); dir == "" || err != nil {
		if a.mods[id] != nil {
			return "", refused("root installed " + id + " on this machine (unidash module install, approved in its local policy): only root can remove it")
		}
		return "it isn't installed here", nil
	}
	os.RemoveAll(filepath.Join(dir, ".prev", id))
	if err := os.RemoveAll(filepath.Join(dir, id)); err != nil {
		return "", err
	}
	log.Printf("module %s: uninstalled the copy the server installed", id)
	a.restartSoon()
	return "removed the installed copy", nil
}

// rollbackModule puts back the copy of module id that the last install replaced, or removes the installed one.
func (a *agent) rollbackModule(id string) (string, error) {
	a.fleetMu.Lock()
	defer a.fleetMu.Unlock()
	dir := agentInstalledDir()
	if dir == "" || !nameRe.MatchString(id) {
		return "nothing to roll back", nil
	}
	cur, prev := filepath.Join(dir, id), filepath.Join(dir, ".prev", id)
	out := "removed the installed copy"
	if _, err := os.Stat(prev); err == nil {
		os.RemoveAll(cur)
		if err := os.Rename(prev, cur); err != nil {
			return "", err
		}
		out = "back to the previous copy"
	} else if _, err := os.Stat(cur); err == nil {
		if err := os.RemoveAll(cur); err != nil {
			return "", err
		}
	} else {
		return "nothing to roll back", nil
	}
	log.Printf("module %s: %s", id, out)
	a.restartSoon()
	return out, nil
}

// restartSoon restarts the agent once its answer is on its way, so it loads what changed.
func (a *agent) restartSoon() {
	go func() {
		time.Sleep(time.Second)
		if a.restart != nil {
			a.restart()
		}
	}()
}
