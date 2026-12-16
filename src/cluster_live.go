package unidash

// Live data across instances (cluster mode, docs/cluster.md). Each instance keeps one stream open from every other
// live member, GET /api/cluster/stream, and says with PUT which feeds and modules viewers here watch. The member
// sends what it holds of them: its own status and kept messages first, then live frames. They go into mirror feeds
// here with hub.add, so nothing is recorded twice. A feed shows online while any member says so (combine), so an
// agent moving between members never looks offline. Requests that need a feed's agent or runner go to the member
// that holds it (elsewhere), and each server source runs on the holder of its module:<name> lease (place).
// Without cluster mode none of this runs.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	liveEvery = time.Second      // how soon what viewers watch reaches the members, and server sources move
	mirrorFor = 30 * time.Second // a mirror stays this long after its last viewer here
	liveIdle  = 45 * time.Second // a member's stream quiet this long (it pings every 15 s) is opened again
	settleFor = 30 * time.Second // a member up this long gets back the server sources it's the first choice for
)

// peerBoard is the board of another member's stream here: it isn't a viewer, and it gets this instance's own
// status of each feed (statusEvent frames) rather than what all members say.
const peerBoard = "\x00peer"

var statusEvent = []byte("event: status\n")

type liveStatus struct {
	Off bool   `json:"off"`
	Err string `json:"e"`
}

// liveSet is what viewers on an instance watch: feeds, and modules on every machine ("*/<module>").
type liveSet struct {
	Feeds   []string `json:"feeds"`
	Modules []string `json:"modules"`
}

func (a liveSet) equal(b liveSet) bool {
	return slices.Equal(a.Feeds, b.Feeds) && slices.Equal(a.Modules, b.Modules)
}

type live struct {
	s *Server

	lmu   sync.Mutex
	local map[string]liveStatus // feed → this instance's own status of it; nothing is locked while lmu is held

	mu        sync.Mutex
	says      map[string]map[string]liveStatus // feed → member → that member's own status of it
	seen      map[string]time.Time             // feed or "*/<module>" → when a viewer here last watched it
	feeds     map[string]bool                  // watched here, mirrors kept after their last viewer included
	modules   map[string]bool
	streams   map[string]*peerStream // member → its stream from this instance
	following map[string]bool        // members this instance has a stream from

	pmu     sync.Mutex
	placed  map[string]bool   // server sources running here as their lease's holder
	gave    map[string]string // only place's: source → "member#incarnation" it was handed over to
	folders sourceFolders     // what's copied of their folders (cluster_sources.go)
}

// A peerStream is another member's stream from this instance.
type peerStream struct {
	c    *client
	mu   sync.Mutex // c's feeds and modules
	done chan struct{}
	once sync.Once
}

func (ps *peerStream) end() { ps.once.Do(func() { close(ps.done) }) }

func newLive(s *Server) *live {
	l := &live{s: s, local: map[string]liveStatus{}, says: map[string]map[string]liveStatus{}, seen: map[string]time.Time{},
		feeds: map[string]bool{}, modules: map[string]bool{}, streams: map[string]*peerStream{}, following: map[string]bool{},
		placed: map[string]bool{}, gave: map[string]string{}}
	l.folders.init()
	combine := l.combine
	s.hub.combine.Store(&combine)
	return l
}

// startLive follows the other members' feeds and runs server sources where their leases are. It does nothing
// outside cluster mode.
func (s *Server) startLive() {
	if s.cluster == nil {
		return
	}
	l := s.cluster.live
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		tick := time.NewTicker(liveEvery)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
				l.look()
			}
		}
	}()
	go func() {
		defer s.wg.Done()
		s.placeLoop()
	}()
}

// ---- what viewers here watch

