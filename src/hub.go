package unidash

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// A feed is one source of messages: "server/<instance>" or "<agent>/<module>". It keeps the
// latest messages for new viewers and the API, and passes each new one to every subscriber.
type feed struct {
	id, module string
	prefix     []byte       // start of this feed's server-sent event frames
	orgN       atomic.Int32 // its organization (orgs.go)

	mu    sync.Mutex
	keep  int
	msgs  [][]byte // frames, oldest first
	bytes int64
	last  time.Time
	err   string
	bad   string // the error shown because a message couldn't be saved; cleared by the next one saved
	off   bool
	subs  []*client // replaced, never changed in place, so it can be read after unlocking
}

func (f *feed) setKeep(n int) {
	f.mu.Lock()
	f.keep = n
	f.mu.Unlock()
}

// latest returns the newest message kept, or nil.
func (f *feed) latest() json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs) == 0 {
		return nil
	}
	return f.payload(f.msgs[len(f.msgs)-1])
}

func (f *feed) org() int { return int(f.orgN.Load()) }

// moveTo gives the feed to another organization (an agent or source made again there), without the messages it
// kept for the one before.
func (f *feed) moveTo(org int) {
	f.orgN.Store(int32(org))
	f.mu.Lock()
	f.msgs, f.bytes = nil, 0
	f.mu.Unlock()
}

// payload returns the message inside one of the feed's frames.
func (f *feed) payload(frame []byte) []byte { return frame[len(f.prefix) : len(frame)-3] }

func (f *feed) statusFrame() []byte {
	b, _ := json.Marshal(struct {
		F   string `json:"f"`
		M   string `json:"m"`
		Off bool   `json:"off"`
		E   string `json:"e"`
	}{f.id, f.module, f.off, f.err})
	return frameOf(b)
}

func frameOf(b []byte) []byte { return append(append([]byte("data: "), b...), "\n\n"...) }

// A client is one browser connection. Its queue is bounded: when the browser can't keep up,
// messages are dropped and counted instead of slowing down the agents.
type client struct {
	mu      sync.Mutex
	q       [][]byte
	n, max  int
	dropped int
	wake    chan struct{}

	feeds   []*feed
	modules []string
	board   string
	org     int // the organization whose feeds of modules it gets; 0: every one's (another instance)
}

func newClient(max int) *client { return &client{max: max, wake: make(chan struct{}, 1)} }

func (c *client) push(b []byte) {
	c.mu.Lock()
	if c.n+len(b) > c.max {
		c.dropped++
	} else {
		c.q = append(c.q, b)
		c.n += len(b)
	}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *client) take() ([][]byte, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	q, d := c.q, c.dropped
	c.q, c.n, c.dropped = nil, 0, 0
	return q, d
}

type hub struct {
	rules     *atomic.Pointer[Rules]
	db        atomic.Pointer[logDB]               // nil until opened, replaced by a restore
	logs      atomic.Pointer[logStore]            // the same, for log modules' lines
	onStatus  func(f *feed, off bool, err string) // optional: called after a feed's status changes
	noHistory atomic.Pointer[map[string]bool]     // feeds and modules not to save

	combine atomic.Pointer[func(f *feed, off bool, err string)] // cluster mode: setStatus goes here, as other instances count too (cluster_live.go)

	orgOf    func(id string) int                      // a feed's organization (orgs.go); nil: 1
	intake   func(f *feed, org int, lines, bytes int) // holds log lines to their organization's rates (quota.go); nil: none
	signals  func(f *feed, msg []byte) (int64, bool)  // saves a message of spans or profiles, if it's one (spanstore.go); nil: none
	late     func(when int64)                         // told of a message an agent printed while away, saved at when (slo.go); nil: none
	backfill func(f *feed, msg []byte) bool           // saves a message of past points, if it's one (backfill.go); nil: none

	mu       sync.RWMutex
	feeds    map[string]*feed
	watchers map[string][]*client // module → clients watching "*/<module>"
	boards   map[string]map[*client]bool
}

