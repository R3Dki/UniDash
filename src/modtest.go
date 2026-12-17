package unidash

// unidash module test: a module run as the server or an agent runs it, beside a small fake of UniDash's API, with what
// it prints checked against its own module.json (messages parse and fit its tables; log lines, spans and profiles are
// well formed; its layouts' paths are in them), its widgets drawn into preview.png by the report renderer, and the
// cases of its test.json run, each with its own settings, an optional action and what to expect.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// testOpts are module test's flags.
type testOpts struct {
	settings map[string]string
	role     string        // "" picks server, or agent for a module that runs on agents only
	dur      time.Duration // how long it runs
	action   string        // pressed while it runs
	args     map[string]string
	preview  string // the PNG's path; "" for none
	pdf      bool   // a PDF beside it too
	strict   bool   // warnings fail too
	verbose  bool   // print every message
	bin      string // UNIDASH_BIN; "" for this program
}

func moduleTestCmd(args []string) {
	fl := flag.NewFlagSet("module test", flag.ExitOnError)
	settings := fl.String("settings", "", "its settings, key=value separated by commas")
	dur := fl.Duration("for", 5*time.Second, "how long it runs")
	action := fl.String("action", "", "an action to press while it runs")
	actArgs := fl.String("args", "", "the action's arguments, key=value separated by commas")
	role := fl.String("role", "", "server or agent; default server, unless it runs on agents only")
	preview := fl.String("preview", "preview.png", "where to draw its widgets, as a report would; empty for nowhere")
	pdf := fl.Bool("pdf", false, "draw them into a PDF beside the PNG too")
	strict := fl.Bool("strict", false, "fail on warnings too")
	verbose := fl.Bool("v", false, "print every message it prints")
	dirs := flagsAnywhere(fl, args)
	if len(dirs) != 1 {
		log.Fatal("usage: unidash module test DIR [-settings k=v,...] [-for 5s] [-action NAME -args k=v,...] [-role server|agent] [-preview FILE] [-pdf] [-strict]")
	}
	o := testOpts{role: *role, dur: *dur, action: *action, preview: *preview, pdf: *pdf, strict: *strict, verbose: *verbose}
	var err error
	if o.settings, err = settingsFlag(*settings); err != nil {
		log.Fatal(err)
	}
	if o.args, err = settingsFlag(*actArgs); err != nil {
		log.Fatal(strings.Replace(err.Error(), "-settings", "-args", 1))
	}
	if !testModule(os.Stdout, dirs[0], o) {
		os.Exit(1)
	}
}

// tester is one module test: what it prints to, and what failed.
type tester struct {
	w           io.Writer
	m           *Module
	o           testOpts
	tmp         string // state folders, removed at the end
	errs, warns int
}

func (t *tester) say(format string, a ...any) { fmt.Fprintf(t.w, format+"\n", a...) }
func (t *tester) fail(format string, a ...any) {
	t.errs++
	t.say("error: "+format, a...)
}
func (t *tester) warn(format string, a ...any) {
	t.warns++
	t.say("warning: "+format, a...)
}

// testModule tests the module in dir, printing to w, and says whether it passed.
func testModule(w io.Writer, dir string, o testOpts) bool {
	t := &tester{w: w, o: o}
	abs, err := filepath.Abs(strings.TrimRight(dir, "/"))
	if err != nil {
		t.fail("%v", err)
		return t.end()
	}
	t.say("== check")
	m, issues := checkModule(abs, true)
	t.errs, t.warns = printIssues(w, dir, issues)
	if m == nil || t.errs > 0 {
		t.say("It doesn't load, so it isn't run.")
		return t.end()
	}
	t.say("%s: %s, %s", dir, plural(t.errs, "error"), plural(t.warns, "warning"))
	t.m = m
	t.o.role = cmp.Or(t.o.role, defaultRole(m))
	if err := devRuns(m, t.o.role); err != nil {
		t.fail("%v", err)
		return t.end()
	}
	if m.Blocked != "" {
		t.fail("it can't run here: %s", m.Blocked)
		return t.end()
	}
	if t.tmp, err = os.MkdirTemp("", "unidash-module-test-"); err != nil {
		t.fail("%v", err)
		return t.end()
	}
	defer os.RemoveAll(t.tmp)

	set := o.settings
	if len(set) == 0 {
		set = t.fileSettings() // test.json's, for a module that can't run without some
	}
	sp := runSpec{settings: set, role: t.o.role, dur: o.dur, action: o.action, args: o.args, socket: t.fileSocket()}
	t.say("\n== run %s", t.describe(sp))
	if res, err := t.run(sp, nil); err != nil {
		t.fail("%v", err)
	} else {
		t.report(res, sp)
		if o.preview != "" {
			t.say("\n== preview")
			if err := t.preview(res); err != nil {
				t.fail("drawing the preview: %v", err)
			}
		}
	}
	t.cases()
	return t.end()
}

// defaultRole is where a module runs when nothing says: on the server, unless it runs on agents only.
func defaultRole(m *Module) string {
	if slices.Equal(m.Runs, []string{"agent"}) {
		return "agent"
	}
	return "server"
}

func (t *tester) end() bool {
	ok := t.errs == 0 && (!t.o.strict || t.warns == 0)
	verdict := "ok"
	if !ok {
		verdict = "FAIL"
	}
	t.say("\n%s: %s, %s", verdict, plural(t.errs, "error"), plural(t.warns, "warning"))
	return ok
}

// runSpec is how a module is run once.
type runSpec struct {
	settings map[string]string
	role     string
	dur      time.Duration
	action   string
	args     map[string]string
	pushes   []testPush
	records  map[string][]map[string]any // its tables' rows as it starts
	socket   map[string]json.RawMessage  // a stand-in API on a unix socket, {socket} in its settings (modtest_socket.go)
}

// testPush is a push from a device in a test case: a body, or a GET's fields (devpush.go).
type testPush struct {
	Body  json.RawMessage   `json:"body,omitempty"`
	Query map[string]string `json:"query,omitempty"`
}