// look notes what viewers here watch, lets mirrors go mirrorFor after their last viewer, and follows new members.
func (l *live) look() {
	now := time.Now()
	feeds, modules := l.s.hub.watched()
	members := l.s.cluster.alive("")
	l.mu.Lock()
	for _, id := range feeds {
		if src, name, _ := strings.Cut(id, "/"); src != "server" || builtinModules[name] == nil { // each instance has its own
			l.seen[id] = now
		}
	}
	for _, m := range modules {
		l.seen["*/"+m] = now
	}
	var gone []string
	clear(l.feeds)
	clear(l.modules)
	for id, t := range l.seen {
		switch m, ok := strings.CutPrefix(id, "*/"); {
		case now.Sub(t) > mirrorFor:
			delete(l.seen, id)
			gone = append(gone, id)
		case ok:
			l.modules[m] = true
		default:
			l.feeds[id] = true
		}
	}
	var start []string
	for _, m := range members {
		if m.Name != l.s.cluster.name && !l.following[m.Name] {
			l.following[m.Name] = true
			start = append(start, m.Name)
		}
	}
	l.mu.Unlock()
	for _, id := range gone {
		l.forget(id)
	}
	for _, name := range start {
		l.s.wg.Add(1)
		go func() {
			defer l.s.wg.Done()
			l.follow(name)
		}()
	}
}

// forget lets a mirror go: what it kept and what members said of it.
func (l *live) forget(id string) {
	var fs []*feed
	if m, ok := strings.CutPrefix(id, "*/"); ok {
		fs = l.s.hub.feedsOf(m)
	} else if f := l.s.hub.lookup(id); f != nil {
		fs = append(fs, f)
	}
	for _, f := range fs {
		l.mu.Lock()
		watched := l.feeds[f.id] || l.modules[f.module]
		l.mu.Unlock()
		if watched || l.s.heldHere(f.id) {
			continue
		}
		f.mu.Lock()
		f.msgs, f.bytes = nil, 0
		f.mu.Unlock()
		l.mu.Lock()
		delete(l.says, f.id)
		off, err := l.shown(f.id)
		l.s.hub.showStatus(f, off, err)
		l.mu.Unlock()
	}
}

// current is what viewers here watch, as sent to the members. A feed of a watched module comes with the module.
func (l *live) current() liveSet {
	l.mu.Lock()
	defer l.mu.Unlock()
	set := liveSet{Feeds: []string{}, Modules: slices.Sorted(maps.Keys(l.modules))}
	for id := range l.feeds {
		if f := l.s.hub.lookup(id); f == nil || !l.modules[f.module] {
			set.Feeds = append(set.Feeds, id)
		}
	}
	slices.Sort(set.Feeds)
	return set
}

// watched lists the feeds and modules that viewers here follow. Other members' streams aren't viewers.
func (h *hub) watched() (feeds, modules []string) {
	viewer := func(c *client) bool { return c.board != peerBoard }
	h.mu.RLock()
	all := slices.Collect(maps.Values(h.feeds))
	for m, cs := range h.watchers {
		if slices.ContainsFunc(cs, viewer) {
			modules = append(modules, m)
		}
	}
	h.mu.RUnlock()
	for _, f := range all {
		f.mu.Lock()
		subs := f.subs
		f.mu.Unlock()
		if slices.ContainsFunc(subs, viewer) {
			feeds = append(feeds, f.id)
		}
	}
	return feeds, modules
}

func (h *hub) feedsOf(module string) (out []*feed) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, f := range h.feeds {
		if f.module == module {
			out = append(out, f)
		}
	}
	return out
}

// resubscribe makes c follow feeds and modules instead of what it followed, starting each feed new to it with
// first(feed) and what the feed kept. Unlike subscribe, what it already followed doesn't start again.
func (h *hub) resubscribe(c *client, feeds []*feed, modules []string, first func(*feed) []byte) {
	drop := func(s []*client) []*client {
		return slices.DeleteFunc(slices.Clone(s), func(x *client) bool { return x == c })
	}
	start := func(f *feed) { // the caller holds f.mu
		c.push(first(f))
		for _, m := range f.msgs {
			c.push(m)
		}
	}
	for _, f := range c.feeds {
		if !slices.Contains(feeds, f) {
			f.mu.Lock()
			f.subs = drop(f.subs)
			f.mu.Unlock()
		}
	}
	for _, f := range feeds {
		if !slices.Contains(c.feeds, f) {
			f.mu.Lock()
			f.subs = append(slices.Clip(f.subs), c)
			start(f)
			f.mu.Unlock()
		}
	}
	var added []string
	var matching []*feed
	h.mu.Lock()
	for _, m := range c.modules {
		if !slices.Contains(modules, m) {
			h.watchers[m] = drop(h.watchers[m])
		}
	}
	for _, m := range modules {
		if !slices.Contains(c.modules, m) {
			h.watchers[m] = append(slices.Clip(h.watchers[m]), c)
			added = append(added, m)
		}
	}
	for _, f := range h.feeds {
		if slices.Contains(added, f.module) {
			matching = append(matching, f)
		}
	}
	h.mu.Unlock()
	for _, f := range matching {
		f.mu.Lock()
		start(f)
		f.mu.Unlock()
	}
	c.feeds, c.modules = feeds, modules
}

