// Terminals: an action a module declares with "terminal": true runs in a pseudo-terminal, on the server or on an
// agent, and a viewer who may press it types into it from the browser (ui-terminal.js). The same permission as
// pressing the action, audited when it opens and when it closes.
//
//	POST /api/feeds/{src}/{name}/terminal/{action}       {"args": {…}, "cols": 80, "rows": 24}
//	  a stream of JSON lines: {"id": "…"} first, then {"o": "<output, base64>"}, {} now and then, {"exit": "why"} last.
//	  Closing the request closes the terminal.
//	POST /api/feeds/{src}/{name}/terminal/{action}/{id}  {"in": "what was typed", "cols": 100, "rows": 30}: 204
//
// On an agent the server sends {"term": {…}} commands, the first with the module, action and arguments, later ones with
// input, a new size, or nothing (still open), and the agent answers with frames tagged "%<id>": {"ok": true} once it
// runs, {"o": …} and {"exit": …}. An agent closes a terminal it hasn't heard of for termAgentIdle.
package unidash

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	termPerUser   = 8                // terminals a user may have open at once, on one instance
	termBeat      = 15 * time.Second // how often the browser and the agent hear that it's still open
	termAgentIdle = 3 * termBeat
	termQueue     = 256 // output chunks waiting for the browser; an agent's past that end it
)

func (s *Server) terminalRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/feeds/{src}/{name}/terminal/{action}", s.openTerminal)
	mux.HandleFunc("POST /api/feeds/{src}/{name}/terminal/{action}/{id}", s.terminalInput)
}

// isTerminal says whether one of the module's actions opens a terminal.
func (m *Manifest) isTerminal(action string) bool {
	return slices.ContainsFunc(m.Actions, func(a Action) bool { return a.Name == action && a.Terminal })
}

// agentTerm is a terminal command to an agent.
type agentTerm struct {
	ID     string            `json:"id"`
	Module string            `json:"module,omitempty"` // with Action: open it
	Action string            `json:"action,omitempty"`
	Args   map[string]string `json:"args,omitempty"`
	In     []byte            `json:"in,omitempty"`
	Cols   int               `json:"cols,omitempty"`
	Rows   int               `json:"rows,omitempty"`
	Close  bool              `json:"close,omitempty"`
}

// termMsg is what comes back: output, that it runs, or that it ended and why.
type termMsg struct {
	O    []byte  `json:"o,omitempty"`
	OK   bool    `json:"ok,omitempty"`
	Exit *string `json:"exit,omitempty"`
}

// termSession is an open terminal, as the server keeps it.
type termSession struct {
	s                           *Server
	id, user, feed, action, agt string // agt: the agent it runs on, "" on the server
	out                         chan []byte
	started, done               chan struct{}
	startOnce, once             sync.Once
	exit                        string
	input                       func(in []byte, cols, rows int) error
	stop                        func()
}

var terminals sync.Map // id → *termSession

func (t *termSession) end(why string) {
	t.once.Do(func() {
		t.exit = why
		close(t.done)
		terminals.Delete(t.id)
		if t.stop != nil {
			t.stop()
		}
	})
}

// termDims keeps a size the browser sends within reason; 0 stays 0 (unchanged).
func termDims(cols, rows int) (int, int) { return min(max(cols, 0), 1000), min(max(rows, 0), 500) }