func (t *tester) describe(sp runSpec) string {
	s := "as a server source"
	if sp.role == "agent" {
		s = "as an agent runs it"
	}
	s += " for " + sp.dur.String()
	list := func(kv map[string]string) string {
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(kv)) {
			v := strings.ReplaceAll(kv[k], "\n", `\n`)
			if t.m.secret(k) {
				v = "***"
			}
			parts = append(parts, k+"="+v)
		}
		return strings.Join(parts, ", ")
	}
	if len(sp.settings) > 0 {
		s += ", settings " + list(sp.settings)
	}
	if sp.action != "" {
		s += ", pressing " + sp.action
		if len(sp.args) > 0 {
			s += " with " + list(sp.args)
		}
	}
	return s
}

// runResult is what a run printed and how it ended. mu guards it while the run goes on.
type runResult struct {
	mu      sync.Mutex
	msgs    [][]byte // as the server takes them: JSON, a line that isn't as a JSON string
	data    []any    // msgs decoded
	at      []time.Time
	long    int           // lines over the message limit, which the server drops
	runErr  error         // it failed, or didn't start
	exited  bool          // it exited by itself, before it was stopped
	stopped time.Duration // how long it took to stop when asked
	acted   bool
	actOut  string
	actErr  error
	took    time.Duration
	api     *fakeAPI
}

// run runs the module's script for up to sp.dur, pressing sp.action after its first message or a second, until done
// (if not nil) says enough. done is called with res.mu held.
func (t *tester) run(sp runSpec, done func(*runResult) bool) (*runResult, error) {
	m := t.m
	set, err := checkSettings(&m.Manifest, sp.settings, movedOf(&m.Manifest, sp.settings), sp.role) // a moved setting it still has goes too
	if err != nil {
		return nil, fmt.Errorf("settings: %v", err)
	}
	if sp.action != "" && !m.hasAction(sp.action) {
		return nil, fmt.Errorf("%s isn't one of its actions", sp.action)
	}
	if err := checkArgs(sp.args); err != nil {
		return nil, err
	}
	if len(sp.pushes) > 0 && (m.Push == "" || sp.role != "server") {
		return nil, errors.New("pushes: only a server source whose module.json says push takes pushes")
	}
	feed := "server/" + m.ID
	if sp.role == "agent" {
		feed = testAgent + "/" + m.ID
	}
	api, err := startFakeAPI(m, feed)
	if err != nil {
		return nil, err
	}
	defer api.close()
	if err := api.seed(sp.records); err != nil {
		return nil, fmt.Errorf("records: %v", err)
	}
	state, err := os.MkdirTemp(t.tmp, "state-")
	if err != nil {
		return nil, err
	}
	if sp.socket != nil {
		dir, err := os.MkdirTemp(t.tmp, "sock-")
		if err != nil {
			return nil, err
		}
		path, stop, err := startFakeSocket(dir, sp.socket)
		if err != nil {
			return nil, err
		}
		defer stop()
		set = maps.Clone(set)
		withSocket(set, path)
	}
	env := m.env(baseEnv(api.url, api.token, sp.role), set)
	if t.o.bin != "" {
		for i, kv := range env {
			if strings.HasPrefix(kv, "UNIDASH_BIN=") {
				env[i] = "UNIDASH_BIN=" + t.o.bin
			}
		}
	}
	env = append(env, "UNIDASH_STATE="+state)
	api.setEnv(env)

	res := &runResult{api: api}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := m.command(ctx, env)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr tail
	cmd.Stderr = &stderr
	var stdin io.WriteCloser
	if m.Push == "stdin" && sp.role == "server" { // open while it runs, as the server keeps it
		if stdin, err = cmd.StdinPipe(); err != nil {
			return nil, err
		}
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		res.runErr, res.exited = err, true
		return res, nil
	}
	if stdin != nil {
		go func() {
			for _, p := range sp.pushes {
				line, _ := json.Marshal(p.in(time.Now()))
				if _, err := stdin.Write(append(line, '\n')); err != nil {
					return
				}
			}
		}()
	}
	got, exited := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		eachLine(bufio.NewReaderSize(stdout, 64<<10), defaultRules.MaxMessage, func(line []byte, tooLong bool) bool {
			res.mu.Lock()
			if tooLong {
				res.long++
			} else {
				msg := bytes.Clone(toJSON(line))
				var v any
				json.Unmarshal(msg, &v)
				res.msgs, res.data, res.at = append(res.msgs, msg), append(res.data, v), append(res.at, time.Now())
				api.add(msg)
			}
			res.mu.Unlock()
			select {
			case got <- struct{}{}:
			default:
			}
			return true
		})
		exited <- cmd.Wait()
	}()

	if m.Push == "message" {
		for _, p := range sp.pushes {
			msg := p.message()
			var v any
			json.Unmarshal(msg, &v)
			res.mu.Lock()
			res.msgs, res.data, res.at = append(res.msgs, msg), append(res.data, v), append(res.at, time.Now())
			api.add(msg)
			res.mu.Unlock()
			select {
			case got <- struct{}{}:
			default:
			}
		}
	}
	deadline := time.After(sp.dur)
	var press <-chan time.Time
	if sp.action != "" {
		press = time.After(time.Second)
	}
	pressed, actDone := false, make(chan struct{})
	doPress := func() {
		if pressed || sp.action == "" {
			return
		}
		pressed, press = true, nil
		go func() {
			out, err := m.act(context.Background(), env, sp.action, sp.args)
			res.mu.Lock()
			res.acted, res.actOut, res.actErr = true, out, err
			res.mu.Unlock()
			close(actDone)
		}()
	}
	enough := func() bool {
		res.mu.Lock()
		defer res.mu.Unlock()
		return done != nil && done(res)
	}
	waitAct := actDone
loop:
	for {
		select {
		case err := <-exited:
			res.exited = true
			if err != nil && stderr.String() != "" {
				err = fmt.Errorf("%v: %s", err, stderr.String())
			}
			res.runErr = err
			break loop
		case <-deadline:
			break loop
		case <-got:
			doPress()
			if enough() {
				break loop
			}
		case <-press:
			doPress()
		case <-waitAct:
			waitAct = nil
			if enough() {
				break loop
			}
		}
	}
	doPress() // the run ended first: an action is still pressed, as the server would while it waits to run again
	if pressed {
		<-actDone
	}
	if !res.exited {
		cancel() // SIGTERM to its process group (Module.command)
		t0 := time.Now()
		<-exited
		res.stopped = time.Since(t0)
	}
	res.took = time.Since(start)
	return res, nil
}

