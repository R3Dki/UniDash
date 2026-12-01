package unidash

// SLOs (the SLO page /slo, docs/slo.md): an objective, like 99.9 % of requests good over 30 days, on a good and a
// total count. Those come from two metric queries (LogQL or TraceQL metrics), two recording rules' values, or a feed's
// field with a condition (up == 1, from its history or log lines). Every 5 minutes, on the rules lease, UniDash
// records the SLO's good and total of those 5 minutes into server/recorded, as recording rules do (rules
// slo:<id>:good and slo:<id>:total), at :00, :05… so each window holds whole recordings; the error budget and burn
// rates are sums of them. The SLO's burn-rate alerts are query rules of the scheduler source it names, added to the
// rules that source starts with (slo-<id>-fast, -medium and -slow, never saved in its settings), so they're routed,
// silenced and paged like any alert, and change and go with the SLO.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// An SLO is an objective on a good and a total: queries, recording rules or a feed's field (one of the three).
type SLO struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Target      float64    `json:"target"`         // percent good, like 99.9
	Window      string     `json:"window"`         // 7d, 28d, 30d or month (the calendar month so far, in the server's time zone)
	Good        string     `json:"good,omitempty"` // metric queries, LogQL or TraceQL, of each 5 minutes
	Total       string     `json:"total,omitempty"`
	GoodRule    string     `json:"goodRule,omitempty"` // or recording rules of the organization
	TotalRule   string     `json:"totalRule,omitempty"`
	Feed        string     `json:"feed,omitempty"` // or a feed's field with a condition: good when it holds
	Field       string     `json:"field,omitempty"`
	Op          string     `json:"op,omitempty"`
	Value       *float64   `json:"value,omitempty"`
	Alerts      *SLOAlerts `json:"alerts,omitempty"` // nil: no burn-rate alerts
	Org         int        `json:"org,omitempty"`    // 0 = 1
	Prov                   // from a provisioning file? See provision_server.go
}

// SLOAlerts says which scheduler source runs an SLO's burn-rate alerts, and where they go.
type SLOAlerts struct {
	Source   string `json:"source"`             // a scheduler source of the organization
	Send     string `json:"send,omitempty"`     // "route" (the default): through its routes; or a notify source, like server/alerts
	Channels string `json:"channels,omitempty"` // with a notify source: which of its channels
	Incident bool   `json:"incident,omitempty"` // fast and medium burns open an incident too
	Page     string `json:"page,omitempty"`     // and page this escalation chain (on-call)
}

var sloIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,27}$`) // so slo-<id>-medium fits a scheduler rule's id

// sloWindows are the windows an SLO may have, in days; month is the calendar month.
var sloWindows = map[string]int{"7d": 7, "28d": 28, "30d": 30, "month": 0}

// sloEvery is how often an SLO's good and total are recorded, each over the time since the last.
const sloEvery = 5 * time.Minute

// burnAlerts are the SRE workbook's multi-window burn-rate alerts: both windows burning the budget faster than factor
// times what the objective allows (1×: it's gone exactly at the window's end).
var burnAlerts = []struct {
	name, long, short, every, tone, severity string
	factor                                   float64
}{
	{"fast", "1h", "5m", "1m", "bad", "critical", 14.4},
	{"medium", "6h", "30m", "5m", "bad", "major", 6},
	{"slow", "3d", "6h", "15m", "warn", "minor", 1},
}

// burnWindows are the windows the status gives burn rates over.
var burnWindows = []string{"1h", "6h", "1d", "3d"}

func (o *SLO) check() error {
	o.Name, o.Description = strings.TrimSpace(o.Name), strings.TrimSpace(o.Description)
	switch {
	case o.Name == "" || len(o.Name) > 100:
		return errors.New("give it a name, up to 100 characters")
	case len(o.Description) > 2000:
		return errors.New("the description is at most 2000 characters")
	case !(o.Target > 0 && o.Target < 100):
		return errors.New("target is a percentage between 0 and 100, like 99.9")
	}
	if _, ok := sloWindows[o.Window]; !ok {
		return errors.New("window is 7d, 28d, 30d or month")
	}
	kinds := 0
	for _, set := range []bool{o.Good != "" || o.Total != "", o.GoodRule != "" || o.TotalRule != "", o.Feed != "" || o.Field != "" || o.Op != "" || o.Value != nil} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return errors.New("give good and total as queries (good, total), as recording rules (goodRule, totalRule), or a feed's field with a condition (feed, field, op, value)")
	}
	switch {
	case o.Good != "" || o.Total != "":
		for name, q := range map[string]string{"good": o.Good, "total": o.Total} {
			if err := checkRecording([]RecordingRule{{Name: name, Query: q, Every: 300}}); err != nil {
				return err
			}
		}
	case o.GoodRule != "" || o.TotalRule != "":
		if !ruleNameRe.MatchString(o.GoodRule) || !ruleNameRe.MatchString(o.TotalRule) {
			return errors.New("goodRule and totalRule are the names of two recording rules")
		}
	default:
		switch {
		case !serverOrAgentFeed(o.Feed):
			return fmt.Errorf("feed: bad feed %q, it looks like desk/probe or server/weather", o.Feed)
		case o.Field == "" || len(o.Field) > 200:
			return errors.New("field: the field to check, like up")
		case !slices.Contains(queryOps, o.Op) || o.Value == nil:
			return errors.New(`op and value: the condition a good reading meets, like "op": "==", "value": 1`)
		}
	}
	if a := o.Alerts; a != nil {
		switch {
		case !nameRe.MatchString(a.Source):
			return errors.New("alerts: source is the scheduler source that runs them")
		case a.Send != "" && a.Send != "route" && !buttonRe.MatchString(a.Send):
			return errors.New(`alerts: send is "route" or a notify source, like server/alerts`)
		case a.Channels != "" && (a.Send == "" || a.Send == "route" || len(a.Channels) > 200 || !channelsRe.MatchString(a.Channels)):
			return errors.New(`alerts: channels go with a notify source, as names with commas between them, like "phone,mail"`)
		case a.Page != "" && !nameRe.MatchString(a.Page):
			return errors.New(`alerts: page is an escalation chain's name, like "platform"`)
		}
	}
	return nil
}

