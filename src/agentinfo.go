package unidash

// Every agent has a built-in module "agent" (feed "<agent>/agent") that reports on the agent itself.
// The server chooses which fields it sends and how often ({"agent":{...}} command), and can ask for
// any fields once ({"id":..,"info":true,"fields":[..]}), answered with a result frame.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type agentField struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Default bool   `json:"default"`
}

// agentFields is everything the built-in module can send: what the agent builds and what the server accepts.
var agentFields = []agentField{
	{"name", "Agent name", true},
	{"version", "Agent version", true},
	{"arch", "Platform", true},
	{"status", "Status", true},
	{"uptime", "Machine uptime", true},
	{"agentUptime", "Agent uptime", true},
	{"time", "Local time", true},
	{"timezone", "Time zone", true},
	{"ips", "Local addresses", true},
	{"modules", "Modules", true},
	{"sent", "Data sent", true},
	{"received", "Data received", true},
	{"policy", "Local policy", true},
	{"publicIP", "Public address", false},
	{"fields", "Selected fields", false},
}

var defaultFields = func() (keys []string) {
	for _, f := range agentFields {
		if f.Default {
			keys = append(keys, f.Key)
		}
	}
	return keys
}()

// ---- server side

// setup returns what the agent's built-in module should send, with the agent's name. a may be nil.
func (a *AgentInfo) setup(name string) *AgentSetup {
	set := AgentSetup{Every: 30}
	if a != nil && a.Setup != nil {
		set = *a.Setup
	}
	set.Name = name
	return &set
}

// checkFields returns the keys in the table's order, without repeats, or an error for an unknown
// key. nil (the defaults) stays nil.
func checkFields(keys []string) ([]string, error) {
	if keys == nil {
		return nil, nil
	}
	for _, k := range keys {
		if !slices.ContainsFunc(agentFields, func(f agentField) bool { return f.Key == k }) {
			return nil, fmt.Errorf("unknown field %q", k)
		}
	}
	out := []string{}
	for _, f := range agentFields {
		if slices.Contains(keys, f.Key) {
			out = append(out, f.Key)
		}
	}
	return out, nil
}

func (s *Server) getAgentFields(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var a *AgentInfo
	s.st.view(func(st *State) { a = st.Agents[name] })
	if a == nil {
		http.NotFound(w, r)
		return
	}
	set := a.setup(name)
	writeJSON(w, map[string]any{"fields": set.Fields, "every": set.Every, "available": agentFields})
}

// putAgentFields saves what the agent's built-in module sends and passes it on if the agent is online.
func (s *Server) putAgentFields(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	in := AgentSetup{Every: 30}
	if !readJSON(w, r, &in) {
		return
	}
	fields, err := checkFields(in.Fields)
	if err == nil && in.Every != 0 && (in.Every < 5 || in.Every > 86400) {
		err = errors.New("every must be 0 (only on changes) or 5 to 86400 seconds")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err = s.st.update(func(st *State) error {
		a := st.Agents[name]
		if a == nil {
			return errNotFound
		}
		na := *a
		na.Setup = &AgentSetup{Fields: fields, Every: in.Every}
		st.Agents[name] = &na
		s.mu.Lock() // the store's lock first is the allowed order
		c := s.agents[name]
		s.mu.Unlock()
		if c != nil {
			c.sendSetup(&na) // under the store's lock, so the agent gets changes in the order they're saved
		}
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// postAgentInfo asks an agent for its built-in module's data now: for admins, the server's own
// modules, and agents' modules while the rules let them read feeds.
func (s *Server) postAgentInfo(w http.ResponseWriter, r *http.Request) {
	internal, agent := s.bearer(r)
	switch {
	case internal || agent != "" && s.rule().AgentRead:
		s.agentInfo(w, r)
	case agent != "":
		http.Error(w, "not allowed", http.StatusForbidden)
	default:
		s.admin(s.agentInfo)(w, r)
	}
}

// agentInfo answers with the agent's data, for the fields in the optional body {"fields":[...]}.
func (s *Server) agentInfo(w http.ResponseWriter, r *http.Request) {
	if s.elsewhere(w, r, r.PathValue("name")+"/agent") { // connected to another instance (cluster_live.go)
		return
	}
	var in struct{ Fields []string }
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in)
	if err == io.EOF {
		err = nil // no body: the standing selection
	}
	if err == nil {
		in.Fields, err = checkFields(in.Fields)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	c := s.agents[r.PathValue("name")]
	s.mu.Unlock()
	if c == nil {
		httpError(w, errOffline)
		return
	}
	b, err := s.ask(r.Context(), c, agentCommand{Info: true, Fields: in.Fields}, 10*time.Second)
	var res struct {
		OK     bool
		Data   json.RawMessage
		Output string
	}
	if err == nil && (json.Unmarshal(b, &res) != nil || !res.OK) {
		err = fmt.Errorf("the agent said: %s", res.Output)
	}
	switch {
	case errors.Is(err, errNoAnswer):
		http.Error(w, err.Error(), http.StatusGatewayTimeout)
	case errors.Is(err, errOffline):
		httpError(w, err)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Write(res.Data)
	}
}

// ---- the agent

// report sends the built-in module's message every Every seconds, and when woken: by a setup from
// the server (sent right after connecting), a refresh, or a module's status change. Only while
// connected: the feed keeps one message, so queued old ones would only be clutter.
func (a *agent) report() {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	every := -1
	for {
		if set := a.setup.Load(); set.Every != every {
			every = set.Every
			tick.Stop()
			if every > 0 {
				tick.Reset(time.Duration(max(every, 5)) * time.Second)
			}
		}
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
		case <-a.wake:
		}
		if a.online.Load() {
			b, _ := json.Marshal(a.info(a.selected()))
			a.send(a.ctx, frame("agent", b))
		}
	}
}

func (a *agent) wakeReport() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// moduleChanged is called when a module's status changes.
func (a *agent) moduleChanged() {
	if slices.Contains(a.selected(), "modules") {
		a.wakeReport()
	}
}

// selected returns the fields the server wants in every message.
func (a *agent) selected() []string {
	if f := a.setup.Load().Fields; f != nil {
		return f
	}
	return defaultFields
}

// answer sends the result of a one-off request for these fields (nil = the standing selection).
func (a *agent) answer(id string, keys []string) {
	if keys == nil {
		keys = a.selected()
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "data": a.info(keys)})
	a.send(a.ctx, frame("#"+id, b))
}

// info builds the built-in module's message, working out only the fields asked for. Unknown keys are left out.
func (a *agent) info(keys []string) map[string]any {
	set := a.setup.Load()
	m := map[string]any{}
	for _, k := range keys {
		switch k {
		case "name":
			m[k] = set.Name
		case "version":
			m[k] = version
		case "arch":
			m[k] = runtime.GOOS + "/" + runtime.GOARCH
		case "status":
			m[k] = a.status.Load() // "running", or why it's leaving: see statuses
		case "uptime":
			m[k] = machineUptime()
		case "agentUptime":
			m[k] = int64(time.Since(a.started).Seconds())
		case "time":
			m[k] = time.Now().Format(time.RFC3339)
		case "timezone":
			m[k] = timezone()
		case "ips":
			m[k] = localIPs()
		case "modules":
			m[k] = a.moduleStates()
		case "sent":
			m[k] = a.sent.Load()
		case "received":
			m[k] = a.received.Load()
		case "policy":
			m[k] = policySummary(a.policy)
		case "publicIP":
			m[k] = a.publicIP()
		case "fields":
			m[k] = set.Fields
		}
	}
	return m
}

type moduleState struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	Status   string `json:"status"` // "active", "idle", "crashed", "disabled" or "blocked"
	Error    string `json:"error"`
	Restarts int    `json:"restarts"`
}

func (a *agent) moduleStates() []moduleState {
	a.runsMu.Lock()
	defer a.runsMu.Unlock()
	out := []moduleState{}
	for _, id := range slices.Sorted(maps.Keys(a.mods)) {
		ms := moduleState{ID: id, Version: a.mods[id].Version, Status: "disabled"} // every module that's on has a run
		if r := a.runs[id]; r != nil {
			ms.Status, ms.Error, ms.Restarts = r.state()
		} else if b := a.mods[id].Blocked; b != "" {
			ms.Status, ms.Error = "blocked", b
		}
		out = append(out, ms)
	}
	return out
}

// machineUptime returns whole seconds since the machine booted, or nil if unknown.
func machineUptime() any {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return nil
	}
	up, _, _ := strings.Cut(string(b), " ")
	sec, err := strconv.ParseFloat(up, 64)
	if err != nil {
		return nil
	}
	return int64(sec)
}