// in is the push as a "stdin" module's script reads it.
func (p testPush) in(now time.Time) pushIn {
	in := pushIn{Method: "GET", Query: p.Query, From: "127.0.0.1", Time: now.UnixMilli()}
	if in.Query == nil {
		in.Query = map[string]string{}
	}
	if len(p.Body) > 0 {
		in.Method, in.Type, in.Body = "POST", "application/json", p.Body
	}
	return in
}

// message is the push as a "message" module's message: the body, else the fields, numbers as numbers.
func (p testPush) message() []byte {
	if len(p.Body) > 0 {
		var b bytes.Buffer
		json.Compact(&b, p.Body)
		return b.Bytes()
	}
	m := map[string]any{}
	for k, v := range p.Query {
		m[k] = fieldValue(v)
	}
	b, _ := json.Marshal(m)
	return b
}

// report prints what a run did and what's wrong with it.
func (t *tester) report(res *runResult, sp runSpec) {
	m := t.m
	how := "it exited by itself"
	if !res.exited {
		how = fmt.Sprintf("it was still running, and stopped %.1fs after SIGTERM", res.stopped.Seconds())
	}
	t.say("%s in %.1fs; %s", plural(len(res.msgs), "message"), res.took.Seconds(), how)
	for i, msg := range res.msgs {
		if t.o.verbose {
			t.say("%d: %s", i+1, clip(string(msg), 2000))
		}
	}
	switch {
	case res.runErr != nil:
		t.fail("the script failed: %v", res.runErr)
	case res.stopped > 3*time.Second:
		t.warn("it took %.1fs to stop after SIGTERM: stop within 3 seconds, or in a cluster it may still run when another instance starts it", res.stopped.Seconds())
	case len(res.msgs) == 0 && m.Push == "" && !m.spools(): // a push module's come from devices, a receiver's from senders
		t.warn("it printed no messages in %s (give it longer with -for)", sp.dur)
	}
	if res.long > 0 {
		t.fail("%s over the %d MB message limit: the server drops them", plural(res.long, "line"), defaultRules.MaxMessage>>20)
	}
	f, notes := checkMessages(m, res.msgs)
	f.report(t)
	for _, n := range notes {
		t.say("note: %s", n)
	}
	t.layoutMisses(res.data)
	res.api.report(t)
	if sp.action == "" {
		return
	}
	if res.actErr != nil {
		t.fail("the action %s failed: %v", sp.action, res.actErr)
		return
	}
	t.say("the action %s answered: %s", sp.action, clip(strings.TrimSpace(res.actOut), 2000))
	if m.returnsJSON(sp.action) && !json.Valid([]byte(res.actOut)) {
		t.fail("the action %s returns json, but its answer isn't JSON", sp.action)
	}
}

// findings are problems with messages, each kept once, with the first message it's in and how many it's in.
type findings struct {
	order []string
	first map[string]int
	n     map[string]int
	warn  map[string]bool
}

func (f *findings) add(warn bool, msg int, format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	if f.n[s] == 0 {
		f.order, f.first[s], f.warn[s] = append(f.order, s), msg, warn
	}
	f.n[s]++
}

func (f *findings) report(t *tester) {
	for _, s := range f.order {
		more := ""
		if n := f.n[s]; n > 1 {
			more = fmt.Sprintf(" (and %d more)", n-1)
		}
		if f.warn[s] {
			t.warn("message %d: %s%s", f.first[s], s, more)
		} else {
			t.fail("message %d: %s%s", f.first[s], s, more)
		}
	}
}

func (f *findings) errors() (out []string) {
	for _, s := range f.order {
		if !f.warn[s] {
			out = append(out, fmt.Sprintf("message %d: %s", f.first[s], s))
		}
	}
	return out
}

// testTables is a logDB holding only the module's table definitions, for its row checks; nil without tables.
func testTables(m *Module) *logDB {
	tabs := map[string]*tableDef{}
	if len(m.Table) > 0 {
		tabs[""] = newTableDef(m.ID, m.Table, false)
	}
	from := map[string]string{}
	for name, t := range m.Tables {
		if len(t.Columns) > 0 {
			tabs[name] = newTableDef(m.ID+"/"+name, t.Columns, false)
		}
		if t.From != "" {
			from[name] = t.From
		}
	}
	if len(tabs) == 0 {
		return nil
	}
	var keys []string
	if m.History != nil {
		keys = m.History.Key
	}
	return &logDB{tables: map[string]map[string]*tableDef{m.ID: tabs}, from: map[string]map[string]string{m.ID: from}, keys: map[string][]string{m.ID: keys}}
}

// checkMessages checks messages as the server takes them: spans and profiles, log lines, rows of the tables. notes
// are what no message had, which may be fine.
func checkMessages(m *Module, msgs [][]byte) (f *findings, notes []string) {
	f = &findings{first: map[string]int{}, n: map[string]int{}, warn: map[string]bool{}}
	db := testTables(m)
	filled, labels := map[string]bool{}, map[string]bool{}
	now := time.Now().UnixNano()
	for i, msg := range msgs {
		add := func(warn bool, format string, a ...any) { f.add(warn, i+1, format, a...) }
		if points, ok := backfillPoints(&m.Manifest, msg); ok { // past points: each one as a message of its own, with a time
			for j, raw := range points {
				if _, ok := pointTime(raw); !ok {
					add(false, "backfill point %d has no time (ts, time or t): it isn't saved", j)
					break
				}
			}
			if db != nil && len(points) > 0 {
				msg = points[0]
			} else {
				continue
			}
		}
		switch {
		case checkSignals(m, msg, add):
		case m.Logs != nil && !(db != nil && namesTable(m, msg)): // a log module's figures go to its tables, as logdb.go's
			checkLogMessage(m.Logs, msg, now, labels, add)
		case db != nil:
			recs, err := db.rows(m.ID, msg)
			if err != nil {
				add(false, "not saved: %v", err)
				break
			}
			if len(m.Table) > 0 && !slices.ContainsFunc(recs, func(r record) bool { // a message naming another table goes there
				return r.td.extra == "" || db.from[m.ID][r.td.extra] == ""
			}) {
				add(true, "has none of its table's columns: it isn't saved")
			}
			for _, r := range recs {
				empty := true
				for j, c := range r.td.cols {
					if r.args[2+j] != nil {
						empty, filled[r.td.field(c)] = false, true
					}
				}
				if empty && r.td.extra != "" {
					add(true, "has elements with none of table %s's columns: they save empty rows", r.td.extra)
				}
			}
			var obj any
			json.Unmarshal(msg, &obj)
			for name, path := range db.from[m.ID] {
				v, _ := lookup(obj, strings.Split(path, "."))
				if l, _ := v.([]any); len(l) > maxRowsPerTable {
					add(true, "%s has %d elements: table %s saves the first %d", path, len(l), name, maxRowsPerTable)
				}
			}
		case msg[0] == '"':
			add(true, "isn't a JSON object: it's shown as text")
		}
	}
	var never []string
	if db != nil {
		for _, tabs := range db.tables {
			for _, td := range tabs {
				for _, c := range td.cols {
					if !filled[td.field(c)] {
						never = append(never, td.field(c))
					}
				}
			}
		}
	}
	if len(never) > 0 && len(msgs) > 0 {
		slices.Sort(never)
		notes = append(notes, "no message filled the columns "+strings.Join(never, ", ")+" (fine if they're there only sometimes)")
	}
	never = nil
	if m.Logs != nil && len(msgs) > 0 {
		for name := range m.Logs.Labels {
			if !labels[name] {
				never = append(never, name)
			}
		}
	}
	if len(never) > 0 {
		slices.Sort(never)
		notes = append(notes, "no line had the labels "+strings.Join(never, ", "))
	}
	return f, notes
}