// ruleNames are the recording rules whose values are the SLO's good and total.
func (o *SLO) ruleNames(id string) (good, total string) {
	if o.GoodRule != "" {
		return o.GoodRule, o.TotalRule
	}
	return "slo:" + id + ":good", "slo:" + id + ":total"
}

// recording is what the SLO records every 5 minutes; nothing when it reads recording rules of the organization's.
func (o *SLO) recording(id string) []RecordingRule {
	good, total := o.Good, o.Total
	if o.Feed != "" { // its history rows and log lines carry their fields as labels
		sel, l := "{feed="+lqQuote(o.Feed)+"}", labelName(o.Field)
		good = fmt.Sprintf("sum(count_over_time(%s | %s %s %s [5m]))", sel, l, o.Op, lqFmtNum(*o.Value))
		total = fmt.Sprintf(`sum(count_over_time(%s | %s != "" [5m]))`, sel, l)
	}
	if good == "" {
		return nil
	}
	g, t := o.ruleNames(id)
	return []RecordingRule{{Name: g, Query: good, Every: 300, Org: o.Org}, {Name: t, Query: total, Every: 300, Org: o.Org}}
}

// recordedSum is a recording rule's values summed over rng, as one series; or vector(0) when zero says there were none.
func recordedSum(rule string, rng time.Duration, zero bool) string {
	q := fmt.Sprintf(`sum(sum_over_time({feed="server/%s", rule=%s} | unwrap value [%s]))`, recordedModule, lqQuote(rule), lqFmtDur(rng))
	if zero { // no good recorded at all is all bad, not no data
		q = "(" + q + " or vector(0))"
	}
	return q
}

// burnExpr is the rate the budget burns at over rng: 1 spends it exactly over the SLO's window.
func (o *SLO) burnExpr(id string, rng time.Duration) string {
	good, total := o.ruleNames(id)
	return fmt.Sprintf("((1 - %s / %s) / %s)", recordedSum(good, rng, true), recordedSum(total, rng, false), lqFmtNum(1-o.Target/100))
}

// alertRules are the SLO's burn-rate alerts as scheduler rules, labeled slo=<id> for routes and silences.
func (o *SLO) alertRules(id string) []ruleDef {
	a := o.Alerts
	if a == nil {
		return nil
	}
	var out []ruleDef
	for _, b := range burnAlerts {
		long, _ := parseDuration(b.long)
		short, _ := parseDuration(b.short)
		v := b.factor
		d := ruleDef{ID: "slo-" + id + "-" + b.name, Name: "SLO " + clip(o.Name, 80) + ": " + b.name + " burn",
			When: trigger{Query: fmt.Sprintf(`label_replace(%s and %s > %s, "slo", %s, "", "")`, o.burnExpr(id, long), o.burnExpr(id, short), lqFmtNum(b.factor), lqQuote(id)),
				Op: ">", Value: &v, Every: &every{D: b.every}, Resolved: true}}
		if a.Incident && b.name != "slow" {
			d.Do = append(d.Do, step{Incident: &incidentStep{Severity: b.severity, Page: a.Page}})
		}
		n := step{Notify: fmt.Sprintf(`{{.rule}}: {{if eq .state "resolved"}}resolved{{else}}the error budget burns {{printf "%%.1f" .value}}× as fast as the objective allows, over %s and %s{{end}}`, b.long, b.short),
			Tone: b.tone, Send: cmp.Or(a.Send, "route")}
		if n.Send != "route" {
			n.Channels = a.Channels
		}
		d.Do = append(d.Do, n)
		out = append(out, d)
	}
	return out
}

