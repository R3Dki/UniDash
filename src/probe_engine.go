package unidash

// The probe's engine. Its checks are rows of its module's checks table (records.go), which its widget's form edits:
// a row has a name, a group, whether it's on, every and timeout, and its kind's options in that kind's column (http,
// steps, tcp, ping, dns or cert: an object as the old Checks setting's JSON had them). It reads them as it starts and
// again whenever one changes (the stream of self/probe says so), without restarting: a check that didn't change carries
// on as it was, a changed one starts again, and a removed one stops. On an agent it keeps the checks it read last, and
// runs those when it starts while the server can't be reached (recordsKept). The old Checks setting moves into the table once
// (moveChecks). Every message carries each check's state for the widget (probeView), and "unidash probe run [check]",
// the module's Run now, runs one check, or all of them, at once.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const probeModule = "probe"

// probeKinds are the kinds of check, each a column of the checks table holding its options.
var probeKinds = []string{"http", "steps", "tcp", "ping", "dns", "cert"}

// checkState is a check as the widget lists it.
type checkState struct {
	ID        string `json:"id"` // its key in the checks table
	Name      string `json:"name"`
	Group     string `json:"group,omitempty"`
	Type      string `json:"type,omitempty"`
	Target    string `json:"target,omitempty"`
	State     string `json:"state"`                // up, down, waiting (to run the first time), off, or broken: it can't run, error says why
	Took      string `json:"took,omitempty"`       // the latest run's time, like 231 ms
	Days      *int   `json:"days,omitempty"`       // the days its certificate has left
	Error     string `json:"error,omitempty"`      // why it fails now, or can't run
	LastError string `json:"last_error,omitempty"` // why it failed last, also once it passes again
	FailedAt  int64  `json:"failed_at,omitempty"`  // when, in Unix seconds
	Since     int64  `json:"since,omitempty"`      // since when it's up or down
	At        int64  `json:"at,omitempty"`         // its latest run

	def string // what it runs, as JSON: a change starts it again
	on  bool   // it runs
}

// probeView is every check's state, in every message: down and checks for rules, the rest for the widget, whose
// layout filters list by state and group with where.
type probeView struct {
	Down    int            `json:"down"`
	Checks  map[string]int `json:"checks"`
	Total   int            `json:"total"`
	Passing int            `json:"passing"`
	List    []checkState   `json:"list"`  // by group and name
	Certs   []checkState   `json:"certs"` // those with a certificate, the soonest to expire first
	Problem string         `json:"problem,omitempty"`
}

// checkDef is a row of the checks table, ready to run (c), or with the problem that keeps it from running.
type checkDef struct {
	id, name, group string
	on              bool
	c               *probeCheck
	problem, def    string
}

type probeTask struct {
	c    *probeCheck
	ctx  context.Context
	stop context.CancelFunc
	now  chan chan probeResult // Run now: it runs at once and sends its result back
}

type prober struct {
	out   io.Writer
	vars  map[string]string // the secrets
	every float64           // the module's seconds between runs
	ctx   context.Context   // the engine's, which checks run in

	mu      sync.Mutex
	state   map[string]int    // each check's latest up, by name
	hide    *strings.Replacer // the secrets' values, out of what it prints; made on the first report
	tasks   map[string]*probeTask
	info    map[string]*checkState // by key
	recErr  string                 // why it can't read its checks now
	moveErr string                 // why the old Checks setting stays
	setting string                 // the old Checks setting, until it's in the records
	wg      sync.WaitGroup
}

func newProber(ctx context.Context, out io.Writer, vars map[string]string, every float64) *prober {
	return &prober{ctx: ctx, out: out, vars: vars, every: every, state: map[string]int{}, tasks: map[string]*probeTask{}, info: map[string]*checkState{}}
}