// ---- status

// combine is hub.setStatus in cluster mode: it takes the status this instance's own source gives a feed, tells
// the members that follow the feed, and shows what all of them say.
func (l *live) combine(f *feed, off bool, err string) {
	own := liveStatus{off || !l.s.heldHere(f.id), err} // a source still stopping where it no longer runs isn't online
	f.mu.Lock()
	l.lmu.Lock()
	old, had := l.local[f.id]
	l.local[f.id] = own
	l.lmu.Unlock()
	if !had || old != own {
		l.tell(f, own)
	}
	f.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	off, err = l.shown(f.id)
	if l.s.hub.showStatus(f, off, err) && l.s.hub.onStatus != nil {
		l.s.hub.onStatus(f, off, err)
	}
}

// shown is what a feed's viewers here see: online while this instance or any member says so, with that one's
// error; else offline with the first error any of them gives. The caller holds l.mu.
func (l *live) shown(id string) (bool, string) {
	var all []liveStatus
	l.lmu.Lock()
	if own, ok := l.local[id]; ok {
		all = append(all, own)
	}
	l.lmu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(l.says[id])) {
		all = append(all, l.says[id][name])
	}
	if i := slices.IndexFunc(all, func(st liveStatus) bool { return !st.Off }); i >= 0 {
		return false, all[i].Err
	}
	if i := slices.IndexFunc(all, func(st liveStatus) bool { return st.Err != "" }); i >= 0 {
		return true, all[i].Err
	}
	return true, ""
}

// tell sends this instance's own status of f to the members' streams that follow it. The caller holds f.mu.
func (l *live) tell(f *feed, own liveStatus) {
	frame := ownFrame(f, own)
	l.s.hub.mu.RLock()
	ws := l.s.hub.watchers[f.module]
	l.s.hub.mu.RUnlock()
	for _, c := range slices.Concat(f.subs, ws) {
		if c.board == peerBoard {
			c.push(frame)
		}
	}
}

// ownStatus starts a member's stream of f: this instance's own status of it, offline unless the feed comes from
// here. The caller holds f.mu.
func (l *live) ownStatus(f *feed) []byte {
	l.lmu.Lock()
	own, ok := l.local[f.id]
	l.lmu.Unlock()
	own.Off = own.Off || !ok || !l.s.heldHere(f.id)
	return ownFrame(f, own)
}

// ownFrame carries the feed's keep too, so a mirror keeps as many messages. The caller holds f.mu.
func ownFrame(f *feed, own liveStatus) []byte {
	b, _ := json.Marshal(struct {
		F string `json:"f"`
		M string `json:"m"`
		liveStatus
		K int `json:"k"`
	}{f.id, f.module, own, f.keep})
	return fmt.Appendf(nil, "%sdata: %s\n\n", statusEvent, b)
}

// heard takes a member's own status of a feed, and shows what all members say now.
func (l *live) heard(from string, f *feed, st liveStatus) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.says[f.id] == nil {
		l.says[f.id] = map[string]liveStatus{}
	}
	l.says[f.id][from] = st
	off, err := l.shown(f.id)
	l.s.hub.showStatus(f, off, err)
}

// heldHere says whether the feed comes from this instance: its agent is connected here, or its server source runs
// here. The server's own feeds are on each instance.
func (s *Server) heldHere(id string) bool {
	src, name, _ := strings.Cut(id, "/")
	if src == "server" {
		return builtinModules[name] != nil || s.holds("module:"+name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agents[src] != nil
}

// ---- streams from the other members

// follow keeps a stream open from member name while it's alive, and forgets what it said when it goes.
func (l *live) follow(name string) {
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.following, name)
		for id, by := range l.says {
			if _, ok := by[name]; !ok {
				continue
			}
			delete(by, name)
			if f := l.s.hub.lookup(id); f != nil {
				off, err := l.shown(id)
				l.s.hub.showStatus(f, off, err)
			}
		}
	}()
	wait := 100 * time.Millisecond
	for {
		m, ok := l.member(name)
		if !ok || l.s.ctx.Err() != nil {
			return
		}
		start := time.Now()
		err := l.stream(m)
		if _, ok := l.member(name); ok && l.s.ctx.Err() == nil {
			log.Printf("cluster: live data from %s: %v", name, err)
		}
		if time.Since(start) > time.Minute {
			wait = 100 * time.Millisecond
		}
		select {
		case <-l.s.ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Second)
	}
}