// sloRulesOf returns the alert rules of the SLOs a scheduler source runs, in a steady order. The caller holds the
// store's lock.
func sloRulesOf(st *State, source string) []ruleDef {
	in := st.Instances[source]
	if in == nil || in.Module != "scheduler" {
		return nil
	}
	var out []ruleDef
	for _, id := range slices.Sorted(maps.Keys(st.SLOs)) {
		if o := st.SLOs[id]; o.Alerts != nil && o.Alerts.Source == source && orgID(o.Org) == orgID(in.Org) {
			out = append(out, o.alertRules(id)...)
		}
	}
	return out
}

// sloAlertRules counts the alert rules an organization's SLOs add to its scheduler sources, for its limit (quota.go).
func sloAlertRules(st *State, org int) (n int) {
	for _, o := range st.SLOs {
		if o.Alerts != nil && orgID(o.Org) == org {
			n += len(burnAlerts)
		}
	}
	return n
}

// withSLORules is a scheduler's rules setting with extra rules added, kept in its form: a list, or an object whose
// rules get them. The old one-rule-per-line format can't take them.
func withSLORules(text string, extra []ruleDef) (string, error) {
	if len(extra) == 0 {
		return text, nil
	}
	add := make([]json.RawMessage, len(extra))
	for i, d := range extra {
		add[i], _ = json.Marshal(d)
	}
	var list []json.RawMessage
	switch t := strings.TrimSpace(text); {
	case t == "":
	case t[0] == '[':
		if err := json.Unmarshal([]byte(t), &list); err != nil {
			return text, fmt.Errorf("its rules aren't valid JSON: %v", err)
		}
	case t[0] == '{':
		var set map[string]json.RawMessage
		if err := json.Unmarshal([]byte(t), &set); err != nil {
			return text, fmt.Errorf("its rules aren't valid JSON: %v", err)
		}
		if r := set["rules"]; len(r) > 0 && string(r) != "null" {
			if err := json.Unmarshal(r, &list); err != nil {
				return text, errors.New(`its "rules" isn't a list`)
			}
		}
		set["rules"], _ = json.Marshal(append(list, add...))
		b, _ := json.Marshal(set)
		return string(b), nil
	default:
		return text, errors.New("its rules are in the old one-per-line format: save them once in the scheduler's editor, which makes them JSON")
	}
	b, _ := json.Marshal(append(list, add...))
	return string(b), nil
}

// sloRuntime is what the server keeps of SLOs in memory.
type sloRuntime struct {
	mu    sync.Mutex
	given map[string]string        // scheduler source → the SLO alert rules it was last started with, as JSON
	retry map[string]time.Time     // SLO → when its fill is tried again after a failure
	chunk map[string]time.Duration // SLO → how much of the past its fill takes at once: less after a failure
	late  int64                    // Unix ns: the earliest late message (an agent's, from while it was away) not yet filled again; 0: none

	incMu sync.Mutex // incidents.go: one change of an incident at a time on this instance
}

// sourceSettings are the settings a server source starts with: a scheduler's rules with its SLOs' alert rules.
func (s *Server) sourceSettings(name string, in *Instance) map[string]string {
	if in.Module != "scheduler" {
		return in.Settings
	}
	var extra []ruleDef
	s.st.view(func(st *State) { extra = sloRulesOf(st, name) })
	b, _ := json.Marshal(extra)
	s.slo.mu.Lock()
	if s.slo.given == nil {
		s.slo.given = map[string]string{}
	}
	s.slo.given[name] = string(b)
	s.slo.mu.Unlock()
	rules, err := withSLORules(in.Settings["rules"], extra)
	if err != nil {
		log.Printf("source %s: its SLOs' alerts are left out: %v", name, err)
	}
	if err != nil || len(extra) == 0 {
		return in.Settings
	}
	out := maps.Clone(in.Settings)
	out["rules"] = rules
	return out
}

// slosChanged starts again the scheduler sources whose SLO alert rules changed, here or on another instance.
func (s *Server) slosChanged() {
	type source struct {
		name, rules string
		in          *Instance
	}
	var list []source
	s.st.view(func(st *State) {
		for name, in := range st.Instances {
			if in.Module == "scheduler" {
				b, _ := json.Marshal(sloRulesOf(st, name))
				list = append(list, source{name, string(b), in})
			}
		}
	})
	for _, x := range list {
		s.slo.mu.Lock()
		was, known := s.slo.given[x.name]
		s.slo.mu.Unlock()
		if known && was != x.rules || !known && x.rules != "null" {
			s.startRunner(x.name, x.in) // where it doesn't run, that does nothing
		}
	}
}