// checkSignals checks a {"spans": [...]} or {"profiles": [...]} message as the server saves them, and says whether
// msg is one.
func checkSignals(m *Module, msg []byte, add func(warn bool, format string, a ...any)) bool {
	if !bytes.Contains(msg, []byte(`"spans"`)) && !bytes.Contains(msg, []byte(`"profiles"`)) {
		return false
	}
	var s struct{ Spans, Profiles []json.RawMessage }
	if json.Unmarshal(msg, &s) != nil || s.Spans == nil && s.Profiles == nil {
		return false
	}
	if s.Spans != nil && m.Traces == nil {
		add(false, `has spans, but module.json doesn't declare "traces": they're a message, not kept`)
	} else if s.Spans != nil {
		spans, bad := moduleSpans(s.Spans)
		if bad > 0 {
			add(false, "%d of %d spans aren't JSON objects with a start and a name", bad, len(s.Spans))
		}
		if _, _, n, why := spanLines(spans, m.Traces, defaultRules.MaxLogLine); n > 0 {
			add(false, "%d of %d spans refused: %v", n, len(spans), why)
		}
	}
	if s.Profiles != nil && m.Profiles == nil {
		add(false, `has profiles, but module.json doesn't declare "profiles": they're a message, not kept`)
	} else if s.Profiles != nil {
		profs, _, err := moduleProfiles(s.Profiles)
		if err != nil {
			add(false, "%v", err)
		}
		for _, p := range profs {
			raw, err := gunzipPprof(p.pprof, defaultRules.MaxProfile)
			if err == nil {
				_, err = splitProfile(raw)
			}
			if err != nil {
				add(false, "a profile refused: %v", err)
			}
		}
	}
	return true
}

// checkLogMessage checks a log module's message: its lines' text, time and level where "logs" says they are.
func checkLogMessage(sp *LogSpec, msg []byte, now int64, labels map[string]bool, add func(warn bool, format string, a ...any)) {
	for _, l := range sp.parse(msg, now, 0) {
		if len(l.line) > defaultRules.MaxLogLine {
			add(true, "a line over %d KB: it's cut there", defaultRules.MaxLogLine>>10)
		}
		for k := range l.labels {
			labels[k] = true
		}
	}
	dec := json.NewDecoder(bytes.NewReader(msg))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return
	}
	items := []any{v}
	if obj, ok := v.(map[string]any); ok && len(obj) == 1 {
		if l, ok := obj["lines"].([]any); ok {
			items = l
		}
	}
	for _, it := range items {
		obj, ok := it.(map[string]any)
		if !ok {
			continue // text: the line as it is
		}
		get := func(path, def string) (string, any, bool) {
			path = cmp.Or(path, def)
			v, ok := lookup(obj, strings.Split(path, "."))
			return path, v, ok
		}
		if path, _, ok := get(sp.Line, "line"); !ok {
			add(true, "has no %s: the whole message is kept as its line", path)
		}
		if path, v, ok := get(sp.Time, "ts"); ok {
			if _, ok := parseLogTime(v); !ok {
				add(true, "%s %s isn't a time UniDash reads (Unix seconds to nanoseconds, or RFC 3339): it's dated when it arrived", path, clip(text(v), 40))
			}
		}
		if _, v, ok := get(sp.Level, "level"); ok && text(v) != "" && normLevel(text(v)) == "unknown" {
			add(true, "level %q isn't one UniDash knows: it's read from the text instead", clip(text(v), 40))
		}
	}
}