// rowCheck is a row of the checks table as a check in the old setting's JSON: its kind's options, spread out beside
// its name, every and timeout.
func rowCheck(row map[string]any) (map[string]any, error) {
	c := map[string]any{}
	for _, kind := range probeKinds {
		if row[kind] == nil {
			continue
		}
		opts, ok := row[kind].(map[string]any)
		if !ok {
			return c, fmt.Errorf("its %s column isn't an object of options", kind)
		}
		maps.Copy(c, opts)
		c["type"] = kind
		for _, k := range []string{"name", "every", "timeout"} {
			if v, ok := row[k]; ok && v != nil {
				c[k] = v
			} else {
				delete(c, k)
			}
		}
		return c, nil
	}
	return c, errors.New("it doesn't say what it checks: edit it and pick a kind")
}

// checkDefs are the checks table's rows as checks: those that can't run say why, as does a second of one name.
func checkDefs(rows []map[string]any, every float64) []*checkDef {
	var out []*checkDef
	seen := map[string]bool{}
	for _, row := range rows {
		d := &checkDef{on: row["enabled"] != false}
		d.id, _ = row["id"].(string)
		d.name, _ = row["name"].(string)
		d.group, _ = row["group"].(string)
		m, err := rowCheck(row)
		b, _ := json.Marshal(m)
		d.def = string(b)
		switch {
		case err != nil:
		case len(out) >= probeMaxChecks:
			err = fmt.Errorf("only %d checks run on one machine", probeMaxChecks)
		default:
			if d.c, err = checkFrom(m, every); err == nil && seen[d.c.Name] {
				err = fmt.Errorf("another check is called %s", d.c.Name)
			}
		}
		if err != nil {
			d.c, d.problem = nil, clip(err.Error(), 300)
		} else {
			seen[d.c.Name] = true
		}
		d.name = cmp.Or(d.name, d.id)
		out = append(out, d)
	}
	return out
}

// checkRows are the old Checks setting's checks as rows of the checks table, keyed c1, c2… in their order: name, every
// and timeout in their columns, the rest in its kind's. A check that's wrong is a row too, to show what's wrong.
func checkRows(text string) ([]map[string]any, error) {
	raw, err := rawChecks(text)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for i, m := range raw {
		if m == nil {
			continue
		}
		kind, _ := m["type"].(string)
		if s, _ := m["steps"].([]any); kind == "" {
			kind = map[bool]string{true: "steps", false: "http"}[len(s) > 0] // as prepare tells them
		}
		if !slices.Contains(probeKinds, kind) {
			return nil, fmt.Errorf("check %d: type must be http, steps, tcp, ping, dns or cert, not %q", i+1, kind)
		}
		row, opts := map[string]any{"id": "c" + strconv.Itoa(i+1), "enabled": true}, map[string]any{}
		for k, v := range m {
			switch k {
			case "name", "every", "timeout":
				row[k] = v
			case "type":
			default:
				opts[k] = v
			}
		}
		row[kind] = opts
		rows = append(rows, row)
	}
	return rows, nil
}

// apply puts these checks in place of those it runs: one that didn't change carries on, a changed one starts again
// (staggered, not all at once), and those no longer there stop.
func (p *prober) apply(defs []*checkDef) {
	p.mu.Lock()
	defer p.mu.Unlock()
	keep, n := map[string]bool{}, 0
	for _, d := range defs {
		keep[d.id] = true
		runs := d.c != nil && d.on
		st := p.info[d.id]
		if st == nil || st.def != d.def || st.on != runs {
			if t := p.tasks[d.id]; t != nil {
				t.stop()
				delete(p.tasks, d.id)
			}
			st = &checkState{ID: d.id, def: d.def, on: runs}
			p.info[d.id] = st
			if runs {
				p.start(d.id, d.c, time.Duration(n)*200*time.Millisecond)
				n++
			}
		}
		st.Name, st.Group = d.name, d.group
		if d.c != nil {
			st.Type, st.Target = d.c.Type, d.c.target()
		}
		switch {
		case !d.on:
			st.State = "off"
		case d.c == nil:
			st.State, st.Error = "broken", d.problem
		case st.State == "":
			st.State = "waiting"
		}
	}
	for id := range p.info {
		if !keep[id] {
			if t := p.tasks[id]; t != nil {
				t.stop()
				delete(p.tasks, id)
			}
			delete(p.info, id)
		}
	}
	p.state = map[string]int{}
	for _, st := range p.info {
		if st.State == "up" || st.State == "down" {
			p.state[st.Name] = map[string]int{"up": 1}[st.State]
		}
	}
}