// sloLoop records the SLOs' good and total at each 5-minute mark and fills in their past, on the rules lease, and
// joins alerts to open incidents (incidents.go) every 10 seconds.
func (s *Server) sloLoop() {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var last time.Time
	for n := 0; ; n++ {
		var now time.Time
		select {
		case <-s.ctx.Done():
			return
		case now = <-tick.C:
		}
		if !s.holds("rules") {
			last = time.Time{}
			continue
		}
		if n%2 == 0 {
			s.joinAlerts()
		}
		// Taking over (a start, the lease from another instance), the mark just past may be recorded already: the
		// next one is the first, as a mark recorded twice would count twice.
		if at := now.Truncate(sloEvery); at.After(last) {
			if !last.IsZero() {
				s.recordSLOs(at)
			}
			last = at
		}
		s.rewindFills(last)
		s.fillTick(now) // after recording: a fill done now took this mark too
	}
}

// lateArrived notes a message an agent printed while it couldn't reach the server, saved now at when (hub.publishAt).
// shortcut: in a cluster only the instance it arrived at notes it, so SLOs refill only when that one holds the rules
// lease; pass these times between instances if late results through other instances turn out to matter.
func (s *Server) lateArrived(when int64) {
	s.slo.mu.Lock()
	if s.slo.late == 0 || when < s.slo.late {
		s.slo.late = when
	}
	s.slo.mu.Unlock()
}

// rewindFills has the SLOs fill in their marks again from the earliest late message on, once that falls before the
// mark recorded last: the fill replaces those marks with what the data says now, and takes the live ones until it's
// caught up (recordSLOs), so a late result counts in its own 5 minutes rather than not at all.
func (s *Server) rewindFills(recorded time.Time) {
	s.slo.mu.Lock()
	late := s.slo.late
	s.slo.mu.Unlock()
	if late == 0 || recorded.IsZero() || !time.Unix(0, late).Before(recorded) {
		return
	}
	from := time.Unix(0, late).Truncate(sloEvery).UnixMilli()
	err := s.st.update(func(st *State) error {
		changed := false
		for id, f := range st.SLOFills {
			if o := st.SLOs[id]; o == nil || f.Of != o.fillOf(id) || f.Until == 0 && f.Next <= from {
				continue // gone, about to start over, or not filled that far yet
			}
			nf := *f
			nf.Next, nf.Until = max(min(nf.Next, from), nf.From), 0
			st.SLOFills[id], changed = &nf, true
		}
		if !changed {
			return errUnchanged
		}
		return nil
	})
	if err == nil || errors.Is(err, errUnchanged) {
		s.slo.mu.Lock()
		if s.slo.late == late { // a later one may have come meanwhile: the next tick takes it
			s.slo.late = 0
		}
		s.slo.mu.Unlock()
	}
}

// sloFillCheap is how long a part of an SLO's past may take to fill and still go straight on to the next: one with
// little or no data in it. Slower ones wait for the next tick, and a tick fills for at most sloFillTick.
var sloFillCheap, sloFillTick = 200 * time.Millisecond, time.Second

// fillTick fills in SLOs' past for one tick of sloLoop: part after part while they're cheap, else one.
func (s *Server) fillTick(now time.Time) {
	for began := time.Now(); s.fillSLOs(now) && time.Since(began) < sloFillTick; {
	}
}

// recordSLOs records the good and total of the 5 minutes up to at, of the SLOs whose past is filled in up to before it.
func (s *Server) recordSLOs(at time.Time) {
	var rules []RecordingRule
	s.st.view(func(st *State) {
		for _, id := range slices.Sorted(maps.Keys(st.SLOs)) {
			o, f := st.SLOs[id], st.SLOFills[id]
			if f != nil && f.Until != 0 && f.Of == o.fillOf(id) && at.UnixMilli() > f.Until {
				rules = append(rules, o.recording(id)...)
			}
		}
	})
	for _, r := range rules {
		if err := s.recordRule(s.ctx, r, at); err != nil {
			s.hub.setStatus(s.hub.ensureIn(orgID(r.Org), "server/"+recordedModule, recordedModule, false), false, "rule "+r.Name+": "+clip(err.Error(), 200))
		}
	}
}

// ---- filling in the past

// An SLOFill is how far an SLO's good and total are filled in for the time before it was made (or its counting
// changed): its queries evaluated for each past 5 minutes of its window, from the log lines, spans and feed history
// there are. Fills are kept in the state, so one goes on where it was after a restart or on another instance. Until
// it's done, the SLO isn't recorded live: the fill takes the marks as they come, up to the one it ends on.
type SLOFill struct {
	Of      string `json:"of"`              // what it fills: the window and the queries, as they were when it began
	From    int64  `json:"from"`            // the mark it starts after, unix ms
	Next    int64  `json:"next"`            // the marks up to this one are done
	Until   int64  `json:"until,omitempty"` // done: it filled up to this mark, and recording takes the ones after
	Problem string `json:"problem,omitempty"`
	Org     int    `json:"org,omitempty"`
}