// layoutMisses warns about the paths its layouts read that none of the messages has; an element whose when path no
// message has is skipped, as it isn't drawn.
func (t *tester) layoutMisses(data []any) {
	m := t.m
	if m.Logs != nil || len(data) == 0 {
		return
	}
	// has says whether some message has path, or with rows some object in that array; an array that's always empty
	// can't tell, so it counts as having it.
	has := func(path, rows string) bool {
		empty := true
		for _, d := range data {
			if rows == "" {
				if _, ok := lookup(d, strings.Split(path, ".")); ok {
					return true
				}
				continue
			}
			list, _ := lookup(d, strings.Split(rows, "."))
			arr, _ := list.([]any)
			for _, r := range arr {
				empty = false
				if _, ok := lookup(r, strings.Split(path, ".")); ok {
					return true
				}
			}
		}
		return rows != "" && empty
	}
	shown := func(when string) bool { // as modData.build reads "when"
		for _, d := range data {
			v, ok := lookup(d, strings.Split(when, "."))
			s, isS := v.(string)
			m, isM := v.(map[string]any)
			if ok && v != nil && v != false && !(isS && s == "") && !(isM && len(m) == 0) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	check := func(list []map[string]any, key string) {
		walkLayout(list, key, func(k string, el map[string]any) bool {
			if w := optS(el, "when"); w != "" && !shown(w) {
				return false
			}
			layoutRefs(el, func(path, rows string, hist bool) {
				if table, col, ok := strings.Cut(path, "/"); hist && ok {
					path = col // another table's field: table/column, in the objects of its array for a table from one
					if f := m.Tables[table].From; f != "" {
						rows = f
					}
				}
				if seen[rows+" "+path] || has(path, rows) || strings.HasPrefix(path, "records:") || strings.HasPrefix(rows, "records:") {
					return // records aren't in messages: they're the module's own tables
				}
				seen[rows+" "+path] = true
				if rows == "" {
					t.warn("%s: %s is in none of the messages", k, path)
				} else {
					t.warn("%s: %s is in none of the objects of %s", k, path, rows)
				}
			})
			return true
		})
	}
	check(m.Layout, "layout")
	for i, k := range m.Widgets {
		check(k.Layout, fmt.Sprintf("widgets[%d].layout", i))
	}
}

// preview draws the module's widgets with what a run printed into a PNG (and a PDF beside it when asked), the way a
// report draws them: a dashboard of one of each widget, its last kept messages, and its tables' history.
func (t *tester) preview(res *runResult) error {
	m := t.m
	feed := res.api.feed
	db := testTables(m)
	var frames []json.RawMessage
	var points []map[string]any
	keyVals := map[string][]string{}
	keep := func(msg []byte) {
		f, _ := json.Marshal(map[string]any{"f": feed, "d": json.RawMessage(msg)})
		frames = append(frames, f)
	}
	for i, msg := range res.msgs {
		if _, ok := backfillPoints(&m.Manifest, msg); ok {
			continue // past points: in history, not the latest messages
		}
		var s struct{ Spans, Profiles []json.RawMessage }
		if (m.Traces != nil || m.Profiles != nil) && json.Unmarshal(msg, &s) == nil && (s.Spans != nil || s.Profiles != nil) {
			if s.Spans != nil {
				keep(fmt.Appendf(nil, `{"spans":%d,"t":%d}`, len(s.Spans), res.at[i].UnixMilli()))
			}
			if s.Profiles != nil {
				keep(fmt.Appendf(nil, `{"profiles":%d,"t":%d}`, len(s.Profiles), res.at[i].UnixMilli()))
			}
			continue
		}
		figures := db != nil && m.Logs != nil && namesTable(m, msg) // a log module's: rows, not a line or kept
		if m.Logs != nil && !figures {
			for _, l := range m.Logs.parse(msg, res.at[i].UnixNano(), defaultRules.MaxLogLine) {
				keep(l.frame())
			}
			continue
		}
		if !figures {
			keep(msg)
		}
		if db == nil {
			continue
		}
		recs, err := db.rows(m.ID, msg)
		if err != nil {
			continue
		}
		v, n := map[string][]float64{}, map[string]float64{} // as /api/history gives them: a field's average over its rows, and each key's value's
		for _, r := range recs {
			kc := r.td.keyCols(db.keys[m.ID])
			kv := make([]sql.NullString, len(kc))
			for j, i := range kc {
				kv[j].String, kv[j].Valid = r.args[2+i].(string)
			}
			key := r.td.pointKey(kc, kv)
			var vals map[string]string
			json.Unmarshal([]byte(key), &vals)
			for k, x := range vals {
				if !slices.Contains(keyVals[k], x) {
					keyVals[k] = append(keyVals[k], x)
				}
			}
			for j, c := range r.td.cols {
				x, ok := r.args[2+j].(float64)
				if n, isInt := r.args[2+j].(int64); isInt {
					x, ok = float64(n), true
				}
				if !ok {
					continue
				}
				f := r.td.field(c)
				if n[f]++; v[f] != nil {
					v[f][0] += (x - v[f][0]) / n[f]
				} else {
					v[f] = []float64{x}
				}
				if key != "" {
					v[f+key] = []float64{x}
				}
			}
		}
		points = append(points, map[string]any{"t": float64(res.at[i].UnixMilli()) / 1000, "v": v})
	}
	for _, list := range keyVals {
		slices.Sort(list)
	}
	frames = frames[max(0, len(frames)-m.Keep):]
	var ws []Widget
	for i, w := range devWidgets(m, feed) {
		w.Module, w.Title = m.ID, m.Widgets[i].Label
		ws = append(ws, *w)
	}
	dash, err := json.Marshal(boardView{Name: m.Name, Theme: map[string]string{}, Widgets: ws, Modules: map[string]*Manifest{m.ID: &m.Manifest}})
	if err != nil {
		return err
	}
	hist, _ := json.Marshal(map[string]any{"points": points, "keys": keyVals})
	to, from := time.Now(), time.Now().Add(-res.took)
	if len(res.at) > 0 {
		from = res.at[0].Add(-time.Second)
	}
	sn := &snapshot{Name: m.Name + " · module test", From: from.UnixMilli(), To: to.UnixMilli(), Dashboard: dash, Frames: frames,
		History: map[string]json.RawMessage{feed: hist}}
	if res.api != nil && len(res.api.finalRows) > 0 { // what its records held as the run ended
		sn.Records = map[string]map[string]json.RawMessage{feed: res.api.finalRows}
	}
	files := []string{t.o.preview}
	b, err := render(&reportData{sn: sn}, renderOpts{Format: "png", Loc: time.Local})
	if err == nil {
		err = os.WriteFile(t.o.preview, b, 0o644)
	}
	if err == nil && t.o.pdf {
		pdf := strings.TrimSuffix(t.o.preview, filepath.Ext(t.o.preview)) + ".pdf"
		files = append(files, pdf)
		if b, err = render(&reportData{sn: sn}, renderOpts{Format: "pdf", Loc: time.Local}); err == nil {
			err = os.WriteFile(pdf, b, 0o644)
		}
	}
	if err == nil {
		t.say("drew %s into %s", plural(len(ws), "widget"), strings.Join(files, " and "))
	}
	return err
}

// A testCase is one of test.json's cases.
type testCase struct {
	Name     string                      `json:"name"`
	Settings map[string]string           `json:"settings,omitempty"`
	Role     string                      `json:"role,omitempty"`   // server or agent; default server, unless it runs on agents only
	For      string                      `json:"for,omitempty"`    // how long it may run, like "10s" (the default); it ends once the expectations hold
	Action   string                      `json:"action,omitempty"` // pressed after its first message, or a second
	Args     map[string]string           `json:"args,omitempty"`
	Pushes   []testPush                  `json:"pushes,omitempty"`  // sent as it starts, as devices would (devpush.go)
	Records  map[string][]map[string]any `json:"records,omitempty"` // its records tables' rows as it starts
	Socket   map[string]json.RawMessage  `json:"socket,omitempty"`  // answers of a stand-in API on a unix socket; default test.json's
	Expect   testExpect                  `json:"expect"`
}

// testExpect is what a case expects. fields, values and match look at the messages, or at the answer of an action that
// returns json; each holds when some message has it.
type testExpect struct {
	Fields  []string          `json:"fields,omitempty"`  // paths that are there
	Values  map[string]any    `json:"values,omitempty"`  // path → its value
	Match   map[string]string `json:"match,omitempty"`   // path → a regular expression its value matches
	Output  string            `json:"output,omitempty"`  // a regular expression the action's output matches
	Error   string            `json:"error,omitempty"`   // it fails (the action, else the run) with an error matching this regular expression
	Records map[string]int    `json:"records,omitempty"` // table → how many rows it has
	Deleted []string          `json:"deleted,omitempty"` // moved settings the module took away
}

// fileSettings are test.json's own "settings": what the run before its cases, and the preview, use when -settings
// gives none, for a module that can't run without some (a city to forecast).
func (t *tester) fileSettings() map[string]string {
	var tf struct {
		Settings map[string]string `json:"settings"`
	}
	if b, err := os.ReadFile(filepath.Join(t.m.Dir, "test.json")); err == nil {
		json.Unmarshal(b, &tf)
	}
	return tf.Settings
}

func (t *tester) cases() {
	b, err := os.ReadFile(filepath.Join(t.m.Dir, "test.json"))
	if errors.Is(err, fs.ErrNotExist) {
		t.say("\nNo test.json, so no cases to run.")
		return
	}
	var tf struct {
		Settings map[string]string          `json:"settings,omitempty"` // for the run without a case's, and the preview
		Socket   map[string]json.RawMessage `json:"socket,omitempty"`   // modtest_socket.go
		Cases    []testCase                 `json:"cases"`
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields() // a misspelled expectation would pass without checking anything
		err = dec.Decode(&tf)
	}
	t.say("\n== test.json: %s", plural(len(tf.Cases), "case"))
	if err != nil {
		t.fail("test.json: %v", err)
		return
	}
	for i := range tf.Cases {
		c := &tf.Cases[i]
		name := cmp.Or(c.Name, fmt.Sprintf("case %d", i+1))
		took, fails := t.runCase(c)
		if len(fails) == 0 {
			t.say("ok    %s (%.1fs)", name, took.Seconds())
			continue
		}
		t.errs++
		t.say("FAIL  %s (%.1fs): %s", name, took.Seconds(), fails[0])
		for _, f := range fails[1:] {
			t.say("      %s", f)
		}
	}
}

// caseRegexps are a case's regular expressions, compiled.
type caseRegexps struct {
	match         map[string]*regexp.Regexp
	output, error *regexp.Regexp
}

func (t *tester) runCase(c *testCase) (time.Duration, []string) {
	dur := 10 * time.Second
	if c.For != "" {
		d, err := time.ParseDuration(c.For)
		if err != nil || d <= 0 {
			return 0, []string{fmt.Sprintf("for: %q isn't a duration like 10s", c.For)}
		}
		dur = d
	}
	role := cmp.Or(c.Role, defaultRole(t.m)) // not -role: test.json says it all, for CI
	if err := devRuns(t.m, role); err != nil {
		return 0, []string{err.Error()}
	}
	re := caseRegexps{match: map[string]*regexp.Regexp{}}
	var err error
	compile := func(what, s string) *regexp.Regexp {
		if s == "" || err != nil {
			return nil
		}
		var r *regexp.Regexp
		if r, err = regexp.Compile(s); err != nil {
			err = fmt.Errorf("%s: %v", what, err)
		}
		return r
	}
	for path, s := range c.Expect.Match {
		re.match[path] = compile("match."+path, s)
	}
	re.output, re.error = compile("output", c.Expect.Output), compile("error", c.Expect.Error)
	if err != nil {
		return 0, []string{err.Error()}
	}
	if c.Expect.Output != "" && c.Action == "" {
		return 0, []string{"expect.output is the answer of an action: name one in action"}
	}
	res, err := t.run(runSpec{settings: c.Settings, role: role, dur: dur, action: c.Action, args: c.Args, pushes: c.Pushes, records: c.Records, socket: c.socket(t)},
		func(r *runResult) bool { return len(c.unmet(t.m, r, re)) == 0 })
	if err != nil {
		return 0, []string{err.Error()}
	}
	fails := c.unmet(t.m, res, re)
	f, _ := checkMessages(t.m, res.msgs)
	return res.took, append(fails, f.errors()...)
}

// unmet says which of a case's expectations a run doesn't meet.
func (c *testCase) unmet(m *Module, r *runResult, re caseRegexps) (fails []string) {
	e := &c.Expect
	acted := c.Action != ""
	if acted && !r.acted {
		return []string{"the action " + c.Action + " wasn't pressed"}
	}
	switch {
	case e.Error != "" && acted:
		fails = append(fails, failedAs("the action "+c.Action, r.actErr, re.error)...)
	case e.Error != "":
		fails = append(fails, failedAs("the run", r.runErr, re.error)...)
	case r.actErr != nil:
		fails = append(fails, fmt.Sprintf("the action %s failed: %v", c.Action, r.actErr))
	}
	if r.runErr != nil && (e.Error == "" || acted) {
		fails = append(fails, fmt.Sprintf("the run failed: %v", r.runErr))
	}
	if re.output != nil && !re.output.MatchString(r.actOut) {
		fails = append(fails, fmt.Sprintf("the output %q doesn't match %q", clip(strings.TrimSpace(r.actOut), 300), e.Output))
	}
	data, what := r.data, "message"
	if acted && m.returnsJSON(c.Action) {
		var v any
		json.Unmarshal([]byte(r.actOut), &v)
		data, what = []any{v}, "answer"
	}
	find := func(path string, ok func(v any) bool) (last any, seen, found bool) {
		for _, d := range data {
			if v, has := lookup(d, strings.Split(path, ".")); has {
				last, seen = v, true
				if ok(v) {
					return v, true, true
				}
			}
		}
		return last, seen, false
	}
	why := func(path string, last any, seen bool) string {
		if !seen {
			return fmt.Sprintf("no %s has %s", what, path)
		}
		b, _ := json.Marshal(last)
		return fmt.Sprintf("no %s has %s like that; the last had %s", what, path, clip(string(b), 100))
	}
	for _, path := range e.Fields {
		if _, _, found := find(path, func(any) bool { return true }); !found {
			fails = append(fails, fmt.Sprintf("no %s has %s", what, path))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(e.Values)) {
		want, _ := json.Marshal(e.Values[path])
		last, seen, found := find(path, func(v any) bool { b, _ := json.Marshal(v); return bytes.Equal(b, want) })
		if !found {
			fails = append(fails, why(path, last, seen)+fmt.Sprintf(", not %s", want))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(re.match)) {
		last, seen, found := find(path, func(v any) bool { return re.match[path].MatchString(text(v)) })
		if !found {
			fails = append(fails, why(path, last, seen)+fmt.Sprintf(", not matching %q", e.Match[path]))
		}
	}
	for _, t := range slices.Sorted(maps.Keys(e.Records)) {
		if n, err := r.api.rows(t); err != nil || n != e.Records[t] {
			fails = append(fails, fmt.Sprintf("records %s has %d rows, not %d %v", t, n, e.Records[t], cmp.Or[any](err, "")))
		}
	}
	for _, k := range e.Deleted {
		if !r.api.wasDeleted(k) {
			fails = append(fails, fmt.Sprintf("it didn't take away the setting %s", k))
		}
	}
	if !acted && e.Error == "" && len(e.Fields)+len(e.Values)+len(e.Match)+len(e.Records)+len(e.Deleted) == 0 && len(r.msgs) == 0 {
		fails = append(fails, "it printed no messages")
	}
	return fails
}

// failedAs says how what didn't fail as expected: with an error matching re.
func failedAs(what string, err error, re *regexp.Regexp) []string {
	switch {
	case err == nil:
		return []string{fmt.Sprintf("expected %s to fail with an error matching %q, and it didn't", what, re)}
	case !re.MatchString(err.Error()):
		return []string{fmt.Sprintf("%s failed with %q, which doesn't match %q", what, clip(err.Error(), 300), re)}
	}
	return nil
}

// testAgent is the agent's name in module test's feeds, for a module run as an agent runs it.
const testAgent = "test"

// fakeAPI is the little of UniDash's API module test answers, so a module's calls to $UNIDASH_URL (curl, unidash api,
// unidash watch) get sensible answers: its own feed, actions and records (kept in memory for the run), no history, no
// query results, and a stream with nothing new. Other feeds aren't there. It counts every call for the report.
type fakeAPI struct {
	m           *Module
	feed, token string
	url         string
	srv         *http.Server
	recs        *sqlDB

	mu        sync.Mutex
	env       []string // the module's, for its actions
	msgs      []json.RawMessage
	calls     map[string]int // "GET /api/feeds → 200"
	order     []string
	deleted   []string                   // moved settings it took away
	final     map[string]int             // each table's rows when it closed
	finalRows map[string]json.RawMessage // and the rows themselves, for the preview
}

// seed puts rows into its records tables before the module starts, as a test case gives them.
func (a *fakeAPI) seed(rows map[string][]map[string]any) error {
	for _, t := range slices.Sorted(maps.Keys(rows)) {
		rt, ok := a.m.Records[t]
		if !ok {
			return fmt.Errorf("%s isn't one of its records tables", t)
		}
		q, err := openRecords(a.recs, a.m.ID, t, a.feed, rt, defaultRules.MaxRecords)
		if err != nil {
			return err
		}
		var ups []recordUpsert
		for _, r := range rows[t] {
			b, _ := json.Marshal(r) // as the API reads a body: numbers as json.Number
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber()
			var in map[string]any
			dec.Decode(&in)
			var u recordUpsert
			if u.key, u.vals, err = q.values(in, ""); err != nil {
				return fmt.Errorf("%s: %v", t, err)
			}
			ups = append(ups, u)
		}
		if _, err := q.batch(ups, nil); err != nil {
			return err
		}
	}
	return nil
}

// rows counts a table's rows, as they are, or as they were when the run ended.
func (a *fakeAPI) rows(table string) (int, error) {
	rt, ok := a.m.Records[table]
	if !ok {
		return 0, fmt.Errorf("%s isn't one of its records tables", table)
	}
	a.mu.Lock()
	n, over := a.final[table], a.final != nil
	a.mu.Unlock()
	if over {
		return n, nil
	}
	q, err := openRecords(a.recs, a.m.ID, table, a.feed, rt, defaultRules.MaxRecords)
	if err != nil {
		return 0, err
	}
	rows, _, err := q.list(defaultRules.MaxRecords, "", nil)
	return len(rows), err
}

func (a *fakeAPI) wasDeleted(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Contains(a.deleted, key)
}

func startFakeAPI(m *Module, feed string) (*fakeAPI, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	recs, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		ln.Close()
		return nil, err
	}
	recs.SetMaxOpenConns(1) // each connection would have a database of its own
	a := &fakeAPI{m: m, feed: feed, token: rand.Text(), url: localURL(ln.Addr()), calls: map[string]int{}, recs: &sqlDB{DB: recs}}
	own := func(w http.ResponseWriter, r *http.Request) bool {
		if r.PathValue("src")+"/"+r.PathValue("name") == a.feed {
			return true
		}
		http.Error(w, "unidash module test has only this module's own feed, "+a.feed, http.StatusNotFound)
		return false
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/feeds", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []feedView{{ID: a.feed, Label: a.feed, Module: m.ID, Online: true, Manifest: &m.Manifest}})
	})
	mux.HandleFunc("GET /api/feeds/{src}/{name}", func(w http.ResponseWriter, r *http.Request) {
		if own(w, r) {
			a.mu.Lock()
			data := append([]json.RawMessage{}, a.msgs...)
			a.mu.Unlock()
			writeJSON(w, map[string]any{"connected": true, "error": "", "age": 0, "data": data})
		}
	})
	mux.HandleFunc("POST /api/feeds/{src}/{name}/refresh", func(w http.ResponseWriter, r *http.Request) {
		if own(w, r) {
			w.WriteHeader(http.StatusAccepted)
		}
	})
	mux.HandleFunc("POST /api/feeds/{src}/{name}/actions/{action}", func(w http.ResponseWriter, r *http.Request) {
		if own(w, r) {
			a.action(w, r)
		}
	})
	records := func(w http.ResponseWriter, r *http.Request) { // as the module itself writes them (records.go)
		if r.PathValue("src") != "self" || r.PathValue("name") != m.ID { // self/<module>: its own feed, as the server takes it
			if !own(w, r) {
				return
			}
		}
		rt, ok := m.Records[r.PathValue("table")]
		if !ok {
			http.Error(w, fmt.Sprintf("%s has no records table %q", a.feed, clip(r.PathValue("table"), 64)), http.StatusNotFound)
			return
		}
		q, err := openRecords(a.recs, m.ID, r.PathValue("table"), a.feed, rt, defaultRules.MaxRecords)
		if err != nil {
			http.Error(w, "records: "+err.Error(), http.StatusInternalServerError)
			return
		}
		serveRecords(w, r, q, true)
	}
	mux.HandleFunc("DELETE /api/feeds/{src}/{name}/settings/{key}", func(w http.ResponseWriter, r *http.Request) { // settings.go
		if (r.PathValue("src") != "self" || r.PathValue("name") != m.ID) && !own(w, r) {
			return
		}
		key := r.PathValue("key")
		if !slices.ContainsFunc(m.Settings, func(x Setting) bool { return x.Key == key && x.Moved != "" }) {
			http.Error(w, "that isn't a setting of the module that moved into its records", http.StatusNotFound)
			return
		}
		a.mu.Lock()
		a.deleted = append(a.deleted, key)
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	for _, p := range []string{"GET {table}", "POST {table}", "GET {table}/{key}", "PUT {table}/{key}", "DELETE {table}/{key}"} {
		method, rest, _ := strings.Cut(p, " ")
		mux.HandleFunc(method+" /api/feeds/{src}/{name}/records/"+rest, records)
	}
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, historyAnswer{Fields: []string{}, Points: []*point{}})
	})
	mux.HandleFunc("GET /api/query", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"kind": "lines", "lines": []any{}})
	})
	mux.HandleFunc("GET /api/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not in unidash module test's API: it has the feeds, records, moved settings, history, query and stream", http.StatusNotFound)
	})
	a.srv = &http.Server{Handler: a.count(mux), ReadHeaderTimeout: 10 * time.Second}
	go a.srv.Serve(ln)
	return a, nil
}