func (l *live) member(name string) (member, bool) {
	ms := l.s.cluster.alive("")
	i := slices.IndexFunc(ms, func(m member) bool { return m.Name == name })
	if i < 0 {
		return member{}, false
	}
	return ms[i], true
}

// stream reads one stream from m until it ends, and sends m what viewers here watch whenever that changes.
func (l *live) stream(m member) error {
	ctx, cancel := context.WithCancel(l.s.ctx)
	defer cancel()
	idle := time.AfterFunc(liveIdle, cancel)
	defer idle.Stop()
	resp, err := l.s.cluster.call(ctx, m, "GET", "/api/cluster/stream", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	done := make(chan error, 1)
	go func() { done <- l.read(m.Name, resp.Body, idle) }()
	tick := time.NewTicker(liveEvery)
	defer tick.Stop()
	var sent liveSet
	for first := true; ; first = false {
		if set := l.current(); first || !set.equal(sent) {
			if err := l.update(ctx, m, set); err != nil {
				cancel()
				<-done
				return err
			}
			sent = set
		}
		select {
		case err := <-done:
			return err
		case <-tick.C:
			if _, ok := l.member(m.Name); !ok {
				cancel()
				return <-done
			}
		}
	}
}

func (l *live) update(ctx context.Context, m member, set liveSet) error {
	b, _ := json.Marshal(set)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := l.s.cluster.call(ctx, m, "PUT", "/api/cluster/stream", b)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("sending what viewers watch: %s", resp.Status)
	}
	return nil
}

// read takes the frames of a member's stream into the mirrors here.
func (l *live) read(from string, body io.Reader, idle *time.Timer) error {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 80<<20)
	event := ""
	for sc.Scan() {
		idle.Reset(liveIdle)
		line := sc.Bytes()
		if e, ok := bytes.CutPrefix(line, []byte("event: ")); ok {
			event = string(e)
		} else if d, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
			l.frame(from, event == "status", d)
		} else if len(line) == 0 {
			event = ""
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// frame takes a member's own status of a feed, or a message, for what viewers here watch. A feed that comes from
// here has its own messages, and its own status counts with the member's.
func (l *live) frame(from string, status bool, b []byte) {
	var in struct {
		F, M string
		D    json.RawMessage
		liveStatus
		K       int
		Dropped int
	}
	if json.Unmarshal(b, &in) != nil {
		return
	}
	if in.Dropped > 0 {
		log.Printf("cluster: %s dropped %d messages for the viewers here: this instance didn't read them fast enough", from, in.Dropped)
		return
	}
	src, _, _ := strings.Cut(in.F, "/")
	l.mu.Lock()
	wanted := l.feeds[in.F] || l.modules[in.M]
	l.mu.Unlock()
	if !wanted || src == "*" || !validFeed(in.F) || !nameRe.MatchString(in.M) {
		return
	}
	f := l.s.hub.ensure(in.F, in.M, src != "server")
	switch held := l.s.heldHere(in.F); {
	case status:
		if in.K > 0 && !held {
			f.setKeep(in.K)
		}
		l.heard(from, f, in.liveStatus)
	case in.D != nil && !held:
		l.s.hub.add(f, in.D)
	}
}

// ---- streams to the other members

func (s *Server) liveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/cluster/stream", s.clusterStream)
	mux.HandleFunc("PUT /api/cluster/stream", s.watchStream)
	mux.HandleFunc("POST /api/cluster/who", s.clusterWho)
	mux.HandleFunc("GET /api/cluster/agents", s.clusterAgents)                 // cluster_agents.go
	mux.HandleFunc("POST /api/cluster/records", s.fromPeer(s.postPeerRecords)) // records.go: a change of records, for the viewers here
}