// fillOf says what an SLO's fill fills: "" when it reads recording rules of the organization, whose own past it reads.
func (o *SLO) fillOf(id string) string {
	r := o.recording(id)
	if r == nil {
		return ""
	}
	return o.Window + "\n" + r[0].Query + "\n" + r[1].Query
}

// fillSLOs fills in one more part of the past of the first SLO whose past isn't filled in yet: a day, or less after
// a query that failed. It says whether there's more to do and that part was cheap (sloFillCheap).
func (s *Server) fillSLOs(now time.Time) (more bool) {
	latest := now.Truncate(sloEvery)
	var id string
	var o *SLO
	var f SLOFill
	var orphans []string
	s.slo.mu.Lock()
	retry := maps.Clone(s.slo.retry)
	s.slo.mu.Unlock()
	s.st.view(func(st *State) {
		for k := range st.SLOFills {
			if st.SLOs[k] == nil {
				orphans = append(orphans, k)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(st.SLOs)) {
			x := st.SLOs[k]
			of, old := x.fillOf(k), st.SLOFills[k]
			if of == "" || old != nil && old.Of == of && old.Until != 0 || retry[k].After(now) {
				continue
			}
			if id, o = k, x; old != nil && old.Of == of {
				f = *old
			} else {
				from, _ := x.span(now)
				f = SLOFill{Of: of, From: from.Truncate(sloEvery).UnixMilli(), Org: orgTag(orgID(x.Org))}
				f.Next = f.From
			}
			return
		}
	})
	if len(orphans) > 0 { // their SLOs were deleted, here or by provisioning
		s.st.update(func(st *State) error {
			for _, k := range orphans {
				if st.SLOs[k] == nil {
					delete(st.SLOFills, k)
				}
			}
			return nil
		})
	}
	if o == nil {
		return false
	}
	s.slo.mu.Lock()
	chunk := cmp.Or(s.slo.chunk[id], 24*time.Hour)
	s.slo.mu.Unlock()
	from := time.UnixMilli(f.Next)
	to := from.Add(chunk)
	if to.After(latest) {
		to = latest
	}
	began := time.Now()
	err := s.fillRange(s.ctx, id, o, from, to)
	cheap := time.Since(began) < sloFillCheap
	s.slo.mu.Lock()
	if s.slo.retry == nil {
		s.slo.retry, s.slo.chunk = map[string]time.Time{}, map[string]time.Duration{}
	}
	if err != nil {
		f.Problem = clip("filling in the past: "+err.Error(), 300)
		s.slo.retry[id], s.slo.chunk[id] = now.Add(time.Minute), max(time.Hour, chunk/2)
	} else {
		f.Problem, f.Next = "", to.UnixMilli()
		if !to.Before(latest) {
			f.Until = to.UnixMilli()
		}
		delete(s.slo.retry, id)
		s.slo.chunk[id] = min(24*time.Hour, chunk*2)
	}
	s.slo.mu.Unlock()
	saved := s.st.update(func(st *State) error {
		if cur := st.SLOs[id]; cur == nil || cur.fillOf(id) != f.Of {
			return errUnchanged // changed meanwhile: the next fill starts over
		}
		if st.SLOFills == nil {
			st.SLOFills = map[string]*SLOFill{}
		}
		st.SLOFills[id] = &f
		return nil
	}) == nil
	return saved && err == nil && cheap && s.ctx.Err() == nil
}

// fillRange records an SLO's good and total for the marks after from up to to, in place of what's recorded for them.
func (s *Server) fillRange(ctx context.Context, id string, o *SLO, from, to time.Time) error {
	if !to.After(from) {
		return nil
	}
	ls := s.hub.logs.Load()
	if ls == nil {
		return errors.New("the log store isn't open")
	}
	org, rules := orgID(o.Org), o.recording(id)
	values := make([]map[int64]float64, len(rules))
	for i, r := range rules { // both first: a query that fails leaves what's recorded as it is
		var err error
		if values[i], err = s.evalMarks(ctx, org, r.Query, from.Add(sloEvery), to); err != nil {
			return fmt.Errorf("%s: %w", r.Name, err)
		}
	}
	f := s.hub.ensureIn(org, "server/"+recordedModule, recordedModule, false)
	f.setKeep(recordedManifest.Keep)
	for i, r := range rules {
		req := deleteRequest{"{feed=" + lqQuote("server/"+recordedModule) + ", rule=" + lqQuote(r.Name) + "}", from.UnixNano() + 1, to.UnixNano() + 1, org}
		var err error
		if ls.cluster != nil { // every ingester deletes its copies (cluster_logs.go)
			_, err = ls.cluster.delete(ctx, req)
		} else {
			_, err = localSource{ls, ""}.delete(ctx, req)
		}
		if err != nil {
			return err
		}
		var lines []rcvEntry
		for _, t := range slices.Sorted(maps.Keys(values[i])) {
			v := values[i][t]
			lines = append(lines, rcvEntry{TS: time.Unix(0, t).UTC().Format(time.RFC3339Nano), Line: fmt.Sprint(v), Level: "info",
				Labels: map[string]string{"rule": r.Name}, Fields: map[string]any{"value": v}})
		}
		for len(lines) > 0 {
			n := min(len(lines), 500)
			msg, _ := json.Marshal(map[string]any{"lines": lines[:n]})
			s.hub.publish(f, msg)
			lines = lines[n:]
		}
	}
	ls.cacheDeleted(from.UnixNano(), to.UnixNano()+1) // results kept of that time are out of date
	return nil
}

// evalMarks evaluates a metric query (LogQL or TraceQL) of an organization at each 5-minute mark from first to last,
// summing its series: unix nanoseconds → value.
func (s *Server) evalMarks(ctx context.Context, org int, query string, first, last time.Time) (map[int64]float64, error) {
	ls := s.hub.logs.Load()
	if ls == nil {
		return nil, errors.New("the log store isn't open")
	}
	expr, err := parseLogQL(query)
	tq, err := asTraceQL(query, err)
	if err != nil {
		return nil, err
	}
	q := &runQuery{ls: ls, see: func(st *logStream) bool { return orgID(st.org) == org }, history: s.historyFor(ctx, func(feed string) bool { return sameOrg(org, s.feedOrg(feed)) }),
		from: first.UnixNano(), to: last.UnixNano(), step: int64(sloEvery)}
	if s.cluster != nil {
		q.peerAs = strconv.Itoa(org) + "/*"
	}
	var res *queryResult
	if tq != nil {
		res, err = q.runTraceQL(ctx, tq)
	} else {
		res, err = q.run(ctx, expr)
	}
	if err != nil {
		return nil, err
	}
	out := map[int64]float64{}
	for _, sr := range res.Series {
		for _, p := range sr.Points {
			out[p.T] += p.V
		}
	}
	return out, nil
}

// ---- status

// sloPoint is one step of an SLO's window.
type sloPoint struct {
	T         int64    `json:"t"`         // its end, unix milliseconds
	SLI       *float64 `json:"sli"`       // percent good in the step; null without events
	Remaining float64  `json:"remaining"` // the error budget left at its end, from the window's start
}

// sloStatus is how an SLO is doing over its window.
type sloStatus struct {
	SLI       *float64            `json:"sli"` // percent good; null before any events
	Good      float64             `json:"good"`
	Total     float64             `json:"total"`
	Remaining float64             `json:"remaining"` // of the error budget: 1 untouched, 0 spent, below 0 overspent
	Burn      map[string]*float64 `json:"burn"`      // over 1h, 6h, 1d and 3d: 1 spends the budget exactly by the window's end
	From      int64               `json:"from"`      // the window, unix milliseconds
	To        int64               `json:"to"`
	Points    []sloPoint          `json:"points,omitempty"`
	Alerts    []sloAlert          `json:"alerts,omitempty"`
	Fill      *sloFillView        `json:"fill,omitempty"` // filling in its past, until it's done
	Problem   string              `json:"problem,omitempty"`
}

// sloFillView is how far filling in an SLO's past has come.
type sloFillView struct {
	Done     bool    `json:"done"`
	Progress float64 `json:"progress"` // 0 to 1
	Problem  string  `json:"problem,omitempty"`
}

// sloAlert is one of an SLO's alert rules as its scheduler shows it.
type sloAlert struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	State   string            `json:"state"`
	Problem string            `json:"problem,omitempty"`
	Alerts  []json.RawMessage `json:"alerts,omitempty"`
}

