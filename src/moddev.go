package unidash

// unidash module dev runs a throwaway UniDash for one module while its author changes it: a temporary data folder,
// a port on 127.0.0.1, no local policy (it never reads or writes the machine's), the module straight from its
// folder as a server source or on a local agent, a dashboard of its widgets and a one-time login link. When a file
// in the folder changes it loads the module again (the module set swap, catalog.go) and open pages reload.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func moduleDevCmd(args []string) {
	fl := flag.NewFlagSet("module dev", flag.ExitOnError)
	port := fl.Int("port", 0, "port on 127.0.0.1 (default: a free one)")
	settings := fl.String("settings", "", "the module's settings, key=value separated by commas")
	role := fl.String("role", "", "server (a server source) or agent (on a local agent); default server, unless it only runs on agents")
	dirs := flagsAnywhere(fl, args)
	if len(dirs) != 1 {
		log.Fatal("usage: unidash module dev DIR [-port N] [-settings key=value,...] [-role server|agent]")
	}
	set, err := settingsFlag(*settings)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	d, err := startDev(dirs[0], *port, set, *role, os.Stdout)
	if err != nil {
		log.Fatal(err)
	}
	<-ctx.Done()
	fmt.Println("\nStopping; removing", d.data)
	d.stop()
}

// settingsFlag reads -settings: key=value pairs separated by commas. A comma not followed by key= is part of the
// value, so lists like checks=a: http://a, b: tcp b:22 pass whole.
func settingsFlag(s string) (map[string]string, error) {
	out := map[string]string{}
	var pairs []string
	for _, p := range strings.Split(s, ",") {
		if k, _, ok := strings.Cut(p, "="); len(pairs) > 0 && (!ok || !keyRe.MatchString(strings.TrimSpace(k))) {
			pairs[len(pairs)-1] += "," + p
			continue
		}
		pairs = append(pairs, p)
	}
	for _, kv := range pairs {
		if kv = strings.TrimSpace(kv); kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !keyRe.MatchString(k) {
			return nil, fmt.Errorf("-settings: %q isn't key=value", kv)
		}
		out[k] = v
	}
	return out, nil
}

// devAgent is the agent's name in a dev instance, and the source of its feeds.
const devAgent = "dev"

type devInstance struct {
	s        *Server
	dir, id  string
	role     string // "server" or "agent"
	feed     string // the module's feed: server/<id> or dev/<id>
	pushKey  string // a push module's key, printed for curl: the instance is on loopback and goes when it stops
	data     string // the temporary data folder
	URL      string // http://127.0.0.1:<port>
	Link     string // the one-time login link
	token    string
	used     atomic.Bool
	agentKey string
	out      io.Writer
	srv      *http.Server
	cancel   context.CancelFunc
	done     chan struct{} // closed when the watcher has stopped

	mu        sync.Mutex
	kinds     []string // the module's widget names, as on the dashboard
	problem   string   // why its latest files didn't load; "" when they did
	told      map[*client]bool
	stopAgent func()
	status    string // the feed's error as last printed
}