// clusterStream is another member's stream from this instance, of what it asks for with PUT: each feed this
// instance holds starts with its own status and what it kept, then come live frames.
func (s *Server) clusterStream(w http.ResponseWriter, r *http.Request) {
	peer := s.peerAuth(r)
	if peer == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	l := s.cluster.live
	ps := &peerStream{c: newClient(max(16<<20, 2*s.rule().MaxMessage)), done: make(chan struct{})}
	ps.c.board = peerBoard
	l.mu.Lock()
	old := l.streams[peer]
	l.streams[peer] = ps
	l.mu.Unlock()
	if old != nil {
		old.end() // the member opened it again
	}
	defer func() {
		l.mu.Lock()
		if l.streams[peer] == ps {
			delete(l.streams, peer)
		}
		l.mu.Unlock()
		ps.mu.Lock()
		s.hub.unsubscribe(ps.c)
		ps.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	bw := bufio.NewWriterSize(w, 64<<10)
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	w.WriteHeader(http.StatusOK)
	for {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		frames, dropped := ps.c.take()
		for _, b := range frames {
			if s.passOn(b) {
				bw.Write(b)
			}
		}
		if dropped > 0 {
			fmt.Fprintf(bw, "data: {\"dropped\":%d}\n\n", dropped)
		}
		if bw.Flush() != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ending(): // draining (drain.go): it left, so the other doesn't follow it again
			return
		case <-ps.done:
			return
		case <-ps.c.wake:
		case <-ping.C:
			bw.WriteString(": ping\n\n")
		}
	}
}

// passOn says whether a frame goes on to another member: this instance's own status, and the messages of feeds
// it holds. A mirror's messages came from its holder, which sends them itself.
func (s *Server) passOn(b []byte) bool {
	if bytes.HasPrefix(b, statusEvent) {
		return true
	}
	rest, ok := bytes.CutPrefix(b, []byte(`data: {"f":"`))
	if !ok {
		return false
	}
	id, _, _ := bytes.Cut(rest, []byte(`"`))
	f := s.hub.lookup(string(id))
	return f != nil && bytes.HasPrefix(b, f.prefix) && s.heldHere(f.id)
}

