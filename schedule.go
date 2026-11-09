package main

// "dashboard schedule" is the scheduler module's engine. It reads rules from $SETTING_RULES, one
// per line, and presses buttons of other server sources through the API:
//
//	every 30m: press server/desk-power wake
//	at 23:30 mon-fri: press server/desk-power shutdown
//	when desk/system temps.cpu > 95: press server/desk-power shutdown
//	when desk/system load < 0.2 for 10, wait 1h: press server/desk-power shutdown mode=soft
//
// A "when" rule is checked each time the feed sends a message, so it reacts as fast as the data
// comes. "for N" needs the condition in N messages in a row; it then fires once and fires again
// only after the condition was false in between, and not before "wait" has passed. It prints its
// state as one JSON message whenever something changes, for its widget.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type rule struct {
	Text string `json:"rule"`

	kind  string        // "every", "at" or "when"
	every time.Duration // every
	hour  int           // at
	min   int
	days  [7]bool  // at: by time.Weekday
	feed  string   // when
	field []string // when: path into the message
	op    string
	num   float64 // the value, when it's a number
	str   string  // the value as written
	isNum bool
	times int           // "for N"
	wait  time.Duration // "wait D"

	target, action string
	args           map[string]string

	// state, shown by the widget
	State  string    `json:"state"`             // "waiting", "watching", "met" or "fired"
	Value  any       `json:"value,omitempty"`   // when: the field's last value
	Next   time.Time `json:"next,omitzero"`     // every and at: the next run
	Last   time.Time `json:"last,omitzero"`     // when it last pressed
	Result string    `json:"result,omitempty"`  // what pressing said
	Issue  string    `json:"problem,omitempty"` // when: why its feed can't be followed right now
	count  int
	armed  bool
}

var (
	pressRe = regexp.MustCompile(`^press\s+(server/[a-z0-9][a-z0-9-]*)\s+([a-z0-9][a-z0-9-]*)((?:\s+[a-z0-9_]+=\S*)*)$`)
	atRe    = regexp.MustCompile(`^at\s+(\d{1,2}):(\d{2})(?:\s+(.+))?$`)
	whenRe  = regexp.MustCompile(`^when\s+(\S+)\s+(\S+)\s*(>=|<=|!=|>|<|=)\s*(.+?)(?:\s+for\s+(\d+))?(?:\s*,\s*wait\s+(\S+))?$`)
	dayIdx  = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// parseRules reads the rules; blank lines and lines starting with # don't count.
func parseRules(text string) ([]*rule, error) {
	var rules []*rule
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r, err := parseRule(line)
		if err != nil {
			return nil, fmt.Errorf("rule on line %d (%q): %v", i+1, line, err)
		}
		rules = append(rules, r)
	}
	if len(rules) == 0 {
		return nil, errors.New("no rules: add one per line, like: every 1h: press server/desk-power wake")
	}
	return rules, nil
}