func (a *fakeAPI) close() {
	a.srv.Close()
	final, rows := map[string]int{}, map[string]json.RawMessage{} // what expect.records and the preview look at once it's over
	for t, rt := range a.m.Records {
		final[t], _ = a.rows(t)
		if q, err := openRecords(a.recs, a.m.ID, t, a.feed, rt, defaultRules.MaxRecords); err == nil {
			if list, _, err := q.list(defaultRules.MaxRecords, "", nil); err == nil {
				rows[t], _ = json.Marshal(list)
			}
		}
	}
	a.mu.Lock()
	a.final, a.finalRows = final, rows
	a.mu.Unlock()
	a.recs.Close()
}

func (a *fakeAPI) setEnv(env []string) {
	a.mu.Lock()
	a.env = env
	a.mu.Unlock()
}

// add keeps a message for the feed, as many as the module keeps.
func (a *fakeAPI) add(msg []byte) {
	a.mu.Lock()
	a.msgs = append(a.msgs, msg)
	a.msgs = a.msgs[max(0, len(a.msgs)-a.m.Keep):]
	a.mu.Unlock()
}

// action runs one of the module's actions, as the server answers them (respondAction).
func (a *fakeAPI) action(w http.ResponseWriter, r *http.Request) {
	var in struct{ Args map[string]string }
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
	a.mu.Lock()
	env := a.env
	a.mu.Unlock()
	name := r.PathValue("action")
	out, err := a.m.act(r.Context(), env, name, in.Args)
	switch {
	case errors.Is(err, errNotFound):
		http.Error(w, "no action "+name, http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadGateway)
	case a.m.returnsJSON(name) && !json.Valid([]byte(out)):
		http.Error(w, "the module's answer isn't JSON: "+clip(out, 200), http.StatusBadGateway)
	case a.m.returnsJSON(name):
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, out)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, out)
	}
}