func (s *Server) openTerminal(w http.ResponseWriter, r *http.Request) {
	feed, action := r.PathValue("src")+"/"+r.PathValue("name"), r.PathValue("action")
	if !s.feedAccess(w, r, action) || s.elsewhere(w, r, feed) {
		return
	}
	user, u := s.who(r)
	if u == nil {
		http.Error(w, "terminals are for logged-in users", http.StatusForbidden)
		return
	}
	if m := s.manifest(s.moduleOf(feed)); m == nil || !m.isTerminal(action) {
		http.Error(w, action+" isn't a terminal of "+feed, http.StatusNotFound)
		return
	}
	var in struct {
		Args       map[string]string
		Cols, Rows int
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in)
	if err == io.EOF {
		err = nil
	}
	if err == nil {
		err = checkArgs(in.Args)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	n := 0
	terminals.Range(func(_, v any) bool {
		if t := v.(*termSession); t.s == s && t.user == user {
			n++
		}
		return true
	})
	if n >= termPerUser {
		http.Error(w, fmt.Sprintf("you have %d terminals open already: close one first", n), http.StatusTooManyRequests)
		return
	}
	cols, rows := termDims(in.Cols, in.Rows)
	t, err := s.startTerminal(feed, action, in.Args, cmp0(cols, 80), cmp0(rows, 24), user)
	what := strings.Replace(s.pressed(feed, action, in.Args), "Pressed ", "", 1)
	audit := func(e string, ok bool, msg string) {
		s.logAudit(auditEntry{User: user, Device: device(r), What: e + what, Target: "feed:" + feed, OK: ok, Error: msg, Org: max(s.orgOf(r), 1)})
	}
	if err != nil {
		audit("Opened a terminal: ", false, err.Error())
		if errors.Is(err, errNotFound) || errors.Is(err, errOffline) {
			httpError(w, err)
		} else {
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		return
	}
	audit("Opened a terminal: ", true, "")
	opened := time.Now()
	defer func() {
		t.end("closed")
		audit(fmt.Sprintf("Closed a terminal after %s (%s): ", time.Since(opened).Round(time.Second), t.exit), true, "")
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	send := func(v any) bool {
		rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return enc.Encode(v) == nil && rc.Flush() == nil
	}
	if !send(map[string]string{"id": t.id}) {
		return
	}
	beat := time.NewTicker(termBeat)
	defer beat.Stop()
	for {
		select {
		case b := <-t.out:
			for len(b) < 64<<10 && len(t.out) > 0 { // what's waiting goes together
				b = append(b, <-t.out...)
			}
			if !send(termMsg{O: b}) {
				return
			}
		case <-t.done:
			for len(t.out) > 0 {
				send(termMsg{O: <-t.out})
			}
			send(termMsg{Exit: &t.exit})
			return
		case <-beat.C:
			if !send(struct{}{}) {
				return
			}
			if t.agt != "" {
				t.input(nil, 0, 0) // still open
			}
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			t.end("the server stopped")
		}
	}
}

func cmp0(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func (s *Server) terminalInput(w http.ResponseWriter, r *http.Request) {
	feed, action := r.PathValue("src")+"/"+r.PathValue("name"), r.PathValue("action")
	if !s.feedAccess(w, r, action) || s.elsewhere(w, r, feed) {
		return
	}
	user, _ := s.who(r)
	v, ok := terminals.Load(r.PathValue("id"))
	t, _ := v.(*termSession)
	if !ok || t.s != s || t.user != user || t.feed != feed || t.action != action {
		http.Error(w, "no such terminal: it may have closed", http.StatusNotFound)
		return
	}
	var in struct {
		In         string
		Cols, Rows int
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	cols, rows := termDims(in.Cols, in.Rows)
	if err := t.input([]byte(in.In), cols, rows); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// startTerminal opens a terminal on a feed's module, on this server or on its agent.
func (s *Server) startTerminal(feed, action string, args map[string]string, cols, rows int, user string) (*termSession, error) {
	t := &termSession{s: s, id: rand.Text(), user: user, feed: feed, action: action, out: make(chan []byte, termQueue),
		started: make(chan struct{}), done: make(chan struct{})}
	src, name, _ := strings.Cut(feed, "/")
	if src == "server" {
		var inst *Instance
		var off string
		s.st.view(func(st *State) {
			if inst = st.Instances[name]; inst != nil {
				off = sourceOff(st, inst)
			}
		})
		if inst == nil || s.mod(inst.Module) == nil {
			return nil, errNotFound
		}
		if off != "" {
			return nil, errors.New(off)
		}
		m := s.mod(inst.Module)
		ctx, cancel := context.WithCancel(s.ctx)
		p, err := m.startTerminal(ctx, m.env(s.sourceEnv(name), inst.Settings), action, args, cols, rows)
		if err != nil {
			cancel()
			return nil, err
		}
		t.input, t.stop = p.input, func() { cancel(); p.master.Close() }
		terminals.Store(t.id, t)
		go func() {
			why := p.pump(func(b []byte) bool {
				select {
				case t.out <- b:
					return true
				case <-t.done:
					return false
				}
			})
			t.end(why)
		}()
		return t, nil
	}
	s.mu.Lock()
	c := s.agents[src]
	s.mu.Unlock()
	if c == nil {
		return nil, errOffline
	}
	if m := c.mods[name]; m == nil || !m.isTerminal(action) {
		return nil, errNotFound
	}
	t.agt = c.name
	t.input = func(in []byte, cols, rows int) error {
		return c.sendWait(agentCommand{Term: &agentTerm{ID: t.id, In: in, Cols: cols, Rows: rows}})
	}
	t.stop = func() { c.send(agentCommand{Term: &agentTerm{ID: t.id, Close: true}}) }
	terminals.Store(t.id, t)
	if err := c.sendWait(agentCommand{Term: &agentTerm{ID: t.id, Module: name, Action: action, Args: args, Cols: cols, Rows: rows}}); err != nil {
		t.end(err.Error())
		return nil, err
	}
	select {
	case <-t.started:
	case <-t.done:
		return nil, errors.New(t.exit)
	case <-c.kicked:
		t.end("the agent went offline")
		return nil, errOffline
	case <-time.After(15 * time.Second):
		t.end("no answer")
		return nil, errors.New("the agent didn't open it: an agent older than the server can't")
	}
	go func() {
		select {
		case <-c.kicked:
			t.end("the agent went offline")
		case <-t.done:
		}
	}()
	return t, nil
}

// sendWait sends an agent a command, waiting a moment for room rather than giving up at once.
func (c *agentConn) sendWait(cmd any) error {
	b, _ := json.Marshal(cmd)
	select {
	case c.cmds <- append(b, '\n'):
		return nil
	case <-c.kicked:
		return errOffline
	case <-time.After(5 * time.Second):
		return errors.New("agent is busy")
	}
}

// termFrame takes a frame "%<id>" an agent sent about one of its terminals.
func (s *Server) termFrame(c *agentConn, id string, payload []byte) {
	v, ok := terminals.Load(id)
	t, _ := v.(*termSession)
	var m termMsg
	if !ok || t.s != s || t.agt != c.name || json.Unmarshal(payload, &m) != nil {
		return
	}
	switch {
	case m.OK:
		t.startOnce.Do(func() { close(t.started) })
	case m.Exit != nil:
		t.end(clip(*m.Exit, 300))
	case len(m.O) > 0:
		select {
		case t.out <- m.O:
		default: // the browser doesn't keep up; waiting here would hold up all of the agent's messages
			t.end("the browser didn't keep up")
		}
	}
}

// ---- where it runs, on the server or an agent

// ptyProc is a terminal action's process, on the slave end of a pseudo-terminal whose master end is master.
type ptyProc struct {
	master *os.File
	cmd    *exec.Cmd
}

// startTerminal runs "run <action>" in a new pseudo-terminal of that size, with its arguments as ARG_<KEY> and
// TERM=xterm-256color. ctx ending stops it, and what it started, as for actions.
func (m *Module) startTerminal(ctx context.Context, env []string, action string, args map[string]string, cols, rows int) (*ptyProc, error) {
	switch {
	case !m.isTerminal(action):
		return nil, errNotFound
	case m.Blocked != "":
		return nil, errors.New(m.Blocked)
	}
	if err := checkArgs(args); err != nil {
		return nil, err
	}
	env = append(slices.Clip(env), "TERM=xterm-256color")
	for _, k := range slices.Sorted(maps.Keys(args)) {
		env = append(env, "ARG_"+strings.ToUpper(k)+"="+args[k])
	}
	master, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	defer slave.Close() // the process has its own
	setTermSize(master, cols, rows)
	cmd := m.command(ctx, env, action)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = ttyAttr() // a session of its own, still killed as a group: its id is its group's
	if err := cmd.Start(); err != nil {
		master.Close()
		return nil, err
	}
	return &ptyProc{master: master, cmd: cmd}, nil
}

// input types into the terminal and sets its size (0: as it is).
func (p *ptyProc) input(in []byte, cols, rows int) error {
	if cols > 0 && rows > 0 {
		setTermSize(p.master, cols, rows)
	}
	if len(in) == 0 {
		return nil
	}
	p.master.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := p.master.Write(in)
	return err
}

// pump passes the terminal's output to out until it ends (or out says to stop), and says why it ended.
func (p *ptyProc) pump(out func([]byte) bool) string {
	buf := make([]byte, 32<<10)
	for {
		n, err := p.master.Read(buf)
		if n > 0 && !out(slices.Clone(buf[:n])) {
			break
		}
		if err != nil { // EIO once nothing has the terminal open any more
			break
		}
	}
	p.master.Close()
	err := p.cmd.Wait()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return "exited"
	case errors.As(err, &ee) && ee.ExitCode() >= 0:
		return fmt.Sprintf("exited with status %d", ee.ExitCode())
	case errors.As(err, &ee):
		return "closed"
	}
	return err.Error()
}

// agentTermProc is a terminal running on an agent.
type agentTermProc struct {
	p     *ptyProc
	stop  context.CancelFunc
	timer *time.Timer // stops it when the server hasn't mentioned it for termAgentIdle
}

// terminal handles a terminal command from the server.
func (a *agent) terminal(c *agentTerm) {
	reply := func(ctx context.Context, m termMsg) {
		b, _ := json.Marshal(m)
		a.send(ctx, frame("%"+c.ID, b))
	}
	fail := func(err error) {
		why := err.Error()
		reply(a.ctx, termMsg{Exit: &why})
	}
	if v, ok := a.terms.Load(c.ID); ok {
		t := v.(*agentTermProc)
		t.timer.Reset(termAgentIdle)
		if c.Close {
			t.stop()
		} else if err := t.p.input(c.In, c.Cols, c.Rows); err != nil {
			t.stop()
		}
		return
	}
	if c.Action == "" || c.ID == "" || strings.ContainsAny(c.ID, "\t\n") {
		return // one that ended already
	}
	a.runsMu.Lock()
	r := a.runs[c.Module]
	a.runsMu.Unlock()
	switch m := a.mods[c.Module]; {
	case m == nil:
		fail(errNotFound)
		return
	case r == nil:
		fail(errTurnedOff)
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	p, err := r.mod.startTerminal(ctx, r.env, c.Action, c.Args, cmp0(c.Cols, 80), cmp0(c.Rows, 24))
	if err != nil {
		cancel()
		fail(err)
		return
	}
	stop := func() { cancel(); p.master.Close() }
	t := &agentTermProc{p: p, stop: stop, timer: time.AfterFunc(termAgentIdle, stop)}
	a.terms.Store(c.ID, t)
	reply(ctx, termMsg{OK: true})
	go func() {
		why := p.pump(func(b []byte) bool { reply(ctx, termMsg{O: b}); return ctx.Err() == nil })
		t.timer.Stop()
		a.terms.Delete(c.ID)
		reply(a.ctx, termMsg{Exit: &why})
		cancel()
	}()
}
