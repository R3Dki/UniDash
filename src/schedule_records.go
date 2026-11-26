package unidash

// The scheduler's rules, routes, silences and quiet hours are rows of its module's records tables (records.go), which
// its widget's forms edit: "rules", "routes", "silences" and "quiet", one row each, their columns named as in the
// rules format (schedule.go) with catch_up for catchUp, group_by for groupBy and so on. The engine reads them as it
// starts and again whenever one changes (the stream of self/scheduler says so), without restarting: a rule that
// didn't change carries on as it was, a changed one keeps its state, and the feeds it follows change with them. The
// rules setting ($SETTING_RULES) still adds rules: its SLOs' burn-rate alerts, and a setting the server couldn't move
// into the records (schedMigrate, as the source starts). A module.json without the tables leaves the setting alone.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const schedModule = "scheduler"

var schedTables = []string{"rules", "routes", "silences", "quiet"}

// schedNames are the records' columns named otherwise in the rules format.
var schedNames = map[string]string{"catch_up": "catchUp", "group_by": "groupBy", "group_wait": "groupWait", "group_interval": "groupInterval"}

// schedFields are what each table's rows give the rules format; the rest (a route's order, quiet hours' id) are the
// records' own.
var schedFields = map[string][]string{
	"rules":    {"id", "name", "enabled", "when", "if", "do", "cooldown", "catchUp"},
	"routes":   {"match", "send", "chain", "channels", "continue", "groupBy", "groupWait", "groupInterval", "repeat"},
	"silences": {"id", "match", "until", "comment", "by"},
	"quiet":    {"from", "to", "days", "except"},
}

// schedSetting is the records' rows as the rules setting writes them, {"rules", "routes", "silences", "quiet"}: each
// table's rows in their order (a row's order, then its key, with the numbers in keys read as numbers).
func schedSetting(rows map[string][]map[string]any) string {
	out := map[string][]map[string]any{}
	for _, t := range schedTables {
		list := slices.Clone(rows[t])
		slices.SortStableFunc(list, func(a, b map[string]any) int {
			oa, ob := order(a), order(b)
			ka, _ := a["id"].(string)
			kb, _ := b["id"].(string)
			return cmp.Or(cmp.Compare(oa, ob), naturalCompare(ka, kb))
		})
		out[t] = []map[string]any{}
		for _, r := range list {
			o := map[string]any{}
			for k, v := range r {
				if k = cmp.Or(schedNames[k], k); slices.Contains(schedFields[t], k) && v != nil {
					o[k] = v
				}
			}
			out[t] = append(out[t], o)
		}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// order is a row's place: its order, and after every row with one (a new row made in the widget goes last).
func order(r map[string]any) float64 {
	switch o := r["order"].(type) {
	case float64:
		return o
	case json.Number:
		if f, err := o.Float64(); err == nil {
			return f
		}
	}
	return math.Inf(1)
}

// naturalCompare orders texts with the numbers in them read as numbers: r2 before r10.
func naturalCompare(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			na, _ := strconv.ParseUint(strings.TrimLeft(a[:da], "0")+"0", 10, 64)
			nb, _ := strconv.ParseUint(strings.TrimLeft(b[:db], "0")+"0", 10, 64)
			if c := cmp.Compare(na, nb); c != 0 {
				return c
			}
			a, b = a[da:], b[db:]
			continue
		}
		if c := cmp.Compare(a[0], b[0]); c != 0 {
			return c
		}
		a, b = a[1:], b[1:]
	}
	return cmp.Compare(len(a), len(b))
}