func parseRule(line string) (*rule, error) {
	trigger, do, ok := strings.Cut(line, ":")
	if strings.HasPrefix(line, "at ") { // the time has a colon too
		if i := strings.Index(line, ": "); i >= 0 {
			trigger, do, ok = line[:i], line[i+1:], true
		}
	}
	if !ok {
		return nil, errors.New("write the trigger, a colon, then what to press")
	}
	r := &rule{Text: line, armed: true, State: "waiting"}
	m := pressRe.FindStringSubmatch(strings.TrimSpace(do))
	if m == nil {
		return nil, errors.New("after the colon write: press server/<source> <button> [name=value ...]")
	}
	r.target, r.action, r.args = m[1], m[2], map[string]string{}
	for _, kv := range strings.Fields(m[3]) {
		k, v, _ := strings.Cut(kv, "=")
		r.args[k] = v
	}
	trigger = strings.TrimSpace(trigger)
	switch {
	case strings.HasPrefix(trigger, "every "):
		d, err := parseDuration(strings.TrimSpace(trigger[6:]))
		if err != nil || d < time.Second {
			return nil, errors.New("every needs a time of a second or more, like 30s, 15m, 2h or 1d")
		}
		r.kind, r.every = "every", d
	case strings.HasPrefix(trigger, "at "):
		m := atRe.FindStringSubmatch(trigger)
		if m == nil {
			return nil, errors.New("write at HH:MM, then optionally days like mon-fri or sat,sun")
		}
		r.kind = "at"
		r.hour, _ = strconv.Atoi(m[1])
		r.min, _ = strconv.Atoi(m[2])
		if r.hour > 23 || r.min > 59 {
			return nil, errors.New("no such time of day")
		}
		days := m[3]
		if days == "" || days == "daily" {
			days = "sun-sat"
		}
		for _, part := range strings.Split(days, ",") {
			from, to, isRange := strings.Cut(strings.TrimSpace(part), "-")
			a, ok1 := dayIdx[from]
			b, ok2 := dayIdx[to]
			if !isRange {
				b, ok2 = a, ok1
			}
			if !ok1 || !ok2 {
				return nil, fmt.Errorf("unknown days %q: use mon, tue, wed, thu, fri, sat, sun, ranges like mon-fri, or daily", part)
			}
			for d := a; ; d = (d + 1) % 7 {
				r.days[d] = true
				if d == b {
					break
				}
			}
		}
	case strings.HasPrefix(trigger, "when "):
		m := whenRe.FindStringSubmatch(trigger)
		if m == nil || !validFeed(m[1]) || strings.HasPrefix(m[1], "*/") {
			return nil, errors.New("write: when <feed> <field> <comparison> <value>, like when desk/system temps.cpu > 95")
		}
		r.kind, r.feed, r.field, r.op = "when", m[1], strings.Split(m[2], "."), m[3]
		r.str = strings.Trim(m[4], `"`)
		if n, err := strconv.ParseFloat(r.str, 64); err == nil {
			r.num, r.isNum = n, true
		} else if r.op != "=" && r.op != "!=" {
			return nil, errors.New("only = and != compare text; the others need a number")
		}
		r.times = 1
		if m[5] != "" {
			r.times, _ = strconv.Atoi(m[5])
			if r.times < 1 || r.times > 100_000 {
				return nil, errors.New("for needs a count from 1 up")
			}
		}
		if m[6] != "" {
			d, err := parseDuration(m[6])
			if err != nil {
				return nil, errors.New("wait needs a time like 10m or 1h")
			}
			r.wait = d
		}
		r.State = "watching"
	default:
		return nil, errors.New("start with every, at or when")
	}
	return r, nil
}

// parseDuration is time.ParseDuration plus days: "1d", "1d12h".
func parseDuration(s string) (time.Duration, error) {
	var days int
	if d, rest, ok := strings.Cut(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, err
		}
		days, s = n, rest
		if s == "" {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(s)
	return d + time.Duration(days)*24*time.Hour, err
}

// nextAt returns the first time after now that an "at" rule runs.
func (r *rule) nextAt(now time.Time) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), r.hour, r.min, 0, 0, now.Location())
	for i := 0; i < 8; i++ {
		if t.After(now) && r.days[t.Weekday()] {
			return t
		}
		t = time.Date(t.Year(), t.Month(), t.Day()+1, r.hour, r.min, 0, 0, t.Location())
	}
	return time.Time{}
}

// lookup follows a field path like temps.cpu or disks.0.used into a message.
func lookup(msg any, path []string) (any, bool) {
	for _, p := range path {
		switch v := msg.(type) {
		case map[string]any:
			x, ok := v[p]
			if !ok {
				return nil, false
			}
			msg = x
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			msg = v[i]
		default:
			return nil, false
		}
	}
	return msg, true
}

// holds says whether a value meets the rule's condition.
func (r *rule) holds(v any) bool {
	if r.isNum {
		var n float64
		switch x := v.(type) {
		case float64:
			n = x
		case bool:
			return false
		case string:
			var err error
			if n, err = strconv.ParseFloat(x, 64); err != nil {
				return false
			}
		default:
			return false
		}
		switch r.op {
		case ">":
			return n > r.num
		case ">=":
			return n >= r.num
		case "<":
			return n < r.num
		case "<=":
			return n <= r.num
		case "=":
			return n == r.num
		case "!=":
			return n != r.num
		}
		return false
	}
	s := fmt.Sprint(v)
	return r.op == "=" && s == r.str || r.op == "!=" && s != r.str
}

// check runs a "when" rule on a message from its feed and says whether to press now.
func (r *rule) check(msg any, now time.Time) bool {
	v, ok := lookup(msg, r.field)
	r.Value = v
	if !ok || !r.holds(v) {
		r.count, r.armed = 0, true
		r.State = "watching"
		return false
	}
	r.count++
	r.State = "met"
	if !r.armed || r.count < r.times || r.wait > 0 && !r.Last.IsZero() && now.Sub(r.Last) < r.wait {
		return false
	}
	r.armed = false
	return true
}

// scheduler runs the rules against the API at base with token, printing its state to out.
type scheduler struct {
	base, token string
	rules       []*rule
	client      *http.Client
	mu          sync.Mutex // guards the rules' state and out
	out         io.Writer
}