// span is the SLO's window up to now.
func (o *SLO) span(now time.Time) (from, to time.Time) {
	if d := sloWindows[o.Window]; d > 0 {
		return now.Add(-time.Duration(d) * 24 * time.Hour), now
	}
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()), now
}

// recordedSums sums a recording rule's values over each step ending at to, to - step… back to from, by the step's end
// (unix nanoseconds).
func (s *Server) recordedSums(ctx context.Context, org int, rule string, from, to time.Time, step time.Duration) (map[int64]float64, error) {
	ls := s.hub.logs.Load()
	if ls == nil {
		return nil, errors.New("the log store isn't open")
	}
	expr, err := parseLogQL(recordedSum(rule, step, false))
	if err != nil {
		return nil, err
	}
	n := max(1, int(to.Sub(from)/step))
	q := &runQuery{ls: ls, see: func(st *logStream) bool { return orgID(st.org) == org }, from: to.Add(-time.Duration(n-1) * step).UnixNano(), to: to.UnixNano(), step: int64(step)}
	if s.cluster != nil {
		q.peerAs = strconv.Itoa(org) + "/*" // its organization's, as the server's own token reads them
	}
	res, err := q.run(ctx, expr)
	if err != nil {
		return nil, err
	}
	out := map[int64]float64{}
	for _, sr := range res.Series {
		for _, p := range sr.Points {
			out[p.T] += p.V
		}
	}
	return out, nil
}