func digits(s string) int {
	n := 0
	for n < len(s) && n < 18 && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

// schedRecords reads its own feed's four tables; has is false when the module has none (an older module.json).
func (s *scheduler) schedRecords(ctx context.Context) (rows map[string][]map[string]any, has bool, err error) {
	rows = map[string][]map[string]any{}
	for _, t := range schedTables {
		for after := ""; ; {
			var page struct {
				Rows []map[string]any `json:"rows"`
				Next *string          `json:"next"`
			}
			q := "/api/feeds/self/" + schedModule + "/records/" + t + "?limit=5000"
			if after != "" {
				q += "&after=" + url.QueryEscape(after)
			}
			code, err := s.get(ctx, q, &page)
			if code == http.StatusNotFound {
				return nil, false, nil
			}
			if err != nil {
				return nil, true, fmt.Errorf("reading its %s: %v", t, err)
			}
			rows[t] = append(rows[t], page.Rows...)
			if page.Next == nil || *page.Next == after {
				break
			}
			after = *page.Next
		}
	}
	return rows, true, nil
}

// alertSet is how notifications go out: swapped whole when the records change, so a notification on its way reads one.
type alertSet struct {
	routes   []*route
	silences []*silence
	quiet    []*quiet
}

func (s *scheduler) alerting() *alertSet {
	if a := s.set.Load(); a != nil {
		return a
	}
	return &alertSet{}
}

// markFrom says where rules come from: "records", else the setting's "slo" (an SLO's burn-rate alerts) or "setting".
func markFrom(rules []*rule, from string) {
	for _, r := range rules {
		r.from = from
		if from == "setting" && strings.HasPrefix(r.ID, "slo-") {
			r.from = "slo"
		}
	}
}

// applyRules puts the records' rules and alerting in place, with the setting's: a rule that didn't change carries on
// as it was, a changed one keeps its state (and makes up no missed run), and the feeds followed change with them. At
// the start (initial) the run loop works out the rest.
func (s *scheduler) applyRules(recText string, initial bool) {
	recRules, recAl, recErr := parseSetting(recText, s.loc)
	setRules, setAl, setErr := parseSetting(s.setting, s.loc)
	markFrom(recRules, "records")
	markFrom(setRules, "setting")
	var problems []string
	set := &alertSet{}
	for _, x := range []struct {
		err error
		al  *alerting
	}{{recErr, recAl}, {setErr, setAl}} {
		if x.err != nil {
			problems = append(problems, x.err.Error())
		}
		if x.al != nil {
			set.routes, set.silences, set.quiet = append(set.routes, x.al.routes...), append(set.silences, x.al.silences...), append(set.quiet, x.al.quiet...)
			problems = append(problems, x.al.problems...)
		}
	}
	rules, seen := append(recRules, setRules...), map[string]bool{}
	for _, r := range rules {
		if seen[r.ID] && r.problem == "" {
			r.problem = fmt.Sprintf("another rule has the id %q", r.ID)
		}
		seen[r.ID] = true
	}
	now := s.clock()
	s.mu.Lock()
	old, byID := s.byID, map[string]*rule{}
	for i, r := range rules {
		if o := old[r.ID]; o != nil && !initial {
			if o.from == r.from && o.problem == r.problem && sameDef(o.ruleDef, r.ruleDef) {
				rules[i] = o
				r = o
			} else {
				r.st, r.caughtUp = o.st, true
			}
		} else if !initial {
			r.caughtUp = true // a rule added now has no missed run to make up
		}
		if !initial && r != old[r.ID] && r.sched != nil && r.problem == "" {
			r.next = r.sched.next(now)
		}
		if byID[r.ID] == nil {
			byID[r.ID] = r
		}
	}
	s.rules, s.byID, s.problem = rules, byID, strings.Join(problems, "; ")
	s.set.Store(set)
	feeds, ctx := s.feedsLocked(), s.ctx
	s.mu.Unlock()
	if !initial {
		s.followFeeds(ctx, feeds)
		s.report()
	}
}

func sameDef(a, b ruleDef) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// feedsLocked are the feeds the rules that can run read, sorted.
func (s *scheduler) feedsLocked() []string {
	var feeds []string
	for _, r := range s.rules {
		if r.problem == "" && r.enabled {
			for _, f := range r.feeds {
				if !slices.Contains(feeds, f) {
					feeds = append(feeds, f)
				}
			}
		}
	}
	slices.Sort(feeds)
	return feeds
}

// followFeeds follows these feeds live, in place of those it followed.
func (s *scheduler) followFeeds(ctx context.Context, feeds []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.Equal(feeds, s.watching) && (s.stopWatch != nil) == (len(feeds) > 0) {
		return
	}
	if s.stopWatch != nil {
		s.stopWatch()
		s.stopWatch = nil
	}
	s.watching = feeds
	if len(feeds) > 0 {
		wctx, stop := context.WithCancel(ctx)
		s.stopWatch = stop
		s.wg.Go(func() { s.watch(wctx, feeds) })
	}
}

// reloadRecords reads the records again and puts them in place.
func (s *scheduler) reloadRecords(ctx context.Context) error {
	rows, has, err := s.schedRecords(ctx)
	s.mu.Lock()
	s.recErr = ""
	if err != nil {
		s.recErr = clip("can't read its rules: "+err.Error(), 300)
	}
	s.mu.Unlock()
	if err != nil {
		s.report()
		return err
	}
	if has {
		if old := staleSilences(rows["silences"], s.clock(), s.loc); len(old) > 0 { // the widget's list would only grow
			body, _ := json.Marshal(map[string]any{"delete": old})
			req, _ := http.NewRequestWithContext(ctx, "POST", s.base+"/api/feeds/self/"+schedModule+"/records/silences", strings.NewReader(string(body)))
			req.Header.Set("Authorization", "Bearer "+s.token)
			req.Header.Set("Content-Type", "application/json")
			if resp, err := s.client.Do(req); err == nil {
				resp.Body.Close() // the change comes back on the stream, which reads them again
			}
		}
		s.applyRules(schedSetting(rows), false)
	}
	return nil
}

// staleSilences are the keys of silences that ended over a week ago.
func staleSilences(rows []map[string]any, now time.Time, loc *time.Location) (out []string) {
	for _, r := range rows {
		until, _ := r["until"].(string)
		t, hasTime, err := whenOf(until, loc)
		if err != nil {
			continue
		}
		if !hasTime {
			t = endOfDay(t, loc)
		}
		if id, _ := r["id"].(string); id != "" && t.Before(now.Add(-7*24*time.Hour)) {
			out = append(out, id)
		}
	}
	return out
}

// followRecords reads the records again whenever one of its tables changes, and each time it connects (a change
// may have come while it wasn't).
func (s *scheduler) followRecords(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.recordsStream(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		log.Printf("scheduler: following its rules: %v (again in %s)", err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (s *scheduler) recordsStream(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", s.base+"/api/stream?feeds=self/"+schedModule, nil)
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
	if s.reloadRecords(ctx) != nil && ctx.Err() == nil {
		return errors.New("its rules couldn't be read") // tried again when it reconnects
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 80<<20)
	for sc.Scan() {
		var ev struct {
			Records string `json:"records"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && slices.Contains(schedTables, ev.Records) {
			s.reloadRecords(ctx)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// alertID names one of a query rule's alerts in the widget's buttons: its labels, as a short hash.
func alertID(a *alert) string {
	sum := sha256.Sum256([]byte(labelsText(a.Labels) + map[bool]string{true: "\x00nodata"}[a.NoData]))
	return hex.EncodeToString(sum[:6])
}

// flatAlerts are the alerts of every query rule, for the widget's alert list: each with its rule, its rule's name and
// severity, and the labels a silence of it matches (match: its labels and the rule's id).
func flatAlerts(views []ruleView) []map[string]any {
	out := []map[string]any{}
	for _, v := range views {
		for _, a := range v.Alerts {
			match := map[string]string{"rule": v.ID}
			for k, x := range a.Labels {
				match[k] = x
			}
			m := map[string]any{"rule": v.ID, "name": cmp.Or(v.Name, v.Sentence), "id": alertID(a.alert), "state": a.State, "since": a.Since,
				"labels": a.Labels, "severity": v.Severity, "value": a.Value, "match": match, "from": v.From}
			if a.NoData {
				m["value"] = "no data"
			}
			if a.Silenced != "" {
				m["silenced"] = a.Silenced
			}
			if a.Held {
				m["held"] = true
			}
			out = append(out, m)
		}
	}
	return out
}

// ---- on the server: a rules setting moved into the records

// schedRows are a rules setting's rules, routes, silences and quiet hours as rows of the module's tables, as they
// were written (a rule that's wrong too, to show its problem): rules and routes keep their order in "order".
func schedRows(text string) (map[string][]map[string]any, error) {
	text = strings.TrimSpace(text)
	var set struct {
		Rules                   json.RawMessage
		Routes, Silences, Quiet []json.RawMessage
	}
	var rules []json.RawMessage
	switch {
	case strings.HasPrefix(text, "{"):
		if err := json.Unmarshal([]byte(text), &set); err != nil {
			return nil, err
		}
		if len(set.Rules) > 0 && string(set.Rules) != "null" {
			if err := json.Unmarshal(set.Rules, &rules); err != nil {
				return nil, fmt.Errorf(`"rules" isn't a list: %v`, err)
			}
		}
	case strings.HasPrefix(text, "["):
		if err := json.Unmarshal([]byte(text), &rules); err != nil {
			return nil, err
		}
	default: // the old format, a rule a line
		for _, line := range strings.Split(text, "\n") {
			if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			d, err := textRule(line)
			if err != nil {
				d = ruleDef{Name: clip(line, 900)} // kept, to show what's wrong with it
			}
			b, _ := json.Marshal(d)
			rules = append(rules, b)
		}
	}
	camel := map[string]string{}
	for k, v := range schedNames {
		camel[v] = k
	}
	rows := map[string][]map[string]any{}
	add := func(table, prefix string, list []json.RawMessage, ordered bool) {
		for i, b := range list {
			var m map[string]any
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber() // as the records API reads a body
			if dec.Decode(&m) != nil {
				continue
			}
			row := map[string]any{}
			for k, v := range m {
				if slices.Contains(schedFields[table], k) && k != "id" {
					row[cmp.Or(camel[k], k)] = v
				}
			}
			id, _ := m["id"].(string)
			if !slices.Contains(schedFields[table], "id") || id == "" {
				id = prefix + strconv.Itoa(i+1) // as parseSetting names a rule without one
			}
			row["id"] = id
			if ordered {
				row["order"] = json.Number(strconv.Itoa(i + 1))
			}
			rows[table] = append(rows[table], row)
		}
	}
	add("rules", "r", rules, true)
	add("routes", "route", set.Routes, true)
	add("silences", "s", set.Silences, false)
	add("quiet", "q", set.Quiet, false)
	return rows, nil
}

// schedMigrate moves a scheduler source's rules setting into its records, once its module has the tables, and returns
// its settings without it. A setting it can't read stays, and the engine reads it as before.
func (s *Server) schedMigrate(name string, settings map[string]string, m *Module) map[string]string {
	text := strings.TrimSpace(settings["rules"])
	if text == "" || m == nil || m.Records["rules"].Key == "" {
		return settings
	}
	rows, err := schedRows(text)
	db := s.recordsDB()
	if err != nil || db == nil {
		if err != nil {
			log.Printf("source %s: its rules setting stays a setting: %v", name, err)
		}
		return settings
	}
	feed, n := "server/"+name, 0
	for _, t := range schedTables {
		rt, ok := m.Records[t]
		if !ok || len(rows[t]) == 0 {
			continue
		}
		q, err := openRecords(db, schedModule, t, feed, rt, s.rule().MaxRecords)
		var ups []recordUpsert
		for _, r := range rows[t] {
			if err != nil {
				break
			}
			var u recordUpsert
			if u.key, u.vals, err = q.values(r, ""); err == nil {
				ups = append(ups, u)
			}
		}
		if err == nil {
			_, err = q.batch(ups, nil)
		}
		if err != nil {
			log.Printf("source %s: its rules setting stays a setting: its %s: %v", name, t, err)
			return settings
		}
		n += len(ups)
	}
	s.st.update(func(st *State) error {
		if in := st.Instances[name]; in != nil && in.Settings["rules"] == settings["rules"] {
			delete(in.Settings, "rules")
		}
		return nil
	})
	log.Printf("source %s: its rules setting is %d rows of its records now", name, n)
	out := maps.Clone(settings)
	delete(out, "rules")
	return out
}

// schedRuleRows counts the rows of a scheduler source's rules table, for its organization's limit of alert rules.
func (s *Server) schedRuleRows(feed string) int {
	db := s.recordsDB()
	if db == nil {
		return 0
	}
	var n int
	if db.QueryRow(db.q(`SELECT count(*) FROM `+quote(recordTable(db.pg, schedModule, "rules"))+` WHERE feed = ?`), feed).Scan(&n) != nil {
		return 0 // no such table yet
	}
	return n
}

// schedRulesRoom says whether a write to a scheduler source's rules may add the rows it would, under its
// organization's limit of alert rules: a PUT of a key it hasn't, a POST's upserts of keys it hasn't. It reads a
// POST's body and puts it back.
func (s *Server) schedRulesRoom(r *http.Request, feed string, q *records) error {
	var keys []string
	switch r.Method {
	case "PUT":
		keys = []string{r.PathValue("key")}
	case "POST":
		b, err := io.ReadAll(io.LimitReader(r.Body, maxRecordBatch+1))
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		var in struct {
			Upsert []map[string]any `json:"upsert"`
		}
		if json.Unmarshal(b, &in) != nil {
			return nil // serveRecords says what's wrong with it
		}
		for _, row := range in.Upsert {
			if k, ok := row[q.rt.Key].(string); ok {
				keys = append(keys, k)
			}
		}
	default:
		return nil
	}
	added := 0
	for _, k := range keys {
		if _, err := q.get(q.db, k); errors.Is(err, errNotFound) {
			added++
		}
	}
	if added == 0 {
		return nil
	}
	org := s.feedOrg(feed)
	var err error
	s.st.view(func(st *State) {
		if lim := orgByID(st, org).Limits.AlertRules; lim > 0 && alertRules(st, org, s.schedRuleRows)+added > lim {
			err = overLimit("the organization's", "alert rules", int64(lim))
		}
	})
	return err
}