// count checks the token and counts each call with the status it got.
func (a *fakeAPI) count(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &countingWriter{ResponseWriter: w, saw: func(code int) {
			key := fmt.Sprintf("%s %s → %d", r.Method, r.URL.Path, code)
			a.mu.Lock()
			if a.calls[key]++; a.calls[key] == 1 {
				a.order = append(a.order, key)
			}
			a.mu.Unlock()
		}}
		if r.Header.Get("Authorization") != "Bearer "+a.token {
			http.Error(cw, "send $UNIDASH_TOKEN as Authorization: Bearer <token>", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(cw, r)
	})
}

func (a *fakeAPI) report(t *tester) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var parts []string
	for _, k := range a.order {
		if n := a.calls[k]; n > 1 {
			k += fmt.Sprintf(" (%d times)", n)
		}
		parts = append(parts, k)
	}
	if len(parts) > 0 {
		t.say("API calls: %s", strings.Join(parts, ", "))
	}
	if slices.ContainsFunc(a.order, func(k string) bool { return strings.HasSuffix(k, "→ 401") }) {
		t.warn("it called the API without its token: send $UNIDASH_TOKEN as Authorization: Bearer <token>, or use unidash api")
	}
}

// countingWriter tells saw the status of the answer, once.
type countingWriter struct {
	http.ResponseWriter
	saw  func(code int)
	told bool
}

func (c *countingWriter) WriteHeader(code int) {
	if !c.told {
		c.told = true
		c.saw(code)
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	if !c.told {
		c.WriteHeader(http.StatusOK)
	}
	return c.ResponseWriter.Write(b)
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