// startDev starts a dev instance for the module in dir. settings are its settings; role is "", "server" or "agent".
func startDev(dir string, port int, settings map[string]string, role string, out io.Writer) (*devInstance, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	m, err := devLoad(dir, out)
	if err != nil {
		return nil, fmt.Errorf("%s doesn't load:\n%v", dir, err)
	}
	if role == "" {
		role = defaultRole(m) // modtest.go
	}
	if err := devRuns(m, role); err != nil {
		return nil, err
	}
	if settings, err = checkSettings(&m.Manifest, settings, movedOf(&m.Manifest, settings), role); err != nil {
		return nil, fmt.Errorf("-settings: %v", err)
	}
	d := &devInstance{dir: dir, id: m.ID, role: role, out: out, token: rand.Text(), agentKey: rand.Text(), told: map[*client]bool{},
		done: make(chan struct{})}
	d.feed = "server/" + m.ID
	if role == "agent" {
		d.feed = devAgent + "/" + m.ID
	}
	if d.data, err = os.MkdirTemp("", "unidash-dev-"); err != nil {
		return nil, err
	}
	fail := func(err error) (*devInstance, error) {
		os.RemoveAll(d.data)
		return nil, err
	}
	st, err := openStore(filepath.Join(d.data, "data"))
	if err != nil {
		return fail(err)
	}
	d.kinds = widgetNames(m)
	err = st.update(func(s *State) error {
		s.Users["dev"] = &User{Admin: true, Edit: true, Modules: []string{"*"}, Actions: []string{"*"}} // no password: the link logs in
		if role == "server" {
			s.Instances[m.ID] = &Instance{Module: m.ID, Settings: settings}
			if m.Push != "" {
				d.pushKey = "udk_" + rand.Text()
				s.Instances[m.ID].PushKey = hashToken(d.pushKey)
			}
		} else {
			s.Agents[devAgent] = &AgentInfo{Token: hashToken(d.agentKey), Modules: []string{m.ID},
				Config: map[string]*AgentModule{m.ID: {Settings: settings}}}
		}
		s.Dashboards[m.ID] = &Dashboard{Slug: m.ID, Name: m.Name + " (module dev)", Theme: map[string]string{}, Widgets: devWidgets(m, d.feed)}
		return nil
	})
	if err != nil {
		st.lock.Close()
		return fail(err)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		st.lock.Close()
		return fail(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.URL = localURL(ln.Addr())
	d.Link = d.URL + "/dev/login/" + d.token
	run, all := devSet(m, role)
	d.s = newServer(ctx, st, run, d.URL)
	d.s.setModules(run, all) // s.modDir and s.policy stay "": nothing reads root's modules or policy
	d.s.start()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dev/login/{token}", d.login)
	mux.Handle("/", d.s.handler())
	d.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go d.srv.Serve(ln)
	if role == "agent" {
		d.startAgent(ctx, m)
	}
	where := "as the server source " + d.feed
	if role == "agent" {
		where = "on the local agent " + devAgent + " (" + d.feed + ")"
	}
	fmt.Fprintf(out, "UniDash module dev: %s (%s) from %s, %s\n", m.Name, m.ID, dir, where)
	fmt.Fprintf(out, "Open %s to log in (once; the link then stops working)\n", d.Link)
	if d.pushKey != "" {
		fmt.Fprintf(out, "Push to it like a device: curl -H 'Authorization: Bearer %s' -d '{...}' %s/api/push/%s\n", d.pushKey, d.URL, m.ID)
	}
	fmt.Fprintf(out, "Watching %s: saving a file reloads the module and the page. Ctrl-C stops and removes everything.\n", dir)
	go d.watch(ctx)
	return d, nil
}

// devLoad checks the module in dir as unidash module check does, printing its warnings to out, and loads it as the
// server would. Any error, the server's or an author's, keeps it from loading.
func devLoad(dir string, out io.Writer) (*Module, error) {
	_, issues := checkModule(dir, true)
	var errs []string
	for _, is := range issues {
		if is.Warn {
			fmt.Fprintln(out, is.line(dir))
		} else {
			errs = append(errs, is.line(dir))
		}
	}
	if len(errs) > 0 {
		return nil, errors.New(strings.Join(errs, "\n"))
	}
	return loadModule(dir)
}

// devRuns fails if m doesn't run in role.
func devRuns(m *Module, role string) error {
	switch {
	case role != "server" && role != "agent":
		return fmt.Errorf("-role is server or agent, not %q", role)
	case len(m.Runs) > 0 && !slices.Contains(m.Runs, role):
		return fmt.Errorf("this module runs on the %s only (runs in module.json): use -role %s", m.Runs[0], m.Runs[0])
	}
	return nil
}

// devSet is the server's module set: the module runs there, or is there only for its widgets.
func devSet(m *Module, role string) (run, all map[string]*Module) {
	all = map[string]*Module{m.ID: m}
	if role == "agent" {
		return map[string]*Module{}, all
	}
	return all, all
}

func widgetNames(m *Module) (names []string) {
	for _, k := range m.Widgets {
		names = append(names, k.Name)
	}
	return names
}

// devWidgets is one of each of m's widgets showing feed, left to right on a 12-column grid.
func devWidgets(m *Module, feed string) []*Widget {
	var ws []*Widget
	x, y, rowH := 0, 0, 0
	for i, k := range m.Widgets {
		if x+k.Size[0] > 12 {
			x, y, rowH = 0, y+rowH, 0
		}
		ws = append(ws, &Widget{ID: fmt.Sprintf("w%d", i+1), Feed: feed, Kind: k.Name, X: x, Y: y, W: k.Size[0], H: k.Size[1]})
		x, rowH = x+k.Size[0], max(rowH, k.Size[1])
	}
	return ws
}

// login is the one-time link: it logs its browser in as dev and opens the module's dashboard.
func (d *devInstance) login(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), []byte(d.token)) != 1 {
		http.NotFound(w, r)
		return
	}
	if !d.used.CompareAndSwap(false, true) {
		http.Error(w, "This link was used already: the browser that opened it is logged in. Start unidash module dev again for a new one.", http.StatusGone)
		return
	}
	if _, err := d.s.session(w, r, "dev", "unidash module dev", false, nil); err != nil {
		httpError(w, err)
		return
	}
	http.Redirect(w, r, "/d/"+d.id, http.StatusSeeOther)
}