func (p *prober) start(id string, c *probeCheck, wait time.Duration) {
	ctx, stop := context.WithCancel(p.ctx)
	t := &probeTask{c: c, ctx: ctx, stop: stop, now: make(chan chan probeResult)}
	p.tasks[id] = t
	p.wg.Go(func() { p.loop(id, t, wait) })
}

// loop runs a check every c.Every seconds, from its start to the next one's, and at once for Run now.
func (p *prober) loop(id string, t *probeTask, wait time.Duration) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		var reply chan probeResult
		select {
		case <-t.ctx.Done():
			return
		case <-timer.C:
		case reply = <-t.now:
		}
		start := time.Now()
		r := p.run(t.ctx, t.c)
		if t.ctx.Err() != nil {
			return // stopped meanwhile: not a failure of the check
		}
		r, ok := p.reportRun(t, id, r)
		if !ok {
			return // changed or gone meanwhile
		}
		if reply != nil {
			reply <- r
		}
		timer.Reset(max(time.Duration(t.c.Every*float64(time.Second))-time.Since(start), 0))
	}
}

// report prints a run's result (of the check keyed id), with every check's state, and returns it as printed.
func (p *prober) report(id string, r probeResult) probeResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reportLocked(id, r)
}

// reportRun reports a run of task t, unless the check changed or went while it ran.
func (p *prober) reportRun(t *probeTask, id string, r probeResult) (probeResult, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tasks[id] != t {
		return r, false
	}
	return p.reportLocked(id, r), true
}

func (p *prober) reportLocked(id string, r probeResult) probeResult {
	if p.hide == nil {
		p.hide = secretHider(p.vars)
	}
	r.Error, r.Note = p.hide.Replace(r.Error), p.hide.Replace(r.Note)
	for i := range r.Steps {
		r.Steps[i].Error = p.hide.Replace(r.Steps[i].Error)
	}
	if p.info == nil {
		p.info = map[string]*checkState{}
	}
	st := p.info[id]
	if st == nil { // a check run alone, by hand or in a test
		st = &checkState{ID: id, Name: r.Check, Type: r.Type, Target: r.Target}
		p.info[id] = st
	}
	now, state := time.Now().Unix(), map[int]string{1: "up", 0: "down"}[r.Up]
	if st.State != state {
		st.Since = now
	}
	st.State, st.At, st.Error, st.Took, st.Days = state, now, clip(r.Error, 200), took(r.Duration), nil
	if r.DaysLeft != nil {
		d := int(math.Floor(*r.DaysLeft))
		st.Days = &d
	}
	if r.Up == 0 {
		st.LastError, st.FailedAt = cmp.Or(st.Error, "it failed"), now
	}
	p.state[r.Check] = r.Up
	r.Uptime = float64(100 * r.Up)
	r.probeView = p.viewLocked()
	b, _ := json.Marshal(r)
	p.out.Write(append(b, '\n'))
	return r
}

// took writes a run's time: 231 ms, 1.25 s.
func took(s float64) string {
	if s < 1 {
		return strconv.Itoa(int(math.Round(s*1000))) + " ms"
	}
	return strconv.FormatFloat(s, 'f', 2, 64) + " s"
}

// printView prints every check's state alone, when they change without a run.
func (p *prober) printView() {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, _ := json.Marshal(p.viewLocked())
	p.out.Write(append(b, '\n'))
}