// ratio is good over total as a percent, nil without events.
func ratio(good, total float64) *float64 {
	if total <= 0 {
		return nil
	}
	v := good / total * 100
	return &v
}

// status works out an SLO's error budget and burn rates at now, with the steps of its window for charts if points.
func (s *Server) sloStatus(ctx context.Context, id string, o *SLO, now time.Time, points bool) sloStatus {
	from, to := o.span(now)
	st := sloStatus{From: from.UnixMilli(), To: to.UnixMilli(), Remaining: 1, Burn: map[string]*float64{}}
	org, budget := orgID(o.Org), 1-o.Target/100
	good, total := o.ruleNames(id)
	sums := func(from time.Time, step time.Duration) (g, t map[int64]float64, err error) {
		if g, err = s.recordedSums(ctx, org, good, from, to, step); err == nil {
			t, err = s.recordedSums(ctx, org, total, from, to, step)
		}
		return g, t, err
	}
	g, t, err := sums(from, to.Sub(from))
	if err != nil {
		st.Problem = err.Error()
		return st
	}
	st.Good, st.Total = g[to.UnixNano()], t[to.UnixNano()]
	if st.SLI = ratio(st.Good, st.Total); st.SLI != nil {
		st.Remaining = 1 - (100-*st.SLI)/100/budget
	}
	for _, w := range burnWindows {
		d, _ := parseDuration(w)
		if g, t, err := sums(to.Add(-d), d); err == nil {
			if sli := ratio(g[to.UnixNano()], t[to.UnixNano()]); sli != nil {
				b := (100 - *sli) / 100 / budget
				st.Burn[w] = &b
			}
		}
	}
	if points {
		step := max(sloEvery, (to.Sub(from)/180+sloEvery-1)/sloEvery*sloEvery) // about 180 steps
		if g, t, err := sums(from, step); err == nil {
			var cg, ct float64
			for _, at := range slices.Sorted(maps.Keys(t)) {
				cg, ct = cg+g[at], ct+t[at]
				p := sloPoint{T: at / 1e6, SLI: ratio(g[at], t[at]), Remaining: 1}
				if ct > 0 {
					p.Remaining = 1 - (1-cg/ct)/budget
				}
				st.Points = append(st.Points, p)
			}
		}
	}
	st.Alerts, st.Problem = s.sloAlerts(id, o)
	if of := o.fillOf(id); of != "" {
		fv := &sloFillView{}
		s.st.view(func(state *State) {
			if f := state.SLOFills[id]; f != nil && f.Of == of {
				fv.Done, fv.Problem = f.Until != 0, f.Problem
				fv.Progress = min(1, float64(f.Next-f.From)/float64(max(1, now.Truncate(sloEvery).UnixMilli()-f.From)))
			}
		})
		if !fv.Done {
			st.Fill = fv
		}
	}
	return st
}

// sloAlerts reads the SLO's alert rules from its scheduler's latest message, or says why they can't run.
func (s *Server) sloAlerts(id string, o *SLO) (out []sloAlert, problem string) {
	if o.Alerts == nil {
		return nil, ""
	}
	var in *Instance
	s.st.view(func(st *State) { in = st.Instances[o.Alerts.Source] })
	if in == nil || in.Module != "scheduler" || orgID(in.Org) != orgID(o.Org) {
		return nil, "alerts: there's no scheduler source " + o.Alerts.Source
	}
	if _, err := withSLORules(in.Settings["rules"], o.alertRules(id)); err != nil {
		return nil, "alerts: source " + o.Alerts.Source + ": " + err.Error()
	}
	f := s.hub.lookup("server/" + o.Alerts.Source)
	if f == nil {
		return nil, ""
	}
	var msg struct{ Rules []sloAlert }
	json.Unmarshal(f.latest(), &msg)
	for _, r := range msg.Rules {
		if strings.HasPrefix(r.ID, "slo-"+id+"-") {
			out = append(out, r)
		}
	}
	return out, ""
}

// ---- API