func newHub(rules *atomic.Pointer[Rules]) *hub {
	return &hub{rules: rules, feeds: map[string]*feed{}, watchers: map[string][]*client{}, boards: map[string]map[*client]bool{}}
}

func (h *hub) lookup(id string) *feed {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.feeds[id]
}

// feedKey is where an organization's feed is kept: the server's own log feeds (server/push…) are one per
// organization, the rest one each.
func feedKey(org int, id string) string {
	if org > 1 && perOrgFeed(id) {
		return id + "\x00" + strconv.Itoa(org)
	}
	return id
}

// lookupIn is lookup for an organization: its own copy of the server's own log feeds.
func (h *hub) lookupIn(org int, id string) *feed { return h.lookup(feedKey(org, id)) }

// ensure returns the feed, creating it (offline if off is set) when it doesn't exist yet.
func (h *hub) ensure(id, module string, off bool) *feed { return h.ensureIn(0, id, module, off) }

// ensureIn is ensure for a feed of an organization: org's copy of the server's own log feeds, else the feed,
// moved to org if it's another (an agent or source made again in another organization). org 0 is the feed's own.
func (h *hub) ensureIn(org int, id, module string, off bool) *feed {
	key := feedKey(org, id)
	if f := h.lookup(key); f != nil {
		if org > 0 && f.org() != org {
			f.moveTo(org)
		}
		return f
	}
	if org == 0 {
		org = 1
		if h.orgOf != nil && !perOrgFeed(id) {
			org = orgID(h.orgOf(id)) // before taking h.mu: it takes the store's lock
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if f := h.feeds[key]; f != nil {
		return f
	}
	idj, _ := json.Marshal(id)
	modj, _ := json.Marshal(module)
	prefix := append(append(append(append([]byte(`data: {"f":`), idj...), `,"m":`...), modj...), `,"d":`...)
	f := &feed{id: id, module: module, prefix: prefix, keep: 1, off: off}
	f.orgN.Store(int32(org))
	h.feeds[key] = f
	return f
}

// publish sends a message (one line of JSON) to everyone watching the feed, and saves it in the
// log database, unless the history settings say not to save that feed or module. A message that
// doesn't fit its module's table is still shown, and the feed says why it wasn't saved.
// For a log module's message it returns the seq the log store must commit before its lines are
// safe (0: nothing to wait for), so agents can be told when to forget them.
func (h *hub) publish(f *feed, msg []byte) (seq int64) { return h.publishAt(f, msg, 0) }

// publishAt is publish for a message printed at when (Unix ns; 0: now), which an agent sent late: it's saved at that
// time, and viewers get it with that time as its "ts", which charts place it by, unless it has a time of its own.
func (h *hub) publishAt(f *feed, msg []byte, when int64) (seq int64) {
	if when != 0 && h.late != nil {
		h.late(when)
	}
	if h.backfill != nil && h.backfill(f, msg) {
		return 0
	}
	if h.signals != nil {
		if seq, ok := h.signals(f, msg); ok {
			return seq
		}
	}
	if h.figures(f, msg, when) {
		return 0
	}
	if ls := h.logs.Load(); ls != nil {
		if sp := ls.spec(f.module); sp != nil {
			return h.publishLogs(ls, sp, f, msg, when)
		}
	}
	h.add(f, withTime(msg, when))
	db := h.db.Load()
	if db == nil || h.unsaved(f) {
		return 0
	}
	h.saved(f, db.append(f, msg, when))
	return 0
}

// withTime is a message printed at when (0: now) with that time as its "ts", unless it has ts, time or t already.
func withTime(msg []byte, when int64) []byte {
	var top map[string]json.RawMessage
	if when == 0 || json.Unmarshal(msg, &top) != nil || top == nil || top["time"] != nil || top["t"] != nil {
		return msg
	}
	return stampLog(msg, &LogSpec{}, time.Unix(0, when)) // adds "ts" to an object without one
}

// figures saves a message of a module with logs, traces or profiles that names one of its tables in its "table" key,
// like a receiver's figures by service, and says whether it was one. Viewers don't get it: such a module's kept
// messages are its lines and counts, which rows of figures would push out.
func (h *hub) figures(f *feed, msg []byte, when int64) bool {
	db, ls := h.db.Load(), h.logs.Load()
	if db == nil || ls == nil || !bytes.Contains(msg, []byte(`"table"`)) {
		return false
	}
	db.tmu.RLock()
	tabs := db.tables[f.module]
	db.tmu.RUnlock()
	if tr, pr := ls.signalSpecs(f.module); len(tabs) == 0 || ls.spec(f.module) == nil && tr == nil && pr == nil {
		return false
	}
	var m struct {
		Table string `json:"table"`
	}
	if json.Unmarshal(msg, &m) != nil || m.Table == "" || tabs[m.Table] == nil {
		return false
	}
	if !h.unsaved(f) {
		h.saved(f, db.append(f, msg, when))
	}
	return true
}

// publishLogs sends a log module's message to viewers as log lines, one frame each, the same
// for every module, and saves them in the log store.
func (h *hub) publishLogs(ls *logStore, sp *LogSpec, f *feed, msg []byte, when int64) (seq int64) {
	return h.saveLines(ls, f, sp.parse(msg, cmp.Or(when, time.Now().UnixNano()), h.rules.Load().MaxLogLine), 0) // lines without a time of their own get when
}

// saveLines is publishLogs once the message is lines; later more of the same push will follow them.
func (h *hub) saveLines(ls *logStore, f *feed, lines []parsedLine, later int) (seq int64) {
	for i := h.unseen(f, len(lines), later); i < len(lines); i++ {
		frame := lines[i].appendFrame(f.prefix[:len(f.prefix):len(f.prefix)]) // made once, not copied into a frame
		h.addFrame(f, append(frame, "}\n\n"...))
	}
	if h.unsaved(f) {
		return 0
	}
	if h.intake != nil {
		n := 0
		for i := range lines {
			n += len(lines[i].line) + len(lines[i].fields)
		}
		h.intake(f, f.org(), len(lines), n)
	}
	seq, err := ls.appendLines(f.org(), f.id, f.module, lines, true)
	h.saved(f, err)
	return seq
}

// unseen is how many of n new messages of a feed, the first ones, no viewer would get: nobody watches the feed, and
// it keeps only its last f.keep of these and the later ones that follow, so making them is wasted (a busy push brings
// thousands at once).
func (h *hub) unseen(f *feed, n, later int) int {
	f.mu.Lock()
	keep, subs := f.keep, len(f.subs)
	f.mu.Unlock()
	h.mu.RLock()
	watchers := len(h.watchers[f.module])
	h.mu.RUnlock()
	if subs > 0 || watchers > 0 {
		return 0
	}
	return min(n, max(0, n+later-max(keep, 1)))
}

// unsaved says whether the history settings of the feed's organization say not to save the feed or its module.
func (h *hub) unsaved(f *feed) bool {
	off, org := h.noHistory.Load(), strconv.Itoa(f.org())+" "
	return off != nil && ((*off)[org+f.id] || (*off)[org+f.module])
}

// saved shows why a message wasn't saved (err), or clears that once one is.
func (h *hub) saved(f *feed, err error) {
	f.mu.Lock()
	was, cur, off := f.bad, f.err, f.off
	f.bad = ""
	var part partlySaved
	if errors.As(err, &part) {
		f.bad = clip(err.Error(), 200)
	} else if err != nil {
		f.bad = "not saved: " + clip(err.Error(), 200)
	}
	now := f.bad
	f.mu.Unlock()
	if now != "" && now != cur {
		h.setStatus(f, off, now)
	} else if now == "" && was != "" && cur == was {
		h.setStatus(f, off, "")
	}
}

// add keeps a message in the feed and sends it to viewers, without saving it. It returns how many
// messages the feed keeps.
func (h *hub) add(f *feed, msg []byte) (keep int) {
	frame := make([]byte, 0, len(f.prefix)+len(msg)+3)
	return h.addFrame(f, append(append(append(frame, f.prefix...), msg...), "}\n\n"...))
}

// addFrame is add for a frame made already: the feed's prefix, the message and "}\n\n".
func (h *hub) addFrame(f *feed, frame []byte) (keep int) {
	maxKeep := h.rules.Load().MaxKeep
	f.mu.Lock()
	f.msgs = append(f.msgs, frame)
	f.bytes += int64(len(frame))
	for len(f.msgs) > 0 && (len(f.msgs) > f.keep || f.bytes > maxKeep) {
		f.bytes -= int64(len(f.msgs[0]))
		f.msgs[0] = nil
		f.msgs = f.msgs[1:]
	}
	f.last = time.Now()
	subs, keep := f.subs, f.keep
	f.mu.Unlock()
	h.send(f, subs, frame)
	return keep
}

// setStatus marks a feed offline or failing ("" clears the error) and tells viewers if that changed.
func (h *hub) setStatus(f *feed, off bool, err string) {
	if c := h.combine.Load(); c != nil {
		(*c)(f, off, err)
		return
	}
	if h.showStatus(f, off, err) && h.onStatus != nil {
		h.onStatus(f, off, err)
	}
}

// showStatus shows viewers the feed's status, and says whether it changed.
func (h *hub) showStatus(f *feed, off bool, err string) bool {
	f.mu.Lock()
	changed := f.off != off || f.err != err
	f.off, f.err = off, err
	subs, frame := f.subs, f.statusFrame()
	f.mu.Unlock()
	if changed {
		h.send(f, subs, frame)
	}
	return changed
}

func (h *hub) send(f *feed, subs []*client, frame []byte) {
	for _, c := range subs {
		c.push(frame)
	}
	h.mu.RLock()
	watchers := h.watchers[f.module]
	h.mu.RUnlock()
	for _, c := range watchers {
		if c.org == 0 || c.org == f.org() {
			c.push(frame)
		}
	}
}

// subscribe starts sending the feeds, and every feed of the given modules, to c, beginning
// with what each feed has kept.
func (h *hub) subscribe(c *client, board string, feeds []*feed, modules []string) {
	c.feeds, c.modules, c.board = feeds, modules, board
	for _, f := range feeds {
		f.mu.Lock()
		f.subs = append(slices.Clip(f.subs), c)
		h.snapshot(c, f)
		f.mu.Unlock()
	}
	h.mu.Lock()
	for _, m := range modules {
		h.watchers[m] = append(slices.Clip(h.watchers[m]), c)
	}
	if h.boards[board] == nil {
		h.boards[board] = map[*client]bool{}
	}
	h.boards[board][c] = true
	var matching []*feed
	for _, f := range h.feeds {
		if slices.Contains(modules, f.module) && (c.org == 0 || c.org == f.org()) {
			matching = append(matching, f)
		}
	}
	h.mu.Unlock()
	for _, f := range matching {
		f.mu.Lock()
		h.snapshot(c, f)
		f.mu.Unlock()
	}
}

// snapshot queues what f has kept. The caller holds f.mu.
func (h *hub) snapshot(c *client, f *feed) {
	for _, m := range f.msgs {
		c.push(m)
	}
	c.push(f.statusFrame())
}

func (h *hub) unsubscribe(c *client) {
	drop := func(s []*client) []*client {
		return slices.DeleteFunc(slices.Clone(s), func(x *client) bool { return x == c })
	}
	for _, f := range c.feeds {
		f.mu.Lock()
		f.subs = drop(f.subs)
		f.mu.Unlock()
	}
	h.mu.Lock()
	for _, m := range c.modules {
		h.watchers[m] = drop(h.watchers[m])
	}
	delete(h.boards[c.board], c)
	h.mu.Unlock()
}

// reload tells everyone viewing a dashboard to load it again.
func (h *hub) reload(board string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.boards[board] {
		c.push([]byte("data: {\"reload\":true}\n\n"))
	}
}