func (p *prober) viewLocked() probeView {
	v := probeView{Checks: maps.Clone(p.state), List: []checkState{}, Certs: []checkState{}}
	for _, up := range p.state {
		v.Down += 1 - up
	}
	for _, st := range p.info {
		v.List = append(v.List, *st)
	}
	slices.SortFunc(v.List, func(a, b checkState) int {
		return cmp.Or(naturalCompare(strings.ToLower(a.Group), strings.ToLower(b.Group)), naturalCompare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	for _, st := range v.List {
		if st.State == "up" {
			v.Passing++
		}
		if st.Days != nil {
			v.Certs = append(v.Certs, st)
		}
	}
	slices.SortStableFunc(v.Certs, func(a, b checkState) int { return cmp.Compare(*a.Days, *b.Days) })
	v.Total = len(v.List)
	v.Problem = strings.Join(slices.DeleteFunc([]string{p.moveErr, p.recErr}, func(s string) bool { return s == "" }), " ")
	return v
}

// load puts the checks table's rows in place, moving the old Checks setting into it first while it's there. With err,
// rows are those an agent kept from its last read (recordsKept), or nil.
func (p *prober) load(ctx context.Context, own ownAPI, rows []map[string]any, err error) {
	p.mu.Lock()
	p.recErr = ""
	setting := p.setting
	switch {
	case err != nil && rows != nil:
		p.recErr = clip("Can't read its checks, so it runs those it read last: "+err.Error(), 300)
	case err != nil:
		p.recErr = clip("Can't read its checks: "+err.Error(), 300) // it carries on with those it has
	}
	p.mu.Unlock()
	if err == nil && setting != "" {
		rows = p.moveChecks(ctx, own, setting, rows)
	}
	if err == nil || rows != nil {
		p.apply(checkDefs(rows, p.every))
	}
	p.printView()
}

// follow runs the checks table's rows as first read (rows, err), and reads them again whenever the table changes and
// each time it reaches the server again, until ctx ends.
func (p *prober) follow(ctx context.Context, own ownAPI, rows []map[string]any, err error) {
	p.load(ctx, own, rows, err)
	p.wg.Go(func() {
		own.follow(ctx, []string{"checks"}, func(string) {
			rows, _, err := own.recordsKept(ctx, "checks")
			if ctx.Err() == nil {
				p.load(ctx, own, rows, err)
			}
		})
	})
}

// moveChecks copies the old Checks setting into the checks table, as rows c1, c2… in its order, leaving out those
// whose key is there already (a move whose setting couldn't be taken away), then takes the setting away. A setting it
// can't read, or the table won't take, stays as it was, and the widget says why.
func (p *prober) moveChecks(ctx context.Context, own ownAPI, text string, rows []map[string]any) []map[string]any {
	add, err := checkRows(text)
	var ups []map[string]any
	if err == nil {
		have := map[any]bool{}
		for _, r := range rows {
			have[r["id"]] = true
		}
		for _, r := range add {
			if !have[r["id"]] {
				ups = append(ups, r)
			}
		}
		if len(ups) > 0 {
			err = own.batch(ctx, "checks", ups, nil)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.moveErr = clip("Its old Checks setting stays as it was, as it couldn't be moved into its checks: "+err.Error(), 400)
		p.setting = "" // not again until it starts again
		return rows
	}
	p.setting, p.moveErr = "", ""
	if err := own.dropSetting(ctx, "checks"); err != nil {
		log.Printf("probe: %v", err) // its checks are in the records: the next start tries again
	}
	return append(rows, ups...)
}

// runNow runs the check called name (or keyed so), or every check that runs, at once, and says how they came out,
// waiting for them up to wait.
func (p *prober) runNow(name string, wait time.Duration) (string, error) {
	p.mu.Lock()
	var tasks []*probeTask
	var why string
	for id, st := range p.info {
		if name != "" && id != name && st.Name != name {
			continue
		}
		if t := p.tasks[id]; t != nil {
			tasks = append(tasks, t)
		} else if why == "" {
			why = map[string]string{"off": st.Name + " is off: turn it on to run it", "broken": st.Name + " can't run: " + st.Error}[st.State]
		}
	}
	p.mu.Unlock()
	switch {
	case len(tasks) == 0 && why != "":
		return "", errors.New(why)
	case len(tasks) == 0 && name != "":
		return "", fmt.Errorf("there's no check called %q", clip(name, 64))
	case len(tasks) == 0:
		return "", errors.New("there are no checks to run yet")
	}
	ctx, cancel := context.WithTimeout(p.ctx, wait)
	defer cancel()
	var mu sync.Mutex
	var got []probeResult
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Go(func() {
			ch := make(chan probeResult, 1)
			select {
			case t.now <- ch:
			case <-t.ctx.Done():
				return
			case <-ctx.Done():
				return
			}
			select {
			case r := <-ch:
				mu.Lock()
				got = append(got, r)
				mu.Unlock()
			case <-ctx.Done():
			}
		})
	}
	wg.Wait()
	slices.SortFunc(got, func(a, b probeResult) int { return naturalCompare(a.Check, b.Check) })
	if len(tasks) == 1 {
		if len(got) == 0 {
			return "It's still running: its result shows on the widget when it's done", nil
		}
		r := got[0]
		if r.Up == 1 {
			return fmt.Sprintf("%s is up: %s", r.Check, took(r.Duration)), nil
		}
		return fmt.Sprintf("%s is down: %s", r.Check, clip(r.Error, 300)), nil
	}
	up, down := 0, []string{}
	for _, r := range got {
		if r.Up == 1 {
			up++
		} else {
			down = append(down, r.Check)
		}
	}
	reply := fmt.Sprintf("%d of %d checks up", up, len(got))
	if len(down) > 0 {
		reply += "; down: " + clip(strings.Join(down, ", "), 300)
	}
	if n := len(tasks) - len(got); n > 0 {
		reply += fmt.Sprintf("; %d still running", n)
	}
	return reply, nil
}

func probeCmd(args []string) {
	if len(args) > 0 && args[0] == "run" { // Run now, for the running engine
		token := os.Getenv("UNIDASH_TOKEN")
		if token == "" {
			log.Fatal("unidash probe run is the probe module's Run now: it needs UNIDASH_TOKEN")
		}
		reply, err := tellSocket(engineDir(probeModule, token), "the probe", "run "+strings.TrimSpace(os.Getenv("ARG_CHECK")), 55*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err) // the widget shows it as it is
			os.Exit(1)
		}
		fmt.Println(reply)
		return
	}
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	text := fs.String("checks", "", "the checks to run instead of its records: a JSON list, or one per line as name: target")
	once := fs.Bool("once", false, "run each check once, print the results and exit")
	fs.Parse(args)
	every, _ := strconv.ParseFloat(os.Getenv("SETTING_EVERY"), 64)
	vars, err := parseSecrets(os.Getenv("SETTING_SECRETS"))
	if err != nil {
		log.Fatalf("probe: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p := newProber(ctx, os.Stdout, vars, every)
	own := ownAPI{base: os.Getenv("UNIDASH_URL"), token: os.Getenv("UNIDASH_TOKEN"), module: probeModule}
	var rows []map[string]any
	has := false
	if *text == "" && !*once && own.base != "" && own.token != "" {
		rows, has, err = own.recordsKept(ctx, "checks") // on an agent, those it read last while the server can't be reached
	}
	if !has { // by hand, or an older module.json: the checks given, or the setting, all of which must be right
		checks, err := parseChecks(cmp.Or(*text, os.Getenv("SETTING_CHECKS")), every)
		if err != nil {
			log.Fatalf("probe: %v", err)
		}
		if *once {
			var wg sync.WaitGroup
			for i, c := range checks {
				wg.Go(func() { p.report("c"+strconv.Itoa(i+1), p.run(ctx, c)) })
			}
			wg.Wait()
			return
		}
		var defs []*checkDef
		for i, c := range checks {
			defs = append(defs, &checkDef{id: "c" + strconv.Itoa(i+1), name: c.Name, on: true, c: c})
		}
		p.apply(defs)
		p.printView()
	} else {
		p.setting = strings.TrimSpace(os.Getenv("SETTING_CHECKS"))
		p.follow(ctx, own, rows, err)
	}
	if own.token != "" {
		if dir := engineDir(probeModule, own.token); ownDir(dir) != nil || serveSocket(ctx, dir, 50*time.Second, func(cmd, arg string) (string, error) {
			if cmd != "run" {
				return "", fmt.Errorf("unknown command %q: use run", cmd)
			}
			return p.runNow(arg, 45*time.Second)
		}) != nil {
			log.Printf("probe: Run now can't reach it in %s", dir)
		}
	}
	<-ctx.Done()
	p.wg.Wait()
}