// watchStream sets what a member's stream from here follows: the feeds and modules viewers there watch.
func (s *Server) watchStream(w http.ResponseWriter, r *http.Request) {
	peer := s.peerAuth(r)
	if peer == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	var in liveSet
	if !readJSON(w, r, &in) {
		return
	}
	l := s.cluster.live
	l.mu.Lock()
	ps := l.streams[peer]
	l.mu.Unlock()
	if ps == nil {
		http.Error(w, "no stream from "+peer+" is open", http.StatusNotFound)
		return
	}
	var feeds []*feed
	for _, id := range in.Feeds {
		src, _, _ := strings.Cut(id, "/")
		if mod := s.moduleOf(id); validFeed(id) && src != "*" && mod != "" {
			if f := s.hub.ensure(id, mod, src != "server"); !slices.Contains(feeds, f) {
				feeds = append(feeds, f)
			}
		}
	}
	modules := slices.Compact(slices.Sorted(slices.Values(slices.DeleteFunc(in.Modules, func(m string) bool { return !nameRe.MatchString(m) }))))
	ps.mu.Lock()
	s.hub.resubscribe(ps.c, feeds, modules, l.ownStatus)
	ps.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// clusterWho answers whether an agent is connected here: 204 if it is, 404 if not.
func (s *Server) clusterWho(w http.ResponseWriter, r *http.Request) {
	if s.peerAuth(r) == "" {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	_, ok := s.agents[r.URL.Query().Get("agent")]
	s.mu.Unlock()
	if !ok {
		http.Error(w, "not connected here", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- requests for a feed held elsewhere

type heldKey struct{} // on a request elsewhere passes on: roles.go's forward marks it X-Unidash-Forwarded

// elsewhere passes r on to the member that holds feed id, when that's another one, and says whether it did. The
// answer comes back as it is. This instance audits the request; the holder, seeing X-Unidash-Forwarded, doesn't,
// and doesn't pass it on again.
func (s *Server) elsewhere(w http.ResponseWriter, r *http.Request, id string) bool {
	if s.cluster == nil || s.peerAuth(r) != "" && r.Header.Get("X-Unidash-Forwarded") != "" || s.heldHere(id) {
		return false
	}
	m, ok := s.cluster.live.holder(r.Context(), id)
	if !ok {
		return false // nowhere: this instance answers, as offline
	}
	s.forward(w, r.WithContext(context.WithValue(r.Context(), heldKey{}, true)), m)
	return true
}

// holder finds the member a feed comes from: one whose stream says it's online, else for a server source the
// holder of its lease, else for an agent whichever member says it's connected there.
func (l *live) holder(ctx context.Context, id string) (member, bool) {
	src, name, _ := strings.Cut(id, "/")
	by := ""
	l.mu.Lock()
	for n, st := range l.says[id] {
		if !st.Off && (by == "" || n < by) {
			by = n
		}
	}
	l.mu.Unlock()
	if by == "" && src == "server" && l.s.pg != nil {
		l.s.pg.QueryRowContext(ctx, `SELECT holder FROM unidash_leases WHERE name = $1 AND until > now()`, "module:"+name).Scan(&by)
	}
	others := slices.DeleteFunc(l.s.cluster.alive(""), func(m member) bool { return m.Name == l.s.cluster.name })
	if by != "" || src == "server" {
		i := slices.IndexFunc(others, func(m member) bool { return m.Name == by })
		if i < 0 {
			return member{}, false
		}
		return others[i], true
	}
	// shortcut: an agent connected nowhere costs a question to every member on each request about it; remember
	// the answer for a moment if that shows up in the load.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	found := make(chan member, len(others))
	var wg sync.WaitGroup
	for _, m := range others {
		wg.Go(func() {
			resp, err := l.s.cluster.call(ctx, m, "POST", "/api/cluster/who?agent="+url.QueryEscape(src), nil)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusNoContent {
					found <- m
				}
			}
		})
	}
	go func() {
		wg.Wait()
		close(found)
	}()
	m, ok := <-found
	return m, ok
}

// ---- where server sources run

// placeLoop runs each server source on the holder of its lease, module:<name>, and nowhere else, and copies the
// folders of those running here (cluster_sources.go), on goroutines of their own, so a slow copy doesn't hold it up.
func (s *Server) placeLoop() {
	l := s.cluster.live
	saved := time.Now()
	for {
		next := s.place()
		if time.Since(saved) >= sourceSaveEvery {
			saved = time.Now()
			for _, name := range l.placedNames() {
				s.saveRunning(name)
			}
		}
		select {
		case <-s.ctx.Done():
			ctx, cancel := context.WithTimeout(context.Background(), sourceStop()) // till lease.go's release lets others have them
			var wg sync.WaitGroup
			for _, name := range l.placedNames() {
				done := s.runnerDone(name)
				wg.Go(func() { s.saveStopped(ctx, name, done) })
			}
			wg.Wait()
			cancel()
			return
		case <-l.folders.wake:
		case <-time.After(time.Until(next)):
		}
	}
}

// place wants each source's lease, first if this instance is the source's first choice; starts the sources whose
// lease it got, once their folder is written back, and stops those whose lease it may lose or hands over to a first
// choice that came back or joined. It returns when to look again: at the latest when a source must stop.
func (s *Server) place() time.Time {
	c, l := s.cluster, s.cluster.live
	f := &l.folders
	next := time.Now().Add(liveEvery)
	insts := map[string]*Instance{}
	s.st.view(func(st *State) { maps.Copy(insts, st.Instances) })
	me, rules := c.self(), c.alive("rules")
	for name, inst := range insts {
		lease, m := "module:"+name, s.mod(inst.Module)
		first := firstChoice(rules, inst.Module, lease)
		switch {
		case !me.has("rules") || m == nil: // it can't run here
		case first.Name == c.name:
			c.want(lease)
		default:
			c.wantLate(lease)
		}
		c.mu.Lock()
		until := c.held[lease].Add(-sourceStop())
		c.mu.Unlock()
		held := time.Now().Before(until)
		if gone := f.leaving[name]; gone != nil {
			select {
			case <-gone:
				delete(f.leaving, name)
			default:
				continue // handed over: its lease goes once its folder is copied
			}
		}
		if !held {
			delete(f.loads, name) // a folder written back counts only while the lease stays here
		}
		// Once per incarnation of the first choice: if it doesn't take the source, whoever does keeps it.
		if to := first.Name + "#" + strconv.FormatInt(first.Inc, 10); held && first.Name != "" && first.Name != c.name &&
			time.Since(first.up) >= settleFor && l.gave[name] != to {
			l.gave[name] = to
			log.Printf("source %s: handing it over to %s, its first choice", name, first.Name)
			s.handOverSource(name, lease)
			continue
		}
		switch placed := l.runs(name); {
		case held && !placed:
			done, err := s.loaded(name)
			if !done {
				continue
			}
			if err != nil {
				log.Printf("source %s: not started here yet: getting its folder: %v", name, err)
				continue
			}
			l.place(name, true)
			s.startRunner(name, inst)
		case !held && placed:
			done := s.stopHere(name)
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				ctx, cancel := context.WithDeadline(context.Background(), until.Add(sourceStop()))
				defer cancel()
				s.saveStopped(ctx, name, done)
			}()
		}
		if held && until.Before(next) {
			next = until
		}
	}
	var gone []string
	c.mu.Lock()
	for _, w := range c.wanted {
		if name, ok := strings.CutPrefix(w, "module:"); ok && insts[name] == nil {
			gone = append(gone, name)
		}
	}
	c.mu.Unlock()
	for _, name := range gone {
		if l.runs(name) {
			l.place(name, false)
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.dropSource(name)
			}()
		}
		c.drop("module:" + name)
		delete(l.gave, name)
		delete(f.loads, name)
	}
	return next
}

// stopHere stops a server source running here, and returns what's closed once it has stopped.
func (s *Server) stopHere(name string) <-chan struct{} {
	s.cluster.live.place(name, false)
	done := s.runnerDone(name)
	s.stopRunner(name)
	if f := s.hub.lookup("server/" + name); f != nil {
		s.hub.setStatus(f, true, "")
	}
	return done
}

// handOverSource hands a source over to its first choice: it stops here, and this instance keeps renewing its lease
// until its folder is copied, then lets it go, so the first choice starts with all of it. The copy runs on its own
// goroutine; if the lease is lost meanwhile, the first choice starts with what was copied before.
func (s *Server) handOverSource(name, lease string) {
	l := s.cluster.live
	if !l.runs(name) {
		s.cluster.handOver(lease)
		return
	}
	done := s.stopHere(name)
	gone := make(chan struct{})
	l.folders.leaving[name] = gone
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(gone)
		ctx, cancel := s.cluster.leaseCtx(lease)
		s.saveStopped(ctx, name, done)
		cancel()
		s.cluster.handOver(lease)
	}()
}

// firstChoice is the member a server source should run on: by rendezvous hashing over the live rules members that
// can run its module, so a member that can't is never preferred. None if no member can.
func firstChoice(rules []member, module, lease string) member {
	can := slices.DeleteFunc(slices.Clone(rules), func(m member) bool { return !slices.Contains(m.Mods, module) })
	name := rendezvous(can, lease)
	i := slices.IndexFunc(can, func(m member) bool { return m.Name == name })
	if i < 0 {
		return member{}
	}
	return can[i]
}

// runsHere says whether a server source runs on this instance: always outside cluster mode, else once place
// started it here as the holder of its lease.
func (s *Server) runsHere(name string) bool { return s.cluster == nil || s.cluster.live.runs(name) }

func (l *live) runs(name string) bool {
	l.pmu.Lock()
	defer l.pmu.Unlock()
	return l.placed[name]
}

func (l *live) place(name string, here bool) {
	l.pmu.Lock()
	defer l.pmu.Unlock()
	if here {
		l.placed[name] = true
	} else {
		delete(l.placed, name)
	}
}

func (l *live) placedNames() []string {
	l.pmu.Lock()
	defer l.pmu.Unlock()
	return slices.Collect(maps.Keys(l.placed))
}

// sourceStop is how much of its lease a server source has left when it's stopped, so it's gone before another
// instance can take the lease. It's less than a renewal, so one slow renewal doesn't stop it.
// shortcut: 3 s, while module.go gives a module 5 s to stop after SIGTERM; one that takes longer when its lease is
// lost or its instance stops may overlap its next start elsewhere by up to 2 s (a hand-over waits for it); renew more
// often than every 5 s if a module needs that time.
func sourceStop() time.Duration { return leaseFor / 5 }

// rendezvous picks a member for key: the same on every instance that sees the same members, and when one comes
// or goes, only the keys it gets or had move.
func rendezvous(ms []member, key string) string {
	best, top := "", uint64(0)
	for _, m := range ms {
		if h := ringHash(m.Name + "\x00" + key); best == "" || h > top {
			best, top = m.Name, h
		}
	}
	return best
}