// startAgent runs m on an agent in this process, connected to the dev server.
func (d *devInstance) startAgent(ctx context.Context, m *Module) {
	os.Setenv("STATE_DIRECTORY", filepath.Join(d.data, "agent")) // its spool, saved config and modules' state
	ctx, cancel := context.WithCancel(ctx)
	a := newAgent(ctx, d.URL, d.agentKey, map[string]*Module{m.ID: m})
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.run()
	}()
	d.stopAgent = func() {
		cancel()
		<-done
	}
}

// stop stops the instance and removes its data folder.
func (d *devInstance) stop() {
	d.cancel()
	<-d.done
	d.srv.Close()
	if d.stopAgent != nil {
		d.stopAgent()
	}
	d.s.availabilityStop("stopped")
	d.s.wg.Wait() // lets module processes shut down
	d.s.closeLogDB()
	d.s.closeLogStore()
	if d.s.auditSQL != nil {
		d.s.auditSQL.Close()
	}
	d.s.st.lock.Close()
	os.RemoveAll(d.data)
}

// watch looks at the module's folder a few times a second and reloads the module once a change has settled.
// It also prints the module's errors as they come and go, and tells pages that open of a problem.
func (d *devInstance) watch(ctx context.Context) {
	defer close(d.done)
	loaded := folderSum(d.dir)
	seen := loaded
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		sum := folderSum(d.dir)
		if sum != loaded && sum == seen { // changed, and the same as a moment ago: done saving
			loaded = sum
			d.reload(ctx)
		}
		seen = sum
		d.tellPages()
		d.printStatus()
	}
}

// folderSum sums up the names, sizes and times of the folder's files; editors' swap and backup files don't count.
func folderSum(dir string) string {
	var b strings.Builder
	filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if name := e.Name(); path != dir && (strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~")) {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info, err := e.Info(); err == nil {
			fmt.Fprintf(&b, "%s %d %d %v\n", path, info.Size(), info.ModTime().UnixNano(), info.Mode())
		}
		return nil
	})
	return b.String()
}

// reload loads the module from its folder again and puts it to use, or says why it can't.
func (d *devInstance) reload(ctx context.Context) {
	m, err := devLoad(d.dir, d.out)
	if err == nil {
		err = devRuns(m, d.role)
	}
	if err == nil {
		run, all := devSet(m, d.role)
		d.s.cat.load.Lock()
		why := d.s.useModules(run, all, d.id)
		d.s.cat.load.Unlock()
		if why != "" {
			err = fmt.Errorf("%s; stop and start unidash module dev to begin with a new history", why)
		}
	}
	if err != nil {
		d.mu.Lock()
		d.problem = fmt.Sprintf("The module's latest files didn't load, so it keeps running as it was:\n%v", err)
		clear(d.told) // every page hears of it
		d.mu.Unlock()
		fmt.Fprintf(d.out, "\n%s\n", d.problem)
		return
	}
	if d.role == "agent" {
		d.stopAgent()
		d.startAgent(ctx, m)
	}
	if kinds := widgetNames(m); !slices.Equal(kinds, d.kinds) { // widgets came or went: lay the dashboard out again
		d.kinds = kinds
		d.s.st.update(func(st *State) error {
			nd := *st.Dashboards[d.id]
			nd.Widgets = devWidgets(m, d.feed)
			st.Dashboards[d.id] = &nd
			return nil
		})
	}
	d.mu.Lock()
	d.problem = ""
	d.mu.Unlock()
	d.toBoard([]byte(`data: {"dev":{"reload":true}}` + "\n\n"))
	fmt.Fprintf(d.out, "Reloaded %s %s at %s\n", m.ID, m.Version, time.Now().Format("15:04:05"))
}

// toBoard sends a frame to every page showing the module's dashboard.
func (d *devInstance) toBoard(frame []byte) {
	h := d.s.hub
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.boards[d.id] {
		c.push(frame)
	}
}

// tellPages shows the current problem on the pages that haven't been told yet, like one opened since.
func (d *devInstance) tellPages() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.problem == "" {
		return
	}
	h := d.s.hub
	h.mu.RLock()
	defer h.mu.RUnlock()
	b, _ := json.Marshal(map[string]any{"dev": map[string]string{"error": d.problem}})
	frame := frameOf(b)
	for c := range h.boards[d.id] {
		if !d.told[c] {
			c.push(frame)
		}
	}
	d.told = maps.Clone(h.boards[d.id])
}

// printStatus prints the module's error on its feed, like a crash with what the script wrote on stderr, when it
// changes.
func (d *devInstance) printStatus() {
	f := d.s.hub.lookup(d.feed)
	if f == nil {
		return
	}
	f.mu.Lock()
	e := f.err
	f.mu.Unlock()
	if e == d.status {
		return
	}
	d.status = e
	if e == "" {
		fmt.Fprintf(d.out, "%s works again\n", d.feed)
	} else {
		fmt.Fprintf(d.out, "%s: %s\n", d.feed, e)
	}
}