// timezone returns the IANA name of the local time zone, from $TZ or the /etc/localtime link, or "".
func timezone() string {
	tz := strings.TrimPrefix(os.Getenv("TZ"), ":")
	if tz == "" {
		tz, _ = os.Readlink("/etc/localtime")
		if !strings.Contains(tz, "zoneinfo/") {
			return ""
		}
	}
	if _, name, ok := strings.Cut(tz, "zoneinfo/"); ok {
		return name
	}
	return tz
}

// virtualIfaces are prefixes of container, VM and VPN interface names, whose addresses aren't the machine's own.
var virtualIfaces = []string{"docker", "br-", "veth", "virbr", "vnet", "lxc", "lxd", "cni", "flannel", "podman",
	"vboxnet", "vmnet", "tailscale", "wg", "tun", "tap", "zt"}

// localIPs returns the machine's global-scope addresses with their prefix, like "192.168.1.20/24".
func localIPs() []string {
	out := []string{}
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if slices.ContainsFunc(virtualIfaces, func(p string) bool { return strings.HasPrefix(i.Name, p) }) {
			continue
		}
		addrs, _ := i.Addrs()
		for _, addr := range addrs {
			if n, ok := addr.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
				out = append(out, n.String())
			}
		}
	}
	return out
}

// fetchPublicIP asks a web service which address the internet sees this machine at; "" on failure.
// A variable so tests never go online.
var fetchPublicIP = func(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.ipify.org", nil)
	resp, err := agentClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	if ip := net.ParseIP(strings.TrimSpace(string(b))); ip != nil && resp.StatusCode == http.StatusOK {
		return ip.String()
	}
	return ""
}

// publicIP returns the public address, fetched at most every 10 minutes (a failure counts too).
func (a *agent) publicIP() string {
	a.ipMu.Lock()
	defer a.ipMu.Unlock()
	if time.Since(a.ipAt) > 10*time.Minute {
		a.ip, a.ipAt = fetchPublicIP(a.ctx), time.Now()
	}
	return a.ip
}

// keepFields returns msg with only these top-level keys if it is a JSON object, else msg unchanged.
func keepFields(msg []byte, keys []string) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(msg, &m) != nil || m == nil {
		return msg
	}
	maps.DeleteFunc(m, func(k string, _ json.RawMessage) bool { return !slices.Contains(keys, k) })
	b, _ := json.Marshal(m)
	return b
}

// counter counts the bytes written through it.
type counter struct {
	w io.Writer
	n *atomic.Int64
}

func (c counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// readCounter counts the bytes read through it.
type readCounter struct {
	r io.Reader
	n *atomic.Int64
}

func (c readCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}