func (s *Server) sloRoutes(mux *http.ServeMux, page http.HandlerFunc) {
	member := func(*User) bool { return true }
	mux.HandleFunc("GET /slo", page)
	mux.HandleFunc("GET /slo/{id}", page)
	mux.HandleFunc("GET /api/slos", s.need(member, s.listSLOs))
	mux.HandleFunc("GET /api/slos/{id}", s.need(member, s.getSLO))
	mux.HandleFunc("PUT /api/slos/{id}", s.admin(s.putSLO))
	mux.HandleFunc("DELETE /api/slos/{id}", s.admin(s.deleteSLO))
}

type sloView struct {
	ID string `json:"id"`
	*SLO
	Status sloStatus `json:"status"`
}

// listSLOs lists the organization's SLOs with their status, by name.
func (s *Server) listSLOs(w http.ResponseWriter, r *http.Request) {
	org := max(s.orgOf(r), 1)
	out := []sloView{}
	s.st.view(func(st *State) {
		for id, o := range st.SLOs {
			if orgID(o.Org) == org {
				out = append(out, sloView{ID: id, SLO: o})
			}
		}
	})
	now := time.Now()
	for i := range out {
		out[i].Status = s.sloStatus(r.Context(), out[i].ID, out[i].SLO, now, false)
	}
	slices.SortFunc(out, func(a, b sloView) int { return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID)) })
	writeJSON(w, out)
}

// getSLO gives one SLO with its status and the steps of its window.
func (s *Server) getSLO(w http.ResponseWriter, r *http.Request) {
	id, org := r.PathValue("id"), max(s.orgOf(r), 1)
	var o *SLO
	s.st.view(func(st *State) { o = st.SLOs[id] })
	if o == nil || orgID(o.Org) != org {
		http.Error(w, "no such SLO", http.StatusNotFound)
		return
	}
	writeJSON(w, sloView{ID: id, SLO: o, Status: s.sloStatus(r.Context(), id, o, time.Now(), true)})
}

// putSLO makes or changes an SLO: its alert rules go to its scheduler source, which starts again with them.
func (s *Server) putSLO(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in SLO
	if !readJSON(w, r, &in) {
		return
	}
	in.Prov = Prov{}
	if !sloIDRe.MatchString(id) {
		http.Error(w, "the id is lowercase letters, digits and dashes, up to 28", http.StatusBadRequest)
		return
	}
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, d := range in.alertRules(id) { // what the scheduler will read
		if _, err := compile(d, time.Local); err != nil {
			http.Error(w, "alerts: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	org := max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		old := st.SLOs[id]
		if old != nil && orgID(old.Org) != org {
			return errNameTaken
		}
		if old != nil {
			if err := old.locked(); err != nil {
				return err
			}
			in.Prov = old.Prov
		}
		in.Org = orgTag(org)
		if err := sloFits(st, id, &in, old, s.schedRuleRows); err != nil {
			return err
		}
		if st.SLOs == nil {
			st.SLOs = map[string]*SLO{}
		}
		st.SLOs[id] = &in
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.slosChanged()
	w.WriteHeader(http.StatusNoContent)
}

// sloFits checks what an SLO names against the state: its recording rules and scheduler source, and the
// organization's limit of alert rules. The caller holds the store's lock.
func sloFits(st *State, id string, o, old *SLO, rows func(string) int) error {
	org := orgID(o.Org)
	if o.GoodRule != "" {
		for _, name := range []string{o.GoodRule, o.TotalRule} {
			if !slices.ContainsFunc(st.Recording, func(r RecordingRule) bool { return r.Name == name && orgID(r.Org) == org }) {
				return fmt.Errorf("there's no recording rule %s", name)
			}
		}
	}
	if a := o.Alerts; a != nil {
		src := st.Instances[a.Source]
		if src == nil || src.Module != "scheduler" || orgID(src.Org) != org {
			return fmt.Errorf("alerts: there's no scheduler source %s", a.Source)
		}
		if _, err := withSLORules(src.Settings["rules"], o.alertRules(id)); err != nil {
			return fmt.Errorf("alerts: source %s: %w", a.Source, err)
		}
		if lim := orgByID(st, org).Limits.AlertRules; lim > 0 && (old == nil || old.Alerts == nil) && alertRules(st, org, rows)+len(burnAlerts) > lim {
			return overLimit("the organization's", "alert rules", int64(lim))
		}
	}
	return nil
}

func (s *Server) deleteSLO(w http.ResponseWriter, r *http.Request) {
	id, org := r.PathValue("id"), max(s.orgOf(r), 1)
	err := s.st.update(func(st *State) error {
		o := st.SLOs[id]
		if o == nil || orgID(o.Org) != org {
			return errNotFound
		}
		if err := o.locked(); err != nil {
			return err
		}
		delete(st.SLOs, id)
		delete(st.SLOFills, id)
		return nil
	})
	if err != nil {
		httpError(w, err)
		return
	}
	s.slosChanged()
	w.WriteHeader(http.StatusNoContent)
}