func scheduleCmd(args []string) {
	rules, err := parseRules(os.Getenv("SETTING_RULES"))
	if err != nil {
		log.Fatal(err)
	}
	base, token := os.Getenv("DASHBOARD_URL"), os.Getenv("DASHBOARD_TOKEN")
	if base == "" || token == "" {
		log.Fatal("dashboard schedule runs as a server module: it needs DASHBOARD_URL and DASHBOARD_TOKEN")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	(&scheduler{base: base, token: token, rules: rules, client: &http.Client{Timeout: 70 * time.Second}, out: os.Stdout}).run(ctx)
}

func (s *scheduler) run(ctx context.Context) {
	var wg sync.WaitGroup
	feeds := map[string]bool{}
	for _, r := range s.rules {
		switch r.kind {
		case "when":
			feeds[r.feed] = true
		default:
			wg.Go(func() { s.timer(ctx, r) })
		}
	}
	s.report()
	if len(feeds) > 0 {
		wg.Go(func() { s.watch(ctx, feeds) })
	}
	wg.Wait()
}

// timer runs an "every" or "at" rule until ctx ends.
func (s *scheduler) timer(ctx context.Context, r *rule) {
	for {
		now := time.Now()
		s.mu.Lock()
		if r.kind == "every" {
			r.Next = now.Add(r.every)
		} else {
			r.Next = r.nextAt(now)
		}
		next := r.Next
		s.mu.Unlock()
		s.report()
		if next.IsZero() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		s.press(ctx, r)
	}
}

// watch follows the feeds of the "when" rules on the live stream, reconnecting when it drops.
func (s *scheduler) watch(ctx context.Context, feeds map[string]bool) {
	ids := slices.Sorted(func(yield func(string) bool) {
		for f := range feeds {
			if !yield(f) {
				return
			}
		}
	})
	u := s.base + "/api/stream?feeds=" + url.QueryEscape(strings.Join(ids, ","))
	last := map[string][]byte{} // each feed's last message, so the replay after a reconnect isn't counted twice
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.follow(ctx, u, last)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		log.Printf("scheduler: live data: %v (again in %s)", err, delay)
		s.setIssue("can't follow its feed: " + err.Error())
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (s *scheduler) follow(ctx context.Context, u string, last map[string][]byte) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("Authorization", "Bearer "+s.token)
	resp, err := (&http.Client{}).Do(req) // no timeout: the stream stays open
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	s.setIssue("")
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 80<<20)
	fresh := map[string]bool{} // feeds that sent something on this connection
	for sc.Scan() {
		var ev struct {
			F string          `json:"f"`
			D json.RawMessage `json:"d"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.D == nil {
			continue // heartbeats and status lines
		}
		if !fresh[ev.F] && bytes.Equal(last[ev.F], ev.D) {
			fresh[ev.F] = true
			continue // what it had already seen before the connection dropped
		}
		fresh[ev.F], last[ev.F] = true, slices.Clone([]byte(ev.D))
		var msg any
		json.Unmarshal(ev.D, &msg)
		s.mu.Lock()
		var fire []*rule
		for _, r := range s.rules {
			if r.kind == "when" && r.feed == ev.F && r.check(msg, time.Now()) {
				fire = append(fire, r)
			}
		}
		s.mu.Unlock()
		s.report()
		for _, r := range fire {
			s.press(ctx, r)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// setIssue notes on every "when" rule why their feeds can't be followed ("" when they can).
func (s *scheduler) setIssue(msg string) {
	s.mu.Lock()
	changed := false
	for _, r := range s.rules {
		if r.kind == "when" && r.Issue != msg {
			r.Issue, changed = clip(msg, 300), true
		}
	}
	s.mu.Unlock()
	if changed {
		s.report()
	}
}

// press runs the rule's action and records the result.
func (s *scheduler) press(ctx context.Context, r *rule) {
	src, name, _ := strings.Cut(r.target, "/")
	body, _ := json.Marshal(map[string]any{"args": r.args})
	req, _ := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("%s/api/feeds/%s/%s/actions/%s", s.base, src, name, r.action), bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Content-Type", "application/json")
	result := ""
	resp, err := s.client.Do(req)
	if err == nil {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		out := strings.TrimSpace(string(b))
		if resp.StatusCode >= 400 {
			err = fmt.Errorf("%s: %s", resp.Status, out)
		} else {
			result = "pressed " + r.action
			if out != "" {
				result += ": " + out
			}
		}
	}
	if err != nil {
		result = "failed: " + err.Error()
		log.Printf("scheduler: %s: %s", r.Text, result)
	}
	s.mu.Lock()
	r.Last, r.Result = time.Now(), clip(result, 500)
	if r.kind != "when" {
		r.State = "fired"
	}
	s.mu.Unlock()
	s.report()
}

// report prints the rules' state as one message.
func (s *scheduler) report() {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"rules": s.rules})
	s.out.Write(append(b, '\n'))
}
